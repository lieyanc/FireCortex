package conversation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
)

// ExecuteToolInput 定义工具执行入参。
type ExecuteToolInput struct {
	UserID         uint
	ConversationID uint
	RequestID      string
	ToolName       string
	ArgumentsJSON  string
	MCPConfig      *mcp.CallConfig
	UserAssertion  *mcpUserAssertionConfig
}

func (s *Service) executeToolCall(ctx context.Context, input ExecuteToolInput) (string, error) {
	toolName := strings.TrimSpace(input.ToolName)
	if toolName == "" {
		return "", fmt.Errorf("tool name is required")
	}
	if input.MCPConfig == nil {
		return "", fmt.Errorf("tool %s is not enabled for this run", toolName)
	}
	if s.mcpClient == nil {
		return "", fmt.Errorf("mcp client is not configured")
	}
	cfg := s.cfg.Snapshot()
	mcpCfg, err := applySignedUserContext(cfg, *input.MCPConfig, input)
	if err != nil {
		return "", err
	}
	mcpCfg, err = s.applySignedUserAssertion(ctx, cfg, mcpCfg, input)
	if err != nil {
		return "", err
	}

	limit := cfg.MCPMaxConcurrentCalls
	if limit <= 0 {
		limit = 8
	}

	return s.executeWithToolLimiter(ctx, limit, func() (string, error) {
		return s.callMCPWithRetry(ctx, mcpCfg, mcp.CallInput{
			ToolName:       toolName,
			ArgumentsJSON:  strings.TrimSpace(input.ArgumentsJSON),
			UserID:         input.UserID,
			ConversationID: input.ConversationID,
			RequestID:      strings.TrimSpace(input.RequestID),
		}, cfg.MCPToolRetryCount)
	})
}

// applySignedUserContext 将请求头中值等于 ${FIRECORTEX_SIGNED_USER_CONTEXT} 占位符的项
// 替换为本次工具调用签名的用户上下文。未配置占位符时原样返回，不改变现有行为；
// 签名失败时拒绝调用，避免 MCP 服务端收到没有用户上下文的请求。
//
// token 在一次工具调用中只签发一次，callMCPWithRetry 的各次重试携带同一个 jti：
// 首次请求可能已被服务端执行而只是响应丢失，重试沿用 jti 才能让服务端去重。
func applySignedUserContext(cfg config.Config, base mcp.CallConfig, input ExecuteToolInput) (mcp.CallConfig, error) {
	if len(base.Headers) == 0 {
		return base, nil
	}
	matched := false
	for _, value := range base.Headers {
		if strings.TrimSpace(value) == mcpauth.TemplateSignedUserContext {
			matched = true
			break
		}
	}
	if !matched {
		return base, nil
	}
	token, err := mcpauth.Sign(cfg.MCPUserContextSecret, mcpauth.Payload{
		UserID:         input.UserID,
		ConversationID: input.ConversationID,
		RequestID:      strings.TrimSpace(input.RequestID),
		Audience:       base.BaseURL,
		JTI:            uuid.NewString(),
		ExpiresAt:      time.Now().Add(mcpauth.DefaultTTL).Unix(),
	})
	if err != nil || token == "" {
		return mcp.CallConfig{}, fmt.Errorf("mcp user context signing failed")
	}
	expanded := make(map[string]string, len(base.Headers))
	for key, value := range base.Headers {
		if strings.TrimSpace(value) != mcpauth.TemplateSignedUserContext {
			expanded[key] = value
			continue
		}
		expanded[key] = token
	}
	base.Headers = expanded
	return base, nil
}

