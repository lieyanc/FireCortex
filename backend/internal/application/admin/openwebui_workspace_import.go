package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	appupload "github.com/lieyanc/FireCortex/backend/internal/application/upload"
	userapp "github.com/lieyanc/FireCortex/backend/internal/application/user"
	domainconversation "github.com/lieyanc/FireCortex/backend/internal/domain/conversation"
	domainknowledgebase "github.com/lieyanc/FireCortex/backend/internal/domain/knowledgebase"
	domainmemory "github.com/lieyanc/FireCortex/backend/internal/domain/memory"
	domainpromptpreset "github.com/lieyanc/FireCortex/backend/internal/domain/promptpreset"
	domainskill "github.com/lieyanc/FireCortex/backend/internal/domain/skill"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const (
	openWebUIWorkspacePageSize         = 500
	openWebUIPromptMaxTitleRunes       = 64
	openWebUIPromptMaxTriggerRunes     = 64
	openWebUIPromptMaxDescRunes        = 256
	openWebUIPromptMaxContentRunes     = 10000
	openWebUISkillMaxTitleRunes        = 64
	openWebUISkillMaxTriggerRunes      = 64
	openWebUISkillMaxDescRunes         = 256
	openWebUISkillMaxMarkdownRunes     = 10000
	openWebUIMemoryMaxValueRunes       = 4000
	openWebUIMemoryMaxPerUser          = 500
	openWebUIKnowledgeMaxNameRunes     = 80
	openWebUIKnowledgeMaxDescRunes     = 255
	openWebUIKnowledgeAddFileBatchSize = 100
)

type openWebUIWorkspaceLoader interface {
	LoadOpenWebUIWorkspace(ctx context.Context, dsn string) (*repository.OpenWebUIWorkspaceData, error)
}

type openWebUIPromptPresetRepo interface {
	ListPromptPresets(ctx context.Context, filter repository.PromptPresetListFilter, offset int, limit int) ([]domainpromptpreset.PromptPreset, int64, error)
	CreatePromptPreset(ctx context.Context, item *domainpromptpreset.PromptPreset) (*domainpromptpreset.PromptPreset, error)
}

type openWebUISkillRepo interface {
	ListSkills(ctx context.Context, filter repository.SkillListFilter, offset int, limit int) ([]domainskill.Skill, int64, error)
	CreateSkill(ctx context.Context, item *domainskill.Skill) (*domainskill.Skill, error)
}

type openWebUIMemoryService interface {
	ListUserMemories(ctx context.Context, userID uint) ([]domainmemory.UserMemory, error)
	UpsertUserMemory(ctx context.Context, userID uint, key string, value string, scope string, updatedBy string) error
}

type openWebUIKnowledgeBaseRepo interface {
	ListKnowledgeBases(ctx context.Context, filter repository.KnowledgeBaseListFilter, offset int, limit int) ([]domainknowledgebase.KnowledgeBase, int64, error)
	CreateKnowledgeBase(ctx context.Context, item *domainknowledgebase.KnowledgeBase) (*domainknowledgebase.KnowledgeBase, error)
	ListKnowledgeBaseFiles(ctx context.Context, knowledgeBaseID uint, offset int, limit int) ([]domainconversation.FileObject, int64, error)
	AddKnowledgeBaseFiles(ctx context.Context, knowledgeBaseID uint, scope string, ownerUserID uint, actorUserID uint, fileIDs []string) error
}

func (s *Service) lookupOpenWebUIWorkspaceUsers(ctx context.Context, data *repository.OpenWebUIWorkspaceData) (map[string]domainuser.User, error) {
	if s.localMode || data == nil {
		return nil, nil
	}
	userLookup, ok := s.userService.(openWebUIConversationUserLookup)
	if !ok {
		return nil, ErrOpenWebUIImportFailed
	}
	seen := make(map[string]struct{})
	emails := make([]string, 0)
	add := func(raw string) {
		normalized, err := userapp.NormalizeEmail(raw)
		if err != nil {
			return
		}
		lower := strings.ToLower(strings.TrimSpace(normalized))
		if lower == "" {
			return
		}
		if _, dup := seen[lower]; dup {
			return
		}
		seen[lower] = struct{}{}
		emails = append(emails, lower)
	}
	for _, row := range data.Prompts {
		add(row.UserEmail)
	}
	for _, row := range data.Skills {
		add(row.UserEmail)
	}
	for _, row := range data.Memories {
		add(row.UserEmail)
	}
	for _, row := range data.KnowledgeBases {
		add(row.UserEmail)
	}
	if len(emails) == 0 {
		return map[string]domainuser.User{}, nil
	}
	return userLookup.ListUsersByLowerEmails(ctx, emails)
}

