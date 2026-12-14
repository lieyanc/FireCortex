package conversation

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
)

type userAssertionLookupStub struct {
	user          *domainuser.User
	userErr       error
	providers     []domainuser.IdentityProvider
	providersErr  error
	identities    map[uint][]domainuser.UserIdentity
	identitiesErr error
	getByIDCalls  int
	listIDCalls   int
	listProvCalls int
}

func (s *userAssertionLookupStub) GetByID(context.Context, uint) (*domainuser.User, error) {
	s.getByIDCalls++
	return s.user, s.userErr
}

func (s *userAssertionLookupStub) ListIdentityProviders(context.Context, bool) ([]domainuser.IdentityProvider, error) {
	s.listProvCalls++
	return s.providers, s.providersErr
}

func (s *userAssertionLookupStub) ListUserIdentitiesByUserIDs(context.Context, []uint) (map[uint][]domainuser.UserIdentity, error) {
	s.listIDCalls++
	return s.identities, s.identitiesErr
}

func generateAssertionSeed(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Seed())
}

func TestExecuteToolCallAttachesSignedJWTEdDSAAndFiltersProviders(t *testing.T) {
	seed := generateAssertionSeed(t)
	jwks, err := mcpauth.PublicJWKS(seed)
	if err != nil {
		t.Fatalf("PublicJWKS: %v", err)
	}

	client := &capturingMCPClient{output: "ok"}
	lookup := &userAssertionLookupStub{
		user: &domainuser.User{ID: 1024, Role: domainuser.RoleUser},
		providers: []domainuser.IdentityProvider{
			{ID: 10, Slug: "campus-oidc"},
			{ID: 20, Slug: "github"},
			{ID: 30, Slug: "corp-oauth"},
		},
		identities: map[uint][]domainuser.UserIdentity{
			1024: {
				{UserID: 1024, ProviderID: 10, ProviderSubject: "2023001234"},
				{UserID: 1024, ProviderID: 20, ProviderSubject: "gh-secret-user"},
				{UserID: 1024, ProviderID: 30, ProviderSubject: "corp-emp-99"},
			},
		},
	}
	svc := &Service{
		cfg: config.NewRuntime(config.Config{
			MCPUserAssertionEd25519PrivateKey: seed,
			MCPUserAssertionTTLSeconds:        90,
		}),
		mcpClient:     client,
		mcpUserLookup: lookup,
	}

	_, err = svc.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:         1024,
		ConversationID: 8842,
		RequestID:      "req_01JTEST",
		ToolName:       "campus.schedule",
		ArgumentsJSON:  `{}`,
		MCPConfig: &mcp.CallConfig{
			BaseURL: "https://campus-mcp.internal:8443/v1/mcp",
			Headers: map[string]string{
				"X-Static":                    "keep",
				"x-firecortex-user-assertion": "spoofed-value",
			},
		},
		UserAssertion: &mcpUserAssertionConfig{
			Mode:          domainmcp.UserAssertionModeSignedJWT,
			Audience:      "", // defaults to URL origin
			ProviderSlugs: []string{"campus-oidc"},
		},
	})
	if err != nil {
		t.Fatalf("executeToolCall failed: %v", err)
	}

	token := client.cfg.Headers[mcpauth.AssertionHeaderName]
	if token == "" || token == "spoofed-value" {
		t.Fatalf("expected freshly signed assertion header, got %q", token)
	}
	if _, leaked := client.cfg.Headers["x-firecortex-user-assertion"]; leaked {
		t.Fatalf("expected case-insensitive spoofed header to be stripped: %#v", client.cfg.Headers)
	}
	if client.cfg.Headers["X-Static"] != "keep" {
		t.Fatalf("static header lost: %#v", client.cfg.Headers)
	}

	claims, err := mcpauth.VerifyUserAssertionJWT(token, mcpauth.AssertionVerifyOptions{
		JWKS:             &jwks,
		ExpectedIssuer:   mcpauth.DefaultAssertionIssuer,
		ExpectedAudience: "https://campus-mcp.internal:8443",
	})
	if err != nil {
		t.Fatalf("VerifyUserAssertionJWT failed: %v", err)
	}
	if claims.UserID != 1024 || claims.Role != "user" || claims.ConversationID != 8842 || claims.RequestID != "req_01JTEST" || claims.JTI == "" {
		t.Fatalf("unexpected claims: %#v", claims)
	}
	if ttl := claims.ExpiresAt - claims.IssuedAt; ttl != 90 {
		t.Fatalf("expected configured TTL 90s, got %ds", ttl)
	}
	if len(claims.Identities) != 1 || claims.Identities[0].Provider != "campus-oidc" || claims.Identities[0].Subject != "2023001234" {
		t.Fatalf("expected strictly filtered identities without github/corp leakage, got %#v", claims.Identities)
	}
}

