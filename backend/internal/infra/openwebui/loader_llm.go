package openwebui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"gorm.io/gorm"
)

type configRow struct {
	Data string `gorm:"column:data"`
}

type modelRow struct {
	ID                string `gorm:"column:id"`
	BaseModelID       string `gorm:"column:base_model_id"`
	Name              string `gorm:"column:name"`
	IsActive          bool   `gorm:"column:is_active"`
	MetaJSON          string `gorm:"column:meta_json"`
	ParamsJSON        string `gorm:"column:params_json"`
	AccessControlJSON string `gorm:"column:access_control_json"`
	HasAccessControl  int    `gorm:"column:has_access_control"`
}

type modelAccessGrantRow struct {
	ResourceID    string `gorm:"column:resource_id"`
	PrincipalType string `gorm:"column:principal_type"`
	PrincipalID   string `gorm:"column:principal_id"`
	Permission    string `gorm:"column:permission"`
}

type modelQueryOptions struct {
	HasBaseModelID   bool
	HasName          bool
	HasIsActive      bool
	HasMeta          bool
	HasParams        bool
	HasAccessControl bool
}

type openWebUIConfigData struct {
	OpenAI *openWebUIOpenAIConfig `json:"openai"`
	Ollama *openWebUIOllamaConfig `json:"ollama"`
}

type openWebUIOpenAIConfig struct {
	Enable      *bool                       `json:"enable"`
	APIBaseURLs json.RawMessage             `json:"api_base_urls"`
	APIKeys     json.RawMessage             `json:"api_keys"`
	APIConfigs  map[string]openWebUIAPIConf `json:"api_configs"`
}

type openWebUIOllamaConfig struct {
	Enable      *bool                       `json:"enable"`
	BaseURLs    json.RawMessage             `json:"base_urls"`
	APIBaseURLs json.RawMessage             `json:"api_base_urls"`
	APIConfigs  map[string]openWebUIAPIConf `json:"api_configs"`
}

type openWebUIAPIConf struct {
	Enable         *bool           `json:"enable"`
	PrefixID       string          `json:"prefix_id"`
	ModelIDs       json.RawMessage `json:"model_ids"`
	Tags           json.RawMessage `json:"tags"`
	AuthType       string          `json:"auth_type"`
	ConnectionType string          `json:"connection_type"`
	Headers        json.RawMessage `json:"headers"`
	Azure          bool            `json:"azure"`
	Key            string          `json:"key"`
	APIKey         string          `json:"api_key"`
}

// LoadOpenWebUILLM 从外部 OpenWebUI 数据库读取上游连接（config 表）、模型（model 表）、权限授权（access_grant 表）与分组元数据（group 表）。
func (RowLoader) LoadOpenWebUILLM(ctx context.Context, dsn string) (*repository.OpenWebUILLMData, error) {
	db, err := openDB(dsn)
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()

	migrator := db.Migrator()
	hasConfig := hasOpenWebUIConfigTable(migrator)
	hasModel := migrator.HasTable("model") && migrator.HasColumn("model", "id")
	if !hasConfig && !hasModel {
		return nil, fmt.Errorf("%w: openwebui config and model tables not found", repository.ErrInvalidInput)
	}

	data := &repository.OpenWebUILLMData{
		HasConfigTable: hasConfig,
		HasModelTable:  hasModel,
	}

	if hasConfig {
		upstreams, configErr := loadOpenWebUIUpstreamsFromDB(ctx, db)
		if configErr != nil {
			return nil, configErr
		}
		data.Upstreams = upstreams
	}

	if hasModel {
		opts := inspectModelQueryOptions(migrator)
		data.HasAccessControlCol = opts.HasAccessControl
		models, modelErr := loadOpenWebUIModelsFromDB(ctx, db, opts)
		if modelErr != nil {
			return nil, modelErr
		}

		hasAccessGrant := migrator.HasTable("access_grant") &&
			migrator.HasColumn("access_grant", "resource_type") &&
			migrator.HasColumn("access_grant", "resource_id") &&
			migrator.HasColumn("access_grant", "principal_type") &&
			migrator.HasColumn("access_grant", "principal_id")
		data.HasAccessGrantTable = hasAccessGrant
		if hasAccessGrant && len(models) > 0 {
			if grantErr := attachOpenWebUIModelAccessGrants(ctx, db, migrator.HasColumn("access_grant", "permission"), models); grantErr != nil {
				return nil, grantErr
			}
		}
		data.Models = models
	}

	groups, groupErr := loadOpenWebUIGroupsFromDB(ctx, db)
	if groupErr != nil {
		return nil, groupErr
	}
	data.Groups = groups

	return data, nil
}

