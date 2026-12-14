package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/cache/memory"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	portmcp "github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"go.uber.org/zap"
)

// ── Thread-safe in-memory test fakes ───────────────────────────────────────

type fakeAgentRepo struct {
	mu        sync.Mutex
	nextID    uint
	runs      map[string]*domainagent.Run
	events    map[string][]domainagent.TrajectoryEvent
	approvals map[string]*domainagent.Approval
}

func newFakeAgentRepo() *fakeAgentRepo {
	return &fakeAgentRepo{
		runs:      make(map[string]*domainagent.Run),
		events:    make(map[string][]domainagent.TrajectoryEvent),
		approvals: make(map[string]*domainagent.Approval),
	}
}

func (r *fakeAgentRepo) CreateRun(_ context.Context, run *domainagent.Run) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	cp := *run
	cp.ID = r.nextID
	cp.CreatedAt = time.Now().UTC()
	cp.UpdatedAt = cp.CreatedAt
	r.runs[cp.RunID] = &cp
	*run = cp
	return nil
}

func (r *fakeAgentRepo) GetRunByRunID(_ context.Context, userID uint, runID string) (*domainagent.Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[runID]
	if !ok || run.UserID != userID {
		return nil, repository.ErrNotFound
	}
	cp := *run
	return &cp, nil
}

func (r *fakeAgentRepo) ListRuns(_ context.Context, filter repository.AgentRunListFilter, offset int, limit int) ([]domainagent.Run, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matched []domainagent.Run
	for _, run := range r.runs {
		if run.UserID != filter.UserID {
			continue
		}
		if filter.ConversationID != nil && run.ConversationID != *filter.ConversationID {
			continue
		}
		if filter.Status != "" && run.Status != filter.Status {
			continue
		}
		matched = append(matched, *run)
	}
	total := int64(len(matched))
	if offset >= len(matched) {
		return nil, total, nil
	}
	end := offset + limit
	if limit <= 0 || end > len(matched) {
		end = len(matched)
	}
	return matched[offset:end], total, nil
}

func (r *fakeAgentRepo) UpdateRun(_ context.Context, runID string, update repository.AgentRunUpdate) error {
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
	run.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *fakeAgentRepo) AppendTrajectoryEvent(_ context.Context, runID string, eventType string, payloadJSON string) (*domainagent.TrajectoryEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	list := r.events[runID]
	ev := domainagent.TrajectoryEvent{
		ID:          r.nextID,
		RunID:       runID,
		Seq:         int64(len(list) + 1),
		EventType:   eventType,
		PayloadJSON: payloadJSON,
		CreatedAt:   time.Now().UTC(),
	}
	r.events[runID] = append(list, ev)
	return &ev, nil
}

