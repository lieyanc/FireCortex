package repository

import (
	"context"
	"time"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
)

// AgentRunListFilter 描述用户 Agent 运行列表的筛选条件。
type AgentRunListFilter struct {
	UserID         uint
	ConversationID *uint
	Status         string
}

// AgentRunUpdate 描述对 Agent 运行记录的局部更新。
type AgentRunUpdate struct {
	Status       *string
	FinalOutput  *string
	StepCount    *int
	ErrorMessage *string
	CompletedAt  *time.Time
}

// AgentApprovalListFilter 描述人工审批列表的筛选条件。
type AgentApprovalListFilter struct {
	UserID         uint
	RunID          string
	ConversationID *uint
	Status         string
}

// AgentRepository 封装 Agent 运行、轨迹事件与 HITL 审批持久化。
type AgentRepository interface {
	CreateRun(ctx context.Context, run *domainagent.Run) error
	GetRunByRunID(ctx context.Context, userID uint, runID string) (*domainagent.Run, error)
	ListRuns(ctx context.Context, filter AgentRunListFilter, offset int, limit int) ([]domainagent.Run, int64, error)
	UpdateRun(ctx context.Context, runID string, update AgentRunUpdate) error
	AppendTrajectoryEvent(ctx context.Context, runID string, eventType string, payloadJSON string) (*domainagent.TrajectoryEvent, error)
	ListTrajectoryEvents(ctx context.Context, runID string, afterSeq int64, limit int) ([]domainagent.TrajectoryEvent, error)
	CreateApproval(ctx context.Context, approval *domainagent.Approval) error
	GetApprovalByID(ctx context.Context, userID uint, approvalID string) (*domainagent.Approval, error)
	ListApprovals(ctx context.Context, filter AgentApprovalListFilter, offset int, limit int) ([]domainagent.Approval, int64, error)
	ResolveApproval(ctx context.Context, userID uint, approvalID string, status string, note string, decidedBy uint, decidedAt time.Time) (*domainagent.Approval, bool, error)
	ExpirePendingApproval(ctx context.Context, approvalID string, now time.Time) (bool, error)
}

// AgentTrajectorySubscription 表示一次对单个运行实时轨迹事件的订阅。
type AgentTrajectorySubscription interface {
	Events() <-chan domainagent.TrajectoryEvent
	Close() error
}

// AgentTrajectoryBus 提供跨连接的 Agent 轨迹事件实时广播（进程内或 Redis Pub/Sub）。
type AgentTrajectoryBus interface {
	PublishTrajectoryEvent(ctx context.Context, event domainagent.TrajectoryEvent) error
	SubscribeTrajectoryEvents(ctx context.Context, runID string) (AgentTrajectorySubscription, error)
}
