package mcp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"reflect"
	"testing"

	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	portmcp "github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

type phase0MCPRepoFake struct {
	repository.MCPRepository
	server        *domainmcp.Server
	createdInput  repository.CreateMCPServerInput
	updatedInput  repository.UpdateMCPServerInput
	updatedToolIn repository.UpdateMCPToolInput
}

func (f *phase0MCPRepoFake) CreateServer(_ context.Context, input repository.CreateMCPServerInput) (*domainmcp.Server, error) {
	f.createdInput = input
	return &domainmcp.Server{
		ID:                         1,
		Name:                       input.Name,
		BaseURL:                    input.BaseURL,
		HeadersJSON:                input.HeadersJSON,
		UserAssertionMode:          input.UserAssertionMode,
		UserAssertionAudience:      input.UserAssertionAudience,
		UserAssertionProviderSlugs: append([]string(nil), input.UserAssertionProviderSlugs...),
		RequestTimeoutMS:           input.RequestTimeoutMS,
		Status:                     input.Status,
	}, nil
}

func (f *phase0MCPRepoFake) UpdateServer(_ context.Context, serverID uint, input repository.UpdateMCPServerInput) (*domainmcp.Server, error) {
	f.updatedInput = input
	return &domainmcp.Server{ID: serverID}, nil
}

func (f *phase0MCPRepoFake) GetServer(context.Context, uint) (*domainmcp.Server, error) {
	return f.server, nil
}

func (f *phase0MCPRepoFake) UpdateTool(_ context.Context, toolID uint, input repository.UpdateMCPToolInput) (*domainmcp.Tool, error) {
	f.updatedToolIn = input
	reqApproval := false
	if input.RequiresApproval != nil {
		reqApproval = *input.RequiresApproval
	}
	return &domainmcp.Tool{ID: toolID, RequiresApproval: reqApproval}, nil
}

func TestCreateAndUpdateServerValidatesPhase0Fields(t *testing.T) {
	repo := &phase0MCPRepoFake{}
	svc := NewServiceWithRuntime(config.NewRuntime(config.Config{}), repo, nil)

	mode := "SIGNED_JWT"
	aud := "https://campus-mcp.internal"
	slugs := []string{"Campus-OIDC", "campus-oidc", "library_oauth"}
	timeout := 45000
	created, err := svc.CreateServer(t.Context(), ServerInput{
		Name:                       "campus",
		BaseURL:                    "https://campus-mcp.internal/mcp",
		UserAssertionMode:          &mode,
		UserAssertionAudience:      &aud,
		UserAssertionProviderSlugs: &slugs,
		RequestTimeoutMS:           &timeout,
	})
	if err != nil {
		t.Fatalf("CreateServer failed: %v", err)
	}
	if created.UserAssertionMode != domainmcp.UserAssertionModeSignedJWT ||
		created.UserAssertionAudience != "https://campus-mcp.internal" ||
		created.RequestTimeoutMS != 45000 ||
		!reflect.DeepEqual(created.UserAssertionProviderSlugs, []string{"campus-oidc", "library_oauth"}) {
		t.Fatalf("unexpected created server: %#v", created)
	}

	// Partial update omitting Phase 0 fields keeps update pointers nil so existing config is preserved.
	if _, err := svc.UpdateServer(t.Context(), 1, ServerInput{
		Name:    "campus-renamed",
		BaseURL: "https://campus-mcp.internal/mcp",
		Status:  "active",
	}); err != nil {
		t.Fatalf("UpdateServer partial failed: %v", err)
	}
	if repo.updatedInput.UserAssertionMode != nil ||
		repo.updatedInput.UserAssertionAudience != nil ||
		repo.updatedInput.UserAssertionProviderSlugs != nil ||
		repo.updatedInput.RequestTimeoutMS != nil {
		t.Fatalf("partial update should not overwrite omitted fields: %#v", repo.updatedInput)
	}

	// Explicit validation errors.
	badMode := "jwt"
	if _, err := svc.CreateServer(t.Context(), ServerInput{
		Name:              "bad",
		BaseURL:           "https://campus-mcp.internal/mcp",
		UserAssertionMode: &badMode,
	}); !errors.Is(err, ErrInvalidServerUserAssertionMode) {
		t.Fatalf("expected ErrInvalidServerUserAssertionMode, got %v", err)
	}

	badAud := "https://campus mcp.internal"
	if _, err := svc.CreateServer(t.Context(), ServerInput{
		Name:                  "bad",
		BaseURL:               "https://campus-mcp.internal/mcp",
		UserAssertionAudience: &badAud,
	}); !errors.Is(err, ErrInvalidServerUserAssertionAudience) {
		t.Fatalf("expected ErrInvalidServerUserAssertionAudience, got %v", err)
	}

	for _, badSlugs := range [][]string{{""}, {"bad slug!"}, {"ok", "bad/slug"}} {
		slugsCopy := badSlugs
		if _, err := svc.CreateServer(t.Context(), ServerInput{
			Name:                       "bad",
			BaseURL:                    "https://campus-mcp.internal/mcp",
			UserAssertionProviderSlugs: &slugsCopy,
		}); !errors.Is(err, ErrInvalidServerUserAssertionProviders) {
			t.Fatalf("expected ErrInvalidServerUserAssertionProviders for %v, got %v", badSlugs, err)
		}
	}

	for _, badTimeout := range []int{-1, 1, 999, 600001} {
		timeoutCopy := badTimeout
		if _, err := svc.CreateServer(t.Context(), ServerInput{
			Name:             "bad",
			BaseURL:          "https://campus-mcp.internal/mcp",
			RequestTimeoutMS: &timeoutCopy,
		}); !errors.Is(err, ErrInvalidServerRequestTimeout) {
			t.Fatalf("expected ErrInvalidServerRequestTimeout for %d, got %v", badTimeout, err)
		}
	}

	// Boundary valid timeouts: 0, 1000, 600000.
	for _, validTimeout := range []int{0, 1000, 600000} {
		timeoutCopy := validTimeout
		if _, err := svc.CreateServer(t.Context(), ServerInput{
			Name:             "ok",
			BaseURL:          "https://campus-mcp.internal/mcp",
			RequestTimeoutMS: &timeoutCopy,
		}); err != nil {
			t.Fatalf("expected timeout %d to be valid, got %v", validTimeout, err)
		}
	}

	// Reserved X-FireCortex-User-Assertion header in static HeadersJSON must be rejected.
	if _, err := svc.CreateServer(t.Context(), ServerInput{
		Name:        "bad-header",
		BaseURL:     "https://campus-mcp.internal/mcp",
		HeadersJSON: `{"x-firecortex-user-assertion":"spoofed"}`,
	}); !errors.Is(err, ErrInvalidServerHeaders) {
		t.Fatalf("expected ErrInvalidServerHeaders for reserved assertion header, got %v", err)
	}
}

