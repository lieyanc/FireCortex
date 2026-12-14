package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/cache/memory"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	portmcp "github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
	"go.uber.org/zap"
)

type fakeAgentUserAssertionLookup struct {
	user          *domainuser.User
	userErr       error
	providers     []domainuser.IdentityProvider
	providersErr  error
	identities    map[uint][]domainuser.UserIdentity
	identitiesErr error
	getByIDCalls  int
	listIDCalls   int
	listProvCalls int
}

func (s *fakeAgentUserAssertionLookup) GetByID(context.Context, uint) (*domainuser.User, error) {
	s.getByIDCalls++
	return s.user, s.userErr
}

func (s *fakeAgentUserAssertionLookup) ListIdentityProviders(context.Context, bool) ([]domainuser.IdentityProvider, error) {
	s.listProvCalls++
	return s.providers, s.providersErr
}

func (s *fakeAgentUserAssertionLookup) ListUserIdentitiesByUserIDs(context.Context, []uint) (map[uint][]domainuser.UserIdentity, error) {
	s.listIDCalls++
	return s.identities, s.identitiesErr
}

type multiServerMCPRepo struct {
	tools   []domainmcp.Tool
	servers map[uint]*domainmcp.Server
}

func (m *multiServerMCPRepo) ListToolsByIDs(_ context.Context, _ []uint) ([]domainmcp.Tool, error) {
	return m.tools, nil
}

func (m *multiServerMCPRepo) GetServer(_ context.Context, serverID uint) (*domainmcp.Server, error) {
	return m.servers[serverID], nil
}

type capturingAgentMCPCaller struct {
	mu       sync.Mutex
	calls    int
	failures int
	lastCfg  portmcp.CallConfig
	lastIn   portmcp.CallInput
	attempts []portmcp.CallConfig
	output   string
}

func (c *capturingAgentMCPCaller) CallTool(_ context.Context, cfg portmcp.CallConfig, input portmcp.CallInput) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	clonedHeaders := make(map[string]string, len(cfg.Headers))
	for k, v := range cfg.Headers {
		clonedHeaders[k] = v
	}
	cfgCopy := cfg
	cfgCopy.Headers = clonedHeaders
	c.lastCfg = cfgCopy
	c.lastIn = input
	c.attempts = append(c.attempts, cfgCopy)
	if c.calls <= c.failures {
		return "", errors.New("transient mcp failure")
	}
	if c.output != "" {
		return c.output, nil
	}
	return `{"ok":true}`, nil
}

func generateAgentAssertionSeed(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Seed())
}

func TestMCPToolRequiresApprovalFlagAutomaticallyTriggersHITL(t *testing.T) {
	repo := newFakeAgentRepo()
	bus := memory.NewAgentTrajectoryBus()
	mcpCaller := &capturingAgentMCPCaller{output: `{"deleted":true}`}
	mcpRepo := &fakeMCPRepo{
		server: &domainmcp.Server{
			ID:      1,
			Name:    "campus",
			BaseURL: "https://mcp.example.test",
			Status:  "active",
		},
		tools: []domainmcp.Tool{
			{
				ID:               10,
				ServerID:         1,
				Name:             "delete_record",
				Description:      "Delete a campus record",
				Status:           "active",
				RequiresApproval: true,
				InputSchemaJSON:  `{"type":"object"}`,
			},
		},
	}
	llmStub := &scriptedLLM{
		handler: func(step int, _ llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			if step == 1 {
				return &llm.GenerateOutput{
					ToolCalls: []llm.ToolCall{
						{ToolCallID: "call-del", ToolName: "delete_record", ArgumentsJSON: `{"id":"rec-1"}`},
					},
				}, nil
			}
			return &llm.GenerateOutput{Text: "Record deleted after approval."}, nil
		},
	}

	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(15),
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   &fakeSandboxClient{},
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		MCPRepository:   mcpRepo,
		MCPClient:       mcpCaller,
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	// Note: RequireApprovalTools is intentionally empty; tool.RequiresApproval=true alone must trigger HITL.
	run, err := svc.StartRun(context.Background(), StartRunInput{
		UserID:  19,
		Prompt:  "Delete record rec-1",
		ToolIDs: []uint{10},
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	waiting := waitForRunStatus(t, svc, 19, run.RunID, domainagent.RunStatusWaitingApproval, 3*time.Second)
	if len(waiting.PendingApprovals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d", len(waiting.PendingApprovals))
	}
	apr := waiting.PendingApprovals[0]
	if apr.ToolName != "delete_record" || apr.ToolSource != domainagent.ToolSourceMCP || apr.RiskLevel != domainagent.RiskLevelHigh {
		t.Fatalf("unexpected pending approval metadata: %+v", apr)
	}
	mcpCaller.mu.Lock()
	callsBeforeApproval := mcpCaller.calls
	mcpCaller.mu.Unlock()
	if callsBeforeApproval != 0 {
		t.Fatalf("MCP tool must not execute before approval; calls=%d", callsBeforeApproval)
	}

	if _, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
		UserID:     19,
		ApprovalID: apr.ApprovalID,
		Approved:   true,
		Note:       "Confirmed deletion",
	}); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}

	completed := waitForRunStatus(t, svc, 19, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)
	mcpCaller.mu.Lock()
	callsAfterApproval := mcpCaller.calls
	mcpCaller.mu.Unlock()
	if callsAfterApproval != 1 || completed.Run.FinalOutput != "Record deleted after approval." {
		t.Fatalf("expected 1 MCP call after approval, got calls=%d output=%q", callsAfterApproval, completed.Run.FinalOutput)
	}
}

