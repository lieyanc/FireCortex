package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appadmin "github.com/lieyanc/FireCortex/backend/internal/application/admin"
	appchannel "github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

type handlerOpenWebUIUserServiceFake struct {
	*handlerUserServiceFake
	nextID uint
}

func (s *handlerOpenWebUIUserServiceFake) ListUsersByLowerEmails(_ context.Context, emails []string) (map[string]domainuser.User, error) {
	out := make(map[string]domainuser.User)
	wanted := make(map[string]struct{}, len(emails))
	for _, email := range emails {
		wanted[strings.ToLower(strings.TrimSpace(email))] = struct{}{}
	}
	for _, item := range s.users {
		lower := strings.ToLower(strings.TrimSpace(item.Email))
		if _, ok := wanted[lower]; ok && lower != "" {
			out[lower] = item
		}
	}
	return out, nil
}

func (s *handlerOpenWebUIUserServiceFake) ListAllUsernames(context.Context) ([]string, error) {
	out := make([]string, 0, len(s.users))
	for _, item := range s.users {
		out = append(out, item.Username)
	}
	return out, nil
}

func (s *handlerOpenWebUIUserServiceFake) ImportUsersWithCredentialsAndBalances(_ context.Context, records []repository.UserImportRecord) ([]domainuser.User, error) {
	if s.nextID == 0 {
		for id := range s.users {
			if id >= s.nextID {
				s.nextID = id + 1
			}
		}
	}
	created := make([]domainuser.User, 0, len(records))
	for _, record := range records {
		item := record.User
		item.ID = s.nextID
		s.nextID++
		s.users[item.ID] = item
		created = append(created, item)
	}
	return created, nil
}

type handlerOpenWebUIRowLoaderFake struct {
	rows   []repository.OpenWebUIUserRow
	groups []repository.OpenWebUIGroupRow
	err    error
}

func (f handlerOpenWebUIRowLoaderFake) LoadOpenWebUIRows(context.Context, string) ([]repository.OpenWebUIUserRow, error) {
	return f.rows, f.err
}

func (f handlerOpenWebUIRowLoaderFake) LoadOpenWebUIGroups(context.Context, string) ([]repository.OpenWebUIGroupRow, error) {
	return f.groups, f.err
}

type handlerPermissionGroupRepoFake struct {
	nextID    uint
	groups    map[uint]domainchannel.PermissionGroup
	usersByID map[uint][]uint
}

func (f *handlerPermissionGroupRepoFake) ListPermissionGroups(context.Context) ([]domainchannel.PermissionGroup, error) {
	out := make([]domainchannel.PermissionGroup, 0, len(f.groups))
	for _, item := range f.groups {
		out = append(out, item)
	}
	return out, nil
}

func (f *handlerPermissionGroupRepoFake) GetPermissionGroup(_ context.Context, id uint) (*domainchannel.PermissionGroup, error) {
	item, ok := f.groups[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &item, nil
}

func (f *handlerPermissionGroupRepoFake) CreatePermissionGroup(_ context.Context, item *domainchannel.PermissionGroup) error {
	if f.nextID == 0 {
		f.nextID = 1
	}
	created := *item
	created.ID = f.nextID
	f.nextID++
	f.groups[created.ID] = created
	*item = created
	return nil
}

func (f *handlerPermissionGroupRepoFake) UpdatePermissionGroup(context.Context, uint, string, string, int) (*domainchannel.PermissionGroup, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) DeletePermissionGroup(context.Context, uint) error {
	return nil
}

func (f *handlerPermissionGroupRepoFake) GetPermissionGroupDeleteSummary(context.Context, uint) (domainchannel.PermissionGroupDeleteSummary, error) {
	return domainchannel.PermissionGroupDeleteSummary{}, nil
}

func (f *handlerPermissionGroupRepoFake) ListGroupModelIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) ListGroupModelRules(context.Context, uint) ([]domainchannel.PermissionGroupModelRule, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) SetGroupModelAccess(context.Context, uint, []uint, []domainchannel.PermissionGroupModelRule) error {
	return nil
}

