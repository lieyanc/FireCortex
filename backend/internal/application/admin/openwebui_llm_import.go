package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	auditapp "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	appchannel "github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	domainpersonalprovider "github.com/lieyanc/FireCortex/backend/internal/domain/personalprovider"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/security"
)

const (
	openWebUILLMImportSource              = "openwebui"
	openWebUILLMDedupeField               = "base_url_and_model_name"
	openWebUILLMDedupeRule                = "Upstreams are matched by normalized base URL, platform models by model name, and routes by (upstream, platform model, upstream model) without overwriting existing records; model access permissions are merged into matching permission groups."
	openWebUILLMAuditAction               = "admin_import_openwebui_llm"
	openWebUILLMAuditResource             = "llm"
	openWebUILLMMaxUpstreamNameLength     = 128
	openWebUILLMMaxBaseURLLength          = 512
	openWebUILLMMaxModelNameLength        = 128
	openWebUILLMMaxDescriptionLength      = 10000
	openWebUILLMMaxSystemPromptRunes      = 20000
	openWebUILLMMaxIconURLLength          = 2048
	openWebUILLMMaxDisplayGroupNameLength = 64
	openWebUILLMMaxBaseModelChainHops     = 8
	openWebUILLMRemoteFetchTimeout        = 10 * time.Second
	openWebUILLMRemoteFetchWorkers        = 4
	openWebUILLMMissingKeyPlaceholder     = "replace-with-api-key"
	openWebUILLMOllamaKeyPlaceholder      = "ollama"
	openWebUILLMNoKeyPlaceholder          = "no-key"
	openWebUILLMListPageSize              = 500
)

type openWebUILLMLoader interface {
	LoadOpenWebUILLM(ctx context.Context, dsn string) (*repository.OpenWebUILLMData, error)
}

type openWebUILLMChannelService interface {
	ListUpstreams(ctx context.Context, page int, pageSize int, input appchannel.ListUpstreamsInput) ([]appchannel.UpstreamView, int64, error)
	CreateUpstream(ctx context.Context, input appchannel.CreateUpstreamInput) (*appchannel.UpstreamView, error)
	ListModels(ctx context.Context, page int, pageSize int, input appchannel.ListModelsInput) ([]appchannel.ModelView, int64, error)
	CreateModel(ctx context.Context, input appchannel.CreateModelInput) (*appchannel.ModelView, error)
	ListUpstreamModels(ctx context.Context, upstreamID uint, page int, pageSize int, input appchannel.ListUpstreamModelsInput) ([]appchannel.UpstreamModelView, int64, error)
	UpsertUpstreamModel(ctx context.Context, upstreamID uint, input appchannel.UpsertUpstreamModelInput) (*appchannel.UpstreamModelView, error)
	ListRemoteModels(ctx context.Context, upstreamID uint) (*appchannel.UpstreamRemoteModelsData, error)
	DiscoverRemoteModelIDs(ctx context.Context, compatible string, baseURL string, apiKey string, headersJSON string) ([]string, error)
}

type openWebUILLMIconUploader interface {
	UploadModelIconAsset(ctx context.Context, actorUserID uint, reader io.Reader) (*appchannel.ModelIconAssetUpload, error)
}

type openWebUILLMDisplayGroupManager interface {
	ListModelDisplayGroups(ctx context.Context, page int, pageSize int, query string) ([]appchannel.ModelDisplayGroupView, int64, error)
	CreateModelDisplayGroup(ctx context.Context, input appchannel.CreateModelDisplayGroupInput) (*appchannel.ModelDisplayGroupView, error)
}

type openWebUIUpstreamCandidate struct {
	provider        string
	name            string
	baseURL         string
	canonicalURL    string
	compatible      string
	status          string
	apiKeys         []openWebUIAPIKeyEntry
	headers         map[string]string
	headersJSON     string
	prefixID        string
	modelIDs        []string
	modelIDSet      map[string]struct{}
	missingAPIKey   bool
	matchByName     bool
	matchedUpstream *appchannel.UpstreamView
	resolvedID      uint
	remoteModelIDs  []string
	remoteSynced    bool
}

type openWebUIAPIKeyEntry struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Note   string `json:"note"`
}

type openWebUIAPIKeysConfig struct {
	Strategy string                 `json:"strategy"`
	Keys     []openWebUIAPIKeyEntry `json:"keys"`
}

type openWebUIRouteTarget struct {
	upstreamIdx       int
	upstreamModelName string
}

type openWebUIModelCandidate struct {
	platformModelName string
	baseModelID       string
	status            string
	description       string
	systemPrompt      string
	icon              string
	iconData          []byte
	iconHash          string
	displayGroupName  string
	capabilitiesJSON  string
	isPublic          bool
	grantedGroupIDs   []string
	routes            []openWebUIRouteTarget
	routeSeen         map[string]struct{}
	matchedModel      *appchannel.ModelView
	resolvedModelID   uint
}

type openWebUIModelMeta struct {
	ProfileImageURL string         `json:"profile_image_url"`
	Description     string         `json:"description"`
	Capabilities    map[string]any `json:"capabilities"`
	Tags            []any          `json:"tags"`
}

type openWebUIModelParams struct {
	System           string `json:"system"`
	NumCtx           any    `json:"num_ctx"`
	MaxTokens        any    `json:"max_tokens"`
	Temperature      any    `json:"temperature"`
	TopP             any    `json:"top_p"`
	TopK             any    `json:"top_k"`
	FrequencyPenalty any    `json:"frequency_penalty"`
	PresencePenalty  any    `json:"presence_penalty"`
	Seed             any    `json:"seed"`
	Stop             any    `json:"stop"`
	ReasoningEffort  string `json:"reasoning_effort"`
}

type openWebUIAccessControl struct {
	Read  *openWebUIAccessControlEntry `json:"read"`
	Write *openWebUIAccessControlEntry `json:"write"`
}

type openWebUIAccessControlEntry struct {
	GroupIDs []string `json:"group_ids"`
	UserIDs  []string `json:"user_ids"`
}