func loadOpenWebUIUpstreamsFromDB(ctx context.Context, db *gorm.DB) ([]repository.OpenWebUIUpstreamRow, error) {
	cfgMap, ok, err := loadOpenWebUIConfigMap(ctx, db)
	if err != nil {
		return nil, err
	}
	if !ok || len(cfgMap) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(cfgMap)
	if err != nil {
		return nil, nil
	}
	return parseOpenWebUIConfigUpstreams(string(encoded)), nil
}

func buildConfigImportQuery(hasID bool) string {
	if hasID {
		return `SELECT COALESCE(CAST(c.data AS TEXT), '') AS data FROM "config" AS c ORDER BY c.id DESC LIMIT 1`
	}
	return `SELECT COALESCE(CAST(c.data AS TEXT), '') AS data FROM "config" AS c LIMIT 1`
}

func parseOpenWebUIConfigUpstreams(raw string) []repository.OpenWebUIUpstreamRow {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return nil
	}
	unwrapped, ok := unwrapJSONPayload(trimmed)
	if !ok {
		return nil
	}

	var cfg openWebUIConfigData
	if err := json.Unmarshal(unwrapped, &cfg); err != nil {
		return nil
	}

	results := make([]repository.OpenWebUIUpstreamRow, 0, 8)
	if cfg.OpenAI != nil {
		openaiEnabled := cfg.OpenAI.Enable == nil || *cfg.OpenAI.Enable
		urls := parseStringListOrDelimited(cfg.OpenAI.APIBaseURLs, ";")
		keys := parseStringListOrDelimited(cfg.OpenAI.APIKeys, ";")
		for idx, rawURL := range urls {
			baseURL := strings.TrimSpace(rawURL)
			if baseURL == "" {
				continue
			}
			conf := lookupOpenWebUIAPIConfig(cfg.OpenAI.APIConfigs, idx, baseURL)
			apiKey := ""
			if idx < len(keys) {
				apiKey = strings.TrimSpace(keys[idx])
			}
			if apiKey == "" {
				apiKey = strings.TrimSpace(conf.Key)
			}
			if apiKey == "" {
				apiKey = strings.TrimSpace(conf.APIKey)
			}
			enabled := openaiEnabled && (conf.Enable == nil || *conf.Enable)
			results = append(results, repository.OpenWebUIUpstreamRow{
				Provider:       "openai",
				Index:          idx,
				BaseURL:        baseURL,
				APIKey:         apiKey,
				Enabled:        enabled,
				PrefixID:       strings.TrimSpace(conf.PrefixID),
				ModelIDs:       parseUniqueStringList(conf.ModelIDs),
				Tags:           parseOpenWebUIConnectionTags(conf.Tags),
				AuthType:       strings.ToLower(strings.TrimSpace(conf.AuthType)),
				ConnectionType: strings.ToLower(strings.TrimSpace(conf.ConnectionType)),
				Headers:        parseOpenWebUIHeaders(conf.Headers),
				IsAzure:        conf.Azure,
			})
		}
	}

	if cfg.Ollama != nil {
		ollamaEnabled := cfg.Ollama.Enable == nil || *cfg.Ollama.Enable
		urls := parseStringListOrDelimited(cfg.Ollama.BaseURLs, ";")
		if len(urls) == 0 {
			urls = parseStringListOrDelimited(cfg.Ollama.APIBaseURLs, ";")
		}
		for idx, rawURL := range urls {
			baseURL := strings.TrimSpace(rawURL)
			if baseURL == "" {
				continue
			}
			conf := lookupOpenWebUIAPIConfig(cfg.Ollama.APIConfigs, idx, baseURL)
			apiKey := strings.TrimSpace(conf.Key)
			if apiKey == "" {
				apiKey = strings.TrimSpace(conf.APIKey)
			}
			enabled := ollamaEnabled && (conf.Enable == nil || *conf.Enable)
			results = append(results, repository.OpenWebUIUpstreamRow{
				Provider:       "ollama",
				Index:          idx,
				BaseURL:        baseURL,
				APIKey:         apiKey,
				Enabled:        enabled,
				PrefixID:       strings.TrimSpace(conf.PrefixID),
				ModelIDs:       parseUniqueStringList(conf.ModelIDs),
				Tags:           parseOpenWebUIConnectionTags(conf.Tags),
				AuthType:       strings.ToLower(strings.TrimSpace(conf.AuthType)),
				ConnectionType: strings.ToLower(strings.TrimSpace(conf.ConnectionType)),
				Headers:        parseOpenWebUIHeaders(conf.Headers),
				IsAzure:        false,
			})
		}
	}

	return results
}

