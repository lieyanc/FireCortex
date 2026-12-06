package channel

import (
	"context"
	"strings"

	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	"go.uber.org/zap"
)

// DiscoverRemoteModelIDs 使用给定连接参数探测远端模型目录（不落库），供外部导入预览与路由匹配使用。
func (s *Service) DiscoverRemoteModelIDs(
	ctx context.Context,
	compatible string,
	baseURL string,
	apiKey string,
	headersJSON string,
) ([]string, error) {
	if s == nil || s.llmClient == nil {
		return nil, ErrRemoteModelsUnavailable
	}
	normalizedBaseURL := strings.TrimSpace(baseURL)
	if err := s.validateUpstreamBaseURL(normalizedBaseURL); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, ErrNoActiveKey
	}
	normCompatible := normalizeCompatible(compatible)
	if normCompatible == "" {
		return nil, ErrInvalidCompatible
	}
	protocol, err := resolveRouteProtocol("", normCompatible, "", `["chat"]`)
	if err != nil {
		return nil, err
	}

	attributionReferer, attributionTitle := s.llmAttribution()
	items, err := s.llmClient.ListModels(ctx, llm.RouteConfig{
		Protocol:           protocol,
		BaseURL:            normalizedBaseURL,
		APIKey:             key,
		HeadersJSON:        strings.TrimSpace(headersJSON),
		ConnectTimeoutMS:   10000,
		ReadTimeoutMS:      10000,
		AttributionReferer: attributionReferer,
		AttributionTitle:   attributionTitle,
	})
	if err != nil {
		s.warn("openwebui_discover_remote_models_failed",
			zap.String("compatible", normCompatible),
			zap.String("base_url", normalizedBaseURL),
			zap.Error(err),
		)
		return nil, err
	}

	items = normalizeRemoteModelItems(items)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if id := strings.TrimSpace(item.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
