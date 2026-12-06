package openwebui

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"gorm.io/gorm"
)

type promptDBRow struct {
	SourceID          string `gorm:"column:source_id"`
	Command           string `gorm:"column:command"`
	SourceUserID      string `gorm:"column:source_user_id"`
	UserEmail         string `gorm:"column:user_email"`
	Title             string `gorm:"column:title"`
	Content           string `gorm:"column:content"`
	MetaJSON          string `gorm:"column:meta_json"`
	IsActive          bool   `gorm:"column:is_active"`
	AccessControlJSON string `gorm:"column:access_control_json"`
	HasAccessControl  int    `gorm:"column:has_access_control"`
}

type skillDBRow struct {
	SourceID          string `gorm:"column:source_id"`
	Name              string `gorm:"column:name"`
	SourceUserID      string `gorm:"column:source_user_id"`
	UserEmail         string `gorm:"column:user_email"`
	Description       string `gorm:"column:description"`
	Content           string `gorm:"column:content"`
	IsActive          bool   `gorm:"column:is_active"`
	AccessControlJSON string `gorm:"column:access_control_json"`
	HasAccessControl  int    `gorm:"column:has_access_control"`
}

type memoryDBRow struct {
	SourceID     string `gorm:"column:source_id"`
	SourceUserID string `gorm:"column:source_user_id"`
	UserEmail    string `gorm:"column:user_email"`
	Content      string `gorm:"column:content"`
	CreatedAtRaw string `gorm:"column:created_at_raw"`
	UpdatedAtRaw string `gorm:"column:updated_at_raw"`
}

type folderDBRow struct {
	SourceID     string `gorm:"column:source_id"`
	ParentID     string `gorm:"column:parent_id"`
	SourceUserID string `gorm:"column:source_user_id"`
	UserEmail    string `gorm:"column:user_email"`
	Name         string `gorm:"column:name"`
	DataJSON     string `gorm:"column:data_json"`
	CreatedAtRaw string `gorm:"column:created_at_raw"`
	UpdatedAtRaw string `gorm:"column:updated_at_raw"`
}

type feedbackDBRow struct {
	SourceID     string `gorm:"column:source_id"`
	SourceUserID string `gorm:"column:source_user_id"`
	UserEmail    string `gorm:"column:user_email"`
	Type         string `gorm:"column:type"`
	DataJSON     string `gorm:"column:data_json"`
	MetaJSON     string `gorm:"column:meta_json"`
	CreatedAtRaw string `gorm:"column:created_at_raw"`
}

type fileDBRow struct {
	SourceID     string `gorm:"column:source_id"`
	SourceUserID string `gorm:"column:source_user_id"`
	UserEmail    string `gorm:"column:user_email"`
	Filename     string `gorm:"column:filename"`
	Path         string `gorm:"column:path"`
	Hash         string `gorm:"column:hash"`
	DataJSON     string `gorm:"column:data_json"`
	MetaJSON     string `gorm:"column:meta_json"`
	CreatedAtRaw string `gorm:"column:created_at_raw"`
}

type knowledgeDBRow struct {
	SourceID          string `gorm:"column:source_id"`
	SourceUserID      string `gorm:"column:source_user_id"`
	UserEmail         string `gorm:"column:user_email"`
	Name              string `gorm:"column:name"`
	Description       string `gorm:"column:description"`
	DataJSON          string `gorm:"column:data_json"`
	MetaJSON          string `gorm:"column:meta_json"`
	AccessControlJSON string `gorm:"column:access_control_json"`
	HasAccessControl  int    `gorm:"column:has_access_control"`
}

type knowledgeFileLinkRow struct {
	KnowledgeID string `gorm:"column:knowledge_id"`
	FileID      string `gorm:"column:file_id"`
}

type resourceAccessGrantRow struct {
	ResourceType  string `gorm:"column:resource_type"`
	ResourceID    string `gorm:"column:resource_id"`
	PrincipalType string `gorm:"column:principal_type"`
	PrincipalID   string `gorm:"column:principal_id"`
}

type redemptionCodeDBRow struct {
	Code         string  `gorm:"column:code"`
	CreditValue  float64 `gorm:"column:credit_value"`
	IsRedeemed   bool    `gorm:"column:is_redeemed"`
	ExpiresAtRaw string  `gorm:"column:expires_at_raw"`
	CreatedAtRaw string  `gorm:"column:created_at_raw"`
	Description  string  `gorm:"column:description"`
}

// LoadOpenWebUIWorkspace 从外部 OpenWebUI 数据库一次性读取提示词、技能、记忆、文件夹、反馈、知识库、文件、MCP 服务、公告、系统设置与兑换码。
func (RowLoader) LoadOpenWebUIWorkspace(ctx context.Context, dsn string) (*repository.OpenWebUIWorkspaceData, error) {
	db, err := openDB(dsn)
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()

	return loadOpenWebUIWorkspaceFromDB(ctx, db)
}

