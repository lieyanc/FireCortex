package personalprovider

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainpersonalprovider "github.com/lieyanc/FireCortex/backend/internal/domain/personalprovider"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/conv"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
)

// OpenWebUIProviderImportInput 描述从 OpenWebUI user.settings.directConnections 导入的单个个人模型服务。
type OpenWebUIProviderImportInput struct {
	Name     string
	BaseURL  string
	APIKey   string
	ModelIDs []string
	Enabled  bool
}

// OpenWebUIProviderImportOutcome 描述单条个人模型服务的导入结果。
type OpenWebUIProviderImportOutcome string

const (
	OpenWebUIProviderCreated OpenWebUIProviderImportOutcome = "created"
	OpenWebUIProviderMatched OpenWebUIProviderImportOutcome = "matched"
	OpenWebUIProviderSkipped OpenWebUIProviderImportOutcome = "skipped"
)

// ImportOpenWebUIProvider 以管理员迁移身份为用户导入个人模型服务（跳过远端实时探测，严格沿用地址策略、去重与密钥绑定加密）。
func (s *Service) ImportOpenWebUIProvider(
	ctx context.Context,
	ownerUserID uint,
	input OpenWebUIProviderImportInput,
	dryRun bool,
) (OpenWebUIProviderImportOutcome, error) {
	if s == nil || s.repo == nil || s.cfg == nil || ownerUserID == 0 {
		return OpenWebUIProviderSkipped, nil
	}
	policy := s.policy()
	endpoint, err := normalizeBaseURL(input.BaseURL, policy)
	if err != nil {
		return OpenWebUIProviderSkipped, nil
	}
	apiKey, err := normalizeAPIKey(input.APIKey)
	if err != nil {
		return OpenWebUIProviderSkipped, nil
	}
	name, err := normalizeName(input.Name, endpoint.Host)
	if err != nil {
		name = truncateRunes(endpoint.Host, maxNameRunes)
		if name == "" {
			return OpenWebUIProviderSkipped, nil
		}
	}

	protocol := inferOpenWebUIPersonalProtocol(endpoint.Host)
	existing, err := s.repo.ListByOwner(ctx, ownerUserID)
	if err != nil {
		return "", err
	}
	for _, item := range existing {
		if strings.EqualFold(strings.TrimRight(item.BaseURL, "/"), strings.TrimRight(endpoint.BaseURL, "/")) {
			return OpenWebUIProviderMatched, nil
		}
	}
	if len(existing) >= policy.MaxPerUser {
		return OpenWebUIProviderSkipped, nil
	}
	if dryRun {
		return OpenWebUIProviderCreated, nil
	}

	models := buildOpenWebUIPersonalModels(protocol, input.ModelIDs)
	publicID := conv.NormalizePublicID(uuid.NewString())
	encrypted, err := s.encryptKey(apiKey, ownerUserID, publicID)
	if err != nil {
		return "", err
	}
	status := domainpersonalprovider.StatusActive
	if !input.Enabled {
		status = domainpersonalprovider.StatusDisabled
	}
	if _, err := s.repo.Create(ctx, &domainpersonalprovider.Provider{
		PublicID:    publicID,
		OwnerUserID: ownerUserID,
		Name:        name,
		Protocol:    protocol,
		BaseURL:     endpoint.BaseURL,
		Host:        endpoint.Host,
		APIKeyEnc:   encrypted,
		KeyHint:     domainpersonalprovider.KeyHint(apiKey),
		Models:      models,
		Status:      status,
		Source:      domainpersonalprovider.SourceManual,
	}); err != nil {
		return "", err
	}
	return OpenWebUIProviderCreated, nil
}

func inferOpenWebUIPersonalProtocol(host string) string {
	lower := strings.ToLower(strings.TrimSpace(host))
	if lower == "openrouter.ai" || strings.HasSuffix(lower, ".openrouter.ai") {
		return llm.AdapterOpenRouterChat
	}
	return llm.AdapterOpenAIChatCompletions
}

func buildOpenWebUIPersonalModels(protocol string, modelIDs []string) []domainpersonalprovider.Model {
	if len(modelIDs) == 0 {
		return []domainpersonalprovider.Model{}
	}
	seen := make(map[string]struct{}, len(modelIDs))
	result := make([]domainpersonalprovider.Model, 0, min(len(modelIDs), maxModelsCount))
	for _, raw := range modelIDs {
		name := strings.TrimSpace(raw)
		if !domainpersonalprovider.IsValidModelName(name) {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		suggested := channel.SuggestExternalModelProtocols(protocol, name)
		protocols, ok := channel.NormalizeExternalModelProtocols(suggested)
		if !ok {
			protocols = []string{protocol}
		}
		result = append(result, domainpersonalprovider.Model{Name: name, Protocols: protocols})
		if len(result) >= maxModelsCount {
			break
		}
	}
	return result
}
