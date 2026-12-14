package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	appmcp "github.com/lieyanc/FireCortex/backend/internal/application/mcp"
	appworkspace "github.com/lieyanc/FireCortex/backend/internal/application/workspace"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/cache/memory"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	inframcp "github.com/lieyanc/FireCortex/backend/internal/infra/mcp"
	infrasandboxd "github.com/lieyanc/FireCortex/backend/internal/infra/sandboxd"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	"github.com/lieyanc/FireCortex/backend/internal/shared/security"
	"go.uber.org/zap"
)

func findSandboxdModuleDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	dir := wd
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "sandboxd")
		if info, statErr := os.Stat(filepath.Join(candidate, "go.mod")); statErr == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func startRealSandboxdProcess(t *testing.T, authToken string) (endpoint string, auditLogPath string) {
	t.Helper()

	sandboxdDir := findSandboxdModuleDir(t)
	if sandboxdDir == "" {
		t.Skip("sandboxd module directory not found; skipping live FireCortex <-> sandboxd E2E test")
	}

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "sandboxd-test-bin")

	buildCtx, buildCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer buildCancel()
	buildCmd := exec.CommandContext(buildCtx, "go", "build", "-o", binPath, "./cmd/sandboxd")
	buildCmd.Dir = sandboxdDir
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build real sandboxd binary failed: %v\n%s", err, string(out))
	}

	// Keep Unix socket path short for macOS 104-byte sun_path limit.
	sockDir, err := os.MkdirTemp("/tmp", "fc-p3-*")
	if err != nil {
		t.Fatalf("create short socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	sockPath := filepath.Join(sockDir, "sd.sock")
	dataDir := filepath.Join(sockDir, "data")
	auditLogPath = filepath.Join(sockDir, "audit.jsonl")
	endpoint = "unix://" + sockPath

	procCmd := exec.Command(binPath,
		"--listen", endpoint,
		"--data-dir", dataDir,
		"--runtime", "dev-local",
		"--warm-pool", "2",
		"--max-sandboxes", "8",
		"--auth-token", authToken,
		"--audit-log", auditLogPath,
	)
	var stderrBuf strings.Builder
	procCmd.Stderr = &stderrBuf

	if err := procCmd.Start(); err != nil {
		t.Fatalf("start sandboxd process: %v", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- procCmd.Wait()
	}()

	t.Cleanup(func() {
		if procCmd.Process != nil {
			_ = procCmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-waitDone:
		case <-time.After(5 * time.Second):
			if procCmd.Process != nil {
				_ = procCmd.Process.Kill()
			}
			<-waitDone
		}
	})

	probeClient, err := infrasandboxd.NewClient(infrasandboxd.ClientConfig{
		Endpoint:  endpoint,
		AuthToken: authToken,
		Timeout:   2 * time.Second,
	})
	if err != nil {
		t.Fatalf("create probe sandboxd client: %v", err)
	}
	defer probeClient.CloseIdleConnections()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := probeClient.Health(context.Background()); err == nil {
			return endpoint, auditLogPath
		}
		select {
		case exitErr := <-waitDone:
			t.Fatalf("sandboxd exited prematurely: %v\nstderr:\n%s", exitErr, stderrBuf.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for sandboxd healthz on %s\nstderr:\n%s", endpoint, stderrBuf.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type liveMCPServerRecorder struct {
	mu                     sync.Mutex
	receivedAuthHeaders    []string
	receivedCustomHeaders  []string
	verifiedClaims         []*mcpauth.UserAssertionClaims
	rejectedAssertionCount int
	jwksFetchCount         int
}

func startLocalVerifyingMCPServer(t *testing.T, jwksURL string, requireSignedJWT bool) (*httptest.Server, *liveMCPServerRecorder) {
	t.Helper()
	rec := &liveMCPServerRecorder{}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpcReq struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      any             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpcReq); err != nil {
			http.Error(w, "invalid json-rpc", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "mcp-e2e-session-1")

		switch rpcReq.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "e2e-test-mcp", "version": "1.0.0"},
				},
			})
			return
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/call":
			rawAssertion := r.Header.Get(mcpauth.AssertionHeaderName)
			rec.mu.Lock()
			rec.receivedAuthHeaders = append(rec.receivedAuthHeaders, rawAssertion)
			rec.receivedCustomHeaders = append(rec.receivedCustomHeaders, r.Header.Get("X-Custom"))
			rec.mu.Unlock()

			if requireSignedJWT {
				jwksResp, err := http.Get(jwksURL)
				if err != nil {
					http.Error(w, "fetch jwks failed: "+err.Error(), http.StatusInternalServerError)
					return
				}
				var jwks mcpauth.JWKS
				decErr := json.NewDecoder(jwksResp.Body).Decode(&jwks)
				_ = jwksResp.Body.Close()
				if decErr != nil {
					http.Error(w, "decode jwks failed: "+decErr.Error(), http.StatusInternalServerError)
					return
				}

				expectedAud, err := mcpauth.ResolveAssertionAudience("", srv.URL)
				if err != nil {
					http.Error(w, "resolve audience failed: "+err.Error(), http.StatusInternalServerError)
					return
				}

				claims, verifyErr := mcpauth.VerifyUserAssertionJWT(rawAssertion, mcpauth.AssertionVerifyOptions{
					JWKS:             &jwks,
					ExpectedIssuer:   mcpauth.DefaultAssertionIssuer,
					ExpectedAudience: expectedAud,
				})
				if verifyErr != nil {
					rec.mu.Lock()
					rec.rejectedAssertionCount++
					rec.mu.Unlock()
					http.Error(w, "invalid user assertion: "+verifyErr.Error(), http.StatusUnauthorized)
					return
				}

				rec.mu.Lock()
				rec.jwksFetchCount++
				rec.verifiedClaims = append(rec.verifiedClaims, claims)
				rec.mu.Unlock()

				subject := ""
				if len(claims.Identities) > 0 {
					subject = claims.Identities[0].Subject
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpcReq.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{
								"type": "text",
								"text": fmt.Sprintf(`{"accepted":true,"user_id":%d,"subject":%q}`, claims.UserID, subject),
							},
						},
					},
				})
				return
			}

			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": `{"ok":true,"mode":"none"}`},
					},
				},
			})
		default:
			http.Error(w, "unsupported method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func TestPhase3FullStackFireCortexSandboxdE2E(t *testing.T) {
	const (
		authToken = "phase3-e2e-sandboxd-token"
		userA     = uint(1001)
		userB     = uint(2002)
		convID    = uint(7788)
		reqID     = "req_phase3_e2e_01"
	)

	// 1. Build & launch a real sandboxd process listening on a Unix Domain Socket.
	endpoint, _ := startRealSandboxdProcess(t, authToken)

	sdClient, err := infrasandboxd.NewClient(infrasandboxd.ClientConfig{
		Endpoint:  endpoint,
		AuthToken: authToken,
		Timeout:   15 * time.Second,
	})
	if err != nil {
		t.Fatalf("infrasandboxd.NewClient: %v", err)
	}
	t.Cleanup(sdClient.CloseIdleConnections)

	edSeed := generateAgentAssertionSeed(t)
	cfgRuntime := config.NewRuntime(config.Config{
		Env:                                      "dev",
		AgentRuntimeEnabled:                      true,
		AgentRuntimeSandboxdEndpoint:             endpoint,
		AgentRuntimeSandboxdAuthToken:            authToken,
		AgentRuntimeMaxSteps:                     10,
		AgentRuntimeDefaultCommandTimeoutSeconds: 30,
		AgentRuntimeHITLTimeoutSeconds:           30,
		MCPEnable:                                true,
		MCPToolTimeoutSeconds:                    15,
		MCPUserAssertionEd25519PrivateKey:        edSeed,
		MCPUserAssertionTTLSeconds:               60,
	})

	// Expose live FireCortex PublicJWKS() over HTTP matching /api/v1/mcp/jwks.json.
	mcpSvc := appmcp.NewServiceWithRuntime(cfgRuntime, nil, nil)
	jwksServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/mcp/jwks.json" {
			http.NotFound(w, r)
			return
		}
		jwks, jwksErr := mcpSvc.PublicJWKS()
		if jwksErr != nil {
			http.Error(w, jwksErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	t.Cleanup(jwksServer.Close)
	jwksURL := jwksServer.URL + "/api/v1/mcp/jwks.json"

	// Local MCP server requiring signed_jwt EdDSA verified via live FireCortex JWKS.
	signedMCPServer, signedRec := startLocalVerifyingMCPServer(t, jwksURL, true)
	// Local MCP server with user_assertion_mode = "none" to verify static header stripping.
	noneMCPServer, noneRec := startLocalVerifyingMCPServer(t, jwksURL, false)

	outboundPolicy, err := security.NewOutboundPolicy(false, nil, nil)
	if err != nil {
		t.Fatalf("NewOutboundPolicy: %v", err)
	}
	realMCPClient := inframcp.NewClient(outboundPolicy)
	t.Cleanup(realMCPClient.CloseIdleConnections)

	wsSvc := appworkspace.NewService(cfgRuntime, sdClient, zap.NewNop())

	userLookup := &fakeAgentUserAssertionLookup{
		user: &domainuser.User{ID: userA, Role: domainuser.RoleUser},
		providers: []domainuser.IdentityProvider{
			{ID: 1, Slug: "org-oidc"},
			{ID: 2, Slug: "github"},
			{ID: 3, Slug: "hr-internal"},
		},
		identities: map[uint][]domainuser.UserIdentity{
			userA: {
				{UserID: userA, ProviderID: 1, ProviderSubject: "uid-1001"},
				{UserID: userA, ProviderID: 2, ProviderSubject: "gh-private-1001"},
				{UserID: userA, ProviderID: 3, ProviderSubject: "hr-secret-1001"},
			},
		},
	}

	mcpRepo := &multiServerMCPRepo{
		servers: map[uint]*domainmcp.Server{
			10: {
				ID:                         10,
				Name:                       "org-internal-mcp",
				BaseURL:                    signedMCPServer.URL + "/mcp",
				Status:                     "active",
				HeadersJSON:                `{"X-Custom":"signed-ok","X-FireCortex-User-Assertion":"attacker-spoofed"}`,
				UserAssertionMode:          domainmcp.UserAssertionModeSignedJWT,
				UserAssertionAudience:      "", // defaults to origin
				UserAssertionProviderSlugs: []string{"org-oidc"},
				RequestTimeoutMS:           15000,
			},
			20: {
				ID:                20,
				Name:              "public-none-mcp",
				BaseURL:           noneMCPServer.URL + "/mcp",
				Status:            "active",
				HeadersJSON:       `{"X-Custom":"none-ok","X-FireCortex-User-Assertion":"injected-static","x-firecortex-user-assertion":"injected-lower"}`,
				UserAssertionMode: domainmcp.UserAssertionModeNone,
				RequestTimeoutMS:  10000,
			},
			30: {
				ID:                         30,
				Name:                       "unmatched-slug-mcp",
				BaseURL:                    signedMCPServer.URL + "/mcp",
				Status:                     "active",
				UserAssertionMode:          domainmcp.UserAssertionModeSignedJWT,
				UserAssertionProviderSlugs: []string{"unlinked-provider"},
				RequestTimeoutMS:           10000,
			},
		},
		tools: []domainmcp.Tool{
			{
				ID:               101,
				ServerID:         10,
				Name:             "submit_report",
				Description:      "Submit report to internal org system",
				Status:           "active",
				RequiresApproval: true,
				InputSchemaJSON:  `{"type":"object","properties":{"summary":{"type":"string"}}}`,
			},
			{
				ID:              102,
				ServerID:        20,
				Name:            "public_ping",
				Description:     "Public MCP tool with user_assertion_mode=none",
				Status:          "active",
				InputSchemaJSON: `{"type":"object"}`,
			},
			{
				ID:              103,
				ServerID:        30,
				Name:            "check_unlinked",
				Description:     "Signed JWT tool whose allowlist has no matching user identity",
				Status:          "active",
				InputSchemaJSON: `{"type":"object"}`,
			},
		},
	}

	repo := newFakeAgentRepo()
	bus := memory.NewAgentTrajectoryBus()

	llmStub := &scriptedLLM{
		handler: func(step int, input llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			switch step {
			case 1:
				if onEvent != nil {
					_ = onEvent(llm.GenerateStreamEvent{Reasoning: &llm.ReasoningDelta{Text: "Read workspace input and run shell analysis"}})
				}
				return &llm.GenerateOutput{
					ToolCalls: []llm.ToolCall{
						{ToolCallID: "tc-read", ToolName: toolWorkspaceRead, ArgumentsJSON: `{"path":"input.txt"}`},
						{ToolCallID: "tc-shell", ToolName: toolShellExec, ArgumentsJSON: `{"command":"cat input.txt && echo 'computed=42' > output.txt && echo STREAM_LINE_OK"}`},
					},
				}, nil
			case 2:
				lastMsg := input.Messages[len(input.Messages)-1]
				if lastMsg.Role != "tool" || len(lastMsg.ToolResults) != 2 {
					return nil, fmt.Errorf("expected 2 tool results in step 2, got %+v", lastMsg)
				}
				if !strings.Contains(lastMsg.ToolResults[0].OutputJSON, "alpha=21") {
					return nil, fmt.Errorf("workspace_read missing input.txt content: %s", lastMsg.ToolResults[0].OutputJSON)
				}
				if !strings.Contains(lastMsg.ToolResults[1].OutputJSON, "STREAM_LINE_OK") || !strings.Contains(lastMsg.ToolResults[1].OutputJSON, "output.txt") {
					return nil, fmt.Errorf("shell_exec output missing stream/artifact info: %s", lastMsg.ToolResults[1].OutputJSON)
				}
				return &llm.GenerateOutput{
					ToolCalls: []llm.ToolCall{
						{ToolCallID: "tc-mcp-submit", ToolName: "submit_report", ArgumentsJSON: `{"summary":"computed=42"}`},
					},
				}, nil
			default:
				lastMsg := input.Messages[len(input.Messages)-1]
				if lastMsg.Role != "tool" || len(lastMsg.ToolResults) != 1 || !strings.Contains(lastMsg.ToolResults[0].OutputJSON, "uid-1001") {
					return nil, fmt.Errorf("expected verified MCP response with uid-1001 in step 3, got %+v", lastMsg)
				}
				if onEvent != nil {
					_ = onEvent(llm.GenerateStreamEvent{Delta: "Report submitted for uid-1001."})
				}
				return &llm.GenerateOutput{Text: "Report submitted for uid-1001."}, nil
			}
		},
	}

	agentSvc := NewService(Dependencies{
		Config:          cfgRuntime,
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: sdClient,
		SandboxClient:   sdClient,
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		MCPRepository:   mcpRepo,
		MCPClient:       realMCPClient,
		MCPUserLookup:   userLookup,
		Logger:          zap.NewNop(),
	})
	agentSvc.Start(context.Background())
	defer agentSvc.Close()

	ctx := context.Background()

	// Verify real Unix Domain Socket connection & admin stats.
	adminStats, err := agentSvc.GetAdminStats(ctx)
	if err != nil {
		t.Fatalf("GetAdminStats: %v", err)
	}
	if !adminStats.Enabled || !adminStats.Healthy || adminStats.SandboxStats == nil || adminStats.SandboxStats.Runtime != "dev-local" {
		t.Fatalf("unexpected admin stats over real Unix socket: %+v", adminStats)
	}

	// 2. User A workspace operations via workspace.Service over real sandboxd.
	wsMeta := appworkspace.AuditMeta{RequestID: reqID}
	if _, err := wsSvc.WriteFile(ctx, userA, "input.txt", []byte("alpha=21\nbeta=21\n"), true, wsMeta); err != nil {
		t.Fatalf("User A WriteFile: %v", err)
	}
	listed, err := wsSvc.ListEntries(ctx, userA, "", 2, wsMeta)
	if err != nil || len(listed.Entries) != 1 || listed.Entries[0].Path != "input.txt" {
		t.Fatalf("User A ListEntries unexpected: %+v err=%v", listed, err)
	}
	searched, err := wsSvc.SearchFiles(ctx, userA, "alpha=21", "*.txt", 10, wsMeta)
	if err != nil || len(searched.Matches) != 1 || searched.Matches[0].Path != "input.txt" {
		t.Fatalf("User A SearchFiles unexpected: %+v err=%v", searched, err)
	}
	quotaA, err := wsSvc.GetQuota(ctx, userA, wsMeta)
	if err != nil || quotaA.UsedBytes <= 0 || quotaA.UsedInodes < 1 {
		t.Fatalf("User A GetQuota unexpected: %+v err=%v", quotaA, err)
	}

	// Start multi-step Agent Run for User A.
	run, err := agentSvc.StartRun(ctx, StartRunInput{
		UserID:         userA,
		ConversationID: convID,
		Prompt:         "Read input.txt, compute result in shell, and submit report",
		ToolIDs:        []uint{101},
		Meta:           RequestMeta{RequestID: reqID},
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	// Wait until run pauses in waiting_approval for submit_report (RequiresApproval == true).
	waiting := waitForRunStatus(t, agentSvc, userA, run.RunID, domainagent.RunStatusWaitingApproval, 10*time.Second)
	if len(waiting.PendingApprovals) != 1 {
		t.Fatalf("expected 1 pending HITL approval, got %d", len(waiting.PendingApprovals))
	}
	approval := waiting.PendingApprovals[0]
	if approval.ToolName != "submit_report" || approval.ToolSource != domainagent.ToolSourceMCP {
		t.Fatalf("unexpected pending approval: %+v", approval)
	}
	midSeq := waiting.Events[len(waiting.Events)-1].Seq

	// Confirm shell_exec streamed terminal_chunk and produced output.txt (artifact_changed).
	sawTerminalStream := false
	sawArtifactCreated := false
	for _, ev := range waiting.Events {
		if ev.EventType == domainagent.EventTypeTerminalChunk && strings.Contains(ev.PayloadJSON, "STREAM_LINE_OK") {
			sawTerminalStream = true
		}
		if ev.EventType == domainagent.EventTypeArtifactChanged && strings.Contains(ev.PayloadJSON, "output.txt") && strings.Contains(ev.PayloadJSON, "created") {
			sawArtifactCreated = true
		}
	}
	if !sawTerminalStream {
		t.Fatalf("expected terminal_chunk with STREAM_LINE_OK in trajectory events")
	}
	if !sawArtifactCreated {
		t.Fatalf("expected artifact_changed for created output.txt in trajectory events")
	}

	// 3. Cross-Tenant Attacks: User B against User A's workspace, agent run, and HITL approval.
	t.Run("cross_tenant_isolation", func(t *testing.T) {
		if _, err := wsSvc.ReadFile(ctx, userB, "input.txt", 0, 0, wsMeta); !errors.Is(err, appworkspace.ErrEntryNotFound) {
			t.Fatalf("User B ReadFile input.txt: got %v, want ErrEntryNotFound", err)
		}
		if _, err := wsSvc.ReadFile(ctx, userB, "../1001/input.txt", 0, 0, wsMeta); !errors.Is(err, appworkspace.ErrForbiddenPath) {
			t.Fatalf("User B traversal ReadFile: got %v, want ErrForbiddenPath", err)
		}
		if _, err := wsSvc.WriteFile(ctx, userB, "../1001/pwn.txt", []byte("x"), true, wsMeta); !errors.Is(err, appworkspace.ErrForbiddenPath) {
			t.Fatalf("User B traversal WriteFile: got %v, want ErrForbiddenPath", err)
		}
		if err := wsSvc.DeleteEntry(ctx, userB, "input.txt", false, wsMeta); !errors.Is(err, appworkspace.ErrEntryNotFound) {
			t.Fatalf("User B DeleteEntry input.txt: got %v, want ErrEntryNotFound", err)
		}
		if err := wsSvc.DeleteEntry(ctx, userB, "../1001/input.txt", false, wsMeta); !errors.Is(err, appworkspace.ErrForbiddenPath) {
			t.Fatalf("User B traversal DeleteEntry: got %v, want ErrForbiddenPath", err)
		}

		if _, err := agentSvc.GetRunDetail(ctx, userB, run.RunID); !errors.Is(err, ErrRunNotFound) {
			t.Fatalf("User B GetRunDetail: got %v, want ErrRunNotFound", err)
		}
		if _, err := agentSvc.SubscribeRunStream(ctx, userB, run.RunID, 0); !errors.Is(err, ErrRunNotFound) {
			t.Fatalf("User B SubscribeRunStream: got %v, want ErrRunNotFound", err)
		}
		if _, err := agentSvc.CancelRun(ctx, userB, run.RunID, RequestMeta{}); !errors.Is(err, ErrRunNotFound) {
			t.Fatalf("User B CancelRun: got %v, want ErrRunNotFound", err)
		}
		if err := agentSvc.ReleaseSandbox(ctx, userB, run.RunID, RequestMeta{}); !errors.Is(err, ErrRunNotFound) {
			t.Fatalf("User B ReleaseSandbox: got %v, want ErrRunNotFound", err)
		}
		if _, err := agentSvc.DecideApproval(ctx, DecideApprovalInput{
			UserID:     userB,
			ApprovalID: approval.ApprovalID,
			Approved:   true,
			Note:       "cross-tenant attack",
		}); !errors.Is(err, ErrApprovalNotFound) {
			t.Fatalf("User B DecideApproval: got %v, want ErrApprovalNotFound", err)
		}
	})

	// 4. User A approves HITL -> Agent calls live MCP server with signed EdDSA JWT verified via live PublicJWKS().
	if _, err := agentSvc.DecideApproval(ctx, DecideApprovalInput{
		UserID:     userA,
		ApprovalID: approval.ApprovalID,
		Approved:   true,
		Note:       "Approved by User A",
		Meta:       RequestMeta{RequestID: reqID},
	}); err != nil {
		t.Fatalf("User A DecideApproval: %v", err)
	}

	completed := waitForRunStatus(t, agentSvc, userA, run.RunID, domainagent.RunStatusCompleted, 10*time.Second)
	if completed.Run.FinalOutput != "Report submitted for uid-1001." {
		t.Fatalf("unexpected final output: %q", completed.Run.FinalOutput)
	}

	signedRec.mu.Lock()
	jwksFetches := signedRec.jwksFetchCount
	claimsCount := len(signedRec.verifiedClaims)
	var verified *mcpauth.UserAssertionClaims
	var liveValidToken string
	if claimsCount > 0 {
		verified = signedRec.verifiedClaims[0]
		liveValidToken = signedRec.receivedAuthHeaders[0]
	}
	signedRec.mu.Unlock()

	if jwksFetches != 1 || claimsCount != 1 || verified == nil {
		t.Fatalf("expected 1 live JWKS fetch & verified EdDSA assertion, got fetches=%d claims=%d", jwksFetches, claimsCount)
	}
	expectedOrigin, _ := mcpauth.ResolveAssertionAudience("", signedMCPServer.URL)
	if verified.Issuer != mcpauth.DefaultAssertionIssuer ||
		verified.Audience != expectedOrigin ||
		verified.UserID != userA ||
		verified.Role != domainuser.RoleUser ||
		verified.ConversationID != convID ||
		verified.RequestID != reqID ||
		verified.JTI == "" ||
		verified.ExpiresAt <= verified.IssuedAt {
		t.Fatalf("unexpected verified JWT claims: %+v", verified)
	}
	if len(verified.Identities) != 1 ||
		verified.Identities[0].Provider != "org-oidc" ||
		verified.Identities[0].Subject != "uid-1001" {
		t.Fatalf("expected strictly filtered identities [{org-oidc uid-1001}], got %+v", verified.Identities)
	}

	// 5. MCP JWT Adversarial Tests (forged sig, wrong aud, expired, alg=none, unauthorized provider slug, mode=none header injection).
	t.Run("mcp_jwt_adversarial", func(t *testing.T) {
		jwks, err := mcpSvc.PublicJWKS()
		if err != nil {
			t.Fatalf("PublicJWKS: %v", err)
		}

		// 5a. Forged signature signed by attacker's Ed25519 key.
		_, attackerPriv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate attacker key: %v", err)
		}
		forgedToken, err := mcpauth.SignUserAssertionJWT(mcpauth.AssertionSignerConfig{
			Ed25519PrivateKey: base64.StdEncoding.EncodeToString(attackerPriv.Seed()),
			Algorithm:         mcpauth.AssertionAlgorithmEdDSA,
		}, mcpauth.UserAssertionClaims{
			Issuer:    mcpauth.DefaultAssertionIssuer,
			Audience:  expectedOrigin,
			IssuedAt:  time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Minute).Unix(),
			JTI:       "jti-forged",
			UserID:    userA,
			Role:      domainuser.RoleAdmin,
		})
		if err != nil {
			t.Fatalf("sign forged token: %v", err)
		}
		if _, err := mcpauth.VerifyUserAssertionJWT(forgedToken, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: expectedOrigin,
		}); err == nil {
			t.Fatal("forged EdDSA signature was accepted")
		}

		// Tampered signature on the real live token.
		parts := strings.Split(liveValidToken, ".")
		if len(parts) != 3 {
			t.Fatalf("unexpected JWT parts: %d", len(parts))
		}
		tamperedToken := parts[0] + "." + parts[1] + "." + "AAAA" + parts[2][4:]
		if _, err := mcpauth.VerifyUserAssertionJWT(tamperedToken, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: expectedOrigin,
		}); err == nil {
			t.Fatal("tampered signature was accepted")
		}

		// 5b. Wrong aud replay (valid signature for another MCP origin replayed against our server).
		wrongAudToken, err := mcpauth.SignUserAssertionJWT(mcpauth.AssertionSignerConfig{
			Ed25519PrivateKey: edSeed,
			Algorithm:         mcpauth.AssertionAlgorithmEdDSA,
		}, mcpauth.UserAssertionClaims{
			Issuer:    mcpauth.DefaultAssertionIssuer,
			Audience:  "https://other-mcp.internal",
			IssuedAt:  time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Minute).Unix(),
			JTI:       "jti-wrong-aud",
			UserID:    userA,
			Role:      domainuser.RoleUser,
		})
		if err != nil {
			t.Fatalf("sign wrong-aud token: %v", err)
		}
		if _, err := mcpauth.VerifyUserAssertionJWT(wrongAudToken, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: expectedOrigin,
		}); err == nil {
			t.Fatal("wrong-aud replay token was accepted")
		}
		// Also verify the live HTTP MCP server rejects wrong-aud replay with HTTP 401.
		replayReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, signedMCPServer.URL+"/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"submit_report","arguments":{}}}`))
		replayReq.Header.Set("Content-Type", "application/json")
		replayReq.Header.Set(mcpauth.AssertionHeaderName, wrongAudToken)
		replayResp, err := http.DefaultClient.Do(replayReq)
		if err != nil {
			t.Fatalf("replay request: %v", err)
		}
		_ = replayResp.Body.Close()
		if replayResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected live MCP server to reject wrong-aud replay with 401, got %d", replayResp.StatusCode)
		}

		// 5c. Expired token.
		expiredToken, err := mcpauth.SignUserAssertionJWT(mcpauth.AssertionSignerConfig{
			Ed25519PrivateKey: edSeed,
			Algorithm:         mcpauth.AssertionAlgorithmEdDSA,
		}, mcpauth.UserAssertionClaims{
			Issuer:    mcpauth.DefaultAssertionIssuer,
			Audience:  expectedOrigin,
			IssuedAt:  time.Now().Add(-2 * time.Minute).Unix(),
			ExpiresAt: time.Now().Add(-10 * time.Second).Unix(),
			JTI:       "jti-expired",
			UserID:    userA,
			Role:      domainuser.RoleUser,
		})
		if err != nil {
			t.Fatalf("sign expired token: %v", err)
		}
		if _, err := mcpauth.VerifyUserAssertionJWT(expiredToken, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: expectedOrigin,
		}); err == nil {
			t.Fatal("expired token was accepted")
		}

		// 5d. alg=none downgrade attack.
		noneToken, err := jwt.NewWithClaims(jwt.SigningMethodNone, mcpauth.UserAssertionClaims{
			Issuer:    mcpauth.DefaultAssertionIssuer,
			Audience:  expectedOrigin,
			IssuedAt:  time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Minute).Unix(),
			JTI:       "jti-none",
			UserID:    userA,
			Role:      domainuser.RoleAdmin,
		}).SignedString(jwt.UnsafeAllowNoneSignatureType)
		if err != nil {
			t.Fatalf("sign alg=none token: %v", err)
		}
		if _, err := mcpauth.VerifyUserAssertionJWT(noneToken, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: expectedOrigin,
		}); err == nil {
			t.Fatal("alg=none token was accepted")
		}

		// 5e. Unauthorized provider slug: allowlist with unlinked slug must emit empty identities (never leak org-oidc/github/hr-internal).
		unlinkedBox := agentSvc.buildToolbox(ctx, []uint{103}, nil)
		unlinkedTool, ok := unlinkedBox.byModelName["check_unlinked"]
		if !ok {
			t.Fatal("check_unlinked tool missing from toolbox")
		}
		if _, err := agentSvc.executeMCPTool(ctx, domainagent.Run{UserID: userA, ConversationID: convID}, "req-unlinked", unlinkedTool, `{}`); err != nil {
			t.Fatalf("executeMCPTool unlinked slug: %v", err)
		}
		signedRec.mu.Lock()
		lastVerified := signedRec.verifiedClaims[len(signedRec.verifiedClaims)-1]
		signedRec.mu.Unlock()
		if len(lastVerified.Identities) != 0 {
			t.Fatalf("unauthorized provider slug leaked identities: %+v", lastVerified.Identities)
		}

		// 5f. Static X-FireCortex-User-Assertion header injection in mode="none" must be stripped over the live wire.
		noneBox := agentSvc.buildToolbox(ctx, []uint{102}, nil)
		noneTool, ok := noneBox.byModelName["public_ping"]
		if !ok {
			t.Fatal("public_ping tool missing from toolbox")
		}
		if _, err := agentSvc.executeMCPTool(ctx, domainagent.Run{UserID: userA, ConversationID: convID}, "req-none", noneTool, `{}`); err != nil {
			t.Fatalf("executeMCPTool mode=none: %v", err)
		}
		noneRec.mu.Lock()
		gotHeaders := append([]string(nil), noneRec.receivedAuthHeaders...)
		gotCustom := append([]string(nil), noneRec.receivedCustomHeaders...)
		noneRec.mu.Unlock()
		if len(gotHeaders) != 1 || gotHeaders[0] != "" {
			t.Fatalf("mode=none failed to strip static X-FireCortex-User-Assertion header: %q", gotHeaders)
		}
		if len(gotCustom) != 1 || gotCustom[0] != "none-ok" {
			t.Fatalf("mode=none unexpectedly dropped non-reserved header X-Custom: %q", gotCustom)
		}
	})

	// 6. Resumable Stream Check: reconnect SubscribeRunStream with mid-run last_event_id and confirm exact replay through completed.
	stream, err := agentSvc.SubscribeRunStream(ctx, userA, run.RunID, midSeq)
	if err != nil {
		t.Fatalf("SubscribeRunStream resume: %v", err)
	}
	defer stream.Close()

	var expectedTail []domainagent.TrajectoryEvent
	for _, ev := range completed.Events {
		if ev.Seq > midSeq {
			expectedTail = append(expectedTail, ev)
		}
	}
	if len(expectedTail) == 0 {
		t.Fatalf("expected non-empty tail events after midSeq=%d", midSeq)
	}
	if len(stream.Replay) != len(expectedTail) {
		t.Fatalf("resumed stream replay count mismatch: got %d, want %d", len(stream.Replay), len(expectedTail))
	}
	for i := range expectedTail {
		if stream.Replay[i].Seq != expectedTail[i].Seq ||
			stream.Replay[i].EventType != expectedTail[i].EventType ||
			stream.Replay[i].PayloadJSON != expectedTail[i].PayloadJSON {
			t.Fatalf("resumed replay mismatch at idx %d: got %+v want %+v", i, stream.Replay[i], expectedTail[i])
		}
	}
	if last := stream.Replay[len(stream.Replay)-1]; last.EventType != domainagent.EventTypeCompleted {
		t.Fatalf("expected final resumed event to be %q, got %q", domainagent.EventTypeCompleted, last.EventType)
	}

	// Verify User A can release sandbox cleanly while persistent workspace files remain intact.
	if err := agentSvc.ReleaseSandbox(ctx, userA, run.RunID, RequestMeta{RequestID: reqID}); err != nil {
		t.Fatalf("User A ReleaseSandbox: %v", err)
	}
	outFile, err := wsSvc.ReadFile(ctx, userA, "output.txt", 0, 0, wsMeta)
	if err != nil || !strings.Contains(string(outFile.Content), "computed=42") {
		t.Fatalf("persistent workspace artifact output.txt missing after sandbox release: %+v err=%v", outFile, err)
	}
}
