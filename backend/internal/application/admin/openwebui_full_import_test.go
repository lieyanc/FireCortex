package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appannouncement "github.com/lieyanc/FireCortex/backend/internal/application/announcement"
	"github.com/lieyanc/FireCortex/backend/internal/application/billing"
	appchannel "github.com/lieyanc/FireCortex/backend/internal/application/channel"
	appmcp "github.com/lieyanc/FireCortex/backend/internal/application/mcp"
	apppersonalprovider "github.com/lieyanc/FireCortex/backend/internal/application/personalprovider"
	appsettings "github.com/lieyanc/FireCortex/backend/internal/application/settings"
	appupload "github.com/lieyanc/FireCortex/backend/internal/application/upload"
	domainannouncement "github.com/lieyanc/FireCortex/backend/internal/domain/announcement"
	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	domainconversation "github.com/lieyanc/FireCortex/backend/internal/domain/conversation"
	domainknowledgebase "github.com/lieyanc/FireCortex/backend/internal/domain/knowledgebase"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	domainmemory "github.com/lieyanc/FireCortex/backend/internal/domain/memory"
	domainpromptpreset "github.com/lieyanc/FireCortex/backend/internal/domain/promptpreset"
	domainskill "github.com/lieyanc/FireCortex/backend/internal/domain/skill"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"golang.org/x/crypto/bcrypt"
)

