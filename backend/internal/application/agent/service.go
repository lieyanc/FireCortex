package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	appaudit "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	"github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainconversation "github.com/lieyanc/FireCortex/backend/internal/domain/conversation"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	portmcp "github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/background"
	"github.com/lieyanc/FireCortex/backend/internal/shared/pagination"
	"go.uber.org/zap"
)

const (
	defaultMaxSteps       = 20
	maxAllowedSteps       = 100
	defaultCommandTimeout = 60 * time.Second
	defaultHITLTimeout    = 300 * time.Second
	maxPromptChars        = 64 * 1024
)

type routeResolver interface {
	ResolveRoute(ctx context.Context, input channel.ResolveRouteInput) (*channel.ResolvedRoute, error)
	ResolveDefaultRoute(ctx context.Context, input channel.ResolveRouteInput) (*channel.ResolvedRoute, error)
	MarkRouteFailure(ctx context.Context, route *channel.ResolvedRoute, cause error)
	MarkRouteSuccess(ctx context.Context, route *channel.ResolvedRoute)
}

type llmGateway interface {
	Generate(ctx context.Context, route llm.RouteConfig, input llm.GenerateInput) (*llm.GenerateOutput, error)
	GenerateStream(ctx context.Context, route llm.RouteConfig, input llm.GenerateInput, onEvent func(llm.GenerateStreamEvent) error) (*llm.GenerateOutput, error)
}

type mcpToolResolver interface {
	ListToolsByIDs(ctx context.Context, toolIDs []uint) ([]domainmcp.Tool, error)
	GetServer(ctx context.Context, serverID uint) (*domainmcp.Server, error)
}

type mcpToolCaller interface {
	CallTool(ctx context.Context, cfg portmcp.CallConfig, input portmcp.CallInput) (string, error)
}

// mcpUserAssertionLookup 仅在 MCP 服务启用 signed_jwt 用户身份断言时按需查询用户角色与外部身份绑定。
type mcpUserAssertionLookup interface {
	GetByID(ctx context.Context, userID uint) (*domainuser.User, error)
	ListIdentityProviders(ctx context.Context, includeDisabled bool) ([]domainuser.IdentityProvider, error)
	ListUserIdentitiesByUserIDs(ctx context.Context, userIDs []uint) (map[uint][]domainuser.UserIdentity, error)
}

type conversationLookup interface {
	GetConversationByUser(ctx context.Context, conversationID uint, userID uint) (*domainconversation.Conversation, error)
	GetConversationByPublicID(ctx context.Context, publicID string, userID uint) (*domainconversation.Conversation, error)
}

type auditWriter interface {
	Write(ctx context.Context, input appaudit.WriteInput)
}

// Dependencies 描述 Agent Runtime 应用服务所需的依赖。
type Dependencies struct {
	Config          *config.Runtime
	Repository      repository.AgentRepository
	TrajectoryBus   repository.AgentTrajectoryBus
	WorkspaceClient portworkspace.Client
	SandboxClient   portsandbox.Client
	RouteResolver   routeResolver
	LLMClient       llmGateway
	MCPRepository   mcpToolResolver
	MCPClient       mcpToolCaller
	MCPUserLookup   mcpUserAssertionLookup
	Conversations   conversationLookup
	AuditWriter     auditWriter
	Logger          *zap.Logger
}

// RequestMeta 承载请求级审计元数据（无协议标签）。
type RequestMeta struct {
	RequestID string
	IP        string
	UserAgent string
}

// StartRunInput 定义发起后台 Agent 运行的参数（无协议标签）。
type StartRunInput struct {
	UserID               uint
	ConversationID       uint
	ConversationPublicID string
	Prompt               string
	ModelName            string
	ToolIDs              []uint
	RequireApprovalTools []string
	MaxSteps             int
	Meta                 RequestMeta
}

// RunDetail 聚合单次运行的元信息、轨迹事件与待处理审批（无协议标签）。
type RunDetail struct {
	Run              domainagent.Run
	Events           []domainagent.TrajectoryEvent
	PendingApprovals []domainagent.Approval
}

