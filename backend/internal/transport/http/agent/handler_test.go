package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appagent "github.com/lieyanc/FireCortex/backend/internal/application/agent"
	"github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/cache/memory"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/token"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/lifecycle"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
	"go.uber.org/zap"
)

const agentTestSecret = "agent-http-test-jwt-secret"

type memAgentRepo struct {
	mu        sync.Mutex
	nextID    uint
	runs      map[string]*domainagent.Run
	events    map[string][]domainagent.TrajectoryEvent
	approvals map[string]*domainagent.Approval
}

func newMemAgentRepo() *memAgentRepo {
	return &memAgentRepo{
		runs:      make(map[string]*domainagent.Run),
		events:    make(map[string][]domainagent.TrajectoryEvent),
		approvals: make(map[string]*domainagent.Approval),
	}
}

func (r *memAgentRepo) CreateRun(_ context.Context, run *domainagent.Run) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	cp := *run
	cp.ID = r.nextID
	r.runs[cp.RunID] = &cp
	*run = cp
	return nil
}

func (r *memAgentRepo) GetRunByRunID(_ context.Context, userID uint, runID string) (*domainagent.Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[runID]
	if !ok || run.UserID != userID {
		return nil, repository.ErrNotFound
	}
	cp := *run
	return &cp, nil
}

func (r *memAgentRepo) ListRuns(_ context.Context, filter repository.AgentRunListFilter, _, _ int) ([]domainagent.Run, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domainagent.Run
	for _, run := range r.runs {
		if run.UserID == filter.UserID {
			out = append(out, *run)
		}
	}
	return out, int64(len(out)), nil
}

func (r *memAgentRepo) UpdateRun(_ context.Context, runID string, update repository.AgentRunUpdate) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[runID]
	if !ok {
		return repository.ErrNotFound
	}
	if update.Status != nil {
		run.Status = *update.Status
	}
	if update.FinalOutput != nil {
		run.FinalOutput = *update.FinalOutput
	}
	if update.StepCount != nil {
		run.StepCount = *update.StepCount
	}
	if update.ErrorMessage != nil {
		run.ErrorMessage = *update.ErrorMessage
	}
	if update.CompletedAt != nil {
		t := *update.CompletedAt
		run.CompletedAt = &t
	}
	return nil
}

func (r *memAgentRepo) AppendTrajectoryEvent(_ context.Context, runID string, eventType string, payloadJSON string) (*domainagent.TrajectoryEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	ev := domainagent.TrajectoryEvent{
		ID:          r.nextID,
		RunID:       runID,
		Seq:         int64(len(r.events[runID]) + 1),
		EventType:   eventType,
		PayloadJSON: payloadJSON,
		CreatedAt:   time.Now().UTC(),
	}
	r.events[runID] = append(r.events[runID], ev)
	return &ev, nil
}