func (f *handlerPermissionGroupRepoFake) ListModelManualGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) ListModelRuleGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) ListModelGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *handlerPermissionGroupRepoFake) SetModelManualGroups(context.Context, uint, []uint) error {
	return nil
}

func (f *handlerPermissionGroupRepoFake) ListGroupUserIDs(_ context.Context, groupID uint) ([]uint, error) {
	return append([]uint(nil), f.usersByID[groupID]...), nil
}

func (f *handlerPermissionGroupRepoFake) SetGroupUsers(_ context.Context, groupID uint, userIDs []uint) error {
	f.usersByID[groupID] = append([]uint(nil), userIDs...)
	return nil
}

type handlerOpenWebUIChatLoaderFake struct {
	result *repository.OpenWebUIChatLoadResult
	err    error
}

func (f handlerOpenWebUIChatLoaderFake) LoadOpenWebUIChats(context.Context, string, *time.Time) (*repository.OpenWebUIChatLoadResult, error) {
	return f.result, f.err
}

type handlerConversationImportRepoFake struct {
	imported []repository.ConversationImportRecord
}

func (f *handlerConversationImportRepoFake) ListExistingConversationSessionKeys(context.Context, []string) (map[string]struct{}, error) {
	return map[string]struct{}{}, nil
}

func (f *handlerConversationImportRepoFake) ImportConversation(_ context.Context, record repository.ConversationImportRecord) error {
	f.imported = append(f.imported, record)
	return nil
}

func newOpenWebUIConversationImportTestRouter(
	loaderErr error,
	chatResult *repository.OpenWebUIChatLoadResult,
	repo *handlerConversationImportRepoFake,
) *gin.Engine {
	gin.SetMode(gin.TestMode)
	users := &handlerOpenWebUIUserServiceFake{
		handlerUserServiceFake: &handlerUserServiceFake{
			users: map[uint]domainuser.User{
				1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
				2: {ID: 2, Username: "alice", Email: "alice@example.com", Role: domainuser.RoleUser},
			},
		},
	}
	service := appadmin.NewService(users, handlerAuditServiceFake{})
	service.SetOpenWebUIChatLoader(handlerOpenWebUIChatLoaderFake{result: chatResult, err: loaderErr})
	service.SetConversationImportRepo(repo)
	handler := NewHandler(service)

	router := gin.New()
	router.POST("/admin/conversations/import/openwebui", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyRequestID, "req_test")
		handler.ImportOpenWebUIConversations(c)
	})
	return router
}

func TestImportOpenWebUIConversationsValidationErrors(t *testing.T) {
	t.Parallel()

	router := newOpenWebUIConversationImportTestRouter(repository.ErrInvalidInput, nil, &handlerConversationImportRepoFake{})

	cases := []struct {
		name      string
		body      string
		wantError string
	}{
		{
			name:      "non-positive recentDays",
			body:      `{"dsn":"postgres://localhost/owui","recentDays":0}`,
			wantError: "request.invalid_import_recent_days",
		},
		{
			name:      "excessive recentDays",
			body:      `{"dsn":"postgres://localhost/owui","recentDays":36501}`,
			wantError: "request.invalid_import_recent_days",
		},
		{
			name:      "invalid dsn",
			body:      `{"dsn":"bad-dsn","recentDays":7}`,
			wantError: "request.invalid_import_dsn",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/admin/conversations/import/openwebui", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantError) {
				t.Fatalf("expected error %q in body=%s", tc.wantError, rec.Body.String())
			}
		})
	}
}