// applySignedUserAssertion 在 MCP 服务启用 signed_jwt 模式时按需查询用户角色与白名单外部身份，
// 签发短时 JWT 并注入 X-FireCortex-User-Assertion 请求头。
// 未配置签名密钥、身份查询失败或模式非法时 fail-closed 拒绝本次调用；
// 同一次调用的重试共享同一个 jti 以支持服务端幂等去重。
func (s *Service) applySignedUserAssertion(
	ctx context.Context,
	cfg config.Config,
	base mcp.CallConfig,
	input ExecuteToolInput,
) (mcp.CallConfig, error) {
	if input.UserAssertion == nil {
		return stripUserAssertionHeader(base), nil
	}
	mode := strings.ToLower(strings.TrimSpace(input.UserAssertion.Mode))
	if mode == "" || mode == domainmcp.UserAssertionModeNone {
		return stripUserAssertionHeader(base), nil
	}
	if mode != domainmcp.UserAssertionModeSignedJWT {
		return mcp.CallConfig{}, fmt.Errorf("unsupported mcp user assertion mode %q", input.UserAssertion.Mode)
	}
	if input.UserID == 0 {
		return mcp.CallConfig{}, fmt.Errorf("mcp user assertion requires authenticated user")
	}
	if strings.TrimSpace(cfg.MCPUserAssertionEd25519PrivateKey) == "" && strings.TrimSpace(cfg.MCPUserContextSecret) == "" {
		return mcp.CallConfig{}, fmt.Errorf("mcp user assertion signing failed: %w", mcpauth.ErrAssertionSigningKeyMissing)
	}
	audience, err := mcpauth.ResolveAssertionAudience(input.UserAssertion.Audience, base.BaseURL)
	if err != nil {
		return mcp.CallConfig{}, fmt.Errorf("mcp user assertion audience resolution failed: %w", err)
	}
	role, identities, err := s.resolveUserAssertionSubject(ctx, input.UserID, input.UserAssertion.ProviderSlugs)
	if err != nil {
		return mcp.CallConfig{}, fmt.Errorf("mcp user assertion identity lookup failed: %w", err)
	}

	ttl := mcpauth.DefaultAssertionTTL
	if cfg.MCPUserAssertionTTLSeconds > 0 {
		ttl = time.Duration(cfg.MCPUserAssertionTTLSeconds) * time.Second
	}
	now := time.Now()
	token, err := mcpauth.SignUserAssertionJWT(mcpauth.AssertionSignerConfig{
		Ed25519PrivateKey: cfg.MCPUserAssertionEd25519PrivateKey,
		SharedSecret:      cfg.MCPUserContextSecret,
		Issuer:            mcpauth.DefaultAssertionIssuer,
		TTL:               ttl,
	}, mcpauth.UserAssertionClaims{
		Issuer:         mcpauth.DefaultAssertionIssuer,
		Audience:       audience,
		IssuedAt:       now.Unix(),
		ExpiresAt:      now.Add(ttl).Unix(),
		JTI:            uuid.NewString(),
		UserID:         input.UserID,
		Role:           role,
		Identities:     identities,
		ConversationID: input.ConversationID,
		RequestID:      strings.TrimSpace(input.RequestID),
	})
	if err != nil || token == "" {
		return mcp.CallConfig{}, fmt.Errorf("mcp user assertion signing failed: %w", err)
	}

	expanded := make(map[string]string, len(base.Headers)+1)
	for key, value := range base.Headers {
		if strings.EqualFold(strings.TrimSpace(key), mcpauth.AssertionHeaderName) {
			continue
		}
		expanded[key] = value
	}
	expanded[mcpauth.AssertionHeaderName] = token
	base.Headers = expanded
	return base, nil
}

func stripUserAssertionHeader(base mcp.CallConfig) mcp.CallConfig {
	if len(base.Headers) == 0 {
		return base
	}
	hasAssertion := false
	for key := range base.Headers {
		if strings.EqualFold(strings.TrimSpace(key), mcpauth.AssertionHeaderName) {
			hasAssertion = true
			break
		}
	}
	if !hasAssertion {
		return base
	}
	filtered := make(map[string]string, len(base.Headers)-1)
	for key, value := range base.Headers {
		if strings.EqualFold(strings.TrimSpace(key), mcpauth.AssertionHeaderName) {
			continue
		}
		filtered[key] = value
	}
	base.Headers = filtered
	return base
}

