package admin

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	appannouncement "github.com/lieyanc/FireCortex/backend/internal/application/announcement"
	"github.com/lieyanc/FireCortex/backend/internal/application/billing"
	appmcp "github.com/lieyanc/FireCortex/backend/internal/application/mcp"
	appsettings "github.com/lieyanc/FireCortex/backend/internal/application/settings"
	domainannouncement "github.com/lieyanc/FireCortex/backend/internal/domain/announcement"
	domainbilling "github.com/lieyanc/FireCortex/backend/internal/domain/billing"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/security"
)

const (
	openWebUIMCPMaxNameRunes             = 128
	openWebUIMCPMaxBaseURLLength         = 512
	openWebUIMCPSyncTimeout              = 10 * time.Second
	openWebUIAnnouncementMaxTitleRunes   = 120
	openWebUIAnnouncementMaxContentRunes = 20000
	openWebUIAnnouncementFallbackTitle   = "OpenWebUI 公告"
	openWebUIRedemptionMaxDescRunes      = 255
)

type openWebUIMCPService interface {
	ListServers(ctx context.Context) ([]domainmcp.Server, error)
	CreateServer(ctx context.Context, input appmcp.ServerInput) (*domainmcp.Server, error)
	SyncServerTools(ctx context.Context, input appmcp.SyncServerToolsInput) ([]domainmcp.Tool, error)
}

type openWebUIAnnouncementService interface {
	ListAdmin(ctx context.Context, input appannouncement.ListInput) ([]domainannouncement.Announcement, int64, error)
	Create(ctx context.Context, actorUserID uint, input appannouncement.WriteInput) (*domainannouncement.Announcement, error)
}

type openWebUISettingsService interface {
	ListAll(ctx context.Context) (map[string][]appsettings.SettingItem, error)
	BatchUpdate(ctx context.Context, patches []appsettings.PatchItem) (map[string][]appsettings.SettingItem, error)
}

type openWebUIRedemptionService interface {
	CreateRedemptionCodes(ctx context.Context, actorUserID uint, input billing.RedemptionCodeInput) ([]billing.RedemptionCodeView, error)
}

func (s *Service) importOpenWebUIMCPServers(
	ctx context.Context,
	requestID string,
	rows []repository.OpenWebUIMCPServerRow,
	syncTools bool,
	dryRun bool,
) (*OpenWebUIMCPImportSummary, error) {
	summary := &OpenWebUIMCPImportSummary{Scanned: len(rows)}
	if len(rows) == 0 || s.mcpService == nil {
		return summary, nil
	}

	existingServers, err := s.mcpService.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	seenURLs := make(map[string]uint, len(existingServers))
	for _, srv := range existingServers {
		if norm := canonicalOpenWebUIMCPURL(srv.BaseURL); norm != "" {
			seenURLs[norm] = srv.ID
		}
	}

	for _, row := range rows {
		if !isSupportedOpenWebUIMCPType(row.Type) {
			summary.Skipped++
			continue
		}
		baseURL := strings.TrimRight(strings.TrimSpace(row.URL), "/")
		if baseURL == "" || len(baseURL) > openWebUIMCPMaxBaseURLLength {
			summary.Skipped++
			continue
		}
		if err := security.ValidateTrustedOutboundHTTPURL(baseURL); err != nil {
			summary.Skipped++
			continue
		}
		authType := strings.ToLower(strings.TrimSpace(row.AuthType))
		apiKey := strings.TrimSpace(row.Key)
		if apiKey == "" && isUnsupportedOpenWebUIMCPAuthType(authType) {
			summary.Skipped++
			continue
		}

		canonical := canonicalOpenWebUIMCPURL(baseURL)
		if canonical == "" {
			summary.Skipped++
			continue
		}
		if _, exists := seenURLs[canonical]; exists {
			summary.Matched++
			continue
		}
		seenURLs[canonical] = 0

		name := deriveOpenWebUIMCPName(row.Name, baseURL)
		status := "active"
		if !row.Enabled {
			status = "inactive"
		}
		headersJSON := marshalStringMapJSON(row.Headers)
		if headersJSON == "" {
			headersJSON = "{}"
		}

		if dryRun {
			summary.Created++
			continue
		}

		created, createErr := s.mcpService.CreateServer(ctx, appmcp.ServerInput{
			Name:        name,
			BaseURL:     baseURL,
			AuthToken:   apiKey,
			HeadersJSON: headersJSON,
			Status:      status,
		})
		if createErr != nil {
			if errors.Is(createErr, appmcp.ErrServerLimitExceeded) ||
				errors.Is(createErr, appmcp.ErrInvalidServerName) ||
				errors.Is(createErr, appmcp.ErrInvalidServerBaseURL) ||
				errors.Is(createErr, appmcp.ErrInvalidServerStatus) ||
				errors.Is(createErr, appmcp.ErrInvalidServerHeaders) {
				summary.Skipped++
				continue
			}
			return nil, createErr
		}
		summary.Created++
		seenURLs[canonical] = created.ID

		if syncTools && status == "active" && created.ID > 0 {
			syncCtx, cancel := context.WithTimeout(ctx, openWebUIMCPSyncTimeout)
			tools, syncErr := s.mcpService.SyncServerTools(syncCtx, appmcp.SyncServerToolsInput{
				ServerID:  created.ID,
				RequestID: requestID,
			})
			cancel()
			if syncErr != nil {
				summary.ToolSyncFailed++
			} else {
				summary.ToolsSynced += len(tools)
			}
		}
	}

	return summary, nil
}