// ImportOpenWebUILLM 从 OpenWebUI 数据库导入上游连接、平台模型、路由绑定与模型权限组关联。
func (s *Service) ImportOpenWebUILLM(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	input OpenWebUILLMImportInput,
	ip string,
	userAgent string,
) (*OpenWebUILLMImportResult, error) {
	if _, err := s.getActorUser(ctx, actorUserID); err != nil {
		return nil, err
	}
	if s.openWebUILLMLoader == nil || s.channelService == nil {
		return nil, ErrOpenWebUIImportFailed
	}

	data, err := s.openWebUILLMLoader.LoadOpenWebUILLM(ctx, input.DSN)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			return nil, ErrInvalidImportDSN
		}
		return nil, ErrOpenWebUIImportFailed
	}
	if data == nil {
		data = &repository.OpenWebUILLMData{}
	}

	result := &OpenWebUILLMImportResult{
		Source:           openWebUILLMImportSource,
		DedupeField:      openWebUILLMDedupeField,
		DedupeRule:       openWebUILLMDedupeRule,
		SyncRemoteModels: input.SyncRemoteModels,
	}

	existingUpstreams, err := s.listAllChannelUpstreams(ctx)
	if err != nil {
		return nil, err
	}
	existingModels, err := s.listAllChannelModels(ctx)
	if err != nil {
		return nil, err
	}

	upstreams := buildOpenWebUIUpstreamCandidates(data.Upstreams, result)
	matchExistingOpenWebUIUpstreams(upstreams, existingUpstreams, result)

	if input.SyncRemoteModels {
		s.discoverOpenWebUIRemoteModels(ctx, upstreams, result)
	}

	models := buildOpenWebUIModelCandidates(data, upstreams, result)
	matchExistingOpenWebUIModels(models, existingModels, result)

	existingRoutesByUpstream, err := s.loadExistingRoutesForMatchedUpstreams(ctx, upstreams)
	if err != nil {
		return nil, err
	}

	countOpenWebUIModelRoutes(models, upstreams, existingRoutesByUpstream, result)

	iconUploader, _ := s.channelService.(openWebUILLMIconUploader)
	displayGroupMgr, _ := s.channelService.(openWebUILLMDisplayGroupManager)
	existingDisplayGroups, err := listAllModelDisplayGroups(ctx, displayGroupMgr)
	if err != nil {
		return nil, err
	}

	if input.DryRun {
		countDryRunOpenWebUIModelExtras(models, iconUploader != nil, displayGroupMgr != nil, existingDisplayGroups, result)
		if err = s.syncOpenWebUIModelPermissionGroups(ctx, models, data.Groups, true, result); err != nil {
			return nil, err
		}
		return result, nil
	}

	// 1. 创建缺失上游。
	for idx := range upstreams {
		cand := &upstreams[idx]
		if cand.matchedUpstream != nil {
			cand.resolvedID = cand.matchedUpstream.ID
			continue
		}
		apiKeysJSON, marshalErr := marshalOpenWebUIAPIKeys(cand.apiKeys)
		if marshalErr != nil {
			return nil, ErrOpenWebUIImportFailed
		}
		created, createErr := s.channelService.CreateUpstream(ctx, appchannel.CreateUpstreamInput{
			Name:        cand.name,
			BaseURL:     cand.baseURL,
			Compatible:  cand.compatible,
			APIKeys:     apiKeysJSON,
			Status:      cand.status,
			HeadersJSON: cand.headersJSON,
		})
		if createErr != nil {
			return nil, createErr
		}
		cand.resolvedID = created.ID
	}

	// 2. 创建缺失平台模型（含可选自定义图标资产与标签展示分组）。
	uploadedIconByHash := make(map[string]string)
	for idx := range models {
		cand := &models[idx]
		if cand.matchedModel != nil {
			cand.resolvedModelID = cand.matchedModel.ID
			continue
		}
		iconRef := cand.icon
		if iconRef == "" && len(cand.iconData) > 0 && iconUploader != nil {
			if cachedRef, ok := uploadedIconByHash[cand.iconHash]; ok {
				iconRef = cachedRef
			} else if uploaded, uploadErr := iconUploader.UploadModelIconAsset(ctx, actorUserID, bytes.NewReader(cand.iconData)); uploadErr == nil && uploaded != nil && uploaded.Ref != "" {
				iconRef = uploaded.Ref
				uploadedIconByHash[cand.iconHash] = iconRef
				result.ModelIconsUploaded++
			}
		}
		var displayGroupID uint
		if cand.displayGroupName != "" && displayGroupMgr != nil {
			groupKey := strings.ToLower(cand.displayGroupName)
			if existingID, ok := existingDisplayGroups[groupKey]; ok {
				displayGroupID = existingID
			} else if createdGroup, groupErr := displayGroupMgr.CreateModelDisplayGroup(ctx, appchannel.CreateModelDisplayGroupInput{
				Name: cand.displayGroupName,
			}); groupErr == nil && createdGroup != nil && createdGroup.ID > 0 {
				displayGroupID = createdGroup.ID
				existingDisplayGroups[groupKey] = createdGroup.ID
				result.DisplayGroupsCreated++
			}
		}
		created, createErr := s.channelService.CreateModel(ctx, appchannel.CreateModelInput{
			PlatformModelName: cand.platformModelName,
			DisplayGroupID:    displayGroupID,
			Icon:              iconRef,
			CapabilitiesJSON:  cand.capabilitiesJSON,
			SystemPrompt:      cand.systemPrompt,
			AccessScope:       appchannel.ModelAccessScopePublic,
			Status:            cand.status,
			Description:       cand.description,
		})
		if createErr != nil {
			return nil, createErr
		}
		cand.resolvedModelID = created.ID
	}

	// 3. 创建缺失路由绑定（上游模型 + 平台路由）。
	routeStatus := "active"
	routePriority := 1
	routeWeight := 1
	routeSource := "import"
	catalogSource := "import"
	for idx := range models {
		cand := &models[idx]
		hadExistingRoute := false
		createdForModel := 0
		for _, target := range cand.routes {
			up := &upstreams[target.upstreamIdx]
			if up.resolvedID == 0 {
				continue
			}
			if hasExistingRoute(existingRoutesByUpstream[up.resolvedID], cand.platformModelName, target.upstreamModelName) {
				hadExistingRoute = true
				continue
			}
			var protocols []string
			if up.matchedUpstream != nil &&
				strings.EqualFold(strings.TrimSpace(up.matchedUpstream.Compatible), "custom") &&
				isEmptyProtocolDefaultsJSON(up.matchedUpstream.ProtocolDefaultsJSON) {
				protocols = []string{llm.AdapterOpenAIChatCompletions}
			}
			_, upsertErr := s.channelService.UpsertUpstreamModel(ctx, up.resolvedID, appchannel.UpsertUpstreamModelInput{
				PlatformModelName: cand.platformModelName,
				UpstreamModelName: target.upstreamModelName,
				Protocols:         protocols,
				Status:            &routeStatus,
				Priority:          &routePriority,
				Weight:            &routeWeight,
				Source:            &routeSource,
				CatalogSource:     &catalogSource,
			})
			if upsertErr != nil {
				if errors.Is(upsertErr, appchannel.ErrProtocolRequired) ||
					errors.Is(upsertErr, appchannel.ErrInvalidAdapter) ||
					errors.Is(upsertErr, appchannel.ErrInvalidRouteProtocolCombination) {
					if result.RoutesCreated > 0 {
						result.RoutesCreated--
					}
					continue
				}
				return nil, upsertErr
			}
			createdForModel++
		}
		if len(cand.routes) > 0 && !hadExistingRoute && createdForModel == 0 {
			result.ModelsUnbound++
		}
	}

	// 4. 同步模型权限组关联（公开模型 -> 默认权限组，受限模型 -> 对应命名权限组）。
	if err = s.syncOpenWebUIModelPermissionGroups(ctx, models, data.Groups, false, result); err != nil {
		return nil, err
	}

	s.writeOpenWebUILLMImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
	return result, nil
}

func (s *Service) listAllChannelUpstreams(ctx context.Context) ([]appchannel.UpstreamView, error) {
	all := make([]appchannel.UpstreamView, 0)
	for page := 1; ; page++ {
		batch, _, err := s.channelService.ListUpstreams(ctx, page, openWebUILLMListPageSize, appchannel.ListUpstreamsInput{})
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < openWebUILLMListPageSize {
			return all, nil
		}
	}
}

