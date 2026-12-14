package agent

import "time"

const (
	// RunStatusRunning 表示 Agent 任务正在后台执行。
	RunStatusRunning = "running"
	// RunStatusWaitingApproval 表示 Agent 任务暂停并等待人工审批。
	RunStatusWaitingApproval = "waiting_approval"
	// RunStatusCompleted 表示 Agent 任务已完成。
	RunStatusCompleted = "completed"
	// RunStatusFailed 表示 Agent 任务执行失败。
	RunStatusFailed = "failed"
	// RunStatusCanceled 表示 Agent 任务被取消。
	RunStatusCanceled = "canceled"
)

const (
	EventTypePlan             = "plan"
	EventTypeThought          = "thought"
	EventTypeToolCall         = "tool_call"
	EventTypeToolOutput       = "tool_output"
	EventTypeTerminalChunk    = "terminal_chunk"
	EventTypeArtifactChanged  = "artifact_changed"
	EventTypeApprovalRequired = "approval_required"
	EventTypeApprovalResolved = "approval_resolved"
	EventTypeMessageDelta     = "message_delta"
	EventTypeCompleted        = "completed"
	EventTypeFailed           = "failed"
	EventTypeCanceled         = "canceled"
)

const (
	ApprovalStatusPending  = "pending"
	ApprovalStatusApproved = "approved"
	ApprovalStatusRejected = "rejected"
	ApprovalStatusExpired  = "expired"
)

const (
	RiskLevelLow    = "low"
	RiskLevelMedium = "medium"
	RiskLevelHigh   = "high"
)

const (
	ToolSourceWorkspace = "workspace"
	ToolSourceSandbox   = "sandbox"
	ToolSourceMCP       = "mcp"
)

// IsTerminalRunStatus 判断运行状态是否为终态。
func IsTerminalRunStatus(status string) bool {
	switch status {
	case RunStatusCompleted, RunStatusFailed, RunStatusCanceled:
		return true
	default:
		return false
	}
}

// IsTerminalEventType 判断轨迹事件类型是否为终态事件。
func IsTerminalEventType(eventType string) bool {
	switch eventType {
	case EventTypeCompleted, EventTypeFailed, EventTypeCanceled:
		return true
	default:
		return false
	}
}

// Run 表示一次独立于单次 HTTP 请求的后台 Agent 运行。
type Run struct {
	ID             uint
	RunID          string
	UserID         uint
	ConversationID uint
	Status         string
	ModelName      string
	Prompt         string
	FinalOutput    string
	StepCount      int
	MaxSteps       int
	ErrorMessage   string
	StartedAt      time.Time
	CompletedAt    *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// TrajectoryEvent 表示 Append-Only Trajectory 中的一条有序事件。
type TrajectoryEvent struct {
	ID          uint
	RunID       string
	Seq         int64
	EventType   string
	PayloadJSON string
	CreatedAt   time.Time
}

// Approval 表示高风险工具调用触发的人工确认记录（HITL）。
type Approval struct {
	ID             uint
	ApprovalID     string
	RunID          string
	UserID         uint
	ConversationID uint
	ToolName       string
	ToolSource     string
	RiskLevel      string
	Summary        string
	ArgumentsJSON  string
	Status         string
	DecisionNote   string
	DecidedBy      uint
	DecidedAt      *time.Time
	ExpiresAt      *time.Time
	CreatedAt      time.Time
}
