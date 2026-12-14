package agent

import (
	"encoding/json"
	"strings"
	"time"

	appagent "github.com/lieyanc/FireCortex/backend/internal/application/agent"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
)

// StartAgentRunRequest 是发起后台 Agent 运行的请求体。
type StartAgentRunRequest struct {
	ConversationID       uint     `json:"conversationId"`
	ConversationPublicID string   `json:"conversationPublicId"`
	Prompt               string   `json:"prompt" binding:"required"`
	Model                string   `json:"model"`
	ToolIDs              []uint   `json:"toolIds"`
	RequireApprovalTools []string `json:"requireApprovalTools"`
	MaxSteps             int      `json:"maxSteps"`
}

// AgentRunResponse 表示单条 Agent 运行记录。
type AgentRunResponse struct {
	RunID          string     `json:"runId"`
	UserID         uint       `json:"userId"`
	ConversationID uint       `json:"conversationId"`
	Status         string     `json:"status" enums:"running,waiting_approval,completed,failed,canceled"`
	ModelName      string     `json:"modelName"`
	Prompt         string     `json:"prompt"`
	FinalOutput    string     `json:"finalOutput"`
	StepCount      int        `json:"stepCount"`
	MaxSteps       int        `json:"maxSteps"`
	ErrorMessage   string     `json:"errorMessage,omitempty"`
	StartedAt      time.Time  `json:"startedAt"`
	CompletedAt    *time.Time `json:"completedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// AgentRunResponseDoc 供 Swagger 描述带信封的单条运行响应。
type AgentRunResponseDoc struct {
	ErrorMsg string           `json:"errorMsg"`
	Data     AgentRunResponse `json:"data"`
}

// AgentRunPageData 表示分页后的 Agent 运行列表。
type AgentRunPageData struct {
	Total   int64              `json:"total"`
	Results []AgentRunResponse `json:"results"`
}

// AgentRunPageResponseDoc 供 Swagger 描述带信封的运行分页响应。
type AgentRunPageResponseDoc struct {
	ErrorMsg string           `json:"errorMsg"`
	Data     AgentRunPageData `json:"data"`
}

// AgentTrajectoryEventResponse 表示 Append-Only Trajectory 中的一条有序事件。
type AgentTrajectoryEventResponse struct {
	ID        uint            `json:"id"`
	RunID     string          `json:"runId"`
	Seq       int64           `json:"seq"`
	EventType string          `json:"eventType" enums:"plan,thought,tool_call,tool_output,terminal_chunk,artifact_changed,approval_required,approval_resolved,message_delta,completed,failed,canceled"`
	Payload   json.RawMessage `json:"payload" swaggertype:"object"`
	CreatedAt time.Time       `json:"createdAt"`
}

// AgentApprovalResponse 表示高风险工具调用的 HITL 审批记录。
type AgentApprovalResponse struct {
	ApprovalID     string          `json:"approvalId"`
	RunID          string          `json:"runId"`
	UserID         uint            `json:"userId"`
	ConversationID uint            `json:"conversationId"`
	ToolName       string          `json:"toolName"`
	ToolSource     string          `json:"toolSource" enums:"workspace,sandbox,mcp"`
	RiskLevel      string          `json:"riskLevel" enums:"low,medium,high"`
	Summary        string          `json:"summary"`
	Arguments      json.RawMessage `json:"arguments" swaggertype:"object"`
	Status         string          `json:"status" enums:"pending,approved,rejected,expired"`
	DecisionNote   string          `json:"decisionNote,omitempty"`
	DecidedBy      uint            `json:"decidedBy,omitempty"`
	DecidedAt      *time.Time      `json:"decidedAt,omitempty"`
	ExpiresAt      *time.Time      `json:"expiresAt,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
}

// AgentApprovalResponseDoc 供 Swagger 描述带信封的单条审批响应。
type AgentApprovalResponseDoc struct {
	ErrorMsg string                `json:"errorMsg"`
	Data     AgentApprovalResponse `json:"data"`
}

