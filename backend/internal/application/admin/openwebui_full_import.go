package admin

import (
	"context"
	"errors"
	"strings"

	auditapp "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const (
	OpenWebUIScopeUsers           = "users"
	OpenWebUIScopeLLM             = "llm"
	OpenWebUIScopePrompts         = "prompts"
	OpenWebUIScopeSkills          = "skills"
	OpenWebUIScopeMemories        = "memories"
	OpenWebUIScopeKnowledgeBases  = "knowledge_bases"
	OpenWebUIScopeMCP             = "mcp"
	OpenWebUIScopeAnnouncements   = "announcements"
	OpenWebUIScopeSettings        = "settings"
	OpenWebUIScopeRedemptionCodes = "redemption_codes"
	OpenWebUIScopeConversations   = "conversations"

	openWebUIFullAuditAction   = "admin_import_openwebui_full"
	openWebUIFullAuditResource = "openwebui"
)

var openWebUIOrderedScopes = []string{
	OpenWebUIScopeUsers,
	OpenWebUIScopeLLM,
	OpenWebUIScopePrompts,
	OpenWebUIScopeSkills,
	OpenWebUIScopeMemories,
	OpenWebUIScopeKnowledgeBases,
	OpenWebUIScopeMCP,
	OpenWebUIScopeAnnouncements,
	OpenWebUIScopeSettings,
	OpenWebUIScopeRedemptionCodes,
	OpenWebUIScopeConversations,
}

var openWebUILocalModeDefaultScopes = []string{
	OpenWebUIScopeLLM,
	OpenWebUIScopePrompts,
	OpenWebUIScopeSkills,
	OpenWebUIScopeMemories,
	OpenWebUIScopeKnowledgeBases,
	OpenWebUIScopeMCP,
	OpenWebUIScopeSettings,
	OpenWebUIScopeConversations,
}