// RunStream 封装一次可断线续传的轨迹流订阅。
type RunStream struct {
	Run    domainagent.Run
	Replay []domainagent.TrajectoryEvent
	Live   <-chan domainagent.TrajectoryEvent
	Close  func()
}

// DecideApprovalInput 描述用户对 HITL 审批做出的决策（无协议标签）。
type DecideApprovalInput struct {
	UserID     uint
	ApprovalID string
	Approved   bool
	Note       string
	Meta       RequestMeta
}

// AdminRuntimeStats 描述管理后台展示的 Agent Runtime 状态与 sandboxd 水位（无协议标签）。
type AdminRuntimeStats struct {
	Enabled            bool
	Configured         bool
	EndpointConfigured bool
	Healthy            bool
	ActiveRuns         int
	SandboxStats       *portsandbox.Stats
	Error              string
}

type activeRunHandle struct {
	userID uint
	cancel context.CancelFunc
}

type approvalDecision struct {
	status string
	note   string
}

// Service 封装通用云端 Agent Runtime 的编排、轨迹持久化、HITL 审批与生命周期管理。
type Service struct {
	cfg             *config.Runtime
	repo            repository.AgentRepository
	bus             repository.AgentTrajectoryBus
	workspaceClient portworkspace.Client
	sandboxClient   portsandbox.Client
	routeResolver   routeResolver
	llmClient       llmGateway
	mcpRepo         mcpToolResolver
	mcpClient       mcpToolCaller
	mcpUserLookup   mcpUserAssertionLookup
	conversations   conversationLookup
	audit           auditWriter
	logger          *zap.Logger

	mu               sync.Mutex
	lifecycleCtx     context.Context
	lifecycleCancel  context.CancelFunc
	closed           bool
	activeRuns       map[string]*activeRunHandle
	pendingApprovals map[string]chan approvalDecision
	wg               sync.WaitGroup
}

// NewService 创建 Agent Runtime 应用服务。
func NewService(deps Dependencies) *Service {
	logger := deps.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Service{
		cfg:              deps.Config,
		repo:             deps.Repository,
		bus:              deps.TrajectoryBus,
		workspaceClient:  deps.WorkspaceClient,
		sandboxClient:    deps.SandboxClient,
		routeResolver:    deps.RouteResolver,
		llmClient:        deps.LLMClient,
		mcpRepo:          deps.MCPRepository,
		mcpClient:        deps.MCPClient,
		mcpUserLookup:    deps.MCPUserLookup,
		conversations:    deps.Conversations,
		audit:            deps.AuditWriter,
		logger:           logger,
		activeRuns:       make(map[string]*activeRunHandle),
		pendingApprovals: make(map[string]chan approvalDecision),
	}
}

// Start 绑定进程级后台上下文，使所有脱离 HTTP 请求的 Agent Run 跟随服务优雅关停。
func (s *Service) Start(ctx context.Context) {
	if s == nil || ctx == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifecycleCancel != nil {
		s.lifecycleCancel()
	}
	s.lifecycleCtx, s.lifecycleCancel = context.WithCancel(ctx)
	s.closed = false
}

// Close 取消所有仍在运行的后台 Agent 任务并等待其安全退出。
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	if s.lifecycleCancel != nil {
		s.lifecycleCancel()
	}
	for _, handle := range s.activeRuns {
		if handle != nil && handle.cancel != nil {
			handle.cancel()
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// ActiveRunCount 返回当前进程内活跃运行数。
func (s *Service) ActiveRunCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.activeRuns)
}