func (s *Service) listAllChannelModels(ctx context.Context) ([]appchannel.ModelView, error) {
	all := make([]appchannel.ModelView, 0)
	for page := 1; ; page++ {
		batch, _, err := s.channelService.ListModels(ctx, page, openWebUILLMListPageSize, appchannel.ListModelsInput{})
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < openWebUILLMListPageSize {
			return all, nil
		}
	}
}

func (s *Service) loadExistingRoutesForMatchedUpstreams(
	ctx context.Context,
	upstreams []openWebUIUpstreamCandidate,
) (map[uint]map[string]struct{}, error) {
	routesByUpstream := make(map[uint]map[string]struct{})
	for _, up := range upstreams {
		if up.matchedUpstream == nil || up.matchedUpstream.ID == 0 {
			continue
		}
		upstreamID := up.matchedUpstream.ID
		if _, loaded := routesByUpstream[upstreamID]; loaded {
			continue
		}
		existing := make(map[string]struct{})
		for page := 1; ; page++ {
			batch, _, err := s.channelService.ListUpstreamModels(ctx, upstreamID, page, openWebUILLMListPageSize, appchannel.ListUpstreamModelsInput{})
			if err != nil {
				return nil, err
			}
			for _, row := range batch {
				if row.RouteID == 0 {
					continue
				}
				key := routePairKey(row.PlatformModelName, row.UpstreamModelName)
				if key != "" {
					existing[key] = struct{}{}
				}
			}
			if len(batch) < openWebUILLMListPageSize {
				break
			}
		}
		routesByUpstream[upstreamID] = existing
	}
	return routesByUpstream, nil
}

func buildOpenWebUIUpstreamCandidates(
	rows []repository.OpenWebUIUpstreamRow,
	result *OpenWebUILLMImportResult,
) []openWebUIUpstreamCandidate {
	candidates := make([]openWebUIUpstreamCandidate, 0, len(rows))
	indexByMergeKey := make(map[string]int, len(rows))
	countByCanonicalURL := make(map[string]int, len(rows))

	for _, row := range rows {
		baseURL := strings.TrimRight(strings.TrimSpace(row.BaseURL), "/")
		if baseURL == "" || len(baseURL) > openWebUILLMMaxBaseURLLength {
			result.UpstreamsSkippedInvalid++
			continue
		}
		if err := security.ValidateTrustedOutboundHTTPURL(baseURL); err != nil {
			result.UpstreamsSkippedInvalid++
			continue
		}
		if row.IsAzure {
			result.UpstreamsSkippedInvalid++
			continue
		}

		authType := strings.ToLower(strings.TrimSpace(row.AuthType))
		apiKey := strings.TrimSpace(row.APIKey)
		if apiKey == "" && isUnsupportedOpenWebUIAuthType(authType) {
			result.UpstreamsSkippedInvalid++
			continue
		}

		canonicalURL := canonicalOpenWebUIBaseURL(baseURL)
		if canonicalURL == "" {
			result.UpstreamsSkippedInvalid++
			continue
		}
		prefixID := strings.TrimSpace(row.PrefixID)
		compatible := inferOpenWebUICompatible(row.Provider, baseURL)

		keyEntry, missingKey := resolveOpenWebUIAPIKeyEntry(row.Provider, baseURL, authType, apiKey)
		status := "active"
		if !row.Enabled || missingKey {
			status = "inactive"
		}

		mergeKey := canonicalURL + "\x00" + strings.ToLower(prefixID)
		if existingIdx, exists := indexByMergeKey[mergeKey]; exists {
			existing := &candidates[existingIdx]
			mergeOpenWebUIUpstreamCandidate(existing, keyEntry, missingKey, status, row.ModelIDs, row.Headers)
			continue
		}

		name := deriveOpenWebUIUpstreamName(row.Provider, baseURL, prefixID, row.Tags)
		headers := cloneStringMap(row.Headers)
		headersJSON := marshalStringMapJSON(headers)
		modelIDSet := make(map[string]struct{}, len(row.ModelIDs))
		modelIDs := make([]string, 0, len(row.ModelIDs))
		for _, mid := range row.ModelIDs {
			trimmed := strings.TrimSpace(mid)
			if trimmed == "" {
				continue
			}
			if _, seen := modelIDSet[trimmed]; seen {
				continue
			}
			modelIDSet[trimmed] = struct{}{}
			modelIDs = append(modelIDs, trimmed)
		}

		indexByMergeKey[mergeKey] = len(candidates)
		countByCanonicalURL[canonicalURL]++
		candidates = append(candidates, openWebUIUpstreamCandidate{
			provider:      strings.ToLower(strings.TrimSpace(row.Provider)),
			name:          name,
			baseURL:       baseURL,
			canonicalURL:  canonicalURL,
			compatible:    compatible,
			status:        status,
			apiKeys:       []openWebUIAPIKeyEntry{keyEntry},
			headers:       headers,
			headersJSON:   headersJSON,
			prefixID:      prefixID,
			modelIDs:      modelIDs,
			modelIDSet:    modelIDSet,
			missingAPIKey: missingKey,
		})
	}

	// 同 URL 多连接（不同 prefix_id）时按 (canonicalURL, name) 区分并确保名称唯一。
	usedNames := make(map[string]struct{}, len(candidates))
	for idx := range candidates {
		cand := &candidates[idx]
		if countByCanonicalURL[cand.canonicalURL] > 1 {
			cand.matchByName = true
			if cand.prefixID != "" && !strings.Contains(strings.ToLower(cand.name), strings.ToLower(cand.prefixID)) {
				cand.name = textutil.TruncateTrimmed(cand.name+" ("+cand.prefixID+")", openWebUILLMMaxUpstreamNameLength)
			}
		}
		cand.name = disambiguateName(cand.name, usedNames, openWebUILLMMaxUpstreamNameLength)
		if cand.missingAPIKey {
			result.UpstreamsMissingAPIKey++
		}
	}

	result.UpstreamsScanned = len(candidates) + result.UpstreamsSkippedInvalid
	return candidates
}

func mergeOpenWebUIUpstreamCandidate(
	target *openWebUIUpstreamCandidate,
	keyEntry openWebUIAPIKeyEntry,
	missingKey bool,
	status string,
	modelIDs []string,
	headers map[string]string,
) {
	// 如果已有真实 key，忽略占位 key；如果原为缺失 key 且新增了真实 key，则替换为真实 key。
	if !missingKey {
		if target.missingAPIKey {
			target.apiKeys = []openWebUIAPIKeyEntry{keyEntry}
			target.missingAPIKey = false
			if status == "active" {
				target.status = "active"
			}
		} else {
			exists := false
			for _, existing := range target.apiKeys {
				if existing.Key == keyEntry.Key {
					exists = true
					break
				}
			}
			if !exists {
				target.apiKeys = append(target.apiKeys, keyEntry)
			}
			if status == "active" {
				target.status = "active"
			}
		}
	}
	for _, mid := range modelIDs {
		trimmed := strings.TrimSpace(mid)
		if trimmed == "" {
			continue
		}
		if _, seen := target.modelIDSet[trimmed]; seen {
			continue
		}
		target.modelIDSet[trimmed] = struct{}{}
		target.modelIDs = append(target.modelIDs, trimmed)
	}
	if len(headers) > 0 {
		if target.headers == nil {
			target.headers = make(map[string]string, len(headers))
		}
		for k, v := range headers {
			if _, exists := target.headers[k]; !exists {
				target.headers[k] = v
			}
		}
		target.headersJSON = marshalStringMapJSON(target.headers)
	}
}

