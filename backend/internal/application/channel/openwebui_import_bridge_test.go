package channel

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
)

type discoverRemoteModelsGatewayFake struct {
	lastRoute llm.RouteConfig
	items     []llm.ModelItem
	err       error
}

func (f *discoverRemoteModelsGatewayFake) Generate(context.Context, llm.RouteConfig, llm.GenerateInput) (*llm.GenerateOutput, error) {
	return nil, errors.New("not implemented")
}

func (f *discoverRemoteModelsGatewayFake) ListModels(_ context.Context, route llm.RouteConfig) ([]llm.ModelItem, error) {
	f.lastRoute = route
	return f.items, f.err
}

func TestDiscoverRemoteModelIDs(t *testing.T) {
	t.Parallel()

	gateway := &discoverRemoteModelsGatewayFake{
		items: []llm.ModelItem{
			{ID: "gpt-4o"},
			{ID: " gpt-4o "},
			{ID: "gpt-4o-mini"},
			{ID: ""},
		},
	}
	svc := NewServiceWithRuntime(config.NewRuntime(config.Config{AppName: "FireCortex"}), nil, nil, nil, gateway)

	ids, err := svc.DiscoverRemoteModelIDs(context.Background(), "openrouter", "https://openrouter.ai/api/v1", "sk-or-test", `{"X-Test":"1"}`)
	if err != nil {
		t.Fatalf("DiscoverRemoteModelIDs error = %v", err)
	}
	if !slices.Equal(ids, []string{"gpt-4o", "gpt-4o-mini"}) {
		t.Fatalf("unexpected discovered IDs: %#v", ids)
	}
	if gateway.lastRoute.Protocol != llm.AdapterOpenRouterResponses || gateway.lastRoute.APIKey != "sk-or-test" || gateway.lastRoute.HeadersJSON != `{"X-Test":"1"}` {
		t.Fatalf("unexpected route passed to gateway: %+v", gateway.lastRoute)
	}

	if _, err := svc.DiscoverRemoteModelIDs(context.Background(), "openai", "http://169.254.169.254/v1", "sk-test", ""); !errors.Is(err, ErrInvalidUpstreamBaseURL) {
		t.Fatalf("expected ErrInvalidUpstreamBaseURL for metadata URL, got %v", err)
	}
	if _, err := svc.DiscoverRemoteModelIDs(context.Background(), "openai", "https://api.openai.com/v1", "", ""); !errors.Is(err, ErrNoActiveKey) {
		t.Fatalf("expected ErrNoActiveKey for empty key, got %v", err)
	}
}