func TestImportOpenWebUIConversationsDryRunAndImport(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Unix()
	repo := &handlerConversationImportRepoFake{}
	router := newOpenWebUIConversationImportTestRouter(nil, &repository.OpenWebUIChatLoadResult{
		TotalCount: 1,
		Rows: []repository.OpenWebUIChatRow{
			{
				SourceChatID: "c1",
				UserEmail:    "alice@example.com",
				Title:        "HTTP Import Test",
				ChatJSON:     `{"id":"c1","messages":[{"id":"m1","role":"user","content":"Hello"},{"id":"m2","role":"assistant","content":"Hi"}]}`,
				CreatedAtRaw: strings.TrimSpace(time.Unix(now, 0).UTC().Format(time.RFC3339)),
				UpdatedAtRaw: strings.TrimSpace(time.Unix(now, 0).UTC().Format(time.RFC3339)),
			},
		},
	}, repo)

	// Dry run
	previewReq := httptest.NewRequest(
		http.MethodPost,
		"/admin/conversations/import/openwebui",
		strings.NewReader(`{"dsn":"postgres://localhost/owui","recentDays":7,"dryRun":true}`),
	)
	previewReq.Header.Set("Content-Type", "application/json")
	previewRec := httptest.NewRecorder()
	router.ServeHTTP(previewRec, previewReq)

	if previewRec.Code != http.StatusOK {
		t.Fatalf("dryRun expected 200, got %d body=%s", previewRec.Code, previewRec.Body.String())
	}
	if len(repo.imported) != 0 {
		t.Fatalf("dryRun must not import records, got %d", len(repo.imported))
	}

	// Real import
	applyReq := httptest.NewRequest(
		http.MethodPost,
		"/admin/conversations/import/openwebui",
		strings.NewReader(`{"dsn":"postgres://localhost/owui","recentDays":7,"dryRun":false}`),
	)
	applyReq.Header.Set("Content-Type", "application/json")
	applyRec := httptest.NewRecorder()
	router.ServeHTTP(applyRec, applyReq)

	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply expected 200, got %d body=%s", applyRec.Code, applyRec.Body.String())
	}
	var body struct {
		Data ImportOpenWebUIConversationsResponse `json:"data"`
	}
	if err := json.Unmarshal(applyRec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if body.Data.Imported != 1 || body.Data.ImportedMessages != 2 || body.Data.RecentDays == nil || *body.Data.RecentDays != 7 {
		t.Fatalf("unexpected response data: %+v", body.Data)
	}
	if len(repo.imported) != 1 {
		t.Fatalf("expected 1 persisted conversation, got %d", len(repo.imported))
	}
}