func matchExistingOpenWebUIUpstreams(
	candidates []openWebUIUpstreamCandidate,
	existing []appchannel.UpstreamView,
	result *OpenWebUILLMImportResult,
) {
	byCanonicalURL := make(map[string]*appchannel.UpstreamView, len(existing))
	byCanonicalURLAndName := make(map[string]*appchannel.UpstreamView, len(existing))
	sorted := append([]appchannel.UpstreamView(nil), existing...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	for idx := range sorted {
		item := &sorted[idx]
		canonical := canonicalOpenWebUIBaseURL(item.BaseURL)
		if canonical == "" {
			continue
		}
		if _, exists := byCanonicalURL[canonical]; !exists {
			byCanonicalURL[canonical] = item
		}
		nameKey := canonical + "\x00" + strings.ToLower(strings.TrimSpace(item.Name))
		if _, exists := byCanonicalURLAndName[nameKey]; !exists {
			byCanonicalURLAndName[nameKey] = item
		}
	}

	for idx := range candidates {
		cand := &candidates[idx]
		var matched *appchannel.UpstreamView
		if cand.matchByName {
			matched = byCanonicalURLAndName[cand.canonicalURL+"\x00"+strings.ToLower(strings.TrimSpace(cand.name))]
		} else {
			matched = byCanonicalURL[cand.canonicalURL]
		}
		if matched != nil {
			cand.matchedUpstream = matched
			cand.resolvedID = matched.ID
			result.UpstreamsMatched++
			// 已存在的上游不会写入占位 key，减少缺失 key 告警误报。
			if cand.missingAPIKey && result.UpstreamsMissingAPIKey > 0 {
				result.UpstreamsMissingAPIKey--
			}
		} else {
			result.UpstreamsCreated++
		}
	}
}

func (s *Service) discoverOpenWebUIRemoteModels(
	ctx context.Context,
	upstreams []openWebUIUpstreamCandidate,
	result *OpenWebUILLMImportResult,
) {
	type job struct {
		idx int
	}
	jobs := make([]job, 0, len(upstreams))
	for idx := range upstreams {
		up := &upstreams[idx]
		if up.matchedUpstream != nil {
			if strings.TrimSpace(up.matchedUpstream.Status) != "active" {
				continue
			}
			jobs = append(jobs, job{idx: idx})
			continue
		}
		if up.status != "active" || up.missingAPIKey || len(up.apiKeys) == 0 {
			continue
		}
		jobs = append(jobs, job{idx: idx})
	}
	if len(jobs) == 0 {
		return
	}

	workerCount := min(openWebUILLMRemoteFetchWorkers, len(jobs))
	jobCh := make(chan job, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	type fetchOutcome struct {
		ids []string
		ok  bool
	}
	outcomes := make([]fetchOutcome, len(upstreams))
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				up := &upstreams[j.idx]
				fetchCtx, cancel := context.WithTimeout(ctx, openWebUILLMRemoteFetchTimeout)
				var ids []string
				var err error
				if up.matchedUpstream != nil {
					remoteData, listErr := s.channelService.ListRemoteModels(fetchCtx, up.matchedUpstream.ID)
					err = listErr
					if err == nil && remoteData != nil {
						ids = make([]string, 0, len(remoteData.Items))
						for _, item := range remoteData.Items {
							if name := strings.TrimSpace(item.UpstreamModelName); name != "" {
								ids = append(ids, name)
							}
						}
					}
				} else {
					ids, err = s.channelService.DiscoverRemoteModelIDs(fetchCtx, up.compatible, up.baseURL, up.apiKeys[0].Key, up.headersJSON)
				}
				cancel()
				if err == nil {
					outcomes[j.idx] = fetchOutcome{ids: dedupeTrimmedStrings(ids), ok: true}
				} else {
					outcomes[j.idx] = fetchOutcome{ok: false}
				}
			}
		}()
	}
	wg.Wait()

	for _, j := range jobs {
		outcome := outcomes[j.idx]
		if outcome.ok {
			upstreams[j.idx].remoteModelIDs = outcome.ids
			upstreams[j.idx].remoteSynced = true
			result.UpstreamsRemoteSynced++
		} else {
			result.UpstreamsRemoteSyncFailed++
		}
	}
}

