package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	appagent "github.com/lieyanc/FireCortex/backend/internal/application/agent"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/shared/lifecycle"
	"github.com/lieyanc/FireCortex/backend/internal/shared/pagination"
	"github.com/lieyanc/FireCortex/backend/internal/shared/response"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

const sseKeepaliveInterval = 20 * time.Second

// Handler 处理云端 Agent Runtime、Trajectory 断线续传流、HITL 审批与管理员观测接口。
type Handler struct {
	service  *appagent.Service
	shutdown *lifecycle.Shutdown
}

// NewHandler 创建 Agent HTTP 处理器。
func NewHandler(service *appagent.Service, shutdown *lifecycle.Shutdown) *Handler {
	return &Handler{
		service:  service,
		shutdown: shutdown,
	}
}

func requestMetaFromContext(c *gin.Context) appagent.RequestMeta {
	return appagent.RequestMeta{
		RequestID: middleware.MustRequestID(c),
		IP:        c.ClientIP(),
		UserAgent: c.Request.UserAgent(),
	}
}

// StartRun godoc
// @Summary 发起后台 Agent 运行
// @Description 创建并异步启动独立于单次 HTTP 请求的多步 Agent 任务，客户端可通过 stream 接口按 last_event_id 实时订阅与断线续传
// @Tags agent
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body StartAgentRunRequest true "Agent 运行请求"
// @Success 200 {object} AgentRunResponseDoc
// @Router /agent/runs [post]
func (h *Handler) StartRun(c *gin.Context) {
	var req StartAgentRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.InvalidRequestBody(c, err)
		return
	}
	run, err := h.service.StartRun(c.Request.Context(), appagent.StartRunInput{
		UserID:               middleware.MustUserID(c),
		ConversationID:       req.ConversationID,
		ConversationPublicID: req.ConversationPublicID,
		Prompt:               req.Prompt,
		ModelName:            req.Model,
		ToolIDs:              req.ToolIDs,
		RequireApprovalTools: req.RequireApprovalTools,
		MaxSteps:             req.MaxSteps,
		Meta:                 requestMetaFromContext(c),
	})
	if err != nil {
		handleAgentError(c, err)
		return
	}
	response.Success(c, toRunResponse(*run))
}

// ListRuns godoc
// @Summary 分页查询 Agent 运行列表
// @Tags agent
// @Produce json
// @Security BearerAuth
// @Param conversationId query string false "按会话 ID 或公开 ID 筛选"
// @Param status query string false "按运行状态筛选(running/waiting_approval/completed/failed/canceled)"
// @Param page query int false "页码（默认 1）"
// @Param page_size query int false "每页条数（默认 20）"
// @Success 200 {object} AgentRunPageResponseDoc
// @Router /agent/runs [get]
func (h *Handler) ListRuns(c *gin.Context) {
	page, pageSize := pagination.Parse(c.Query("page"), c.Query("page_size"))
	runs, total, err := h.service.ListRuns(
		c.Request.Context(),
		middleware.MustUserID(c),
		c.Query("conversationId"),
		c.Query("status"),
		page,
		pageSize,
	)
	if err != nil {
		handleAgentError(c, err)
		return
	}
	results := make([]AgentRunResponse, 0, len(runs))
	for _, item := range runs {
		results = append(results, toRunResponse(item))
	}
	response.SuccessPage(c, total, results)
}

// GetRun godoc
// @Summary 查询单次 Agent 运行详情、轨迹与待审批列表
// @Tags agent
// @Produce json
// @Security BearerAuth
// @Param runId path string true "Agent 运行 ID"
// @Success 200 {object} AgentRunDetailResponseDoc
// @Router /agent/runs/{runId} [get]
func (h *Handler) GetRun(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("runId"))
	if runID == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidRunID)
		return
	}
	detail, err := h.service.GetRunDetail(c.Request.Context(), middleware.MustUserID(c), runID)
	if err != nil {
		handleAgentError(c, err)
		return
	}
	events := make([]AgentTrajectoryEventResponse, 0, len(detail.Events))
	for _, ev := range detail.Events {
		events = append(events, toTrajectoryEventResponse(ev))
	}
	approvals := make([]AgentApprovalResponse, 0, len(detail.PendingApprovals))
	for _, apr := range detail.PendingApprovals {
		approvals = append(approvals, toApprovalResponse(apr))
	}
	response.Success(c, AgentRunDetailResponse{
		Run:              toRunResponse(detail.Run),
		Events:           events,
		PendingApprovals: approvals,
	})
}

