package agent

import (
	"github.com/gin-gonic/gin"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

// RegisterRoutes 注册受 agentWorkspace 能力位保护的用户端 Agent 与 HITL 路由。
func (m *Module) RegisterRoutes(authRequired *gin.RouterGroup, gate middleware.FeatureGate) {
	ag := authRequired.Group("/agent", gate.Require("agentWorkspace"))
	ag.POST("/runs", m.Handler.StartRun)
	ag.GET("/runs", m.Handler.ListRuns)
	ag.GET("/runs/:runId", m.Handler.GetRun)
	ag.GET("/runs/:runId/stream", m.Handler.StreamRun)
	ag.POST("/runs/:runId/cancel", m.Handler.CancelRun)
	ag.POST("/runs/:runId/release-sandbox", m.Handler.ReleaseSandbox)
	ag.GET("/approvals", m.Handler.ListApprovals)
	ag.POST("/approvals/:approvalId/decision", m.Handler.DecideApproval)
}

// RegisterAdminRoutes 注册管理员观测路由（即使能力位未启用也可查询状态）。
func (m *Module) RegisterAdminRoutes(adminGroup *gin.RouterGroup) {
	adminGroup.GET("/agent-runtime/stats", m.Handler.GetAdminStats)
}
