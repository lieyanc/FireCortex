package repository

// OpenWebUIUpstreamRow 描述从外部 OpenWebUI config 表读取的单个上游连接配置。
type OpenWebUIUpstreamRow struct {
	Provider       string
	Index          int
	BaseURL        string
	APIKey         string
	Enabled        bool
	PrefixID       string
	ModelIDs       []string
	Tags           []string
	AuthType       string
	ConnectionType string
	Headers        map[string]string
	IsAzure        bool
}

// OpenWebUIModelRow 描述从外部 OpenWebUI model 表（及可选 access_grant 表）读取的模型记录。
type OpenWebUIModelRow struct {
	ID                 string
	BaseModelID        string
	Name               string
	IsActive           bool
	MetaJSON           string
	ParamsJSON         string
	AccessControlJSON  string
	HasAccessControl   bool
	PublicAccessGrant  bool
	GrantedGroupIDs    []string
	HasAccessGrantRows bool
}

// OpenWebUILLMData 汇总从外部 OpenWebUI 数据库读取的上游、模型与分组元数据。
type OpenWebUILLMData struct {
	HasConfigTable      bool
	HasModelTable       bool
	HasAccessControlCol bool
	HasAccessGrantTable bool
	Upstreams           []OpenWebUIUpstreamRow
	Models              []OpenWebUIModelRow
	Groups              []OpenWebUIGroupRow
}