func isSupportedOpenWebUIMCPType(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "openapi" {
		return false
	}
	return lower == "" || lower == "mcp" || lower == "streamable_http" || lower == "streamable-http" || strings.Contains(lower, "mcp")
}

func isUnsupportedOpenWebUIMCPAuthType(authType string) bool {
	switch authType {
	case "session", "system_oauth", "oauth_2.1", "azure_ad":
		return true
	default:
		return false
	}
}

func canonicalOpenWebUIMCPURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	port := parsed.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port != "" {
		authority += ":" + port
	}
	return scheme + "://" + authority + strings.TrimRight(parsed.Path, "/")
}

func deriveOpenWebUIMCPName(raw string, baseURL string) string {
	name := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(raw)), openWebUIMCPMaxNameRunes)
	if name != "" {
		return name
	}
	if parsed, err := url.Parse(baseURL); err == nil && strings.TrimSpace(parsed.Host) != "" {
		return truncateRunes(strings.TrimSpace(parsed.Host), openWebUIMCPMaxNameRunes)
	}
	return "OpenWebUI MCP"
}

func (s *Service) importOpenWebUIAnnouncements(
	ctx context.Context,
	actorUserID uint,
	rows []repository.OpenWebUIBannerRow,
	dryRun bool,
) (*OpenWebUIEntityImportSummary, error) {
	summary := &OpenWebUIEntityImportSummary{Scanned: len(rows)}
	if s.localMode || len(rows) == 0 || s.announcementService == nil {
		return summary, nil
	}

	seen := make(map[string]struct{})
	for page := 1; ; page++ {
		batch, _, err := s.announcementService.ListAdmin(ctx, appannouncement.ListInput{
			Page:     page,
			PageSize: openWebUIWorkspacePageSize,
		})
		if err != nil {
			return nil, err
		}
		for _, item := range batch {
			key := announcementDedupeKey(item.Title, item.ContentMarkdown)
			if key != "" {
				seen[key] = struct{}{}
			}
		}
		if len(batch) < openWebUIWorkspacePageSize {
			break
		}
	}

	for _, row := range rows {
		content := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Content)), openWebUIAnnouncementMaxContentRunes)
		if content == "" {
			summary.Skipped++
			continue
		}
		title := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Title)), openWebUIAnnouncementMaxTitleRunes)
		if title == "" {
			title = truncateRunes(textutil.CompactSnippet(content, 48), openWebUIAnnouncementMaxTitleRunes)
		}
		if title == "" {
			title = openWebUIAnnouncementFallbackTitle
		}
		key := announcementDedupeKey(title, content)
		if _, exists := seen[key]; exists {
			summary.Matched++
			continue
		}
		seen[key] = struct{}{}

		if dryRun {
			summary.Created++
			continue
		}

		_, err := s.announcementService.Create(ctx, actorUserID, appannouncement.WriteInput{
			Title:           title,
			ContentMarkdown: content,
			Status:          domainannouncement.StatusActive,
			Type:            mapOpenWebUIBannerType(row.Type),
			Pinned:          !row.Dismissible,
		})
		if err != nil {
			if errors.Is(err, appannouncement.ErrInvalidAnnouncement) {
				summary.Skipped++
				continue
			}
			return nil, err
		}
		summary.Created++
	}

	return summary, nil
}

