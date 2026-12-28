package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNeedsSetupRules(t *testing.T) {
	t.Run("fresh empty directory needs setup without writing config", func(t *testing.T) {
		dir := t.TempDir()
		chdir(t, dir)

		needs, path, err := NeedsSetup("")
		if err != nil {
			t.Fatalf("NeedsSetup failed: %v", err)
		}
		if !needs {
			t.Fatal("expected NeedsSetup=true on fresh directory")
		}
		if path != DefaultConfigFile {
			t.Fatalf("expected path %q, got %q", DefaultConfigFile, path)
		}
		if _, statErr := os.Stat(filepath.Join(dir, DefaultConfigFile)); !os.IsNotExist(statErr) {
			t.Fatalf("NeedsSetup must not create config.json, statErr=%v", statErr)
		}
	})

	t.Run("existing legacy config without bootstrap key skips setup", func(t *testing.T) {
		useConfigFile(t, `{"server": {"http_port": "8080"}}`)

		needs, _, err := NeedsSetup("")
		if err != nil {
			t.Fatalf("NeedsSetup failed: %v", err)
		}
		if needs {
			t.Fatal("expected existing config without bootstrap key to skip setup")
		}
	})

	t.Run("explicit bootstrap completed false enters setup", func(t *testing.T) {
		useConfigFile(t, `{"bootstrap": {"completed": false}}`)

		needs, _, err := NeedsSetup("")
		if err != nil {
			t.Fatalf("NeedsSetup failed: %v", err)
		}
		if !needs {
			t.Fatal("expected explicit bootstrap.completed=false to enter setup")
		}
	})

	t.Run("env vars do not bypass setup on fresh directory", func(t *testing.T) {
		chdir(t, t.TempDir())
		t.Setenv("POSTGRES_DSN", "postgres://user:pass@127.0.0.1:5432/firecortex?sslmode=disable")
		t.Setenv("BOOTSTRAP_COMPLETED", "true")

		needs, _, err := NeedsSetup("")
		if err != nil {
			t.Fatalf("NeedsSetup failed: %v", err)
		}
		if !needs {
			t.Fatal("expected NeedsSetup=true regardless of env vars on fresh directory")
		}
	})

	t.Run("legacy config.yaml skips setup for migration", func(t *testing.T) {
		dir := t.TempDir()
		chdir(t, dir)
		writeFile(t, filepath.Join(dir, "config.yaml"), "server:\n  http_port: \"8080\"\n")

		needs, _, err := NeedsSetup("")
		if err != nil {
			t.Fatalf("NeedsSetup failed: %v", err)
		}
		if needs {
			t.Fatal("expected legacy config.yaml to bypass setup mode")
		}
	})
}