func TestAgentMCPCallAttachesSignedJWTEdDSAFilteredIdentitiesAndRequestTimeout(t *testing.T) {
	seed := generateAgentAssertionSeed(t)
	jwks, err := mcpauth.PublicJWKS(seed)
	if err != nil {
		t.Fatalf("PublicJWKS: %v", err)
	}

	repo := newFakeAgentRepo()
	mcpCaller := &capturingAgentMCPCaller{output: `{"schedule":"Mon 09:00"}`}
	lookup := &fakeAgentUserAssertionLookup{
		user: &domainuser.User{ID: 1024, Role: domainuser.RoleUser},
		providers: []domainuser.IdentityProvider{
			{ID: 10, Slug: "campus-oidc"},
			{ID: 20, Slug: "github"},
			{ID: 30, Slug: "corp-oauth"},
		},
		identities: map[uint][]domainuser.UserIdentity{
			1024: {
				{UserID: 1024, ProviderID: 10, ProviderSubject: "2023001234"},
				{UserID: 1024, ProviderID: 20, ProviderSubject: "gh-secret-user"},
				{UserID: 1024, ProviderID: 30, ProviderSubject: "corp-emp-99"},
			},
		},
	}
	mcpRepo := &multiServerMCPRepo{
		servers: map[uint]*domainmcp.Server{
			10: {
				ID:                         10,
				Name:                       "campus",
				BaseURL:                    "https://campus-mcp.internal:8443/v1/mcp",
				Status:                     "active",
				HeadersJSON:                `{"X-Static":"keep","x-firecortex-user-assertion":"spoofed-value"}`,
				UserAssertionMode:          domainmcp.UserAssertionModeSignedJWT,
				UserAssertionAudience:      "", // defaults to URL origin
				UserAssertionProviderSlugs: []string{"campus-oidc"},
				RequestTimeoutMS:           45000,
			},
			20: {
				ID:                20,
				Name:              "default-timeout",
				BaseURL:           "https://default-mcp.internal/mcp",
				Status:            "active",
				UserAssertionMode: domainmcp.UserAssertionModeNone,
				RequestTimeoutMS:  0,
			},
		},
		tools: []domainmcp.Tool{
			{ID: 1, ServerID: 10, Name: "campus_schedule", Status: "active", InputSchemaJSON: `{}`},
			{ID: 2, ServerID: 20, Name: "public_status", Status: "active", InputSchemaJSON: `{}`},
		},
	}
	llmStub := &scriptedLLM{
		handler: func(step int, _ llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			if step == 1 {
				return &llm.GenerateOutput{
					ToolCalls: []llm.ToolCall{
						{ToolCallID: "call-1", ToolName: "campus_schedule", ArgumentsJSON: `{}`},
					},
				}, nil
			}
			return &llm.GenerateOutput{Text: "Schedule fetched."}, nil
		},
	}

	cfgRuntime := config.NewRuntime(config.Config{
		Env:                                      "dev",
		AgentRuntimeEnabled:                      true,
		AgentRuntimeSandboxdEndpoint:             "unix:///tmp/mock-sandboxd.sock",
		AgentRuntimeMaxSteps:                     5,
		AgentRuntimeDefaultCommandTimeoutSeconds: 30,
		AgentRuntimeHITLTimeoutSeconds:           10,
		MCPEnable:                                true,
		MCPToolTimeoutSeconds:                    12,
		MCPUserAssertionEd25519PrivateKey:        seed,
		MCPUserAssertionTTLSeconds:               90,
	})
	svc := NewService(Dependencies{
		Config:          cfgRuntime,
		Repository:      repo,
		TrajectoryBus:   memory.NewAgentTrajectoryBus(),
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   &fakeSandboxClient{},
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		MCPRepository:   mcpRepo,
		MCPClient:       mcpCaller,
		MCPUserLookup:   lookup,
		Logger:          zap.NewNop(),
	})

	// Check toolbox timeout resolution for both server-override and global fallback.
	toolbox := svc.buildToolbox(t.Context(), []uint{1, 2}, nil)
	if got := toolbox.byModelName["campus_schedule"].mcpBinding.config.TimeoutMS; got != 45000 {
		t.Fatalf("expected server override timeout 45000ms, got %d", got)
	}
	if got := toolbox.byModelName["public_status"].mcpBinding.config.TimeoutMS; got != 12000 {
		t.Fatalf("expected global fallback timeout 12000ms, got %d", got)
	}

	svc.Start(context.Background())
	defer svc.Close()

	run, err := svc.StartRun(context.Background(), StartRunInput{
		UserID:         1024,
		ConversationID: 8842,
		Prompt:         "Check my schedule",
		ToolIDs:        []uint{1, 2},
		Meta:           RequestMeta{RequestID: "req_agent_01"},
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	waitForRunStatus(t, svc, 1024, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)

	mcpCaller.mu.Lock()
	capturedCfg := mcpCaller.lastCfg
	capturedIn := mcpCaller.lastIn
	mcpCaller.mu.Unlock()

	if capturedCfg.TimeoutMS != 45000 {
		t.Fatalf("expected call config timeout 45000ms, got %d", capturedCfg.TimeoutMS)
	}
	if capturedIn.RequestID != "req_agent_01" || capturedIn.ConversationID != 8842 || capturedIn.UserID != 1024 {
		t.Fatalf("unexpected MCP call input: %+v", capturedIn)
	}
	token := capturedCfg.Headers[mcpauth.AssertionHeaderName]
	if token == "" || token == "spoofed-value" {
		t.Fatalf("expected freshly signed assertion header, got %q", token)
	}
	if _, leaked := capturedCfg.Headers["x-firecortex-user-assertion"]; leaked {
		t.Fatalf("expected case-insensitive spoofed header stripped: %#v", capturedCfg.Headers)
	}
	if capturedCfg.Headers["X-Static"] != "keep" {
		t.Fatalf("expected X-Static header preserved: %#v", capturedCfg.Headers)
	}

	claims, err := mcpauth.VerifyUserAssertionJWT(token, mcpauth.AssertionVerifyOptions{
		JWKS:             &jwks,
		ExpectedIssuer:   mcpauth.DefaultAssertionIssuer,
		ExpectedAudience: "https://campus-mcp.internal:8443",
	})
	if err != nil {
		t.Fatalf("VerifyUserAssertionJWT failed: %v", err)
	}
	if claims.UserID != 1024 || claims.Role != "user" || claims.ConversationID != 8842 || claims.RequestID != "req_agent_01" || claims.JTI == "" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if ttl := claims.ExpiresAt - claims.IssuedAt; ttl != 90 {
		t.Fatalf("expected configured TTL 90s, got %ds", ttl)
	}
	if len(claims.Identities) != 1 || claims.Identities[0].Provider != "campus-oidc" || claims.Identities[0].Subject != "2023001234" {
		t.Fatalf("expected strictly filtered identities without github/corp leakage, got %#v", claims.Identities)
	}
}

func TestAgentMCPCallHS256FallbackPreservesJTIOnRetryAndSkipsIdentityQueries(t *testing.T) {
	mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`, failures: 1}
	lookup := &fakeAgentUserAssertionLookup{
		user: &domainuser.User{ID: 55, Role: domainuser.RoleAdmin},
	}
	svc := NewService(Dependencies{
		Config: config.NewRuntime(config.Config{
			MCPUserContextSecret: "shared-hs256-secret",
			MCPToolRetryCount:    1,
		}),
		MCPClient:     mcpCaller,
		MCPUserLookup: lookup,
		Logger:        zap.NewNop(),
	})

	tool := resolvedTool{
		modelName: "admin_report",
		rawName:   "admin.report",
		source:    domainagent.ToolSourceMCP,
		mcpBinding: &mcpBinding{
			config: portmcp.CallConfig{
				BaseURL:   "https://mcp.internal/mcp",
				TimeoutMS: 25000,
			},
			toolName: "admin.report",
			userAssertion: mcpUserAssertionConfig{
				mode:          domainmcp.UserAssertionModeSignedJWT,
				audience:      "urn:custom:agent-mcp",
				providerSlugs: nil,
			},
		},
	}

	_, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 55, ConversationID: 12}, "req-hs", tool, `{}`)
	if err != nil {
		t.Fatalf("executeMCPTool failed: %v", err)
	}
	if len(mcpCaller.attempts) != 2 {
		t.Fatalf("expected 2 attempts with retry, got %d", len(mcpCaller.attempts))
	}
	if lookup.getByIDCalls != 1 || lookup.listIDCalls != 0 || lookup.listProvCalls != 0 {
		t.Fatalf("empty allowlist must skip external identity queries: getByID=%d listID=%d listProv=%d",
			lookup.getByIDCalls, lookup.listIDCalls, lookup.listProvCalls)
	}
	firstClaims, err := mcpauth.VerifyUserAssertionJWT(mcpCaller.attempts[0].Headers[mcpauth.AssertionHeaderName], mcpauth.AssertionVerifyOptions{
		SharedSecret:     "shared-hs256-secret",
		ExpectedAudience: "urn:custom:agent-mcp",
	})
	if err != nil {
		t.Fatalf("verify attempt 1 failed: %v", err)
	}
	retryClaims, err := mcpauth.VerifyUserAssertionJWT(mcpCaller.attempts[1].Headers[mcpauth.AssertionHeaderName], mcpauth.AssertionVerifyOptions{
		SharedSecret:     "shared-hs256-secret",
		ExpectedAudience: "urn:custom:agent-mcp",
	})
	if err != nil {
		t.Fatalf("verify attempt 2 failed: %v", err)
	}
	if firstClaims.JTI != retryClaims.JTI {
		t.Fatalf("expected retry to reuse jti %q, got %q", firstClaims.JTI, retryClaims.JTI)
	}
	if firstClaims.ExpiresAt-firstClaims.IssuedAt != int64(mcpauth.DefaultAssertionTTL/time.Second) {
		t.Fatalf("expected default 60s TTL, got %ds", firstClaims.ExpiresAt-firstClaims.IssuedAt)
	}
	if len(firstClaims.Identities) != 0 {
		t.Fatalf("expected empty identities when allowlist is empty, got %#v", firstClaims.Identities)
	}
}

func TestAgentMCPCallModeNoneStripsReservedHeaderAndSkipsLookup(t *testing.T) {
	mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`}
	lookup := &fakeAgentUserAssertionLookup{
		userErr: errors.New("must not be called"),
	}
	svc := NewService(Dependencies{
		Config: config.NewRuntime(config.Config{
			MCPUserContextSecret: "secret",
		}),
		MCPClient:     mcpCaller,
		MCPUserLookup: lookup,
		Logger:        zap.NewNop(),
	})

	baseHeaders := map[string]string{
		"X-Static":                    "keep",
		"x-firecortex-user-assertion": "spoofed-static",
	}
	tool := resolvedTool{
		modelName: "public_weather",
		rawName:   "public.weather",
		source:    domainagent.ToolSourceMCP,
		mcpBinding: &mcpBinding{
			config: portmcp.CallConfig{
				BaseURL: "https://public-mcp.example/mcp",
				Headers: baseHeaders,
			},
			toolName: "public.weather",
			userAssertion: mcpUserAssertionConfig{
				mode: domainmcp.UserAssertionModeNone,
			},
		},
	}

	if _, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 7}, "req-none", tool, `{}`); err != nil {
		t.Fatalf("executeMCPTool mode=none failed: %v", err)
	}
	if lookup.getByIDCalls != 0 || lookup.listIDCalls != 0 || lookup.listProvCalls != 0 {
		t.Fatalf("mode=none must never query user lookup: %+v", lookup)
	}
	for key := range mcpCaller.lastCfg.Headers {
		if strings.EqualFold(key, mcpauth.AssertionHeaderName) {
			t.Fatalf("mode=none must strip reserved assertion header, got %#v", mcpCaller.lastCfg.Headers)
		}
	}
	if mcpCaller.lastCfg.Headers["X-Static"] != "keep" {
		t.Fatalf("expected X-Static header preserved: %#v", mcpCaller.lastCfg.Headers)
	}
	if baseHeaders["x-firecortex-user-assertion"] != "spoofed-static" {
		t.Fatalf("base headers map must not be mutated: %#v", baseHeaders)
	}

	// Empty mode with legacy template placed under the reserved assertion header must also strip it.
	templateHeaders := map[string]string{
		"X-Static":                  "keep",
		mcpauth.AssertionHeaderName: mcpauth.TemplateSignedUserContext,
	}
	tool.mcpBinding.config.Headers = templateHeaders
	tool.mcpBinding.userAssertion.mode = ""
	if _, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 7}, "req-empty", tool, `{}`); err != nil {
		t.Fatalf("executeMCPTool empty mode failed: %v", err)
	}
	for key := range mcpCaller.lastCfg.Headers {
		if strings.EqualFold(key, mcpauth.AssertionHeaderName) {
			t.Fatalf("empty mode must strip reserved assertion header even after template expansion, got %#v", mcpCaller.lastCfg.Headers)
		}
	}
	if templateHeaders[mcpauth.AssertionHeaderName] != mcpauth.TemplateSignedUserContext {
		t.Fatalf("template headers map must not be mutated: %#v", templateHeaders)
	}
}