func announcementDedupeKey(title string, content string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	c := strings.TrimSpace(content)
	if t == "" && c == "" {
		return ""
	}
	return t + "\x00" + c
}

func mapOpenWebUIBannerType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "error", "danger", "critical":
		return domainannouncement.TypeCritical
	case "warning", "warn":
		return domainannouncement.TypeWarning
	case "info", "success":
		return domainannouncement.TypeInfo
	default:
		return domainannouncement.TypeGeneral
	}
}

func (s *Service) importOpenWebUISystemSettings(
	ctx context.Context,
	src repository.OpenWebUISystemSettings,
	dryRun bool,
) (*OpenWebUISettingsImportSummary, error) {
	summary := &OpenWebUISettingsImportSummary{}
	if s.settingsService == nil {
		return summary, nil
	}

	patches := buildOpenWebUISystemSettingsPatches(src, s.localMode)
	summary.Scanned = len(patches)
	if len(patches) == 0 {
		return summary, nil
	}

	currentByNamespace, err := s.settingsService.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	currentByKey := make(map[string]appsettings.SettingItem)
	for ns, items := range currentByNamespace {
		for _, item := range items {
			currentByKey[ns+":"+item.Key] = item
		}
	}

	updatedKeys := make([]string, 0, len(patches))
	for _, patch := range patches {
		fullKey := patch.Namespace + ":" + patch.Key
		existing, exists := currentByKey[fullKey]
		if exists && !existing.Sensitive && strings.TrimSpace(existing.Value) == strings.TrimSpace(patch.Value) {
			summary.Skipped++
			continue
		}
		if dryRun {
			summary.Updated++
			updatedKeys = append(updatedKeys, fullKey)
			continue
		}
		if _, updateErr := s.settingsService.BatchUpdate(ctx, []appsettings.PatchItem{patch}); updateErr != nil {
			// 个别配置被环境变量锁定或受依赖约束时跳过该项，不阻断其余安全配置导入。
			summary.Skipped++
			continue
		}
		summary.Updated++
		updatedKeys = append(updatedKeys, fullKey)
	}
	summary.UpdatedKeys = updatedKeys

	if !dryRun && summary.Updated > 0 && s.settingsRefresher != nil {
		_ = s.settingsRefresher(ctx)
	}
	return summary, nil
}

func buildOpenWebUISystemSettingsPatches(src repository.OpenWebUISystemSettings, localMode bool) []appsettings.PatchItem {
	patches := make([]appsettings.PatchItem, 0, 16)
	add := func(ns string, key string, value string) {
		patches = append(patches, appsettings.PatchItem{
			Namespace: ns,
			Key:       key,
			Value:     value,
		})
	}

	if !localMode && src.EnableSignup != nil {
		add("auth", "email_registration_enabled", strconv.FormatBool(*src.EnableSignup))
	}
	if src.EnableDirectConnections != nil {
		add("personal_provider", "enabled", strconv.FormatBool(*src.EnableDirectConnections))
	}
	for _, m := range src.DefaultModels {
		if trimmed := textutil.TruncateTrimmed(strings.TrimSpace(m), 128); trimmed != "" {
			add("chat", "conversation_default_model", trimmed)
			break
		}
	}
	if taskModel := textutil.TruncateTrimmed(strings.TrimSpace(src.TaskModel), 128); taskModel != "" {
		add("chat", "conversation_task_model", taskModel)
	}
	if titlePrompt := strings.TrimSpace(textutil.SanitizeForTextColumn(src.TitleGenPrompt)); titlePrompt != "" {
		add("chat", "conversation_title_prompt", titlePrompt)
	}
	if tagsPrompt := strings.TrimSpace(textutil.SanitizeForTextColumn(src.TagsGenPrompt)); tagsPrompt != "" {
		add("chat", "conversation_labels_prompt", tagsPrompt)
	}
	if sysPrompt := strings.TrimSpace(textutil.SanitizeForTextColumn(src.DefaultSystemPrompt)); sysPrompt != "" {
		add("chat", "default_system_prompt", sysPrompt)
	}

	engine := strings.ToLower(strings.TrimSpace(src.EmbeddingEngine))
	if engine == "openai" || strings.TrimSpace(src.EmbeddingOpenAIBaseURL) != "" {
		host := strings.TrimRight(strings.TrimSpace(src.EmbeddingOpenAIBaseURL), "/")
		if host != "" && security.ValidateTrustedOutboundHTTPURL(host) == nil {
			add("file", "embedding_protocol", "openai")
			add("file", "embedding_host", host)
			if key := strings.TrimSpace(src.EmbeddingOpenAIAPIKey); key != "" {
				add("file", "embedding_key", key)
			}
		}
	}
	if embModel := textutil.TruncateTrimmed(strings.TrimSpace(src.EmbeddingModel), 128); embModel != "" {
		add("file", "rag_model", embModel)
	}
	if src.RAGChunkSize != nil && *src.RAGChunkSize >= 64 && *src.RAGChunkSize <= 32768 {
		add("file", "embed_chunk_size_tokens", strconv.Itoa(*src.RAGChunkSize))
	}
	if src.RAGChunkOverlap != nil && *src.RAGChunkOverlap >= 0 && *src.RAGChunkOverlap <= 8192 {
		add("file", "embed_chunk_overlap_tokens", strconv.Itoa(*src.RAGChunkOverlap))
	}
	if src.RAGTopK != nil && *src.RAGTopK >= 1 && *src.RAGTopK <= 50 {
		add("file", "rag_top_k", strconv.Itoa(*src.RAGTopK))
	}
	if src.RAGHybridSearch != nil {
		add("chat", "rag_hybrid_enabled", strconv.FormatBool(*src.RAGHybridSearch))
	}
	if src.RAGRelevanceThreshold != nil && *src.RAGRelevanceThreshold > 0 && *src.RAGRelevanceThreshold <= 1 {
		add("chat", "rag_min_similarity", strconv.FormatFloat(*src.RAGRelevanceThreshold, 'f', -1, 64))
	}

	return patches
}

