package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	auditapp "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	appconversation "github.com/lieyanc/FireCortex/backend/internal/application/conversation"
	appupload "github.com/lieyanc/FireCortex/backend/internal/application/upload"
	userapp "github.com/lieyanc/FireCortex/backend/internal/application/user"
	domainconversation "github.com/lieyanc/FireCortex/backend/internal/domain/conversation"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const (
	openWebUIConversationImportSource        = "openwebui"
	openWebUIConversationDedupeField         = "session_key"
	openWebUIConversationDedupeRule          = "Imported conversations are matched by source chat ID per user and skipped without modification."
	openWebUIConversationImportMaxDays       = 36500
	openWebUIConversationMaxTags             = 20
	openWebUIConversationMaxProjectNameRunes = 80
	openWebUIConversationMaxProjectsPerUser  = 200
	openWebUIConversationMaxFolderDepth      = 8
	openWebUIConversationMaxKnowledgeSources = 20
	openWebUIConversationFallbackTitle       = "未命名对话"
	openWebUIConversationAuditAction         = "admin_import_openwebui_conversations"
	openWebUIConversationAuditResource       = "conversation"
	openWebUIConversationTimestampMillis     = 1e11
	openWebUIConversationTimestampMicros     = 1e14
	openWebUIConversationTimestampNanos      = 1e17
)

var (
	reasoningDetailsPattern = regexp.MustCompile(`(?is)<details\b([^>]*)>([\s\S]*?)</details>`)
	detailsTypePattern      = regexp.MustCompile(`(?i)\btype\s*=\s*(?:"reasoning"|'reasoning'|reasoning\b)`)
	detailsDurationPattern  = regexp.MustCompile(`(?i)\bduration\s*=\s*["']?(\d+(?:\.\d+)?)["']?`)
	summaryTagPattern       = regexp.MustCompile(`(?is)<summary\b[^>]*>[\s\S]*?</summary>`)
	thinkTagPattern         = regexp.MustCompile(`(?is)<think\b[^>]*>([\s\S]*?)</think>`)
	openWebUIFileURLPattern = regexp.MustCompile(`/api/v1/files/([^/?#]+)`)
)

type openWebUIChatLoader interface {
	LoadOpenWebUIChats(ctx context.Context, dsn string, cutoff *time.Time) (*repository.OpenWebUIChatLoadResult, error)
}

type openWebUIConversationExtrasLoader interface {
	LoadOpenWebUIConversationExtras(ctx context.Context, dsn string) ([]repository.OpenWebUIFolderRow, []repository.OpenWebUIFeedbackRow, []repository.OpenWebUIFileRow, error)
}

type openWebUIConversationProjectRepo interface {
	ListConversationProjects(ctx context.Context, userID uint, statusFilter string) ([]domainconversation.ConversationProject, error)
	CreateConversationProject(ctx context.Context, item *domainconversation.ConversationProject) error
}

type openWebUIConversationUserLookup interface {
	ListUsersByLowerEmails(ctx context.Context, emails []string) (map[string]domainuser.User, error)
}

type openWebUIConversationExtras struct {
	folders   []repository.OpenWebUIFolderRow
	feedbacks []repository.OpenWebUIFeedbackRow
	files     []repository.OpenWebUIFileRow
}

type openWebUIChatPayload struct {
	ID        string                    `json:"id"`
	Title     string                    `json:"title"`
	Models    []string                  `json:"models"`
	Tags      []string                  `json:"tags"`
	Timestamp any                       `json:"timestamp"`
	History   *openWebUIHistoryPayload  `json:"history"`
	Messages  []openWebUIMessagePayload `json:"messages"`
}

type openWebUIHistoryPayload struct {
	CurrentID string                             `json:"currentId"`
	Messages  map[string]openWebUIMessagePayload `json:"messages"`
}

type openWebUIMessagePayload struct {
	ID               string                    `json:"id"`
	ParentID         string                    `json:"parentId"`
	ChildrenIDs      []string                  `json:"childrenIds"`
	Role             string                    `json:"role"`
	Content          json.RawMessage           `json:"content"`
	Model            string                    `json:"model"`
	ModelName        string                    `json:"modelName"`
	Timestamp        any                       `json:"timestamp"`
	ReasoningContent string                    `json:"reasoning_content"`
	Reasoning        string                    `json:"reasoning"`
	Details          json.RawMessage           `json:"details"`
	Usage            *openWebUIMessageUsage    `json:"usage"`
	Annotation       *openWebUIAnnotation      `json:"annotation"`
	Sources          json.RawMessage           `json:"sources"`
	Citations        json.RawMessage           `json:"citations"`
	Files            []openWebUIMessageFileRef `json:"files"`
}

