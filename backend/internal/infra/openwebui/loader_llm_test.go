package openwebui

import (
	"slices"
	"strings"
	"testing"
)

func TestParseOpenWebUIConfigUpstreams(t *testing.T) {
	t.Parallel()

	raw := `{
		"openai": {
			"enable": true,
			"api_base_urls": [
				"https://api.openai.com/v1",
				"https://openrouter.ai/api/v1",
				"https://azure.example.com/openai"
			],
			"api_keys": ["sk-openai", "sk-or", "sk-azure"],
			"api_configs": {
				"0": {
					"enable": true,
					"prefix_id": "oa",
					"model_ids": ["gpt-4o", "gpt-4o", "gpt-4o-mini"],
					"tags": [{"name": "Official"}, "official", {"name": "Prod"}],
					"auth_type": "bearer",
					"connection_type": "external",
					"headers": {"X-Custom": "1", "X-Num": 42}
				},
				"https://openrouter.ai/api/v1": {
					"enable": false,
					"prefix_id": "or",
					"headers": "{\"HTTP-Referer\":\"https://app.example.com\"}"
				},
				"2": {
					"azure": true
				}
			}
		},
		"ollama": {
			"enable": true,
			"base_urls": ["http://127.0.0.1:11434"],
			"api_configs": {
				"0": {
					"enable": true,
					"key": "ollama-token",
					"prefix_id": "local",
					"model_ids": ["llama3.2:latest"]
				}
			}
		}
	}`

	rows := parseOpenWebUIConfigUpstreams(raw)
	if len(rows) != 4 {
		t.Fatalf("expected 4 upstreams, got %d (%#v)", len(rows), rows)
	}

	if rows[0].Provider != "openai" || rows[0].BaseURL != "https://api.openai.com/v1" || rows[0].APIKey != "sk-openai" || !rows[0].Enabled || rows[0].PrefixID != "oa" {
		t.Fatalf("unexpected row 0: %#v", rows[0])
	}
	if !slices.Equal(rows[0].ModelIDs, []string{"gpt-4o", "gpt-4o-mini"}) {
		t.Fatalf("unexpected row 0 model_ids: %#v", rows[0].ModelIDs)
	}
	if !slices.Equal(rows[0].Tags, []string{"Official", "Prod"}) {
		t.Fatalf("unexpected row 0 tags: %#v", rows[0].Tags)
	}
	if rows[0].Headers["X-Custom"] != "1" || rows[0].Headers["X-Num"] != "42" {
		t.Fatalf("unexpected row 0 headers: %#v", rows[0].Headers)
	}

	if rows[1].Provider != "openai" || rows[1].Enabled || rows[1].PrefixID != "or" || rows[1].Headers["HTTP-Referer"] != "https://app.example.com" {
		t.Fatalf("unexpected row 1 (URL-keyed api_configs): %#v", rows[1])
	}
	if !rows[2].IsAzure {
		t.Fatalf("expected row 2 azure=true, got %#v", rows[2])
	}
	if rows[3].Provider != "ollama" || rows[3].BaseURL != "http://127.0.0.1:11434" || rows[3].APIKey != "ollama-token" || rows[3].PrefixID != "local" || !rows[3].Enabled {
		t.Fatalf("unexpected row 3 (ollama): %#v", rows[3])
	}
}

func TestParseOpenWebUIConfigUpstreamsDoubleEncodedAndDisabledGlobal(t *testing.T) {
	t.Parallel()

	raw := `"{\"openai\":{\"enable\":false,\"api_base_urls\":\"https://a.example.com/v1;https://b.example.com/v1\",\"api_keys\":\"k1;k2\"}}"`
	rows := parseOpenWebUIConfigUpstreams(raw)
	if len(rows) != 2 {
		t.Fatalf("expected 2 upstreams from double-encoded semicolon config, got %d (%#v)", len(rows), rows)
	}
	if rows[0].Enabled || rows[1].Enabled {
		t.Fatalf("expected both upstreams disabled when global openai.enable=false: %#v", rows)
	}
	if rows[0].APIKey != "k1" || rows[1].APIKey != "k2" {
		t.Fatalf("unexpected keys: %#v", rows)
	}
}

func TestBuildModelAndAccessGrantQueries(t *testing.T) {
	t.Parallel()

	full := buildModelImportQuery(modelQueryOptions{
		HasBaseModelID:   true,
		HasName:          true,
		HasIsActive:      true,
		HasMeta:          true,
		HasParams:        true,
		HasAccessControl: true,
	})
	if !strings.Contains(full, "CASE WHEN m.access_control IS NULL THEN 0 ELSE 1 END AS has_access_control") {
		t.Fatalf("expected null-aware access_control expression, got: %s", full)
	}
	if !strings.Contains(full, "COALESCE(m.is_active, TRUE) AS is_active") {
		t.Fatalf("expected is_active expression, got: %s", full)
	}

	minimal := buildModelImportQuery(modelQueryOptions{})
	if !strings.Contains(minimal, "0 AS has_access_control") || !strings.Contains(minimal, "TRUE AS is_active") {
		t.Fatalf("unexpected minimal model query: %s", minimal)
	}

	grantQuery := buildModelAccessGrantQuery(true)
	if !strings.Contains(grantQuery, `WHERE LOWER(CAST(ag.resource_type AS TEXT)) = 'model'`) {
		t.Fatalf("unexpected access_grant query: %s", grantQuery)
	}
}