// LoadOpenWebUIConversationExtras 读取对话导入所需的辅助表（folder、feedback、file）。
func (RowLoader) LoadOpenWebUIConversationExtras(ctx context.Context, dsn string) ([]repository.OpenWebUIFolderRow, []repository.OpenWebUIFeedbackRow, []repository.OpenWebUIFileRow, error) {
	db, err := openDB(dsn)
	if err != nil {
		return nil, nil, nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, nil, err
	}
	defer sqlDB.Close()

	migrator := db.Migrator()
	hasUser := migrator.HasTable("user") && migrator.HasColumn("user", "id") && migrator.HasColumn("user", "email")

	folders, err := loadOpenWebUIFoldersFromDB(ctx, db, migrator, hasUser)
	if err != nil {
		return nil, nil, nil, err
	}
	feedbacks, err := loadOpenWebUIFeedbacksFromDB(ctx, db, migrator, hasUser)
	if err != nil {
		return nil, nil, nil, err
	}
	files, err := loadOpenWebUIFilesFromDB(ctx, db, migrator, hasUser)
	if err != nil {
		return nil, nil, nil, err
	}
	return folders, feedbacks, files, nil
}

func loadOpenWebUIWorkspaceFromDB(ctx context.Context, db *gorm.DB) (*repository.OpenWebUIWorkspaceData, error) {
	migrator := db.Migrator()
	hasUser := migrator.HasTable("user") && migrator.HasColumn("user", "id") && migrator.HasColumn("user", "email")
	hasAccessGrant := migrator.HasTable("access_grant") &&
		migrator.HasColumn("access_grant", "resource_type") &&
		migrator.HasColumn("access_grant", "resource_id") &&
		migrator.HasColumn("access_grant", "principal_type") &&
		migrator.HasColumn("access_grant", "principal_id")

	var grantIndex map[string]map[string]resourceGrantSummary
	if hasAccessGrant {
		var err error
		grantIndex, err = loadResourceAccessGrants(ctx, db, []string{"prompt", "skill", "knowledge"})
		if err != nil {
			return nil, err
		}
	}

	data := &repository.OpenWebUIWorkspaceData{
		HasPromptTable:         migrator.HasTable("prompt"),
		HasSkillTable:          migrator.HasTable("skill"),
		HasMemoryTable:         migrator.HasTable("memory"),
		HasKnowledgeTable:      migrator.HasTable("knowledge"),
		HasFileTable:           migrator.HasTable("file"),
		HasFolderTable:         migrator.HasTable("folder"),
		HasFeedbackTable:       migrator.HasTable("feedback"),
		HasConfigTable:         hasOpenWebUIConfigTable(migrator),
		HasRedemptionCodeTable: migrator.HasTable("redemption_code"),
	}

	var err error
	if data.HasPromptTable {
		data.Prompts, err = loadOpenWebUIPromptsFromDB(ctx, db, migrator, hasUser, hasAccessGrant, grantIndex["prompt"])
		if err != nil {
			return nil, err
		}
	}
	if data.HasSkillTable {
		data.Skills, err = loadOpenWebUISkillsFromDB(ctx, db, migrator, hasUser, hasAccessGrant, grantIndex["skill"])
		if err != nil {
			return nil, err
		}
	}
	if data.HasMemoryTable {
		data.Memories, err = loadOpenWebUIMemoriesFromDB(ctx, db, migrator, hasUser)
		if err != nil {
			return nil, err
		}
	}
	if data.HasFolderTable {
		data.Folders, err = loadOpenWebUIFoldersFromDB(ctx, db, migrator, hasUser)
		if err != nil {
			return nil, err
		}
	}
	if data.HasFeedbackTable {
		data.Feedbacks, err = loadOpenWebUIFeedbacksFromDB(ctx, db, migrator, hasUser)
		if err != nil {
			return nil, err
		}
	}
	if data.HasFileTable {
		data.Files, err = loadOpenWebUIFilesFromDB(ctx, db, migrator, hasUser)
		if err != nil {
			return nil, err
		}
	}
	if data.HasKnowledgeTable {
		data.KnowledgeBases, err = loadOpenWebUIKnowledgeFromDB(ctx, db, migrator, hasUser, hasAccessGrant, grantIndex["knowledge"])
		if err != nil {
			return nil, err
		}
	}
	if data.HasConfigTable {
		cfgMap, _, cfgErr := loadOpenWebUIConfigMap(ctx, db)
		if cfgErr != nil {
			return nil, cfgErr
		}
		if len(cfgMap) > 0 {
			data.MCPServers = parseOpenWebUIMCPServers(cfgMap)
			data.Banners = parseOpenWebUIBanners(cfgMap)
			data.SystemSettings = parseOpenWebUISystemSettings(cfgMap)
		}
	}
	if data.HasRedemptionCodeTable {
		data.RedemptionCodes, err = loadOpenWebUIRedemptionCodesFromDB(ctx, db, migrator)
		if err != nil {
			return nil, err
		}
	}

	return data, nil
}

type resourceGrantSummary struct {
	HasRows  bool
	IsPublic bool
}

func loadResourceAccessGrants(ctx context.Context, db *gorm.DB, resourceTypes []string) (map[string]map[string]resourceGrantSummary, error) {
	rows := make([]resourceAccessGrantRow, 0)
	query := `SELECT LOWER(COALESCE(CAST(ag.resource_type AS TEXT), '')) AS resource_type,
       COALESCE(CAST(ag.resource_id AS TEXT), '') AS resource_id,
       LOWER(COALESCE(CAST(ag.principal_type AS TEXT), '')) AS principal_type,
       COALESCE(CAST(ag.principal_id AS TEXT), '') AS principal_id
FROM "access_grant" AS ag
WHERE LOWER(CAST(ag.resource_type AS TEXT)) IN ?`
	if err := db.WithContext(ctx).Raw(query, resourceTypes).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]map[string]resourceGrantSummary, len(resourceTypes))
	for _, row := range rows {
		rt := strings.TrimSpace(row.ResourceType)
		rid := strings.TrimSpace(row.ResourceID)
		if rt == "" || rid == "" {
			continue
		}
		byID := result[rt]
		if byID == nil {
			byID = make(map[string]resourceGrantSummary)
			result[rt] = byID
		}
		summary := byID[rid]
		summary.HasRows = true
		if strings.TrimSpace(row.PrincipalID) == "*" && (row.PrincipalType == "user" || row.PrincipalType == "") {
			summary.IsPublic = true
		}
		byID[rid] = summary
	}
	return result, nil
}

func loadOpenWebUIPromptsFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
	hasAccessGrant bool,
	grants map[string]resourceGrantSummary,
) ([]repository.OpenWebUIPromptRow, error) {
	if !migrator.HasColumn("prompt", "command") || !migrator.HasColumn("prompt", "content") {
		return nil, nil
	}
	hasID := migrator.HasColumn("prompt", "id")
	hasUserID := migrator.HasColumn("prompt", "user_id")
	hasTitle := migrator.HasColumn("prompt", "title")
	hasName := migrator.HasColumn("prompt", "name")
	hasMeta := migrator.HasColumn("prompt", "meta")
	hasIsActive := migrator.HasColumn("prompt", "is_active")
	hasAC := migrator.HasColumn("prompt", "access_control")

	idExpr := `COALESCE(CAST(p.command AS TEXT), '')`
	if hasID {
		idExpr = `COALESCE(CAST(p.id AS TEXT), '')`
	}
	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(p.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = p.user_id`
		}
	}
	titleExpr := `''`
	switch {
	case hasTitle && hasName:
		titleExpr = `COALESCE(NULLIF(CAST(p.title AS TEXT), ''), CAST(p.name AS TEXT), '')`
	case hasName:
		titleExpr = `COALESCE(CAST(p.name AS TEXT), '')`
	case hasTitle:
		titleExpr = `COALESCE(CAST(p.title AS TEXT), '')`
	}
	metaExpr := `''`
	if hasMeta {
		metaExpr = `COALESCE(CAST(p.meta AS TEXT), '')`
	}
	isActiveExpr := `TRUE`
	if hasIsActive {
		isActiveExpr = `COALESCE(p.is_active, TRUE)`
	}
	acExpr := `''`
	hasACExpr := `0`
	if hasAC {
		acExpr = `COALESCE(CAST(p.access_control AS TEXT), '')`
		hasACExpr = `CASE WHEN p.access_control IS NULL THEN 0 ELSE 1 END`
	}

	query := fmt.Sprintf(`SELECT %s AS source_id,
       COALESCE(CAST(p.command AS TEXT), '') AS command,
       %s AS source_user_id,
       %s AS user_email,
       %s AS title,
       COALESCE(CAST(p.content AS TEXT), '') AS content,
       %s AS meta_json,
       %s AS is_active,
       %s AS access_control_json,
       %s AS has_access_control
FROM "prompt" AS p%s
ORDER BY p.command ASC`, idExpr, userIDExpr, userEmailExpr, titleExpr, metaExpr, isActiveExpr, acExpr, hasACExpr, userJoin)

	rows := make([]promptDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIPromptRow, 0, len(rows))
	for _, row := range rows {
		desc := extractMetaDescription(row.MetaJSON)
		sourceID := strings.TrimSpace(row.SourceID)
		command := strings.TrimSpace(row.Command)
		grant := grants[sourceID]
		if !grant.HasRows && command != "" && command != sourceID {
			grant = grants[command]
		}
		results = append(results, repository.OpenWebUIPromptRow{
			SourceID:            sourceID,
			Command:             command,
			SourceUserID:        strings.TrimSpace(row.SourceUserID),
			UserEmail:           strings.TrimSpace(row.UserEmail),
			Title:               strings.TrimSpace(row.Title),
			Content:             row.Content,
			Description:         desc,
			IsActive:            row.IsActive,
			AccessControlJSON:   row.AccessControlJSON,
			HasAccessControl:    row.HasAccessControl != 0,
			HasAccessControlCol: hasAC,
			HasAccessGrantTable: hasAccessGrant,
			HasAccessGrantRows:  grant.HasRows,
			PublicAccessGrant:   grant.IsPublic,
		})
	}
	return results, nil
}

func loadOpenWebUISkillsFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
	hasAccessGrant bool,
	grants map[string]resourceGrantSummary,
) ([]repository.OpenWebUISkillRow, error) {
	if !migrator.HasColumn("skill", "id") || !migrator.HasColumn("skill", "content") {
		return nil, nil
	}
	hasName := migrator.HasColumn("skill", "name")
	hasUserID := migrator.HasColumn("skill", "user_id")
	hasDesc := migrator.HasColumn("skill", "description")
	hasIsActive := migrator.HasColumn("skill", "is_active")
	hasAC := migrator.HasColumn("skill", "access_control")

	nameExpr := `COALESCE(CAST(s.id AS TEXT), '')`
	if hasName {
		nameExpr = `COALESCE(CAST(s.name AS TEXT), '')`
	}
	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(s.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = s.user_id`
		}
	}
	descExpr := `''`
	if hasDesc {
		descExpr = `COALESCE(CAST(s.description AS TEXT), '')`
	}
	isActiveExpr := `TRUE`
	if hasIsActive {
		isActiveExpr = `COALESCE(s.is_active, TRUE)`
	}
	acExpr := `''`
	hasACExpr := `0`
	if hasAC {
		acExpr = `COALESCE(CAST(s.access_control AS TEXT), '')`
		hasACExpr = `CASE WHEN s.access_control IS NULL THEN 0 ELSE 1 END`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(s.id AS TEXT), '') AS source_id,
       %s AS name,
       %s AS source_user_id,
       %s AS user_email,
       %s AS description,
       COALESCE(CAST(s.content AS TEXT), '') AS content,
       %s AS is_active,
       %s AS access_control_json,
       %s AS has_access_control