// StartRun 校验参数、创建运行记录并在后台启动独立于单次 HTTP 请求的多步 Agent Loop。
func (s *Service) StartRun(ctx context.Context, input StartRunInput) (*domainagent.Run, error) {
	if err := s.ensureEnabled(input.UserID); err != nil {
		return nil, err
	}
	if s.repo == nil || s.routeResolver == nil || s.llmClient == nil {
		return nil, ErrAgentUnavailable
	}
	prompt := strings.TrimSpace(input.Prompt)
	if prompt == "" || len(prompt) > maxPromptChars {
		return nil, ErrInvalidInput
	}

	conversationID, err := s.resolveConversationID(ctx, input.UserID, input.ConversationID, input.ConversationPublicID)
	if err != nil {
		return nil, err
	}

	route, err := s.resolveModelRoute(ctx, input.UserID, strings.TrimSpace(input.ModelName))
	if err != nil {
		return nil, err
	}

	maxSteps := s.resolveMaxSteps(input.MaxSteps)
	now := time.Now().UTC()
	runID := "agrun_" + strings.ReplaceAll(uuid.NewString(), "-", "")

	run := &domainagent.Run{
		RunID:          runID,
		UserID:         input.UserID,
		ConversationID: conversationID,
		Status:         domainagent.RunStatusRunning,
		ModelName:      route.PlatformModelName,
		Prompt:         prompt,
		StepCount:      0,
		MaxSteps:       maxSteps,
		StartedAt:      now,
	}
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return nil, err
	}

	runCtx, cancel, err := s.registerRun(ctx, runID, input.UserID)
	if err != nil {
		cancelMsg := "service shutting down"
		failed := domainagent.RunStatusFailed
		finishedAt := time.Now().UTC()
		_ = s.repo.UpdateRun(background.Detach(ctx), runID, repository.AgentRunUpdate{
			Status:       &failed,
			ErrorMessage: &cancelMsg,
			CompletedAt:  &finishedAt,
		})
		return nil, err
	}

	s.writeAudit(ctx, input.UserID, input.Meta, "agent.run.start", runID, map[string]any{
		"run_id":          runID,
		"conversation_id": conversationID,
		"model":           route.PlatformModelName,
		"max_steps":       maxSteps,
		"tool_count":      len(input.ToolIDs),
	})

	runCopy := *run
	reqTools := append([]uint(nil), input.ToolIDs...)
	approvalTools := append([]string(nil), input.RequireApprovalTools...)
	metaCopy := input.Meta

	s.wg.Add(1)
	background.Go(s.logger, "agent_run_"+runID, func() {
		defer s.wg.Done()
		defer s.unregisterRun(runID)
		defer cancel()
		s.executeRunLoop(runCtx, runLoopParams{
			run:                  runCopy,
			route:                route,
			toolIDs:              reqTools,
			requireApprovalTools: approvalTools,
			meta:                 metaCopy,
		})
	})

	return run, nil
}

// ListRuns 分页查询当前用户的 Agent 运行列表。
func (s *Service) ListRuns(ctx context.Context, userID uint, conversationRef string, status string, page int, pageSize int) ([]domainagent.Run, int64, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, 0, err
	}
	if s.repo == nil {
		return nil, 0, ErrAgentUnavailable
	}
	convIDPtr, err := s.resolveOptionalConversationFilter(ctx, userID, conversationRef)
	if err != nil {
		return nil, 0, err
	}
	offset, limit := pagination.Offset(page, pageSize)
	return s.repo.ListRuns(ctx, repository.AgentRunListFilter{
		UserID:         userID,
		ConversationID: convIDPtr,
		Status:         strings.TrimSpace(status),
	}, offset, limit)
}

// GetRunDetail 返回单次运行详情、完整轨迹事件及当前待审批项。
func (s *Service) GetRunDetail(ctx context.Context, userID uint, runID string) (*RunDetail, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, err
	}
	if s.repo == nil {
		return nil, ErrAgentUnavailable
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, ErrInvalidInput
	}
	run, err := s.repo.GetRunByRunID(ctx, userID, runID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrRunNotFound
		}
		return nil, err
	}
	events, err := s.repo.ListTrajectoryEvents(ctx, runID, 0, 0)
	if err != nil {
		return nil, err
	}
	approvals, _, err := s.repo.ListApprovals(ctx, repository.AgentApprovalListFilter{
		UserID: userID,
		RunID:  runID,
		Status: domainagent.ApprovalStatusPending,
	}, 0, pagination.MaxPageSize)
	if err != nil {
		return nil, err
	}
	return &RunDetail{
		Run:              *run,
		Events:           events,
		PendingApprovals: approvals,
	}, nil
}