type openWebUIMessageUsage struct {
	PromptTokens            int64 `json:"prompt_tokens"`
	InputTokens             int64 `json:"input_tokens"`
	CompletionTokens        int64 `json:"completion_tokens"`
	OutputTokens            int64 `json:"output_tokens"`
	TotalTokens             int64 `json:"total_tokens"`
	ReasoningTokens         int64 `json:"reasoning_tokens"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

type openWebUIAnnotation struct {
	Rating any `json:"rating"`
}

type openWebUIMessageFileRef struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	URL  string `json:"url"`
	File *struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
	} `json:"file"`
}

type openWebUIDetailItem struct {
	Type     string  `json:"type"`
	Content  string  `json:"content"`
	Text     string  `json:"text"`
	Duration float64 `json:"duration"`
}

type openWebUIMetaPayload struct {
	Tags []string `json:"tags"`
}

type openWebUIMessagePart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	ImageURL json.RawMessage `json:"image_url"`
}

type openWebUIPendingAttachment struct {
	messageIndex int
	fileName     string
	mimeType     string
	data         []byte
	createdAt    time.Time
}

type openWebUIConversationCandidate struct {
	sessionKey         string
	targetUserID       uint
	record             repository.ConversationImportRecord
	pendingAttachments []openWebUIPendingAttachment
}

// ImportOpenWebUIConversations 从 OpenWebUI 数据库导入对话历史记录，支持可选按近 X 天过滤与预览。
func (s *Service) ImportOpenWebUIConversations(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	input OpenWebUIConversationImportInput,
	ip string,
	userAgent string,
) (*OpenWebUIConversationImportResult, error) {
	return s.importOpenWebUIConversationsInternal(ctx, requestID, actorUserID, input, ip, userAgent, nil)
}

func (s *Service) importOpenWebUIConversationsInternal(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	input OpenWebUIConversationImportInput,
	ip string,
	userAgent string,
	preloaded *openWebUIConversationExtras,
) (*OpenWebUIConversationImportResult, error) {
	if _, err := s.getActorUser(ctx, actorUserID); err != nil {
		return nil, err
	}
	if input.RecentDays != nil && (*input.RecentDays <= 0 || *input.RecentDays > openWebUIConversationImportMaxDays) {
		return nil, ErrInvalidImportRecentDays
	}
	if s.openWebUIChatLoader == nil || s.conversationImportRepo == nil {
		return nil, ErrOpenWebUIImportFailed
	}

	var userLookup openWebUIConversationUserLookup
	if !s.localMode {
		var ok bool
		userLookup, ok = s.userService.(openWebUIConversationUserLookup)
		if !ok {
			return nil, ErrOpenWebUIImportFailed
		}
	}

	var recentDaysCopy *int
	var cutoff *time.Time
	now := time.Now().UTC()
	if input.RecentDays != nil {
		days := *input.RecentDays
		cutoffVal := now.Add(-time.Duration(days) * 24 * time.Hour)
		recentDaysCopy = &days
		cutoff = &cutoffVal
	}

	loadResult, err := s.openWebUIChatLoader.LoadOpenWebUIChats(ctx, input.DSN, cutoff)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			return nil, ErrInvalidImportDSN
		}
		return nil, ErrOpenWebUIImportFailed
	}
	if loadResult == nil {
		loadResult = &repository.OpenWebUIChatLoadResult{}
	}

	extras := openWebUIConversationExtras{}
	if preloaded != nil {
		extras = *preloaded
	} else {
		extras, err = s.loadOpenWebUIConversationExtras(ctx, input.DSN)
		if err != nil {
			return nil, err
		}
	}

	scanned := max(loadResult.TotalCount, len(loadResult.Rows))
	skippedOutside := max(0, loadResult.TotalCount-len(loadResult.Rows))
	result := &OpenWebUIConversationImportResult{
		Source:                  openWebUIConversationImportSource,
		DedupeField:             openWebUIConversationDedupeField,
		DedupeRule:              openWebUIConversationDedupeRule,
		RecentDays:              recentDaysCopy,
		CutoffAt:                cutoff,
		Scanned:                 scanned,
		SkippedOutsideTimeRange: skippedOutside,
	}

	if len(loadResult.Rows) == 0 && len(extras.folders) == 0 {
		if !input.DryRun {
			s.writeOpenWebUIConversationImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
		}
		return result, nil
	}

	var existingUsersByEmail map[string]domainuser.User
	if !s.localMode {
		emailKeys := collectNormalizedOpenWebUIConversationEmails(loadResult.Rows, extras.folders)
		if len(emailKeys) > 0 {
			existingUsersByEmail, err = userLookup.ListUsersByLowerEmails(ctx, emailKeys)
			if err != nil {
				return nil, err
			}
		}
	}

	projectIDByUserFolder, err := s.syncOpenWebUIFolders(ctx, actorUserID, extras.folders, existingUsersByEmail, input.DryRun, result)
	if err != nil {
		return nil, err
	}

	if len(loadResult.Rows) == 0 {
		if !input.DryRun {
			s.writeOpenWebUIConversationImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
		}
		return result, nil
	}

	feedbackByChatMsg := buildOpenWebUIFeedbackLookup(extras.feedbacks)
	filesByID := make(map[string]repository.OpenWebUIFileRow, len(extras.files))
	for _, f := range extras.files {
		if id := strings.TrimSpace(f.SourceID); id != "" {
			filesByID[id] = f
		}
	}

	candidates := make([]openWebUIConversationCandidate, 0, len(loadResult.Rows))
	sessionKeys := make([]string, 0, len(loadResult.Rows))
	seenSessionKeys := make(map[string]struct{}, len(loadResult.Rows))

	for _, row := range loadResult.Rows {
		payload, ok := parseOpenWebUIChatPayload(row.ChatJSON)
		if !ok {
			result.SkippedInvalidRow++
			continue
		}
		sourceChatID := textutil.FirstNonEmpty(row.SourceChatID, payload.ID)
		if sourceChatID == "" {
			result.SkippedInvalidRow++
			continue
		}

		rowCreatedAt := parseOpenWebUITimestamp(row.CreatedAtRaw)
		rowUpdatedAt := parseOpenWebUITimestamp(row.UpdatedAtRaw)
		payloadTimestamp := parseOpenWebUITimestamp(payload.Timestamp)
		msgMinTime, msgMaxTime := extractOpenWebUIMessageTimeBounds(payload)

		if cutoff != nil {
			activityAt := firstNonZeroTime(rowUpdatedAt, rowCreatedAt, msgMaxTime, payloadTimestamp)
			if activityAt.IsZero() || activityAt.Before(*cutoff) {
				result.SkippedOutsideTimeRange++
				continue
			}
		}

		targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, row.UserEmail, existingUsersByEmail)
		if !matched {
			result.SkippedUnmatchedUser++
			continue
		}

		sessionKey := resolveOpenWebUIConversationSessionKey(targetUserID, sourceChatID)
		if _, dup := seenSessionKeys[sessionKey]; dup {
			result.SkippedExistingConversation++
			continue
		}
		seenSessionKeys[sessionKey] = struct{}{}

		convCreatedAt := firstNonZeroTime(rowCreatedAt, payloadTimestamp, msgMinTime, rowUpdatedAt, now)
		convUpdatedAt := firstNonZeroTime(rowUpdatedAt, msgMaxTime, convCreatedAt)
		if convUpdatedAt.Before(convCreatedAt) {
			convUpdatedAt = convCreatedAt
		}

		msgOpts := openWebUIMessageBuildOptions{
			dataDir:           input.DataDir,
			feedbackByChatMsg: feedbackByChatMsg,
			filesByID:         filesByID,
		}
		messages, defaultPublicIDs, pendingAttachments, lastActiveModel := buildOpenWebUIConversationMessages(targetUserID, sourceChatID, payload, convCreatedAt, msgOpts)
		if len(messages) == 0 {
			result.SkippedEmptyConversation++
			continue
		}

		title := resolveOpenWebUIConversationTitle(row.Title, payload.Title, messages)
		modelName := textutil.TruncateTrimmed(resolveOpenWebUIConversationModel(lastActiveModel, payload.Models), 128)
		labelsJSON, labelsManual := resolveOpenWebUIConversationLabels(row.MetaJSON, payload.Tags)

		status := "active"
		if row.Archived {
			status = "archived"
		}
		var starredAt *time.Time
		if row.Pinned {
			starredAtVal := convUpdatedAt
			starredAt = &starredAtVal
		}
		var projectIDPtr *uint
		if folderID := strings.TrimSpace(row.FolderID); folderID != "" {
			if pid := projectIDByUserFolder[openWebUIUserFolderKey(targetUserID, folderID)]; pid > 0 {
				pidCopy := pid
				projectIDPtr = &pidCopy
			}
		}

		var shareRecord *domainconversation.ConversationShare
		if !s.localMode && strings.TrimSpace(row.ShareID) != "" {
			shareRecord = buildOpenWebUIConversationShare(targetUserID, sourceChatID, row.ShareID, title, modelName, messages, defaultPublicIDs, convUpdatedAt)
		}

		candidates = append(candidates, openWebUIConversationCandidate{
			sessionKey:         sessionKey,
			targetUserID:       targetUserID,
			pendingAttachments: pendingAttachments,
			record: repository.ConversationImportRecord{
				Conversation: domainconversation.Conversation{
					UserID:                targetUserID,
					ProjectID:             projectIDPtr,
					PublicID:              resolveOpenWebUIConversationPublicID(targetUserID, sourceChatID),
					Title:                 title,
					LabelsJSON:            labelsJSON,
					LabelsManuallyManaged: labelsManual,
					Model:                 modelName,
					ModelMode:             "manual",
					Provider:              inferOpenWebUIProvider(modelName),
					SessionKey:            sessionKey,
					IsStarred:             row.Pinned,
					StarredAt:             starredAt,
					MessageCount:          len(messages),
					Status:                status,
					ContextPolicy:         "{}",
					CreatedAt:             convCreatedAt,
					UpdatedAt:             convUpdatedAt,
				},
				Messages: messages,
				Share:    shareRecord,
			},
		})
		sessionKeys = append(sessionKeys, sessionKey)
	}

	if len(candidates) == 0 {
		if !input.DryRun {
			s.writeOpenWebUIConversationImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
		}
		return result, nil
	}

	existingSessionKeys, err := s.conversationImportRepo.ListExistingConversationSessionKeys(ctx, sessionKeys)
	if err != nil {
		return nil, err
	}

	pending := make([]openWebUIConversationCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if _, exists := existingSessionKeys[candidate.sessionKey]; exists {
			result.SkippedExistingConversation++
			continue
		}
		pending = append(pending, candidate)
	}

	if input.DryRun {
		result.Imported = len(pending)
		for _, candidate := range pending {
			result.ImportedMessages += len(candidate.record.Messages)
			if candidate.record.Share != nil {
				result.SharesCreated++
			}
			for _, msg := range candidate.record.Messages {
				if msg.Feedback == "up" || msg.Feedback == "down" {
					result.FeedbacksImported++
				}
			}
			if s.fileUploader != nil {
				result.AttachmentsImported += len(candidate.pendingAttachments)
			}
		}
		return result, nil
	}

	for idx := range pending {
		candidate := &pending[idx]
		uploadedCount := s.uploadOpenWebUIConversationAttachments(ctx, candidate)
		if err = s.conversationImportRepo.ImportConversation(ctx, candidate.record); err != nil {
			if errors.Is(err, repository.ErrDuplicate) {
				result.SkippedExistingConversation++
				continue
			}
			return nil, err
		}
		result.Imported++
		result.ImportedMessages += len(candidate.record.Messages)
		result.AttachmentsImported += uploadedCount
		if candidate.record.Share != nil {
			result.SharesCreated++
		}
		for _, msg := range candidate.record.Messages {
			if msg.Feedback == "up" || msg.Feedback == "down" {
				result.FeedbacksImported++
			}
		}
	}

	s.writeOpenWebUIConversationImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
	return result, nil
}

func (s *Service) loadOpenWebUIConversationExtras(ctx context.Context, dsn string) (openWebUIConversationExtras, error) {
	var loader openWebUIConversationExtrasLoader
	if l, ok := s.openWebUIChatLoader.(openWebUIConversationExtrasLoader); ok && l != nil {
		loader = l
	} else if l, ok := s.openWebUIRowLoader.(openWebUIConversationExtrasLoader); ok && l != nil {
		loader = l
	}
	if loader == nil {
		return openWebUIConversationExtras{}, nil
	}
	folders, feedbacks, files, err := loader.LoadOpenWebUIConversationExtras(ctx, dsn)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			return openWebUIConversationExtras{}, ErrInvalidImportDSN
		}
		return openWebUIConversationExtras{}, ErrOpenWebUIImportFailed
	}
	return openWebUIConversationExtras{
		folders:   folders,
		feedbacks: feedbacks,
		files:     files,
	}, nil
}

func collectNormalizedOpenWebUIConversationEmails(rows []repository.OpenWebUIChatRow, folders []repository.OpenWebUIFolderRow) []string {
	emails := make([]string, 0, len(rows)+len(folders))
	seen := make(map[string]struct{}, len(rows)+len(folders))
	add := func(raw string) {
		normalized, err := userapp.NormalizeEmail(raw)
		if err != nil {
			return
		}
		lower := strings.ToLower(strings.TrimSpace(normalized))
		if lower == "" {
			return
		}
		if _, exists := seen[lower]; exists {
			return
		}
		seen[lower] = struct{}{}
		emails = append(emails, lower)
	}
	for _, row := range rows {
		add(row.UserEmail)
	}
	for _, folder := range folders {
		add(folder.UserEmail)
	}
	return emails
}

func resolveOpenWebUIConversationTargetUser(
	localMode bool,
	actorUserID uint,
	userEmail string,
	existingByEmail map[string]domainuser.User,
) (uint, bool) {
	if localMode {
		return actorUserID, true
	}
	normalized, err := userapp.NormalizeEmail(userEmail)
	if err != nil {
		return 0, false
	}
	lower := strings.ToLower(strings.TrimSpace(normalized))
	if lower == "" {
		return 0, false
	}
	matched, ok := existingByEmail[lower]
	if !ok || matched.ID == 0 {
		return 0, false
	}
	return matched.ID, true
}

func parseOpenWebUIChatPayload(raw string) (openWebUIChatPayload, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return openWebUIChatPayload{}, false
	}
	var payload openWebUIChatPayload
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return openWebUIChatPayload{}, false
	}
	return payload, true
}

func resolveOpenWebUIConversationSessionKey(targetUserID uint, sourceChatID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", targetUserID, strings.TrimSpace(sourceChatID))))
	return "openwebui:" + hex.EncodeToString(sum[:])
}

func resolveOpenWebUIConversationPublicID(targetUserID uint, sourceChatID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("conv\x00%d\x00%s", targetUserID, strings.TrimSpace(sourceChatID))))
	return "owc" + hex.EncodeToString(sum[:])[:29]
}

func resolveOpenWebUIMessagePublicID(targetUserID uint, sourceChatID string, nodeID string, index int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("msg\x00%d\x00%s\x00%s\x00%d", targetUserID, strings.TrimSpace(sourceChatID), strings.TrimSpace(nodeID), index)))
	return "owm" + hex.EncodeToString(sum[:])[:29]
}

func parseOpenWebUITimestamp(raw any) time.Time {
	switch v := raw.(type) {
	case nil:
		return time.Time{}
	case time.Time:
		if v.IsZero() {
			return time.Time{}
		}
		return v.UTC()
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || trimmed == "0" || strings.EqualFold(trimmed, "null") {
			return time.Time{}
		}
		if num, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return epochNumberToTime(num)
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05.999999999-07:00",
			"2006-01-02 15:04:05.999999999-07",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02T15:04:05.999999999",
			"2006-01-02 15:04:05",
			"2006-01-02",
		} {
			if parsed, err := time.Parse(layout, trimmed); err == nil {
				return parsed.UTC()
			}
		}
		return time.Time{}
	case json.Number:
		if num, err := v.Float64(); err == nil {
			return epochNumberToTime(num)
		}
		return time.Time{}
	case float64:
		return epochNumberToTime(v)
	case float32:
		return epochNumberToTime(float64(v))
	case int64:
		return epochNumberToTime(float64(v))
	case int:
		return epochNumberToTime(float64(v))
	default:
		return time.Time{}
	}
}

func epochNumberToTime(num float64) time.Time {
	if num <= 0 || math.IsNaN(num) || math.IsInf(num, 0) {
		return time.Time{}
	}
	switch {
	case num >= openWebUIConversationTimestampNanos:
		return time.Unix(0, int64(num)).UTC()
	case num >= openWebUIConversationTimestampMicros:
		return time.UnixMicro(int64(num)).UTC()
	case num >= openWebUIConversationTimestampMillis:
		return time.UnixMilli(int64(num)).UTC()
	default:
		sec := int64(num)
		nsec := int64(math.Round((num - float64(sec)) * 1e9))
		return time.Unix(sec, nsec).UTC()
	}
}

func firstNonZeroTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value.UTC()
		}
	}
	return time.Time{}
}

func extractOpenWebUIMessageTimeBounds(payload openWebUIChatPayload) (time.Time, time.Time) {
	var minTime, maxTime time.Time
	update := func(raw any) {
		ts := parseOpenWebUITimestamp(raw)
		if ts.IsZero() {
			return
		}
		if minTime.IsZero() || ts.Before(minTime) {
			minTime = ts
		}
		if maxTime.IsZero() || ts.After(maxTime) {
			maxTime = ts
		}
	}
	if payload.History != nil {
		for _, item := range payload.History.Messages {
			update(item.Timestamp)
		}
	}
	for _, item := range payload.Messages {
		update(item.Timestamp)
	}
	return minTime, maxTime
}

type openWebUITreeNode struct {
	id          string
	parentID    string
	childrenIDs []string
	timestamp   time.Time
	payload     openWebUIMessagePayload
}

type openWebUIMessageBuildOptions struct {
	dataDir           string
	feedbackByChatMsg map[string]string
	filesByID         map[string]repository.OpenWebUIFileRow
}

func buildOpenWebUIConversationMessages(
	targetUserID uint,
	sourceChatID string,
	payload openWebUIChatPayload,
	fallbackTime time.Time,
	opts openWebUIMessageBuildOptions,
) ([]repository.ImportedConversationMessage, []string, []openWebUIPendingAttachment, string) {
	if payload.History != nil && len(payload.History.Messages) > 0 {
		return buildOpenWebUITreeMessages(targetUserID, sourceChatID, payload.History, fallbackTime, opts)
	}
	return buildOpenWebUIFlatMessages(targetUserID, sourceChatID, payload.Messages, fallbackTime, opts)
}

func buildOpenWebUITreeMessages(
	targetUserID uint,
	sourceChatID string,
	history *openWebUIHistoryPayload,
	fallbackTime time.Time,
	opts openWebUIMessageBuildOptions,
) ([]repository.ImportedConversationMessage, []string, []openWebUIPendingAttachment, string) {
	nodes := make(map[string]*openWebUITreeNode, len(history.Messages))
	allIDs := make([]string, 0, len(history.Messages))
	mapKeys := make([]string, 0, len(history.Messages))
	for key := range history.Messages {
		mapKeys = append(mapKeys, key)
	}
	slices.Sort(mapKeys)
	for _, key := range mapKeys {
		msg := history.Messages[key]
		id := textutil.FirstNonEmpty(msg.ID, key)
		if id == "" {
			continue
		}
		if _, exists := nodes[id]; exists {
			continue
		}
		nodes[id] = &openWebUITreeNode{
			id:          id,
			parentID:    strings.TrimSpace(msg.ParentID),
			childrenIDs: msg.ChildrenIDs,
			timestamp:   parseOpenWebUITimestamp(msg.Timestamp),
			payload:     msg,
		}
		allIDs = append(allIDs, id)
	}
	if len(nodes) == 0 {
		return nil, nil, nil, ""
	}

	// 建立父子关系并保留 childrenIds 顺序；对仅存在于 childrenIds 但缺失 parentId 的节点补齐父指针。
	childrenByParent := make(map[string][]string, len(nodes))
	childSeen := make(map[string]map[string]struct{}, len(nodes))
	addChild := func(parentID string, childID string) {
		if parentID == "" || childID == "" || parentID == childID {
			return
		}
		if _, ok := nodes[parentID]; !ok {
			return
		}
		if _, ok := nodes[childID]; !ok {
			return
		}
		seen := childSeen[parentID]
		if seen == nil {
			seen = make(map[string]struct{})
			childSeen[parentID] = seen
		}
		if _, exists := seen[childID]; exists {
			return
		}
		seen[childID] = struct{}{}
		childrenByParent[parentID] = append(childrenByParent[parentID], childID)
	}

	for _, id := range allIDs {
		node := nodes[id]
		for _, rawChildID := range node.childrenIDs {
			childID := strings.TrimSpace(rawChildID)
			if child, ok := nodes[childID]; ok && child.parentID == "" {
				child.parentID = id
			}
			addChild(id, childID)
		}
	}

	extraChildrenByParent := make(map[string][]string)
	roots := make([]string, 0)
	for _, id := range allIDs {
		node := nodes[id]
		if node.parentID == "" || node.parentID == id {
			node.parentID = ""
			roots = append(roots, id)
			continue
		}
		if _, hasParent := nodes[node.parentID]; !hasParent {
			node.parentID = ""
			roots = append(roots, id)
			continue
		}
		if seen := childSeen[node.parentID]; seen == nil {
			extraChildrenByParent[node.parentID] = append(extraChildrenByParent[node.parentID], id)
		} else if _, exists := seen[id]; !exists {
			extraChildrenByParent[node.parentID] = append(extraChildrenByParent[node.parentID], id)
		}
	}

	sortByTimeAndID := func(ids []string) {
		slices.SortFunc(ids, func(a string, b string) int {
			ta, tb := nodes[a].timestamp, nodes[b].timestamp
			if !ta.Equal(tb) {
				if ta.IsZero() {
					return 1
				}
				if tb.IsZero() {
					return -1
				}
				return ta.Compare(tb)
			}
			return strings.Compare(a, b)
		})
	}

	for parentID, extras := range extraChildrenByParent {
		sortByTimeAndID(extras)
		for _, childID := range extras {
			addChild(parentID, childID)
		}
	}
	sortByTimeAndID(roots)

	activeChain := buildOpenWebUIActiveChain(nodes, history.CurrentID)
	orderSiblings := func(ids []string) []string {
		if len(ids) <= 1 {
			return ids
		}
		nonActive := make([]string, 0, len(ids))
		active := make([]string, 0, 1)
		for _, id := range ids {
			if activeChain[id] {
				active = append(active, id)
			} else {
				nonActive = append(nonActive, id)
			}
		}
		return append(nonActive, active...)
	}

	roots = orderSiblings(roots)
	visited := make(map[string]struct{}, len(nodes))
	results := make([]repository.ImportedConversationMessage, 0, len(nodes))
	defaultPublicIDs := make([]string, 0, len(activeChain))
	pendingAttachments := make([]openWebUIPendingAttachment, 0)
	lastActiveModel := ""

	var visit func(nodeID string, parentIndex int)
	visit = func(nodeID string, parentIndex int) {
		if _, seen := visited[nodeID]; seen {
			return
		}
		visited[nodeID] = struct{}{}
		node := nodes[nodeID]

		nextParentIndex := parentIndex
		if built, atts, modelName, ok := buildImportedMessage(targetUserID, sourceChatID, node.id, node.payload, len(results), parentIndex, fallbackTime, opts); ok {
			nextParentIndex = len(results)
			results = append(results, built)
			pendingAttachments = append(pendingAttachments, atts...)
			if activeChain[node.id] {
				defaultPublicIDs = append(defaultPublicIDs, built.Message.PublicID)
			}
			if modelName != "" && (activeChain[node.id] || lastActiveModel == "") {
				lastActiveModel = modelName
			}
		}

		children := orderSiblings(childrenByParent[nodeID])
		for _, childID := range children {
			visit(childID, nextParentIndex)
		}
	}

	for _, rootID := range roots {
		visit(rootID, -1)
	}
	// 处理孤立环（无根节点可达的异常数据），按时间与 ID 顺序断开环后导入。
	if len(visited) < len(allIDs) {
		remaining := make([]string, 0, len(allIDs)-len(visited))
		for _, id := range allIDs {
			if _, seen := visited[id]; !seen {
				remaining = append(remaining, id)
			}
		}
		sortByTimeAndID(remaining)
		for _, id := range remaining {
			visit(id, -1)
		}
	}

	return results, defaultPublicIDs, pendingAttachments, lastActiveModel
}

func buildOpenWebUIActiveChain(nodes map[string]*openWebUITreeNode, currentID string) map[string]bool {
	chain := make(map[string]bool)
	cursor := strings.TrimSpace(currentID)
	for cursor != "" {
		if chain[cursor] {
			break
		}
		node, ok := nodes[cursor]
		if !ok {
			break
		}
		chain[cursor] = true
		cursor = node.parentID
	}
	return chain
}

func buildOpenWebUIFlatMessages(
	targetUserID uint,
	sourceChatID string,
	items []openWebUIMessagePayload,
	fallbackTime time.Time,
	opts openWebUIMessageBuildOptions,
) ([]repository.ImportedConversationMessage, []string, []openWebUIPendingAttachment, string) {
	results := make([]repository.ImportedConversationMessage, 0, len(items))
	defaultPublicIDs := make([]string, 0, len(items))
	pendingAttachments := make([]openWebUIPendingAttachment, 0)
	lastModel := ""
	for index, item := range items {
		nodeID := textutil.FirstNonEmpty(item.ID, fmt.Sprintf("flat_%d", index))
		parentIndex := len(results) - 1
		built, atts, modelName, ok := buildImportedMessage(targetUserID, sourceChatID, nodeID, item, len(results), parentIndex, fallbackTime, opts)
		if !ok {
			continue
		}
		results = append(results, built)
		defaultPublicIDs = append(defaultPublicIDs, built.Message.PublicID)
		pendingAttachments = append(pendingAttachments, atts...)
		if modelName != "" {
			lastModel = modelName
		}
	}
	return results, defaultPublicIDs, pendingAttachments, lastModel
}

func buildImportedMessage(
	targetUserID uint,
	sourceChatID string,
	nodeID string,
	item openWebUIMessagePayload,
	index int,
	parentIndex int,
	fallbackTime time.Time,
	opts openWebUIMessageBuildOptions,
) (repository.ImportedConversationMessage, []openWebUIPendingAttachment, string, bool) {
	role := normalizeOpenWebUIMessageRole(item.Role)
	if role == "" {
		return repository.ImportedConversationMessage{}, nil, "", false
	}

	rawContent := extractOpenWebUIMessageText(item.Content)
	content := rawContent
	var reasoning string
	var reasoningDurationSec int
	if role == "assistant" {
		content, reasoning, reasoningDurationSec = extractOpenWebUIReasoning(rawContent, item)
	} else {
		content = strings.TrimSpace(content)
	}

	content = textutil.SanitizeForTextColumn(content)
	reasoning = textutil.SanitizeForTextColumn(reasoning)
	msgTime := firstNonZeroTime(parseOpenWebUITimestamp(item.Timestamp), fallbackTime)
	attachments := extractOpenWebUIMessageAttachments(item, index, msgTime, opts)

	if strings.TrimSpace(content) == "" && strings.TrimSpace(reasoning) == "" && len(attachments) == 0 {
		return repository.ImportedConversationMessage{}, nil, "", false
	}

	contentType := "text"
	if len(attachments) > 0 {
		contentType = "multimodal"
	}
	modelName := textutil.FirstNonEmpty(item.Model, item.ModelName)
	inputTokens, outputTokens, totalTokens, reasoningTokens := extractOpenWebUIMessageUsage(item.Usage)
	knowledgeSources := extractOpenWebUIMessageKnowledgeSources(item.Sources, item.Citations)
	feedback := resolveOpenWebUIMessageFeedback(sourceChatID, nodeID, item.Annotation, opts.feedbackByChatMsg)

	return repository.ImportedConversationMessage{
		ParentIndex:          parentIndex,
		ReasoningDurationSec: reasoningDurationSec,
		Feedback:             feedback,
		Message: domainconversation.Message{
			UserID:           targetUserID,
			PublicID:         resolveOpenWebUIMessagePublicID(targetUserID, sourceChatID, nodeID, index),
			Role:             role,
			ContentType:      contentType,
			Content:          content,
			ReasoningContent: reasoning,
			BranchReason:     "default",
			TokenUsage:       totalTokens,
			InputTokens:      inputTokens,
			OutputTokens:     outputTokens,
			ReasoningTokens:  reasoningTokens,
			KnowledgeSources: knowledgeSources,
			BilledCurrency:   "USD",
			Status:           "success",
			CreatedAt:        msgTime,
			UpdatedAt:        msgTime,
		},
	}, attachments, modelName, true
}

func normalizeOpenWebUIMessageRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "user"
	case "assistant":
		return "assistant"
	case "system":
		return "system"
	default:
		return ""
	}
}

func extractOpenWebUIMessageText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var parts []openWebUIMessagePart
	if err := json.Unmarshal(raw, &parts); err == nil {
		lines := make([]string, 0, len(parts))
		for _, part := range parts {
			partType := strings.ToLower(strings.TrimSpace(part.Type))
			if partType != "" && partType != "text" {
				continue
			}
			if part.Text != "" {
				lines = append(lines, part.Text)
			}
		}
		return strings.Join(lines, "\n")
	}
	return ""
}

func extractOpenWebUIReasoning(rawContent string, item openWebUIMessagePayload) (string, string, int) {
	reasoningParts := make([]string, 0, 4)
	seenParts := make(map[string]struct{})
	totalDuration := 0

	appendReasoning := func(part string) {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return
		}
		if _, exists := seenParts[trimmed]; exists {
			return
		}
		seenParts[trimmed] = struct{}{}
		reasoningParts = append(reasoningParts, trimmed)
	}

	cleaned := rawContent
	// 1. 提取 OpenWebUI <details type="reasoning" ...>...</details> 块。
	matches := reasoningDetailsPattern.FindAllStringSubmatchIndex(cleaned, -1)
	if len(matches) > 0 {
		var rebuilt strings.Builder
		cursor := 0
		for _, m := range matches {
			fullStart, fullEnd := m[0], m[1]
			attrs := cleaned[m[2]:m[3]]
			if !detailsTypePattern.MatchString(attrs) {
				continue
			}
			rebuilt.WriteString(cleaned[cursor:fullStart])
			cursor = fullEnd

			if dur := parseDetailsDurationSeconds(attrs); dur > 0 {
				totalDuration += dur
			}
			body := cleaned[m[4]:m[5]]
			body = summaryTagPattern.ReplaceAllString(body, "")
			appendReasoning(unquoteBlockquoteLines(body))
		}
		rebuilt.WriteString(cleaned[cursor:])
		cleaned = rebuilt.String()
	}

	// 2. 提取 <think>...</think> 标签。
	thinkMatches := thinkTagPattern.FindAllStringSubmatchIndex(cleaned, -1)
	if len(thinkMatches) > 0 {
		var rebuilt strings.Builder
		cursor := 0
		for _, m := range thinkMatches {
			rebuilt.WriteString(cleaned[cursor:m[0]])
			cursor = m[1]
			appendReasoning(cleaned[m[2]:m[3]])
		}
		rebuilt.WriteString(cleaned[cursor:])
		cleaned = rebuilt.String()
	}

	// 3. 提取结构化字段 reasoning_content / reasoning / details[]。
	appendReasoning(item.ReasoningContent)
	appendReasoning(item.Reasoning)
	if len(item.Details) > 0 {
		var details []openWebUIDetailItem
		if json.Unmarshal(item.Details, &details) == nil {
			for _, detail := range details {
				if !strings.EqualFold(strings.TrimSpace(detail.Type), "reasoning") {
					continue
				}
				appendReasoning(textutil.FirstNonEmpty(detail.Content, detail.Text))
				if detail.Duration > 0 {
					totalDuration += int(math.Round(detail.Duration))
				}
			}
		}
	}

	return strings.TrimSpace(cleaned), strings.Join(reasoningParts, "\n\n"), totalDuration
}

func parseDetailsDurationSeconds(attrs string) int {
	match := detailsDurationPattern.FindStringSubmatch(attrs)
	if len(match) < 2 {
		return 0
	}
	parsed, err := strconv.ParseFloat(match[1], 64)
	if err != nil || parsed <= 0 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0
	}
	return int(math.Round(parsed))
}

func unquoteBlockquoteLines(body string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	for index, line := range lines {
		switch {
		case strings.HasPrefix(line, "> "):
			lines[index] = line[2:]
		case strings.HasPrefix(line, ">"):
			lines[index] = line[1:]
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func resolveOpenWebUIConversationTitle(rowTitle string, payloadTitle string, messages []repository.ImportedConversationMessage) string {
	title := textutil.SanitizeForTextColumn(textutil.TruncateTrimmed(textutil.FirstNonEmpty(rowTitle, payloadTitle), 255))
	if title != "" {
		return title
	}
	for _, item := range messages {
		if item.Message.Role == "user" && strings.TrimSpace(item.Message.Content) != "" {
			snippet := textutil.CompactSnippet(item.Message.Content, 40)
			if snippet != "" {
				return textutil.SanitizeForTextColumn(textutil.TruncateTrimmed(snippet, 255))
			}
		}
	}
	return openWebUIConversationFallbackTitle
}

func resolveOpenWebUIConversationModel(lastActiveModel string, payloadModels []string) string {
	if trimmed := strings.TrimSpace(lastActiveModel); trimmed != "" {
		return trimmed
	}
	for _, item := range payloadModels {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveOpenWebUIConversationLabels(metaJSON string, payloadTags []string) (string, bool) {
	var meta openWebUIMetaPayload
	if trimmed := strings.TrimSpace(metaJSON); trimmed != "" {
		_ = json.Unmarshal([]byte(trimmed), &meta)
	}

	tags := make([]string, 0, len(meta.Tags)+len(payloadTags))
	seen := make(map[string]struct{}, len(meta.Tags)+len(payloadTags))
	appendTag := func(raw string) {
		if len(tags) >= openWebUIConversationMaxTags {
			return
		}
		cleaned := textutil.SanitizeForTextColumn(textutil.TruncateTrimmed(raw, 64))
		if cleaned == "" {
			return
		}
		key := strings.ToLower(cleaned)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		tags = append(tags, cleaned)
	}

	for _, tag := range meta.Tags {
		appendTag(tag)
	}
	for _, tag := range payloadTags {
		appendTag(tag)
	}

	if len(tags) == 0 {
		return "[]", false
	}
	encoded, err := json.Marshal(tags)
	if err != nil {
		return "[]", false
	}
	return string(encoded), true
}

func inferOpenWebUIProvider(modelName string) string {
	code := strings.ToLower(strings.TrimSpace(modelName))
	switch {
	case code == "":
		return ""
	case strings.HasPrefix(code, "gpt-"):
		return "openai"
	case strings.HasPrefix(code, "claude-"):
		return "anthropic"
	default:
		return "internal"
	}
}

func openWebUIUserFolderKey(userID uint, folderID string) string {
	return fmt.Sprintf("%d\x00%s", userID, strings.TrimSpace(folderID))
}

func resolveOpenWebUIConversationProjectPublicID(userID uint, folderID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("folder\x00%d\x00%s", userID, strings.TrimSpace(folderID))))
	return "owp" + hex.EncodeToString(sum[:])[:29]
}

func resolveOpenWebUIConversationShareID(userID uint, sourceChatID string, sourceShareID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("share\x00%d\x00%s\x00%s", userID, strings.TrimSpace(sourceChatID), strings.TrimSpace(sourceShareID))))
	return "ows" + hex.EncodeToString(sum[:])[:29]
}

func (s *Service) syncOpenWebUIFolders(
	ctx context.Context,
	actorUserID uint,
	folders []repository.OpenWebUIFolderRow,
	existingUsersByEmail map[string]domainuser.User,
	dryRun bool,
	result *OpenWebUIConversationImportResult,
) (map[string]uint, error) {
	projectIDs := make(map[string]uint)
	if len(folders) == 0 || s.conversationProjectRepo == nil {
		return projectIDs, nil
	}

	byUser := make(map[uint][]repository.OpenWebUIFolderRow)
	userOrder := make([]uint, 0)
	for _, folder := range folders {
		if strings.TrimSpace(folder.SourceID) == "" || strings.TrimSpace(folder.Name) == "" {
			continue
		}
		targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, folder.UserEmail, existingUsersByEmail)
		if !matched {
			continue
		}
		if _, exists := byUser[targetUserID]; !exists {
			userOrder = append(userOrder, targetUserID)
		}
		byUser[targetUserID] = append(byUser[targetUserID], folder)
	}
	slices.Sort(userOrder)

	for _, userID := range userOrder {
		userFolders := byUser[userID]
		existingProjects, err := s.conversationProjectRepo.ListConversationProjects(ctx, userID, "")
		if err != nil {
			return nil, err
		}
		byPublicID := make(map[string]uint, len(existingProjects))
		byLowerName := make(map[string]uint, len(existingProjects))
		for _, proj := range existingProjects {
			if pid := strings.TrimSpace(proj.PublicID); pid != "" {
				byPublicID[pid] = proj.ID
			}
			if key := strings.ToLower(strings.TrimSpace(proj.Name)); key != "" {
				byLowerName[key] = proj.ID
			}
		}
		folderByID := make(map[string]repository.OpenWebUIFolderRow, len(userFolders))
		for _, f := range userFolders {
			folderByID[strings.TrimSpace(f.SourceID)] = f
		}
		projectCount := len(existingProjects)
		var nextVirtualID uint = 1<<31 - 1

		for _, f := range userFolders {
			sourceID := strings.TrimSpace(f.SourceID)
			flatName := flattenOpenWebUIFolderName(sourceID, folderByID)
			if flatName == "" {
				continue
			}
			publicID := resolveOpenWebUIConversationProjectPublicID(userID, sourceID)
			nameKey := strings.ToLower(flatName)

			if existingID, ok := byPublicID[publicID]; ok {
				projectIDs[openWebUIUserFolderKey(userID, sourceID)] = existingID
				result.ProjectsMatched++
				continue
			}
			if existingID, ok := byLowerName[nameKey]; ok {
				projectIDs[openWebUIUserFolderKey(userID, sourceID)] = existingID
				result.ProjectsMatched++
				continue
			}
			if projectCount >= openWebUIConversationMaxProjectsPerUser {
				continue
			}

			systemPrompt, defaultModel := parseOpenWebUIFolderData(f.DataJSON)
			createdAt := parseOpenWebUITimestamp(f.CreatedAtRaw)
			updatedAt := firstNonZeroTime(parseOpenWebUITimestamp(f.UpdatedAtRaw), createdAt)
			result.ProjectsCreated++
			projectCount++

			if dryRun {
				vid := nextVirtualID
				nextVirtualID--
				byPublicID[publicID] = vid
				byLowerName[nameKey] = vid
				projectIDs[openWebUIUserFolderKey(userID, sourceID)] = vid
				continue
			}

			project := &domainconversation.ConversationProject{
				UserID:         userID,
				PublicID:       publicID,
				Name:           flatName,
				SystemPrompt:   systemPrompt,
				DefaultModel:   defaultModel,
				MCPDefaultMode: domainconversation.ConversationProjectMCPDefaultModeInherit,
				Status:         "active",
				CreatedAt:      createdAt,
				UpdatedAt:      updatedAt,
			}
			if createErr := s.conversationProjectRepo.CreateConversationProject(ctx, project); createErr != nil {
				if errors.Is(createErr, repository.ErrDuplicate) {
					result.ProjectsCreated--
					result.ProjectsMatched++
					continue
				}
				return nil, createErr
			}
			byPublicID[publicID] = project.ID
			byLowerName[nameKey] = project.ID
			projectIDs[openWebUIUserFolderKey(userID, sourceID)] = project.ID
		}
	}
	return projectIDs, nil
}

func flattenOpenWebUIFolderName(folderID string, folderByID map[string]repository.OpenWebUIFolderRow) string {
	parts := make([]string, 0, 4)
	visited := make(map[string]struct{}, 4)
	cursor := strings.TrimSpace(folderID)
	for range openWebUIConversationMaxFolderDepth {
		if cursor == "" {
			break
		}
		if _, seen := visited[cursor]; seen {
			break
		}
		visited[cursor] = struct{}{}
		row, ok := folderByID[cursor]
		if !ok {
			break
		}
		segment := strings.TrimSpace(textutil.SanitizeForTextColumn(row.Name))
		if segment != "" {
			parts = append(parts, segment)
		}
		cursor = strings.TrimSpace(row.ParentID)
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Reverse(parts)
	return truncateRunes(strings.Join(parts, " / "), openWebUIConversationMaxProjectNameRunes)
}

func parseOpenWebUIFolderData(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return "", ""
	}
	var payload struct {
		SystemPrompt string   `json:"system_prompt"`
		ModelIDs     []string `json:"model_ids"`
		Data         *struct {
			SystemPrompt string   `json:"system_prompt"`
			ModelIDs     []string `json:"model_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return "", ""
	}
	sys := payload.SystemPrompt
	models := payload.ModelIDs
	if sys == "" && payload.Data != nil {
		sys = payload.Data.SystemPrompt
	}
	if len(models) == 0 && payload.Data != nil {
		models = payload.Data.ModelIDs
	}
	systemPrompt := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(sys)), openWebUILLMMaxSystemPromptRunes)
	var defaultModel string
	for _, mid := range models {
		if m := textutil.TruncateTrimmed(strings.TrimSpace(mid), 128); m != "" {
			defaultModel = m
			break
		}
	}
	return systemPrompt, defaultModel
}