func (s *Service) importOpenWebUIPrompts(
	ctx context.Context,
	actorUserID uint,
	rows []repository.OpenWebUIPromptRow,
	usersByEmail map[string]domainuser.User,
	dryRun bool,
) (*OpenWebUIEntityImportSummary, error) {
	summary := &OpenWebUIEntityImportSummary{Scanned: len(rows)}
	if len(rows) == 0 || s.promptPresetRepo == nil {
		return summary, nil
	}

	existingByBucket := make(map[string]map[string]struct{})
	loadBucket := func(scope string, ownerUserID uint) (map[string]struct{}, error) {
		bucketKey := fmt.Sprintf("%s\x00%d", scope, ownerUserID)
		if set, loaded := existingByBucket[bucketKey]; loaded {
			return set, nil
		}
		set := make(map[string]struct{})
		filter := repository.PromptPresetListFilter{Scope: scope}
		if scope == domainpromptpreset.ScopeUser {
			ownerCopy := ownerUserID
			filter.OwnerUserID = &ownerCopy
		}
		for offset := 0; ; offset += openWebUIWorkspacePageSize {
			batch, _, err := s.promptPresetRepo.ListPromptPresets(ctx, filter, offset, openWebUIWorkspacePageSize)
			if err != nil {
				return nil, err
			}
			for _, item := range batch {
				if key := strings.ToLower(strings.TrimSpace(item.Trigger)); key != "" {
					set[key] = struct{}{}
				}
			}
			if len(batch) < openWebUIWorkspacePageSize {
				break
			}
		}
		existingByBucket[bucketKey] = set
		return set, nil
	}

	for _, row := range rows {
		content := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Content)), openWebUIPromptMaxContentRunes)
		if content == "" {
			summary.Skipped++
			continue
		}
		trigger := sanitizeOpenWebUISlugTrigger(row.Command, row.Title, openWebUIPromptMaxTriggerRunes)
		if trigger == "" {
			summary.Skipped++
			continue
		}
		title := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Title)), openWebUIPromptMaxTitleRunes)
		if title == "" {
			title = truncateRunes(trigger, openWebUIPromptMaxTitleRunes)
		}
		description := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Description)), openWebUIPromptMaxDescRunes)

		isPublic := resolveOpenWebUIResourceIsPublic(
			row.HasAccessGrantRows,
			row.PublicAccessGrant,
			row.HasAccessControlCol,
			row.HasAccessControl,
			row.AccessControlJSON,
			row.HasAccessGrantTable,
		)
		scope := domainpromptpreset.ScopeBuiltin
		var ownerUserID uint
		if !isPublic {
			targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, row.UserEmail, usersByEmail)
			if !matched {
				summary.UnmatchedUser++
				continue
			}
			scope = domainpromptpreset.ScopeUser
			ownerUserID = targetUserID
		}

		bucket, err := loadBucket(scope, ownerUserID)
		if err != nil {
			return nil, err
		}
		triggerKey := strings.ToLower(trigger)
		if _, exists := bucket[triggerKey]; exists {
			summary.Matched++
			continue
		}
		bucket[triggerKey] = struct{}{}

		if dryRun {
			summary.Created++
			continue
		}

		createdBy := actorUserID
		if ownerUserID > 0 {
			createdBy = ownerUserID
		}
		_, err = s.promptPresetRepo.CreatePromptPreset(ctx, &domainpromptpreset.PromptPreset{
			Scope:           scope,
			OwnerUserID:     ownerUserID,
			Title:           title,
			Trigger:         trigger,
			Description:     description,
			Content:         content,
			Enabled:         row.IsActive,
			CreatedByUserID: createdBy,
			UpdatedByUserID: createdBy,
		})
		if err != nil {
			if errors.Is(err, repository.ErrDuplicate) {
				summary.Matched++
				continue
			}
			return nil, err
		}
		summary.Created++
	}

	return summary, nil
}

