//go:build sqlite && cgo

package openwebui

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lieyanc/FireCortex/backend/internal/repository"
	_ "github.com/mattn/go-sqlite3"
)

func TestLoadOpenWebUILLMSQLiteLegacyAndModernSchemas(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "webui_llm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE "config" (
			id INTEGER PRIMARY KEY,
			data TEXT,
			version INTEGER
		);
		CREATE TABLE "model" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			base_model_id TEXT,
			name TEXT,
			params TEXT,
			meta TEXT,
			access_control TEXT,
			is_active BOOLEAN
		);
		CREATE TABLE "access_grant" (
			id TEXT PRIMARY KEY,
			resource_type TEXT,
			resource_id TEXT,
			principal_type TEXT,
			principal_id TEXT,
			permission TEXT
		);
		CREATE TABLE "group" (
			id TEXT PRIMARY KEY,
			name TEXT,
			description TEXT
		);
		INSERT INTO "config" (id, data, version) VALUES
			(1, '{"openai":{"api_base_urls":["https://old.example.com/v1"],"api_keys":["old"]}}', 0),
			(2, '{"openai":{"enable":true,"api_base_urls":["https://api.openai.com/v1"],"api_keys":["sk-live"],"api_configs":{"0":{"enable":true,"model_ids":["gpt-4o"]}}},"ollama":{"enable":true,"base_urls":["http://127.0.0.1:11434"]}}', 0);
		INSERT INTO "group" (id, name, description) VALUES
			('g1', 'VIP', 'VIP tier');
		INSERT INTO "model" (id, user_id, base_model_id, name, params, meta, access_control, is_active) VALUES
			('gpt-4o', 'u1', NULL, 'GPT-4o', '{"num_ctx":128000}', '{"description":"Flagship"}', NULL, 1),
			('vip-coder', 'u1', 'gpt-4o', 'VIP Coder', '{"system":"Be concise"}', '{"description":"Coding preset"}', '{"read":{"group_ids":["g1"]}}', 1),
			('private-bot', 'u1', 'gpt-4o', 'Private Bot', '{}', '{}', '{}', 0),
			('modern-public', 'u1', 'gpt-4o', 'Modern Public', '{}', '{}', '{}', 1);
		INSERT INTO "access_grant" (id, resource_type, resource_id, principal_type, principal_id, permission) VALUES
			('ag1', 'model', 'modern-public', 'user', '*', 'read'),
			('ag2', 'model', 'modern-public', 'group', 'g1', 'read'),
			('ag3', 'folder', 'modern-public', 'group', 'g_ignored', 'read');
	`)
	if err != nil {
		t.Fatalf("setup sqlite schema: %v", err)
	}

	data, err := NewRowLoader().LoadOpenWebUILLM(context.Background(), "sqlite://"+dbPath)
	if err != nil {
		t.Fatalf("LoadOpenWebUILLM error = %v", err)
	}
	if !data.HasConfigTable || !data.HasModelTable || !data.HasAccessControlCol || !data.HasAccessGrantTable {
		t.Fatalf("unexpected schema flags: %+v", data)
	}
	if len(data.Upstreams) != 2 {
		t.Fatalf("expected 2 upstreams from latest config row, got %d (%#v)", len(data.Upstreams), data.Upstreams)
	}
	if data.Upstreams[0].BaseURL != "https://api.openai.com/v1" || data.Upstreams[1].Provider != "ollama" {
		t.Fatalf("unexpected upstreams: %#v", data.Upstreams)
	}
	if len(data.Models) != 4 {
		t.Fatalf("expected 4 models, got %d", len(data.Models))
	}

	byID := make(map[string]repository.OpenWebUIModelRow, len(data.Models))
	for _, m := range data.Models {
		byID[m.ID] = m
	}
	if byID["gpt-4o"].HasAccessControl || !byID["gpt-4o"].IsActive {
		t.Fatalf("expected gpt-4o NULL access_control and active, got %+v", byID["gpt-4o"])
	}
	if !byID["private-bot"].HasAccessControl || byID["private-bot"].IsActive {
		t.Fatalf("expected private-bot non-null access_control and inactive, got %+v", byID["private-bot"])
	}
	modern := byID["modern-public"]
	if !modern.HasAccessGrantRows || !modern.PublicAccessGrant || !slices.Equal(modern.GrantedGroupIDs, []string{"g1"}) {
		t.Fatalf("unexpected modern-public access grants: %+v", modern)
	}
	if len(data.Groups) != 1 || data.Groups[0].Name != "VIP" {
		t.Fatalf("unexpected groups: %#v", data.Groups)
	}
}

func TestLoadOpenWebUILLMSQLiteMissingTablesReturnsInvalidInput(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "empty.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	if _, err = db.Exec(`CREATE TABLE "user" (id TEXT PRIMARY KEY, email TEXT);`); err != nil {
		t.Fatalf("create user table: %v", err)
	}

	_, err = NewRowLoader().LoadOpenWebUILLM(context.Background(), dbPath)
	if !errors.Is(err, repository.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput when config and model tables are missing, got %v", err)
	}
}
