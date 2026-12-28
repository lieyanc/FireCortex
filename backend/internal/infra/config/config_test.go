package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	sharedsecurity "github.com/lieyanc/FireCortex/backend/internal/shared/security"
)

func TestLoadDefaultsUseBootstrapAdmin(t *testing.T) {
	cleanupConfigEnv(t)
	chdir(t, t.TempDir())

	cfg := mustLoad(t)
	if cfg.Env != "prod" {
		t.Fatalf("expected default env prod, got %q", cfg.Env)
	}
	if cfg.AdminUsername != defaultAdminUsername {
		t.Fatalf("expected default admin username %q, got %q", defaultAdminUsername, cfg.AdminUsername)
	}
	if cfg.AdminDisplayName != defaultAdminDisplayName {
		t.Fatalf("expected default admin display name %q, got %q", defaultAdminDisplayName, cfg.AdminDisplayName)
	}
	if cfg.FileFullContextMaxBytes != DefaultFileFullContextMaxBytes {
		t.Fatalf("expected default full-context size %d, got %d", DefaultFileFullContextMaxBytes, cfg.FileFullContextMaxBytes)
	}
	if cfg.SSRFAllowedHosts != "" || cfg.SSRFAllowedCIDRs != "" {
		t.Fatalf("expected SSRF allowlist to be empty by default, hosts=%q CIDRs=%q", cfg.SSRFAllowedHosts, cfg.SSRFAllowedCIDRs)
	}
}

func TestLoadTreatsBlankAppEnvAsDefault(t *testing.T) {
	useConfigFile(t, `{"app": {"env": " "}}`)

	cfg := mustLoad(t)
	if cfg.Env != "prod" {
		t.Fatalf("expected blank app.env to default to prod, got %q", cfg.Env)
	}
}

func TestLoadNormalizesAppEnvAliases(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "development", env: "development", want: "dev"},
		{name: "production", env: "production", want: "prod"},
		{name: "trim and case", env: " Production ", want: "prod"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useConfigFile(t, `{"app": {"env": "`+tt.env+`"}}`)

			cfg := mustLoad(t)
			if cfg.Env != tt.want {
				t.Fatalf("expected app.env %q to normalize to %q, got %q", tt.env, tt.want, cfg.Env)
			}
		})
	}
}

func TestConfigIsProduction(t *testing.T) {
	for _, env := range []string{"prod", "production", " Production "} {
		if !(Config{Env: env}).IsProduction() {
			t.Fatalf("Config.IsProduction() = false for %q", env)
		}
	}
	if (Config{Env: "dev"}).IsProduction() {
		t.Fatal("Config.IsProduction() = true for dev")
	}
}

func TestLoadNormalizesLegacyPostgresDSNTimeZone(t *testing.T) {
	useConfigFile(t, `{
  "database": {
    "postgres": {
      "dsn": "postgres://firecortex:secret%2Fvalue@postgres:5432/firecortex?sslmode=disable&TimeZone=Asia%2FShanghai"
    }
  }
}`)

	cfg := mustLoad(t)
	if cfg.PostgresDSN != "postgres://firecortex:secret%2Fvalue@postgres:5432/firecortex?sslmode=disable&TimeZone=Asia/Shanghai" {
		t.Fatalf("expected legacy timezone to be normalized without decoding credentials, got %q", cfg.PostgresDSN)
	}
}