func (s *Service) importOpenWebUISkills(
	ctx context.Context,
	actorUserID uint,
	rows []repository.OpenWebUISkillRow,
	usersByEmail map[string]domainuser.User,
	dryRun bool,
) (*OpenWebUIEntityImportSummary, error) {
	summary := &OpenWebUIEntityImportSummary{Scanned: len(rows)}
	if len(rows) == 0 || s.skillRepo == nil {
		return summary, nil
	}

	existingByBucket := make(map[string]map[string]struct{})
	loadBucket := func(scope string, ownerUserID uint) (map[string]struct{}, error) {
		bucketKey := fmt.Sprintf("%s\x00%d", scope, ownerUserID)
		if set, loaded := existingByBucket[bucketKey]; loaded {
			return set, nil
		}
		set := make(map[string]struct{})
		filter := repository.SkillListFilter{Scope: scope}
		if scope == domainskill.ScopeUser {
			ownerCopy := ownerUserID
			filter.OwnerUserID = &ownerCopy
		}
		for offset := 0; ; offset += openWebUIWorkspacePageSize {
			batch, _, err := s.skillRepo.ListSkills(ctx, filter, offset, openWebUIWorkspacePageSize)
			if err != nil {
				return nil, err
			}
			for _, item := range batch {
				if key := strings.ToLower(strings.TrimSpace(item.Trigger)); key != "" {
					set[key] = struct{}{}
				}
			}
			if len(batch) < openWebUIWorkspacePageSize {
				break
			}
		}
		existingByBucket[bucketKey] = set
		return set, nil
	}

	for _, row := range rows {
		markdown := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Content)), openWebUISkillMaxMarkdownRunes)
		if markdown == "" {
			summary.Skipped++
			continue
		}
		trigger := sanitizeOpenWebUISlugTrigger(row.SourceID, row.Name, openWebUISkillMaxTriggerRunes)
		if trigger == "" {
			summary.Skipped++
			continue
		}
		title := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Name)), openWebUISkillMaxTitleRunes)
		if title == "" {
			title = truncateRunes(trigger, openWebUISkillMaxTitleRunes)
		}
		description := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Description)), openWebUISkillMaxDescRunes)

		isPublic := resolveOpenWebUIResourceIsPublic(
			row.HasAccessGrantRows,
			row.PublicAccessGrant,
			row.HasAccessControlCol,
			row.HasAccessControl,
			row.AccessControlJSON,
			row.HasAccessGrantTable,
		)
		scope := domainskill.ScopeBuiltin
		var ownerUserID uint
		if !isPublic {
			targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, row.UserEmail, usersByEmail)
			if !matched {
				summary.UnmatchedUser++
				continue
			}
			scope = domainskill.ScopeUser
			ownerUserID = targetUserID
		}

		bucket, err := loadBucket(scope, ownerUserID)
		if err != nil {
			return nil, err
		}
		triggerKey := strings.ToLower(trigger)
		if _, exists := bucket[triggerKey]; exists {
			summary.Matched++
			continue
		}
		bucket[triggerKey] = struct{}{}

		if dryRun {
			summary.Created++
			continue
		}

		createdBy := actorUserID
		if ownerUserID > 0 {
			createdBy = ownerUserID
		}
		_, err = s.skillRepo.CreateSkill(ctx, &domainskill.Skill{
			Scope:           scope,
			OwnerUserID:     ownerUserID,
			Title:           title,
			Trigger:         trigger,
			Description:     description,
			Markdown:        markdown,
			Enabled:         row.IsActive,
			CreatedByUserID: createdBy,
			UpdatedByUserID: createdBy,
		})
		if err != nil {
			if errors.Is(err, repository.ErrDuplicate) {
				summary.Matched++
				continue
			}
			return nil, err
		}
		summary.Created++
	}

	return summary, nil
}