func (r *fakeAgentRepo) ListTrajectoryEvents(_ context.Context, runID string, afterSeq int64, limit int) ([]domainagent.TrajectoryEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.events[runID]
	var out []domainagent.TrajectoryEvent
	for _, ev := range list {
		if ev.Seq > afterSeq {
			out = append(out, ev)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (r *fakeAgentRepo) CreateApproval(_ context.Context, approval *domainagent.Approval) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	cp := *approval
	cp.ID = r.nextID
	r.approvals[cp.ApprovalID] = &cp
	*approval = cp
	return nil
}

func (r *fakeAgentRepo) GetApprovalByID(_ context.Context, userID uint, approvalID string) (*domainagent.Approval, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	apr, ok := r.approvals[approvalID]
	if !ok || apr.UserID != userID {
		return nil, repository.ErrNotFound
	}
	cp := *apr
	return &cp, nil
}

func (r *fakeAgentRepo) ListApprovals(_ context.Context, filter repository.AgentApprovalListFilter, offset int, limit int) ([]domainagent.Approval, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matched []domainagent.Approval
	for _, apr := range r.approvals {
		if apr.UserID != filter.UserID {
			continue
		}
		if filter.RunID != "" && apr.RunID != filter.RunID {
			continue
		}
		if filter.ConversationID != nil && apr.ConversationID != *filter.ConversationID {
			continue
		}
		if filter.Status != "" && apr.Status != filter.Status {
			continue
		}
		matched = append(matched, *apr)
	}
	total := int64(len(matched))
	if offset >= len(matched) {
		return nil, total, nil
	}
	end := offset + limit
	if limit <= 0 || end > len(matched) {
		end = len(matched)
	}
	return matched[offset:end], total, nil
}

func (r *fakeAgentRepo) ResolveApproval(_ context.Context, userID uint, approvalID string, status string, note string, decidedBy uint, decidedAt time.Time) (*domainagent.Approval, bool, error) {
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
	if apr.ExpiresAt != nil && !apr.ExpiresAt.After(decidedAt) {
		apr.Status = domainagent.ApprovalStatusExpired
		t := decidedAt
		apr.DecidedAt = &t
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

func (r *fakeAgentRepo) ExpirePendingApproval(_ context.Context, approvalID string, now time.Time) (bool, error) {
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

type fakeWorkspaceClient struct {
	mu    sync.Mutex
	files map[string][]byte
}

func newFakeWorkspaceClient() *fakeWorkspaceClient {
	return &fakeWorkspaceClient{files: make(map[string][]byte)}
}

func (w *fakeWorkspaceClient) ListEntries(_ context.Context, _ uint, path string, _ int) (*portworkspace.ListEntriesResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	entries := make([]portworkspace.Entry, 0, len(w.files))
	for p, data := range w.files {
		entries = append(entries, portworkspace.Entry{Name: p, Path: p, Size: int64(len(data)), ModTime: time.Now().UTC()})
	}
	return &portworkspace.ListEntriesResult{Path: path, Entries: entries}, nil
}

func (w *fakeWorkspaceClient) ReadFile(_ context.Context, _ uint, path string, _ int64, _ int64) (*portworkspace.ReadFileResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, ok := w.files[path]
	if !ok {
		return nil, portworkspace.ErrNotFound
	}
	return &portworkspace.ReadFileResult{Path: path, Content: append([]byte(nil), data...), Size: int64(len(data)), MimeType: "text/plain"}, nil
}

func (w *fakeWorkspaceClient) WriteFile(_ context.Context, _ uint, path string, content []byte, _ bool) (*portworkspace.WriteFileResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[path] = append([]byte(nil), content...)
	return &portworkspace.WriteFileResult{Path: path, Size: int64(len(content)), ModTime: time.Now().UTC()}, nil
}

func (w *fakeWorkspaceClient) DeleteEntry(_ context.Context, _ uint, path string, _ bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.files, path)
	return nil
}

func (w *fakeWorkspaceClient) MoveEntry(_ context.Context, _ uint, src string, dst string) (*portworkspace.MoveEntryResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[dst] = w.files[src]
	delete(w.files, src)
	return &portworkspace.MoveEntryResult{Src: src, Dst: dst}, nil
}

func (w *fakeWorkspaceClient) SearchFiles(_ context.Context, _ uint, query string, _ string, _ int) (*portworkspace.SearchResult, error) {
	return &portworkspace.SearchResult{Matches: []portworkspace.SearchMatch{{Path: "notes.txt", Line: 1, Snippet: query}}}, nil
}

func (w *fakeWorkspaceClient) GetQuota(_ context.Context, _ uint) (*portworkspace.Quota, error) {
	return &portworkspace.Quota{UsedBytes: 100, MaxBytes: 10000, UsedInodes: 2, MaxInodes: 1000}, nil
}

type fakeSandboxClient struct {
	execStreamFn func(ctx context.Context, req portsandbox.ExecRequest, onEvent func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error)
	released     []string
	mu           sync.Mutex
}

func (s *fakeSandboxClient) Exec(ctx context.Context, req portsandbox.ExecRequest) (*portsandbox.ExecResponse, error) {
	return s.ExecStream(ctx, req, nil)
}

func (s *fakeSandboxClient) ExecStream(ctx context.Context, req portsandbox.ExecRequest, onEvent func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
	if s.execStreamFn != nil {
		return s.execStreamFn(ctx, req, onEvent)
	}
	if onEvent != nil {
		_ = onEvent(portsandbox.StreamEvent{Type: portsandbox.StreamEventStarted, SandboxID: "sb-test"})
		_ = onEvent(portsandbox.StreamEvent{Type: portsandbox.StreamEventStdout, Chunk: "hello from sandbox\n"})
		_ = onEvent(portsandbox.StreamEvent{Type: portsandbox.StreamEventStderr, Chunk: "stderr notice\n"})
	}
	return &portsandbox.ExecResponse{
		SandboxID:        "sb-test",
		ExitCode:         0,
		Stdout:           "hello from sandbox\n",
		Stderr:           "stderr notice\n",
		DurationMS:       12,
		ChangedArtifacts: []portsandbox.ChangedArtifact{{Path: "out.csv", Action: "created", Size: 64}},
	}, nil
}

func (s *fakeSandboxClient) ReleaseSession(_ context.Context, _ uint, sessionID string) error {
	s.mu.Lock()
	s.released = append(s.released, sessionID)
	s.mu.Unlock()
	return nil
}

func (s *fakeSandboxClient) Stats(_ context.Context) (*portsandbox.Stats, error) {
	return &portsandbox.Stats{Runtime: "dev-local", WarmPoolCount: 2, MaxSandboxes: 10}, nil
}

func (s *fakeSandboxClient) Health(_ context.Context) error {
	return nil
}

type fakeRouteResolver struct{}

func (fakeRouteResolver) ResolveRoute(_ context.Context, input channel.ResolveRouteInput) (*channel.ResolvedRoute, error) {
	name := input.PlatformModelName
	if name == "" {
		name = "gpt-test"
	}
	return &channel.ResolvedRoute{
		PlatformModelName: name,
		Protocol:          llm.AdapterOpenAIChatCompletions,
		UpstreamModel:     name,
		BaseURL:           "https://llm.example.test",
	}, nil
}

func (r fakeRouteResolver) ResolveDefaultRoute(ctx context.Context, input channel.ResolveRouteInput) (*channel.ResolvedRoute, error) {
	return r.ResolveRoute(ctx, input)
}

func (fakeRouteResolver) MarkRouteFailure(context.Context, *channel.ResolvedRoute, error) {}
func (fakeRouteResolver) MarkRouteSuccess(context.Context, *channel.ResolvedRoute)        {}

type scriptedLLM struct {
	mu      sync.Mutex
	step    int
	handler func(step int, input llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error)
}

func (l *scriptedLLM) Generate(ctx context.Context, _ llm.RouteConfig, input llm.GenerateInput) (*llm.GenerateOutput, error) {
	return l.GenerateStream(ctx, llm.RouteConfig{}, input, nil)
}

func (l *scriptedLLM) GenerateStream(_ context.Context, _ llm.RouteConfig, input llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
	l.mu.Lock()
	l.step++
	cur := l.step
	l.mu.Unlock()
	return l.handler(cur, input, onEvent)
}

type fakeMCPRepo struct {
	tools  []domainmcp.Tool
	server *domainmcp.Server
}

func (m *fakeMCPRepo) ListToolsByIDs(_ context.Context, _ []uint) ([]domainmcp.Tool, error) {
	return m.tools, nil
}

func (m *fakeMCPRepo) GetServer(_ context.Context, _ uint) (*domainmcp.Server, error) {
	return m.server, nil
}

type fakeMCPCaller struct {
	calls atomic.Int32
}

func (m *fakeMCPCaller) CallTool(_ context.Context, _ portmcp.CallConfig, input portmcp.CallInput) (string, error) {
	m.calls.Add(1)
	return `{"sent":true,"tool":"` + input.ToolName + `"}`, nil
}

func newTestConfigRuntime(hitlTimeoutSec int) *config.Runtime {
	if hitlTimeoutSec <= 0 {
		hitlTimeoutSec = 10
	}
	return config.NewRuntime(config.Config{
		Env:                                      "dev",
		AgentRuntimeEnabled:                      true,
		AgentRuntimeSandboxdEndpoint:             "unix:///tmp/mock-sandboxd.sock",
		AgentRuntimeMaxSteps:                     10,
		AgentRuntimeDefaultCommandTimeoutSeconds: 30,
		AgentRuntimeHITLTimeoutSeconds:           hitlTimeoutSec,
		MCPEnable:                                true,
		MCPToolTimeoutSeconds:                    10,
	})
}

func waitForRunStatus(t *testing.T, svc *Service, userID uint, runID string, want string, timeout time.Duration) *RunDetail {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		detail, err := svc.GetRunDetail(context.Background(), userID, runID)
		if err == nil && detail.Run.Status == want {
			return detail
		}
		time.Sleep(15 * time.Millisecond)
	}
	detail, _ := svc.GetRunDetail(context.Background(), userID, runID)
	t.Fatalf("timed out waiting for run %s status %q; got %+v", runID, want, detail)
	return nil
}

// ── Tests ──────────────────────────────────────────────────────────────────

func TestMultiStepAgentLoopWithWorkspaceAndShellStreaming(t *testing.T) {
	repo := newFakeAgentRepo()
	bus := memory.NewAgentTrajectoryBus()
	ws := newFakeWorkspaceClient()
	sb := &fakeSandboxClient{}

	llmStub := &scriptedLLM{
		handler: func(step int, input llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			if step == 1 {
				if onEvent != nil {
					_ = onEvent(llm.GenerateStreamEvent{Reasoning: &llm.ReasoningDelta{Text: "Plan: write script and execute"}})
				}
				return &llm.GenerateOutput{
					ToolCalls: []llm.ToolCall{
						{ToolCallID: "tc-1", ToolName: toolWorkspaceWrite, ArgumentsJSON: `{"path":"calc.py","content":"print(2+2)"}`},
						{ToolCallID: "tc-2", ToolName: toolWorkspaceRead, ArgumentsJSON: `{"path":"calc.py"}`},
						{ToolCallID: "tc-3", ToolName: toolShellExec, ArgumentsJSON: `{"command":"python3 calc.py"}`},
					},
				}, nil
			}
			// Verify tool outputs were fed back to the LLM.
			lastMsg := input.Messages[len(input.Messages)-1]
			if lastMsg.Role != "tool" || len(lastMsg.ToolResults) != 3 {
				t.Errorf("expected 3 tool results in follow-up step, got %+v", lastMsg)
			}
			if onEvent != nil {
				_ = onEvent(llm.GenerateStreamEvent{Delta: "Done! "})
				_ = onEvent(llm.GenerateStreamEvent{Delta: "Result written to out.csv."})
			}
			return &llm.GenerateOutput{Text: "Done! Result written to out.csv."}, nil
		},
	}

	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(10),
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: ws,
		SandboxClient:   sb,
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	run, err := svc.StartRun(context.Background(), StartRunInput{
		UserID: 42,
		Prompt: "Write calc.py and run it",
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	detail := waitForRunStatus(t, svc, 42, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)
	if detail.Run.FinalOutput != "Done! Result written to out.csv." || detail.Run.StepCount != 2 {
		t.Fatalf("unexpected run completion: %+v", detail.Run)
	}

	eventTypes := map[string]int{}
	var prevSeq int64
	for _, ev := range detail.Events {
		if ev.Seq != prevSeq+1 {
			t.Fatalf("non-monotonic seq: prev=%d cur=%d", prevSeq, ev.Seq)
		}
		prevSeq = ev.Seq
		eventTypes[ev.EventType]++
	}
	for _, required := range []string{
		domainagent.EventTypePlan,
		domainagent.EventTypeThought,
		domainagent.EventTypeToolCall,
		domainagent.EventTypeToolOutput,
		domainagent.EventTypeTerminalChunk,
		domainagent.EventTypeArtifactChanged,
		domainagent.EventTypeMessageDelta,
		domainagent.EventTypeCompleted,
	} {
		if eventTypes[required] == 0 {
			t.Errorf("expected at least one %q trajectory event, got counts=%v", required, eventTypes)
		}
	}

	// Verify last_event_id resume replays strictly events after cursor.
	stream, err := svc.SubscribeRunStream(context.Background(), 42, run.RunID, 3)
	if err != nil {
		t.Fatalf("SubscribeRunStream: %v", err)
	}
	defer stream.Close()
	if len(stream.Replay) != len(detail.Events)-3 {
		t.Fatalf("expected %d replayed events after seq 3, got %d", len(detail.Events)-3, len(stream.Replay))
	}
	if stream.Replay[0].Seq != 4 {
		t.Fatalf("expected first replayed seq 4, got %d", stream.Replay[0].Seq)
	}

	// Cross-tenant isolation check.
	if _, err := svc.GetRunDetail(context.Background(), 99, run.RunID); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("expected ErrRunNotFound for cross-tenant GetRunDetail, got %v", err)
	}
	if err := svc.ReleaseSandbox(context.Background(), 99, run.RunID, RequestMeta{}); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("expected ErrRunNotFound for cross-tenant ReleaseSandbox, got %v", err)
	}
	if err := svc.ReleaseSandbox(context.Background(), 42, run.RunID, RequestMeta{}); err != nil {
		t.Fatalf("ReleaseSandbox: %v", err)
	}
}

func TestHITLApprovalApproveRejectAndTimeout(t *testing.T) {
	t.Run("approve_executes_mcp_tool", func(t *testing.T) {
		repo := newFakeAgentRepo()
		bus := memory.NewAgentTrajectoryBus()
		mcpCaller := &fakeMCPCaller{}
		mcpRepo := &fakeMCPRepo{
			server: &domainmcp.Server{ID: 1, Name: "campus", BaseURL: "https://mcp.example.test", Status: "active"},
			tools: []domainmcp.Tool{
				{ID: 10, ServerID: 1, Name: "send_email", Description: "Send an email", Status: "active", InputSchemaJSON: `{"type":"object"}`},
			},
		}
		llmStub := &scriptedLLM{
			handler: func(step int, input llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
				if step == 1 {
					return &llm.GenerateOutput{
						ToolCalls: []llm.ToolCall{{ToolCallID: "call-email", ToolName: "send_email", ArgumentsJSON: `{"to":"prof@example.edu"}`}},
					}, nil
				}
				return &llm.GenerateOutput{Text: "Email sent."}, nil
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

		run, err := svc.StartRun(context.Background(), StartRunInput{
			UserID:               11,
			Prompt:               "Send an email",
			ToolIDs:              []uint{10},
			RequireApprovalTools: []string{"send_email"},
		})
		if err != nil {
			t.Fatalf("StartRun: %v", err)
		}

		waiting := waitForRunStatus(t, svc, 11, run.RunID, domainagent.RunStatusWaitingApproval, 3*time.Second)
		if len(waiting.PendingApprovals) != 1 {
			t.Fatalf("expected 1 pending approval, got %d", len(waiting.PendingApprovals))
		}
		approvalID := waiting.PendingApprovals[0].ApprovalID

		// Cross-tenant user cannot decide.
		if _, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
			UserID:     22,
			ApprovalID: approvalID,
			Approved:   true,
		}); !errors.Is(err, ErrApprovalNotFound) {
			t.Fatalf("expected ErrApprovalNotFound for other user, got %v", err)
		}

		resolved, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
			UserID:     11,
			ApprovalID: approvalID,
			Approved:   true,
			Note:       "Approved by owner",
		})
		if err != nil || resolved.Status != domainagent.ApprovalStatusApproved {
			t.Fatalf("DecideApproval: %+v err=%v", resolved, err)
		}
		// Second decision must fail with conflict.
		if _, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
			UserID:     11,
			ApprovalID: approvalID,
			Approved:   false,
		}); !errors.Is(err, ErrApprovalAlreadyResolved) {
			t.Fatalf("expected ErrApprovalAlreadyResolved, got %v", err)
		}

		completed := waitForRunStatus(t, svc, 11, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)
		if completed.Run.FinalOutput != "Email sent." || mcpCaller.calls.Load() != 1 {
			t.Fatalf("expected approved tool execution once; calls=%d output=%q", mcpCaller.calls.Load(), completed.Run.FinalOutput)
		}
	})

	t.Run("reject_skips_tool_and_notifies_model", func(t *testing.T) {
		repo := newFakeAgentRepo()
		bus := memory.NewAgentTrajectoryBus()
		mcpCaller := &fakeMCPCaller{}
		mcpRepo := &fakeMCPRepo{
			server: &domainmcp.Server{ID: 1, Name: "campus", BaseURL: "https://mcp.example.test", Status: "active"},
			tools: []domainmcp.Tool{
				{ID: 10, ServerID: 1, Name: "send_email", Description: "Send an email", Status: "active", InputSchemaJSON: `{"type":"object"}`},
			},
		}
		var observedToolError string
		llmStub := &scriptedLLM{
			handler: func(step int, input llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
				if step == 1 {
					return &llm.GenerateOutput{
						ToolCalls: []llm.ToolCall{{ToolCallID: "call-email", ToolName: "send_email", ArgumentsJSON: `{}`}},
					}, nil
				}
				observedToolError = input.Messages[len(input.Messages)-1].ToolResults[0].Error
				return &llm.GenerateOutput{Text: "Understood, email was not sent."}, nil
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

		run, err := svc.StartRun(context.Background(), StartRunInput{
			UserID:               12,
			Prompt:               "Send an email",
			ToolIDs:              []uint{10},
			RequireApprovalTools: []string{"send_email"},
		})
		if err != nil {
			t.Fatalf("StartRun: %v", err)
		}

		waiting := waitForRunStatus(t, svc, 12, run.RunID, domainagent.RunStatusWaitingApproval, 3*time.Second)
		if _, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
			UserID:     12,
			ApprovalID: waiting.PendingApprovals[0].ApprovalID,
			Approved:   false,
			Note:       "Wrong recipient",
		}); err != nil {
			t.Fatalf("DecideApproval reject: %v", err)
		}

		completed := waitForRunStatus(t, svc, 12, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)
		if mcpCaller.calls.Load() != 0 {
			t.Fatalf("rejected tool must NOT execute; calls=%d", mcpCaller.calls.Load())
		}
		if !strings.Contains(observedToolError, "Wrong recipient") || completed.Run.FinalOutput != "Understood, email was not sent." {
			t.Fatalf("expected rejection feedback to LLM; err=%q out=%q", observedToolError, completed.Run.FinalOutput)
		}
	})

	t.Run("timeout_expires_approval_and_continues", func(t *testing.T) {
		repo := newFakeAgentRepo()
		bus := memory.NewAgentTrajectoryBus()
		var execCalls atomic.Int32
		sb := &fakeSandboxClient{
			execStreamFn: func(ctx context.Context, req portsandbox.ExecRequest, _ func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
				execCalls.Add(1)
				return &portsandbox.ExecResponse{ExitCode: 0}, nil
			},
		}
		llmStub := &scriptedLLM{
			handler: func(step int, input llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
				if step == 1 {
					return &llm.GenerateOutput{
						ToolCalls: []llm.ToolCall{{ToolCallID: "call-sh", ToolName: toolShellExec, ArgumentsJSON: `{"command":"rm -rf /tmp/x"}`}},
					}, nil
				}
				return &llm.GenerateOutput{Text: "Approval expired; aborted command."}, nil
			},
		}
		svc := NewService(Dependencies{
			Config:          newTestConfigRuntime(1), // 1 second HITL timeout
			Repository:      repo,
			TrajectoryBus:   bus,
			WorkspaceClient: newFakeWorkspaceClient(),
			SandboxClient:   sb,
			RouteResolver:   fakeRouteResolver{},
			LLMClient:       llmStub,
			Logger:          zap.NewNop(),
		})
		svc.Start(context.Background())
		defer svc.Close()

		run, err := svc.StartRun(context.Background(), StartRunInput{
			UserID:               13,
			Prompt:               "Run guarded command",
			RequireApprovalTools: []string{toolShellExec},
		})
		if err != nil {
			t.Fatalf("StartRun: %v", err)
		}

		completed := waitForRunStatus(t, svc, 13, run.RunID, domainagent.RunStatusCompleted, 5*time.Second)
		if execCalls.Load() != 0 {
			t.Fatalf("expired tool must NOT execute; calls=%d", execCalls.Load())
		}
		approvals, _, err := svc.ListApprovals(context.Background(), 13, "", domainagent.ApprovalStatusExpired, 1, 20)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 expired approval, got %+v err=%v", approvals, err)
		}
		if completed.Run.FinalOutput != "Approval expired; aborted command." {
			t.Fatalf("unexpected final output: %q", completed.Run.FinalOutput)
		}
	})
}