func buildOpenWebUIModelCandidates(
	data *repository.OpenWebUILLMData,
	upstreams []openWebUIUpstreamCandidate,
	result *OpenWebUILLMImportResult,
) []openWebUIModelCandidate {
	candidates := make([]openWebUIModelCandidate, 0, len(data.Models)+16)
	indexByName := make(map[string]int, len(data.Models)+16)
	modelRowByID := make(map[string]repository.OpenWebUIModelRow, len(data.Models))

	// 1. 解析 Open WebUI model 表记录。
	for _, row := range data.Models {
		modelID := strings.TrimSpace(row.ID)
		if !isValidOpenWebUIPlatformModelName(modelID) {
			result.ModelsSkippedInvalid++
			continue
		}
		if _, dup := indexByName[modelID]; dup {
			continue
		}
		modelRowByID[modelID] = row

		meta := parseOpenWebUIModelMeta(row.MetaJSON)
		params := parseOpenWebUIModelParams(row.ParamsJSON)

		description := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(meta.Description), openWebUILLMMaxDescriptionLength)
		if description == "" && row.Name != "" && row.Name != modelID {
			description = textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(row.Name), openWebUILLMMaxDescriptionLength)
		}
		systemPrompt := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(params.System)), openWebUILLMMaxSystemPromptRunes)
		icon, iconData, iconHash := resolveOpenWebUIModelIcon(meta.ProfileImageURL)
		displayGroupName := extractOpenWebUIModelDisplayGroupName(meta.Tags)
		capabilitiesJSON := buildOpenWebUIModelCapabilitiesJSON(meta, params)
		isPublic, groupIDs := resolveOpenWebUIModelPermissions(data, row)
		status := "active"
		if !row.IsActive {
			status = "inactive"
		}

		indexByName[modelID] = len(candidates)
		candidates = append(candidates, openWebUIModelCandidate{
			platformModelName: modelID,
			baseModelID:       strings.TrimSpace(row.BaseModelID),
			status:            status,
			description:       description,
			systemPrompt:      systemPrompt,
			icon:              icon,
			iconData:          iconData,
			iconHash:          iconHash,
			displayGroupName:  displayGroupName,
			capabilitiesJSON:  capabilitiesJSON,
			isPublic:          isPublic,
			grantedGroupIDs:   groupIDs,
			routeSeen:         make(map[string]struct{}),
		})
	}

	// 2. 建立来自上游 model_ids（显式白名单）与远端 /models 目录的模型路由索引。
	routesByExposedID := make(map[string][]openWebUIRouteTarget)
	addExposedRoute := func(exposedID string, upstreamIdx int, upstreamModelName string) {
		exposedID = strings.TrimSpace(exposedID)
		upstreamModelName = strings.TrimSpace(upstreamModelName)
		if exposedID == "" || upstreamModelName == "" {
			return
		}
		routesByExposedID[exposedID] = append(routesByExposedID[exposedID], openWebUIRouteTarget{
			upstreamIdx:       upstreamIdx,
			upstreamModelName: upstreamModelName,
		})
	}

	ensurePublicModelCandidate := func(exposedID string) *openWebUIModelCandidate {
		if idx, exists := indexByName[exposedID]; exists {
			return &candidates[idx]
		}
		if !isValidOpenWebUIPlatformModelName(exposedID) {
			result.ModelsSkippedInvalid++
			return nil
		}
		indexByName[exposedID] = len(candidates)
		candidates = append(candidates, openWebUIModelCandidate{
			platformModelName: exposedID,
			status:            "active",
			isPublic:          true,
			routeSeen:         make(map[string]struct{}),
		})
		return &candidates[len(candidates)-1]
	}

	for upIdx := range upstreams {
		up := &upstreams[upIdx]
		if len(up.modelIDs) > 0 {
			for _, upstreamModelName := range up.modelIDs {
				exposedID := joinOpenWebUIPrefixModelID(up.prefixID, upstreamModelName)
				addExposedRoute(exposedID, upIdx, upstreamModelName)
				if cand := ensurePublicModelCandidate(exposedID); cand != nil {
					cand.addRoute(upIdx, upstreamModelName)
				}
			}
			continue
		}
		for _, remoteModelID := range up.remoteModelIDs {
			exposedID := joinOpenWebUIPrefixModelID(up.prefixID, remoteModelID)
			addExposedRoute(exposedID, upIdx, remoteModelID)
			if cand := ensurePublicModelCandidate(exposedID); cand != nil {
				cand.addRoute(upIdx, remoteModelID)
			}
		}
	}

	// 3. 为来自 model 表的模型（包含 base_model_id 自定义预设模型与未命中远端目录的模型）解析路由目标。
	prefixedUpstreams := make([]int, 0, len(upstreams))
	unprefixedAllowAllUpstreams := make([]int, 0, len(upstreams))
	for upIdx := range upstreams {
		if upstreams[upIdx].prefixID != "" {
			prefixedUpstreams = append(prefixedUpstreams, upIdx)
		} else if len(upstreams[upIdx].modelIDs) == 0 {
			unprefixedAllowAllUpstreams = append(unprefixedAllowAllUpstreams, upIdx)
		}
	}
	sort.Slice(prefixedUpstreams, func(i, j int) bool {
		li := len(upstreams[prefixedUpstreams[i]].prefixID)
		lj := len(upstreams[prefixedUpstreams[j]].prefixID)
		if li != lj {
			return li > lj
		}
		return prefixedUpstreams[i] < prefixedUpstreams[j]
	})

	for idx := range candidates {
		cand := &candidates[idx]
		if len(cand.routes) > 0 {
			continue
		}
		rootModelID := resolveOpenWebUIRootModelID(cand.platformModelName, cand.baseModelID, modelRowByID)
		if rootModelID == "" {
			continue
		}

		// 3a. 精确命中 model_ids 或远端 /models 目录。
		if targets := routesByExposedID[rootModelID]; len(targets) > 0 {
			for _, target := range targets {
				cand.addRoute(target.upstreamIdx, target.upstreamModelName)
			}
			continue
		}

		// 3b. 按 prefix_id 最长前缀匹配。
		matchedPrefix := false
		for _, upIdx := range prefixedUpstreams {
			up := &upstreams[upIdx]
			prefix := up.prefixID + "."
			if !strings.HasPrefix(rootModelID, prefix) {
				continue
			}
			upstreamModelName := strings.TrimSpace(strings.TrimPrefix(rootModelID, prefix))
			if upstreamModelName == "" {
				continue
			}
			if len(up.modelIDs) > 0 {
				if _, allowed := up.modelIDSet[upstreamModelName]; !allowed {
					continue
				}
			}
			cand.addRoute(upIdx, upstreamModelName)
			matchedPrefix = true
		}
		if matchedPrefix {
			continue
		}

		// 3c. 单一无前缀且未限制白名单的上游兜底。
		if len(unprefixedAllowAllUpstreams) == 1 {
			upIdx := unprefixedAllowAllUpstreams[0]
			cand.addRoute(upIdx, rootModelID)
		}
	}

	result.ModelsScanned = len(candidates) + result.ModelsSkippedInvalid
	return candidates
}

func (c *openWebUIModelCandidate) addRoute(upstreamIdx int, upstreamModelName string) {
	upstreamModelName = strings.TrimSpace(upstreamModelName)
	if upstreamModelName == "" {
		return
	}
	key := fmt.Sprintf("%d\x00%s", upstreamIdx, upstreamModelName)
	if _, exists := c.routeSeen[key]; exists {
		return
	}
	c.routeSeen[key] = struct{}{}
	c.routes = append(c.routes, openWebUIRouteTarget{
		upstreamIdx:       upstreamIdx,
		upstreamModelName: upstreamModelName,
	})
}

func matchExistingOpenWebUIModels(
	candidates []openWebUIModelCandidate,
	existing []appchannel.ModelView,
	result *OpenWebUILLMImportResult,
) {
	byName := make(map[string]*appchannel.ModelView, len(existing))
	for idx := range existing {
		item := &existing[idx]
		name := strings.TrimSpace(item.PlatformModelName)
		if name != "" {
			byName[name] = item
		}
	}

	for idx := range candidates {
		cand := &candidates[idx]
		if matched, ok := byName[cand.platformModelName]; ok {
			cand.matchedModel = matched
			cand.resolvedModelID = matched.ID
			result.ModelsMatched++
		} else {
			result.ModelsCreated++
		}
		if len(cand.routes) == 0 {
			result.ModelsUnbound++
		}
	}
}

func countOpenWebUIModelRoutes(
	models []openWebUIModelCandidate,
	upstreams []openWebUIUpstreamCandidate,
	existingRoutesByUpstream map[uint]map[string]struct{},
	result *OpenWebUILLMImportResult,
) {
	for _, model := range models {
		for _, target := range model.routes {
			up := upstreams[target.upstreamIdx]
			if up.matchedUpstream != nil && hasExistingRoute(existingRoutesByUpstream[up.matchedUpstream.ID], model.platformModelName, target.upstreamModelName) {
				result.RoutesMatched++
			} else {
				result.RoutesCreated++
			}
		}
	}
}

