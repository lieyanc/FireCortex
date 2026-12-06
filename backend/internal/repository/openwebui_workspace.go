package repository

// OpenWebUIPromptRow 描述从外部 OpenWebUI prompt 表读取的预制提示词记录。
type OpenWebUIPromptRow struct {
	SourceID            string
	Command             string
	SourceUserID        string
	UserEmail           string
	Title               string
	Content             string
	Description         string
	IsActive            bool
	AccessControlJSON   string
	HasAccessControl    bool
	HasAccessControlCol bool
	HasAccessGrantTable bool
	HasAccessGrantRows  bool
	PublicAccessGrant   bool
}

// OpenWebUISkillRow 描述从外部 OpenWebUI skill 表读取的技能记录。
type OpenWebUISkillRow struct {
	SourceID            string
	Name                string
	SourceUserID        string
	UserEmail           string
	Description         string
	Content             string
	IsActive            bool
	AccessControlJSON   string
	HasAccessControl    bool
	HasAccessControlCol bool
	HasAccessGrantTable bool
	HasAccessGrantRows  bool
	PublicAccessGrant   bool
}

// OpenWebUIMemoryRow 描述从外部 OpenWebUI memory 表读取的用户长期记忆记录。
type OpenWebUIMemoryRow struct {
	SourceID     string
	SourceUserID string
	UserEmail    string
	Content      string
	CreatedAtRaw string
	UpdatedAtRaw string
}

// OpenWebUIFolderRow 描述从外部 OpenWebUI folder 表读取的对话文件夹记录。
type OpenWebUIFolderRow struct {
	SourceID     string
	ParentID     string
	SourceUserID string
	UserEmail    string
	Name         string
	DataJSON     string
	CreatedAtRaw string
	UpdatedAtRaw string
}

// OpenWebUIFeedbackRow 描述从外部 OpenWebUI feedback 表读取的消息反馈记录。
type OpenWebUIFeedbackRow struct {
	SourceID     string
	SourceUserID string
	UserEmail    string
	Type         string
	DataJSON     string
	MetaJSON     string
	CreatedAtRaw string
}

// OpenWebUIFileRow 描述从外部 OpenWebUI file 表读取的文件记录。
type OpenWebUIFileRow struct {
	SourceID     string
	SourceUserID string
	UserEmail    string
	Filename     string
	Path         string
	Hash         string
	DataJSON     string
	MetaJSON     string
	CreatedAtRaw string
}

// OpenWebUIKnowledgeRow 描述从外部 OpenWebUI knowledge 表读取的知识库记录。
type OpenWebUIKnowledgeRow struct {
	SourceID            string
	SourceUserID        string
	UserEmail           string
	Name                string
	Description         string
	DataJSON            string
	MetaJSON            string
	FileIDs             []string
	AccessControlJSON   string
	HasAccessControl    bool
	HasAccessControlCol bool
	HasAccessGrantTable bool
	HasAccessGrantRows  bool
	PublicAccessGrant   bool
}

// OpenWebUIMCPServerRow 描述从外部 OpenWebUI config 表读取的 MCP 工具服务器连接。
type OpenWebUIMCPServerRow struct {
	SourceID    string
	Name        string
	URL         string
	Type        string
	AuthType    string
	Key         string
	Headers     map[string]string
	Enabled     bool
	Description string
}

// OpenWebUIBannerRow 描述从外部 OpenWebUI config 表读取的站点横幅公告。
type OpenWebUIBannerRow struct {
	SourceID     string
	Type         string
	Title        string
	Content      string
	Dismissible  bool
	TimestampRaw string
}

// OpenWebUISystemSettings 描述从外部 OpenWebUI config 表读取的可映射全局设置。
type OpenWebUISystemSettings struct {
	EnableSignup            *bool
	EnableDirectConnections *bool
	DefaultModels           []string
	DefaultSystemPrompt     string
	TitleGenPrompt          string
	TagsGenPrompt           string
	TaskModel               string
	EmbeddingEngine         string
	EmbeddingOpenAIBaseURL  string
	EmbeddingOpenAIAPIKey   string
	EmbeddingModel          string
	RAGChunkSize            *int
	RAGChunkOverlap         *int
	RAGTopK                 *int
	RAGHybridSearch         *bool
	RAGRelevanceThreshold   *float64
}

// OpenWebUIRedemptionCodeRow 描述从外部 OpenWebUI 计费扩展 redemption_code 表读取的兑换码记录。
type OpenWebUIRedemptionCodeRow struct {
	Code         string
	CreditValue  float64
	IsRedeemed   bool
	ExpiresAtRaw string
	CreatedAtRaw string
	Description  string
}

// OpenWebUIWorkspaceData 汇总从外部 OpenWebUI 数据库读取的工作区与系统配置数据。
type OpenWebUIWorkspaceData struct {
	HasPromptTable         bool
	HasSkillTable          bool
	HasMemoryTable         bool
	HasKnowledgeTable      bool
	HasFileTable           bool
	HasFolderTable         bool
	HasFeedbackTable       bool
	HasConfigTable         bool
	HasRedemptionCodeTable bool
	Prompts                []OpenWebUIPromptRow
	Skills                 []OpenWebUISkillRow
	Memories               []OpenWebUIMemoryRow
	KnowledgeBases         []OpenWebUIKnowledgeRow
	Files                  []OpenWebUIFileRow
	Folders                []OpenWebUIFolderRow
	Feedbacks              []OpenWebUIFeedbackRow
	MCPServers             []OpenWebUIMCPServerRow
	Banners                []OpenWebUIBannerRow
	SystemSettings         OpenWebUISystemSettings
	RedemptionCodes        []OpenWebUIRedemptionCodeRow
}