func (s *Service) importOpenWebUIMemories(
	ctx context.Context,
	actorUserID uint,
	rows []repository.OpenWebUIMemoryRow,
	usersByEmail map[string]domainuser.User,
	dryRun bool,
) (*OpenWebUIEntityImportSummary, error) {
	summary := &OpenWebUIEntityImportSummary{Scanned: len(rows)}
	if len(rows) == 0 || s.memoryService == nil {
		return summary, nil
	}

	type userMemoryState struct {
		keys   map[string]struct{}
		values map[string]struct{}
		count  int
	}
	stateByUser := make(map[uint]*userMemoryState)
	loadUserState := func(userID uint) (*userMemoryState, error) {
		if st, ok := stateByUser[userID]; ok {
			return st, nil
		}
		existing, err := s.memoryService.ListUserMemories(ctx, userID)
		if err != nil {
			return nil, err
		}
		st := &userMemoryState{
			keys:   make(map[string]struct{}, len(existing)),
			values: make(map[string]struct{}, len(existing)),
			count:  len(existing),
		}
		for _, item := range existing {
			if k := strings.TrimSpace(item.MemoryKey); k != "" {
				st.keys[k] = struct{}{}
			}
			if v := strings.TrimSpace(item.Value); v != "" {
				st.values[v] = struct{}{}
			}
		}
		stateByUser[userID] = st
		return st, nil
	}

	for _, row := range rows {
		value := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Content)), openWebUIMemoryMaxValueRunes)
		if value == "" {
			summary.Skipped++
			continue
		}
		targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, row.UserEmail, usersByEmail)
		if !matched {
			summary.UnmatchedUser++
			continue
		}

		st, err := loadUserState(targetUserID)
		if err != nil {
			return nil, err
		}
		memoryKey := resolveOpenWebUIMemoryKey(row.SourceID, value)
		if _, dupKey := st.keys[memoryKey]; dupKey {
			summary.Matched++
			continue
		}
		if _, dupVal := st.values[value]; dupVal {
			summary.Matched++
			continue
		}
		if st.count >= openWebUIMemoryMaxPerUser {
			summary.Skipped++
			continue
		}

		st.keys[memoryKey] = struct{}{}
		st.values[value] = struct{}{}
		st.count++

		if dryRun {
			summary.Created++
			continue
		}

		if err = s.memoryService.UpsertUserMemory(ctx, targetUserID, memoryKey, value, "long_term", "openwebui_import"); err != nil {
			return nil, err
		}
		summary.Created++
	}

	return summary, nil
}

func resolveOpenWebUIMemoryKey(sourceID string, value string) string {
	seed := strings.TrimSpace(sourceID)
	if seed == "" {
		seed = value
	}
	sum := sha256.Sum256([]byte("mem\x00" + seed))
	return "owm_" + hex.EncodeToString(sum[:])[:24]
}

func resolveOpenWebUIKnowledgeBasePublicID(scope string, ownerUserID uint, sourceID string, name string) string {
	seed := fmt.Sprintf("kb\x00%s\x00%d\x00%s\x00%s", scope, ownerUserID, strings.TrimSpace(sourceID), strings.TrimSpace(name))
	sum := sha256.Sum256([]byte(seed))
	return "kb_ow" + hex.EncodeToString(sum[:])[:27]
}

