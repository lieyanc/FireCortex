package admin

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"

	appchannel "github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

type openWebUILLMLoaderStub struct {
	data *repository.OpenWebUILLMData
	err  error
}

func (s openWebUILLMLoaderStub) LoadOpenWebUILLM(context.Context, string) (*repository.OpenWebUILLMData, error) {
	return s.data, s.err
}

type openWebUILLMChannelServiceFake struct {
	nextUpstreamID uint
	nextModelID    uint
	nextRouteID    uint

	upstreams          map[uint]appchannel.UpstreamView
	upstreamAPIKeys    map[uint]string
	models             map[uint]appchannel.ModelView
	modelsByName       map[string]uint
	routesByUpstreamID map[uint][]appchannel.UpstreamModelView

	remoteByUpstreamID map[uint][]string
	remoteByBaseURL    map[string][]string
	remoteErrByURL     map[string]error

	createUpstreamCalls int
	createModelCalls    int
	upsertRouteCalls    int
	remoteFetchCalls    int
}

func newOpenWebUILLMChannelServiceFake(
	initialUpstreams []appchannel.UpstreamView,
	initialModels []appchannel.ModelView,
	initialRoutes map[uint][]appchannel.UpstreamModelView,
) *openWebUILLMChannelServiceFake {
	fake := &openWebUILLMChannelServiceFake{
		nextUpstreamID:     1,
		nextModelID:        1,
		nextRouteID:        1,
		upstreams:          make(map[uint]appchannel.UpstreamView),
		upstreamAPIKeys:    make(map[uint]string),
		models:             make(map[uint]appchannel.ModelView),
		modelsByName:       make(map[string]uint),
		routesByUpstreamID: make(map[uint][]appchannel.UpstreamModelView),
		remoteByUpstreamID: make(map[uint][]string),
		remoteByBaseURL:    make(map[string][]string),
		remoteErrByURL:     make(map[string]error),
	}
	for _, up := range initialUpstreams {
		fake.upstreams[up.ID] = up
		if up.ID >= fake.nextUpstreamID {
			fake.nextUpstreamID = up.ID + 1
		}
	}
	for _, m := range initialModels {
		fake.models[m.ID] = m
		fake.modelsByName[m.PlatformModelName] = m.ID
		if m.ID >= fake.nextModelID {
			fake.nextModelID = m.ID + 1
		}
	}
	for uid, routes := range initialRoutes {
		fake.routesByUpstreamID[uid] = append([]appchannel.UpstreamModelView(nil), routes...)
		for _, r := range routes {
			if r.RouteID >= fake.nextRouteID {
				fake.nextRouteID = r.RouteID + 1
			}
		}
	}
	return fake
}