func TestExecuteToolCallSignedJWTHS256FallbackAndExplicitAudience(t *testing.T) {
	client := &capturingMCPClient{output: "ok", failures: 1}
	lookup := &userAssertionLookupStub{
		user: &domainuser.User{ID: 55, Role: domainuser.RoleAdmin},
	}
	svc := &Service{
		cfg: config.NewRuntime(config.Config{
			MCPUserContextSecret: "shared-hs256-secret",
			MCPToolRetryCount:    1,
		}),
		mcpClient:     client,
		mcpUserLookup: lookup,
	}

	_, err := svc.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:         55,
		ConversationID: 12,
		RequestID:      "req-hs",
		ToolName:       "admin.report",
		ArgumentsJSON:  `{}`,
		MCPConfig: &mcp.CallConfig{
			BaseURL: "https://mcp.internal/mcp",
		},
		UserAssertion: &mcpUserAssertionConfig{
			Mode:          domainmcp.UserAssertionModeSignedJWT,
			Audience:      "urn:custom:mcp-aud",
			ProviderSlugs: nil,
		},
	})
	if err != nil {
		t.Fatalf("executeToolCall failed: %v", err)
	}
	if len(client.attempts) != 2 {
		t.Fatalf("expected 2 attempts with retry, got %d", len(client.attempts))
	}
	// Empty provider allowlist must NOT query external identity tables.
	if lookup.getByIDCalls != 1 || lookup.listIDCalls != 0 || lookup.listProvCalls != 0 {
		t.Fatalf("unexpected lookup calls: getByID=%d listID=%d listProv=%d", lookup.getByIDCalls, lookup.listIDCalls, lookup.listProvCalls)
	}

	firstClaims, err := mcpauth.VerifyUserAssertionJWT(client.attempts[0][mcpauth.AssertionHeaderName], mcpauth.AssertionVerifyOptions{
		SharedSecret:     "shared-hs256-secret",
		ExpectedAudience: "urn:custom:mcp-aud",
	})
	if err != nil {
		t.Fatalf("verify attempt 1 failed: %v", err)
	}
	retryClaims, err := mcpauth.VerifyUserAssertionJWT(client.attempts[1][mcpauth.AssertionHeaderName], mcpauth.AssertionVerifyOptions{
		SharedSecret:     "shared-hs256-secret",
		ExpectedAudience: "urn:custom:mcp-aud",
	})
	if err != nil {
		t.Fatalf("verify retry failed: %v", err)
	}
	if firstClaims.JTI != retryClaims.JTI {
		t.Fatalf("expected retry to reuse jti %q, got %q", firstClaims.JTI, retryClaims.JTI)
	}
	if firstClaims.ExpiresAt-firstClaims.IssuedAt != int64(mcpauth.DefaultAssertionTTL/time.Second) {
		t.Fatalf("expected default 60s TTL, got %ds", firstClaims.ExpiresAt-firstClaims.IssuedAt)
	}
	if len(firstClaims.Identities) != 0 {
		t.Fatalf("expected empty identities when allowlist is empty, got %#v", firstClaims.Identities)
	}
}