func TestNormalizePostgresDSNTimeZone(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{
			name: "url",
			dsn:  "postgres://user:pass%2Fword@postgres:5432/db?sslmode=disable&TimeZone=Asia%2FShanghai",
			want: "postgres://user:pass%2Fword@postgres:5432/db?sslmode=disable&TimeZone=Asia/Shanghai",
		},
		{
			name: "key value",
			dsn:  "host=postgres user=firecortex password=secret%2Fvalue dbname=firecortex sslmode=disable TimeZone=Asia%2FShanghai",
			want: "host=postgres user=firecortex password=secret%2Fvalue dbname=firecortex sslmode=disable TimeZone=Asia/Shanghai",
		},
		{
			name: "already normalized",
			dsn:  "host=postgres user=firecortex dbname=firecortex sslmode=disable TimeZone=Asia/Shanghai",
			want: "host=postgres user=firecortex dbname=firecortex sslmode=disable TimeZone=Asia/Shanghai",
		},
		{
			name: "other percent encoded fields unchanged",
			dsn:  "postgres://user:pass@postgres:5432/db?application_name=FireCortex&sslmode=disable",
			want: "postgres://user:pass@postgres:5432/db?application_name=FireCortex&sslmode=disable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizePostgresDSN(tt.dsn); got != tt.want {
				t.Fatalf("normalizePostgresDSN() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadResolvesRelativePathsAgainstConfigFile(t *testing.T) {
	cleanupConfigEnv(t)

	root := filepath.Join(t.TempDir(), "repo")
	backendDir := filepath.Join(root, "backend")
	if err := os.MkdirAll(backendDir, 0o755); err != nil {
		t.Fatalf("create backend dir: %v", err)
	}
	if resolvedRoot, err := filepath.EvalSymlinks(root); err == nil {
		root = resolvedRoot
		backendDir = filepath.Join(root, "backend")
	}
	configPath := filepath.Join(root, "config.json")
	writeFile(t, configPath, `{
  "server": {"frontend_dist_dir": "./apps/web/out"},
  "storage": {"local": {"root_dir": "./data/storage"}},
  "geoip": {"database_path": "./data/geoip.mmdb"},
  "update": {"download_dir": "./data/updates"}
}`)
	chdir(t, backendDir)

	cfg, err := LoadFrom(configPath)
	if err != nil {
		t.Fatalf("LoadFrom() error = %v", err)
	}
	if cfg.AdminUsername != defaultAdminUsername {
		t.Fatalf("expected built-in admin username, got %q", cfg.AdminUsername)
	}
	if cfg.AdminDisplayName != defaultAdminDisplayName {
		t.Fatalf("expected built-in admin display name, got %q", cfg.AdminDisplayName)
	}
	assertPath(t, "frontend dist", cfg.FrontendDistDir, filepath.Join(root, "apps", "web", "out"))
	assertPath(t, "storage root", cfg.StorageRootDir, filepath.Join(root, "data", "storage"))
	assertPath(t, "geoip database", cfg.GeoIPDatabasePath, filepath.Join(root, "data", "geoip.mmdb"))
	assertPath(t, "update download dir", cfg.UpdateDownloadDir, filepath.Join(root, "data", "updates"))
	assertPath(t, "sqlite path", cfg.SQLitePath, filepath.Join(root, "data", "firecortex.db"))
}

func TestLoadReadsTurnstileSiteverifyURL(t *testing.T) {
	useConfigFile(t, `{"security": {"turnstile_siteverify_url": "https://turnstile.example.test/siteverify"}}`)

	t.Setenv("TURNSTILE_SITEVERIFY_URL", "https://turnstile-env.example.test/siteverify")
	cfg := mustLoad(t)
	if cfg.TurnstileSiteverifyURL != "https://turnstile.example.test/siteverify" {
		t.Fatalf("expected turnstile siteverify url from config without env override, got %q", cfg.TurnstileSiteverifyURL)
	}
}

func TestLoadReadsSSRFAllowlistWithoutEnvOverride(t *testing.T) {
	useConfigFile(t, `{
  "security": {
    "ssrf_protection_enabled": true,
    "ssrf_allowed_hosts": "new-api, host.docker.internal",
    "ssrf_allowed_cidrs": "172.17.0.0/16, 10.20.0.0/16"
  }
}`)

	t.Setenv("SSRF_ALLOWED_HOSTS", "internal-api")
	t.Setenv("SSRF_ALLOWED_CIDRS", "192.168.50.0/24")
	cfg := mustLoad(t)
	if cfg.SSRFAllowedHosts != "new-api, host.docker.internal" {
		t.Fatalf("unexpected allowed hosts: %q", cfg.SSRFAllowedHosts)
	}
	if cfg.SSRFAllowedCIDRs != "172.17.0.0/16, 10.20.0.0/16" {
		t.Fatalf("unexpected allowed CIDRs: %q", cfg.SSRFAllowedCIDRs)
	}
}

func TestLoadIgnoresBusinessConfigEnvVars(t *testing.T) {
	useConfigFile(t, `{
  "app": {"env": "dev"},
  "server": {"http_port": "8081"},
  "security": {
    "jwt_secret": "config-jwt-secret-0123456789abcdef",
    "data_encryption_key": "config-data-encryption-key-0123456789",
    "data_encryption_keys_previous": ["old-key-from-config-0123456789abcdef"]
  },
  "database": {
    "postgres": {"dsn": "postgres://config:pass@127.0.0.1:5432/firecortex?sslmode=disable"},
    "redis": {"addr": "127.0.0.1:6380", "password": "config-redis-password"}
  },
  "update": {
    "source": "github",
    "proxy_base_url": ""
  },
  "managed": {
    "docker_host": ""
  }
}`)

	t.Setenv("CONFIG_FILE", "/nonexistent/override.json")
	t.Setenv("APP_ENV", "prod")
	t.Setenv("HTTP_PORT", "9999")
	t.Setenv("JWT_SECRET", "env-jwt-secret-override")
	t.Setenv("DATA_ENCRYPTION_KEY", "env-data-encryption-key-override-01234")
	t.Setenv("DATA_ENCRYPTION_KEYS_PREVIOUS", "env-previous-key-override")
	t.Setenv("DATABASE_URL", "postgres://env:env@127.0.0.1:5432/env")
	t.Setenv("POSTGRES_DSN", "postgres://env:env@127.0.0.1:5432/env")
	t.Setenv("REDIS_ADDR", "10.0.0.1:6379")
	t.Setenv("REDIS_PASSWORD", "env-redis-password")
	t.Setenv("UPDATE_SOURCE", "proxy")
	t.Setenv("UPDATE_PROXY_BASE_URL", "https://mirror.invalid")
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.2:2375")

	cfg := mustLoad(t)
	if cfg.Env != "dev" || cfg.HTTPPort != "8081" {
		t.Fatalf("env overrode app/server config: env=%q port=%q", cfg.Env, cfg.HTTPPort)
	}
	if cfg.JWTSecret != "config-jwt-secret-0123456789abcdef" || cfg.DataEncryptionKey != "config-data-encryption-key-0123456789" {
		t.Fatalf("env overrode security secrets: jwt=%q key=%q", cfg.JWTSecret, cfg.DataEncryptionKey)
	}
	if len(cfg.DataEncryptionKeysPrevious) != 1 || cfg.DataEncryptionKeysPrevious[0] != "old-key-from-config-0123456789abcdef" {
		t.Fatalf("env overrode previous encryption keys: %v", cfg.DataEncryptionKeysPrevious)
	}
	if cfg.PostgresDSN != "postgres://config:pass@127.0.0.1:5432/firecortex?sslmode=disable" || cfg.RedisAddr != "127.0.0.1:6380" || cfg.RedisPassword != "config-redis-password" {
		t.Fatalf("env overrode database/redis config: dsn=%q redis=%q pass=%q", cfg.PostgresDSN, cfg.RedisAddr, cfg.RedisPassword)
	}
	if cfg.UpdateSource != "github" || cfg.UpdateProxyBaseURL != "" {
		t.Fatalf("env overrode update config: source=%q proxy=%q", cfg.UpdateSource, cfg.UpdateProxyBaseURL)
	}
	if got := cfg.EffectiveManagedDockerHost(); got != DefaultDockerSocketHost {
		t.Fatalf("DOCKER_HOST env overrode managed docker host: got %q, want %q", got, DefaultDockerSocketHost)
	}
}

func TestValidateRejectsInvalidSSRFAllowlist(t *testing.T) {
	for _, test := range []struct {
		name  string
		hosts string
		cidrs string
	}{
		{name: "host URL", hosts: "http://new-api:3000"},
		{name: "wildcard host", hosts: "*.internal"},
		{name: "metadata host", hosts: "metadata.google.internal"},
		{name: "invalid CIDR", cidrs: "172.17.0.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfigForEnv("dev")
			cfg.SSRFProtectionEnabled = true
			cfg.SSRFAllowedHosts = test.hosts
			cfg.SSRFAllowedCIDRs = test.cidrs
			if err := cfg.Validate(); !errors.Is(err, sharedsecurity.ErrInvalidOutboundPolicy) {
				t.Fatalf("expected invalid outbound policy, got %v", err)
			}
		})
	}
}

func TestValidateTurnstileSiteverifyURL(t *testing.T) {
	for _, test := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "default fallback", value: ""},
		{name: "public HTTPS", value: "https://turnstile.example.test/siteverify"},
		{name: "private administrator endpoint", value: "http://turnstile:8080/siteverify"},
		{name: "metadata endpoint", value: "http://169.254.169.254/latest/meta-data", wantErr: true},
		{name: "credentials", value: "http://user:password@turnstile:8080/siteverify", wantErr: true},
		{name: "unsupported scheme", value: "file:///etc/passwd", wantErr: true},
		{name: "relative URL", value: "/siteverify", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfigForEnv("dev")
			cfg.TurnstileSiteverifyURL = test.value
			err := cfg.Validate()
			if test.wantErr && err == nil {
				t.Fatal("expected invalid Turnstile endpoint to be rejected")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("expected Turnstile endpoint to be accepted, got %v", err)
			}
		})
	}
}