func (s *Service) resolveUserAssertionSubject(
	ctx context.Context,
	userID uint,
	allowedProviderSlugs []string,
) (string, []mcpauth.UserAssertionIdentity, error) {
	if s.mcpUserLookup == nil {
		return "", nil, fmt.Errorf("user assertion lookup is not configured")
	}
	userItem, err := s.mcpUserLookup.GetByID(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	if userItem == nil {
		return "", nil, fmt.Errorf("user %d not found", userID)
	}
	role := strings.TrimSpace(userItem.Role)

	allowedSlugs := make(map[string]struct{}, len(allowedProviderSlugs))
	for _, rawSlug := range allowedProviderSlugs {
		slug := strings.ToLower(strings.TrimSpace(rawSlug))
		if slug == "" {
			continue
		}
		allowedSlugs[slug] = struct{}{}
	}
	identities := []mcpauth.UserAssertionIdentity{}
	if len(allowedSlugs) == 0 {
		return role, identities, nil
	}

	identitiesByUser, err := s.mcpUserLookup.ListUserIdentitiesByUserIDs(ctx, []uint{userID})
	if err != nil {
		return "", nil, err
	}
	userIdentities := identitiesByUser[userID]
	if len(userIdentities) == 0 {
		return role, identities, nil
	}
	providers, err := s.mcpUserLookup.ListIdentityProviders(ctx, true)
	if err != nil {
		return "", nil, err
	}
	providerSlugByID := make(map[uint]string, len(providers))
	for _, provider := range providers {
		slug := strings.ToLower(strings.TrimSpace(provider.Slug))
		if slug == "" {
			continue
		}
		providerSlugByID[provider.ID] = slug
	}

	seen := make(map[string]struct{}, len(userIdentities))
	for _, item := range userIdentities {
		slug, ok := providerSlugByID[item.ProviderID]
		if !ok {
			continue
		}
		if _, allowed := allowedSlugs[slug]; !allowed {
			continue
		}
		subject := strings.TrimSpace(item.ProviderSubject)
		if subject == "" {
			continue
		}
		dedupKey := slug + "\x00" + subject
		if _, exists := seen[dedupKey]; exists {
			continue
		}
		seen[dedupKey] = struct{}{}
		identities = append(identities, mcpauth.UserAssertionIdentity{
			Provider: slug,
			Subject:  subject,
		})
	}
	return role, identities, nil
}

func (s *Service) resolveMaxToolCallsPerRun() int {
	maxCalls := s.cfg.Snapshot().MCPMaxToolCallsPerRun
	if maxCalls <= 0 {
		maxCalls = 8
	}
	if maxCalls > 64 {
		maxCalls = 64
	}
	return maxCalls
}

func (s *Service) resolveMaxSelectedToolsPerMessage() int {
	maxTools := s.cfg.Snapshot().MCPMaxSelectedToolsPerMessage
	if maxTools <= 0 {
		maxTools = config.DefaultMCPMaxSelectedToolsPerMessage
	}
	if maxTools > config.MaxMCPSelectedToolsPerMessage {
		maxTools = config.MaxMCPSelectedToolsPerMessage
	}
	return maxTools
}

// ValidateSelectedToolIDs 校验单次消息选择的 MCP 工具数量。
func (s *Service) ValidateSelectedToolIDs(toolIDs []uint) error {
	if len(toolIDs) > s.resolveMaxSelectedToolsPerMessage() {
		return ErrTooManySelectedTools
	}
	return nil
}

func (s *Service) resolveMaxLLMCallsPerRun() int {
	maxCalls := s.cfg.Snapshot().MCPMaxLLMCallsPerRun
	if maxCalls <= 0 {
		maxCalls = 5
	}
	if maxCalls < 2 {
		maxCalls = 2
	}
	if maxCalls > 32 {
		maxCalls = 32
	}
	return maxCalls
}

func (s *Service) executeWithToolLimiter(
	ctx context.Context,
	limit int,
	fn func() (string, error),
) (string, error) {
	if fn == nil {
		return "", fmt.Errorf("tool execution function is nil")
	}
	if limit <= 0 {
		return fn()
	}

	limiter := s.getToolLimiter(limit)
	select {
	case limiter <- struct{}{}:
		defer func() { <-limiter }()
		return fn()
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Service) getToolLimiter(limit int) chan struct{} {
	if limit <= 0 {
		limit = 1
	}
	if value, ok := s.toolLimiters.Load(limit); ok {
		if limiter, castOK := value.(chan struct{}); castOK {
			return limiter
		}
	}
	created := make(chan struct{}, limit)
	actual, _ := s.toolLimiters.LoadOrStore(limit, created)
	limiter, ok := actual.(chan struct{})
	if !ok {
		return created
	}
	return limiter
}

func (s *Service) callMCPWithRetry(
	ctx context.Context,
	cfg mcp.CallConfig,
	input mcp.CallInput,
	retryCount int,
) (string, error) {
	if retryCount < 0 {
		retryCount = 0
	}

	var lastErr error
	for attempt := 0; attempt <= retryCount; attempt++ {
		output, err := s.mcpClient.CallTool(ctx, cfg, input)
		if err == nil {
			return output, nil
		}
		lastErr = err
		if attempt >= retryCount {
			break
		}

		backoff := time.Duration(100*(attempt+1)) * time.Millisecond
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	return "", lastErr
}