func makeTinyPNGDataURI(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// ── Fakes for workspace/system/full import tests ────────────────────────────

type fullOpenWebUILoaderFake struct {
	userRows  []repository.OpenWebUIUserRow
	groupRows []repository.OpenWebUIGroupRow
	llmData   *repository.OpenWebUILLMData
	chatData  *repository.OpenWebUIChatLoadResult
	workspace *repository.OpenWebUIWorkspaceData
	err       error
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUIRows(context.Context, string) ([]repository.OpenWebUIUserRow, error) {
	return f.userRows, f.err
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUIGroups(context.Context, string) ([]repository.OpenWebUIGroupRow, error) {
	return f.groupRows, f.err
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUILLM(context.Context, string) (*repository.OpenWebUILLMData, error) {
	return f.llmData, f.err
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUIChats(context.Context, string, *time.Time) (*repository.OpenWebUIChatLoadResult, error) {
	return f.chatData, f.err
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUIWorkspace(context.Context, string) (*repository.OpenWebUIWorkspaceData, error) {
	return f.workspace, f.err
}

func (f *fullOpenWebUILoaderFake) LoadOpenWebUIConversationExtras(context.Context, string) ([]repository.OpenWebUIFolderRow, []repository.OpenWebUIFeedbackRow, []repository.OpenWebUIFileRow, error) {
	if f.err != nil || f.workspace == nil {
		return nil, nil, nil, f.err
	}
	return f.workspace.Folders, f.workspace.Feedbacks, f.workspace.Files, nil
}

type fakeUserSettingsService struct {
	patches map[uint]map[string]string
}

func (f *fakeUserSettingsService) PatchSettings(_ context.Context, userID uint, patches map[string]string) (map[string]string, error) {
	if f.patches == nil {
		f.patches = make(map[uint]map[string]string)
	}
	cp := make(map[string]string, len(patches))
	for k, v := range patches {
		cp[k] = v
	}
	f.patches[userID] = cp
	return cp, nil
}

type fakePersonalProviderImporter struct {
	seen map[uint]map[string]struct{}
}

func (f *fakePersonalProviderImporter) ImportOpenWebUIProvider(_ context.Context, ownerUserID uint, input apppersonalprovider.OpenWebUIProviderImportInput, dryRun bool) (apppersonalprovider.OpenWebUIProviderImportOutcome, error) {
	baseURL := strings.ToLower(strings.TrimRight(strings.TrimSpace(input.BaseURL), "/"))
	if !strings.HasPrefix(baseURL, "https://") || strings.TrimSpace(input.APIKey) == "" {
		return apppersonalprovider.OpenWebUIProviderSkipped, nil
	}
	if f.seen == nil {
		f.seen = make(map[uint]map[string]struct{})
	}
	if f.seen[ownerUserID] == nil {
		f.seen[ownerUserID] = make(map[string]struct{})
	}
	if _, ok := f.seen[ownerUserID][baseURL]; ok {
		return apppersonalprovider.OpenWebUIProviderMatched, nil
	}
	if !dryRun {
		f.seen[ownerUserID][baseURL] = struct{}{}
	}
	return apppersonalprovider.OpenWebUIProviderCreated, nil
}

type fakeFileUploader struct {
	nextID  int
	uploads []appupload.UploadFileInput
}

func (f *fakeFileUploader) UploadFile(_ context.Context, input appupload.UploadFileInput) (*appupload.UploadFileResult, error) {
	data, _ := io.ReadAll(input.Reader)
	sum := sha256.Sum256(data)
	f.nextID++
	fileID := "file_ow_" + hex.EncodeToString(sum[:])[:16]
	f.uploads = append(f.uploads, input)
	return &appupload.UploadFileResult{
		File: domainconversation.FileObject{
			ID:           uint(f.nextID),
			FileID:       fileID,
			UserID:       input.UserID,
			Purpose:      input.Purpose,
			FileName:     input.FileName,
			MimeType:     input.MimeType,
			DetectedMIME: input.MimeType,
			SizeBytes:    int64(len(data)),
			SHA256:       hex.EncodeToString(sum[:]),
			StoragePath:  "uploads/" + fileID,
			Status:       "active",
		},
	}, nil
}

type fakeConversationProjectRepo struct {
	nextID   uint
	projects []domainconversation.ConversationProject
}

func (f *fakeConversationProjectRepo) ListConversationProjects(_ context.Context, userID uint, _ string) ([]domainconversation.ConversationProject, error) {
	out := make([]domainconversation.ConversationProject, 0)
	for _, p := range f.projects {
		if p.UserID == userID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeConversationProjectRepo) CreateConversationProject(_ context.Context, item *domainconversation.ConversationProject) error {
	f.nextID++
	item.ID = f.nextID
	f.projects = append(f.projects, *item)
	return nil
}

type fakePromptPresetRepo struct {
	nextID uint
	items  []domainpromptpreset.PromptPreset
}

func (f *fakePromptPresetRepo) ListPromptPresets(_ context.Context, filter repository.PromptPresetListFilter, offset int, limit int) ([]domainpromptpreset.PromptPreset, int64, error) {
	filtered := make([]domainpromptpreset.PromptPreset, 0)
	for _, it := range f.items {
		if filter.Scope != "" && it.Scope != filter.Scope {
			continue
		}
		if filter.OwnerUserID != nil && it.OwnerUserID != *filter.OwnerUserID {
			continue
		}
		filtered = append(filtered, it)
	}
	if offset >= len(filtered) {
		return nil, int64(len(filtered)), nil
	}
	end := min(offset+limit, len(filtered))
	return filtered[offset:end], int64(len(filtered)), nil
}

func (f *fakePromptPresetRepo) CreatePromptPreset(_ context.Context, item *domainpromptpreset.PromptPreset) (*domainpromptpreset.PromptPreset, error) {
	f.nextID++
	cp := *item
	cp.ID = f.nextID
	f.items = append(f.items, cp)
	return &cp, nil
}

type fakeSkillRepo struct {
	nextID uint
	items  []domainskill.Skill
}

func (f *fakeSkillRepo) ListSkills(_ context.Context, filter repository.SkillListFilter, offset int, limit int) ([]domainskill.Skill, int64, error) {
	filtered := make([]domainskill.Skill, 0)
	for _, it := range f.items {
		if filter.Scope != "" && it.Scope != filter.Scope {
			continue
		}
		if filter.OwnerUserID != nil && it.OwnerUserID != *filter.OwnerUserID {
			continue
		}
		filtered = append(filtered, it)
	}
	if offset >= len(filtered) {
		return nil, int64(len(filtered)), nil
	}
	end := min(offset+limit, len(filtered))
	return filtered[offset:end], int64(len(filtered)), nil
}

func (f *fakeSkillRepo) CreateSkill(_ context.Context, item *domainskill.Skill) (*domainskill.Skill, error) {
	f.nextID++
	cp := *item
	cp.ID = f.nextID
	f.items = append(f.items, cp)
	return &cp, nil
}

type fakeMemoryService struct {
	byUser map[uint][]domainmemory.UserMemory
}

func (f *fakeMemoryService) ListUserMemories(_ context.Context, userID uint) ([]domainmemory.UserMemory, error) {
	return append([]domainmemory.UserMemory(nil), f.byUser[userID]...), nil
}

func (f *fakeMemoryService) UpsertUserMemory(_ context.Context, userID uint, key string, value string, scope string, updatedBy string) error {
	if f.byUser == nil {
		f.byUser = make(map[uint][]domainmemory.UserMemory)
	}
	f.byUser[userID] = append(f.byUser[userID], domainmemory.UserMemory{
		UserID:    userID,
		MemoryKey: key,
		Value:     value,
		Scope:     scope,
		UpdatedBy: updatedBy,
	})
	return nil
}

type fakeKnowledgeBaseRepo struct {
	nextID      uint
	items       []domainknowledgebase.KnowledgeBase
	filesByKBID map[uint][]domainconversation.FileObject
	fileLookup  *fakeFileUploader
}

func (f *fakeKnowledgeBaseRepo) ListKnowledgeBases(_ context.Context, filter repository.KnowledgeBaseListFilter, offset int, limit int) ([]domainknowledgebase.KnowledgeBase, int64, error) {
	filtered := make([]domainknowledgebase.KnowledgeBase, 0)
	for _, kb := range f.items {
		if filter.Scope != "" && kb.Scope != filter.Scope {
			continue
		}
		if filter.OwnerUserID != nil && kb.OwnerUserID != *filter.OwnerUserID {
			continue
		}
		filtered = append(filtered, kb)
	}
	if offset >= len(filtered) {
		return nil, int64(len(filtered)), nil
	}
	end := min(offset+limit, len(filtered))
	return filtered[offset:end], int64(len(filtered)), nil
}

func (f *fakeKnowledgeBaseRepo) CreateKnowledgeBase(_ context.Context, item *domainknowledgebase.KnowledgeBase) (*domainknowledgebase.KnowledgeBase, error) {
	f.nextID++
	cp := *item
	cp.ID = f.nextID
	f.items = append(f.items, cp)
	return &cp, nil
}

func (f *fakeKnowledgeBaseRepo) ListKnowledgeBaseFiles(_ context.Context, knowledgeBaseID uint, offset int, limit int) ([]domainconversation.FileObject, int64, error) {
	files := f.filesByKBID[knowledgeBaseID]
	if offset >= len(files) {
		return nil, int64(len(files)), nil
	}
	end := min(offset+limit, len(files))
	return files[offset:end], int64(len(files)), nil
}

func (f *fakeKnowledgeBaseRepo) AddKnowledgeBaseFiles(_ context.Context, knowledgeBaseID uint, _ string, _ uint, _ uint, fileIDs []string) error {
	if f.filesByKBID == nil {
		f.filesByKBID = make(map[uint][]domainconversation.FileObject)
	}
	for _, fid := range fileIDs {
		obj := domainconversation.FileObject{FileID: fid}
		if f.fileLookup != nil {
			for _, u := range f.fileLookup.uploads {
				_ = u
			}
		}
		f.filesByKBID[knowledgeBaseID] = append(f.filesByKBID[knowledgeBaseID], obj)
	}
	return nil
}

type fakeMCPService struct {
	nextID  uint
	servers []domainmcp.Server
	synced  []uint
}

func (f *fakeMCPService) ListServers(context.Context) ([]domainmcp.Server, error) {
	return append([]domainmcp.Server(nil), f.servers...), nil
}

func (f *fakeMCPService) CreateServer(_ context.Context, input appmcp.ServerInput) (*domainmcp.Server, error) {
	f.nextID++
	srv := domainmcp.Server{
		ID:          f.nextID,
		Name:        input.Name,
		BaseURL:     input.BaseURL,
		HeadersJSON: input.HeadersJSON,
		Status:      input.Status,
	}
	f.servers = append(f.servers, srv)
	return &srv, nil
}

func (f *fakeMCPService) SyncServerTools(_ context.Context, input appmcp.SyncServerToolsInput) ([]domainmcp.Tool, error) {
	f.synced = append(f.synced, input.ServerID)
	return []domainmcp.Tool{{Name: "search"}, {Name: "fetch"}}, nil
}

type fakeAnnouncementService struct {
	nextID uint
	items  []domainannouncement.Announcement
}

func (f *fakeAnnouncementService) ListAdmin(_ context.Context, input appannouncement.ListInput) ([]domainannouncement.Announcement, int64, error) {
	if input.Page > 1 {
		return nil, int64(len(f.items)), nil
	}
	return append([]domainannouncement.Announcement(nil), f.items...), int64(len(f.items)), nil
}

func (f *fakeAnnouncementService) Create(_ context.Context, actorUserID uint, input appannouncement.WriteInput) (*domainannouncement.Announcement, error) {
	f.nextID++
	item := domainannouncement.Announcement{
		ID:              f.nextID,
		Title:           input.Title,
		ContentMarkdown: input.ContentMarkdown,
		Status:          input.Status,
		Type:            input.Type,
		Pinned:          input.Pinned,
		CreatedByUserID: actorUserID,
	}
	f.items = append(f.items, item)
	return &item, nil
}

type fakeSettingsService struct {
	values map[string]appsettings.SettingItem
}

func (f *fakeSettingsService) ListAll(context.Context) (map[string][]appsettings.SettingItem, error) {
	out := make(map[string][]appsettings.SettingItem)
	for fullKey, item := range f.values {
		ns, _, ok := strings.Cut(fullKey, ":")
		if !ok {
			continue
		}
		out[ns] = append(out[ns], item)
	}
	return out, nil
}

func (f *fakeSettingsService) BatchUpdate(_ context.Context, patches []appsettings.PatchItem) (map[string][]appsettings.SettingItem, error) {
	if f.values == nil {
		f.values = make(map[string]appsettings.SettingItem)
	}
	for _, p := range patches {
		full := p.Namespace + ":" + p.Key
		item := f.values[full]
		item.Key = p.Key
		item.Value = p.Value
		f.values[full] = item
	}
	return f.ListAll(context.Background())
}

type fakeRedemptionService struct {
	codes map[string]billing.RedemptionCodeInput
}

func (f *fakeRedemptionService) CreateRedemptionCodes(_ context.Context, _ uint, input billing.RedemptionCodeInput) ([]billing.RedemptionCodeView, error) {
	if f.codes == nil {
		f.codes = make(map[string]billing.RedemptionCodeInput)
	}
	code := strings.ToUpper(strings.TrimSpace(input.Code))
	if _, exists := f.codes[code]; exists {
		return nil, billing.ErrRedemptionCodeConflict
	}
	f.codes[code] = input
	return []billing.RedemptionCodeView{{Code: code}}, nil
}

type fakeFullChannelService struct {
	*openWebUILLMChannelServiceFake
	nextDisplayGroupID uint
	displayGroups      []appchannel.ModelDisplayGroupView
	uploadedIcons      int
}

func (f *fakeFullChannelService) UploadModelIconAsset(_ context.Context, _ uint, reader io.Reader) (*appchannel.ModelIconAssetUpload, error) {
	data, _ := io.ReadAll(reader)
	sum := sha256.Sum256(data)
	f.uploadedIcons++
	pubID := "ico_" + hex.EncodeToString(sum[:])[:32]
	return &appchannel.ModelIconAssetUpload{
		Ref:      "asset:" + pubID,
		PublicID: pubID,
	}, nil
}

func (f *fakeFullChannelService) ListModelDisplayGroups(_ context.Context, page int, _ int, _ string) ([]appchannel.ModelDisplayGroupView, int64, error) {
	if page > 1 {
		return nil, int64(len(f.displayGroups)), nil
	}
	return append([]appchannel.ModelDisplayGroupView(nil), f.displayGroups...), int64(len(f.displayGroups)), nil
}

func (f *fakeFullChannelService) CreateModelDisplayGroup(_ context.Context, input appchannel.CreateModelDisplayGroupInput) (*appchannel.ModelDisplayGroupView, error) {
	f.nextDisplayGroupID++
	view := appchannel.ModelDisplayGroupView{ID: f.nextDisplayGroupID, Name: input.Name}
	f.displayGroups = append(f.displayGroups, view)
	return &view, nil
}

type fakeFullUserService struct {
	*adminUserServiceFake
	nextID          uint
	importedRecords []repository.UserImportRecord
}

func (f *fakeFullUserService) ListUsersByLowerEmails(_ context.Context, emails []string) (map[string]domainuser.User, error) {
	out := make(map[string]domainuser.User)
	wanted := make(map[string]struct{}, len(emails))
	for _, e := range emails {
		wanted[strings.ToLower(strings.TrimSpace(e))] = struct{}{}
	}
	for _, u := range f.users {
		lower := strings.ToLower(strings.TrimSpace(u.Email))
		if _, ok := wanted[lower]; ok && lower != "" {
			out[lower] = u
		}
	}
	return out, nil
}

func (f *fakeFullUserService) ListAllUsernames(context.Context) ([]string, error) {
	out := make([]string, 0, len(f.users))
	for _, u := range f.users {
		out = append(out, u.Username)
	}
	return out, nil
}

func (f *fakeFullUserService) ImportUsersWithCredentialsAndBalances(_ context.Context, records []repository.UserImportRecord) ([]domainuser.User, error) {
	if f.nextID == 0 {
		for id := range f.users {
			if id >= f.nextID {
				f.nextID = id + 1
			}
		}
	}
	created := make([]domainuser.User, 0, len(records))
	for _, rec := range records {
		f.importedRecords = append(f.importedRecords, rec)
		u := rec.User
		u.ID = f.nextID
		f.nextID++
		f.users[u.ID] = u
		created = append(created, u)
	}
	return created, nil
}

func TestReadOpenWebUILocalFileBlocksTraversalAndOutsideSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	uploadsDir := filepath.Join(root, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "f1_notes.txt"), []byte("safe content"), 0o600); err != nil {
		t.Fatalf("write safe file: %v", err)
	}
	secretPath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("top secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(secretPath, filepath.Join(uploadsDir, "escape.txt")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	// Safe file succeeds via container-style absolute path fallback to uploads/<base>.
	data, _, ok := readOpenWebUILocalFile(root, "/app/backend/data/uploads/f1_notes.txt", "f1", "notes.txt", 1024)
	if !ok || string(data) != "safe content" {
		t.Fatalf("expected safe content, got ok=%v data=%q", ok, string(data))
	}

	// Path traversal blocked.
	if _, _, ok := readOpenWebUILocalFile(root, "../secret.txt", "", "", 1024); ok {
		t.Fatalf("expected path traversal to be blocked")
	}

	// Symlink escaping dataDir blocked.
	if _, _, ok := readOpenWebUILocalFile(root, "uploads/escape.txt", "", "", 1024); ok {
		t.Fatalf("expected outside symlink to be blocked")
	}
}

func TestImportOpenWebUIFullPipelineDryRunLiveAndIdempotent(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "uploads"), 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "uploads", "kb_file_1_spec.md"), []byte("# Architecture Spec"), 0o600); err != nil {
		t.Fatalf("write kb file: %v", err)
	}

	rawHash, err := bcrypt.GenerateFromPassword([]byte("Passw0rd!"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	phpStyleHash := "$2y$" + string(rawHash)[4:]
	pngURI := makeTinyPNGDataURI(t)
	authActive := true
	enableSignup := false
	enableDirect := true
	chunkSize := 1024
	topK := 6
	hybrid := true
	threshold := 0.5

	userSvc := &fakeFullUserService{
		adminUserServiceFake: newAdminUserServiceFake(map[uint]domainuser.User{
			1: {ID: 1, Username: "super", Email: "super@example.com", Role: domainuser.RoleSuperAdmin, Status: domainuser.StatusActive},
		}),
	}
	channelSvc := &fakeFullChannelService{
		openWebUILLMChannelServiceFake: newOpenWebUILLMChannelServiceFake(nil, nil, nil),
	}
	convRepo := &conversationImportRepoFake{}
	projectRepo := &fakeConversationProjectRepo{}
	userSettingsSvc := &fakeUserSettingsService{}
	personalProviderSvc := &fakePersonalProviderImporter{}
	fileUploader := &fakeFileUploader{}
	promptRepo := &fakePromptPresetRepo{}
	skillRepo := &fakeSkillRepo{}
	memorySvc := &fakeMemoryService{}
	kbRepo := &fakeKnowledgeBaseRepo{fileLookup: fileUploader}
	mcpSvc := &fakeMCPService{}
	annSvc := &fakeAnnouncementService{}
	settingsSvc := &fakeSettingsService{
		values: map[string]appsettings.SettingItem{
			"auth:email_registration_enabled": {Key: "email_registration_enabled", Value: "true"},
			"personal_provider:enabled":       {Key: "enabled", Value: "false"},
		},
	}
	refreshed := 0
	redemptionSvc := &fakeRedemptionService{}
	groupRepo := &permissionGroupRepoFake{
		groups: map[uint]domainchannel.PermissionGroup{
			1: {ID: 1, Name: "Default", IsDefault: true},
		},
	}

	loader := &fullOpenWebUILoaderFake{
		userRows: []repository.OpenWebUIUserRow{
			{
				PublicID:        "ow_u1",
				Username:        "alice",
				DisplayName:     "Alice",
				Email:           "alice@example.com",
				Role:            "admin",
				ProfileImageURL: pngURI,
				SettingsJSON:    `{"ui":{"theme":"dark","system":"Always answer concisely","ctrlEnterToSend":true,"widescreenMode":true,"directConnections":{"OPENAI_API_BASE_URLS":["https://api.example.com/v1"],"OPENAI_API_KEYS":["sk-user"],"OPENAI_API_CONFIGS":{"0":{"enable":true,"prefix_id":"MyKey"}}}}}`,
				PasswordHash:    phpStyleHash,
				AuthActive:      &authActive,
				Balance:         25,
				CreatedAtRaw:    "1700000000",
				LastActiveAtRaw: "1700001000",
			},
		},
		llmData: &repository.OpenWebUILLMData{
			HasConfigTable: true,
			HasModelTable:  true,
			Upstreams: []repository.OpenWebUIUpstreamRow{
				{Provider: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "sk-live", Enabled: true, ModelIDs: []string{"gpt-4o"}},
			},
			Models: []repository.OpenWebUIModelRow{
				{
					ID:         "gpt-4o",
					Name:       "GPT-4o",
					IsActive:   true,
					MetaJSON:   `{"profile_image_url":"` + pngURI + `","description":"Vision model","capabilities":{"vision":true},"tags":[{"name":"Flagship"}]}`,
					ParamsJSON: `{"num_ctx":128000,"max_tokens":4096,"temperature":0.7,"top_p":0.9,"reasoning_effort":"high"}`,
				},
			},
		},
		workspace: &repository.OpenWebUIWorkspaceData{
			Prompts: []repository.OpenWebUIPromptRow{
				{SourceID: "p1", Command: "/code-review", Title: "Code Review", Content: "Review carefully", IsActive: true},
				{SourceID: "p2", Command: "/my-note", UserEmail: "alice@example.com", Title: "My Note", Content: "Personal prompt", IsActive: true, HasAccessControlCol: true, HasAccessControl: true, AccessControlJSON: `{}`},
			},
			Skills: []repository.OpenWebUISkillRow{
				{SourceID: "go-expert", Name: "Go Expert", Description: "Go tips", Content: "# Go\nWrite tests.", IsActive: true},
			},
			Memories: []repository.OpenWebUIMemoryRow{
				{SourceID: "mem1", UserEmail: "alice@example.com", Content: "Prefers Go and PostgreSQL"},
			},
			KnowledgeBases: []repository.OpenWebUIKnowledgeRow{
				{SourceID: "kb1", Name: "Engineering", Description: "Team docs", FileIDs: []string{"kb_file_1", "kb_file_2"}},
			},
			Files: []repository.OpenWebUIFileRow{
				{SourceID: "kb_file_1", Filename: "spec.md", Path: "/app/backend/data/uploads/kb_file_1_spec.md", MetaJSON: `{"content_type":"text/markdown"}`},
				{SourceID: "kb_file_2", Filename: "handbook.pdf", DataJSON: `{"content":"Extracted handbook text from DB"}`, MetaJSON: `{"content_type":"application/pdf"}`},
			},
			Folders: []repository.OpenWebUIFolderRow{
				{SourceID: "fld_root", UserEmail: "alice@example.com", Name: "Work"},
				{SourceID: "fld_sub", ParentID: "fld_root", UserEmail: "alice@example.com", Name: "Migrations", DataJSON: `{"system_prompt":"Migration assistant","model_ids":["gpt-4o"]}`},
			},
			Feedbacks: []repository.OpenWebUIFeedbackRow{
				{SourceID: "fb1", DataJSON: `{"rating":1}`, MetaJSON: `{"chat_id":"c1","message_id":"a1"}`},
			},
			MCPServers: []repository.OpenWebUIMCPServerRow{
				{SourceID: "m1", Name: "Docs MCP", URL: "https://mcp.example.com/mcp", Type: "mcp", AuthType: "bearer", Key: "tok", Enabled: true},
				{SourceID: "m2", Name: "OpenAPI Tool", URL: "https://openapi.example.com", Type: "openapi", Enabled: true},
			},
			Banners: []repository.OpenWebUIBannerRow{
				{SourceID: "b1", Type: "warning", Title: "Notice", Content: "System upgrade soon", Dismissible: false},
			},
			SystemSettings: repository.OpenWebUISystemSettings{
				EnableSignup:            &enableSignup,
				EnableDirectConnections: &enableDirect,
				DefaultModels:           []string{"gpt-4o"},
				RAGChunkSize:            &chunkSize,
				RAGTopK:                 &topK,
				RAGHybridSearch:         &hybrid,
				RAGRelevanceThreshold:   &threshold,
			},
			RedemptionCodes: []repository.OpenWebUIRedemptionCodeRow{
				{Code: "OPENWEBUI-50", CreditValue: 50, IsRedeemed: false, ExpiresAtRaw: "2099-01-01T00:00:00Z", Description: "Gift"},
				{Code: "USED-10", CreditValue: 10, IsRedeemed: true},
			},
		},
		chatData: &repository.OpenWebUIChatLoadResult{
			TotalCount: 1,
			Rows: []repository.OpenWebUIChatRow{
				{
					SourceChatID: "c1",
					UserEmail:    "alice@example.com",
					Title:        "Migration Chat",
					FolderID:     "fld_sub",
					ShareID:      "share-abc",
					Pinned:       true,
					ChatJSON: `{
						"id":"c1",
						"history":{
							"currentId":"a1",
							"messages":{
								"u1":{"id":"u1","role":"user","content":[{"type":"text","text":"Check this image"},{"type":"image_url","image_url":{"url":"` + pngURI + `"}}],"files":[{"id":"kb_file_2","name":"handbook.pdf"}],"childrenIds":["a1"],"timestamp":1700000010},
								"a1":{"id":"a1","parentId":"u1","role":"assistant","content":"Looks great!","model":"gpt-4o","usage":{"prompt_tokens":100,"completion_tokens":40,"total_tokens":140},"sources":[{"source":{"id":"kb_file_2","name":"handbook.pdf"},"document":["Extracted handbook text"],"distances":[0.15]}],"timestamp":1700000020}
							}
						}
					}`,
					CreatedAtRaw: "1700000010",
					UpdatedAtRaw: "1700000020",
				},
			},
		},
	}

	svc := NewService(userSvc, &recordingAuditServiceFake{})
	svc.SetOpenWebUIRowLoader(loader)
	svc.SetOpenWebUIGroupLoader(loader)
	svc.SetOpenWebUILLMLoader(loader)
	svc.SetOpenWebUIChatLoader(loader)
	svc.SetOpenWebUIWorkspaceLoader(loader)
	svc.SetChannelService(channelSvc)
	svc.SetConversationImportRepo(convRepo)
	svc.SetConversationProjectRepo(projectRepo)
	svc.SetPermissionGroupRepo(groupRepo)
	svc.SetUserSettingsService(userSettingsSvc)
	svc.SetPersonalProviderImporter(personalProviderSvc)
	svc.SetFileUploader(fileUploader)
	svc.SetPromptPresetRepo(promptRepo)
	svc.SetSkillRepo(skillRepo)
	svc.SetMemoryService(memorySvc)
	svc.SetKnowledgeBaseRepo(kbRepo)
	svc.SetMCPService(mcpSvc)
	svc.SetAnnouncementService(annSvc)
	svc.SetSettingsService(settingsSvc, func(context.Context) error {
		refreshed++
		return nil
	})
	svc.SetRedemptionService(redemptionSvc)

	// 1. Unknown scope rejected.
	if _, err := svc.ImportOpenWebUI(context.Background(), "req_bad", 1, OpenWebUIFullImportInput{
		DSN:    "postgres://localhost/owui",
		Scopes: []string{"unknown_scope"},
	}, "127.0.0.1", "ua"); !errors.Is(err, ErrInvalidImportScope) {
		t.Fatalf("expected ErrInvalidImportScope, got %v", err)
	}

	// 2. DryRun writes nothing and computes accurate previews.
	dryRes, err := svc.ImportOpenWebUI(context.Background(), "req_dry", 1, OpenWebUIFullImportInput{
		DSN:              "postgres://localhost/owui",
		DataDir:          dataDir,
		CreditMultiplier: 1,
		SyncRemoteModels: false,
		SyncMCPTools:     true,
		DryRun:           true,
	}, "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("DryRun ImportOpenWebUI failed: %v", err)
	}
	if !dryRes.DryRun || dryRes.Users.Imported != 1 || dryRes.Users.PasswordsPreserved != 1 || dryRes.Users.UserSettingsImported != 1 || dryRes.Users.PersonalProvidersCreated != 1 {
		t.Fatalf("unexpected dryRun users summary: %+v", dryRes.Users)
	}
	if dryRes.LLM.ModelsCreated != 1 || dryRes.LLM.ModelIconsUploaded != 1 || dryRes.LLM.DisplayGroupsCreated != 1 {
		t.Fatalf("unexpected dryRun LLM summary: %+v", dryRes.LLM)
	}
	if dryRes.KnowledgeBases.KnowledgeCreated != 1 || dryRes.KnowledgeBases.FilesImported != 2 {
		t.Fatalf("unexpected dryRun KB summary: %+v", dryRes.KnowledgeBases)
	}
	if dryRes.MCPServers.Created != 1 || dryRes.MCPServers.Skipped != 1 {
		t.Fatalf("unexpected dryRun MCP summary: %+v", dryRes.MCPServers)
	}
	if dryRes.Announcements.Created != 1 || dryRes.RedemptionCodes.Created != 1 || dryRes.RedemptionCodes.Skipped != 1 {
		t.Fatalf("unexpected dryRun ann/redemption: ann=%+v red=%+v", dryRes.Announcements, dryRes.RedemptionCodes)
	}
	if len(userSvc.importedRecords) != 0 || len(convRepo.imported) != 0 || len(promptRepo.items) != 0 || refreshed != 0 {
		t.Fatalf("dryRun must not mutate persistence")
	}

	// 3. Real full import applies all 11 categories in dependency order.
	liveRes, err := svc.ImportOpenWebUI(context.Background(), "req_live", 1, OpenWebUIFullImportInput{
		DSN:              "postgres://localhost/owui",
		DataDir:          dataDir,
		CreditMultiplier: 1,
		SyncRemoteModels: false,
		SyncMCPTools:     true,
		DryRun:           false,
	}, "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("Live ImportOpenWebUI failed: %v", err)
	}

	// Verify users + bcrypt hash + role + settings + personal provider.
	if liveRes.Users.Imported != 1 || liveRes.Users.PasswordsPreserved != 1 || liveRes.Users.UserSettingsImported != 1 || liveRes.Users.PersonalProvidersCreated != 1 {
		t.Fatalf("unexpected live users summary: %+v", liveRes.Users)
	}
	if len(userSvc.importedRecords) != 1 || userSvc.importedRecords[0].User.Role != domainuser.RoleAdmin {
		t.Fatalf("expected admin role preserved, got %+v", userSvc.importedRecords)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(userSvc.importedRecords[0].Credential.PasswordHash), []byte("Passw0rd!")); err != nil {
		t.Fatalf("expected preserved bcrypt hash to validate password: %v", err)
	}

	// Verify LLM capabilities + icon + display group.
	if liveRes.LLM.ModelIconsUploaded != 1 || liveRes.LLM.DisplayGroupsCreated != 1 {
		t.Fatalf("unexpected live LLM summary: %+v", liveRes.LLM)
	}
	var createdModel appchannel.ModelView
	for _, m := range channelSvc.models {
		createdModel = m
	}
	var caps map[string]any
	if err := json.Unmarshal([]byte(createdModel.CapabilitiesJSON), &caps); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if _, hasModalities := caps["inputModalities"]; !hasModalities {
		t.Fatalf("expected vision inputModalities in capabilities: %s", createdModel.CapabilitiesJSON)
	}
	if _, hasDefaults := caps["defaultOptions"]; !hasDefaults {
		t.Fatalf("expected defaultOptions in capabilities: %s", createdModel.CapabilitiesJSON)
	}

	// Verify prompts, skills, memories, KBs, MCP, announcements, settings, redemption codes.
	if liveRes.Prompts.Created != 2 || liveRes.Skills.Created != 1 || liveRes.Memories.Created != 1 {
		t.Fatalf("unexpected workspace summaries: prompts=%+v skills=%+v memories=%+v", liveRes.Prompts, liveRes.Skills, liveRes.Memories)
	}
	if liveRes.KnowledgeBases.KnowledgeCreated != 1 || liveRes.KnowledgeBases.FilesImported != 2 {
		t.Fatalf("unexpected live KB summary: %+v", liveRes.KnowledgeBases)
	}
	if liveRes.MCPServers.Created != 1 || liveRes.MCPServers.ToolsSynced != 2 || len(mcpSvc.synced) != 1 {
		t.Fatalf("unexpected live MCP summary: %+v", liveRes.MCPServers)
	}
	if liveRes.Announcements.Created != 1 || annSvc.items[0].Type != domainannouncement.TypeWarning || !annSvc.items[0].Pinned {
		t.Fatalf("unexpected live announcements: %+v items=%+v", liveRes.Announcements, annSvc.items)
	}
	if liveRes.SystemSettings.Updated < 5 || refreshed != 1 {
		t.Fatalf("unexpected live settings: %+v refreshed=%d", liveRes.SystemSettings, refreshed)
	}
	if liveRes.RedemptionCodes.Created != 1 || liveRes.RedemptionCodes.Skipped != 1 {
		t.Fatalf("unexpected live redemption codes: %+v", liveRes.RedemptionCodes)
	}

	// Verify conversations + flattened projects + share + feedback + usage + knowledge sources + attachments.
	if liveRes.Conversations.Imported != 1 ||
		liveRes.Conversations.ProjectsCreated != 2 ||
		liveRes.Conversations.SharesCreated != 1 ||
		liveRes.Conversations.FeedbacksImported != 1 ||
		liveRes.Conversations.AttachmentsImported != 2 {
		t.Fatalf("unexpected live conversations summary: %+v", liveRes.Conversations)
	}
	if len(convRepo.imported) != 1 {
		t.Fatalf("expected 1 persisted conversation")
	}
	rec := convRepo.imported[0]
	if rec.Conversation.ProjectID == nil || *rec.Conversation.ProjectID == 0 {
		t.Fatalf("expected conversation linked to flattened folder project")
	}
	foundFlattened := false
	for _, p := range projectRepo.projects {
		if p.Name == "Work / Migrations" && p.SystemPrompt == "Migration assistant" && p.DefaultModel == "gpt-4o" {
			foundFlattened = true
		}
	}
	if !foundFlattened {
		t.Fatalf("expected flattened project 'Work / Migrations', got %+v", projectRepo.projects)
	}
	if rec.Share == nil || !strings.HasPrefix(rec.Share.ShareID, "ows") {
		t.Fatalf("expected active ConversationShare, got %+v", rec.Share)
	}
	if len(rec.Messages) != 2 || len(rec.Messages[0].Attachments) != 2 || rec.Messages[0].Message.Attachments == "" {
		t.Fatalf("expected 2 attachments + JSON snapshot on user message, got %+v", rec.Messages[0])
	}
	if rec.Messages[1].Feedback != "up" || rec.Messages[1].Message.TokenUsage != 140 || len(rec.Messages[1].Message.KnowledgeSources) != 1 {
		t.Fatalf("expected feedback/usage/sources on assistant message, got %+v", rec.Messages[1])
	}

	// 4. Idempotent second run matches everything without duplicating.
	convRepo.existingKeys = map[string]struct{}{rec.Conversation.SessionKey: {}}
	secondRes, err := svc.ImportOpenWebUI(context.Background(), "req_second", 1, OpenWebUIFullImportInput{
		DSN:              "postgres://localhost/owui",
		DataDir:          dataDir,
		CreditMultiplier: 1,
		SyncRemoteModels: false,
		DryRun:           false,
	}, "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("Second ImportOpenWebUI failed: %v", err)
	}
	if secondRes.Users.Imported != 0 || secondRes.Users.SkippedExistingEmail != 1 || secondRes.Users.PersonalProvidersMatched != 1 {
		t.Fatalf("expected idempotent users, got %+v", secondRes.Users)
	}
	if secondRes.Prompts.Created != 0 || secondRes.Prompts.Matched != 2 {
		t.Fatalf("expected idempotent prompts, got %+v", secondRes.Prompts)
	}
	if secondRes.Skills.Created != 0 || secondRes.Skills.Matched != 1 {
		t.Fatalf("expected idempotent skills, got %+v", secondRes.Skills)
	}
	if secondRes.Memories.Created != 0 || secondRes.Memories.Matched != 1 {
		t.Fatalf("expected idempotent memories, got %+v", secondRes.Memories)
	}
	if secondRes.MCPServers.Created != 0 || secondRes.MCPServers.Matched != 1 {
		t.Fatalf("expected idempotent MCP, got %+v", secondRes.MCPServers)
	}
	if secondRes.Announcements.Created != 0 || secondRes.Announcements.Matched != 1 {
		t.Fatalf("expected idempotent announcements, got %+v", secondRes.Announcements)
	}
	if secondRes.RedemptionCodes.Created != 0 || secondRes.RedemptionCodes.Matched != 1 {
		t.Fatalf("expected idempotent redemption codes, got %+v", secondRes.RedemptionCodes)
	}
	if secondRes.Conversations.Imported != 0 || secondRes.Conversations.SkippedExistingConversation != 1 || secondRes.Conversations.ProjectsMatched != 2 {
		t.Fatalf("expected idempotent conversations, got %+v", secondRes.Conversations)
	}
}