func TestTrustedAndStrictOutboundPoliciesRemainSeparated(t *testing.T) {
	cfg := validConfigForEnv("prod")
	cfg.SSRFProtectionEnabled = true
	cfg.SSRFAllowedHosts = "new-api"
	cfg.SSRFAllowedCIDRs = "172.17.0.0/16"

	trusted := cfg.TrustedOutboundPolicy()
	if err := sharedsecurity.ValidateOutboundHTTPURL("http://172.17.0.1:3000", trusted); err != nil {
		t.Fatalf("trusted integration policy should allow configured CIDR: %v", err)
	}
	strict := cfg.StrictOutboundPolicy()
	if err := sharedsecurity.ValidateOutboundHTTPURL("http://172.17.0.1:3000", strict); !errors.Is(err, sharedsecurity.ErrUnsafeOutboundURL) {
		t.Fatalf("external-content policy must not inherit the allowlist, got %v", err)
	}
}

func TestOutboundPolicyEnforcementBelongsToConfig(t *testing.T) {
	for _, test := range []struct {
		name    string
		env     string
		enabled bool
		blocked bool
	}{
		{name: "production enabled", env: "production", enabled: true, blocked: true},
		{name: "production disabled", env: "prod", enabled: false, blocked: false},
		{name: "development enabled", env: "development", enabled: true, blocked: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{Env: test.env, SSRFProtectionEnabled: test.enabled}
			err := sharedsecurity.ValidateOutboundHTTPURL("http://127.0.0.1:8080", cfg.StrictOutboundPolicy())
			if test.blocked && !errors.Is(err, sharedsecurity.ErrUnsafeOutboundURL) {
				t.Fatalf("expected private target to be blocked, got %v", err)
			}
			if !test.blocked && err != nil {
				t.Fatalf("expected policy enforcement to be disabled, got %v", err)
			}
		})
	}
}