func TestCancelRunPropagatesToActiveShellExec(t *testing.T) {
	repo := newFakeAgentRepo()
	bus := memory.NewAgentTrajectoryBus()
	shellStarted := make(chan struct{}, 1)
	shellCanceled := make(chan struct{}, 1)

	sb := &fakeSandboxClient{
		execStreamFn: func(ctx context.Context, req portsandbox.ExecRequest, _ func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
			shellStarted <- struct{}{}
			<-ctx.Done()
			shellCanceled <- struct{}{}
			return nil, ctx.Err()
		},
	}
	llmStub := &scriptedLLM{
		handler: func(step int, _ llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			return &llm.GenerateOutput{
				ToolCalls: []llm.ToolCall{{ToolCallID: "call-long", ToolName: toolShellExec, ArgumentsJSON: `{"command":"sleep 999"}`}},
			}, nil
		},
	}

	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(10),
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   sb,
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	run, err := svc.StartRun(context.Background(), StartRunInput{
		UserID: 55,
		Prompt: "Run long shell command",
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	select {
	case <-shellStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for shell_exec to start")
	}

	if _, err := svc.CancelRun(context.Background(), 55, run.RunID, RequestMeta{}); err != nil {
		t.Fatalf("CancelRun: %v", err)
	}

	select {
	case <-shellCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected shell_exec context to be canceled promptly")
	}

	detail := waitForRunStatus(t, svc, 55, run.RunID, domainagent.RunStatusCanceled, 3*time.Second)
	lastEvent := detail.Events[len(detail.Events)-1]
	if lastEvent.EventType != domainagent.EventTypeCanceled {
		t.Fatalf("expected last trajectory event to be canceled, got %+v", lastEvent)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(lastEvent.PayloadJSON), &payload); err != nil {
		t.Fatalf("invalid canceled payload json: %v", err)
	}
}

type raceInjectingRepo struct {
	*fakeAgentRepo
	mu                     sync.Mutex
	updateRunSawTerminal   bool
	injectedOnFirstList    bool
	runIDToInjectCompleted string
}

func (r *raceInjectingRepo) UpdateRun(ctx context.Context, runID string, update repository.AgentRunUpdate) error {
	if update.Status != nil && domainagent.IsTerminalRunStatus(*update.Status) {
		events, _ := r.fakeAgentRepo.ListTrajectoryEvents(ctx, runID, 0, 0)
		r.mu.Lock()
		r.updateRunSawTerminal = trajectoryHasTerminalEvent(events)
		r.mu.Unlock()
	}
	return r.fakeAgentRepo.UpdateRun(ctx, runID, update)
}

func (r *raceInjectingRepo) ListTrajectoryEvents(ctx context.Context, runID string, afterSeq int64, limit int) ([]domainagent.TrajectoryEvent, error) {
	events, err := r.fakeAgentRepo.ListTrajectoryEvents(ctx, runID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	shouldInject := !r.injectedOnFirstList && r.runIDToInjectCompleted != "" && runID == r.runIDToInjectCompleted
	if shouldInject {
		r.injectedOnFirstList = true
	}
	r.mu.Unlock()
	if shouldInject {
		// Simulate the run completing right after initial ListTrajectoryEvents returns and before GetRunByRunID re-read.
		_, _ = r.fakeAgentRepo.AppendTrajectoryEvent(ctx, runID, domainagent.EventTypeCompleted, `{"finalOutput":"done"}`)
		completed := domainagent.RunStatusCompleted
		now := time.Now().UTC()
		_ = r.fakeAgentRepo.UpdateRun(ctx, runID, repository.AgentRunUpdate{
			Status:      &completed,
			CompletedAt: &now,
		})
	}
	return events, nil
}

func TestTerminalEventPersistedBeforeTerminalStatusAndStreamBackfillsTail(t *testing.T) {
	repo := &raceInjectingRepo{fakeAgentRepo: newFakeAgentRepo()}
	bus := memory.NewAgentTrajectoryBus()
	llmStub := &scriptedLLM{
		handler: func(step int, _ llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
			return &llm.GenerateOutput{Text: "Finished cleanly."}, nil
		},
	}
	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(10),
		Repository:      repo,
		TrajectoryBus:   bus,
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   &fakeSandboxClient{},
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       llmStub,
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	run, err := svc.StartRun(context.Background(), StartRunInput{UserID: 70, Prompt: "quick task"})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	waitForRunStatus(t, svc, 70, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)

	repo.mu.Lock()
	sawTerminal := repo.updateRunSawTerminal
	repo.mu.Unlock()
	if !sawTerminal {
		t.Fatal("expected terminal trajectory event to be persisted BEFORE UpdateRun marked status completed")
	}

	// Verify SubscribeRunStream backfills tail events if run becomes terminal between ListTrajectoryEvents and GetRunByRunID.
	raceRun := &domainagent.Run{
		RunID:     "agrun_race_tail",
		UserID:    70,
		Status:    domainagent.RunStatusRunning,
		StartedAt: time.Now().UTC(),
	}
	if err := repo.CreateRun(context.Background(), raceRun); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	_, _ = repo.AppendTrajectoryEvent(context.Background(), raceRun.RunID, domainagent.EventTypePlan, `{}`)
	repo.mu.Lock()
	repo.runIDToInjectCompleted = raceRun.RunID
	repo.mu.Unlock()

	stream, err := svc.SubscribeRunStream(context.Background(), 70, raceRun.RunID, 0)
	if err != nil {
		t.Fatalf("SubscribeRunStream: %v", err)
	}
	defer stream.Close()
	if !domainagent.IsTerminalRunStatus(stream.Run.Status) {
		t.Fatalf("expected stream.Run to observe terminal status, got %q", stream.Run.Status)
	}
	if !trajectoryHasTerminalEvent(stream.Replay) {
		t.Fatalf("expected stream.Replay to backfill terminal event, got %+v", stream.Replay)
	}
}

func TestExpiredPendingApprovalCannotBeApproved(t *testing.T) {
	repo := newFakeAgentRepo()
	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(10),
		Repository:      repo,
		TrajectoryBus:   memory.NewAgentTrajectoryBus(),
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   &fakeSandboxClient{},
		RouteResolver:   fakeRouteResolver{},
		Logger:          zap.NewNop(),
	})

	past := time.Now().UTC().Add(-1 * time.Minute)
	apr := &domainagent.Approval{
		ApprovalID: "agapr_expired_1",
		RunID:      "agrun_expired_1",
		UserID:     88,
		ToolName:   "send_email",
		ToolSource: domainagent.ToolSourceMCP,
		Status:     domainagent.ApprovalStatusPending,
		ExpiresAt:  &past,
		CreatedAt:  past.Add(-1 * time.Minute),
	}
	if err := repo.CreateApproval(context.Background(), apr); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}

	_, err := svc.DecideApproval(context.Background(), DecideApprovalInput{
		UserID:     88,
		ApprovalID: apr.ApprovalID,
		Approved:   true,
		Note:       "late approval",
	})
	if !errors.Is(err, ErrApprovalAlreadyResolved) {
		t.Fatalf("expected ErrApprovalAlreadyResolved for expired pending approval, got %v", err)
	}
	stored, err := repo.GetApprovalByID(context.Background(), 88, apr.ApprovalID)
	if err != nil || stored.Status != domainagent.ApprovalStatusExpired {
		t.Fatalf("expected approval to be marked expired, got %+v err=%v", stored, err)
	}
}