// ImportOpenWebUI 按依赖顺序一次性编排导入 OpenWebUI 全部或指定子集的可迁移数据。
func (s *Service) ImportOpenWebUI(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	input OpenWebUIFullImportInput,
	ip string,
	userAgent string,
) (*OpenWebUIFullImportResult, error) {
	if _, err := s.getActorUser(ctx, actorUserID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.DSN) == "" {
		return nil, ErrInvalidImportDSN
	}
	if !validCreditMultiplier(input.CreditMultiplier) {
		return nil, ErrInvalidImportMultiplier
	}
	if input.RecentDays != nil && (*input.RecentDays <= 0 || *input.RecentDays > openWebUIConversationImportMaxDays) {
		return nil, ErrInvalidImportRecentDays
	}

	scopes, scopeSet, err := normalizeOpenWebUIImportScopes(input.Scopes, s.localMode)
	if err != nil {
		return nil, err
	}

	result := &OpenWebUIFullImportResult{
		Source: openWebUIImportSource,
		DryRun: input.DryRun,
		Scopes: scopes,
	}

	// 1. 用户、用户组、偏好设置与个人自带接口（必须在其他个人资源之前导入，以便邮箱关联命中）。
	if scopeSet[OpenWebUIScopeUsers] && !s.localMode {
		usersRes, usersErr := s.ImportOpenWebUIUsers(ctx, requestID, actorUserID, OpenWebUIImportInput{
			DSN:              input.DSN,
			CreditMultiplier: input.CreditMultiplier,
			DryRun:           input.DryRun,
		}, ip, userAgent)
		if usersErr != nil {
			return nil, usersErr
		}
		result.Users = usersRes
	}

	// 2. LLM 上游连接、平台模型、路由绑定、自定义图标与标签分组。
	if scopeSet[OpenWebUIScopeLLM] {
		llmRes, llmErr := s.ImportOpenWebUILLM(ctx, requestID, actorUserID, OpenWebUILLMImportInput{
			DSN:              input.DSN,
			SyncRemoteModels: input.SyncRemoteModels,
			DryRun:           input.DryRun,
		}, ip, userAgent)
		if llmErr != nil {
			return nil, llmErr
		}
		result.LLM = llmRes
	}

	// 3. 一次性加载工作区/系统数据（提示词、技能、记忆、知识库、文件、文件夹、反馈、MCP、公告、系统设置、兑换码）。
	needWorkspace := scopeSet[OpenWebUIScopePrompts] ||
		scopeSet[OpenWebUIScopeSkills] ||
		scopeSet[OpenWebUIScopeMemories] ||
		scopeSet[OpenWebUIScopeKnowledgeBases] ||
		scopeSet[OpenWebUIScopeMCP] ||
		scopeSet[OpenWebUIScopeAnnouncements] ||
		scopeSet[OpenWebUIScopeSettings] ||
		scopeSet[OpenWebUIScopeRedemptionCodes] ||
		scopeSet[OpenWebUIScopeConversations]

	var workspace *repository.OpenWebUIWorkspaceData
	if needWorkspace {
		loader := s.resolveOpenWebUIWorkspaceLoader()
		if loader != nil {
			workspace, err = loader.LoadOpenWebUIWorkspace(ctx, input.DSN)
			if err != nil {
				if errors.Is(err, repository.ErrInvalidInput) {
					return nil, ErrInvalidImportDSN
				}
				return nil, ErrOpenWebUIImportFailed
			}
		} else if scopeSet[OpenWebUIScopePrompts] ||
			scopeSet[OpenWebUIScopeSkills] ||
			scopeSet[OpenWebUIScopeMemories] ||
			scopeSet[OpenWebUIScopeKnowledgeBases] ||
			scopeSet[OpenWebUIScopeMCP] ||
			scopeSet[OpenWebUIScopeAnnouncements] ||
			scopeSet[OpenWebUIScopeSettings] ||
			scopeSet[OpenWebUIScopeRedemptionCodes] {
			return nil, ErrOpenWebUIImportFailed
		}
	}
	if workspace == nil {
		workspace = &repository.OpenWebUIWorkspaceData{}
	}

	needWorkspaceUsers := scopeSet[OpenWebUIScopePrompts] ||
		scopeSet[OpenWebUIScopeSkills] ||
		scopeSet[OpenWebUIScopeMemories] ||
		scopeSet[OpenWebUIScopeKnowledgeBases]
	var workspaceUsers map[string]domainuser.User
	if needWorkspaceUsers {
		workspaceUsers, err = s.lookupOpenWebUIWorkspaceUsers(ctx, workspace)
		if err != nil {
			return nil, err
		}
	}

	// 4. 预制提示词。
	if scopeSet[OpenWebUIScopePrompts] {
		promptsRes, promptsErr := s.importOpenWebUIPrompts(ctx, actorUserID, workspace.Prompts, workspaceUsers, input.DryRun)
		if promptsErr != nil {
			return nil, promptsErr
		}
		result.Prompts = promptsRes
	}

	// 5. 技能。
	if scopeSet[OpenWebUIScopeSkills] {
		skillsRes, skillsErr := s.importOpenWebUISkills(ctx, actorUserID, workspace.Skills, workspaceUsers, input.DryRun)
		if skillsErr != nil {
			return nil, skillsErr
		}
		result.Skills = skillsRes
	}

	// 6. 用户长期记忆。
	if scopeSet[OpenWebUIScopeMemories] {
		memoriesRes, memoriesErr := s.importOpenWebUIMemories(ctx, actorUserID, workspace.Memories, workspaceUsers, input.DryRun)
		if memoriesErr != nil {
			return nil, memoriesErr
		}
		result.Memories = memoriesRes
	}

	// 7. 知识库与文件。
	if scopeSet[OpenWebUIScopeKnowledgeBases] {
		kbRes, kbErr := s.importOpenWebUIKnowledgeBases(ctx, actorUserID, input.DataDir, workspace.KnowledgeBases, workspace.Files, workspaceUsers, input.DryRun)
		if kbErr != nil {
			return nil, kbErr
		}
		result.KnowledgeBases = kbRes
	}

	// 8. MCP 工具服务器（可选同步工具列表）。
	if scopeSet[OpenWebUIScopeMCP] {
		mcpRes, mcpErr := s.importOpenWebUIMCPServers(ctx, requestID, workspace.MCPServers, input.SyncMCPTools, input.DryRun)
		if mcpErr != nil {
			return nil, mcpErr
		}
		result.MCPServers = mcpRes
	}

	// 9. 站点横幅公告。
	if scopeSet[OpenWebUIScopeAnnouncements] && !s.localMode {
		annRes, annErr := s.importOpenWebUIAnnouncements(ctx, actorUserID, workspace.Banners, input.DryRun)
		if annErr != nil {
			return nil, annErr
		}
		result.Announcements = annRes
	}

	// 10. 全局系统设置。
	if scopeSet[OpenWebUIScopeSettings] {
		settingsRes, settingsErr := s.importOpenWebUISystemSettings(ctx, workspace.SystemSettings, input.DryRun)
		if settingsErr != nil {
			return nil, settingsErr
		}
		result.SystemSettings = settingsRes
	}

	// 11. 积分兑换码（兼容第三方积分插件表）。
	if scopeSet[OpenWebUIScopeRedemptionCodes] && !s.localMode {
		redRes, redErr := s.importOpenWebUIRedemptionCodes(ctx, actorUserID, workspace.RedemptionCodes, input.CreditMultiplier, input.DryRun)
		if redErr != nil {
			return nil, redErr
		}
		result.RedemptionCodes = redRes
	}

	// 12. 对话历史（含项目文件夹、分享链接、反馈与多模态附件）。
	if scopeSet[OpenWebUIScopeConversations] {
		var preloaded *openWebUIConversationExtras
		if s.resolveOpenWebUIWorkspaceLoader() != nil {
			preloaded = &openWebUIConversationExtras{
				folders:   workspace.Folders,
				feedbacks: workspace.Feedbacks,
				files:     workspace.Files,
			}
		}
		convRes, convErr := s.importOpenWebUIConversationsInternal(ctx, requestID, actorUserID, OpenWebUIConversationImportInput{
			DSN:        input.DSN,
			DataDir:    input.DataDir,
			RecentDays: input.RecentDays,
			DryRun:     input.DryRun,
		}, ip, userAgent, preloaded)
		if convErr != nil {
			return nil, convErr
		}
		result.Conversations = convRes
	}

	if !input.DryRun {
		s.writeOpenWebUIFullImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
	}
	return result, nil
}