func TestLoadReadsBrandingFromConfig(t *testing.T) {
	cleanupConfigEnv(t)

	useConfigFile(t, `{
  "app": {"name": "Example Backend"},
  "branding": {
    "title": "Example Chat",
    "short_name": "Example",
    "description": "Example description",
    "logo_url": "https://cdn.example.com/logo.svg",
    "favicon_url": "https://cdn.example.com/favicon.ico",
    "pwa_icon_192_url": "https://cdn.example.com/icon-192.png",
    "pwa_icon_512_url": "https://cdn.example.com/icon-512.png",
    "pwa_maskable_icon_512_url": "https://cdn.example.com/icon-maskable.png",
    "apple_touch_icon_180_url": "https://cdn.example.com/apple-touch-icon.png"
  }
}`)

	cfg := mustLoad(t)
	if cfg.AppName != "Example Backend" || cfg.BrandTitle != "Example Chat" || cfg.BrandShortName != "Example" || cfg.BrandDescription != "Example description" {
		t.Fatalf("unexpected branding text: %+v", cfg)
	}
	if cfg.BrandLogoURL != "https://cdn.example.com/logo.svg" ||
		cfg.BrandFaviconURL != "https://cdn.example.com/favicon.ico" ||
		cfg.BrandPWAIcon192URL != "https://cdn.example.com/icon-192.png" ||
		cfg.BrandPWAIcon512URL != "https://cdn.example.com/icon-512.png" ||
		cfg.BrandPWAMaskableIcon512URL != "https://cdn.example.com/icon-maskable.png" ||
		cfg.BrandAppleTouchIcon180URL != "https://cdn.example.com/apple-touch-icon.png" {
		t.Fatalf("unexpected branding assets: %+v", cfg)
	}
}

func TestValidateAllowsOnlyDevAndProdEnvironment(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		wantErr bool
	}{
		{name: "dev", env: "dev"},
		{name: "prod", env: "prod"},
		{name: "development alias", env: "development"},
		{name: "production alias", env: "production"},
		{name: "staging rejected", env: "staging", wantErr: true},
		{name: "empty rejected", env: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfigForEnv(tt.env)
			err := cfg.Validate()
			if tt.wantErr && err == nil {
				t.Fatalf("Validate() error = nil, want error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
		})
	}
}