// SubscribeRunStream 建立可按 last_event_id（seq）断点续传的轨迹事件订阅。
// 先订阅实时总线再读取持久化重放切片，避免漏掉订阅与查询之间的并发写入。
func (s *Service) SubscribeRunStream(ctx context.Context, userID uint, runID string, afterSeq int64) (*RunStream, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, err
	}
	if s.repo == nil {
		return nil, ErrAgentUnavailable
	}
	runID = strings.TrimSpace(runID)
	if runID == "" || afterSeq < 0 {
		return nil, ErrInvalidInput
	}
	run, err := s.repo.GetRunByRunID(ctx, userID, runID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrRunNotFound
		}
		return nil, err
	}

	var (
		sub    repository.AgentTrajectorySubscription
		liveCh <-chan domainagent.TrajectoryEvent
	)
	if s.bus != nil && !domainagent.IsTerminalRunStatus(run.Status) {
		sub, err = s.bus.SubscribeTrajectoryEvents(ctx, runID)
		if err != nil {
			return nil, err
		}
		liveCh = sub.Events()
	}

	replay, err := s.repo.ListTrajectoryEvents(ctx, runID, afterSeq, 0)
	if err != nil {
		if sub != nil {
			_ = sub.Close()
		}
		return nil, err
	}
	// 重读运行最新状态；若运行在首次重放期间进入终态，则补拉尾部事件确保终态事件绝不遗漏。
	if latest, latestErr := s.repo.GetRunByRunID(ctx, userID, runID); latestErr == nil && latest != nil {
		run = latest
		if domainagent.IsTerminalRunStatus(run.Status) && !trajectoryHasTerminalEvent(replay) {
			tailAfter := afterSeq
			if len(replay) > 0 {
				tailAfter = replay[len(replay)-1].Seq
			}
			if tail, tailErr := s.repo.ListTrajectoryEvents(ctx, runID, tailAfter, 0); tailErr == nil && len(tail) > 0 {
				replay = append(replay, tail...)
			}
		}
	}
	closeFn := func() {
		if sub != nil {
			_ = sub.Close()
		}
	}
	return &RunStream{
		Run:    *run,
		Replay: replay,
		Live:   liveCh,
		Close:  closeFn,
	}, nil
}

// ListTrajectoryEventsAfter 按游标补拉遗漏事件，用于慢消费者出现序号跳跃时的自动补齐。
func (s *Service) ListTrajectoryEventsAfter(ctx context.Context, userID uint, runID string, afterSeq int64) ([]domainagent.TrajectoryEvent, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, err
	}
	if s.repo == nil {
		return nil, ErrAgentUnavailable
	}
	if _, err := s.repo.GetRunByRunID(ctx, userID, runID); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrRunNotFound
		}
		return nil, err
	}
	return s.repo.ListTrajectoryEvents(ctx, runID, afterSeq, 0)
}

// CancelRun 取消指定运行及其正在执行的沙箱命令（触发 ExecStream 中断与 SIGKILL）。
func (s *Service) CancelRun(ctx context.Context, userID uint, runID string, meta RequestMeta) (*domainagent.Run, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, err
	}
	if s.repo == nil {
		return nil, ErrAgentUnavailable
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, ErrInvalidInput
	}
	run, err := s.repo.GetRunByRunID(ctx, userID, runID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrRunNotFound
		}
		return nil, err
	}
	if domainagent.IsTerminalRunStatus(run.Status) {
		return run, nil
	}

	s.mu.Lock()
	handle := s.activeRuns[runID]
	s.mu.Unlock()
	if handle != nil && handle.userID == userID && handle.cancel != nil {
		handle.cancel()
	} else {
		// 非本实例托管或重启遗留的运行，先追加终态轨迹事件再收敛状态为 canceled。
		now := time.Now().UTC()
		canceled := domainagent.RunStatusCanceled
		s.emitEvent(ctx, runID, domainagent.EventTypeCanceled, map[string]any{
			"reason": "canceled by user",
		})
		_ = s.repo.UpdateRun(ctx, runID, repository.AgentRunUpdate{
			Status:      &canceled,
			CompletedAt: &now,
		})
	}

	s.writeAudit(ctx, userID, meta, "agent.run.cancel", runID, map[string]any{
		"run_id": runID,
	})

	updated, err := s.repo.GetRunByRunID(ctx, userID, runID)
	if err != nil {
		return run, nil
	}
	return updated, nil
}