func (s *Service) resolveOpenWebUIWorkspaceLoader() openWebUIWorkspaceLoader {
	if s.openWebUIWorkspaceLoader != nil {
		return s.openWebUIWorkspaceLoader
	}
	if l, ok := s.openWebUIRowLoader.(openWebUIWorkspaceLoader); ok && l != nil {
		return l
	}
	if l, ok := s.openWebUIChatLoader.(openWebUIWorkspaceLoader); ok && l != nil {
		return l
	}
	if l, ok := s.openWebUILLMLoader.(openWebUIWorkspaceLoader); ok && l != nil {
		return l
	}
	return nil
}

func normalizeOpenWebUIImportScopes(raw []string, localMode bool) ([]string, map[string]bool, error) {
	validSet := make(map[string]struct{}, len(openWebUIOrderedScopes))
	for _, scope := range openWebUIOrderedScopes {
		validSet[scope] = struct{}{}
	}

	requested := make(map[string]bool, len(openWebUIOrderedScopes))
	if len(raw) == 0 {
		defaults := openWebUIOrderedScopes
		if localMode {
			defaults = openWebUILocalModeDefaultScopes
		}
		for _, scope := range defaults {
			requested[scope] = true
		}
	} else {
		for _, item := range raw {
			scope := strings.ToLower(strings.TrimSpace(item))
			if scope == "" {
				continue
			}
			if _, ok := validSet[scope]; !ok {
				return nil, nil, ErrInvalidImportScope
			}
			if localMode && (scope == OpenWebUIScopeUsers || scope == OpenWebUIScopeAnnouncements || scope == OpenWebUIScopeRedemptionCodes) {
				continue
			}
			requested[scope] = true
		}
		if len(requested) == 0 {
			return nil, nil, ErrInvalidImportScope
		}
	}

	ordered := make([]string, 0, len(requested))
	for _, scope := range openWebUIOrderedScopes {
		if requested[scope] {
			ordered = append(ordered, scope)
		}
	}
	return ordered, requested, nil
}

func (s *Service) writeOpenWebUIFullImportAudit(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	ip string,
	userAgent string,
	result *OpenWebUIFullImportResult,
) {
	if result == nil {
		return
	}
	detail := map[string]any{
		"source": result.Source,
		"scopes": result.Scopes,
	}
	if result.Prompts != nil {
		detail["prompts_created"] = result.Prompts.Created
		detail["prompts_matched"] = result.Prompts.Matched
	}
	if result.Skills != nil {
		detail["skills_created"] = result.Skills.Created
		detail["skills_matched"] = result.Skills.Matched
	}
	if result.Memories != nil {
		detail["memories_created"] = result.Memories.Created
		detail["memories_matched"] = result.Memories.Matched
	}
	if result.KnowledgeBases != nil {
		detail["knowledge_bases_created"] = result.KnowledgeBases.KnowledgeCreated
		detail["knowledge_files_imported"] = result.KnowledgeBases.FilesImported
	}
	if result.MCPServers != nil {
		detail["mcp_servers_created"] = result.MCPServers.Created
		detail["mcp_tools_synced"] = result.MCPServers.ToolsSynced
	}
	if result.Announcements != nil {
		detail["announcements_created"] = result.Announcements.Created
	}
	if result.SystemSettings != nil {
		detail["system_settings_updated"] = result.SystemSettings.Updated
	}
	if result.RedemptionCodes != nil {
		detail["redemption_codes_created"] = result.RedemptionCodes.Created
	}
	s.auditService.Write(ctx, auditapp.WriteInput{
		RequestID:   requestID,
		ActorUserID: actorUserID,
		Action:      openWebUIFullAuditAction,
		Resource:    openWebUIFullAuditResource,
		ResourceID:  openWebUIImportSource,
		IP:          ip,
		UserAgent:   userAgent,
		Detail:      detail,
	})
}