func buildOpenWebUIFeedbackLookup(rows []repository.OpenWebUIFeedbackRow) map[string]string {
	if len(rows) == 0 {
		return nil
	}
	lookup := make(map[string]string, len(rows))
	for _, row := range rows {
		var meta struct {
			ChatID    string `json:"chat_id"`
			MessageID string `json:"message_id"`
		}
		if trimmed := strings.TrimSpace(row.MetaJSON); trimmed != "" {
			_ = json.Unmarshal([]byte(trimmed), &meta)
		}
		chatID := strings.TrimSpace(meta.ChatID)
		messageID := strings.TrimSpace(meta.MessageID)
		if chatID == "" || messageID == "" {
			continue
		}
		var data struct {
			Rating any `json:"rating"`
		}
		if trimmed := strings.TrimSpace(row.DataJSON); trimmed != "" {
			_ = json.Unmarshal([]byte(trimmed), &data)
		}
		if fb := normalizeOpenWebUIFeedbackRating(data.Rating); fb != "" {
			lookup[chatID+"\x00"+messageID] = fb
		}
	}
	return lookup
}

func normalizeOpenWebUIFeedbackRating(raw any) string {
	switch typed := raw.(type) {
	case float64:
		if typed > 0 {
			return "up"
		}
		if typed < 0 {
			return "down"
		}
	case int:
		if typed > 0 {
			return "up"
		}
		if typed < 0 {
			return "down"
		}
	case int64:
		if typed > 0 {
			return "up"
		}
		if typed < 0 {
			return "down"
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "+1", "up", "like", "thumbs_up":
			return "up"
		case "-1", "down", "dislike", "thumbs_down":
			return "down"
		}
	}
	return ""
}