FROM "skill" AS s%s
ORDER BY s.id ASC`, nameExpr, userIDExpr, userEmailExpr, descExpr, isActiveExpr, acExpr, hasACExpr, userJoin)

	rows := make([]skillDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUISkillRow, 0, len(rows))
	for _, row := range rows {
		sourceID := strings.TrimSpace(row.SourceID)
		grant := grants[sourceID]
		results = append(results, repository.OpenWebUISkillRow{
			SourceID:            sourceID,
			Name:                strings.TrimSpace(row.Name),
			SourceUserID:        strings.TrimSpace(row.SourceUserID),
			UserEmail:           strings.TrimSpace(row.UserEmail),
			Description:         strings.TrimSpace(row.Description),
			Content:             row.Content,
			IsActive:            row.IsActive,
			AccessControlJSON:   row.AccessControlJSON,
			HasAccessControl:    row.HasAccessControl != 0,
			HasAccessControlCol: hasAC,
			HasAccessGrantTable: hasAccessGrant,
			HasAccessGrantRows:  grant.HasRows,
			PublicAccessGrant:   grant.IsPublic,
		})
	}
	return results, nil
}

func loadOpenWebUIMemoriesFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
) ([]repository.OpenWebUIMemoryRow, error) {
	if !migrator.HasColumn("memory", "id") || !migrator.HasColumn("memory", "content") {
		return nil, nil
	}
	hasUserID := migrator.HasColumn("memory", "user_id")
	hasCreatedAt := migrator.HasColumn("memory", "created_at")
	hasUpdatedAt := migrator.HasColumn("memory", "updated_at")

	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(m.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = m.user_id`
		}
	}
	createdExpr := `''`
	if hasCreatedAt {
		createdExpr = `COALESCE(CAST(m.created_at AS TEXT), '')`
	}
	updatedExpr := `''`
	if hasUpdatedAt {
		updatedExpr = `COALESCE(CAST(m.updated_at AS TEXT), '')`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(m.id AS TEXT), '') AS source_id,
       %s AS source_user_id,
       %s AS user_email,
       COALESCE(CAST(m.content AS TEXT), '') AS content,
       %s AS created_at_raw,
       %s AS updated_at_raw
FROM "memory" AS m%s
ORDER BY m.id ASC`, userIDExpr, userEmailExpr, createdExpr, updatedExpr, userJoin)

	rows := make([]memoryDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIMemoryRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIMemoryRow{
			SourceID:     strings.TrimSpace(row.SourceID),
			SourceUserID: strings.TrimSpace(row.SourceUserID),
			UserEmail:    strings.TrimSpace(row.UserEmail),
			Content:      row.Content,
			CreatedAtRaw: strings.TrimSpace(row.CreatedAtRaw),
			UpdatedAtRaw: strings.TrimSpace(row.UpdatedAtRaw),
		})
	}
	return results, nil
}

func loadOpenWebUIFoldersFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
) ([]repository.OpenWebUIFolderRow, error) {
	if !migrator.HasTable("folder") || !migrator.HasColumn("folder", "id") || !migrator.HasColumn("folder", "name") {
		return nil, nil
	}
	hasParentID := migrator.HasColumn("folder", "parent_id")
	hasUserID := migrator.HasColumn("folder", "user_id")
	hasData := migrator.HasColumn("folder", "data")
	hasCreatedAt := migrator.HasColumn("folder", "created_at")
	hasUpdatedAt := migrator.HasColumn("folder", "updated_at")

	parentExpr := `''`
	if hasParentID {
		parentExpr = `COALESCE(CAST(f.parent_id AS TEXT), '')`
	}
	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(f.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = f.user_id`
		}
	}
	dataExpr := `''`
	if hasData {
		dataExpr = `COALESCE(CAST(f.data AS TEXT), '')`
	}
	createdExpr := `''`
	if hasCreatedAt {
		createdExpr = `COALESCE(CAST(f.created_at AS TEXT), '')`
	}
	updatedExpr := `''`
	if hasUpdatedAt {
		updatedExpr = `COALESCE(CAST(f.updated_at AS TEXT), '')`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(f.id AS TEXT), '') AS source_id,
       %s AS parent_id,
       %s AS source_user_id,
       %s AS user_email,
       COALESCE(CAST(f.name AS TEXT), '') AS name,
       %s AS data_json,
       %s AS created_at_raw,
       %s AS updated_at_raw