func (r *memAgentRepo) ListTrajectoryEvents(_ context.Context, runID string, afterSeq int64, _ int) ([]domainagent.TrajectoryEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domainagent.TrajectoryEvent
	for _, ev := range r.events[runID] {
		if ev.Seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (r *memAgentRepo) CreateApproval(_ context.Context, apr *domainagent.Approval) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	cp := *apr
	cp.ID = r.nextID
	r.approvals[cp.ApprovalID] = &cp
	*apr = cp
	return nil
}

func (r *memAgentRepo) GetApprovalByID(_ context.Context, userID uint, approvalID string) (*domainagent.Approval, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	apr, ok := r.approvals[approvalID]
	if !ok || apr.UserID != userID {
		return nil, repository.ErrNotFound
	}
	cp := *apr
	return &cp, nil
}

func (r *memAgentRepo) ListApprovals(_ context.Context, filter repository.AgentApprovalListFilter, _, _ int) ([]domainagent.Approval, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domainagent.Approval
	for _, apr := range r.approvals {
		if apr.UserID != filter.UserID {
			continue
		}
		if filter.RunID != "" && apr.RunID != filter.RunID {
			continue
		}
		if filter.Status != "" && apr.Status != filter.Status {
			continue
		}
		out = append(out, *apr)
	}
	return out, int64(len(out)), nil
}

func (r *memAgentRepo) ResolveApproval(_ context.Context, userID uint, approvalID string, status string, note string, decidedBy uint, decidedAt time.Time) (*domainagent.Approval, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	apr, ok := r.approvals[approvalID]
	if !ok || apr.UserID != userID {
		return nil, false, repository.ErrNotFound
	}
	if apr.Status != domainagent.ApprovalStatusPending {
		cp := *apr
		return &cp, false, nil
	}
	apr.Status = status
	apr.DecisionNote = note
	apr.DecidedBy = decidedBy
	t := decidedAt
	apr.DecidedAt = &t
	cp := *apr
	return &cp, true, nil
}

func (r *memAgentRepo) ExpirePendingApproval(_ context.Context, approvalID string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	apr, ok := r.approvals[approvalID]
	if !ok || apr.Status != domainagent.ApprovalStatusPending {
		return false, nil
	}
	apr.Status = domainagent.ApprovalStatusExpired
	t := now
	apr.DecidedAt = &t
	return true, nil
}

type noopWS struct{}

func (noopWS) ListEntries(context.Context, uint, string, int) (*portworkspace.ListEntriesResult, error) {
	return &portworkspace.ListEntriesResult{}, nil
}
func (noopWS) ReadFile(context.Context, uint, string, int64, int64) (*portworkspace.ReadFileResult, error) {
	return &portworkspace.ReadFileResult{}, nil
}
func (noopWS) WriteFile(context.Context, uint, string, []byte, bool) (*portworkspace.WriteFileResult, error) {
	return &portworkspace.WriteFileResult{}, nil
}
func (noopWS) DeleteEntry(context.Context, uint, string, bool) error { return nil }
func (noopWS) MoveEntry(context.Context, uint, string, string) (*portworkspace.MoveEntryResult, error) {
	return &portworkspace.MoveEntryResult{}, nil
}
func (noopWS) SearchFiles(context.Context, uint, string, string, int) (*portworkspace.SearchResult, error) {
	return &portworkspace.SearchResult{}, nil
}
func (noopWS) GetQuota(context.Context, uint) (*portworkspace.Quota, error) {
	return &portworkspace.Quota{}, nil
}

type noopSB struct{}

func (noopSB) Exec(context.Context, portsandbox.ExecRequest) (*portsandbox.ExecResponse, error) {
	return &portsandbox.ExecResponse{}, nil
}
func (noopSB) ExecStream(context.Context, portsandbox.ExecRequest, func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
	return &portsandbox.ExecResponse{SandboxID: "sb-1", ExitCode: 0}, nil
}
func (noopSB) ReleaseSession(context.Context, uint, string) error { return nil }
func (noopSB) Stats(context.Context) (*portsandbox.Stats, error) {
	return &portsandbox.Stats{Runtime: "gvisor", WarmPoolCount: 4, MaxSandboxes: 32}, nil
}
func (noopSB) Health(context.Context) error { return nil }

type stubRouter struct{}

func (stubRouter) ResolveRoute(_ context.Context, _ channel.ResolveRouteInput) (*channel.ResolvedRoute, error) {
	return &channel.ResolvedRoute{PlatformModelName: "test-model", Protocol: llm.AdapterOpenAIChatCompletions}, nil
}
func (r stubRouter) ResolveDefaultRoute(ctx context.Context, in channel.ResolveRouteInput) (*channel.ResolvedRoute, error) {
	return r.ResolveRoute(ctx, in)
}
func (stubRouter) MarkRouteFailure(context.Context, *channel.ResolvedRoute, error) {}
func (stubRouter) MarkRouteSuccess(context.Context, *channel.ResolvedRoute)        {}

type stubLLM struct {
	mu   sync.Mutex
	step int
}

func (l *stubLLM) Generate(ctx context.Context, r llm.RouteConfig, in llm.GenerateInput) (*llm.GenerateOutput, error) {
	return l.GenerateStream(ctx, r, in, nil)
}

func (l *stubLLM) GenerateStream(_ context.Context, _ llm.RouteConfig, _ llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
	l.mu.Lock()
	l.step++
	cur := l.step
	l.mu.Unlock()
	if cur == 1 {
		return &llm.GenerateOutput{
			ToolCalls: []llm.ToolCall{{ToolCallID: "tc-sh", ToolName: "shell_exec", ArgumentsJSON: `{"command":"echo ok"}`}},
		}, nil
	}
	if onEvent != nil {
		_ = onEvent(llm.GenerateStreamEvent{Delta: "All done."})
	}
	return &llm.GenerateOutput{Text: "All done."}, nil
}

func makeJWT(t *testing.T, userID uint, role string) string {
	t.Helper()
	tok, err := token.GenerateWithClaims(token.GenerateClaimsInput{
		Secret:    agentTestSecret,
		UserID:    userID,
		Username:  "u",
		Role:      role,
		SessionID: "s",
		TokenID:   "t",
		TokenType: "access",
		TTL:       time.Minute,
	})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return tok
}

func TestAgentHTTPLifecycleSSEResumeCrossTenantAndAdminStats(t *testing.T) {
	gin.SetMode(gin.TestMode)
	runtimeCfg := config.NewRuntime(config.Config{
		JWTSecret:                      agentTestSecret,
		AgentRuntimeEnabled:            true,
		AgentRuntimeSandboxdEndpoint:   "unix:///tmp/mock.sock",
		AgentRuntimeHITLTimeoutSeconds: 10,
	})
	repo := newMemAgentRepo()
	bus := memory.NewAgentTrajectoryBus()
	svc := appagent.NewService(appagent.Dependencies{
		Config:          runtimeCfg,
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: noopWS{},
		SandboxClient:   noopSB{},
		RouteResolver:   stubRouter{},
		LLMClient:       &stubLLM{},
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	mod := NewModule(NewHandler(svc, lifecycle.NewShutdown()))
	engine := gin.New()
	api := engine.Group("/api/v1")
	api.Use(middleware.AuthMiddleware(agentTestSecret, nil))
	mod.RegisterRoutes(api, middleware.NewFeatureGate(runtimeCfg))
	adminGroup := api.Group("/admin", middleware.AdminOnly())
	mod.RegisterAdminRoutes(adminGroup)

	user1Tok := makeJWT(t, 1, domainuser.RoleUser)
	user2Tok := makeJWT(t, 2, domainuser.RoleUser)
	adminTok := makeJWT(t, 100, domainuser.RoleAdmin)

	// Start a run requiring HITL on shell_exec.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/runs", strings.NewReader(`{"prompt":"test task","requireApprovalTools":["shell_exec"]}`))
	req.Header.Set("Authorization", "Bearer "+user1Tok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /agent/runs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var startResp struct {
		Data AgentRunResponse `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	runID := startResp.Data.RunID
	if runID == "" {
		t.Fatalf("missing runId in response: %s", rec.Body.String())
	}

	// Wait until approval is pending.
	var approvalID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/agent/approvals?status=pending", nil)
		listReq.Header.Set("Authorization", "Bearer "+user1Tok)
		listRec := httptest.NewRecorder()
		engine.ServeHTTP(listRec, listReq)
		var aprResp struct {
			Data AgentApprovalPageData `json:"data"`
		}
		_ = json.Unmarshal(listRec.Body.Bytes(), &aprResp)
		if len(aprResp.Data.Results) > 0 {
			approvalID = aprResp.Data.Results[0].ApprovalID
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if approvalID == "" {
		t.Fatal("timed out waiting for pending approval")
	}

	// Cross-tenant: User 2 MUST get 404 for User 1's run, stream, cancel, and approval decision!
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/agent/runs/" + runID, ""},
		{http.MethodGet, "/api/v1/agent/runs/" + runID + "/stream", ""},
		{http.MethodPost, "/api/v1/agent/runs/" + runID + "/cancel", ""},
		{http.MethodPost, "/api/v1/agent/runs/" + runID + "/release-sandbox", ""},
		{http.MethodPost, "/api/v1/agent/approvals/" + approvalID + "/decision", `{"approved":true}`},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+user2Tok)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("cross-tenant %s %s expected 404, got %d body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// User 1 approves with note (also verifies approved: false/true pointer binding).
	decReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/approvals/"+approvalID+"/decision", strings.NewReader(`{"approved":true,"note":"ok"}`))
	decReq.Header.Set("Authorization", "Bearer "+user1Tok)
	decReq.Header.Set("Content-Type", "application/json")
	decRec := httptest.NewRecorder()
	engine.ServeHTTP(decRec, decReq)
	if decRec.Code != http.StatusOK {
		t.Fatalf("POST decision status=%d body=%s", decRec.Code, decRec.Body.String())
	}

	// Wait for completion.
	deadline = time.Now().Add(3 * time.Second)
	var detailResp struct {
		Data AgentRunDetailResponse `json:"data"`
	}
	for time.Now().Before(deadline) {
		getReq := httptest.NewRequest(http.MethodGet, "/api/v1/agent/runs/"+runID, nil)
		getReq.Header.Set("Authorization", "Bearer "+user1Tok)
		getRec := httptest.NewRecorder()
		engine.ServeHTTP(getRec, getReq)
		_ = json.Unmarshal(getRec.Body.Bytes(), &detailResp)
		if detailResp.Data.Run.Status == domainagent.RunStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if detailResp.Data.Run.Status != domainagent.RunStatusCompleted {
		t.Fatalf("expected completed run, got %+v", detailResp.Data.Run)
	}

	// Verify SSE resume via Last-Event-ID header only emits events after seq 2.
	sseReq := httptest.NewRequest(http.MethodGet, "/api/v1/agent/runs/"+runID+"/stream", nil)
	sseReq.Header.Set("Authorization", "Bearer "+user1Tok)
	sseReq.Header.Set("Last-Event-ID", "2")
	sseRec := httptest.NewRecorder()
	engine.ServeHTTP(sseRec, sseReq)
	if sseRec.Code != http.StatusOK || !strings.HasPrefix(sseRec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE stream status=%d ct=%q", sseRec.Code, sseRec.Header().Get("Content-Type"))
	}
	sseBody := sseRec.Body.String()
	if strings.Contains(sseBody, "id: 1\n") || strings.Contains(sseBody, "id: 2\n") {
		t.Fatalf("SSE resume must not replay events <= Last-Event-ID: %s", sseBody)
	}
	if !strings.Contains(sseBody, "id: 3\n") || !strings.Contains(sseBody, "event: completed\n") {
		t.Fatalf("SSE resume missing expected events: %s", sseBody)
	}

	// Verify admin stats endpoint: 403 for regular user, 200 for admin.
	userStatsReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/agent-runtime/stats", nil)
	userStatsReq.Header.Set("Authorization", "Bearer "+user1Tok)
	userStatsRec := httptest.NewRecorder()
	engine.ServeHTTP(userStatsRec, userStatsReq)
	if userStatsRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin stats expected 403, got %d", userStatsRec.Code)
	}

	adminStatsReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/agent-runtime/stats", nil)
	adminStatsReq.Header.Set("Authorization", "Bearer "+adminTok)
	adminStatsRec := httptest.NewRecorder()
	engine.ServeHTTP(adminStatsRec, adminStatsReq)
	if adminStatsRec.Code != http.StatusOK || !strings.Contains(adminStatsRec.Body.String(), `"healthy":true`) || !strings.Contains(adminStatsRec.Body.String(), `"runtime":"gvisor"`) {
		t.Fatalf("admin stats unexpected: status=%d body=%s", adminStatsRec.Code, adminStatsRec.Body.String())
	}
}
