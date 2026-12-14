package mcp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	appmcp "github.com/lieyanc/FireCortex/backend/internal/application/mcp"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

type httpMCPRepoFake struct {
	repository.MCPRepository
	server domainmcp.Server
	tool   domainmcp.Tool
}

func (f *httpMCPRepoFake) CreateServer(_ context.Context, input repository.CreateMCPServerInput) (*domainmcp.Server, error) {
	f.server = domainmcp.Server{
		ID:                         1,
		Name:                       input.Name,
		BaseURL:                    input.BaseURL,
		HeadersJSON:                input.HeadersJSON,
		UserAssertionMode:          input.UserAssertionMode,
		UserAssertionAudience:      input.UserAssertionAudience,
		UserAssertionProviderSlugs: append([]string(nil), input.UserAssertionProviderSlugs...),
		RequestTimeoutMS:           input.RequestTimeoutMS,
		Status:                     input.Status,
	}
	cp := f.server
	return &cp, nil
}

func (f *httpMCPRepoFake) UpdateServer(_ context.Context, serverID uint, input repository.UpdateMCPServerInput) (*domainmcp.Server, error) {
	f.server.ID = serverID
	if input.Name != nil {
		f.server.Name = *input.Name
	}
	if input.BaseURL != nil {
		f.server.BaseURL = *input.BaseURL
	}
	if input.HeadersJSON != nil {
		f.server.HeadersJSON = *input.HeadersJSON
	}
	if input.UserAssertionMode != nil {
		f.server.UserAssertionMode = *input.UserAssertionMode
	}
	if input.UserAssertionAudience != nil {
		f.server.UserAssertionAudience = *input.UserAssertionAudience
	}
	if input.UserAssertionProviderSlugs != nil {
		f.server.UserAssertionProviderSlugs = append([]string(nil), (*input.UserAssertionProviderSlugs)...)
	}
	if input.RequestTimeoutMS != nil {
		f.server.RequestTimeoutMS = *input.RequestTimeoutMS
	}
	if input.Status != nil {
		f.server.Status = *input.Status
	}
	cp := f.server
	return &cp, nil
}

func (f *httpMCPRepoFake) UpdateTool(_ context.Context, toolID uint, input repository.UpdateMCPToolInput) (*domainmcp.Tool, error) {
	f.tool.ID = toolID
	if input.RequiresApproval != nil {
		f.tool.RequiresApproval = *input.RequiresApproval
	}
	cp := f.tool
	return &cp, nil
}

func TestJWKSAndAdminMCPDTOHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	seed := base64.StdEncoding.EncodeToString(priv.Seed())

	repo := &httpMCPRepoFake{tool: domainmcp.Tool{ID: 7, ServerID: 1, Name: "send_email", Status: "active"}}
	svc := appmcp.NewServiceWithRuntime(config.NewRuntime(config.Config{
		MCPUserAssertionEd25519PrivateKey: seed,
	}), repo, nil)
	module := NewModule(NewHandler(svc))

	router := gin.New()
	api := router.Group("/api/v1")
	module.RegisterPublicRoutes(api)
	module.RegisterRoutes(api)
	module.RegisterAdminRoutes(api.Group("/admin"))

	// Both public JWKS routes return raw RFC 7517 JSON usable to verify signed assertions.
	token, err := mcpauth.SignUserAssertionJWT(mcpauth.AssertionSignerConfig{
		Ed25519PrivateKey: seed,
	}, mcpauth.UserAssertionClaims{
		Audience: "https://campus-mcp.internal",
		UserID:   42,
		Role:     "user",
	})
	if err != nil {
		t.Fatalf("SignUserAssertionJWT: %v", err)
	}
	for _, path := range []string{"/api/v1/mcp/jwks.json", "/api/v1/.well-known/mcp-jwks.json"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("GET %s unexpected Cache-Control %q", path, got)
		}
		var jwks mcpauth.JWKS
		if err := json.Unmarshal(rec.Body.Bytes(), &jwks); err != nil {
			t.Fatalf("GET %s decode JWKS: %v", path, err)
		}
		if len(jwks.Keys) != 1 || jwks.Keys[0].Kty != "OKP" || jwks.Keys[0].Crv != "Ed25519" {
			t.Fatalf("GET %s unexpected JWKS: %#v", path, jwks)
		}
		if _, err := mcpauth.VerifyUserAssertionJWT(token, mcpauth.AssertionVerifyOptions{
			JWKS:             &jwks,
			ExpectedAudience: "https://campus-mcp.internal",
		}); err != nil {
			t.Fatalf("GET %s JWKS failed to verify signed token: %v", path, err)
		}
	}

	// Create server with Phase 0 fields.
	createBody := `{
		"name": "campus-mcp",
		"baseURL": "https://campus-mcp.internal/mcp",
		"userAssertionMode": "signed_jwt",
		"userAssertionAudience": "https://campus-mcp.internal",
		"userAssertionProviderSlugs": ["campus-oidc"],
		"requestTimeoutMS": 30000
	}`
	createRec := httptest.NewRecorder()
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/mcp/servers", bytes.NewBufferString(createBody))
	createReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST server status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createResp ServerDataResponseDoc
	if err := json.Unmarshal(createRec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gotServer := createResp.Data.Server
	if gotServer.UserAssertionMode != "signed_jwt" ||
		gotServer.UserAssertionAudience != "https://campus-mcp.internal" ||
		gotServer.RequestTimeoutMS != 30000 ||
		len(gotServer.UserAssertionProviderSlugs) != 1 || gotServer.UserAssertionProviderSlugs[0] != "campus-oidc" {
		t.Fatalf("unexpected created server DTO: %#v", gotServer)
	}

	// Invalid requestTimeoutMS returns 400.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/mcp/servers", bytes.NewBufferString(`{
		"name": "bad-timeout",
		"baseURL": "https://campus-mcp.internal/mcp",
		"requestTimeoutMS": 500
	}`))
	badReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid timeout, got %d body=%s", badRec.Code, badRec.Body.String())
	}

	// Update tool requiresApproval flag.
	toolRec := httptest.NewRecorder()
	toolReq := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/mcp/tools/7", bytes.NewBufferString(`{"requiresApproval":true}`))
	toolReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(toolRec, toolReq)
	if toolRec.Code != http.StatusOK {
		t.Fatalf("PATCH tool status=%d body=%s", toolRec.Code, toolRec.Body.String())
	}
	var toolResp ToolResponseDoc
	if err := json.Unmarshal(toolRec.Body.Bytes(), &toolResp); err != nil {
		t.Fatalf("decode tool response: %v", err)
	}
	if !toolResp.Data.RequiresApproval {
		t.Fatalf("expected requiresApproval=true in tool response, got %#v", toolResp.Data)
	}
}

func TestGetJWKSEmptyWhenEd25519Unconfigured(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc := appmcp.NewServiceWithRuntime(config.NewRuntime(config.Config{}), nil, nil)
	module := NewModule(NewHandler(svc))
	router := gin.New()
	module.RegisterPublicRoutes(router.Group("/api/v1"))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/mcp/jwks.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"keys":[]}` {
		t.Fatalf("expected {\"keys\":[]}, got %s", rec.Body.String())
	}
}