FROM "folder" AS f%s
ORDER BY f.id ASC`, parentExpr, userIDExpr, userEmailExpr, dataExpr, createdExpr, updatedExpr, userJoin)

	rows := make([]folderDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIFolderRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIFolderRow{
			SourceID:     strings.TrimSpace(row.SourceID),
			ParentID:     strings.TrimSpace(row.ParentID),
			SourceUserID: strings.TrimSpace(row.SourceUserID),
			UserEmail:    strings.TrimSpace(row.UserEmail),
			Name:         strings.TrimSpace(row.Name),
			DataJSON:     row.DataJSON,
			CreatedAtRaw: strings.TrimSpace(row.CreatedAtRaw),
			UpdatedAtRaw: strings.TrimSpace(row.UpdatedAtRaw),
		})
	}
	return results, nil
}

func loadOpenWebUIFeedbacksFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
) ([]repository.OpenWebUIFeedbackRow, error) {
	if !migrator.HasTable("feedback") || !migrator.HasColumn("feedback", "id") {
		return nil, nil
	}
	hasUserID := migrator.HasColumn("feedback", "user_id")
	hasType := migrator.HasColumn("feedback", "type")
	hasData := migrator.HasColumn("feedback", "data")
	hasMeta := migrator.HasColumn("feedback", "meta")
	hasCreatedAt := migrator.HasColumn("feedback", "created_at")

	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(fb.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = fb.user_id`
		}
	}
	typeExpr := `''`
	if hasType {
		typeExpr = `COALESCE(CAST(fb.type AS TEXT), '')`
	}
	dataExpr := `''`
	if hasData {
		dataExpr = `COALESCE(CAST(fb.data AS TEXT), '')`
	}
	metaExpr := `''`
	if hasMeta {
		metaExpr = `COALESCE(CAST(fb.meta AS TEXT), '')`
	}
	createdExpr := `''`
	if hasCreatedAt {
		createdExpr = `COALESCE(CAST(fb.created_at AS TEXT), '')`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(fb.id AS TEXT), '') AS source_id,
       %s AS source_user_id,
       %s AS user_email,
       %s AS type,
       %s AS data_json,
       %s AS meta_json,
       %s AS created_at_raw
FROM "feedback" AS fb%s
ORDER BY fb.id ASC`, userIDExpr, userEmailExpr, typeExpr, dataExpr, metaExpr, createdExpr, userJoin)

	rows := make([]feedbackDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIFeedbackRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIFeedbackRow{
			SourceID:     strings.TrimSpace(row.SourceID),
			SourceUserID: strings.TrimSpace(row.SourceUserID),
			UserEmail:    strings.TrimSpace(row.UserEmail),
			Type:         strings.TrimSpace(row.Type),
			DataJSON:     row.DataJSON,
			MetaJSON:     row.MetaJSON,
			CreatedAtRaw: strings.TrimSpace(row.CreatedAtRaw),
		})
	}
	return results, nil
}

func loadOpenWebUIFilesFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
) ([]repository.OpenWebUIFileRow, error) {
	if !migrator.HasTable("file") || !migrator.HasColumn("file", "id") {
		return nil, nil
	}
	hasUserID := migrator.HasColumn("file", "user_id")
	hasFilename := migrator.HasColumn("file", "filename")
	hasPath := migrator.HasColumn("file", "path")
	hasHash := migrator.HasColumn("file", "hash")
	hasData := migrator.HasColumn("file", "data")
	hasMeta := migrator.HasColumn("file", "meta")
	hasCreatedAt := migrator.HasColumn("file", "created_at")

	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(f.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = f.user_id`
		}
	}
	filenameExpr := `''`
	if hasFilename {
		filenameExpr = `COALESCE(CAST(f.filename AS TEXT), '')`
	}
	pathExpr := `''`
	if hasPath {
		pathExpr = `COALESCE(CAST(f.path AS TEXT), '')`
	}
	hashExpr := `''`
	if hasHash {
		hashExpr = `COALESCE(CAST(f.hash AS TEXT), '')`
	}
	dataExpr := `''`
	if hasData {
		dataExpr = `COALESCE(CAST(f.data AS TEXT), '')`
	}
	metaExpr := `''`
	if hasMeta {
		metaExpr = `COALESCE(CAST(f.meta AS TEXT), '')`
	}
	createdExpr := `''`
	if hasCreatedAt {
		createdExpr = `COALESCE(CAST(f.created_at AS TEXT), '')`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(f.id AS TEXT), '') AS source_id,
       %s AS source_user_id,
       %s AS user_email,
       %s AS filename,
       %s AS path,
       %s AS hash,
       %s AS data_json,
       %s AS meta_json,
       %s AS created_at_raw
