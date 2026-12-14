package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appworkspace "github.com/lieyanc/FireCortex/backend/internal/application/workspace"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/token"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
	"go.uber.org/zap"
)

const testSecret = "workspace-http-test-jwt-secret"

type tenantScopedFakeWS struct {
	mu    sync.Mutex
	files map[uint]map[string][]byte
}

func newTenantScopedFakeWS() *tenantScopedFakeWS {
	return &tenantScopedFakeWS{files: make(map[uint]map[string][]byte)}
}

func (f *tenantScopedFakeWS) userMap(userID uint) map[string][]byte {
	if f.files[userID] == nil {
		f.files[userID] = make(map[string][]byte)
	}
	return f.files[userID]
}

func (f *tenantScopedFakeWS) ListEntries(_ context.Context, userID uint, path string, _ int) (*portworkspace.ListEntriesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.userMap(userID)
	entries := make([]portworkspace.Entry, 0, len(m))
	for p, data := range m {
		entries = append(entries, portworkspace.Entry{Name: p, Path: p, Size: int64(len(data)), ModTime: time.Now().UTC(), MimeType: "text/plain"})
	}
	return &portworkspace.ListEntriesResult{Path: path, Entries: entries}, nil
}

func (f *tenantScopedFakeWS) ReadFile(_ context.Context, userID uint, path string, offset int64, limit int64) (*portworkspace.ReadFileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.userMap(userID)[path]
	if !ok {
		return nil, portworkspace.ErrNotFound
	}
	return &portworkspace.ReadFileResult{
		Path:     path,
		Content:  append([]byte(nil), data...),
		Size:     int64(len(data)),
		Offset:   offset,
		MimeType: "text/plain",
		ModTime:  time.Now().UTC(),
	}, nil
}

func (f *tenantScopedFakeWS) WriteFile(_ context.Context, userID uint, path string, content []byte, _ bool) (*portworkspace.WriteFileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userMap(userID)[path] = append([]byte(nil), content...)
	return &portworkspace.WriteFileResult{Path: path, Size: int64(len(content)), ModTime: time.Now().UTC()}, nil
}

func (f *tenantScopedFakeWS) DeleteEntry(_ context.Context, userID uint, path string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.userMap(userID)
	if _, ok := m[path]; !ok {
		return portworkspace.ErrNotFound
	}
	delete(m, path)
	return nil
}

func (f *tenantScopedFakeWS) MoveEntry(_ context.Context, userID uint, src string, dst string) (*portworkspace.MoveEntryResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.userMap(userID)
	data, ok := m[src]
	if !ok {
		return nil, portworkspace.ErrNotFound
	}
	m[dst] = data
	delete(m, src)
	return &portworkspace.MoveEntryResult{Src: src, Dst: dst}, nil
}

func (f *tenantScopedFakeWS) SearchFiles(_ context.Context, userID uint, query string, _ string, _ int) (*portworkspace.SearchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var matches []portworkspace.SearchMatch
	for p, data := range f.userMap(userID) {
		if strings.Contains(string(data), query) {
			matches = append(matches, portworkspace.SearchMatch{Path: p, Line: 1, Snippet: string(data)})
		}
	}
	return &portworkspace.SearchResult{Matches: matches}, nil
}

func (f *tenantScopedFakeWS) GetQuota(_ context.Context, userID uint) (*portworkspace.Quota, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var used int64
	for _, data := range f.userMap(userID) {
		used += int64(len(data))
	}
	return &portworkspace.Quota{UsedBytes: used, MaxBytes: 1024 * 1024, UsedInodes: int64(len(f.userMap(userID))), MaxInodes: 1000}, nil
}

func issueTestToken(t *testing.T, userID uint) string {
	t.Helper()
	tok, err := token.GenerateWithClaims(token.GenerateClaimsInput{
		Secret:    testSecret,
		UserID:    userID,
		Username:  "user",
		Role:      domainuser.RoleUser,
		SessionID: "sess",
		TokenID:   "tok",
		TokenType: "access",
		TTL:       time.Minute,
	})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return tok
}

func TestWorkspaceHTTPEndpointsAndCrossTenantIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	runtimeCfg := config.NewRuntime(config.Config{
		JWTSecret:                    testSecret,
		AgentRuntimeEnabled:          true,
		AgentRuntimeSandboxdEndpoint: "unix:///tmp/mock.sock",
	})
	fakeWS := newTenantScopedFakeWS()
	svc := appworkspace.NewService(runtimeCfg, fakeWS, zap.NewNop())
	mod := NewModule(NewHandler(svc))

	engine := gin.New()
	api := engine.Group("/api/v1")
	api.Use(middleware.AuthMiddleware(testSecret, nil))
	mod.RegisterRoutes(api, middleware.NewFeatureGate(runtimeCfg))

	tok1 := issueTestToken(t, 1)
	tok2 := issueTestToken(t, 2)

	// 1. User 1 writes a file via JSON PUT.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspace/file", strings.NewReader(`{"path":"notes/hello.txt","content":"secret-for-user-1"}`))
	req.Header.Set("Authorization", "Bearer "+tok1)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Cross-tenant check: User 2 MUST NOT see User 1's file!
	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/file?path=notes/hello.txt", nil)
	req.Header.Set("Authorization", "Bearer "+tok2)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant GET file expected 404, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. User 1 reads file as JSON and as raw binary download=1.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/file?path=notes/hello.txt", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "secret-for-user-1") {
		t.Fatalf("GET file JSON status=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/file?path=notes/hello.txt&download=1", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "secret-for-user-1" || !strings.Contains(rec.Header().Get("Content-Disposition"), "hello.txt") {
		t.Fatalf("GET download status=%d cd=%q body=%q", rec.Code, rec.Header().Get("Content-Disposition"), rec.Body.String())
	}

	// 4. Multipart upload by User 1.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("path", "uploads/")
	part, _ := mw.CreateFormFile("file", "data.bin")
	_, _ = part.Write([]byte{0x01, 0x02, 0x03})
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/v1/workspace/upload", &mpBuf)
	req.Header.Set("Authorization", "Bearer "+tok1)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	var uploadResp struct {
		Data WorkspaceWriteFileResponse `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &uploadResp)
	if uploadResp.Data.Path != "uploads/data.bin" || uploadResp.Data.Size != 3 {
		t.Fatalf("unexpected upload resp: %+v", uploadResp.Data)
	}

	// 5. Base64 write, move, search, entries, quota, delete.
	b64 := base64.StdEncoding.EncodeToString([]byte("searchable text"))
	req = httptest.NewRequest(http.MethodPut, "/api/v1/workspace/file", strings.NewReader(`{"path":"a.txt","contentBase64":"`+b64+`"}`))
	req.Header.Set("Authorization", "Bearer "+tok1)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT base64 status=%d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/workspace/move", strings.NewReader(`{"src":"a.txt","dst":"b.txt"}`))
	req.Header.Set("Authorization", "Bearer "+tok1)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST move status=%d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/search?query=searchable", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "b.txt") {
		t.Fatalf("GET search status=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/quota", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"usedInodes":3`) {
		t.Fatalf("GET quota status=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/v1/workspace/entry?path=b.txt", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE entry status=%d body=%s", rec.Code, rec.Body.String())
	}
}