func TestLoadReadsMCPUserAssertionConfigWithoutEnvOverride(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	fileSeed := base64.StdEncoding.EncodeToString(priv.Seed())

	useConfigFile(t, `{
  "security": {
    "mcp_user_assertion_ed25519_private_key": "`+fileSeed+`",
    "mcp_user_assertion_ttl_seconds": 90
  }
}`)

	_, envPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate env ed25519 key: %v", err)
	}
	envSeed := base64.StdEncoding.EncodeToString(envPriv.Seed())
	t.Setenv("MCP_USER_ASSERTION_ED25519_PRIVATE_KEY", envSeed)
	t.Setenv("MCP_USER_ASSERTION_TTL_SECONDS", "45")

	cfg := mustLoad(t)
	if cfg.MCPUserAssertionEd25519PrivateKey != fileSeed {
		t.Fatalf("expected Ed25519 key from config, got %q", cfg.MCPUserAssertionEd25519PrivateKey)
	}
	if cfg.MCPUserAssertionTTLSeconds != 90 {
		t.Fatalf("expected TTL 90 from config, got %d", cfg.MCPUserAssertionTTLSeconds)
	}
}

func TestValidateMCPUserAssertionConfig(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	validSeed := base64.StdEncoding.EncodeToString(priv.Seed())

	cfg := validConfigForEnv("dev")
	cfg.MCPUserAssertionEd25519PrivateKey = validSeed
	cfg.MCPUserAssertionTTLSeconds = 60
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid MCP user assertion config, got %v", err)
	}

	invalidKey := validConfigForEnv("dev")
	invalidKey.MCPUserAssertionEd25519PrivateKey = "invalid-ed25519-key"
	if err := invalidKey.Validate(); err == nil {
		t.Fatal("expected invalid Ed25519 private key to fail Validate")
	}

	negativeTTL := validConfigForEnv("dev")
	negativeTTL.MCPUserAssertionTTLSeconds = -5
	if err := negativeTTL.Validate(); err == nil {
		t.Fatal("expected negative assertion TTL to fail Validate")
	}

	excessiveTTL := validConfigForEnv("dev")
	excessiveTTL.MCPUserAssertionTTLSeconds = 3601
	if err := excessiveTTL.Validate(); err == nil {
		t.Fatal("expected excessive assertion TTL to fail Validate")
	}
}

func TestLoadAgentRuntimeDefaultsAndFileConfig(t *testing.T) {
	chdir(t, t.TempDir())

	cfg := mustLoad(t)
	if cfg.AgentRuntimeEnabled {
		t.Fatal("expected agent_runtime.enabled false by default")
	}
	if cfg.AgentRuntimeMaxSteps != 20 || cfg.AgentRuntimeDefaultCommandTimeoutSeconds != 60 || cfg.AgentRuntimeHITLTimeoutSeconds != 300 {
		t.Fatalf("unexpected agent runtime defaults: maxSteps=%d cmdTimeout=%d hitlTimeout=%d",
			cfg.AgentRuntimeMaxSteps, cfg.AgentRuntimeDefaultCommandTimeoutSeconds, cfg.AgentRuntimeHITLTimeoutSeconds)
	}

	useConfigFile(t, `{
  "agent_runtime": {
    "enabled": true,
    "sandboxd_endpoint": "unix:///run/sandboxd/sandboxd.sock",
    "sandboxd_auth_token": "secret-token",
    "max_steps": 35,
    "default_command_timeout_seconds": 90,
    "hitl_timeout_seconds": 600
  }
}`)
	t.Setenv("AGENT_RUNTIME_ENABLED", "false")
	t.Setenv("AGENT_RUNTIME_MAX_STEPS", "99")

	cfg = mustLoad(t)
	if !cfg.AgentRuntimeEnabled || cfg.AgentRuntimeSandboxdEndpoint != "unix:///run/sandboxd/sandboxd.sock" || cfg.AgentRuntimeSandboxdAuthToken != "secret-token" {
		t.Fatalf("agent runtime config not applied: %+v", cfg)
	}
	if cfg.AgentRuntimeMaxSteps != 35 || cfg.AgentRuntimeDefaultCommandTimeoutSeconds != 90 || cfg.AgentRuntimeHITLTimeoutSeconds != 600 {
		t.Fatalf("numeric agent runtime config not applied: maxSteps=%d cmdTimeout=%d hitlTimeout=%d",
			cfg.AgentRuntimeMaxSteps, cfg.AgentRuntimeDefaultCommandTimeoutSeconds, cfg.AgentRuntimeHITLTimeoutSeconds)
	}
	if !cfg.Capabilities().AgentWorkspace {
		t.Fatal("expected agentWorkspace capability to be true")
	}
}