// AgentApprovalPageData 表示分页后的审批列表。
type AgentApprovalPageData struct {
	Total   int64                   `json:"total"`
	Results []AgentApprovalResponse `json:"results"`
}

// AgentApprovalPageResponseDoc 供 Swagger 描述带信封的审批分页响应。
type AgentApprovalPageResponseDoc struct {
	ErrorMsg string                `json:"errorMsg"`
	Data     AgentApprovalPageData `json:"data"`
}

// AgentRunDetailResponse 聚合运行详情、轨迹事件与待审批列表。
type AgentRunDetailResponse struct {
	Run              AgentRunResponse               `json:"run"`
	Events           []AgentTrajectoryEventResponse `json:"events"`
	PendingApprovals []AgentApprovalResponse        `json:"pendingApprovals"`
}

// AgentRunDetailResponseDoc 供 Swagger 描述带信封的运行详情响应。
type AgentRunDetailResponseDoc struct {
	ErrorMsg string                 `json:"errorMsg"`
	Data     AgentRunDetailResponse `json:"data"`
}

// AgentReleaseSandboxResponse 是释放沙箱会话的响应载荷。
type AgentReleaseSandboxResponse struct {
	Released bool `json:"released"`
}

// AgentReleaseSandboxResponseDoc 供 Swagger 描述带信封的释放响应。
type AgentReleaseSandboxResponseDoc struct {
	ErrorMsg string                      `json:"errorMsg"`
	Data     AgentReleaseSandboxResponse `json:"data"`
}

// DecideAgentApprovalRequest 是审批决策请求体。
type DecideAgentApprovalRequest struct {
	Approved *bool  `json:"approved" binding:"required"`
	Note     string `json:"note"`
}

// SandboxStatsCountersResponse 表示 sandboxd 累计运行计数。
type SandboxStatsCountersResponse struct {
	TotalExecs        int64 `json:"totalExecs"`
	WarmHits          int64 `json:"warmHits"`
	ColdStarts        int64 `json:"coldStarts"`
	SessionReuses     int64 `json:"sessionReuses"`
	LRUEvictions      int64 `json:"lruEvictions"`
	Timeouts          int64 `json:"timeouts"`
	OOMKills          int64 `json:"oomKills"`
	QuotaRejections   int64 `json:"quotaRejections"`
	SymlinkRejections int64 `json:"symlinkRejections"`
}

// SandboxStatsResponse 表示 sandboxd 容量与健康指标。
type SandboxStatsResponse struct {
	Runtime          string                       `json:"runtime"`
	WarmPoolCount    int                          `json:"warmPoolCount"`
	WarmPoolTarget   int                          `json:"warmPoolTarget"`
	ActiveSandboxes  int                          `json:"activeSandboxes"`
	IdleSandboxes    int                          `json:"idleSandboxes"`
	MaxSandboxes     int                          `json:"maxSandboxes"`
	QueueDepth       int                          `json:"queueDepth"`
	MaxQueueDepth    int                          `json:"maxQueueDepth"`
	DiskUsedBytes    int64                        `json:"diskUsedBytes"`
	DiskTotalBytes   int64                        `json:"diskTotalBytes"`
	MemoryUsedBytes  int64                        `json:"memoryUsedBytes"`
	MemoryTotalBytes int64                        `json:"memoryTotalBytes"`
	Counters         SandboxStatsCountersResponse `json:"counters"`
}

// AdminAgentRuntimeStatsResponse 表示管理后台 Agent Runtime 状态与 sandboxd 统计。
type AdminAgentRuntimeStatsResponse struct {
	Enabled            bool                  `json:"enabled"`
	Configured         bool                  `json:"configured"`
	EndpointConfigured bool                  `json:"endpointConfigured"`
	Healthy            bool                  `json:"healthy"`
	ActiveRuns         int                   `json:"activeRuns"`
	Sandbox            *SandboxStatsResponse `json:"sandbox,omitempty"`
	Error              string                `json:"error,omitempty"`
}

// AdminAgentRuntimeStatsResponseDoc 供 Swagger 描述带信封的管理员状态响应。
type AdminAgentRuntimeStatsResponseDoc struct {
	ErrorMsg string                         `json:"errorMsg"`
	Data     AdminAgentRuntimeStatsResponse `json:"data"`
}