func (s *Service) syncOpenWebUIModelPermissionGroups(
	ctx context.Context,
	models []openWebUIModelCandidate,
	sourceGroups []repository.OpenWebUIGroupRow,
	dryRun bool,
	result *OpenWebUILLMImportResult,
) error {
	if len(models) == 0 || s.permissionGroupRepo == nil {
		return nil
	}

	existingGroups, err := s.permissionGroupRepo.ListPermissionGroups(ctx)
	if err != nil {
		return err
	}

	var defaultGroupID uint
	for _, g := range existingGroups {
		if g.IsDefault && (defaultGroupID == 0 || g.ID < defaultGroupID) {
			defaultGroupID = g.ID
		}
	}

	lookup := buildExistingPermissionGroupLookup(existingGroups)
	sourceGroupByID := make(map[string]repository.OpenWebUIGroupRow, len(sourceGroups))
	for _, g := range sourceGroups {
		if id := strings.TrimSpace(g.SourceGroupID); id != "" {
			sourceGroupByID[id] = g
		}
	}

	// DryRun 模式下为待创建的权限组分配虚拟 ID，保证同组名在多模型间去重且与真实导入计数完全一致。
	var nextVirtualGroupID uint = 1<<31 - 1

	resolveOrCreateGroupID := func(sourceGroupID string) (uint, error) {
		owGroup, ok := sourceGroupByID[strings.TrimSpace(sourceGroupID)]
		if !ok {
			return 0, nil
		}
		name := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(owGroup.Name), openWebUIGroupNameMaxLength)
		if name == "" {
			return 0, nil
		}
		if existing, matched := lookup.find(name); matched {
			return existing.ID, nil
		}

		result.GroupsCreated++
		description := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(owGroup.Description), openWebUIGroupDescriptionMaxLength)
		if dryRun {
			virtualID := nextVirtualGroupID
			nextVirtualGroupID--
			lookup.add(domainchannel.PermissionGroup{
				ID:                    virtualID,
				Name:                  name,
				Description:           description,
				RateMultiplierPercent: openWebUIGroupDefaultRatePercent,
			})
			return virtualID, nil
		}

		created := &domainchannel.PermissionGroup{
			Name:                  name,
			Description:           description,
			RateMultiplierPercent: openWebUIGroupDefaultRatePercent,
		}
		if createErr := s.permissionGroupRepo.CreatePermissionGroup(ctx, created); createErr != nil {
			return 0, createErr
		}
		lookup.add(*created)
		return created.ID, nil
	}

	for _, model := range models {
		targetGroupIDs := make([]uint, 0, len(model.grantedGroupIDs)+1)
		targetSeen := make(map[uint]struct{}, len(model.grantedGroupIDs)+1)
		appendGroupID := func(gid uint) {
			if gid == 0 {
				return
			}
			if _, exists := targetSeen[gid]; exists {
				return
			}
			targetSeen[gid] = struct{}{}
			targetGroupIDs = append(targetGroupIDs, gid)
		}

		if model.isPublic && defaultGroupID > 0 {
			appendGroupID(defaultGroupID)
		}
		for _, sourceGroupID := range model.grantedGroupIDs {
			gid, resolveErr := resolveOrCreateGroupID(sourceGroupID)
			if resolveErr != nil {
				return resolveErr
			}
			appendGroupID(gid)
		}
		if len(targetGroupIDs) == 0 {
			continue
		}

		if model.matchedModel != nil && model.matchedModel.ID > 0 {
			existingGroupIDs, listErr := s.permissionGroupRepo.ListModelManualGroupIDs(ctx, model.matchedModel.ID)
			if listErr != nil {
				return listErr
			}
			mergedIDs, addedCount := mergePermissionGroupUserIDs(existingGroupIDs, targetGroupIDs)
			if addedCount == 0 {
				continue
			}
			result.ModelPermissionBindingsAdded += addedCount
			if !dryRun {
				if setErr := s.permissionGroupRepo.SetModelManualGroups(ctx, model.matchedModel.ID, mergedIDs); setErr != nil {
					return setErr
				}
			}
			continue
		}

		sort.Slice(targetGroupIDs, func(i, j int) bool { return targetGroupIDs[i] < targetGroupIDs[j] })
		result.ModelPermissionBindingsAdded += len(targetGroupIDs)
		if !dryRun && model.resolvedModelID > 0 {
			if setErr := s.permissionGroupRepo.SetModelManualGroups(ctx, model.resolvedModelID, targetGroupIDs); setErr != nil {
				return setErr
			}
		}
	}

	return nil
}

func resolveOpenWebUIModelPermissions(data *repository.OpenWebUILLMData, row repository.OpenWebUIModelRow) (bool, []string) {
	groupSeen := make(map[string]struct{})
	groupIDs := make([]string, 0)
	addGroupID := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if _, exists := groupSeen[id]; exists {
			return
		}
		groupSeen[id] = struct{}{}
		groupIDs = append(groupIDs, id)
	}

	for _, gid := range row.GrantedGroupIDs {
		addGroupID(gid)
	}

	if row.HasAccessControl {
		var ac openWebUIAccessControl
		trimmed := strings.TrimSpace(row.AccessControlJSON)
		if trimmed != "" && !strings.EqualFold(trimmed, "null") {
			if err := json.Unmarshal([]byte(trimmed), &ac); err == nil {
				if ac.Read != nil {
					for _, gid := range ac.Read.GroupIDs {
						addGroupID(gid)
					}
				}
				if ac.Write != nil {
					for _, gid := range ac.Write.GroupIDs {
						addGroupID(gid)
					}
				}
			}
		}
	}

	// 新版 access_grant 优先级高于旧版 access_control。
	if row.HasAccessGrantRows {
		return row.PublicAccessGrant, groupIDs
	}
	if data.HasAccessControlCol {
		// Open WebUI 约定：access_control IS NULL 表示公开；非 NULL（包括 "{}"）表示受限或私有。
		if !row.HasAccessControl {
			return true, groupIDs
		}
		trimmed := strings.TrimSpace(row.AccessControlJSON)
		if strings.EqualFold(trimmed, "null") {
			return true, groupIDs
		}
		return false, groupIDs
	}
	if data.HasAccessGrantTable {
		// 仅存在新版 access_grant 表且该模型无任何授权行，说明为私有模型。
		return false, groupIDs
	}
	// 最早期版本无权限列与授权表，默认公开。
	return true, groupIDs
}

func resolveOpenWebUIRootModelID(modelID string, baseModelID string, rowsByID map[string]repository.OpenWebUIModelRow) string {
	cursor := strings.TrimSpace(baseModelID)
	if cursor == "" {
		return strings.TrimSpace(modelID)
	}
	visited := map[string]struct{}{strings.TrimSpace(modelID): {}}
	for range openWebUILLMMaxBaseModelChainHops {
		if _, seen := visited[cursor]; seen {
			break
		}
		visited[cursor] = struct{}{}
		row, ok := rowsByID[cursor]
		if !ok {
			return cursor
		}
		next := strings.TrimSpace(row.BaseModelID)
		if next == "" {
			return cursor
		}
		cursor = next
	}
	return cursor
}

func joinOpenWebUIPrefixModelID(prefixID string, upstreamModelName string) string {
	prefix := strings.TrimSpace(prefixID)
	model := strings.TrimSpace(upstreamModelName)
	if prefix == "" || model == "" {
		return model
	}
	return prefix + "." + model
}

func canonicalOpenWebUIBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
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
	path := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(strings.ToLower(path), "/v1") {
		path = strings.TrimRight(path[:len(path)-3], "/")
	}
	return scheme + "://" + authority + path
}

func inferOpenWebUICompatible(provider string, baseURL string) string {
	if strings.EqualFold(strings.TrimSpace(provider), "ollama") {
		return "openai"
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "openai"
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai") {
		return "openrouter"
	}
	return "openai"
}