func TestExecuteToolCallSignedJWTFailsClosedWhenSigningKeyMissingOrLookupFails(t *testing.T) {
	client := &capturingMCPClient{output: "ok"}
	lookup := &userAssertionLookupStub{
		user: &domainuser.User{ID: 1, Role: domainuser.RoleUser},
	}
	svc := &Service{
		cfg:           config.NewRuntime(config.Config{}),
		mcpClient:     client,
		mcpUserLookup: lookup,
	}

	_, err := svc.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:        1,
		ToolName:      "campus.grades",
		ArgumentsJSON: `{}`,
		MCPConfig:     &mcp.CallConfig{BaseURL: "https://campus-mcp.internal/mcp"},
		UserAssertion: &mcpUserAssertionConfig{Mode: domainmcp.UserAssertionModeSignedJWT},
	})
	if err == nil || !errors.Is(err, mcpauth.ErrAssertionSigningKeyMissing) {
		t.Fatalf("expected fail-closed ErrAssertionSigningKeyMissing, got %v", err)
	}
	if client.called {
		t.Fatal("MCP client must not be called when signing key is missing")
	}
	if lookup.getByIDCalls != 0 {
		t.Fatal("user lookup should not run when signing key is missing")
	}

	// Missing lookup must also fail closed.
	svcWithKeyNoLookup := &Service{
		cfg:       config.NewRuntime(config.Config{MCPUserContextSecret: "secret"}),
		mcpClient: client,
	}
	_, err = svcWithKeyNoLookup.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:        1,
		ToolName:      "campus.grades",
		ArgumentsJSON: `{}`,
		MCPConfig:     &mcp.CallConfig{BaseURL: "https://campus-mcp.internal/mcp"},
		UserAssertion: &mcpUserAssertionConfig{Mode: domainmcp.UserAssertionModeSignedJWT},
	})
	if err == nil || !strings.Contains(err.Error(), "identity lookup failed") {
		t.Fatalf("expected identity lookup failure, got %v", err)
	}
	if client.called {
		t.Fatal("MCP client must not be called when user lookup is unconfigured")
	}
}

func TestExecuteToolCallModeNoneSkipsLookupAndHeader(t *testing.T) {
	client := &capturingMCPClient{output: "ok"}
	lookup := &userAssertionLookupStub{
		userErr: errors.New("must not be called"),
	}
	svc := &Service{
		cfg:           config.NewRuntime(config.Config{MCPUserContextSecret: "secret"}),
		mcpClient:     client,
		mcpUserLookup: lookup,
	}

	callerHeaders := map[string]string{
		"X-Static":                    "keep",
		"x-firecortex-user-assertion": "spoofed-static",
	}
	_, err := svc.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:        1,
		ToolName:      "public.weather",
		ArgumentsJSON: `{}`,
		MCPConfig: &mcp.CallConfig{
			BaseURL: "https://public-mcp.example/mcp",
			Headers: callerHeaders,
		},
		UserAssertion: &mcpUserAssertionConfig{Mode: domainmcp.UserAssertionModeNone},
	})
	if err != nil {
		t.Fatalf("executeToolCall failed: %v", err)
	}
	if lookup.getByIDCalls != 0 || lookup.listIDCalls != 0 || lookup.listProvCalls != 0 {
		t.Fatalf("mode=none must never query user lookup: %+v", lookup)
	}
	for key := range client.cfg.Headers {
		if strings.EqualFold(key, mcpauth.AssertionHeaderName) {
			t.Fatalf("mode=none must strip reserved assertion header, got %#v", client.cfg.Headers)
		}
	}
	if client.cfg.Headers["X-Static"] != "keep" {
		t.Fatalf("static header lost: %#v", client.cfg.Headers)
	}
	if callerHeaders["x-firecortex-user-assertion"] != "spoofed-static" {
		t.Fatalf("caller headers map must not be mutated: %#v", callerHeaders)
	}

	// Nil UserAssertion must also strip reserved assertion header (even if populated via legacy template expansion).
	nilAssertionHeaders := map[string]string{
		"X-Static":                  "keep",
		mcpauth.AssertionHeaderName: mcpauth.TemplateSignedUserContext,
	}
	_, err = svc.executeToolCall(t.Context(), ExecuteToolInput{
		UserID:        1,
		ToolName:      "public.weather",
		ArgumentsJSON: `{}`,
		MCPConfig: &mcp.CallConfig{
			BaseURL: "https://public-mcp.example/mcp",
			Headers: nilAssertionHeaders,
		},
	})
	if err != nil {
		t.Fatalf("executeToolCall with nil UserAssertion failed: %v", err)
	}
	for key := range client.cfg.Headers {
		if strings.EqualFold(key, mcpauth.AssertionHeaderName) {
			t.Fatalf("nil UserAssertion must strip reserved assertion header, got %#v", client.cfg.Headers)
		}
	}
	if nilAssertionHeaders[mcpauth.AssertionHeaderName] != mcpauth.TemplateSignedUserContext {
		t.Fatalf("caller headers map must not be mutated: %#v", nilAssertionHeaders)
	}
}