FROM "file" AS f%s
ORDER BY f.id ASC`, userIDExpr, userEmailExpr, filenameExpr, pathExpr, hashExpr, dataExpr, metaExpr, createdExpr, userJoin)

	rows := make([]fileDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIFileRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIFileRow{
			SourceID:     strings.TrimSpace(row.SourceID),
			SourceUserID: strings.TrimSpace(row.SourceUserID),
			UserEmail:    strings.TrimSpace(row.UserEmail),
			Filename:     strings.TrimSpace(row.Filename),
			Path:         strings.TrimSpace(row.Path),
			Hash:         strings.TrimSpace(row.Hash),
			DataJSON:     row.DataJSON,
			MetaJSON:     row.MetaJSON,
			CreatedAtRaw: strings.TrimSpace(row.CreatedAtRaw),
		})
	}
	return results, nil
}

func loadOpenWebUIKnowledgeFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
	hasUser bool,
	hasAccessGrant bool,
	grants map[string]resourceGrantSummary,
) ([]repository.OpenWebUIKnowledgeRow, error) {
	if !migrator.HasColumn("knowledge", "id") || !migrator.HasColumn("knowledge", "name") {
		return nil, nil
	}
	hasUserID := migrator.HasColumn("knowledge", "user_id")
	hasDesc := migrator.HasColumn("knowledge", "description")
	hasData := migrator.HasColumn("knowledge", "data")
	hasMeta := migrator.HasColumn("knowledge", "meta")
	hasAC := migrator.HasColumn("knowledge", "access_control")

	userIDExpr := `''`
	userEmailExpr := `''`
	userJoin := ""
	if hasUserID {
		userIDExpr = `COALESCE(CAST(k.user_id AS TEXT), '')`
		if hasUser {
			userEmailExpr = `COALESCE(u.email, '')`
			userJoin = ` LEFT JOIN "user" AS u ON u.id = k.user_id`
		}
	}
	descExpr := `''`
	if hasDesc {
		descExpr = `COALESCE(CAST(k.description AS TEXT), '')`
	}
	dataExpr := `''`
	if hasData {
		dataExpr = `COALESCE(CAST(k.data AS TEXT), '')`
	}
	metaExpr := `''`
	if hasMeta {
		metaExpr = `COALESCE(CAST(k.meta AS TEXT), '')`
	}
	acExpr := `''`
	hasACExpr := `0`
	if hasAC {
		acExpr = `COALESCE(CAST(k.access_control AS TEXT), '')`
		hasACExpr = `CASE WHEN k.access_control IS NULL THEN 0 ELSE 1 END`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(k.id AS TEXT), '') AS source_id,
       %s AS source_user_id,
       %s AS user_email,
       COALESCE(CAST(k.name AS TEXT), '') AS name,
       %s AS description,
       %s AS data_json,
       %s AS meta_json,
       %s AS access_control_json,
       %s AS has_access_control
FROM "knowledge" AS k%s
ORDER BY k.id ASC`, userIDExpr, userEmailExpr, descExpr, dataExpr, metaExpr, acExpr, hasACExpr, userJoin)

	rows := make([]knowledgeDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}

	filesByKnowledgeID := make(map[string][]string)
	if migrator.HasTable("knowledge_file") &&
		migrator.HasColumn("knowledge_file", "knowledge_id") &&
		migrator.HasColumn("knowledge_file", "file_id") {
		links := make([]knowledgeFileLinkRow, 0)
		linkQuery := `SELECT COALESCE(CAST(kf.knowledge_id AS TEXT), '') AS knowledge_id,
       COALESCE(CAST(kf.file_id AS TEXT), '') AS file_id
FROM "knowledge_file" AS kf
ORDER BY kf.knowledge_id ASC, kf.file_id ASC`
		if err := db.WithContext(ctx).Raw(linkQuery).Scan(&links).Error; err != nil {
			return nil, err
		}
		for _, link := range links {
			kid := strings.TrimSpace(link.KnowledgeID)
			fid := strings.TrimSpace(link.FileID)
			if kid != "" && fid != "" {
				filesByKnowledgeID[kid] = append(filesByKnowledgeID[kid], fid)
			}
		}
	}

	results := make([]repository.OpenWebUIKnowledgeRow, 0, len(rows))
	for _, row := range rows {
		sourceID := strings.TrimSpace(row.SourceID)
		fileIDs := mergeOpenWebUIGroupMemberIDs(filesByKnowledgeID[sourceID], extractKnowledgeDataFileIDs(row.DataJSON))
		grant := grants[sourceID]
		results = append(results, repository.OpenWebUIKnowledgeRow{
			SourceID:            sourceID,
			SourceUserID:        strings.TrimSpace(row.SourceUserID),
			UserEmail:           strings.TrimSpace(row.UserEmail),
			Name:                strings.TrimSpace(row.Name),
			Description:         strings.TrimSpace(row.Description),
			DataJSON:            row.DataJSON,
			MetaJSON:            row.MetaJSON,
			FileIDs:             fileIDs,
			AccessControlJSON:   row.AccessControlJSON,
			HasAccessControl:    row.HasAccessControl != 0,
			HasAccessControlCol: hasAC,
			HasAccessGrantTable: hasAccessGrant,
			HasAccessGrantRows:  grant.HasRows,
			PublicAccessGrant:   grant.IsPublic,
		})
	}
	return results, nil
}