func resolveOpenWebUIMessageFeedback(sourceChatID string, nodeID string, annotation *openWebUIAnnotation, lookup map[string]string) string {
	if len(lookup) > 0 {
		if fb := lookup[strings.TrimSpace(sourceChatID)+"\x00"+strings.TrimSpace(nodeID)]; fb != "" {
			return fb
		}
	}
	if annotation != nil {
		return normalizeOpenWebUIFeedbackRating(annotation.Rating)
	}
	return ""
}

func extractOpenWebUIMessageUsage(usage *openWebUIMessageUsage) (int64, int64, int64, int64) {
	if usage == nil {
		return 0, 0, 0, 0
	}
	input := max(usage.PromptTokens, usage.InputTokens)
	if input < 0 {
		input = 0
	}
	output := max(usage.CompletionTokens, usage.OutputTokens)
	if output < 0 {
		output = 0
	}
	total := usage.TotalTokens
	if total < 0 {
		total = 0
	}
	if total == 0 && (input > 0 || output > 0) {
		total = input + output
	}
	reasoning := usage.ReasoningTokens
	if reasoning <= 0 && usage.CompletionTokensDetails != nil && usage.CompletionTokensDetails.ReasoningTokens > 0 {
		reasoning = usage.CompletionTokensDetails.ReasoningTokens
	}
	if reasoning < 0 {
		reasoning = 0
	}
	return input, output, total, reasoning
}