// ReleaseSandbox 主动释放与指定运行关联的按需沙箱会话（用户工作区云盘文件保持不动）。
func (s *Service) ReleaseSandbox(ctx context.Context, userID uint, runID string, meta RequestMeta) error {
	if err := s.ensureEnabled(userID); err != nil {
		return err
	}
	if s.repo == nil || s.sandboxClient == nil {
		return ErrAgentUnavailable
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return ErrInvalidInput
	}
	if _, err := s.repo.GetRunByRunID(ctx, userID, runID); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrRunNotFound
		}
		return err
	}
	if err := s.sandboxClient.ReleaseSession(ctx, userID, runID); err != nil {
		return fmt.Errorf("%w: %v", ErrAgentUnavailable, err)
	}
	s.writeAudit(ctx, userID, meta, "agent.sandbox.release", runID, map[string]any{
		"run_id": runID,
	})
	return nil
}

// ListApprovals 分页查询当前用户的 HITL 审批列表。
func (s *Service) ListApprovals(ctx context.Context, userID uint, conversationRef string, status string, page int, pageSize int) ([]domainagent.Approval, int64, error) {
	if err := s.ensureEnabled(userID); err != nil {
		return nil, 0, err
	}
	if s.repo == nil {
		return nil, 0, ErrAgentUnavailable
	}
	convIDPtr, err := s.resolveOptionalConversationFilter(ctx, userID, conversationRef)
	if err != nil {
		return nil, 0, err
	}
	offset, limit := pagination.Offset(page, pageSize)
	return s.repo.ListApprovals(ctx, repository.AgentApprovalListFilter{
		UserID:         userID,
		ConversationID: convIDPtr,
		Status:         strings.TrimSpace(status),
	}, offset, limit)
}

// DecideApproval 提交人工审批决策（同意或拒绝），并唤醒挂起等待的 Agent 运行。
func (s *Service) DecideApproval(ctx context.Context, input DecideApprovalInput) (*domainagent.Approval, error) {
	if err := s.ensureEnabled(input.UserID); err != nil {
		return nil, err
	}
	if s.repo == nil {
		return nil, ErrAgentUnavailable
	}
	approvalID := strings.TrimSpace(input.ApprovalID)
	if approvalID == "" {
		return nil, ErrInvalidInput
	}
	targetStatus := domainagent.ApprovalStatusRejected
	if input.Approved {
		targetStatus = domainagent.ApprovalStatusApproved
	}
	note := strings.TrimSpace(input.Note)
	resolved, resolvedNow, err := s.repo.ResolveApproval(
		ctx,
		input.UserID,
		approvalID,
		targetStatus,
		note,
		input.UserID,
		time.Now().UTC(),
	)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrApprovalNotFound
		}
		return nil, err
	}
	if !resolvedNow {
		return nil, ErrApprovalAlreadyResolved
	}

	s.notifyApprovalDecision(approvalID, approvalDecision{
		status: resolved.Status,
		note:   resolved.DecisionNote,
	})

	s.writeAudit(ctx, input.UserID, input.Meta, "agent.approval.decision", approvalID, map[string]any{
		"approval_id": approvalID,
		"run_id":      resolved.RunID,
		"tool_name":   resolved.ToolName,
		"status":      resolved.Status,
		"note":        resolved.DecisionNote,
	})
	return resolved, nil
}