func loadOpenWebUIRedemptionCodesFromDB(
	ctx context.Context,
	db *gorm.DB,
	migrator gorm.Migrator,
) ([]repository.OpenWebUIRedemptionCodeRow, error) {
	if !migrator.HasColumn("redemption_code", "code") {
		return nil, nil
	}
	hasCreditValue := migrator.HasColumn("redemption_code", "credit_value")
	hasAmount := migrator.HasColumn("redemption_code", "amount")
	hasCredit := migrator.HasColumn("redemption_code", "credit")
	hasIsRedeemed := migrator.HasColumn("redemption_code", "is_redeemed")
	hasUsed := migrator.HasColumn("redemption_code", "used")
	hasRedeemedBy := migrator.HasColumn("redemption_code", "redeemed_by")
	hasReceivedAt := migrator.HasColumn("redemption_code", "received_at")
	hasExpiresAt := migrator.HasColumn("redemption_code", "expires_at")
	hasExpiredAt := migrator.HasColumn("redemption_code", "expired_at")
	hasCreatedAt := migrator.HasColumn("redemption_code", "created_at")
	hasPurpose := migrator.HasColumn("redemption_code", "purpose")
	hasDescription := migrator.HasColumn("redemption_code", "description")

	creditExpr := `0`
	switch {
	case hasCreditValue:
		creditExpr = `COALESCE(rc.credit_value, 0)`
	case hasAmount:
		creditExpr = `COALESCE(rc.amount, 0)`
	case hasCredit:
		creditExpr = `COALESCE(rc.credit, 0)`
	}
	redeemedExpr := `FALSE`
	switch {
	case hasIsRedeemed:
		redeemedExpr = `CASE WHEN rc.is_redeemed IS NOT NULL AND CAST(rc.is_redeemed AS TEXT) IN ('1', 'true', 'TRUE', 't', 'T') THEN TRUE ELSE FALSE END`
	case hasUsed:
		redeemedExpr = `CASE WHEN rc.used IS NOT NULL AND CAST(rc.used AS TEXT) IN ('1', 'true', 'TRUE', 't', 'T') THEN TRUE ELSE FALSE END`
	case hasReceivedAt:
		redeemedExpr = `CASE WHEN rc.received_at IS NOT NULL AND CAST(rc.received_at AS TEXT) NOT IN ('', '0') THEN TRUE ELSE FALSE END`
	case hasRedeemedBy:
		redeemedExpr = `CASE WHEN rc.redeemed_by IS NOT NULL AND TRIM(CAST(rc.redeemed_by AS TEXT)) <> '' THEN TRUE ELSE FALSE END`
	}
	expiresExpr := `''`
	switch {
	case hasExpiresAt:
		expiresExpr = `COALESCE(CAST(rc.expires_at AS TEXT), '')`
	case hasExpiredAt:
		expiresExpr = `COALESCE(CAST(rc.expired_at AS TEXT), '')`
	}
	createdExpr := `''`
	if hasCreatedAt {
		createdExpr = `COALESCE(CAST(rc.created_at AS TEXT), '')`
	}
	descExpr := `''`
	switch {
	case hasDescription:
		descExpr = `COALESCE(CAST(rc.description AS TEXT), '')`
	case hasPurpose:
		descExpr = `COALESCE(CAST(rc.purpose AS TEXT), '')`
	}

	query := fmt.Sprintf(`SELECT COALESCE(CAST(rc.code AS TEXT), '') AS code,
       %s AS credit_value,
       %s AS is_redeemed,
       %s AS expires_at_raw,
       %s AS created_at_raw,
       %s AS description
FROM "redemption_code" AS rc
ORDER BY rc.code ASC`, creditExpr, redeemedExpr, expiresExpr, createdExpr, descExpr)

	rows := make([]redemptionCodeDBRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIRedemptionCodeRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIRedemptionCodeRow{
			Code:         strings.TrimSpace(row.Code),
			CreditValue:  row.CreditValue,
			IsRedeemed:   row.IsRedeemed,
			ExpiresAtRaw: strings.TrimSpace(row.ExpiresAtRaw),
			CreatedAtRaw: strings.TrimSpace(row.CreatedAtRaw),
			Description:  strings.TrimSpace(row.Description),
		})
	}
	return results, nil
}

func extractMetaDescription(raw string) string {
	unwrapped, ok := unwrapJSONPayload(raw)
	if !ok {
		return ""
	}
	var payload struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(unwrapped, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Description)
}

func extractKnowledgeDataFileIDs(raw string) []string {
	unwrapped, ok := unwrapJSONPayload(raw)
	if !ok {
		return nil
	}
	var payload struct {
		FileIDs []string `json:"file_ids"`
	}
	if err := json.Unmarshal(unwrapped, &payload); err != nil {
		return nil
	}
	return payload.FileIDs
}

