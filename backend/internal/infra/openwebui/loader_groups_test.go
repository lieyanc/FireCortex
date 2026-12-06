package openwebui

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildGroupImportQueryOptionalColumns(t *testing.T) {
	t.Parallel()

	fullQuery := buildGroupImportQuery(groupQueryOptions{
		HasID:          true,
		HasDescription: true,
		HasUserIDs:     true,
		HasGroupMember: true,
	})
	if !strings.Contains(fullQuery, `FROM "group" AS g`) {
		t.Fatalf("expected quoted group table in query: %s", fullQuery)
	}
	if !strings.Contains(fullQuery, `COALESCE(CAST(g.description AS TEXT), '') AS description`) {
		t.Fatalf("expected description expression in full query: %s", fullQuery)
	}
	if !strings.Contains(fullQuery, `COALESCE(CAST(g.user_ids AS TEXT), '') AS user_ids_json`) {
		t.Fatalf("expected user_ids expression in full query: %s", fullQuery)
	}
	if !strings.Contains(fullQuery, `ORDER BY g.id ASC`) {
		t.Fatalf("expected id ordering in full query: %s", fullQuery)
	}

	minimalQuery := buildGroupImportQuery(groupQueryOptions{
		HasID:          false,
		HasDescription: false,
		HasUserIDs:     false,
		HasGroupMember: false,
	})
	if !strings.Contains(minimalQuery, `'' AS source_group_id`) ||
		!strings.Contains(minimalQuery, `'' AS description`) ||
		!strings.Contains(minimalQuery, `'' AS user_ids_json`) {
		t.Fatalf("expected fallback empty expressions in minimal query: %s", minimalQuery)
	}
	if !strings.Contains(minimalQuery, `ORDER BY g.name ASC`) {
		t.Fatalf("expected name ordering when id is absent: %s", minimalQuery)
	}
}

func TestParseOpenWebUIGroupUserIDs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{name: "empty", raw: "", want: nil},
		{name: "null", raw: "null", want: nil},
		{name: "empty array", raw: "[]", want: nil},
		{name: "string array", raw: `["u1", " u2 ", "", "u3"]`, want: []string{"u1", "u2", "u3"}},
		{name: "mixed string and number", raw: `["u1", 42, null]`, want: []string{"u1", "42"}},
		{name: "double encoded json array", raw: `"[\"u1\",\"u2\"]"`, want: []string{"u1", "u2"}},
		{name: "invalid json", raw: `{bad`, want: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseOpenWebUIGroupUserIDs(tc.raw)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseOpenWebUIGroupUserIDs(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestMergeOpenWebUIGroupMemberIDs(t *testing.T) {
	t.Parallel()

	got := mergeOpenWebUIGroupMemberIDs([]string{"u2", " u1 ", ""}, []string{"u1", "u3", "u2"})
	want := []string{"u2", "u1", "u3"}
	if !slices.Equal(got, want) {
		t.Fatalf("mergeOpenWebUIGroupMemberIDs() = %#v, want %#v", got, want)
	}
}
