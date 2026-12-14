package workspace

import (
	"github.com/gin-gonic/gin"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

// RegisterRoutes 注册受 agentWorkspace 能力位保护的用户工作区路由。
func (m *Module) RegisterRoutes(authRequired *gin.RouterGroup, gate middleware.FeatureGate) {
	ws := authRequired.Group("/workspace", gate.Require("agentWorkspace"))
	ws.GET("/entries", m.Handler.ListEntries)
	ws.GET("/file", m.Handler.ReadFile)
	ws.PUT("/file", m.Handler.WriteFile)
	ws.POST("/upload", m.Handler.UploadFile)
	ws.DELETE("/entry", m.Handler.DeleteEntry)
	ws.POST("/move", m.Handler.MoveEntry)
	ws.GET("/search", m.Handler.SearchFiles)
	ws.GET("/quota", m.Handler.GetQuota)
}