func parseOpenWebUIMCPServers(cfgMap map[string]any) []repository.OpenWebUIMCPServerRow {
	var rawConns any
	if v, ok := lookupNestedConfigValue(cfgMap, "tool_server", "connections"); ok {
		rawConns = v
	} else if v, ok := lookupNestedConfigValue(cfgMap, "TOOL_SERVER_CONNECTIONS"); ok {
		rawConns = v
	}
	if rawConns == nil {
		return nil
	}
	encoded, err := json.Marshal(rawConns)
	if err != nil {
		return nil
	}
	var items []struct {
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Type     string          `json:"type"`
		URL      string          `json:"url"`
		AuthType string          `json:"auth_type"`
		Key      string          `json:"key"`
		Headers  json.RawMessage `json:"headers"`
		Config   struct {
			Enable *bool  `json:"enable"`
			Name   string `json:"name"`
		} `json:"config"`
		Info struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"info"`
	}
	if err := json.Unmarshal(encoded, &items); err != nil {
		return nil
	}
	results := make([]repository.OpenWebUIMCPServerRow, 0, len(items))
	for _, item := range items {
		enabled := item.Config.Enable == nil || *item.Config.Enable
		sourceID := strings.TrimSpace(item.Info.ID)
		if sourceID == "" {
			sourceID = strings.TrimSpace(item.ID)
		}
		name := strings.TrimSpace(item.Info.Name)
		if name == "" {
			name = strings.TrimSpace(item.Config.Name)
		}
		if name == "" {
			name = strings.TrimSpace(item.Name)
		}
		results = append(results, repository.OpenWebUIMCPServerRow{
			SourceID:    sourceID,
			Name:        name,
			URL:         strings.TrimSpace(item.URL),
			Type:        strings.ToLower(strings.TrimSpace(item.Type)),
			AuthType:    strings.ToLower(strings.TrimSpace(item.AuthType)),
			Key:         strings.TrimSpace(item.Key),
			Headers:     parseOpenWebUIHeaders(item.Headers),
			Enabled:     enabled,
			Description: strings.TrimSpace(item.Info.Description),
		})
	}
	return results
}

func parseOpenWebUIBanners(cfgMap map[string]any) []repository.OpenWebUIBannerRow {
	var rawBanners any
	if v, ok := lookupNestedConfigValue(cfgMap, "ui", "banners"); ok {
		rawBanners = v
	} else if v, ok := lookupNestedConfigValue(cfgMap, "WEBUI_BANNERS"); ok {
		rawBanners = v
	}
	if rawBanners == nil {
		return nil
	}
	encoded, err := json.Marshal(rawBanners)
	if err != nil {
		return nil
	}
	var items []struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		Title       string `json:"title"`
		Content     string `json:"content"`
		Dismissible *bool  `json:"dismissible"`
		Timestamp   any    `json:"timestamp"`
	}
	if err := json.Unmarshal(encoded, &items); err != nil {
		return nil
	}
	results := make([]repository.OpenWebUIBannerRow, 0, len(items))
	for _, item := range items {
		dismissible := item.Dismissible == nil || *item.Dismissible
		tsRaw := ""
		if item.Timestamp != nil {
			tsRaw = strings.TrimSpace(fmt.Sprint(item.Timestamp))
		}
		results = append(results, repository.OpenWebUIBannerRow{
			SourceID:     strings.TrimSpace(item.ID),
			Type:         strings.ToLower(strings.TrimSpace(item.Type)),
			Title:        strings.TrimSpace(item.Title),
			Content:      strings.TrimSpace(item.Content),
			Dismissible:  dismissible,
			TimestampRaw: tsRaw,
		})
	}
	return results
}

func parseOpenWebUISystemSettings(cfgMap map[string]any) repository.OpenWebUISystemSettings {
	var out repository.OpenWebUISystemSettings

	if v, ok := lookupNestedConfigValue(cfgMap, "ui", "enable_signup"); ok {
		if b, valid := toBoolPtr(v); valid {
			out.EnableSignup = b
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "direct", "enable"); ok {
		if b, valid := toBoolPtr(v); valid {
			out.EnableDirectConnections = b
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "ui", "default_models"); ok {
		out.DefaultModels = toStringSlice(v, ",")
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "task", "model", "external"); ok {
		if s := strings.TrimSpace(toScalarString(v)); s != "" {
			out.TaskModel = s
		}
	}
	if out.TaskModel == "" {
		if v, ok := lookupNestedConfigValue(cfgMap, "task", "model", "default"); ok {
			out.TaskModel = strings.TrimSpace(toScalarString(v))
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "task", "title", "prompt_template"); ok {
		out.TitleGenPrompt = strings.TrimSpace(toScalarString(v))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "task", "tags", "prompt_template"); ok {
		out.TagsGenPrompt = strings.TrimSpace(toScalarString(v))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "embedding_engine"); ok {
		out.EmbeddingEngine = strings.ToLower(strings.TrimSpace(toScalarString(v)))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "openai_api_base_url"); ok {
		out.EmbeddingOpenAIBaseURL = strings.TrimSpace(toScalarString(v))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "openai_api_key"); ok {
		out.EmbeddingOpenAIAPIKey = strings.TrimSpace(toScalarString(v))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "embedding_model"); ok {
		out.EmbeddingModel = strings.TrimSpace(toScalarString(v))
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "chunk_size"); ok {
		if n, valid := toIntPtr(v); valid {
			out.RAGChunkSize = n
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "chunk_overlap"); ok {
		if n, valid := toIntPtr(v); valid {
			out.RAGChunkOverlap = n
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "top_k"); ok {
		if n, valid := toIntPtr(v); valid {
			out.RAGTopK = n
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "enable_hybrid_search"); ok {
		if b, valid := toBoolPtr(v); valid {
			out.RAGHybridSearch = b
		}
	}
	if v, ok := lookupNestedConfigValue(cfgMap, "rag", "relevance_threshold"); ok {
		if f, valid := toFloatPtr(v); valid {
			out.RAGRelevanceThreshold = f
		}
	}
	return out
}

func toBoolPtr(v any) (*bool, bool) {
	switch typed := v.(type) {
	case bool:
		val := typed
		return &val, true
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(typed))
		if err == nil {
			return &parsed, true
		}
	}
	return nil, false
}

func toIntPtr(v any) (*int, bool) {
	switch typed := v.(type) {
	case float64:
		val := int(typed)
		return &val, true
	case int:
		val := typed
		return &val, true
	case int64:
		val := int(typed)
		return &val, true
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			val := int(n)
			return &val, true
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return &n, true
		}
	}
	return nil, false
}

func toFloatPtr(v any) (*float64, bool) {
	switch typed := v.(type) {
	case float64:
		val := typed
		return &val, true
	case int:
		val := float64(typed)
		return &val, true
	case json.Number:
		if f, err := typed.Float64(); err == nil {
			return &f, true
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil {
			return &f, true
		}
	}
	return nil, false
}

func toScalarString(v any) string {
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

func toStringSlice(v any, sep string) []string {
	switch typed := v.(type) {
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s := strings.TrimSpace(toScalarString(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return nil
		}
		parts := strings.Split(trimmed, sep)
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