// GetAdminStats 返回管理后台观测所需的配置启用状态、sandboxd 健康/水位与活跃运行数。
// 即使 agentWorkspace 关闭也安全返回，便于管理页面展示未启用提示。
func (s *Service) GetAdminStats(ctx context.Context) (*AdminRuntimeStats, error) {
	snap := config.Config{}
	if s != nil && s.cfg != nil {
		snap = s.cfg.Snapshot()
	}
	endpointSet := strings.TrimSpace(snap.AgentRuntimeSandboxdEndpoint) != ""
	enabled := snap.Capabilities().AgentWorkspace
	result := &AdminRuntimeStats{
		Enabled:            enabled,
		Configured:         snap.AgentRuntimeEnabled,
		EndpointConfigured: endpointSet,
		Healthy:            false,
		ActiveRuns:         s.ActiveRunCount(),
	}
	if !enabled || s == nil || s.sandboxClient == nil {
		return result, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.sandboxClient.Health(probeCtx); err != nil {
		result.Error = err.Error()
		return result, nil
	}
	stats, err := s.sandboxClient.Stats(probeCtx)
	if err != nil {
		result.Error = err.Error()
		return result, nil
	}
	result.Healthy = true
	result.SandboxStats = stats
	return result, nil
}

// ── Internal helpers ───────────────────────────────────────────────────────

func (s *Service) ensureEnabled(userID uint) error {
	if s == nil || s.cfg == nil {
		return ErrAgentUnavailable
	}
	if !s.cfg.Snapshot().Capabilities().AgentWorkspace {
		return ErrAgentDisabled
	}
	if s.workspaceClient == nil || s.sandboxClient == nil {
		return ErrAgentUnavailable
	}
	if userID == 0 {
		return ErrInvalidInput
	}
	return nil
}

func (s *Service) registerRun(reqCtx context.Context, runID string, userID uint) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, ErrAgentUnavailable
	}
	base := s.lifecycleCtx
	if base == nil {
		base = background.Detach(reqCtx)
	}
	runCtx, cancel := context.WithCancel(base)
	s.activeRuns[runID] = &activeRunHandle{
		userID: userID,
		cancel: cancel,
	}
	return runCtx, cancel, nil
}

func (s *Service) unregisterRun(runID string) {
	s.mu.Lock()
	delete(s.activeRuns, runID)
	s.mu.Unlock()
}

func (s *Service) registerApprovalWaiter(approvalID string) chan approvalDecision {
	ch := make(chan approvalDecision, 1)
	s.mu.Lock()
	s.pendingApprovals[approvalID] = ch
	s.mu.Unlock()
	return ch
}

func (s *Service) unregisterApprovalWaiter(approvalID string) {
	s.mu.Lock()
	delete(s.pendingApprovals, approvalID)
	s.mu.Unlock()
}

func (s *Service) notifyApprovalDecision(approvalID string, decision approvalDecision) {
	s.mu.Lock()
	ch := s.pendingApprovals[approvalID]
	s.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- decision:
	default:
	}
}

func (s *Service) resolveConversationID(ctx context.Context, userID uint, convID uint, publicID string) (uint, error) {
	if convID > 0 {
		if s.conversations == nil {
			return convID, nil
		}
		conv, err := s.conversations.GetConversationByUser(ctx, convID, userID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return 0, ErrConversationNotFound
			}
			return 0, err
		}
		return conv.ID, nil
	}
	trimmedPublic := strings.TrimSpace(publicID)
	if trimmedPublic == "" {
		return 0, nil
	}
	if s.conversations == nil {
		return 0, ErrConversationNotFound
	}
	conv, err := s.conversations.GetConversationByPublicID(ctx, trimmedPublic, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return 0, ErrConversationNotFound
		}
		return 0, err
	}
	return conv.ID, nil
}

