package models

import "time"

// AgentRun 存储通用云端 Agent Runtime 的后台任务记录。
type AgentRun struct {
	BaseModel
	RunID          string     `gorm:"size:64;not null;default:'';uniqueIndex:idx_agent_runs_run_id;comment:Agent运行ID"`
	UserID         uint       `gorm:"not null;default:0;index:idx_agent_runs_user_id;index:idx_agent_runs_user_conv,priority:1;comment:用户ID"`
	ConversationID uint       `gorm:"not null;default:0;index:idx_agent_runs_conversation_id;index:idx_agent_runs_user_conv,priority:2;comment:关联会话ID"`
	Status         string     `gorm:"size:32;not null;default:'running';index:idx_agent_runs_status;comment:运行状态(running/waiting_approval/completed/failed/canceled)"`
	ModelName      string     `gorm:"size:128;not null;default:'';comment:模型名称"`
	Prompt         string     `gorm:"type:text;not null;default:'';comment:任务提示词"`
	FinalOutput    string     `gorm:"type:text;not null;default:'';comment:最终输出内容"`
	StepCount      int        `gorm:"not null;default:0;comment:已执行步数"`
	MaxSteps       int        `gorm:"not null;default:20;comment:最大步数上限"`
	ErrorMessage   string     `gorm:"type:text;not null;default:'';comment:错误信息"`
	StartedAt      time.Time  `gorm:"not null;comment:开始时间"`
	CompletedAt    *time.Time `gorm:"comment:结束时间"`
}

func (AgentRun) TableName() string {
	return "agent_runs"
}

// AgentTrajectoryEvent 存储 Append-Only Trajectory 事件流，支持按 seq 游标续传。
type AgentTrajectoryEvent struct {
	ID          uint      `gorm:"primaryKey;comment:主键ID"`
	RunID       string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_agent_trajectory_events_run_seq,priority:1;index:idx_agent_trajectory_events_run_id;comment:Agent运行ID"`
	Seq         int64     `gorm:"not null;default:0;uniqueIndex:uk_agent_trajectory_events_run_seq,priority:2;comment:运行内严格递增序号"`
	EventType   string    `gorm:"size:32;not null;default:'';index:idx_agent_trajectory_events_type;comment:轨迹事件类型"`
	PayloadJSON string    `gorm:"type:text;not null;default:'{}';comment:事件载荷JSON"`
	CreatedAt   time.Time `gorm:"not null;comment:创建时间"`
}

func (AgentTrajectoryEvent) TableName() string {
	return "agent_trajectory_events"
}

// AgentApproval 存储 Agent 高风险工具调用的人工审批（HITL）记录。
type AgentApproval struct {
	ID             uint       `gorm:"primaryKey;comment:主键ID"`
	ApprovalID     string     `gorm:"size:64;not null;default:'';uniqueIndex:idx_agent_approvals_approval_id;comment:审批请求ID"`
	RunID          string     `gorm:"size:64;not null;default:'';index:idx_agent_approvals_run_id;comment:Agent运行ID"`
	UserID         uint       `gorm:"not null;default:0;index:idx_agent_approvals_user_id;index:idx_agent_approvals_user_status,priority:1;comment:用户ID"`
	ConversationID uint       `gorm:"not null;default:0;index:idx_agent_approvals_conversation_id;comment:关联会话ID"`
	ToolName       string     `gorm:"size:160;not null;default:'';comment:工具名称"`
	ToolSource     string     `gorm:"size:32;not null;default:'';comment:工具来源(workspace/sandbox/mcp)"`
	RiskLevel      string     `gorm:"size:32;not null;default:'high';comment:风险等级(low/medium/high)"`
	Summary        string     `gorm:"type:text;not null;default:'';comment:人工审批摘要"`
	ArgumentsJSON  string     `gorm:"type:text;not null;default:'{}';comment:工具调用参数JSON"`
	Status         string     `gorm:"size:32;not null;default:'pending';index:idx_agent_approvals_status;index:idx_agent_approvals_user_status,priority:2;comment:审批状态(pending/approved/rejected/expired)"`
	DecisionNote   string     `gorm:"type:text;not null;default:'';comment:审批备注"`
	DecidedBy      uint       `gorm:"not null;default:0;comment:审批操作人ID"`
	DecidedAt      *time.Time `gorm:"comment:审批时间"`
	ExpiresAt      *time.Time `gorm:"index:idx_agent_approvals_expires_at;comment:过期时间"`
	CreatedAt      time.Time  `gorm:"not null;comment:创建时间"`
}

func (AgentApproval) TableName() string {
	return "agent_approvals"
}