func extractOpenWebUIMessageKnowledgeSources(rawSources json.RawMessage, rawCitations json.RawMessage) []domainconversation.MessageKnowledgeSource {
	raw := rawSources
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = rawCitations
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var items []struct {
		Source *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"source"`
		Document  []string         `json:"document"`
		Metadata  []map[string]any `json:"metadata"`
		Distances []float64        `json:"distances"`
	}
	if err := json.Unmarshal(trimmed, &items); err != nil || len(items) == 0 {
		return nil
	}
	sources := make([]domainconversation.MessageKnowledgeSource, 0, min(len(items), openWebUIConversationMaxKnowledgeSources))
	for _, item := range items {
		sourceName := ""
		sourceID := ""
		if item.Source != nil {
			sourceName = strings.TrimSpace(item.Source.Name)
			sourceID = strings.TrimSpace(item.Source.ID)
		}
		count := max(len(item.Document), len(item.Metadata))
		if count == 0 && sourceName != "" {
			count = 1
		}
		for i := range count {
			if len(sources) >= openWebUIConversationMaxKnowledgeSources {
				return sources
			}
			fileName := sourceName
			fileID := sourceID
			if i < len(item.Metadata) && item.Metadata[i] != nil {
				if name, ok := item.Metadata[i]["name"].(string); ok && strings.TrimSpace(name) != "" {
					fileName = strings.TrimSpace(name)
				} else if src, ok := item.Metadata[i]["source"].(string); ok && strings.TrimSpace(src) != "" && fileName == "" {
					fileName = strings.TrimSpace(src)
				}
				if fid, ok := item.Metadata[i]["file_id"].(string); ok && strings.TrimSpace(fid) != "" {
					fileID = strings.TrimSpace(fid)
				}
			}
			preview := ""
			if i < len(item.Document) {
				preview = truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(item.Document[i])), 500)
			}
			if fileName == "" && preview == "" {
				continue
			}
			var score float32
			if i < len(item.Distances) && !math.IsNaN(item.Distances[i]) && !math.IsInf(item.Distances[i], 0) {
				score = float32(item.Distances[i])
			}
			sources = append(sources, domainconversation.MessageKnowledgeSource{
				FileName:   textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(fileName), 255),
				FileID:     textutil.TruncateTrimmed(fileID, 128),
				ChunkIndex: i,
				Score:      score,
				Preview:    preview,
				Modality:   domainconversation.FileChunkModalityText,
			})
		}
	}
	if len(sources) == 0 {
		return nil
	}
	return sources
}

func extractOpenWebUIMessageAttachments(
	item openWebUIMessagePayload,
	messageIndex int,
	msgTime time.Time,
	opts openWebUIMessageBuildOptions,
) []openWebUIPendingAttachment {
	attachments := make([]openWebUIPendingAttachment, 0)
	seenHash := make(map[string]struct{})
	appendAtt := func(fileName string, mimeType string, data []byte) {
		if len(data) == 0 {
			return
		}
		sum := sha256.Sum256(data)
		hashKey := hex.EncodeToString(sum[:])
		if _, dup := seenHash[hashKey]; dup {
			return
		}
		seenHash[hashKey] = struct{}{}
		attachments = append(attachments, openWebUIPendingAttachment{
			messageIndex: messageIndex,
			fileName:     fileName,
			mimeType:     mimeType,
			data:         data,
			createdAt:    msgTime,
		})
	}

	// 1. 解析多模态 content 中的 data:image/...;base64,...。
	var parts []openWebUIMessagePart
	if len(item.Content) > 0 && json.Unmarshal(item.Content, &parts) == nil {
		imgIdx := 0
		for _, part := range parts {
			if !strings.EqualFold(strings.TrimSpace(part.Type), "image_url") || len(part.ImageURL) == 0 {
				continue
			}
			rawURL := extractOpenWebUIImagePartURL(part.ImageURL)
			if data, mimeType, ext, ok := decodeBase64DataURIImage(rawURL, openWebUIMaxDataURIImgBytes); ok {
				imgIdx++
				appendAtt(fmt.Sprintf("openwebui-image-%d%s", imgIdx, ext), mimeType, data)
			}
		}
	}

	// 2. 解析 message.files 引用（内联 data URI、本地 dataDir 磁盘文件，或 DB 提取文本兜底）。
	for idx, ref := range item.Files {
		if data, mimeType, ext, ok := decodeBase64DataURIImage(ref.URL, openWebUIMaxDataURIImgBytes); ok {
			name := strings.TrimSpace(ref.Name)
			if name == "" {
				name = fmt.Sprintf("openwebui-file-%d%s", idx+1, ext)
			}
			appendAtt(name, mimeType, data)
			continue
		}
		fileID := resolveOpenWebUIMessageFileID(ref)
		if fileID == "" {
			continue
		}
		fileRow, ok := opts.filesByID[fileID]
		if !ok {
			continue
		}
		baseName := textutil.FirstNonEmpty(fileRow.Filename, ref.Name)
		if ref.File != nil && baseName == "" {
			baseName = strings.TrimSpace(ref.File.Filename)
		}
		textContent, metaMIME := extractOpenWebUIFileContentAndMIME(fileRow.DataJSON, fileRow.MetaJSON)
		if localData, localMIME, loaded := readOpenWebUILocalFile(opts.dataDir, fileRow.Path, fileRow.SourceID, baseName, openWebUIMaxLocalFileBytes); loaded {
			mimeType := textutil.FirstNonEmpty(metaMIME, localMIME, "application/octet-stream")
			if baseName == "" {
				baseName = fmt.Sprintf("openwebui-file-%s", fileRow.SourceID)
			}
			appendAtt(baseName, mimeType, localData)
			continue
		}
		if textContent != "" {
			txtName := ensureOpenWebUITextFilename(baseName, fileRow.SourceID)
			appendAtt(txtName, "text/plain", []byte(textContent))
		}
	}

	return attachments
}

func extractOpenWebUIImagePartURL(raw json.RawMessage) string {
	var direct string
	if json.Unmarshal(raw, &direct) == nil {
		return strings.TrimSpace(direct)
	}
	var obj struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.URL)
	}
	return ""
}

func resolveOpenWebUIMessageFileID(ref openWebUIMessageFileRef) string {
	if id := strings.TrimSpace(ref.ID); id != "" {
		return id
	}
	if ref.File != nil {
		if id := strings.TrimSpace(ref.File.ID); id != "" {
			return id
		}
	}
	if match := openWebUIFileURLPattern.FindStringSubmatch(strings.TrimSpace(ref.URL)); len(match) >= 2 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

func ensureOpenWebUITextFilename(baseName string, fallbackID string) string {
	cleaned := strings.TrimSpace(filepath.Base(strings.TrimSpace(baseName)))
	if cleaned == "" || cleaned == "." || cleaned == string(filepath.Separator) {
		cleaned = "openwebui-" + strings.TrimSpace(fallbackID)
	}
	ext := strings.ToLower(filepath.Ext(cleaned))
	if ext != ".txt" && ext != ".md" && ext != ".csv" && ext != ".json" {
		cleaned += ".txt"
	}
	return cleaned
}

func (s *Service) uploadOpenWebUIConversationAttachments(ctx context.Context, candidate *openWebUIConversationCandidate) int {
	if s.fileUploader == nil || candidate == nil || len(candidate.pendingAttachments) == 0 {
		return 0
	}
	snapshotsByMsg := make(map[int][]map[string]any)
	uploadedCount := 0
	for _, att := range candidate.pendingAttachments {
		if att.messageIndex < 0 || att.messageIndex >= len(candidate.record.Messages) {
			continue
		}
		uploaded, err := s.fileUploader.UploadFile(ctx, appupload.UploadFileInput{
			UserID:       candidate.targetUserID,
			Ownership:    appupload.FileOwnershipUser,
			Purpose:      "chat_attachment",
			FileName:     att.fileName,
			MimeType:     att.mimeType,
			DeclaredSize: int64(len(att.data)),
			Reader:       bytes.NewReader(att.data),
			MaxBytes:     openWebUIMaxLocalFileBytes,
		})
		if err != nil || uploaded == nil || strings.TrimSpace(uploaded.File.FileID) == "" {
			continue
		}
		fileObj := uploaded.File
		mimeType := textutil.FirstNonEmpty(fileObj.DetectedMIME, fileObj.MimeType, att.mimeType)
		kind := appconversation.NormalizeAttachmentKind("", mimeType)
		candidate.record.Messages[att.messageIndex].Attachments = append(
			candidate.record.Messages[att.messageIndex].Attachments,
			domainconversation.Attachment{
				UserID:      candidate.targetUserID,
				FileID:      fileObj.FileID,
				Kind:        kind,
				FileName:    fileObj.FileName,
				MimeType:    fileObj.MimeType,
				FileSize:    fileObj.SizeBytes,
				SHA256:      fileObj.SHA256,
				StoragePath: fileObj.StoragePath,
				Status:      "active",
				MetaJSON:    "{}",
				UploadedAt:  att.createdAt,
			},
		)
		snapshotsByMsg[att.messageIndex] = append(snapshotsByMsg[att.messageIndex], map[string]any{
			"file_id":                  fileObj.FileID,
			"kind":                     kind,
			"file_name":                fileObj.FileName,
			"mime_type":                fileObj.MimeType,
			"detected_mime":            fileObj.DetectedMIME,
			"file_category":            fileObj.FileCategory,
			"file_size":                fileObj.SizeBytes,
			"processing_status":        fileObj.ProcessingStatus,
			"processing_ready":         fileObj.ProcessingReady,
			"processing_error_code":    fileObj.ProcessingErrorCode,
			"processing_error_message": fileObj.ProcessingErrorMessage,
		})
		uploadedCount++
	}
	for msgIdx, snapshots := range snapshotsByMsg {
		if encoded, err := json.Marshal(snapshots); err == nil {
			candidate.record.Messages[msgIdx].Message.Attachments = string(encoded)
		}
	}
	return uploadedCount
}

func buildOpenWebUIConversationShare(
	targetUserID uint,
	sourceChatID string,
	sourceShareID string,
	title string,
	modelName string,
	messages []repository.ImportedConversationMessage,
	defaultPublicIDs []string,
	updatedAt time.Time,
) *domainconversation.ConversationShare {
	allIDs := make([]string, 0, len(messages))
	for _, msg := range messages {
		if pid := strings.TrimSpace(msg.Message.PublicID); pid != "" {
			allIDs = append(allIDs, pid)
		}
	}
	if len(allIDs) == 0 {
		return nil
	}
	if len(defaultPublicIDs) == 0 {
		defaultPublicIDs = allIDs
	}
	allJSON, err := json.Marshal(allIDs)
	if err != nil {
		allJSON = []byte("[]")
	}
	defaultJSON, err := json.Marshal(defaultPublicIDs)
	if err != nil {
		defaultJSON = allJSON
	}
	return &domainconversation.ConversationShare{
		ShareID:               resolveOpenWebUIConversationShareID(targetUserID, sourceChatID, sourceShareID),
		UserID:                targetUserID,
		Status:                "active",
		TitleSnapshot:         title,
		ModelSnapshot:         modelName,
		MessageIDsJSON:        string(allJSON),
		DefaultMessageIDsJSON: string(defaultJSON),
		CreatedAt:             updatedAt,
		UpdatedAt:             updatedAt,
	}
}

func (s *Service) writeOpenWebUIConversationImportAudit(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	ip string,
	userAgent string,
	result *OpenWebUIConversationImportResult,
) {
	if result == nil {
		return
	}
	detail := map[string]any{
		"source":                        result.Source,
		"dedupe_field":                  result.DedupeField,
		"scanned":                       result.Scanned,
		"imported":                      result.Imported,
		"imported_messages":             result.ImportedMessages,
		"projects_created":              result.ProjectsCreated,
		"projects_matched":              result.ProjectsMatched,
		"shares_created":                result.SharesCreated,
		"feedbacks_imported":            result.FeedbacksImported,
		"attachments_imported":          result.AttachmentsImported,
		"skipped_outside_time_range":    result.SkippedOutsideTimeRange,
		"skipped_existing_conversation": result.SkippedExistingConversation,
		"skipped_unmatched_user":        result.SkippedUnmatchedUser,
		"skipped_empty_conversation":    result.SkippedEmptyConversation,
		"skipped_invalid_row":           result.SkippedInvalidRow,
	}
	if result.RecentDays != nil {
		detail["recent_days"] = *result.RecentDays
	}
	s.auditService.Write(ctx, auditapp.WriteInput{
		RequestID:   requestID,
		ActorUserID: actorUserID,
		Action:      openWebUIConversationAuditAction,
		Resource:    openWebUIConversationAuditResource,
		ResourceID:  openWebUIConversationImportSource,
		IP:          ip,
		UserAgent:   userAgent,
		Detail:      detail,
	})
}