func (s *Service) resolveOptionalConversationFilter(ctx context.Context, userID uint, raw string) (*uint, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var parsed uint
	if _, err := fmt.Sscanf(trimmed, "%d", &parsed); err == nil && fmt.Sprintf("%d", parsed) == trimmed && parsed > 0 {
		return &parsed, nil
	}
	if s.conversations == nil {
		return nil, ErrInvalidInput
	}
	conv, err := s.conversations.GetConversationByPublicID(ctx, trimmed, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrConversationNotFound
		}
		return nil, err
	}
	id := conv.ID
	return &id, nil
}

func (s *Service) resolveModelRoute(ctx context.Context, userID uint, modelName string) (*channel.ResolvedRoute, error) {
	if modelName == "" && s.cfg != nil {
		modelName = strings.TrimSpace(s.cfg.Snapshot().ConversationDefaultModel)
	}
	if modelName != "" {
		route, err := s.routeResolver.ResolveRoute(ctx, channel.ResolveRouteInput{
			UserID:            userID,
			PlatformModelName: modelName,
			TaskType:          channel.TaskTypeChat,
			Scope:             channel.RouteScopeUser,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrModelUnavailable, err)
		}
		return route, nil
	}
	route, err := s.routeResolver.ResolveDefaultRoute(ctx, channel.ResolveRouteInput{
		UserID:   userID,
		TaskType: channel.TaskTypeChat,
		Scope:    channel.RouteScopeUser,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrModelUnavailable, err)
	}
	return route, nil
}

func (s *Service) resolveMaxSteps(requested int) int {
	limit := defaultMaxSteps
	if s != nil && s.cfg != nil {
		if configured := s.cfg.Snapshot().AgentRuntimeMaxSteps; configured > 0 {
			limit = configured
		}
	}
	if requested > 0 {
		limit = requested
	}
	if limit > maxAllowedSteps {
		limit = maxAllowedSteps
	}
	return limit
}

func (s *Service) resolveCommandTimeout() time.Duration {
	if s != nil && s.cfg != nil {
		if sec := s.cfg.Snapshot().AgentRuntimeDefaultCommandTimeoutSeconds; sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultCommandTimeout
}

func (s *Service) resolveHITLTimeout() time.Duration {
	if s != nil && s.cfg != nil {
		if sec := s.cfg.Snapshot().AgentRuntimeHITLTimeoutSeconds; sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultHITLTimeout
}

func (s *Service) emitEvent(ctx context.Context, runID string, eventType string, payload any) {
	if s == nil || s.repo == nil {
		return
	}
	encoded := "{}"
	if payload != nil {
		if raw, err := json.Marshal(payload); err == nil {
			encoded = string(raw)
		}
	}
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	event, err := s.repo.AppendTrajectoryEvent(persistCtx, runID, eventType, encoded)
	if err != nil {
		s.logger.Warn("agent_trajectory_append_failed",
			zap.String("run_id", runID),
			zap.String("event_type", eventType),
			zap.Error(err),
		)
		return
	}
	if s.bus != nil {
		if pubErr := s.bus.PublishTrajectoryEvent(persistCtx, *event); pubErr != nil {
			s.logger.Warn("agent_trajectory_publish_failed",
				zap.String("run_id", runID),
				zap.Int64("seq", event.Seq),
				zap.Error(pubErr),
			)
		}
	}
}

func trajectoryHasTerminalEvent(events []domainagent.TrajectoryEvent) bool {
	for _, ev := range events {
		if domainagent.IsTerminalEventType(ev.EventType) {
			return true
		}
	}
	return false
}

func (s *Service) writeAudit(ctx context.Context, userID uint, meta RequestMeta, action string, resourceID string, detail map[string]any) {
	if s == nil || s.audit == nil {
		return
	}
	s.audit.Write(ctx, appaudit.WriteInput{
		RequestID:   meta.RequestID,
		ActorUserID: userID,
		Action:      action,
		Resource:    "agent_runtime",
		ResourceID:  resourceID,
		IP:          meta.IP,
		UserAgent:   meta.UserAgent,
		Detail:      detail,
	})
}