func deriveOpenWebUIUpstreamName(provider string, baseURL string, prefixID string, tags []string) string {
	if len(tags) > 0 {
		if tag := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(tags[0]), openWebUILLMMaxUpstreamNameLength); tag != "" {
			return tag
		}
	}
	if prefix := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(prefixID), openWebUILLMMaxUpstreamNameLength); prefix != "" {
		return prefix
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "OpenWebUI Upstream"
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	hostPort := strings.TrimSpace(parsed.Host)
	if strings.EqualFold(strings.TrimSpace(provider), "ollama") {
		if hostPort == "" {
			return "Ollama"
		}
		return textutil.TruncateTrimmed("Ollama ("+hostPort+")", openWebUILLMMaxUpstreamNameLength)
	}
	switch {
	case host == "api.openai.com":
		return "OpenAI"
	case host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai"):
		return "OpenRouter"
	case host == "api.anthropic.com":
		return "Anthropic"
	case host == "api.deepseek.com":
		return "DeepSeek"
	case host == "api.x.ai":
		return "xAI"
	case host == "generativelanguage.googleapis.com":
		return "Google Gemini"
	case hostPort != "":
		return textutil.TruncateTrimmed(hostPort, openWebUILLMMaxUpstreamNameLength)
	default:
		return "OpenWebUI Upstream"
	}
}

func resolveOpenWebUIAPIKeyEntry(provider string, baseURL string, authType string, apiKey string) (openWebUIAPIKeyEntry, bool) {
	if apiKey != "" {
		return openWebUIAPIKeyEntry{
			Key:    apiKey,
			Status: "active",
			Note:   "OpenWebUI import",
		}, false
	}
	if strings.EqualFold(strings.TrimSpace(provider), "ollama") {
		return openWebUIAPIKeyEntry{
			Key:    openWebUILLMOllamaKeyPlaceholder,
			Status: "active",
			Note:   "OpenWebUI import (Ollama)",
		}, false
	}
	if authType == "none" || isLocalOrPrivateHost(baseURL) {
		return openWebUIAPIKeyEntry{
			Key:    openWebUILLMNoKeyPlaceholder,
			Status: "active",
			Note:   "OpenWebUI import (no key)",
		}, false
	}
	return openWebUIAPIKeyEntry{
		Key:    openWebUILLMMissingKeyPlaceholder,
		Status: "active",
		Note:   "OpenWebUI import: missing API key, replace before enabling",
	}, true
}

func isUnsupportedOpenWebUIAuthType(authType string) bool {
	switch authType {
	case "session", "system_oauth", "azure_ad":
		return true
	default:
		return false
	}
}

func isLocalOrPrivateHost(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" {
		return false
	}
	if host == "localhost" || host == "host.docker.internal" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		// 单标签容器服务名（如 ollama、vllm、litellm）。
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate()
	}
	return false
}

func isValidOpenWebUIPlatformModelName(name string) bool {
	value := strings.TrimSpace(name)
	if value == "" || len(value) > openWebUILLMMaxModelNameLength {
		return false
	}
	if domainpersonalprovider.IsModelRef(value) {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ')
	})
}

func parseOpenWebUIModelMeta(raw string) openWebUIModelMeta {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return openWebUIModelMeta{}
	}
	var meta openWebUIModelMeta
	_ = json.Unmarshal([]byte(trimmed), &meta)
	return meta
}

func parseOpenWebUIModelParams(raw string) openWebUIModelParams {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return openWebUIModelParams{}
	}
	var params openWebUIModelParams
	_ = json.Unmarshal([]byte(trimmed), &params)
	return params
}

func normalizeOpenWebUIExternalIconURL(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" || len([]rune(value)) > openWebUILLMMaxIconURLLength {
		return ""
	}
	if strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return value
}

func listAllModelDisplayGroups(ctx context.Context, mgr openWebUILLMDisplayGroupManager) (map[string]uint, error) {
	result := make(map[string]uint)
	if mgr == nil {
		return result, nil
	}
	for page := 1; ; page++ {
		batch, _, err := mgr.ListModelDisplayGroups(ctx, page, openWebUILLMListPageSize, "")
		if err != nil {
			return nil, err
		}
		for _, item := range batch {
			key := strings.ToLower(strings.TrimSpace(item.Name))
			if key != "" && item.ID > 0 {
				result[key] = item.ID
			}
		}
		if len(batch) < openWebUILLMListPageSize {
			return result, nil
		}
	}
}

func countDryRunOpenWebUIModelExtras(
	models []openWebUIModelCandidate,
	canUploadIcons bool,
	canManageDisplayGroups bool,
	existingDisplayGroups map[string]uint,
	result *OpenWebUILLMImportResult,
) {
	seenIconHashes := make(map[string]struct{})
	seenNewGroups := make(map[string]struct{})
	for _, cand := range models {
		if cand.matchedModel != nil {
			continue
		}
		if canUploadIcons && cand.icon == "" && len(cand.iconData) > 0 && cand.iconHash != "" {
			if _, seen := seenIconHashes[cand.iconHash]; !seen {
				seenIconHashes[cand.iconHash] = struct{}{}
				result.ModelIconsUploaded++
			}
		}
		if canManageDisplayGroups && cand.displayGroupName != "" {
			groupKey := strings.ToLower(cand.displayGroupName)
			if _, exists := existingDisplayGroups[groupKey]; !exists {
				if _, seen := seenNewGroups[groupKey]; !seen {
					seenNewGroups[groupKey] = struct{}{}
					result.DisplayGroupsCreated++
				}
			}
		}
	}
}

func resolveOpenWebUIModelIcon(raw string) (string, []byte, string) {
	if external := normalizeOpenWebUIExternalIconURL(raw); external != "" {
		return external, nil, ""
	}
	data, mediaType, _, ok := decodeBase64DataURIImage(raw, appchannel.MaxModelIconBytes)
	if !ok {
		return "", nil, ""
	}
	// 模型图标资产只支持 png / jpeg / webp。
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return "", nil, ""
	}
	sum := sha256.Sum256(data)
	return "", data, hex.EncodeToString(sum[:])
}

func extractOpenWebUIModelDisplayGroupName(tags []any) string {
	for _, item := range tags {
		var name string
		switch typed := item.(type) {
		case string:
			name = typed
		case map[string]any:
			if v, ok := typed["name"].(string); ok {
				name = v
			}
		}
		cleaned := truncateRunes(strings.TrimSpace(textutil.SanitizeForTextColumn(name)), openWebUILLMMaxDisplayGroupNameLength)
		if cleaned != "" {
			return cleaned
		}
	}
	return ""
}

func buildOpenWebUIModelCapabilitiesJSON(meta openWebUIModelMeta, params openWebUIModelParams) string {
	payload := make(map[string]any)
	contextWindow := parsePositiveIntAny(params.NumCtx)
	if contextWindow >= 4_096 && contextWindow <= 16_000_000 {
		payload["contextWindow"] = contextWindow
	} else {
		contextWindow = 0
	}
	maxOutput := parsePositiveIntAny(params.MaxTokens)
	if maxOutput >= 1 && maxOutput <= 1_000_000 && (contextWindow == 0 || maxOutput < contextWindow) {
		payload["maxOutputTokens"] = maxOutput
	}
	if len(meta.Capabilities) > 0 {
		if vision, ok := meta.Capabilities["vision"].(bool); ok && vision {
			payload["inputModalities"] = []string{domainchannel.InputModalityText, domainchannel.InputModalityImage}
		}
	}
	if defaultOpts := buildOpenWebUIModelDefaultOptions(params); len(defaultOpts) > 0 {
		payload["defaultOptions"] = defaultOpts
	}
	if len(payload) == 0 {
		return "{}"
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "{}"
	}
	if err = domainchannel.ValidateModelCapsOverrides(string(encoded)); err != nil {
		return "{}"
	}
	return string(encoded)
}