func TestAgentMCPCallSignedJWTFailsClosed(t *testing.T) {
	t.Run("missing_signing_key", func(t *testing.T) {
		mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`}
		lookup := &fakeAgentUserAssertionLookup{
			user: &domainuser.User{ID: 1, Role: domainuser.RoleUser},
		}
		svc := NewService(Dependencies{
			Config:        config.NewRuntime(config.Config{}),
			MCPClient:     mcpCaller,
			MCPUserLookup: lookup,
			Logger:        zap.NewNop(),
		})
		tool := resolvedTool{
			rawName: "campus.grades",
			source:  domainagent.ToolSourceMCP,
			mcpBinding: &mcpBinding{
				config:   portmcp.CallConfig{BaseURL: "https://campus-mcp.internal/mcp"},
				toolName: "campus.grades",
				userAssertion: mcpUserAssertionConfig{
					mode: domainmcp.UserAssertionModeSignedJWT,
				},
			},
		}
		_, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 1}, "req-1", tool, `{}`)
		if err == nil || !errors.Is(err, mcpauth.ErrAssertionSigningKeyMissing) {
			t.Fatalf("expected ErrAssertionSigningKeyMissing, got %v", err)
		}
		if mcpCaller.calls != 0 {
			t.Fatal("MCP client must not be called when signing key is missing")
		}
		if lookup.getByIDCalls != 0 {
			t.Fatal("user lookup must not run when signing key is missing")
		}
	})

	t.Run("invalid_ed25519_key_never_downgrades_to_hs256", func(t *testing.T) {
		mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`}
		lookup := &fakeAgentUserAssertionLookup{
			user: &domainuser.User{ID: 1, Role: domainuser.RoleUser},
		}
		svc := NewService(Dependencies{
			Config: config.NewRuntime(config.Config{
				MCPUserAssertionEd25519PrivateKey: "not-a-valid-key",
				MCPUserContextSecret:              "fallback-secret",
			}),
			MCPClient:     mcpCaller,
			MCPUserLookup: lookup,
			Logger:        zap.NewNop(),
		})
		tool := resolvedTool{
			rawName: "campus.grades",
			source:  domainagent.ToolSourceMCP,
			mcpBinding: &mcpBinding{
				config:   portmcp.CallConfig{BaseURL: "https://campus-mcp.internal/mcp"},
				toolName: "campus.grades",
				userAssertion: mcpUserAssertionConfig{
					mode: domainmcp.UserAssertionModeSignedJWT,
				},
			},
		}
		_, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 1}, "req-2", tool, `{}`)
		if err == nil || !errors.Is(err, mcpauth.ErrInvalidEd25519PrivateKey) {
			t.Fatalf("expected ErrInvalidEd25519PrivateKey without HS256 downgrade, got %v", err)
		}
		if mcpCaller.calls != 0 {
			t.Fatal("MCP client must not be called when Ed25519 key is invalid")
		}
	})

	t.Run("missing_user_lookup", func(t *testing.T) {
		mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`}
		svc := NewService(Dependencies{
			Config:    config.NewRuntime(config.Config{MCPUserContextSecret: "secret"}),
			MCPClient: mcpCaller,
			Logger:    zap.NewNop(),
		})
		tool := resolvedTool{
			rawName: "campus.grades",
			source:  domainagent.ToolSourceMCP,
			mcpBinding: &mcpBinding{
				config:   portmcp.CallConfig{BaseURL: "https://campus-mcp.internal/mcp"},
				toolName: "campus.grades",
				userAssertion: mcpUserAssertionConfig{
					mode: domainmcp.UserAssertionModeSignedJWT,
				},
			},
		}
		_, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 1}, "req-3", tool, `{}`)
		if err == nil || !strings.Contains(err.Error(), "identity lookup failed") {
			t.Fatalf("expected identity lookup failure, got %v", err)
		}
		if mcpCaller.calls != 0 {
			t.Fatal("MCP client must not be called when user lookup is unconfigured")
		}
	})
}

func TestAgentMCPCallLegacySignedUserContextTemplate(t *testing.T) {
	mcpCaller := &capturingAgentMCPCaller{output: `{"ok":true}`}
	svc := NewService(Dependencies{
		Config:    config.NewRuntime(config.Config{MCPUserContextSecret: "legacy-hmac-secret"}),
		MCPClient: mcpCaller,
		Logger:    zap.NewNop(),
	})

	baseHeaders := map[string]string{
		"X-User-Context": mcpauth.TemplateSignedUserContext,
		"X-Other":        "keep",
	}
	tool := resolvedTool{
		rawName: "legacy.tool",
		source:  domainagent.ToolSourceMCP,
		mcpBinding: &mcpBinding{
			config: portmcp.CallConfig{
				BaseURL: "https://legacy-mcp.internal/mcp",
				Headers: baseHeaders,
			},
			toolName: "legacy.tool",
			userAssertion: mcpUserAssertionConfig{
				mode: domainmcp.UserAssertionModeNone,
			},
		},
	}

	if _, err := svc.executeMCPTool(t.Context(), domainagent.Run{UserID: 42, ConversationID: 77}, "req-legacy", tool, `{}`); err != nil {
		t.Fatalf("executeMCPTool legacy context failed: %v", err)
	}
	signedToken := mcpCaller.lastCfg.Headers["X-User-Context"]
	if signedToken == "" || signedToken == mcpauth.TemplateSignedUserContext {
		t.Fatalf("expected signed legacy user context token, got %q", signedToken)
	}
	parts := strings.Split(signedToken, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		t.Fatalf("expected v1.<payload>.<sig> format, got %q", signedToken)
	}
	mac := hmac.New(sha256.New, []byte("legacy-hmac-secret"))
	mac.Write([]byte(parts[1]))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if parts[2] != expectedSig {
		t.Fatalf("legacy HMAC signature mismatch: got %q want %q", parts[2], expectedSig)
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode legacy payload: %v", err)
	}
	var payload mcpauth.Payload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		t.Fatalf("unmarshal legacy payload: %v", err)
	}
	if payload.UserID != 42 || payload.ConversationID != 77 || payload.RequestID != "req-legacy" || payload.Audience != "https://legacy-mcp.internal/mcp" || payload.JTI == "" {
		t.Fatalf("unexpected legacy payload: %+v", payload)
	}
	if baseHeaders["X-User-Context"] != mcpauth.TemplateSignedUserContext {
		t.Fatalf("base headers map must not be mutated: %#v", baseHeaders)
	}

	// Missing secret fails closed.
	svcNoSecret := NewService(Dependencies{
		Config:    config.NewRuntime(config.Config{}),
		MCPClient: mcpCaller,
		Logger:    zap.NewNop(),
	})
	beforeCalls := mcpCaller.calls
	if _, err := svcNoSecret.executeMCPTool(t.Context(), domainagent.Run{UserID: 42}, "req-legacy-fail", tool, `{}`); err == nil {
		t.Fatal("expected legacy user context without secret to fail closed")
	}
	if mcpCaller.calls != beforeCalls {
		t.Fatal("MCP client must not be called when legacy user context signing fails")
	}
}