func (s *Service) importOpenWebUIKnowledgeBases(
	ctx context.Context,
	actorUserID uint,
	dataDir string,
	kbRows []repository.OpenWebUIKnowledgeRow,
	fileRows []repository.OpenWebUIFileRow,
	usersByEmail map[string]domainuser.User,
	dryRun bool,
) (*OpenWebUIKnowledgeImportSummary, error) {
	summary := &OpenWebUIKnowledgeImportSummary{KnowledgeScanned: len(kbRows)}
	if len(kbRows) == 0 || s.knowledgeBaseRepo == nil {
		return summary, nil
	}

	filesByID := make(map[string]repository.OpenWebUIFileRow, len(fileRows))
	for _, f := range fileRows {
		if id := strings.TrimSpace(f.SourceID); id != "" {
			filesByID[id] = f
		}
	}

	existingByBucket := make(map[string]map[string]domainknowledgebase.KnowledgeBase)
	loadBucket := func(scope string, ownerUserID uint) (map[string]domainknowledgebase.KnowledgeBase, error) {
		bucketKey := fmt.Sprintf("%s\x00%d", scope, ownerUserID)
		if items, loaded := existingByBucket[bucketKey]; loaded {
			return items, nil
		}
		items := make(map[string]domainknowledgebase.KnowledgeBase)
		filter := repository.KnowledgeBaseListFilter{Scope: scope}
		if scope == domainknowledgebase.ScopeUser {
			ownerCopy := ownerUserID
			filter.OwnerUserID = &ownerCopy
		}
		for offset := 0; ; offset += openWebUIWorkspacePageSize {
			batch, _, err := s.knowledgeBaseRepo.ListKnowledgeBases(ctx, filter, offset, openWebUIWorkspacePageSize)
			if err != nil {
				return nil, err
			}
			for _, kb := range batch {
				if key := strings.ToLower(strings.TrimSpace(kb.Name)); key != "" {
					items[key] = kb
				}
			}
			if len(batch) < openWebUIWorkspacePageSize {
				break
			}
		}
		existingByBucket[bucketKey] = items
		return items, nil
	}

	existingFileHashesByKB := make(map[uint]map[string]struct{})
	loadKBFileHashes := func(kbID uint) (map[string]struct{}, error) {
		if kbID == 0 {
			return map[string]struct{}{}, nil
		}
		if set, loaded := existingFileHashesByKB[kbID]; loaded {
			return set, nil
		}
		set := make(map[string]struct{})
		for offset := 0; ; offset += openWebUIWorkspacePageSize {
			batch, _, err := s.knowledgeBaseRepo.ListKnowledgeBaseFiles(ctx, kbID, offset, openWebUIWorkspacePageSize)
			if err != nil {
				return nil, err
			}
			for _, f := range batch {
				if hash := strings.ToLower(strings.TrimSpace(f.SHA256)); hash != "" {
					set[hash] = struct{}{}
				}
			}
			if len(batch) < openWebUIWorkspacePageSize {
				break
			}
		}
		existingFileHashesByKB[kbID] = set
		return set, nil
	}

	for _, row := range kbRows {
		name := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Name)), openWebUIKnowledgeMaxNameRunes)
		if name == "" {
			summary.KnowledgeSkipped++
			continue
		}
		description := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(row.Description)), openWebUIKnowledgeMaxDescRunes)

		isPublic := resolveOpenWebUIResourceIsPublic(
			row.HasAccessGrantRows,
			row.PublicAccessGrant,
			row.HasAccessControlCol,
			row.HasAccessControl,
			row.AccessControlJSON,
			row.HasAccessGrantTable,
		)
		scope := domainknowledgebase.ScopeBuiltin
		var ownerUserID uint
		uploadUserID := actorUserID
		ownership := appupload.FileOwnershipSystem
		if !isPublic {
			targetUserID, matched := resolveOpenWebUIConversationTargetUser(s.localMode, actorUserID, row.UserEmail, usersByEmail)
			if !matched {
				summary.UnmatchedUser++
				continue
			}
			scope = domainknowledgebase.ScopeUser
			ownerUserID = targetUserID
			uploadUserID = targetUserID
			ownership = appupload.FileOwnershipUser
		}

		bucket, err := loadBucket(scope, ownerUserID)
		if err != nil {
			return nil, err
		}
		nameKey := strings.ToLower(name)
		kb, exists := bucket[nameKey]
		if exists {
			summary.KnowledgeMatched++
		} else {
			summary.KnowledgeCreated++
			if !dryRun {
				createdBy := actorUserID
				if ownerUserID > 0 {
					createdBy = ownerUserID
				}
				created, createErr := s.knowledgeBaseRepo.CreateKnowledgeBase(ctx, &domainknowledgebase.KnowledgeBase{
					PublicID:        resolveOpenWebUIKnowledgeBasePublicID(scope, ownerUserID, row.SourceID, name),
					Scope:           scope,
					OwnerUserID:     ownerUserID,
					Name:            name,
					Description:     description,
					Enabled:         true,
					CreatedByUserID: createdBy,
					UpdatedByUserID: createdBy,
				})
				if createErr != nil {
					if errors.Is(createErr, repository.ErrDuplicate) {
						summary.KnowledgeCreated--
						summary.KnowledgeMatched++
						continue
					}
					return nil, createErr
				}
				kb = *created
			}
			bucket[nameKey] = kb
		}

		// 导入关联文件（优先读取 dataDir 本地文件，缺失时回退到 file.data.content 文本快照）。
		if len(row.FileIDs) == 0 {
			continue
		}
		kbHashes, err := loadKBFileHashes(kb.ID)
		if err != nil {
			return nil, err
		}
		pendingFileIDs := make([]string, 0, len(row.FileIDs))
		seenSourceFiles := make(map[string]struct{}, len(row.FileIDs))

		for _, rawFileID := range row.FileIDs {
			fileID := strings.TrimSpace(rawFileID)
			if fileID == "" {
				continue
			}
			if _, dup := seenSourceFiles[fileID]; dup {
				continue
			}
			seenSourceFiles[fileID] = struct{}{}
			summary.FilesScanned++

			fileRow, ok := filesByID[fileID]
			if !ok {
				summary.FilesSkipped++
				continue
			}
			data, fileName, mimeType, resolved := resolveOpenWebUIKnowledgeFileContent(dataDir, fileRow)
			if !resolved || len(data) == 0 {
				summary.FilesSkipped++
				continue
			}
			digest := sha256.Sum256(data)
			hashHex := hex.EncodeToString(digest[:])
			if _, alreadyLinked := kbHashes[hashHex]; alreadyLinked {
				summary.FilesReused++
				continue
			}
			if s.fileUploader == nil {
				summary.FilesSkipped++
				continue
			}
			kbHashes[hashHex] = struct{}{}
			if dryRun {
				summary.FilesImported++
				continue
			}

			uploaded, uploadErr := s.fileUploader.UploadFile(ctx, appupload.UploadFileInput{
				UserID:       uploadUserID,
				Ownership:    ownership,
				Purpose:      "knowledge_base",
				FileName:     fileName,
				MimeType:     mimeType,
				DeclaredSize: int64(len(data)),
				Reader:       bytes.NewReader(data),
				MaxBytes:     openWebUIMaxLocalFileBytes,
			})
			if uploadErr != nil || uploaded == nil || strings.TrimSpace(uploaded.File.FileID) == "" {
				summary.FilesSkipped++
				continue
			}
			pendingFileIDs = append(pendingFileIDs, uploaded.File.FileID)
			summary.FilesImported++
		}

		if !dryRun && kb.ID > 0 && len(pendingFileIDs) > 0 {
			for start := 0; start < len(pendingFileIDs); start += openWebUIKnowledgeAddFileBatchSize {
				end := min(start+openWebUIKnowledgeAddFileBatchSize, len(pendingFileIDs))
				if addErr := s.knowledgeBaseRepo.AddKnowledgeBaseFiles(ctx, kb.ID, scope, ownerUserID, actorUserID, pendingFileIDs[start:end]); addErr != nil {
					return nil, addErr
				}
			}
		}
	}

	return summary, nil
}

func resolveOpenWebUIKnowledgeFileContent(dataDir string, row repository.OpenWebUIFileRow) ([]byte, string, string, bool) {
	textContent, metaMIME := extractOpenWebUIFileContentAndMIME(row.DataJSON, row.MetaJSON)
	if data, localMIME, ok := readOpenWebUILocalFile(dataDir, row.Path, row.SourceID, row.Filename, openWebUIMaxLocalFileBytes); ok {
		fileName := strings.TrimSpace(row.Filename)
		if fileName == "" {
			fileName = "openwebui-file-" + strings.TrimSpace(row.SourceID)
		}
		mimeType := textutil.FirstNonEmpty(metaMIME, localMIME, "application/octet-stream")
		return data, fileName, mimeType, true
	}
	if textContent != "" {
		return []byte(textContent), ensureOpenWebUITextFilename(row.Filename, row.SourceID), "text/plain", true
	}
	return nil, "", "", false
}