func buildOpenWebUIModelDefaultOptions(params openWebUIModelParams) map[string]any {
	opts := make(map[string]any)
	if v, ok := parseFloatInRangeAny(params.Temperature, 0, 2); ok {
		opts["temperature"] = v
	}
	if v, ok := parseFloatInRangeAny(params.TopP, 0.0001, 1); ok {
		opts["top_p"] = v
	}
	if v := parsePositiveIntAny(params.TopK); v >= 1 && v <= 1000 {
		opts["top_k"] = v
	}
	if v, ok := parseFloatInRangeAny(params.FrequencyPenalty, -2, 2); ok {
		opts["frequency_penalty"] = v
	}
	if v, ok := parseFloatInRangeAny(params.PresencePenalty, -2, 2); ok {
		opts["presence_penalty"] = v
	}
	if v, ok := parseNonNegativeIntAny(params.Seed); ok {
		opts["seed"] = v
	}
	if stops := parseOpenWebUIStopSequences(params.Stop); len(stops) > 0 {
		opts["stop"] = stops
	}
	switch effort := strings.ToLower(strings.TrimSpace(params.ReasoningEffort)); effort {
	case "none", "minimal", "low", "medium", "high", "xhigh":
		opts["reasoning_effort"] = effort
	}
	return opts
}

func parseFloatInRangeAny(raw any, minVal float64, maxVal float64) (float64, bool) {
	var v float64
	switch typed := raw.(type) {
	case float64:
		v = typed
	case float32:
		v = float64(typed)
	case int:
		v = float64(typed)
	case int64:
		v = float64(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		v = parsed
	default:
		return 0, false
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < minVal || v > maxVal {
		return 0, false
	}
	return v, true
}

func parseNonNegativeIntAny(raw any) (int64, bool) {
	switch typed := raw.(type) {
	case float64:
		if !math.IsNaN(typed) && !math.IsInf(typed, 0) && typed >= 0 && typed == math.Trunc(typed) && typed <= 9e15 {
			return int64(typed), true
		}
	case int:
		if typed >= 0 {
			return int64(typed), true
		}
	case int64:
		if typed >= 0 {
			return typed, true
		}
	case json.Number:
		if parsed, err := typed.Int64(); err == nil && parsed >= 0 {
			return parsed, true
		}
	}
	return 0, false
}

func parseOpenWebUIStopSequences(raw any) []string {
	switch typed := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed != "" {
			return []string{trimmed}
		}
	case []any:
		out := make([]string, 0, min(len(typed), 4))
		for _, item := range typed {
			if len(out) >= 4 {
				break
			}
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	}
	return nil
}

func parsePositiveIntAny(raw any) int {
	switch v := raw.(type) {
	case float64:
		if v >= 1 && v <= 1e9 {
			return int(v)
		}
	case int:
		if v >= 1 {
			return v
		}
	case int64:
		if v >= 1 && v <= 1e9 {
			return int(v)
		}
	case json.Number:
		if parsed, err := v.Int64(); err == nil && parsed >= 1 && parsed <= 1e9 {
			return int(parsed)
		}
	}
	return 0
}

func marshalOpenWebUIAPIKeys(keys []openWebUIAPIKeyEntry) (string, error) {
	encoded, err := json.Marshal(openWebUIAPIKeysConfig{
		Strategy: "round_robin",
		Keys:     keys,
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func marshalStringMapJSON(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func dedupeTrimmedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		val := strings.TrimSpace(raw)
		if val == "" {
			continue
		}
		if _, exists := seen[val]; exists {
			continue
		}
		seen[val] = struct{}{}
		out = append(out, val)
	}
	return out
}

func disambiguateName(base string, used map[string]struct{}, maxLen int) string {
	name := textutil.TruncateTrimmed(base, maxLen)
	if name == "" {
		name = "OpenWebUI Upstream"
	}
	lower := strings.ToLower(name)
	if _, exists := used[lower]; !exists {
		used[lower] = struct{}{}
		return name
	}
	for suffix := 2; suffix < 1000; suffix++ {
		tag := fmt.Sprintf(" #%d", suffix)
		prefix := textutil.TruncateTrimmed(name, maxLen-len(tag))
		candidate := prefix + tag
		candLower := strings.ToLower(candidate)
		if _, exists := used[candLower]; !exists {
			used[candLower] = struct{}{}
			return candidate
		}
	}
	return name
}

func routePairKey(platformModelName string, upstreamModelName string) string {
	pm := strings.TrimSpace(platformModelName)
	um := strings.TrimSpace(upstreamModelName)
	if pm == "" || um == "" {
		return ""
	}
	return pm + "\x00" + um
}

func hasExistingRoute(routes map[string]struct{}, platformModelName string, upstreamModelName string) bool {
	if len(routes) == 0 {
		return false
	}
	_, ok := routes[routePairKey(platformModelName, upstreamModelName)]
	return ok
}

func isEmptyProtocolDefaultsJSON(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return trimmed == "" || trimmed == "{}"
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}

func (s *Service) writeOpenWebUILLMImportAudit(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	ip string,
	userAgent string,
	result *OpenWebUILLMImportResult,
) {
	if result == nil {
		return
	}
	s.auditService.Write(ctx, auditapp.WriteInput{
		RequestID:   requestID,
		ActorUserID: actorUserID,
		Action:      openWebUILLMAuditAction,
		Resource:    openWebUILLMAuditResource,
		ResourceID:  openWebUILLMImportSource,
		IP:          ip,
		UserAgent:   userAgent,
		Detail: map[string]any{
			"source":                          result.Source,
			"dedupe_field":                    result.DedupeField,
			"sync_remote_models":              result.SyncRemoteModels,
			"upstreams_scanned":               result.UpstreamsScanned,
			"upstreams_created":               result.UpstreamsCreated,
			"upstreams_matched":               result.UpstreamsMatched,
			"upstreams_skipped_invalid":       result.UpstreamsSkippedInvalid,
			"upstreams_missing_api_key":       result.UpstreamsMissingAPIKey,
			"upstreams_remote_synced":         result.UpstreamsRemoteSynced,
			"upstreams_remote_sync_failed":    result.UpstreamsRemoteSyncFailed,
			"models_scanned":                  result.ModelsScanned,
			"models_created":                  result.ModelsCreated,
			"models_matched":                  result.ModelsMatched,
			"models_skipped_invalid":          result.ModelsSkippedInvalid,
			"models_unbound":                  result.ModelsUnbound,
			"model_icons_uploaded":            result.ModelIconsUploaded,
			"display_groups_created":          result.DisplayGroupsCreated,
			"routes_created":                  result.RoutesCreated,
			"routes_matched":                  result.RoutesMatched,
			"groups_created":                  result.GroupsCreated,
			"model_permission_bindings_added": result.ModelPermissionBindingsAdded,
		},
	})
}