func TestImportOpenWebUIUsersWithPermissionGroupsHTTP(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	users := &handlerOpenWebUIUserServiceFake{
		handlerUserServiceFake: &handlerUserServiceFake{
			users: map[uint]domainuser.User{
				1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
				2: {ID: 2, Username: "alice", Email: "alice@example.com", Role: domainuser.RoleUser},
			},
		},
	}
	groupRepo := &handlerPermissionGroupRepoFake{
		nextID: 3,
		groups: map[uint]domainchannel.PermissionGroup{
			1: {ID: 1, Name: "Default", IsDefault: true},
			2: {ID: 2, Name: "VIP", IsDefault: false},
		},
		usersByID: map[uint][]uint{},
	}
	loader := handlerOpenWebUIRowLoaderFake{
		rows: []repository.OpenWebUIUserRow{
			{PublicID: "ow_alice", Username: "ow_alice", DisplayName: "Alice", Email: "alice@example.com", Balance: 5},
			{PublicID: "ow_bob", Username: "ow_bob", DisplayName: "Bob", Email: "bob@example.com", Balance: 10},
		},
		groups: []repository.OpenWebUIGroupRow{
			{SourceGroupID: "g1", Name: "VIP", MemberUserIDs: []string{"ow_alice", "ow_bob"}},
			{SourceGroupID: "g2", Name: "TeamA", Description: "Team A", MemberUserIDs: []string{"ow_bob"}},
		},
	}

	service := appadmin.NewService(users, handlerAuditServiceFake{})
	service.SetOpenWebUIRowLoader(loader)
	service.SetOpenWebUIGroupLoader(loader)
	service.SetPermissionGroupRepo(groupRepo)
	handler := NewHandler(service)

	router := gin.New()
	router.POST("/admin/users/import/openwebui", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyRequestID, "req_users_import")
		handler.ImportOpenWebUIUsers(c)
	})

	previewReq := httptest.NewRequest(
		http.MethodPost,
		"/admin/users/import/openwebui",
		strings.NewReader(`{"dsn":"postgres://localhost/owui","creditMultiplier":1,"dryRun":true}`),
	)
	previewReq.Header.Set("Content-Type", "application/json")
	previewRec := httptest.NewRecorder()
	router.ServeHTTP(previewRec, previewReq)
	if previewRec.Code != http.StatusOK {
		t.Fatalf("dryRun expected 200, got %d body=%s", previewRec.Code, previewRec.Body.String())
	}

	applyReq := httptest.NewRequest(
		http.MethodPost,
		"/admin/users/import/openwebui",
		strings.NewReader(`{"dsn":"postgres://localhost/owui","creditMultiplier":1,"dryRun":false}`),
	)
	applyReq.Header.Set("Content-Type", "application/json")
	applyRec := httptest.NewRecorder()
	router.ServeHTTP(applyRec, applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply expected 200, got %d body=%s", applyRec.Code, applyRec.Body.String())
	}

	var body struct {
		Data ImportOpenWebUIUsersResponse `json:"data"`
	}
	if err := json.Unmarshal(applyRec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if body.Data.Imported != 1 ||
		body.Data.SkippedExistingEmail != 1 ||
		body.Data.GroupsScanned != 2 ||
		body.Data.GroupsCreated != 1 ||
		body.Data.GroupsMatched != 1 ||
		body.Data.GroupMembersAdded != 3 {
		t.Fatalf("unexpected HTTP import response: %+v", body.Data)
	}
}

type handlerOpenWebUILLMLoaderFake struct {
	data *repository.OpenWebUILLMData
	err  error
}

func (f handlerOpenWebUILLMLoaderFake) LoadOpenWebUILLM(context.Context, string) (*repository.OpenWebUILLMData, error) {
	return f.data, f.err
}

type handlerOpenWebUILLMChannelServiceFake struct {
	nextUpstreamID uint
	nextModelID    uint
	upstreams      []appchannel.UpstreamView
	models         []appchannel.ModelView
	routes         map[uint][]appchannel.UpstreamModelView
}

func (f *handlerOpenWebUILLMChannelServiceFake) ListUpstreams(context.Context, int, int, appchannel.ListUpstreamsInput) ([]appchannel.UpstreamView, int64, error) {
	return f.upstreams, int64(len(f.upstreams)), nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) CreateUpstream(_ context.Context, input appchannel.CreateUpstreamInput) (*appchannel.UpstreamView, error) {
	f.nextUpstreamID++
	item := appchannel.UpstreamView{ID: f.nextUpstreamID, Name: input.Name, BaseURL: input.BaseURL, Compatible: input.Compatible, Status: input.Status}
	f.upstreams = append(f.upstreams, item)
	return &item, nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) ListModels(context.Context, int, int, appchannel.ListModelsInput) ([]appchannel.ModelView, int64, error) {
	return f.models, int64(len(f.models)), nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) CreateModel(_ context.Context, input appchannel.CreateModelInput) (*appchannel.ModelView, error) {
	f.nextModelID++
	item := appchannel.ModelView{ID: f.nextModelID, PlatformModelName: input.PlatformModelName, Status: input.Status}
	f.models = append(f.models, item)
	return &item, nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) ListUpstreamModels(_ context.Context, upstreamID uint, _ int, _ int, _ appchannel.ListUpstreamModelsInput) ([]appchannel.UpstreamModelView, int64, error) {
	items := f.routes[upstreamID]
	return items, int64(len(items)), nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) UpsertUpstreamModel(_ context.Context, upstreamID uint, input appchannel.UpsertUpstreamModelInput) (*appchannel.UpstreamModelView, error) {
	item := appchannel.UpstreamModelView{ID: 1, RouteID: 1, UpstreamID: upstreamID, PlatformModelName: input.PlatformModelName, UpstreamModelName: input.UpstreamModelName}
	if f.routes == nil {
		f.routes = make(map[uint][]appchannel.UpstreamModelView)
	}
	f.routes[upstreamID] = append(f.routes[upstreamID], item)
	return &item, nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) ListRemoteModels(context.Context, uint) (*appchannel.UpstreamRemoteModelsData, error) {
	return &appchannel.UpstreamRemoteModelsData{}, nil
}

