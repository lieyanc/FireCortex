package openwebui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"gorm.io/gorm"
)

type groupRow struct {
	SourceGroupID string `gorm:"column:source_group_id"`
	Name          string `gorm:"column:name"`
	Description   string `gorm:"column:description"`
	UserIDsJSON   string `gorm:"column:user_ids_json"`
}

type groupMemberRow struct {
	GroupID string `gorm:"column:group_id"`
	UserID  string `gorm:"column:user_id"`
}

type groupQueryOptions struct {
	HasID          bool
	HasDescription bool
	HasUserIDs     bool
	HasGroupMember bool
}

// LoadOpenWebUIGroups 从外部 OpenWebUI 数据库读取用户分组及其成员源用户 ID。
// 同时兼容新版 group_member 关联表与旧版 group.user_ids JSON 数组列；若源库不含 group 表则返回空切片。
func (RowLoader) LoadOpenWebUIGroups(ctx context.Context, dsn string) ([]repository.OpenWebUIGroupRow, error) {
	db, err := openDB(dsn)
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()

	return loadOpenWebUIGroupsFromDB(ctx, db)
}

func loadOpenWebUIGroupsFromDB(ctx context.Context, db *gorm.DB) ([]repository.OpenWebUIGroupRow, error) {
	migrator := db.Migrator()
	if !migrator.HasTable("group") || !migrator.HasColumn("group", "name") {
		return []repository.OpenWebUIGroupRow{}, nil
	}

	opts := inspectGroupQueryOptions(migrator)
	query := buildGroupImportQuery(opts)

	rows := make([]groupRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []repository.OpenWebUIGroupRow{}, nil
	}

	membersByGroupID := make(map[string][]string)
	if opts.HasGroupMember {
		memberRows := make([]groupMemberRow, 0)
		if err := db.WithContext(ctx).Raw(groupMemberImportQuery()).Scan(&memberRows).Error; err != nil {
			return nil, err
		}
		for _, member := range memberRows {
			groupID := strings.TrimSpace(member.GroupID)
			userID := strings.TrimSpace(member.UserID)
			if groupID == "" || userID == "" {
				continue
			}
			membersByGroupID[groupID] = append(membersByGroupID[groupID], userID)
		}
	}

	results := make([]repository.OpenWebUIGroupRow, 0, len(rows))
	for _, row := range rows {
		groupID := strings.TrimSpace(row.SourceGroupID)
		memberIDs := mergeOpenWebUIGroupMemberIDs(membersByGroupID[groupID], parseOpenWebUIGroupUserIDs(row.UserIDsJSON))
		results = append(results, repository.OpenWebUIGroupRow{
			SourceGroupID: groupID,
			Name:          row.Name,
			Description:   row.Description,
			MemberUserIDs: memberIDs,
		})
	}
	return results, nil
}

func inspectGroupQueryOptions(migrator gorm.Migrator) groupQueryOptions {
	return groupQueryOptions{
		HasID:          migrator.HasColumn("group", "id"),
		HasDescription: migrator.HasColumn("group", "description"),
		HasUserIDs:     migrator.HasColumn("group", "user_ids"),
		HasGroupMember: migrator.HasTable("group_member") &&
			migrator.HasColumn("group_member", "group_id") &&
			migrator.HasColumn("group_member", "user_id"),
	}
}

func buildGroupImportQuery(opts groupQueryOptions) string {
	idExpr := `''`
	orderExpr := `g.name ASC`
	if opts.HasID {
		idExpr = `COALESCE(CAST(g.id AS TEXT), '')`
		orderExpr = `g.id ASC`
	}
	descriptionExpr := `''`
	if opts.HasDescription {
		descriptionExpr = `COALESCE(CAST(g.description AS TEXT), '')`
	}
	userIDsExpr := `''`
	if opts.HasUserIDs {
		userIDsExpr = `COALESCE(CAST(g.user_ids AS TEXT), '')`
	}

	return fmt.Sprintf(`SELECT %s AS source_group_id,
       COALESCE(CAST(g.name AS TEXT), '') AS name,
       %s AS description,
       %s AS user_ids_json
FROM "group" AS g
ORDER BY %s`, idExpr, descriptionExpr, userIDsExpr, orderExpr)
}

func groupMemberImportQuery() string {
	return `SELECT COALESCE(CAST(gm.group_id AS TEXT), '') AS group_id,
       COALESCE(CAST(gm.user_id AS TEXT), '') AS user_id
FROM "group_member" AS gm
ORDER BY gm.group_id ASC, gm.user_id ASC`
}

func parseOpenWebUIGroupUserIDs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return nil
	}

	decoder := json.NewDecoder(bytes.NewBufferString(trimmed))
	decoder.UseNumber()

	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil
	}
	if nested, ok := decoded.(string); ok {
		nested = strings.TrimSpace(nested)
		if nested == "" || strings.EqualFold(nested, "null") {
			return nil
		}
		nestedDecoder := json.NewDecoder(bytes.NewBufferString(nested))
		nestedDecoder.UseNumber()
		if err := nestedDecoder.Decode(&decoded); err != nil {
			return nil
		}
	}

	items, ok := decoded.([]any)
	if !ok || len(items) == 0 {
		return nil
	}

	result := make([]string, 0, len(items))
	for _, item := range items {
		switch value := item.(type) {
		case string:
			if id := strings.TrimSpace(value); id != "" {
				result = append(result, id)
			}
		case json.Number:
			if id := strings.TrimSpace(value.String()); id != "" {
				result = append(result, id)
			}
		}
	}
	return result
}

func mergeOpenWebUIGroupMemberIDs(primary []string, legacy []string) []string {
	if len(primary) == 0 && len(legacy) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(primary)+len(legacy))
	result := make([]string, 0, len(primary)+len(legacy))
	appendUnique := func(ids []string) {
		for _, raw := range ids {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			result = append(result, id)
		}
	}
	appendUnique(primary)
	appendUnique(legacy)
	if len(result) == 0 {
		return nil
	}
	return result
}
