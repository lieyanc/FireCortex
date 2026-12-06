package openwebui

import (
	"context"
	"encoding/json"
	"strings"

	"gorm.io/gorm"
)

type configKeyValueRow struct {
	Key   string `gorm:"column:key"`
	Value string `gorm:"column:value"`
}

// loadOpenWebUIConfigMap 兼容读取 OpenWebUI 两种 config 表结构：
//  1. 旧版单行 JSON blob：config(id, data)
//  2. 新版（v0.10.0+）逐键行表：config(key, value)（点分路径自动展开为嵌套 map）
func loadOpenWebUIConfigMap(ctx context.Context, db *gorm.DB) (map[string]any, bool, error) {
	migrator := db.Migrator()
	if !migrator.HasTable("config") {
		return nil, false, nil
	}

	hasData := migrator.HasColumn("config", "data")
	hasKey := migrator.HasColumn("config", "key")
	hasValue := migrator.HasColumn("config", "value")
	if !hasData && !(hasKey && hasValue) {
		return nil, false, nil
	}

	if hasData {
		query := buildConfigImportQuery(migrator.HasColumn("config", "id"))
		rows := make([]configRow, 0, 1)
		if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
			return nil, true, err
		}
		if len(rows) > 0 {
			if parsed := decodeConfigDataBlob(rows[0].Data); len(parsed) > 0 {
				return parsed, true, nil
			}
		}
		if !(hasKey && hasValue) {
			return nil, true, nil
		}
	}

	kvRows := make([]configKeyValueRow, 0)
	query := `SELECT COALESCE(CAST(c."key" AS TEXT), '') AS "key",
       COALESCE(CAST(c."value" AS TEXT), '') AS "value"
FROM "config" AS c
ORDER BY c."key" ASC`
	if err := db.WithContext(ctx).Raw(query).Scan(&kvRows).Error; err != nil {
		return nil, true, err
	}
	if len(kvRows) == 0 {
		return nil, true, nil
	}
	root := make(map[string]any, len(kvRows))
	for _, row := range kvRows {
		key := strings.TrimSpace(row.Key)
		if key == "" {
			continue
		}
		val := decodeConfigValue(row.Value)
		setNestedConfigValue(root, strings.Split(key, "."), val)
	}
	return root, true, nil
}

func decodeConfigDataBlob(raw string) map[string]any {
	unwrapped, ok := unwrapJSONPayload(raw)
	if !ok {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(unwrapped, &parsed); err != nil {
		return nil
	}
	return parsed
}

func decodeConfigValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		return parsed
	}
	return trimmed
}

func setNestedConfigValue(root map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	current := root
	for idx := 0; idx < len(path)-1; idx++ {
		segment := strings.TrimSpace(path[idx])
		if segment == "" {
			return
		}
		next, ok := current[segment].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[segment] = next
		}
		current = next
	}
	leaf := strings.TrimSpace(path[len(path)-1])
	if leaf == "" {
		return
	}
	current[leaf] = value
}

func lookupNestedConfigValue(root map[string]any, path ...string) (any, bool) {
	if len(root) == 0 || len(path) == 0 {
		return nil, false
	}
	var current any = root
	for _, segment := range path {
		m, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[segment]
		if !exists {
			// 兼容大小写不同的键名（如 OPENAI_API_BASE_URLS 与 openai_api_base_urls）。
			found := false
			for k, v := range m {
				if strings.EqualFold(k, segment) {
					next = v
					found = true
					break
				}
			}
			if !found {
				return nil, false
			}
		}
		current = next
	}
	return current, true
}

func hasOpenWebUIConfigTable(migrator gorm.Migrator) bool {
	if !migrator.HasTable("config") {
		return false
	}
	return migrator.HasColumn("config", "data") ||
		(migrator.HasColumn("config", "key") && migrator.HasColumn("config", "value"))
}