func (f *openWebUILLMChannelServiceFake) ListUpstreams(_ context.Context, page int, pageSize int, _ appchannel.ListUpstreamsInput) ([]appchannel.UpstreamView, int64, error) {
	all := make([]appchannel.UpstreamView, 0, len(f.upstreams))
	for _, item := range f.upstreams {
		all = append(all, item)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return slicePage(all, page, pageSize), int64(len(all)), nil
}

func (f *openWebUILLMChannelServiceFake) CreateUpstream(_ context.Context, input appchannel.CreateUpstreamInput) (*appchannel.UpstreamView, error) {
	f.createUpstreamCalls++
	id := f.nextUpstreamID
	f.nextUpstreamID++
	view := appchannel.UpstreamView{
		ID:          id,
		Name:        input.Name,
		BaseURL:     input.BaseURL,
		Compatible:  input.Compatible,
		Status:      input.Status,
		HeadersJSON: input.HeadersJSON,
	}
	f.upstreams[id] = view
	f.upstreamAPIKeys[id] = input.APIKeys
	return &view, nil
}

func (f *openWebUILLMChannelServiceFake) ListModels(_ context.Context, page int, pageSize int, _ appchannel.ListModelsInput) ([]appchannel.ModelView, int64, error) {
	all := make([]appchannel.ModelView, 0, len(f.models))
	for _, item := range f.models {
		all = append(all, item)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return slicePage(all, page, pageSize), int64(len(all)), nil
}

func (f *openWebUILLMChannelServiceFake) CreateModel(_ context.Context, input appchannel.CreateModelInput) (*appchannel.ModelView, error) {
	f.createModelCalls++
	if _, exists := f.modelsByName[input.PlatformModelName]; exists {
		return nil, appchannel.ErrDuplicatePlatformModelName
	}
	id := f.nextModelID
	f.nextModelID++
	view := appchannel.ModelView{
		ID:                id,
		PlatformModelName: input.PlatformModelName,
		Icon:              input.Icon,
		CapabilitiesJSON:  input.CapabilitiesJSON,
		SystemPrompt:      input.SystemPrompt,
		AccessScope:       input.AccessScope,
		Status:            input.Status,
		Description:       input.Description,
	}
	f.models[id] = view
	f.modelsByName[view.PlatformModelName] = id
	return &view, nil
}

func (f *openWebUILLMChannelServiceFake) ListUpstreamModels(_ context.Context, upstreamID uint, page int, pageSize int, _ appchannel.ListUpstreamModelsInput) ([]appchannel.UpstreamModelView, int64, error) {
	rows := f.routesByUpstreamID[upstreamID]
	return slicePage(rows, page, pageSize), int64(len(rows)), nil
}

func (f *openWebUILLMChannelServiceFake) UpsertUpstreamModel(_ context.Context, upstreamID uint, input appchannel.UpsertUpstreamModelInput) (*appchannel.UpstreamModelView, error) {
	f.upsertRouteCalls++
	modelID := f.modelsByName[input.PlatformModelName]
	routeID := f.nextRouteID
	f.nextRouteID++
	view := appchannel.UpstreamModelView{
		ID:                routeID,
		RouteID:           routeID,
		UpstreamID:        upstreamID,
		PlatformModelID:   modelID,
		PlatformModelName: input.PlatformModelName,
		UpstreamModelName: input.UpstreamModelName,
	}
	f.routesByUpstreamID[upstreamID] = append(f.routesByUpstreamID[upstreamID], view)
	return &view, nil
}

func (f *openWebUILLMChannelServiceFake) ListRemoteModels(_ context.Context, upstreamID uint) (*appchannel.UpstreamRemoteModelsData, error) {
	f.remoteFetchCalls++
	up := f.upstreams[upstreamID]
	if err := f.remoteErrByURL[up.BaseURL]; err != nil {
		return nil, err
	}
	ids := f.remoteByUpstreamID[upstreamID]
	items := make([]appchannel.UpstreamRemoteModelView, 0, len(ids))
	for _, id := range ids {
		items = append(items, appchannel.UpstreamRemoteModelView{UpstreamModelName: id})
	}
	return &appchannel.UpstreamRemoteModelsData{Total: len(items), Items: items}, nil
}

func (f *openWebUILLMChannelServiceFake) DiscoverRemoteModelIDs(_ context.Context, _ string, baseURL string, _ string, _ string) ([]string, error) {
	f.remoteFetchCalls++
	if err := f.remoteErrByURL[baseURL]; err != nil {
		return nil, err
	}
	return append([]string(nil), f.remoteByBaseURL[baseURL]...), nil
}

func slicePage[T any](items []T, page int, pageSize int) []T {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 500
	}
	start := (page - 1) * pageSize
	if start >= len(items) {
		return []T{}
	}
	end := min(start+pageSize, len(items))
	return items[start:end]
}

type statefulModelPermissionGroupRepoFake struct {
	*statefulPermissionGroupRepoFake
	modelManualGroups map[uint][]uint
	setModelCalls     int
}

func newStatefulModelPermissionGroupRepoFake(
	initial []domainchannel.PermissionGroup,
	modelGroups map[uint][]uint,
) *statefulModelPermissionGroupRepoFake {
	base := newStatefulPermissionGroupRepoFake(initial, nil)
	copied := make(map[uint][]uint, len(modelGroups))
	for mid, gids := range modelGroups {
		c := append([]uint(nil), gids...)
		sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
		copied[mid] = c
	}
	return &statefulModelPermissionGroupRepoFake{
		statefulPermissionGroupRepoFake: base,
		modelManualGroups:               copied,
	}
}

func (f *statefulModelPermissionGroupRepoFake) ListModelManualGroupIDs(_ context.Context, platformModelID uint) ([]uint, error) {
	return append([]uint(nil), f.modelManualGroups[platformModelID]...), nil
}

func (f *statefulModelPermissionGroupRepoFake) SetModelManualGroups(_ context.Context, platformModelID uint, groupIDs []uint) error {
	f.setModelCalls++
	c := append([]uint(nil), groupIDs...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	f.modelManualGroups[platformModelID] = c
	return nil
}

func TestImportOpenWebUILLMDryRunApplyAndIdempotent(t *testing.T) {
	t.Parallel()

	users := newOpenWebUIImportUserServiceStub(map[uint]domainuser.User{
		1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
	})
	channelFake := newOpenWebUILLMChannelServiceFake(
		[]appchannel.UpstreamView{
			{ID: 10, Name: "Existing OpenAI", BaseURL: "https://api.openai.com/v1", Compatible: "openai", Status: "active"},
		},
		[]appchannel.ModelView{
			{ID: 20, PlatformModelName: "gpt-4o", Status: "active"},
		},
		map[uint][]appchannel.UpstreamModelView{
			10: {
				{ID: 30, RouteID: 30, UpstreamID: 10, PlatformModelID: 20, PlatformModelName: "gpt-4o", UpstreamModelName: "gpt-4o"},
			},
		},
	)
	channelFake.remoteByUpstreamID[10] = []string{"gpt-4o", "gpt-4o-mini"}
	channelFake.remoteByBaseURL["https://openrouter.ai/api/v1"] = []string{"anthropic/claude-3.7-sonnet"}
	channelFake.remoteErrByURL["http://127.0.0.1:11434"] = errors.New("connection refused")

	groupRepo := newStatefulModelPermissionGroupRepoFake(
		[]domainchannel.PermissionGroup{
			{ID: 1, Name: "Default", IsDefault: true, RateMultiplierPercent: 100},
			{ID: 2, Name: "VIP", IsDefault: false, RateMultiplierPercent: 100},
		},
		map[uint][]uint{
			20: {1}, // gpt-4o 已经绑定默认组
		},
	)

	loader := openWebUILLMLoaderStub{
		data: &repository.OpenWebUILLMData{
			HasConfigTable:      true,
			HasModelTable:       true,
			HasAccessControlCol: true,
			Upstreams: []repository.OpenWebUIUpstreamRow{
				// 匹配已有上游 ID=10（忽略末尾 / 与 /v1 差异）
				{Provider: "openai", Index: 0, BaseURL: "https://api.openai.com/", APIKey: "sk-openai", Enabled: true},
				// 新建 OpenRouter 上游（带 prefix_id）
				{
					Provider: "openai",
					Index:    1,
					BaseURL:  "https://openrouter.ai/api/v1",
					APIKey:   "sk-or-1",
					Enabled:  true,
					PrefixID: "or",
					Headers:  map[string]string{"X-Title": "MyOpenWebUI"},
				},
				// 同 URL + 同 prefix_id 合并多 Key
				{
					Provider: "openai",
					Index:    2,
					BaseURL:  "https://openrouter.ai/api/v1/",
					APIKey:   "sk-or-2",
					Enabled:  true,
					PrefixID: "or",
				},
				// 本地 Ollama（无 Key 保持 active，显式 model_ids 白名单）
				{
					Provider: "ollama",
					Index:    0,
					BaseURL:  "http://127.0.0.1:11434",
					Enabled:  true,
					ModelIDs: []string{"llama3.2:latest"},
				},
				// 公网上游缺少 API Key -> 停用状态导入并告警
				{
					Provider: "openai",
					Index:    3,
					BaseURL:  "https://api.deepseek.com/v1",
					Enabled:  true,
					PrefixID: "ds",
					ModelIDs: []string{"deepseek-chat"},
				},
				// Azure 与非法 URL -> 跳过
				{Provider: "openai", Index: 4, BaseURL: "https://azure.example.com/openai", APIKey: "sk-az", Enabled: true, IsAzure: true},
				{Provider: "openai", Index: 5, BaseURL: "http://169.254.169.254/v1", APIKey: "sk-meta", Enabled: true},
			},
			Models: []repository.OpenWebUIModelRow{
				// 基础模型覆盖（已存在 gpt-4o，公开）
				{
					ID:               "gpt-4o",
					Name:             "GPT-4o",
					IsActive:         true,
					MetaJSON:         `{"description":"Flagship"}`,
					HasAccessControl: false, // NULL -> public
				},
				// 自定义预设模型（指向 gpt-4o，绑定 VIP 与新组 Engineering）
				{
					ID:                "code-expert",
					BaseModelID:       "gpt-4o",
					Name:              "Code Expert",
					IsActive:          true,
					MetaJSON:          `{"description":"Coding helper","profile_image_url":"https://cdn.example.com/coder.png"}`,
					ParamsJSON:        `{"system":"You are a senior engineer.","num_ctx":65536,"max_tokens":4096}`,
					AccessControlJSON: `{"read":{"group_ids":["g_vip","g_eng"]}}`,
					HasAccessControl:  true,
				},
				// 私有停用模型（指向 or.anthropic/claude-3.7-sonnet，不绑定权限组）
				{
					ID:                "private-claude",
					BaseModelID:       "or.anthropic/claude-3.7-sonnet",
					Name:              "Private Claude",
					IsActive:          false,
					MetaJSON:          `{"profile_image_url":"/static/favicon.png"}`,
					AccessControlJSON: `{}`,
					HasAccessControl:  true,
				},
				// 非法模型名（personal: 前缀）-> 跳过
				{
					ID:       "personal:secret",
					IsActive: true,
				},
			},
			Groups: []repository.OpenWebUIGroupRow{
				{SourceGroupID: "g_vip", Name: "vip", Description: "VIP users"},
				{SourceGroupID: "g_eng", Name: "Engineering", Description: "Eng team"},
			},
		},
	}

	service := NewService(users, auditServiceFake{})
	service.SetOpenWebUILLMLoader(loader)
	service.SetChannelService(channelFake)
	service.SetPermissionGroupRepo(groupRepo)

	// 1. DryRun 预览
	preview, err := service.ImportOpenWebUILLM(
		context.Background(),
		"req_preview",
		1,
		OpenWebUILLMImportInput{DSN: "postgres://localhost/owui", SyncRemoteModels: true, DryRun: true},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("dryRun ImportOpenWebUILLM error = %v", err)
	}
	if channelFake.createUpstreamCalls != 0 || channelFake.createModelCalls != 0 || channelFake.upsertRouteCalls != 0 || groupRepo.createCalls != 0 || groupRepo.setModelCalls != 0 {
		t.Fatalf("dryRun must not mutate channel or permission groups")
	}
	// Upstreams: 4 valid unique (OpenAI matched, OpenRouter created, Ollama created, DeepSeek created missing key) + 2 skipped invalid = 6 scanned
	if preview.UpstreamsScanned != 6 || preview.UpstreamsCreated != 3 || preview.UpstreamsMatched != 1 || preview.UpstreamsSkippedInvalid != 2 || preview.UpstreamsMissingAPIKey != 1 {
		t.Fatalf("unexpected preview upstream counts: %+v", preview)
	}
	// Remote sync: OpenAI ok, OpenRouter ok, Ollama failed; DeepSeek skipped (missing key) => synced=2, failed=1
	if preview.UpstreamsRemoteSynced != 2 || preview.UpstreamsRemoteSyncFailed != 1 {
		t.Fatalf("unexpected preview remote sync counts: %+v", preview)
	}
	// Models:
	// - gpt-4o (matched, public -> already has default group 1 => +0)
	// - code-expert (created, base gpt-4o -> route to OpenAI/gpt-4o, groups VIP + Engineering => +2)
	// - private-claude (created, base or.anthropic/claude-3.7-sonnet -> route to OpenRouter/anthropic/claude-3.7-sonnet, private => +0)
	// - gpt-4o-mini (created from OpenAI remote, route to OpenAI/gpt-4o-mini, public => +1)
	// - or.anthropic/claude-3.7-sonnet (created from OpenRouter remote, route to OpenRouter/anthropic/claude-3.7-sonnet, public => +1)
	// - llama3.2:latest (created from Ollama model_ids, route to Ollama/llama3.2:latest, public => +1)
	// - ds.deepseek-chat (created from DeepSeek model_ids, route to DeepSeek/deepseek-chat, public => +1)
	// + 1 invalid (personal:secret) => scanned=8, created=6, matched=1, skippedInvalid=1, unbound=0
	// Routes: 1 matched (gpt-4o->OpenAI), 6 created
	// Groups: Engineering created (1), total bindings added = 2 + 1 + 1 + 1 + 1 = 6
	if preview.ModelsScanned != 8 || preview.ModelsCreated != 6 || preview.ModelsMatched != 1 || preview.ModelsSkippedInvalid != 1 || preview.ModelsUnbound != 0 {
		t.Fatalf("unexpected preview model counts: %+v", preview)
	}
	if preview.RoutesCreated != 6 || preview.RoutesMatched != 1 {
		t.Fatalf("unexpected preview route counts: %+v", preview)
	}
	if preview.GroupsCreated != 1 || preview.ModelPermissionBindingsAdded != 6 {
		t.Fatalf("unexpected preview group counts: %+v", preview)
	}

	// 2. 真实导入：结果必须与 DryRun 预览完全一致
	applied, err := service.ImportOpenWebUILLM(
		context.Background(),
		"req_apply",
		1,
		OpenWebUILLMImportInput{DSN: "postgres://localhost/owui", SyncRemoteModels: true, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("apply ImportOpenWebUILLM error = %v", err)
	}
	if *applied != *preview {
		t.Fatalf("apply result differs from dryRun preview:\napply:   %+v\npreview: %+v", applied, preview)
	}

	// 验证 OpenRouter 上游属性（compatible=openrouter、合并双 Key、保留 Header）
	var openRouterUp appchannel.UpstreamView
	var deepSeekUp appchannel.UpstreamView
	for _, up := range channelFake.upstreams {
		switch up.BaseURL {
		case "https://openrouter.ai/api/v1":
			openRouterUp = up
		case "https://api.deepseek.com/v1":
			deepSeekUp = up
		}
	}
	if openRouterUp.ID == 0 || openRouterUp.Compatible != "openrouter" || openRouterUp.Status != "active" || !strings.Contains(openRouterUp.HeadersJSON, "MyOpenWebUI") {
		t.Fatalf("unexpected OpenRouter upstream: %+v", openRouterUp)
	}
	var parsedKeys openWebUIAPIKeysConfig
	if err := json.Unmarshal([]byte(channelFake.upstreamAPIKeys[openRouterUp.ID]), &parsedKeys); err != nil || len(parsedKeys.Keys) != 2 {
		t.Fatalf("expected 2 merged API keys on OpenRouter, got %q (err=%v)", channelFake.upstreamAPIKeys[openRouterUp.ID], err)
	}
	if deepSeekUp.ID == 0 || deepSeekUp.Status != "inactive" {
		t.Fatalf("expected missing-key DeepSeek upstream to be created inactive, got %+v", deepSeekUp)
	}

	// 验证自定义预设模型 code-expert 元数据与路由绑定
	codeExpertID := channelFake.modelsByName["code-expert"]
	codeExpert := channelFake.models[codeExpertID]
	if codeExpert.SystemPrompt != "You are a senior engineer." || codeExpert.Description != "Coding helper" || codeExpert.Icon != "https://cdn.example.com/coder.png" {
		t.Fatalf("unexpected code-expert metadata: %+v", codeExpert)
	}
	if !strings.Contains(codeExpert.CapabilitiesJSON, `"contextWindow":65536`) || !strings.Contains(codeExpert.CapabilitiesJSON, `"maxOutputTokens":4096`) {
		t.Fatalf("unexpected code-expert capabilities: %q", codeExpert.CapabilitiesJSON)
	}
	engGroup, ok := groupRepo.findNonDefaultByName("Engineering")
	if !ok {
		t.Fatalf("expected Engineering permission group to be created")
	}
	if !slices.Equal(groupRepo.modelManualGroups[codeExpertID], []uint{2, engGroup.ID}) {
		t.Fatalf("expected code-expert groups [2 %d], got %#v", engGroup.ID, groupRepo.modelManualGroups[codeExpertID])
	}

	// 验证私有模型 private-claude 忽略 /static/favicon.png、保持 inactive、无权限组绑定，但正确绑定到 OpenRouter 真实上游模型名
	privateID := channelFake.modelsByName["private-claude"]
	privateModel := channelFake.models[privateID]
	if privateModel.Status != "inactive" || privateModel.Icon != "" {
		t.Fatalf("unexpected private-claude model: %+v", privateModel)
	}
	if len(groupRepo.modelManualGroups[privateID]) != 0 {
		t.Fatalf("expected private-claude to have 0 permission groups, got %#v", groupRepo.modelManualGroups[privateID])
	}
	foundPrivateRoute := false
	for _, r := range channelFake.routesByUpstreamID[openRouterUp.ID] {
		if r.PlatformModelName == "private-claude" && r.UpstreamModelName == "anthropic/claude-3.7-sonnet" {
			foundPrivateRoute = true
		}
	}
	if !foundPrivateRoute {
		t.Fatalf("expected private-claude to bind OpenRouter upstream model anthropic/claude-3.7-sonnet, got %#v", channelFake.routesByUpstreamID[openRouterUp.ID])
	}

	// 3. 再次执行导入应完全幂等（0 新增、0 额外写操作）
	prevUpCalls, prevModelCalls, prevRouteCalls := channelFake.createUpstreamCalls, channelFake.createModelCalls, channelFake.upsertRouteCalls
	prevGroupCreates, prevGroupSets := groupRepo.createCalls, groupRepo.setModelCalls
	channelFake.remoteByUpstreamID[openRouterUp.ID] = []string{"anthropic/claude-3.7-sonnet"}

	rerun, err := service.ImportOpenWebUILLM(
		context.Background(),
		"req_rerun",
		1,
		OpenWebUILLMImportInput{DSN: "postgres://localhost/owui", SyncRemoteModels: true, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("rerun ImportOpenWebUILLM error = %v", err)
	}
	if rerun.UpstreamsCreated != 0 || rerun.UpstreamsMatched != 4 || rerun.ModelsCreated != 0 || rerun.ModelsMatched != 7 || rerun.RoutesCreated != 0 || rerun.RoutesMatched != 7 || rerun.GroupsCreated != 0 || rerun.ModelPermissionBindingsAdded != 0 {
		t.Fatalf("expected completely idempotent rerun, got %+v", rerun)
	}
	if channelFake.createUpstreamCalls != prevUpCalls || channelFake.createModelCalls != prevModelCalls || channelFake.upsertRouteCalls != prevRouteCalls || groupRepo.createCalls != prevGroupCreates || groupRepo.setModelCalls != prevGroupSets {
		t.Fatalf("idempotent rerun must not write to channel or permission group repos")
	}
}

func TestImportOpenWebUILLMOfflineAndAmbiguousUnboundModels(t *testing.T) {
	t.Parallel()

	users := newOpenWebUIImportUserServiceStub(map[uint]domainuser.User{
		1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
	})
	channelFake := newOpenWebUILLMChannelServiceFake(nil, nil, nil)
	groupRepo := newStatefulModelPermissionGroupRepoFake([]domainchannel.PermissionGroup{
		{ID: 1, Name: "Default", IsDefault: true, RateMultiplierPercent: 100},
	}, nil)

	loader := openWebUILLMLoaderStub{
		data: &repository.OpenWebUILLMData{
			HasConfigTable:      true,
			HasModelTable:       true,
			HasAccessGrantTable: true,
			Upstreams: []repository.OpenWebUIUpstreamRow{
				{Provider: "openai", Index: 0, BaseURL: "https://relay-a.example.com/v1", APIKey: "sk-a", Enabled: true},
				{Provider: "openai", Index: 1, BaseURL: "https://relay-b.example.com/v1", APIKey: "sk-b", Enabled: true},
			},
			Models: []repository.OpenWebUIModelRow{
				// 两个无前缀上游且离线不拉取远端模型 -> 模型创建但路由未绑定
				{
					ID:                 "gpt-4o",
					IsActive:           true,
					HasAccessGrantRows: true,
					PublicAccessGrant:  true,
				},
				// 仅 access_grant 表但无授权行 -> 私有模型不绑定默认权限组
				{
					ID:                 "secret-model",
					IsActive:           true,
					HasAccessGrantRows: false,
				},
			},
		},
	}

	service := NewService(users, auditServiceFake{})
	service.SetOpenWebUILLMLoader(loader)
	service.SetChannelService(channelFake)
	service.SetPermissionGroupRepo(groupRepo)

	result, err := service.ImportOpenWebUILLM(
		context.Background(),
		"req_offline",
		1,
		OpenWebUILLMImportInput{DSN: "postgres://localhost/owui", SyncRemoteModels: false, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("offline ImportOpenWebUILLM error = %v", err)
	}
	if channelFake.remoteFetchCalls != 0 {
		t.Fatalf("expected 0 remote fetch calls in offline mode, got %d", channelFake.remoteFetchCalls)
	}
	if result.UpstreamsCreated != 2 || result.ModelsCreated != 2 || result.ModelsUnbound != 2 || result.RoutesCreated != 0 || result.ModelPermissionBindingsAdded != 1 {
		t.Fatalf("unexpected offline import counts: %+v", result)
	}
	if len(groupRepo.modelManualGroups[channelFake.modelsByName["secret-model"]]) != 0 {
		t.Fatalf("expected secret-model without access_grant to remain private")
	}
}
