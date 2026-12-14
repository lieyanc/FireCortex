package workspace

// Module 聚合工作区 HTTP 路由与处理器。
type Module struct {
	Handler *Handler
}

// NewModule 创建工作区 HTTP 模块。
func NewModule(handler *Handler) *Module {
	return &Module{Handler: handler}
}