func lookupOpenWebUIAPIConfig(configs map[string]openWebUIAPIConf, idx int, baseURL string) openWebUIAPIConf {
	if len(configs) == 0 {
		return openWebUIAPIConf{}
	}
	if conf, ok := configs[strconv.Itoa(idx)]; ok {
		return conf
	}
	if conf, ok := configs[baseURL]; ok {
		return conf
	}
	trimmed := strings.TrimRight(baseURL, "/")
	if conf, ok := configs[trimmed]; ok {
		return conf
	}
	return openWebUIAPIConf{}
}

func unwrapJSONPayload(raw string) ([]byte, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return nil, false
	}
	var asString string
	if err := json.Unmarshal([]byte(trimmed), &asString); err == nil {
		nested := strings.TrimSpace(asString)
		if nested == "" || strings.EqualFold(nested, "null") {
			return nil, false
		}
		return []byte(nested), true
	}
	return []byte(trimmed), true
}

func parseStringListOrDelimited(raw json.RawMessage, sep string) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.EqualFold(trimmed, []byte("null")) {
		return nil
	}
	var list []string
	if err := json.Unmarshal(trimmed, &list); err == nil {
		return list
	}
	var single string
	if err := json.Unmarshal(trimmed, &single); err == nil {
		if strings.TrimSpace(single) == "" {
			return nil
		}
		if sep == "" {
			return []string{single}
		}
		return strings.Split(single, sep)
	}
	return nil
}