// StreamRun godoc
// @Summary 订阅 Agent 轨迹事件流（SSE 断点续传）
// @Description 以 text/event-stream 推送 Append-Only Trajectory 事件；支持 last_event_id 查询参数或 Last-Event-ID 请求头从上次断开处无损续流
// @Tags agent
// @Produce text/event-stream
// @Security BearerAuth
// @Param runId path string true "Agent 运行 ID"
// @Param last_event_id query int false "已接收的最后事件序号（优先于 Last-Event-ID 请求头）"
// @Param Last-Event-ID header string false "标准 SSE 断点续传事件序号"
// @Success 200 {string} string "SSE event stream"
// @Router /agent/runs/{runId}/stream [get]
func (h *Handler) StreamRun(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("runId"))
	if runID == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidRunID)
		return
	}
	afterSeq, err := parseLastEventID(c)
	if err != nil {
		response.InvalidQueryParam(c, "last_event_id")
		return
	}

	userID := middleware.MustUserID(c)
	stream, err := h.service.SubscribeRunStream(c.Request.Context(), userID, runID, afterSeq)
	if err != nil {
		handleAgentError(c, err)
		return
	}
	defer stream.Close()

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	lastSentSeq := afterSeq
	terminalSent := false
	writeSSE := func(ev domainagent.TrajectoryEvent) bool {
		if ev.Seq <= lastSentSeq {
			return true
		}
		dto := toTrajectoryEventResponse(ev)
		encoded, marshalErr := json.Marshal(dto)
		if marshalErr != nil {
			return true
		}
		frame := fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.EventType, encoded)
		if _, writeErr := c.Writer.Write([]byte(frame)); writeErr != nil {
			return false
		}
		c.Writer.Flush()
		lastSentSeq = ev.Seq
		if domainagent.IsTerminalEventType(ev.EventType) {
			terminalSent = true
		}
		return true
	}

	for _, ev := range stream.Replay {
		if !writeSSE(ev) {
			return
		}
	}
	if terminalSent || domainagent.IsTerminalRunStatus(stream.Run.Status) || stream.Live == nil {
		return
	}

	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-h.shutdown.Done():
			// 关停排空：立即释放 SSE 连接，客户端重连后按 last_event_id 从持久化轨迹续传。
			return
		case <-keepalive.C:
			if _, writeErr := c.Writer.Write([]byte(": keepalive\n\n")); writeErr != nil {
				return
			}
			c.Writer.Flush()
		case ev, ok := <-stream.Live:
			if !ok {
				return
			}
			if ev.Seq <= lastSentSeq {
				continue
			}
			// 若实时通道发生跳号（例如慢消费者丢帧），自动从数据库补拉缺口保证严格连续。
			if ev.Seq > lastSentSeq+1 {
				missed, listErr := h.service.ListTrajectoryEventsAfter(c.Request.Context(), userID, runID, lastSentSeq)
				if listErr == nil {
					for _, m := range missed {
						if !writeSSE(m) {
							return
						}
						if terminalSent {
							return
						}
					}
					if ev.Seq <= lastSentSeq {
						continue
					}
				}
			}
			if !writeSSE(ev) {
				return
			}
			if terminalSent {
				return
			}
		}
	}
}

// CancelRun godoc
// @Summary 取消正在执行的 Agent 运行
// @Description 立即取消后台运行上下文并中断正在执行的沙箱命令
// @Tags agent
// @Produce json
// @Security BearerAuth
// @Param runId path string true "Agent 运行 ID"
// @Success 200 {object} AgentRunResponseDoc
// @Router /agent/runs/{runId}/cancel [post]
func (h *Handler) CancelRun(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("runId"))
	if runID == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidRunID)
		return
	}
	run, err := h.service.CancelRun(c.Request.Context(), middleware.MustUserID(c), runID, requestMetaFromContext(c))
	if err != nil {
		handleAgentError(c, err)
		return
	}
	response.Success(c, toRunResponse(*run))
}

// ReleaseSandbox godoc
// @Summary 主动释放运行关联的按需沙箱
// @Description 回收沙箱计算资源，用户持久化云盘工作区文件保持不变
// @Tags agent
// @Produce json
// @Security BearerAuth
// @Param runId path string true "Agent 运行 ID"
// @Success 200 {object} AgentReleaseSandboxResponseDoc
// @Router /agent/runs/{runId}/release-sandbox [post]
func (h *Handler) ReleaseSandbox(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("runId"))
	if runID == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidRunID)
		return
	}
	if err := h.service.ReleaseSandbox(c.Request.Context(), middleware.MustUserID(c), runID, requestMetaFromContext(c)); err != nil {
		handleAgentError(c, err)
		return
	}
	response.Success(c, AgentReleaseSandboxResponse{Released: true})
}