func toRunResponse(item domainagent.Run) AgentRunResponse {
	return AgentRunResponse{
		RunID:          item.RunID,
		UserID:         item.UserID,
		ConversationID: item.ConversationID,
		Status:         item.Status,
		ModelName:      item.ModelName,
		Prompt:         item.Prompt,
		FinalOutput:    item.FinalOutput,
		StepCount:      item.StepCount,
		MaxSteps:       item.MaxSteps,
		ErrorMessage:   item.ErrorMessage,
		StartedAt:      item.StartedAt,
		CompletedAt:    item.CompletedAt,
		CreatedAt:      item.CreatedAt,
		UpdatedAt:      item.UpdatedAt,
	}
}

func toTrajectoryEventResponse(item domainagent.TrajectoryEvent) AgentTrajectoryEventResponse {
	return AgentTrajectoryEventResponse{
		ID:        item.ID,
		RunID:     item.RunID,
		Seq:       item.Seq,
		EventType: item.EventType,
		Payload:   normalizeJSONRaw(item.PayloadJSON),
		CreatedAt: item.CreatedAt,
	}
}

func toApprovalResponse(item domainagent.Approval) AgentApprovalResponse {
	return AgentApprovalResponse{
		ApprovalID:     item.ApprovalID,
		RunID:          item.RunID,
		UserID:         item.UserID,
		ConversationID: item.ConversationID,
		ToolName:       item.ToolName,
		ToolSource:     item.ToolSource,
		RiskLevel:      item.RiskLevel,
		Summary:        item.Summary,
		Arguments:      normalizeJSONRaw(item.ArgumentsJSON),
		Status:         item.Status,
		DecisionNote:   item.DecisionNote,
		DecidedBy:      item.DecidedBy,
		DecidedAt:      item.DecidedAt,
		ExpiresAt:      item.ExpiresAt,
		CreatedAt:      item.CreatedAt,
	}
}

func toAdminStatsResponse(stats *appagent.AdminRuntimeStats) AdminAgentRuntimeStatsResponse {
	res := AdminAgentRuntimeStatsResponse{
		Enabled:            stats.Enabled,
		Configured:         stats.Configured,
		EndpointConfigured: stats.EndpointConfigured,
		Healthy:            stats.Healthy,
		ActiveRuns:         stats.ActiveRuns,
		Error:              stats.Error,
	}
	if stats.SandboxStats != nil {
		res.Sandbox = toSandboxStatsResponse(stats.SandboxStats)
	}
	return res
}

func toSandboxStatsResponse(s *portsandbox.Stats) *SandboxStatsResponse {
	return &SandboxStatsResponse{
		Runtime:          s.Runtime,
		WarmPoolCount:    s.WarmPoolCount,
		WarmPoolTarget:   s.WarmPoolTarget,
		ActiveSandboxes:  s.ActiveSandboxes,
		IdleSandboxes:    s.IdleSandboxes,
		MaxSandboxes:     s.MaxSandboxes,
		QueueDepth:       s.QueueDepth,
		MaxQueueDepth:    s.MaxQueueDepth,
		DiskUsedBytes:    s.DiskUsedBytes,
		DiskTotalBytes:   s.DiskTotalBytes,
		MemoryUsedBytes:  s.MemoryUsedBytes,
		MemoryTotalBytes: s.MemoryTotalBytes,
		Counters: SandboxStatsCountersResponse{
			TotalExecs:        s.Counters.TotalExecs,
			WarmHits:          s.Counters.WarmHits,
			ColdStarts:        s.Counters.ColdStarts,
			SessionReuses:     s.Counters.SessionReuses,
			LRUEvictions:      s.Counters.LRUEvictions,
			Timeouts:          s.Counters.Timeouts,
			OOMKills:          s.Counters.OOMKills,
			QuotaRejections:   s.Counters.QuotaRejections,
			SymlinkRejections: s.Counters.SymlinkRejections,
		},
	}
}

func normalizeJSONRaw(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}