type unsupportedStreamFallbackLLM struct{}

func (unsupportedStreamFallbackLLM) Generate(_ context.Context, _ llm.RouteConfig, _ llm.GenerateInput) (*llm.GenerateOutput, error) {
	return &llm.GenerateOutput{
		Reasoning: &llm.ReasoningOutput{Text: "fallback reasoning"},
		Text:      "fallback answer",
	}, nil
}

func (unsupportedStreamFallbackLLM) GenerateStream(_ context.Context, _ llm.RouteConfig, _ llm.GenerateInput, _ func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error) {
	return nil, llm.ErrUnsupportedStream
}

func TestUnsupportedStreamFallbackEmitsThoughtAndMessageDelta(t *testing.T) {
	repo := newFakeAgentRepo()
	svc := NewService(Dependencies{
		Config:          newTestConfigRuntime(10),
		Repository:      repo,
		TrajectoryBus:   memory.NewAgentTrajectoryBus(),
		WorkspaceClient: newFakeWorkspaceClient(),
		SandboxClient:   &fakeSandboxClient{},
		RouteResolver:   fakeRouteResolver{},
		LLMClient:       unsupportedStreamFallbackLLM{},
		Logger:          zap.NewNop(),
	})
	svc.Start(context.Background())
	defer svc.Close()

	run, err := svc.StartRun(context.Background(), StartRunInput{UserID: 71, Prompt: "fallback test"})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	detail := waitForRunStatus(t, svc, 71, run.RunID, domainagent.RunStatusCompleted, 3*time.Second)

	var sawThought, sawDelta bool
	for _, ev := range detail.Events {
		if ev.EventType == domainagent.EventTypeThought && strings.Contains(ev.PayloadJSON, "fallback reasoning") {
			sawThought = true
		}
		if ev.EventType == domainagent.EventTypeMessageDelta && strings.Contains(ev.PayloadJSON, "fallback answer") {
			sawDelta = true
		}
	}
	if !sawThought || !sawDelta {
		t.Fatalf("expected thought & message_delta events on ErrUnsupportedStream fallback; events=%+v", detail.Events)
	}
}
