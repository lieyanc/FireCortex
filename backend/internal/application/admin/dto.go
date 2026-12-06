package admin

import (
	"time"

	"github.com/lieyanc/FireCortex/backend/internal/application/userview"
	domainaudit "github.com/lieyanc/FireCortex/backend/internal/domain/audit"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
)

// UserListFilter 管理员用户列表过滤条件。
type UserListFilter struct {
	Query              string
	SubscriptionStatus string
	IdentityProvider   string
}

// PatchUserInput 管理员局部更新用户输入。
type PatchUserInput struct {
	AvatarURL             *string
	DisplayName           *string
	Email                 *string
	Phone                 *string
	Role                  *string
	Status                *string
	Timezone              *string
	Locale                *string
	ProfilePreferences    *string
	SubscriptionTier      *string
	SubscriptionExpiresAt *time.Time
	Reason                string
}

// OpenWebUIImportInput 描述 OpenWebUI 用户导入参数。
type OpenWebUIImportInput struct {
	DSN              string
	CreditMultiplier float64
	DryRun           bool
}

// OpenWebUIImportResult 描述 OpenWebUI 用户导入结果。
type OpenWebUIImportResult struct {
	Source                      string
	DedupeField                 string
	DedupeRule                  string
	Scanned                     int
	Imported                    int
	PasswordsPreserved          int
	SkippedExistingEmail        int
	SkippedDuplicateSourceEmail int
	SkippedInvalidEmail         int
	SkippedInvalidRow           int
	GroupsScanned               int
	GroupsCreated               int
	GroupsMatched               int
	GroupMembersAdded           int
	UserSettingsImported        int
	PersonalProvidersCreated    int
	PersonalProvidersMatched    int
	PersonalProvidersSkipped    int
}

// OpenWebUIConversationImportInput 描述 OpenWebUI 对话历史导入参数。
type OpenWebUIConversationImportInput struct {
	DSN        string
	DataDir    string
	RecentDays *int
	DryRun     bool
}

// OpenWebUIConversationImportResult 描述 OpenWebUI 对话历史导入结果。
type OpenWebUIConversationImportResult struct {
	Source                      string
	DedupeField                 string
	DedupeRule                  string
	RecentDays                  *int
	CutoffAt                    *time.Time
	Scanned                     int
	Imported                    int
	ImportedMessages            int
	ProjectsCreated             int
	ProjectsMatched             int
	SharesCreated               int
	FeedbacksImported           int
	AttachmentsImported         int
	SkippedOutsideTimeRange     int
	SkippedExistingConversation int
	SkippedUnmatchedUser        int
	SkippedEmptyConversation    int
	SkippedInvalidRow           int
}

// OpenWebUILLMImportInput 描述 OpenWebUI 上游与模型导入参数。
type OpenWebUILLMImportInput struct {
	DSN              string
	SyncRemoteModels bool
	DryRun           bool
}

// OpenWebUILLMImportResult 描述 OpenWebUI 上游与模型导入结果。
type OpenWebUILLMImportResult struct {
	Source                       string
	DedupeField                  string
	DedupeRule                   string
	SyncRemoteModels             bool
	UpstreamsScanned             int
	UpstreamsCreated             int
	UpstreamsMatched             int
	UpstreamsSkippedInvalid      int
	UpstreamsMissingAPIKey       int
	UpstreamsRemoteSynced        int
	UpstreamsRemoteSyncFailed    int
	ModelsScanned                int
	ModelsCreated                int
	ModelsMatched                int
	ModelsSkippedInvalid         int
	ModelsUnbound                int
	ModelIconsUploaded           int
	DisplayGroupsCreated         int
	RoutesCreated                int
	RoutesMatched                int
	GroupsCreated                int
	ModelPermissionBindingsAdded int
}

// OpenWebUIEntityImportSummary 描述单类工作区/系统资源的通用导入计数摘要。
type OpenWebUIEntityImportSummary struct {
	Scanned       int
	Created       int
	Matched       int
	Skipped       int
	UnmatchedUser int
}

// OpenWebUIKnowledgeImportSummary 描述 OpenWebUI 知识库与文件导入计数摘要。
type OpenWebUIKnowledgeImportSummary struct {
	KnowledgeScanned int
	KnowledgeCreated int
	KnowledgeMatched int
	KnowledgeSkipped int
	UnmatchedUser    int
	FilesScanned     int
	FilesImported    int
	FilesReused      int
	FilesSkipped     int
}

// OpenWebUIMCPImportSummary 描述 OpenWebUI MCP 工具服务器导入计数摘要。
type OpenWebUIMCPImportSummary struct {
	Scanned        int
	Created        int
	Matched        int
	Skipped        int
	ToolsSynced    int
	ToolSyncFailed int
}

// OpenWebUISettingsImportSummary 描述 OpenWebUI 全局系统设置导入计数摘要。
type OpenWebUISettingsImportSummary struct {
	Scanned     int
	Updated     int
	Skipped     int
	UpdatedKeys []string
}

// OpenWebUIFullImportInput 描述 OpenWebUI 全量/按需多数据类型导入参数。
type OpenWebUIFullImportInput struct {
	DSN              string
	DataDir          string
	Scopes           []string
	CreditMultiplier float64
	RecentDays       *int
	SyncRemoteModels bool
	SyncMCPTools     bool
	DryRun           bool
}

// OpenWebUIFullImportResult 描述 OpenWebUI 全量/按需多数据类型导入结果。
type OpenWebUIFullImportResult struct {
	Source          string
	DryRun          bool
	Scopes          []string
	Users           *OpenWebUIImportResult
	LLM             *OpenWebUILLMImportResult
	Prompts         *OpenWebUIEntityImportSummary
	Skills          *OpenWebUIEntityImportSummary
	Memories        *OpenWebUIEntityImportSummary
	KnowledgeBases  *OpenWebUIKnowledgeImportSummary
	MCPServers      *OpenWebUIMCPImportSummary
	Announcements   *OpenWebUIEntityImportSummary
	SystemSettings  *OpenWebUISettingsImportSummary
	RedemptionCodes *OpenWebUIEntityImportSummary
	Conversations   *OpenWebUIConversationImportResult
}

// UserResult 用户响应数据（内部传输，不携带序列化标记）。
type UserResult struct {
	User userview.UserView
}

// RevokeUserSessionsResult 管理员吊销用户会话响应数据（内部传输，不携带序列化标记）。
type RevokeUserSessionsResult struct {
	Revoked bool
}

// UpdateUserStatusResult 管理员更新用户状态响应数据（内部传输，不携带序列化标记）。
type UpdateUserStatusResult struct {
	User userview.UserView
}

// ResetUserPasswordResult 管理员重置密码响应数据（内部传输，不携带序列化标记）。
type ResetUserPasswordResult struct {
	Reset bool
}

// DeleteUserResult 管理员删除用户响应数据（内部传输，不携带序列化标记）。
type DeleteUserResult struct {
	Deleted bool
}

// UserAuthEventsResult 用户认证事件分页数据（内部传输，不携带序列化标记）。
type UserAuthEventsResult struct {
	Total   int64
	Results []domainuser.AuthEvent
}

// AuditLogsResult 审计日志分页数据（内部传输，不携带序列化标记）。
type AuditLogsResult struct {
	Total   int64
	Results []domainaudit.Log
}