// ListApprovals godoc
// @Summary 查询当前用户的 HITL 审批列表
// @Tags agent
// @Produce json
// @Security BearerAuth
// @Param status query string false "按审批状态筛选(pending/approved/rejected/expired)"
// @Param conversationId query string false "按会话 ID 或公开 ID 筛选"
// @Param page query int false "页码（默认 1）"
// @Param page_size query int false "每页条数（默认 20）"
// @Success 200 {object} AgentApprovalPageResponseDoc
// @Router /agent/approvals [get]
func (h *Handler) ListApprovals(c *gin.Context) {
	page, pageSize := pagination.Parse(c.Query("page"), c.Query("page_size"))
	approvals, total, err := h.service.ListApprovals(
		c.Request.Context(),
		middleware.MustUserID(c),
		c.Query("conversationId"),
		c.Query("status"),
		page,
		pageSize,
	)
	if err != nil {
		handleAgentError(c, err)
		return
	}
	results := make([]AgentApprovalResponse, 0, len(approvals))
	for _, item := range approvals {
		results = append(results, toApprovalResponse(item))
	}
	response.SuccessPage(c, total, results)
}

// DecideApproval godoc
// @Summary 提交高风险工具人工审批决策（批准或拒绝）
// @Tags agent
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param approvalId path string true "审批请求 ID"
// @Param request body DecideAgentApprovalRequest true "审批决策"
// @Success 200 {object} AgentApprovalResponseDoc
// @Router /agent/approvals/{approvalId}/decision [post]
func (h *Handler) DecideApproval(c *gin.Context) {
	approvalID := strings.TrimSpace(c.Param("approvalId"))
	if approvalID == "" {
		response.ErrorFrom(c, http.StatusBadRequest, errInvalidApprovalID)
		return
	}
	var req DecideAgentApprovalRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.InvalidRequestBody(c, err)
		return
	}
	resolved, err := h.service.DecideApproval(c.Request.Context(), appagent.DecideApprovalInput{
		UserID:     middleware.MustUserID(c),
		ApprovalID: approvalID,
		Approved:   *req.Approved,
		Note:       req.Note,
		Meta:       requestMetaFromContext(c),
	})
	if err != nil {
		handleAgentError(c, err)
		return
	}
	response.Success(c, toApprovalResponse(*resolved))
}

// GetAdminStats godoc
// @Summary 查询 Agent Runtime 与 sandboxd 集群容量与健康水位
// @Description 管理员随时可查询（即使未启用也返回配置状态），用于运维监控面板展示
// @Tags admin/agent-runtime
// @Produce json
// @Security BearerAuth
// @Success 200 {object} AdminAgentRuntimeStatsResponseDoc
// @Router /admin/agent-runtime/stats [get]
func (h *Handler) GetAdminStats(c *gin.Context) {
	stats, err := h.service.GetAdminStats(c.Request.Context())
	if err != nil {
		handleAgentError(c, err)
		return
	}
	response.Success(c, toAdminStatsResponse(stats))
}

func parseLastEventID(c *gin.Context) (int64, error) {
	raw := strings.TrimSpace(c.Query("last_event_id"))
	if raw == "" {
		raw = strings.TrimSpace(c.Query("lastEventId"))
	}
	if raw == "" {
		raw = strings.TrimSpace(c.GetHeader("Last-Event-ID"))
	}
	if raw == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed < 0 {
		return 0, errors.New("invalid last_event_id")
	}
	return parsed, nil
}

func handleAgentError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, appagent.ErrAgentDisabled):
		middleware.WriteFeatureDisabled(c, "agentWorkspace")
	case errors.Is(err, appagent.ErrInvalidInput):
		response.ErrorFrom(c, http.StatusBadRequest, err)
	case errors.Is(err, appagent.ErrRunNotFound),
		errors.Is(err, appagent.ErrApprovalNotFound),
		errors.Is(err, appagent.ErrConversationNotFound):
		response.ErrorFrom(c, http.StatusNotFound, err)
	case errors.Is(err, appagent.ErrApprovalAlreadyResolved):
		response.ErrorFrom(c, http.StatusConflict, err)
	case errors.Is(err, appagent.ErrAgentUnavailable),
		errors.Is(err, appagent.ErrModelUnavailable):
		response.ErrorFrom(c, http.StatusServiceUnavailable, err)
	default:
		response.InternalError(c, err)
	}
}