func TestPrepareInitializedConfigValidatesAndPersists(t *testing.T) {
	cleanupConfigEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	// prod mode requires https public URLs; invalid input must not touch disk.
	_, err := PrepareInitializedConfig(cfgPath, InitializedConfigInput{
		Env:              "prod",
		HTTPPort:         "8080",
		PublicAPIBaseURL: "http://example.com",
		PublicWebBaseURL: "http://example.com",
		CORSAllowOrigin:  "http://example.com",
		PostgresDSN:      "host=127.0.0.1 user=firecortex password=secret dbname=firecortex port=5432 sslmode=disable",
		CacheDriver:      "redis",
		RedisAddr:        "127.0.0.1:6379",
		RedisPassword:    "redis-secret",
	})
	if err == nil {
		t.Fatal("expected prod validation error for non-https public URL")
	}
	if _, statErr := os.Stat(cfgPath); !os.IsNotExist(statErr) {
		t.Fatalf("failed PrepareInitializedConfig must not create config.json, statErr=%v", statErr)
	}

	if got := DefaultManagedPostgresImage; got != "pgvector/pgvector:pg18-trixie" {
		t.Fatalf("expected DefaultManagedPostgresImage pgvector/pgvector:pg18-trixie, got %q", got)
	}
	if got := templateConfig().Managed.Postgres.Image; got != DefaultManagedPostgresImage {
		t.Fatalf("expected template managed.postgres.image %q, got %q", DefaultManagedPostgresImage, got)
	}

	dataRoot := filepath.Join(dir, "managed-root")
	written, err := PrepareInitializedConfig(cfgPath, InitializedConfigInput{
		Env:                    "prod",
		HTTPPort:               "8080",
		PublicAPIBaseURL:       "https://chat.example.com",
		PublicWebBaseURL:       "https://chat.example.com",
		CORSAllowOrigin:        "https://chat.example.com",
		PostgresDSN:            "host=127.0.0.1 user=firecortex password=secret dbname=firecortex port=5432 sslmode=disable",
		CacheDriver:            "redis",
		RedisAddr:              "127.0.0.1:6379",
		RedisPassword:          "redis-secret",
		ManagedNetwork:         "firecortex-network",
		ManagedDataDir:         dataRoot,
		ManagedComposeSync:     true,
		ManagedPostgresEnabled: true,
		ManagedPostgresImage:   DefaultManagedPostgresImage,
		ManagedPostgresPort:    5432,
		ManagedRedisEnabled:    true,
		ManagedRedisImage:      DefaultManagedRedisImage,
		ManagedRedisPort:       6379,
		ManagedBackupEnabled:   true,
	})
	if err != nil {
		t.Fatalf("PrepareInitializedConfig failed: %v", err)
	}
	if err := written.Save(); err != nil {
		t.Fatal(err)
	}
	if !written.BootstrapCompleted || !written.HasManagedCoreServices() {
		t.Fatalf("unexpected written config flags: bootstrap=%v managedCore=%v", written.BootstrapCompleted, written.HasManagedCoreServices())
	}
	if got := written.EffectiveManagedPostgresDataDir(); got != filepath.Join(dataRoot, "postgres", "pgdata") {
		t.Fatalf("unexpected pgdata dir: %q", got)
	}
	if got := written.EffectiveManagedRedisDataDir(); got != filepath.Join(dataRoot, "redis") {
		t.Fatalf("unexpected redis dir: %q", got)
	}
	if got := written.EffectiveManagedBackupDir(); got != filepath.Join(dataRoot, "postgres", "backups") {
		t.Fatalf("unexpected backup dir: %q", got)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("expected config.json to exist: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected config.json mode 0600, got %o", info.Mode().Perm())
	}

	needs, _, err := NeedsSetup(cfgPath)
	if err != nil || needs {
		t.Fatalf("expected NeedsSetup=false after initialization, needs=%v err=%v", needs, err)
	}
}

func TestPatchInfraConfigValidatesProxySourceAndPreservesSecrets(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	writeFile(t, cfgPath, `{
  "app": {"env": "dev"},
  "security": {
    "jwt_secret": "persisted-jwt-secret-0123456789abcdef",
    "data_encryption_key": "persisted-data-encryption-key-0123456",
    "data_encryption_keys_previous": ["old-key-0123456789abcdef0123456789ab"]
  }
}`)

	proxySrc := "proxy"
	emptyProxy := ""
	if _, err := PatchInfraConfig(cfgPath, InfraConfigPatch{
		UpdateSource:       &proxySrc,
		UpdateProxyBaseURL: &emptyProxy,
	}); err == nil {
		t.Fatal("expected PatchInfraConfig to reject source=proxy with empty proxy_base_url")
	}

	validProxy := "https://mirror.example.com"
	updated, err := PatchInfraConfig(cfgPath, InfraConfigPatch{
		UpdateSource:       &proxySrc,
		UpdateProxyBaseURL: &validProxy,
	})
	if err != nil {
		t.Fatalf("PatchInfraConfig with valid proxy failed: %v", err)
	}
	if updated.UpdateSource != "proxy" || updated.UpdateProxyBaseURL != validProxy {
		t.Fatalf("unexpected updated proxy fields: source=%q proxy=%q", updated.UpdateSource, updated.UpdateProxyBaseURL)
	}
	if updated.JWTSecret != "persisted-jwt-secret-0123456789abcdef" ||
		updated.DataEncryptionKey != "persisted-data-encryption-key-0123456" ||
		len(updated.DataEncryptionKeysPrevious) != 1 {
		t.Fatalf("PatchInfraConfig altered security keys: %+v", updated)
	}
	info, err := os.Stat(cfgPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions after PatchInfraConfig, info=%v err=%v", info, err)
	}
}
