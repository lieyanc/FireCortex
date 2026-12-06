package openwebui

import (
	"slices"
	"strings"
	"testing"
)

func TestSetNestedConfigValueAndParsers(t *testing.T) {
	t.Parallel()

	cfg := make(map[string]any)
	set := func(path string, val any) {
		setNestedConfigValue(cfg, strings.Split(path, "."), val)
	}
	set("ui.enable_signup", true)
	set("direct.enable", true)
	set("ui.default_models", "gpt-4o, claude-3-5-sonnet")
	set("task.model.external", "gpt-4o-mini")
	set("task.title.prompt_template", "Summarize: {{MESSAGES}}")
	set("task.tags.prompt_template", "Tag: {{MESSAGES}}")
	set("rag.embedding_engine", "openai")
	set("rag.openai_api_base_url", "https://api.openai.com/v1")
	set("rag.openai_api_key", "sk-emb")
	set("rag.embedding_model", "text-embedding-3-small")
	set("rag.chunk_size", float64(1024))
	set("rag.chunk_overlap", float64(128))
	set("rag.top_k", float64(8))
	set("rag.enable_hybrid_search", true)
	set("rag.relevance_threshold", float64(0.55))
	set("ui.banners", []any{
		map[string]any{
			"id":          "b1",
			"type":        "warning",
			"title":       "Maintenance",
			"content":     "Scheduled maintenance tonight",
			"dismissible": false,
		},
	})
	set("tool_server.connections", []any{
		map[string]any{
			"id":        "mcp-1",
			"type":      "mcp",
			"url":       "https://mcp.example.com/sse",
			"auth_type": "bearer",
			"key":       "secret-token",
			"config": map[string]any{
				"enable": true,
				"name":   "Docs MCP",
			},
			"headers": map[string]any{
				"X-Tenant": "acme",
			},
		},
		map[string]any{
			"id":   "openapi-1",
			"type": "openapi",
			"url":  "https://openapi.example.com",
		},
	})

	settings := parseOpenWebUISystemSettings(cfg)
	if settings.EnableSignup == nil || !*settings.EnableSignup {
		t.Fatalf("expected EnableSignup=true, got %+v", settings.EnableSignup)
	}
	if settings.EnableDirectConnections == nil || !*settings.EnableDirectConnections {
		t.Fatalf("expected EnableDirectConnections=true")
	}
	if !slices.Equal(settings.DefaultModels, []string{"gpt-4o", "claude-3-5-sonnet"}) {
		t.Fatalf("unexpected DefaultModels: %#v", settings.DefaultModels)
	}
	if settings.TaskModel != "gpt-4o-mini" || settings.TitleGenPrompt != "Summarize: {{MESSAGES}}" || settings.TagsGenPrompt != "Tag: {{MESSAGES}}" {
		t.Fatalf("unexpected task settings: %+v", settings)
	}
	if settings.EmbeddingEngine != "openai" || settings.EmbeddingOpenAIBaseURL != "https://api.openai.com/v1" || settings.EmbeddingOpenAIAPIKey != "sk-emb" || settings.EmbeddingModel != "text-embedding-3-small" {
		t.Fatalf("unexpected embedding settings: %+v", settings)
	}
	if settings.RAGChunkSize == nil || *settings.RAGChunkSize != 1024 ||
		settings.RAGChunkOverlap == nil || *settings.RAGChunkOverlap != 128 ||
		settings.RAGTopK == nil || *settings.RAGTopK != 8 ||
		settings.RAGHybridSearch == nil || !*settings.RAGHybridSearch ||
		settings.RAGRelevanceThreshold == nil || *settings.RAGRelevanceThreshold != 0.55 {
		t.Fatalf("unexpected RAG settings: %+v", settings)
	}

	banners := parseOpenWebUIBanners(cfg)
	if len(banners) != 1 || banners[0].Title != "Maintenance" || banners[0].Type != "warning" || banners[0].Dismissible {
		t.Fatalf("unexpected banners: %+v", banners)
	}

	servers := parseOpenWebUIMCPServers(cfg)
	if len(servers) != 2 {
		t.Fatalf("expected 2 raw tool server entries, got %d (%+v)", len(servers), servers)
	}
	if servers[0].Name != "Docs MCP" || servers[0].Key != "secret-token" || servers[0].Headers["X-Tenant"] != "acme" || !servers[0].Enabled {
		t.Fatalf("unexpected MCP server row: %+v", servers[0])
	}
	if servers[1].Type != "openapi" {
		t.Fatalf("unexpected second tool server row: %+v", servers[1])
	}
}

func TestExtractKnowledgeDataFileIDs(t *testing.T) {
	t.Parallel()

	ids := mergeOpenWebUIGroupMemberIDs(extractKnowledgeDataFileIDs(`{"file_ids":["f1","f2","f1"," "]}`), []string{"f2", "f3"})
	if !slices.Equal(ids, []string{"f1", "f2", "f3"}) {
		t.Fatalf("unexpected merged file ids: %#v", ids)
	}
}