func parseUniqueStringList(raw json.RawMessage) []string {
	items := parseStringListOrDelimited(raw, "")
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		val := strings.TrimSpace(item)
		if val == "" {
			continue
		}
		if _, exists := seen[val]; exists {
			continue
		}
		seen[val] = struct{}{}
		out = append(out, val)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseOpenWebUIConnectionTags(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.EqualFold(trimmed, []byte("null")) {
		return nil
	}
	var items []any
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		var name string
		switch v := item.(type) {
		case string:
			name = strings.TrimSpace(v)
		case map[string]any:
			if rawName, ok := v["name"].(string); ok {
				name = strings.TrimSpace(rawName)
			}
		}
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseOpenWebUIHeaders(raw json.RawMessage) map[string]string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.EqualFold(trimmed, []byte("null")) {
		return nil
	}
	unwrapped, ok := unwrapJSONPayload(string(trimmed))
	if !ok {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(unwrapped, &parsed); err != nil || len(parsed) == 0 {
		return nil
	}
	keys := make([]string, 0, len(parsed))
	for key := range parsed {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make(map[string]string, len(parsed))
	for _, key := range keys {
		trimmedKey := strings.TrimSpace(key)
		if trimmedKey == "" {
			continue
		}
		val := parsed[key]
		if val == nil {
			continue
		}
		switch typed := val.(type) {
		case string:
			out[trimmedKey] = typed
		default:
			out[trimmedKey] = fmt.Sprint(typed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func inspectModelQueryOptions(migrator gorm.Migrator) modelQueryOptions {
	return modelQueryOptions{
		HasBaseModelID:   migrator.HasColumn("model", "base_model_id"),
		HasName:          migrator.HasColumn("model", "name"),
		HasIsActive:      migrator.HasColumn("model", "is_active"),
		HasMeta:          migrator.HasColumn("model", "meta"),
		HasParams:        migrator.HasColumn("model", "params"),
		HasAccessControl: migrator.HasColumn("model", "access_control"),
	}
}

func buildModelImportQuery(opts modelQueryOptions) string {
	baseModelExpr := `''`
	if opts.HasBaseModelID {
		baseModelExpr = `COALESCE(CAST(m.base_model_id AS TEXT), '')`
	}
	nameExpr := `''`
	if opts.HasName {
		nameExpr = `COALESCE(CAST(m.name AS TEXT), '')`
	}
	isActiveExpr := `TRUE`
	if opts.HasIsActive {
		isActiveExpr = `COALESCE(m.is_active, TRUE)`
	}
	metaExpr := `''`
	if opts.HasMeta {
		metaExpr = `COALESCE(CAST(m.meta AS TEXT), '')`
	}
	paramsExpr := `''`
	if opts.HasParams {
		paramsExpr = `COALESCE(CAST(m.params AS TEXT), '')`
	}
	accessControlExpr := `''`
	hasAccessControlExpr := `0`
	if opts.HasAccessControl {
		accessControlExpr = `COALESCE(CAST(m.access_control AS TEXT), '')`
		hasAccessControlExpr = `CASE WHEN m.access_control IS NULL THEN 0 ELSE 1 END`
	}

	return fmt.Sprintf(`SELECT COALESCE(CAST(m.id AS TEXT), '') AS id,
       %s AS base_model_id,
       %s AS name,
       %s AS is_active,
       %s AS meta_json,
       %s AS params_json,
       %s AS access_control_json,
       %s AS has_access_control
FROM "model" AS m
ORDER BY m.id ASC`,
		baseModelExpr,
		nameExpr,
		isActiveExpr,
		metaExpr,
		paramsExpr,
		accessControlExpr,
		hasAccessControlExpr,
	)
}

func loadOpenWebUIModelsFromDB(ctx context.Context, db *gorm.DB, opts modelQueryOptions) ([]repository.OpenWebUIModelRow, error) {
	query := buildModelImportQuery(opts)
	rows := make([]modelRow, 0)
	if err := db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}
	results := make([]repository.OpenWebUIModelRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIModelRow{
			ID:                strings.TrimSpace(row.ID),
			BaseModelID:       strings.TrimSpace(row.BaseModelID),
			Name:              strings.TrimSpace(row.Name),
			IsActive:          row.IsActive,
			MetaJSON:          row.MetaJSON,
			ParamsJSON:        row.ParamsJSON,
			AccessControlJSON: row.AccessControlJSON,
			HasAccessControl:  row.HasAccessControl != 0,
		})
	}
	return results, nil
}

func buildModelAccessGrantQuery(hasPermission bool) string {
	permissionExpr := `'read'`
	if hasPermission {
		permissionExpr = `COALESCE(CAST(ag.permission AS TEXT), '')`
	}
	return fmt.Sprintf(`SELECT COALESCE(CAST(ag.resource_id AS TEXT), '') AS resource_id,
       COALESCE(CAST(ag.principal_type AS TEXT), '') AS principal_type,
       COALESCE(CAST(ag.principal_id AS TEXT), '') AS principal_id,
       %s AS permission
FROM "access_grant" AS ag
WHERE LOWER(CAST(ag.resource_type AS TEXT)) = 'model'
ORDER BY ag.resource_id ASC, ag.principal_type ASC, ag.principal_id ASC`, permissionExpr)
}

func attachOpenWebUIModelAccessGrants(ctx context.Context, db *gorm.DB, hasPermission bool, models []repository.OpenWebUIModelRow) error {
	grants := make([]modelAccessGrantRow, 0)
	if err := db.WithContext(ctx).Raw(buildModelAccessGrantQuery(hasPermission)).Scan(&grants).Error; err != nil {
		return err
	}
	if len(grants) == 0 {
		return nil
	}

	indexByModelID := make(map[string]int, len(models))
	for idx, item := range models {
		if item.ID != "" {
			indexByModelID[item.ID] = idx
		}
	}

	groupSeenByModel := make(map[int]map[string]struct{})
	for _, grant := range grants {
		modelID := strings.TrimSpace(grant.ResourceID)
		idx, ok := indexByModelID[modelID]
		if !ok {
			continue
		}
		models[idx].HasAccessGrantRows = true

		principalType := strings.ToLower(strings.TrimSpace(grant.PrincipalType))
		principalID := strings.TrimSpace(grant.PrincipalID)
		if principalID == "" {
			continue
		}
		if principalID == "*" && (principalType == "user" || principalType == "") {
			models[idx].PublicAccessGrant = true
			continue
		}
		if principalType == "group" {
			seen := groupSeenByModel[idx]
			if seen == nil {
				seen = make(map[string]struct{})
				groupSeenByModel[idx] = seen
			}
			if _, exists := seen[principalID]; exists {
				continue
			}
			seen[principalID] = struct{}{}
			models[idx].GrantedGroupIDs = append(models[idx].GrantedGroupIDs, principalID)
		}
	}
	return nil
}
