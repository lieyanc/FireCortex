//go:build sqlite && cgo

package openwebui

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestLoadOpenWebUIWorkspaceAndPerKeyConfigSQLite(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "webui_workspace.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE "user" (
			id TEXT PRIMARY KEY,
			name TEXT,
			email TEXT,
			role TEXT,
			profile_image_url TEXT,
			settings TEXT,
			created_at INTEGER,
			last_active_at INTEGER
		);
		CREATE TABLE "auth" (
			id TEXT PRIMARY KEY,
			email TEXT,
			password TEXT,
			active BOOLEAN
		);
		CREATE TABLE "config" (
			key TEXT PRIMARY KEY,
			value TEXT
		);
		CREATE TABLE "prompt" (
			id TEXT PRIMARY KEY,
			command TEXT,
			user_id TEXT,
			title TEXT,
			content TEXT,
			meta TEXT,
			is_active BOOLEAN,
			access_control TEXT
		);
		CREATE TABLE "skill" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			name TEXT,
			description TEXT,
			content TEXT,
			is_active BOOLEAN,
			access_control TEXT
		);
		CREATE TABLE "memory" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			content TEXT,
			created_at INTEGER,
			updated_at INTEGER
		);
		CREATE TABLE "folder" (
			id TEXT PRIMARY KEY,
			parent_id TEXT,
			user_id TEXT,
			name TEXT,
			data TEXT,
			created_at INTEGER,
			updated_at INTEGER
		);
		CREATE TABLE "feedback" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			type TEXT,
			data TEXT,
			meta TEXT,
			created_at INTEGER
		);
		CREATE TABLE "file" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			filename TEXT,
			path TEXT,
			hash TEXT,
			data TEXT,
			meta TEXT,
			created_at INTEGER
		);
		CREATE TABLE "knowledge" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			name TEXT,
			description TEXT,
			data TEXT,
			meta TEXT,
			access_control TEXT
		);
		CREATE TABLE "knowledge_file" (
			id TEXT PRIMARY KEY,
			knowledge_id TEXT,
			file_id TEXT
		);
		CREATE TABLE "redemption_code" (
			code TEXT PRIMARY KEY,
			amount REAL,
			used BOOLEAN,
			expired_at INTEGER,
			purpose TEXT
		);

		INSERT INTO "user" (id, name, email, role, profile_image_url, settings, created_at, last_active_at) VALUES
			('u1', 'Alice', 'alice@example.com', 'admin', 'https://cdn.example.com/a.png', '{"ui":{"theme":"dark","system":"Be brief"}}', 1700000000, 1700000500);
		INSERT INTO "auth" (id, email, password, active) VALUES
			('u1', 'alice@example.com', '$2y$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234', 1);
		INSERT INTO "config" (key, value) VALUES
			('openai.enable', 'true'),
			('openai.api_base_urls', '["https://api.openai.com/v1"]'),
			('openai.api_keys', '["sk-v10"]'),
			('ui.enable_signup', 'false'),
			('ui.banners', '[{"id":"b1","type":"info","title":"Welcome","content":"Hello world","dismissible":true}]'),
			('tool_server.connections', '[{"type":"mcp","url":"https://mcp.example.com","auth_type":"bearer","key":"tok","config":{"enable":true,"name":"Demo MCP"}}]');
		INSERT INTO "prompt" (id, command, user_id, title, content, meta, is_active, access_control) VALUES
			('p1', '/summarize', 'u1', 'Summarize', 'Summarize this text', '{"description":"Short summary"}', 1, NULL);
		INSERT INTO "skill" (id, user_id, name, description, content, is_active, access_control) VALUES
			('sk1', 'u1', 'Go Expert', 'Golang guidance', '# Go Skill\nWrite idiomatic Go.', 1, '{}');
		INSERT INTO "memory" (id, user_id, content, created_at, updated_at) VALUES
			('m1', 'u1', 'User prefers concise Go examples', 1700000100, 1700000200);
		INSERT INTO "folder" (id, parent_id, user_id, name, data, created_at, updated_at) VALUES
			('f_root', NULL, 'u1', 'Work', '{"system_prompt":"Work helper"}', 1700000000, 1700000000),
			('f_child', 'f_root', 'u1', 'Backend', '{}', 1700000000, 1700000000);
		INSERT INTO "feedback" (id, user_id, type, data, meta, created_at) VALUES
			('fb1', 'u1', 'rating', '{"rating":1}', '{"chat_id":"c1","message_id":"msg1"}', 1700000000);
		INSERT INTO "file" (id, user_id, filename, path, hash, data, meta, created_at) VALUES
			('file1', 'u1', 'guide.md', 'uploads/file1_guide.md', 'abc', '{"content":"# Guide"}', '{"content_type":"text/markdown"}', 1700000000);
		INSERT INTO "knowledge" (id, user_id, name, description, data, meta, access_control) VALUES
			('kb1', 'u1', 'Engineering Docs', 'Internal docs', '{}', '{}', NULL);
		INSERT INTO "knowledge_file" (id, knowledge_id, file_id) VALUES
			('kf1', 'kb1', 'file1');
		INSERT INTO "redemption_code" (code, amount, used, expired_at, purpose) VALUES
			('WELCOME-100', 10.5, 0, 1999999999, 'Promo code');
	`)
	if err != nil {
		t.Fatalf("setup sqlite: %v", err)
	}

	dsn := "sqlite://" + dbPath
	loader := NewRowLoader()

	users, err := loader.LoadOpenWebUIRows(context.Background(), dsn)
	if err != nil {
		t.Fatalf("LoadOpenWebUIRows: %v", err)
	}
	if len(users) != 1 || users[0].Role != "admin" || users[0].PasswordHash == "" || users[0].AuthActive == nil || !*users[0].AuthActive {
		t.Fatalf("unexpected enhanced user row: %+v", users)
	}

	llmData, err := loader.LoadOpenWebUILLM(context.Background(), dsn)
	if err != nil {
		t.Fatalf("LoadOpenWebUILLM: %v", err)
	}
	if len(llmData.Upstreams) != 1 || llmData.Upstreams[0].APIKey != "sk-v10" {
		t.Fatalf("expected v0.10 per-key config upstream, got %+v", llmData.Upstreams)
	}

	ws, err := loader.LoadOpenWebUIWorkspace(context.Background(), dsn)
	if err != nil {
		t.Fatalf("LoadOpenWebUIWorkspace: %v", err)
	}
	if len(ws.Prompts) != 1 || ws.Prompts[0].Command != "/summarize" || ws.Prompts[0].Description != "Short summary" {
		t.Fatalf("unexpected prompts: %+v", ws.Prompts)
	}
	if len(ws.Skills) != 1 || ws.Skills[0].Name != "Go Expert" || !ws.Skills[0].HasAccessControl {
		t.Fatalf("unexpected skills: %+v", ws.Skills)
	}
	if len(ws.Memories) != 1 || ws.Memories[0].UserEmail != "alice@example.com" {
		t.Fatalf("unexpected memories: %+v", ws.Memories)
	}
	if len(ws.Folders) != 2 || len(ws.Feedbacks) != 1 || len(ws.Files) != 1 {
		t.Fatalf("unexpected extras: folders=%d feedbacks=%d files=%d", len(ws.Folders), len(ws.Feedbacks), len(ws.Files))
	}
	if len(ws.KnowledgeBases) != 1 || !slices.Equal(ws.KnowledgeBases[0].FileIDs, []string{"file1"}) {
		t.Fatalf("unexpected knowledge bases: %+v", ws.KnowledgeBases)
	}
	if len(ws.MCPServers) != 1 || ws.MCPServers[0].Name != "Demo MCP" {
		t.Fatalf("unexpected mcp servers: %+v", ws.MCPServers)
	}
	if len(ws.Banners) != 1 || ws.Banners[0].Title != "Welcome" {
		t.Fatalf("unexpected banners: %+v", ws.Banners)
	}
	if ws.SystemSettings.EnableSignup == nil || *ws.SystemSettings.EnableSignup {
		t.Fatalf("expected EnableSignup=false, got %+v", ws.SystemSettings.EnableSignup)
	}
	if len(ws.RedemptionCodes) != 1 || ws.RedemptionCodes[0].Code != "WELCOME-100" || ws.RedemptionCodes[0].CreditValue != 10.5 {
		t.Fatalf("unexpected redemption codes: %+v", ws.RedemptionCodes)
	}
}