func (f *handlerOpenWebUILLMChannelServiceFake) DiscoverRemoteModelIDs(context.Context, string, string, string, string) ([]string, error) {
	return []string{"gpt-4o"}, nil
}

func TestImportOpenWebUILLMHTTP(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	users := &handlerOpenWebUIUserServiceFake{
		handlerUserServiceFake: &handlerUserServiceFake{
			users: map[uint]domainuser.User{
				1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
			},
		},
	}
	channelFake := &handlerOpenWebUILLMChannelServiceFake{}
	groupRepo := &handlerPermissionGroupRepoFake{
		nextID: 2,
		groups: map[uint]domainchannel.PermissionGroup{
			1: {ID: 1, Name: "Default", IsDefault: true},
		},
		usersByID: map[uint][]uint{},
	}

	service := appadmin.NewService(users, handlerAuditServiceFake{})
	service.SetOpenWebUILLMLoader(handlerOpenWebUILLMLoaderFake{
		data: &repository.OpenWebUILLMData{
			HasConfigTable: true,
			Upstreams: []repository.OpenWebUIUpstreamRow{
				{Provider: "openai", Index: 0, BaseURL: "https://api.openai.com/v1", APIKey: "sk-test", Enabled: true},
			},
		},
	})
	service.SetChannelService(channelFake)
	service.SetPermissionGroupRepo(groupRepo)
	handler := NewHandler(service)

	router := gin.New()
	router.POST("/admin/llm/import/openwebui", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyRequestID, "req_llm_import")
		handler.ImportOpenWebUILLM(c)
	})

	// 1. 缺省 syncRemoteModels 应默认为 true，DryRun 不落库。
	previewReq := httptest.NewRequest(http.MethodPost, "/admin/llm/import/openwebui", strings.NewReader(`{"dsn":"postgres://localhost/owui","dryRun":true}`))
	previewReq.Header.Set("Content-Type", "application/json")
	previewRec := httptest.NewRecorder()
	router.ServeHTTP(previewRec, previewReq)
	if previewRec.Code != http.StatusOK {
		t.Fatalf("dryRun expected 200, got %d body=%s", previewRec.Code, previewRec.Body.String())
	}
	var previewBody struct {
		Data ImportOpenWebUILLMResponse `json:"data"`
	}
	if err := json.Unmarshal(previewRec.Body.Bytes(), &previewBody); err != nil {
		t.Fatalf("unmarshal dryRun response: %v", err)
	}
	if !previewBody.Data.SyncRemoteModels || previewBody.Data.UpstreamsCreated != 1 || previewBody.Data.ModelsCreated != 1 || previewBody.Data.RoutesCreated != 1 {
		t.Fatalf("unexpected dryRun HTTP response: %+v", previewBody.Data)
	}
	if len(channelFake.upstreams) != 0 || len(channelFake.models) != 0 {
		t.Fatalf("dryRun must not persist upstreams or models")
	}

	// 2. 真实导入写入上游、模型与路由。
	applyReq := httptest.NewRequest(http.MethodPost, "/admin/llm/import/openwebui", strings.NewReader(`{"dsn":"postgres://localhost/owui","syncRemoteModels":true,"dryRun":false}`))
	applyReq.Header.Set("Content-Type", "application/json")
	applyRec := httptest.NewRecorder()
	router.ServeHTTP(applyRec, applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply expected 200, got %d body=%s", applyRec.Code, applyRec.Body.String())
	}
	if len(channelFake.upstreams) != 1 || len(channelFake.models) != 1 {
		t.Fatalf("expected 1 persisted upstream and 1 persisted model, got %d / %d", len(channelFake.upstreams), len(channelFake.models))
	}

	// 3. 无效 DSN 返回 400。
	badService := appadmin.NewService(users, handlerAuditServiceFake{})
	badService.SetOpenWebUILLMLoader(handlerOpenWebUILLMLoaderFake{err: repository.ErrInvalidInput})
	badService.SetChannelService(channelFake)
	badHandler := NewHandler(badService)
	badRouter := gin.New()
	badRouter.POST("/admin/llm/import/openwebui", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyRequestID, "req_llm_bad")
		badHandler.ImportOpenWebUILLM(c)
	})
	badReq := httptest.NewRequest(http.MethodPost, "/admin/llm/import/openwebui", strings.NewReader(`{"dsn":"invalid","dryRun":true}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	badRouter.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid dsn expected 400, got %d body=%s", badRec.Code, badRec.Body.String())
	}
}

type handlerOpenWebUIWorkspaceLoaderFake struct {
	data *repository.OpenWebUIWorkspaceData
	err  error
}

func (f handlerOpenWebUIWorkspaceLoaderFake) LoadOpenWebUIWorkspace(context.Context, string) (*repository.OpenWebUIWorkspaceData, error) {
	return f.data, f.err
}

func TestImportOpenWebUIFullHTTP(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	users := &handlerOpenWebUIUserServiceFake{
		handlerUserServiceFake: &handlerUserServiceFake{
			users: map[uint]domainuser.User{
				1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
			},
		},
	}

	service := appadmin.NewService(users, handlerAuditServiceFake{})
	service.SetOpenWebUIWorkspaceLoader(handlerOpenWebUIWorkspaceLoaderFake{
		data: &repository.OpenWebUIWorkspaceData{
			Banners: []repository.OpenWebUIBannerRow{
				{SourceID: "b1", Type: "info", Title: "Hello", Content: "Migrated banner", Dismissible: true},
			},
		},
	})
	handler := NewHandler(service)

	router := gin.New()
	router.POST("/admin/openwebui/import", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyRequestID, "req_full_import")
		handler.ImportOpenWebUI(c)
	})

	// 1. Invalid scope returns 400.
	badScopeReq := httptest.NewRequest(http.MethodPost, "/admin/openwebui/import", strings.NewReader(`{"dsn":"postgres://localhost/owui","scopes":["nope"],"dryRun":true}`))
	badScopeReq.Header.Set("Content-Type", "application/json")
	badScopeRec := httptest.NewRecorder()
	router.ServeHTTP(badScopeRec, badScopeReq)
	if badScopeRec.Code != http.StatusBadRequest || !strings.Contains(badScopeRec.Body.String(), "request.invalid_import_scope") {
		t.Fatalf("expected 400 invalid_import_scope, got %d body=%s", badScopeRec.Code, badScopeRec.Body.String())
	}

	// 2. Valid dryRun returns 200 with structured scopes response.
	okReq := httptest.NewRequest(http.MethodPost, "/admin/openwebui/import", strings.NewReader(`{"dsn":"postgres://localhost/owui","scopes":["announcements"],"dryRun":true}`))
	okReq.Header.Set("Content-Type", "application/json")
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", okRec.Code, okRec.Body.String())
	}
	var body struct {
		Data ImportOpenWebUIResponse `json:"data"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !body.Data.DryRun || len(body.Data.Scopes) != 1 || body.Data.Scopes[0] != "announcements" || body.Data.Announcements == nil || body.Data.Announcements.Scanned != 1 {
		t.Fatalf("unexpected full import HTTP response: %+v", body.Data)
	}
}