func TestValidateAgentRuntimeEndpointAndMTLS(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint string
		cert     string
		key      string
		wantErr  bool
	}{
		{name: "empty", endpoint: ""},
		{name: "unix socket", endpoint: "unix:///run/sandboxd/sandboxd.sock"},
		{name: "http endpoint", endpoint: "http://127.0.0.1:9443"},
		{name: "https mTLS", endpoint: "https://sandboxd.internal:9443", cert: "/tmp/c.pem", key: "/tmp/k.pem"},
		{name: "bad scheme", endpoint: "ftp://sandboxd.internal", wantErr: true},
		{name: "http missing host", endpoint: "http://", wantErr: true},
		{name: "cert without key", endpoint: "https://sandboxd.internal:9443", cert: "/tmp/c.pem", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForEnv("dev")
			cfg.AgentRuntimeEnabled = true
			cfg.AgentRuntimeSandboxdEndpoint = tc.endpoint
			cfg.AgentRuntimeSandboxdTLSCertFile = tc.cert
			cfg.AgentRuntimeSandboxdTLSKeyFile = tc.key
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func validConfigForEnv(env string) Config {
	return Config{
		Env:               env,
		StorageBackend:    "local",
		JWTSecret:         "test-jwt-secret-value",
		DataEncryptionKey: "test-data-encryption-key-value-32",
		CORSAllowOrigin:   "https://example.com",
		PublicAPIBaseURL:  "https://api.example.com",
		PublicWebBaseURL:  "https://example.com",
	}
}

func cleanupConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"CONFIG_FILE",
		"APP_ENV",
		"FRONTEND_DIST_DIR",
		"STORAGE_ROOT_DIR",
		"GEOIP_DATABASE_PATH",
		"UPDATE_DOWNLOAD_DIR",
		"TURNSTILE_SITEVERIFY_URL",
		"SSRF_ALLOWED_HOSTS",
		"SSRF_ALLOWED_CIDRS",
		"POSTGRES_DSN",
		"JWT_SECRET",
		"MCP_USER_CONTEXT_SECRET",
		"MCP_USER_ASSERTION_ED25519_PRIVATE_KEY",
		"MCP_USER_ASSERTION_TTL_SECONDS",
		"DATA_ENCRYPTION_KEY",
		"DATA_ENCRYPTION_KEYS_PREVIOUS",
		"AGENT_RUNTIME_ENABLED",
		"AGENT_RUNTIME_SANDBOXD_ENDPOINT",
		"AGENT_RUNTIME_SANDBOXD_AUTH_TOKEN",
		"AGENT_RUNTIME_SANDBOXD_TLS_CA_FILE",
		"AGENT_RUNTIME_SANDBOXD_TLS_CERT_FILE",
		"AGENT_RUNTIME_SANDBOXD_TLS_KEY_FILE",
		"AGENT_RUNTIME_MAX_STEPS",
		"AGENT_RUNTIME_COMMAND_TIMEOUT_SECONDS",
		"AGENT_RUNTIME_HITL_TIMEOUT_SECONDS",
	}
	for _, key := range keys {
		key := key
		original, ok := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(key, original)
				return
			}
			_ = os.Unsetenv(key)
		})
	}
}

func mustLoad(t *testing.T) Config {
	t.Helper()
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return cfg
}

// useConfigFile 在临时目录写入 config.json 并切换工作目录，返回其路径。
func useConfigFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, DefaultConfigFile)
	writeFile(t, path, body)
	chdir(t, dir)
	return path
}

func writeFile(t *testing.T, path string, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatalf("get cwd: %v", err)
	}
	if err = os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(previous)
	})
}

func assertPath(t *testing.T, label string, got string, want string) {
	t.Helper()
	gotPath := canonicalPath(t, got)
	wantPath := canonicalPath(t, want)
	if gotPath != wantPath {
		t.Fatalf("expected %s path %q, got %q", label, wantPath, gotPath)
	}
}

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	cleaned := filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err == nil {
		return resolved
	}
	return cleaned
}
