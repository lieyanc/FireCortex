package infra

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lieyanc/FireCortex/backend/internal/application/managedinfra"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/infra/dockermgr"
	"github.com/lieyanc/FireCortex/backend/internal/transport/http/middleware"
)

func TestInfraRoutesRequireSuperAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mgr := managedinfra.NewManager(managedinfra.ManagerDependencies{
		Runtime: config.NewRuntime(config.Config{ManagedDataDir: t.TempDir()}),
		HostOps: dockermgr.NewHostOps(),
	})
	mod := NewModule(NewHandler(mgr))

	runWithRole := func(role string) int {
		engine := gin.New()
		g := engine.Group("/api/v1/admin", func(c *gin.Context) {
			c.Set(middleware.ContextKeyUserID, uint(1))
			c.Set(middleware.ContextKeyUserRole, role)
			c.Next()
		})
		mod.RegisterAdminRoutes(g)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/infra/config", nil))
		return w.Code
	}

	if code := runWithRole(domainuser.RoleAdmin); code != http.StatusForbidden {
		t.Fatalf("expected non-superadmin admin to get 403, got %d", code)
	}
	if code := runWithRole(domainuser.RoleSuperAdmin); code != http.StatusOK {
		t.Fatalf("expected superadmin to get 200, got %d", code)
	}
}

func TestInfraConfigEndpointsNeverExposeSecrets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	const (
		jwtSecret    = "ultra-secret-jwt-token-0123456789abcdef"
		encKey       = "ultra-secret-data-encryption-key-012345"
		prevEncKey   = "ultra-secret-previous-encryption-key-01"
		dbPassword   = "ultra-secret-postgres-password-987654"
		redisPass    = "ultra-secret-redis-password-654321"
		s3Secret     = "ultra-secret-s3-secret-access-key-000"
		geoipToken   = "ultra-secret-geoip-api-token-111111"
		mcpSecret    = "ultra-secret-mcp-context-key-222222"
		sandboxToken = "ultra-secret-sandboxd-token-333333"
	)
	rawConfig := `{
  "app": {"env": "dev"},
  "security": {
    "jwt_secret": "` + jwtSecret + `",
    "mcp_user_context_secret": "` + mcpSecret + `",
    "data_encryption_key": "` + encKey + `",
    "data_encryption_keys_previous": ["` + prevEncKey + `"]
  },
  "database": {
    "driver": "postgres",
    "postgres": {"dsn": "postgres://firecortex:` + dbPassword + `@127.0.0.1:5432/firecortex?sslmode=disable"},
    "redis": {"addr": "127.0.0.1:6379", "password": "` + redisPass + `"}
  },
  "storage": {
    "backend": "local",
    "s3": {"secret_access_key": "` + s3Secret + `"}
  },
  "geoip": {"token": "` + geoipToken + `"},
  "agent_runtime": {"sandboxd_auth_token": "` + sandboxToken + `"}
}`
	if err := os.WriteFile(cfgPath, []byte(rawConfig), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	loaded, err := config.LoadFrom(cfgPath)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	mgr := managedinfra.NewManager(managedinfra.ManagerDependencies{
		Runtime: config.NewRuntime(loaded),
		HostOps: dockermgr.NewHostOps(),
	})
	mod := NewModule(NewHandler(mgr))
	engine := gin.New()
	g := engine.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, uint(1))
		c.Set(middleware.ContextKeyUserRole, domainuser.RoleSuperAdmin)
		c.Next()
	})
	mod.RegisterAdminRoutes(g)

	secrets := []string{
		jwtSecret, encKey, prevEncKey, dbPassword, redisPass, s3Secret, geoipToken, mcpSecret, sandboxToken,
	}

	assertNoSecrets := func(label string, body string) {
		t.Helper()
		for _, secret := range secrets {
			if strings.Contains(body, secret) {
				t.Fatalf("%s leaked secret %q in response body: %s", label, secret, body)
			}
		}
		if !strings.Contains(body, `"storageS3SecretConfigured":true`) {
			t.Fatalf("%s expected storageS3SecretConfigured=true, got: %s", label, body)
		}
	}

	getRec := httptest.NewRecorder()
	engine.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/infra/config", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /infra/config status = %d, body = %s", getRec.Code, getRec.Body.String())
	}
	assertNoSecrets("GET /infra/config", getRec.Body.String())

	patchBody := `{"updateChannel":"dev","storageS3SecretAccessKey":"rotated-s3-secret-444","restartNow":false}`
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/infra/config", bytes.NewBufferString(patchBody))
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	engine.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /infra/config status = %d, body = %s", patchRec.Code, patchRec.Body.String())
	}
	assertNoSecrets("PATCH /infra/config", patchRec.Body.String())
	if strings.Contains(patchRec.Body.String(), "rotated-s3-secret-444") {
		t.Fatalf("PATCH /infra/config echoed new S3 secret in response: %s", patchRec.Body.String())
	}
}