func TestUpdateToolPassesRequiresApproval(t *testing.T) {
	repo := &phase0MCPRepoFake{}
	svc := NewServiceWithRuntime(config.NewRuntime(config.Config{}), repo, nil)

	requiresApproval := true
	updated, err := svc.UpdateTool(t.Context(), 9, ToolInput{RequiresApproval: &requiresApproval})
	if err != nil {
		t.Fatalf("UpdateTool failed: %v", err)
	}
	if repo.updatedToolIn.RequiresApproval == nil || !*repo.updatedToolIn.RequiresApproval || !updated.RequiresApproval {
		t.Fatalf("expected RequiresApproval=true, repo=%#v tool=%#v", repo.updatedToolIn, updated)
	}
}

func TestSyncServerToolsHonorsServerTimeoutAndStripsUserAssertionHeader(t *testing.T) {
	client := &syncSecurityClient{err: errors.New("capture only")}
	repo := &phase0MCPRepoFake{
		server: &domainmcp.Server{
			ID:                1,
			BaseURL:           "https://campus-mcp.internal/mcp",
			HeadersJSON:       `{"X-Static":"ok","X-FireCortex-User-Assertion":"forged","X-FireCortex-User-Context":"` + mcpauth.TemplateSignedUserContext + `"}`,
			UserAssertionMode: domainmcp.UserAssertionModeSignedJWT,
			RequestTimeoutMS:  35000,
		},
	}
	svc := NewServiceWithRuntime(config.NewRuntime(config.Config{
		MCPToolTimeoutSeconds: 15,
		MCPUserContextSecret:  "secret",
	}), repo, client)

	_, _ = svc.SyncServerTools(t.Context(), SyncServerToolsInput{ServerID: 1})
	if client.cfg.TimeoutMS != 35000 {
		t.Fatalf("expected server timeout override 35000ms, got %d", client.cfg.TimeoutMS)
	}
	if len(client.cfg.Headers) != 1 || client.cfg.Headers["X-Static"] != "ok" {
		t.Fatalf("expected assertion and user-context headers stripped on sync, got %#v", client.cfg.Headers)
	}

	// When server RequestTimeoutMS == 0, fall back to global MCPToolTimeoutSeconds * 1000.
	repo.server.RequestTimeoutMS = 0
	client.cfg = portmcp.CallConfig{}
	_, _ = svc.SyncServerTools(t.Context(), SyncServerToolsInput{ServerID: 1})
	if client.cfg.TimeoutMS != 15000 {
		t.Fatalf("expected fallback global timeout 15000ms, got %d", client.cfg.TimeoutMS)
	}
}

func TestServicePublicJWKS(t *testing.T) {
	emptySvc := NewServiceWithRuntime(config.NewRuntime(config.Config{MCPUserContextSecret: "hs256-only"}), nil, nil)
	emptyJWKS, err := emptySvc.PublicJWKS()
	if err != nil {
		t.Fatalf("PublicJWKS (empty) failed: %v", err)
	}
	if len(emptyJWKS.Keys) != 0 {
		t.Fatalf("expected empty keys when Ed25519 unconfigured, got %#v", emptyJWKS.Keys)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	seed := base64.StdEncoding.EncodeToString(priv.Seed())
	edSvc := NewServiceWithRuntime(config.NewRuntime(config.Config{MCPUserAssertionEd25519PrivateKey: seed}), nil, nil)
	jwks, err := edSvc.PublicJWKS()
	if err != nil {
		t.Fatalf("PublicJWKS (ed25519) failed: %v", err)
	}
	if len(jwks.Keys) != 1 || jwks.Keys[0].Alg != mcpauth.AssertionAlgorithmEdDSA || jwks.Keys[0].Crv != "Ed25519" {
		t.Fatalf("unexpected Ed25519 JWKS: %#v", jwks)
	}
}
