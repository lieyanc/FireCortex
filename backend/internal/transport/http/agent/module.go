package agent

// Module 聚合 Agent Runtime HTTP 路由与处理器。
type Module struct {
	Handler *Handler
}

// NewModule 创建 Agent Runtime HTTP 模块。
func NewModule(handler *Handler) *Module {
	return &Module{Handler: handler}
}