func (s *Service) importOpenWebUIRedemptionCodes(
	ctx context.Context,
	actorUserID uint,
	rows []repository.OpenWebUIRedemptionCodeRow,
	multiplier float64,
	dryRun bool,
) (*OpenWebUIEntityImportSummary, error) {
	summary := &OpenWebUIEntityImportSummary{Scanned: len(rows)}
	if s.localMode || len(rows) == 0 || s.redemptionService == nil {
		return summary, nil
	}

	now := time.Now().UTC()
	seenCodes := make(map[string]struct{}, len(rows))
	one := 1

	for _, row := range rows {
		if row.IsRedeemed || row.CreditValue <= 0 || multiplier <= 0 {
			summary.Skipped++
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(row.Code))
		if !isValidOpenWebUIRedemptionCode(code) {
			summary.Skipped++
			continue
		}
		var expiresAt *time.Time
		if ts := parseOpenWebUITimestamp(row.ExpiresAtRaw); !ts.IsZero() {
			if !ts.After(now) {
				summary.Skipped++
				continue
			}
			expiresAt = &ts
		}
		creditUSD := row.CreditValue * multiplier
		if creditUSD <= 0 {
			summary.Skipped++
			continue
		}
		if _, dup := seenCodes[code]; dup {
			summary.Matched++
			continue
		}
		seenCodes[code] = struct{}{}

		if dryRun {
			summary.Created++
			continue
		}

		desc := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Description)), openWebUIRedemptionMaxDescRunes)
		if desc == "" {
			desc = "OpenWebUI import"
		}
		_, err := s.redemptionService.CreateRedemptionCodes(ctx, actorUserID, billing.RedemptionCodeInput{
			Code:           code,
			Quantity:       1,
			Mode:           domainbilling.RedemptionCodeModeUsage,
			CreditUSD:      creditUSD,
			MaxRedemptions: &one,
			PerUserLimit:   1,
			ExpiresAt:      expiresAt,
			Description:    desc,
		})
		if err != nil {
			if errors.Is(err, billing.ErrRedemptionCodeConflict) {
				summary.Matched++
				continue
			}
			if errors.Is(err, billing.ErrInvalidRedemptionCode) || errors.Is(err, billing.ErrRedemptionCodeHashUnavailable) {
				summary.Skipped++
				continue
			}
			return nil, err
		}
		summary.Created++
	}

	return summary, nil
}

func isValidOpenWebUIRedemptionCode(code string) bool {
	if len(code) < 3 || len(code) > 64 {
		return false
	}
	for _, r := range code {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}