func TestResolveSelectedToolRuntimeAppliesServerTimeoutAndAssertionSnapshot(t *testing.T) {
	svc := &Service{
		cfg: config.NewRuntime(config.Config{
			MCPEnable:             true,
			MCPToolTimeoutSeconds: 12,
		}),
		mcpRepo: selectedToolRuntimeMCPRepositoryStub{
			listToolsByIDs: func(context.Context, []uint) ([]domainmcp.Tool, error) {
				return []domainmcp.Tool{
					{ID: 1, ServerID: 10, Name: "slow_query", Status: "active", InputSchemaJSON: `{}`},
					{ID: 2, ServerID: 20, Name: "fast_query", Status: "active", InputSchemaJSON: `{}`},
				}, nil
			},
			getServer: func(_ context.Context, serverID uint) (*domainmcp.Server, error) {
				if serverID == 10 {
					return &domainmcp.Server{
						ID:                         10,
						Name:                       "campus",
						BaseURL:                    "https://campus-mcp.internal/mcp",
						Status:                     "active",
						UserAssertionMode:          domainmcp.UserAssertionModeSignedJWT,
						UserAssertionAudience:      "https://campus-mcp.internal",
						UserAssertionProviderSlugs: []string{"campus-oidc"},
						RequestTimeoutMS:           45000,
					}, nil
				}
				return &domainmcp.Server{
					ID:                20,
					Name:              "default",
					BaseURL:           "https://default-mcp.internal/mcp",
					Status:            "active",
					UserAssertionMode: domainmcp.UserAssertionModeNone,
					RequestTimeoutMS:  0,
				}, nil
			},
		},
	}

	rt, err := svc.resolveSelectedToolRuntime(t.Context(), []uint{1, 2})
	if err != nil {
		t.Fatalf("resolveSelectedToolRuntime failed: %v", err)
	}
	slow := rt.mcpBindings["slow_query"]
	if slow.Config.TimeoutMS != 45000 {
		t.Fatalf("expected server override timeout 45000ms, got %d", slow.Config.TimeoutMS)
	}
	if slow.UserAssertion.Mode != domainmcp.UserAssertionModeSignedJWT ||
		slow.UserAssertion.Audience != "https://campus-mcp.internal" ||
		len(slow.UserAssertion.ProviderSlugs) != 1 || slow.UserAssertion.ProviderSlugs[0] != "campus-oidc" {
		t.Fatalf("unexpected slow_query assertion config: %#v", slow.UserAssertion)
	}

	fast := rt.mcpBindings["fast_query"]
	if fast.Config.TimeoutMS != 12000 {
		t.Fatalf("expected fallback global timeout 12000ms, got %d", fast.Config.TimeoutMS)
	}
	if fast.UserAssertion.Mode != domainmcp.UserAssertionModeNone {
		t.Fatalf("expected fast_query assertion mode none, got %#v", fast.UserAssertion)
	}
}
