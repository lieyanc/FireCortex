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

func TestLoadOpenWebUIGroupsSQLiteGroupMemberTable(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "webui_modern.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE "group" (
			id TEXT PRIMARY KEY,
			user_id TEXT,
			name TEXT,
			description TEXT
		);
		CREATE TABLE "group_member" (
			id TEXT PRIMARY KEY,
			group_id TEXT,
			user_id TEXT
		);
		INSERT INTO "group" (id, user_id, name, description) VALUES
			('g1', 'admin1', 'VIP', 'VIP members'),
			('g2', 'admin1', 'Empty', '');
		INSERT INTO "group_member" (id, group_id, user_id) VALUES
			('m1', 'g1', 'u2'),
			('m2', 'g1', 'u1'),
			('m3', 'g1', 'u1');
	`)
	if err != nil {
		t.Fatalf("setup modern schema: %v", err)
	}

	rows, err := NewRowLoader().LoadOpenWebUIGroups(context.Background(), "sqlite://"+dbPath)
	if err != nil {
		t.Fatalf("LoadOpenWebUIGroups error = %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 groups, got %d (%#v)", len(rows), rows)
	}
	if rows[0].SourceGroupID != "g1" || rows[0].Name != "VIP" || rows[0].Description != "VIP members" {
		t.Fatalf("unexpected first group: %#v", rows[0])
	}
	if !slices.Equal(rows[0].MemberUserIDs, []string{"u1", "u2"}) {
		t.Fatalf("unexpected g1 members: %#v", rows[0].MemberUserIDs)
	}
	if rows[1].SourceGroupID != "g2" || rows[1].Name != "Empty" || len(rows[1].MemberUserIDs) != 0 {
		t.Fatalf("unexpected second group: %#v", rows[1])
	}
}

func TestLoadOpenWebUIGroupsSQLiteLegacyUserIDsAndCombined(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "webui_combined.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE "group" (
			id TEXT PRIMARY KEY,
			name TEXT,
			description TEXT,
			user_ids TEXT
		);
		CREATE TABLE "group_member" (
			id TEXT PRIMARY KEY,
			group_id TEXT,
			user_id TEXT
		);
		INSERT INTO "group" (id, name, description, user_ids) VALUES
			('g1', 'LegacyAndModern', 'Combined', '["u2","u3"]'),
			('g2', 'LegacyOnly', NULL, '["u4"]');
		INSERT INTO "group_member" (id, group_id, user_id) VALUES
			('m1', 'g1', 'u1'),
			('m2', 'g1', 'u2');
	`)
	if err != nil {
		t.Fatalf("setup combined schema: %v", err)
	}

	rows, err := NewRowLoader().LoadOpenWebUIGroups(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("LoadOpenWebUIGroups error = %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(rows))
	}
	if !slices.Equal(rows[0].MemberUserIDs, []string{"u1", "u2", "u3"}) {
		t.Fatalf("expected deduplicated combined members, got %#v", rows[0].MemberUserIDs)
	}
	if !slices.Equal(rows[1].MemberUserIDs, []string{"u4"}) {
		t.Fatalf("expected legacy user_ids members, got %#v", rows[1].MemberUserIDs)
	}
}

func TestLoadOpenWebUIGroupsSQLiteMissingGroupTableReturnsEmpty(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "webui_no_group.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	if _, err = db.Exec(`CREATE TABLE "user" (id TEXT PRIMARY KEY, name TEXT, email TEXT);`); err != nil {
		t.Fatalf("create user table: %v", err)
	}

	rows, err := NewRowLoader().LoadOpenWebUIGroups(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("expected no error when group table is absent, got %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected empty groups slice, got %#v", rows)
	}
}
