package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/mcpauth"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	portmcp "github.com/lieyanc/FireCortex/backend/internal/ports/mcp"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
	"github.com/lieyanc/FireCortex/backend/internal/shared/security"
)

const (
	toolWorkspaceList   = "workspace_list"
	toolWorkspaceRead   = "workspace_read"
	toolWorkspaceWrite  = "workspace_write"
	toolWorkspaceDelete = "workspace_delete"
	toolWorkspaceMove   = "workspace_move"
	toolWorkspaceSearch = "workspace_search"
	toolShellExec       = "shell_exec"

	maxToolReadBytes         = 128 * 1024 // 128 KiB per tool read for LLM context safety
	maxToolOutputChars       = 64 * 1024
	maxShellTimeoutSeconds   = 600
	defaultMCPToolTimeoutSec = 30
)

type resolvedTool struct {
	modelName        string
	rawName          string
	source           string
	riskLevel        string
	requiresApproval bool
	mcpBinding       *mcpBinding
}

// mcpUserAssertionConfig 保存单 MCP 服务快照的用户身份断言配置。
type mcpUserAssertionConfig struct {
	mode          string
	audience      string
	providerSlugs []string
}

type mcpBinding struct {
	config        portmcp.CallConfig
	serverID      uint
	serverName    string
	toolName      string
	userAssertion mcpUserAssertionConfig
}

type agentToolbox struct {
	definitions []llm.ToolDefinition
	byModelName map[string]resolvedTool
}

func (s *Service) buildToolbox(ctx context.Context, toolIDs []uint, requireApprovalTools []string) agentToolbox {
	explicitApprovals := normalizeNameSet(requireApprovalTools)
	box := agentToolbox{
		definitions: make([]llm.ToolDefinition, 0, 8+len(toolIDs)),
		byModelName: make(map[string]resolvedTool, 8+len(toolIDs)),
	}
	usedNames := make(map[string]int)

	registerBuiltin := func(name string, source string, risk string, description string, schema string) {
		usedNames[name] = 1
		box.definitions = append(box.definitions, llm.ToolDefinition{
			Name:        name,
			Description: description,
			InputSchema: json.RawMessage(schema),
		})
		_, explicit := explicitApprovals[strings.ToLower(name)]
		box.byModelName[name] = resolvedTool{
			modelName:        name,
			rawName:          name,
			source:           source,
			riskLevel:        risk,
			requiresApproval: explicit,
		}
	}

	registerBuiltin(
		toolWorkspaceList,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelLow,
		"List files and directories inside the user's persistent cloud workspace (fast, no sandbox required).",
		`{"type":"object","properties":{"path":{"type":"string","description":"Relative directory path inside workspace (empty or '.' for root)."},"depth":{"type":"integer","description":"Directory traversal depth (1-5, default 1)."}},"additionalProperties":false}`,
	)
	registerBuiltin(
		toolWorkspaceRead,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelLow,
		"Read file contents from the user's persistent cloud workspace (fast, no sandbox required).",
		`{"type":"object","properties":{"path":{"type":"string","description":"Relative file path inside workspace."},"offset":{"type":"integer","description":"Byte offset to start reading from (default 0)."},"limit":{"type":"integer","description":"Maximum bytes to read (default 65536, max 131072)."}},"required":["path"],"additionalProperties":false}`,
	)
	registerBuiltin(
		toolWorkspaceWrite,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelMedium,
		"Create or overwrite a text file in the user's persistent cloud workspace.",
		`{"type":"object","properties":{"path":{"type":"string","description":"Relative file path inside workspace."},"content":{"type":"string","description":"UTF-8 text content to write."},"create_dirs":{"type":"boolean","description":"Create missing parent directories automatically (default true)."}},"required":["path","content"],"additionalProperties":false}`,
	)
	registerBuiltin(
		toolWorkspaceDelete,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelMedium,
		"Delete a file or directory from the user's persistent cloud workspace.",
		`{"type":"object","properties":{"path":{"type":"string","description":"Relative file or directory path to delete."},"recursive":{"type":"boolean","description":"Allow deleting non-empty directories recursively."}},"required":["path"],"additionalProperties":false}`,
	)
	registerBuiltin(
		toolWorkspaceMove,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelMedium,
		"Move or rename a file or directory inside the user's persistent cloud workspace.",
		`{"type":"object","properties":{"src":{"type":"string","description":"Source path inside workspace."},"dst":{"type":"string","description":"Destination path inside workspace."}},"required":["src","dst"],"additionalProperties":false}`,
	)
	registerBuiltin(
		toolWorkspaceSearch,
		domainagent.ToolSourceWorkspace,
		domainagent.RiskLevelLow,
		"Search text files in the user's persistent cloud workspace by query string and optional glob.",
		`{"type":"object","properties":{"query":{"type":"string","description":"Search query string."},"glob":{"type":"string","description":"Optional filename glob filter (e.g. '*.py')."},"max_results":{"type":"integer","description":"Maximum matches to return (default 50)."}},"required":["query"],"additionalProperties":false}`,
	)
	registerBuiltin(
		toolShellExec,
		domainagent.ToolSourceSandbox,
		domainagent.RiskLevelMedium,
		"Execute a shell command inside an isolated, network-disabled sandbox mounted at the user's /workspace directory. Use only when code execution, compilation, or CLI tools are needed.",
		`{"type":"object","properties":{"command":{"type":"string","description":"Shell command to run via /bin/sh -c."},"workdir":{"type":"string","description":"Optional working directory relative to /workspace."},"timeout_seconds":{"type":"integer","description":"Optional timeout override in seconds."}},"required":["command"],"additionalProperties":false}`,
	)

	s.appendMCPTools(ctx, &box, usedNames, toolIDs, explicitApprovals)
	return box
}

func (s *Service) appendMCPTools(
	ctx context.Context,
	box *agentToolbox,
	usedNames map[string]int,
	toolIDs []uint,
	explicitApprovals map[string]struct{},
) {
	if len(toolIDs) == 0 || s.mcpRepo == nil || s.mcpClient == nil {
		return
	}
	cfg := config.Config{}
	if s.cfg != nil {
		cfg = s.cfg.Snapshot()
	}
	if !cfg.MCPEnable {
		return
	}

	uniqueIDs := dedupeUintIDs(toolIDs)
	tools, err := s.mcpRepo.ListToolsByIDs(ctx, uniqueIDs)
	if err != nil || len(tools) == 0 {
		return
	}

	serverCache := make(map[uint]*domainmcp.Server)
	for _, tool := range tools {
		if tool.Status != "active" {
			continue
		}
		server, ok := serverCache[tool.ServerID]
		if !ok {
			loaded, getErr := s.mcpRepo.GetServer(ctx, tool.ServerID)
			if getErr != nil || loaded == nil || loaded.Status != "active" {
				serverCache[tool.ServerID] = nil
				continue
			}
			if validateErr := security.ValidateTrustedOutboundHTTPURL(loaded.BaseURL); validateErr != nil {
				serverCache[tool.ServerID] = nil
				continue
			}
			server = loaded
			serverCache[tool.ServerID] = server
		}
		if server == nil {
			continue
		}
		authToken, decErr := decryptMCPToken(cfg, server.AuthTokenEnc)
		if decErr != nil {
			continue
		}
		modelName := nextUniqueToolName(llm.NormalizeToolName(tool.Name), usedNames)
		if modelName == "" {
			continue
		}
		schema := json.RawMessage(strings.TrimSpace(tool.InputSchemaJSON))
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		headers := parseJSONHeaders(server.HeadersJSON)
		timeoutMS := resolveMCPToolTimeoutMS(server.RequestTimeoutMS, cfg.MCPToolTimeoutSeconds)
		needsApproval := mcpToolRequiresApproval(tool, modelName, explicitApprovals)
		riskLevel := domainagent.RiskLevelMedium
		if needsApproval {
			riskLevel = domainagent.RiskLevelHigh
		}
		box.definitions = append(box.definitions, llm.ToolDefinition{
			Name:        modelName,
			Description: strings.TrimSpace(tool.Description),
			InputSchema: schema,
		})
		box.byModelName[modelName] = resolvedTool{
			modelName:        modelName,
			rawName:          tool.Name,
			source:           domainagent.ToolSourceMCP,
			riskLevel:        riskLevel,
			requiresApproval: needsApproval,
			mcpBinding: &mcpBinding{
				config: portmcp.CallConfig{
					BaseURL:   server.BaseURL,
					AuthToken: authToken,
					TimeoutMS: timeoutMS,
					Headers:   headers,
				},
				serverID:   server.ID,
				serverName: server.Name,
				toolName:   tool.Name,
				userAssertion: mcpUserAssertionConfig{
					mode:          strings.TrimSpace(server.UserAssertionMode),
					audience:      strings.TrimSpace(server.UserAssertionAudience),
					providerSlugs: append([]string(nil), server.UserAssertionProviderSlugs...),
				},
			},
		}
	}
}

// mcpToolRequiresApproval 判定指定 MCP 工具是否需要人工审批（HITL）。
// 工具自身标记 RequiresApproval 或单次运行的 requireApprovalTools 命中时均触发审批。
func mcpToolRequiresApproval(tool domainmcp.Tool, modelName string, explicitApprovals map[string]struct{}) bool {
	if tool.RequiresApproval {
		return true
	}
	if _, ok := explicitApprovals[strings.ToLower(strings.TrimSpace(modelName))]; ok {
		return true
	}
	if _, ok := explicitApprovals[strings.ToLower(strings.TrimSpace(tool.Name))]; ok {
		return true
	}
	return false
}

func resolveMCPToolTimeoutMS(serverTimeoutMS int, globalTimeoutSeconds int) int {
	if serverTimeoutMS > 0 {
		return serverTimeoutMS
	}
	if globalTimeoutSeconds > 0 {
		return globalTimeoutSeconds * 1000
	}
	return defaultMCPToolTimeoutSec * 1000
}

func (s *Service) executeToolCall(
	ctx context.Context,
	run domainagent.Run,
	requestID string,
	tool resolvedTool,
	call llm.ToolCall,
) (string, error) {
	wsCtx := portworkspace.WithRequestMeta(ctx, portworkspace.RequestMeta{
		RequestID:      requestID,
		ConversationID: formatOptionalConvID(run.ConversationID),
	})

	switch tool.source {
	case domainagent.ToolSourceWorkspace:
		return s.executeWorkspaceTool(wsCtx, run, tool.rawName, call.ArgumentsJSON)
	case domainagent.ToolSourceSandbox:
		return s.executeShellTool(ctx, run, requestID, call)
	case domainagent.ToolSourceMCP:
		return s.executeMCPTool(ctx, run, requestID, tool, call.ArgumentsJSON)
	default:
		return "", fmt.Errorf("unsupported tool source %q", tool.source)
	}
}

func (s *Service) executeWorkspaceTool(ctx context.Context, run domainagent.Run, name string, argsJSON string) (string, error) {
	switch name {
	case toolWorkspaceList:
		var args struct {
			Path  string `json:"path"`
			Depth int    `json:"depth"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		depth := args.Depth
		if depth <= 0 {
			depth = 1
		}
		if depth > 5 {
			depth = 5
		}
		res, err := s.workspaceClient.ListEntries(ctx, run.UserID, args.Path, depth)
		if err != nil {
			return "", err
		}
		return marshalToolOutput(map[string]any{
			"path":    res.Path,
			"entries": res.Entries,
		}), nil

	case toolWorkspaceRead:
		var args struct {
			Path   string `json:"path"`
			Offset int64  `json:"offset"`
			Limit  int64  `json:"limit"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		if strings.TrimSpace(args.Path) == "" {
			return "", fmt.Errorf("path is required")
		}
		limit := args.Limit
		if limit <= 0 || limit > maxToolReadBytes {
			limit = maxToolReadBytes
		}
		res, err := s.workspaceClient.ReadFile(ctx, run.UserID, args.Path, args.Offset, limit)
		if err != nil {
			return "", err
		}
		out := map[string]any{
			"path":      res.Path,
			"size":      res.Size,
			"offset":    res.Offset,
			"truncated": res.Truncated,
			"mimeType":  res.MimeType,
		}
		if utf8.Valid(res.Content) {
			out["encoding"] = "utf-8"
			out["content"] = string(res.Content)
		} else {
			out["encoding"] = "base64"
			out["contentBase64"] = base64.StdEncoding.EncodeToString(res.Content)
		}
		return marshalToolOutput(out), nil

	case toolWorkspaceWrite:
		var args struct {
			Path       string `json:"path"`
			Content    string `json:"content"`
			CreateDirs *bool  `json:"create_dirs"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		if strings.TrimSpace(args.Path) == "" {
			return "", fmt.Errorf("path is required")
		}
		createDirs := true
		if args.CreateDirs != nil {
			createDirs = *args.CreateDirs
		}
		res, err := s.workspaceClient.WriteFile(ctx, run.UserID, args.Path, []byte(args.Content), createDirs)
		if err != nil {
			return "", err
		}
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeArtifactChanged, map[string]any{
			"path":   res.Path,
			"action": "modified",
			"size":   res.Size,
			"source": toolWorkspaceWrite,
		})
		return marshalToolOutput(map[string]any{
			"path":    res.Path,
			"size":    res.Size,
			"modTime": res.ModTime,
		}), nil

	case toolWorkspaceDelete:
		var args struct {
			Path      string `json:"path"`
			Recursive bool   `json:"recursive"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		if strings.TrimSpace(args.Path) == "" {
			return "", fmt.Errorf("path is required")
		}
		if err := s.workspaceClient.DeleteEntry(ctx, run.UserID, args.Path, args.Recursive); err != nil {
			return "", err
		}
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeArtifactChanged, map[string]any{
			"path":   args.Path,
			"action": "deleted",
			"source": toolWorkspaceDelete,
		})
		return marshalToolOutput(map[string]any{"deleted": true, "path": args.Path}), nil

	case toolWorkspaceMove:
		var args struct {
			Src string `json:"src"`
			Dst string `json:"dst"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		if strings.TrimSpace(args.Src) == "" || strings.TrimSpace(args.Dst) == "" {
			return "", fmt.Errorf("src and dst are required")
		}
		res, err := s.workspaceClient.MoveEntry(ctx, run.UserID, args.Src, args.Dst)
		if err != nil {
			return "", err
		}
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeArtifactChanged, map[string]any{
			"path":   res.Dst,
			"src":    res.Src,
			"action": "moved",
			"source": toolWorkspaceMove,
		})
		return marshalToolOutput(map[string]any{"src": res.Src, "dst": res.Dst}), nil

	case toolWorkspaceSearch:
		var args struct {
			Query      string `json:"query"`
			Glob       string `json:"glob"`
			MaxResults int    `json:"max_results"`
		}
		if err := decodeToolArgs(argsJSON, &args); err != nil {
			return "", err
		}
		if strings.TrimSpace(args.Query) == "" {
			return "", fmt.Errorf("query is required")
		}
		maxResults := args.MaxResults
		if maxResults <= 0 || maxResults > 200 {
			maxResults = 50
		}
		res, err := s.workspaceClient.SearchFiles(ctx, run.UserID, args.Query, args.Glob, maxResults)
		if err != nil {
			return "", err
		}
		return marshalToolOutput(map[string]any{
			"matches":   res.Matches,
			"truncated": res.Truncated,
		}), nil

	default:
		return "", fmt.Errorf("unknown workspace tool %q", name)
	}
}

func (s *Service) executeShellTool(ctx context.Context, run domainagent.Run, requestID string, call llm.ToolCall) (string, error) {
	var args struct {
		Command        string `json:"command"`
		Workdir        string `json:"workdir"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decodeToolArgs(call.ArgumentsJSON, &args); err != nil {
		return "", err
	}
	command := strings.TrimSpace(args.Command)
	if command == "" {
		return "", fmt.Errorf("command is required")
	}

	timeout := s.resolveCommandTimeout()
	if args.TimeoutSeconds > 0 {
		clamped := args.TimeoutSeconds
		if clamped > maxShellTimeoutSeconds {
			clamped = maxShellTimeoutSeconds
		}
		timeout = time.Duration(clamped) * time.Second
	}

	execReq := portsandbox.ExecRequest{
		UserID:         run.UserID,
		SessionID:      run.RunID,
		ConversationID: formatOptionalConvID(run.ConversationID),
		RequestID:      requestID,
		Command:        command,
		Workdir:        strings.TrimSpace(args.Workdir),
		TimeoutMS:      timeout.Milliseconds(),
	}

	var activeSandboxID string
	resp, err := s.sandboxClient.ExecStream(ctx, execReq, func(ev portsandbox.StreamEvent) error {
		switch ev.Type {
		case portsandbox.StreamEventStarted:
			activeSandboxID = ev.SandboxID
		case portsandbox.StreamEventStdout, portsandbox.StreamEventStderr:
			if ev.Chunk != "" {
				s.emitEvent(ctx, run.RunID, domainagent.EventTypeTerminalChunk, map[string]any{
					"toolCallId": call.ToolCallID,
					"sandboxId":  activeSandboxID,
					"stream":     ev.Type,
					"chunk":      ev.Chunk,
				})
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	for _, artifact := range resp.ChangedArtifacts {
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeArtifactChanged, map[string]any{
			"path":   artifact.Path,
			"action": artifact.Action,
			"size":   artifact.Size,
			"source": toolShellExec,
		})
	}

	return marshalToolOutput(map[string]any{
		"sandboxId":        resp.SandboxID,
		"exitCode":         resp.ExitCode,
		"stdout":           truncateString(resp.Stdout, maxToolOutputChars),
		"stderr":           truncateString(resp.Stderr, maxToolOutputChars),
		"stdoutTruncated":  resp.StdoutTruncated,
		"stderrTruncated":  resp.StderrTruncated,
		"durationMs":       resp.DurationMS,
		"timedOut":         resp.TimedOut,
		"oomKilled":        resp.OOMKilled,
		"changedArtifacts": resp.ChangedArtifacts,
	}), nil
}

func (s *Service) executeMCPTool(ctx context.Context, run domainagent.Run, requestID string, tool resolvedTool, argsJSON string) (string, error) {
	if s.mcpClient == nil || tool.mcpBinding == nil {
		return "", fmt.Errorf("mcp tool %q is unavailable", tool.rawName)
	}
	cfg := config.Config{}
	if s.cfg != nil {
		cfg = s.cfg.Snapshot()
	}
	mcpCfg, err := applyMCPSignedUserContext(cfg, tool.mcpBinding.config, run, requestID)
	if err != nil {
		return "", err
	}
	mcpCfg, err = s.applyMCPSignedUserAssertion(ctx, cfg, mcpCfg, tool.mcpBinding.userAssertion, run, requestID)
	if err != nil {
		return "", err
	}
	output, err := s.callMCPWithRetry(ctx, mcpCfg, portmcp.CallInput{
		ToolName:       tool.mcpBinding.toolName,
		ArgumentsJSON:  strings.TrimSpace(argsJSON),
		UserID:         run.UserID,
		ConversationID: run.ConversationID,
		RequestID:      strings.TrimSpace(requestID),
	}, cfg.MCPToolRetryCount)
	if err != nil {
		return "", err
	}
	return truncateString(output, maxToolOutputChars), nil
}

// applyMCPSignedUserContext 将请求头中值等于 ${FIRECORTEX_SIGNED_USER_CONTEXT} 占位符的项
// 替换为本次工具调用签名的用户上下文；签名失败时 fail-closed 拒绝调用，且单次调用重试共享同一个 jti。
func applyMCPSignedUserContext(cfg config.Config, base portmcp.CallConfig, run domainagent.Run, requestID string) (portmcp.CallConfig, error) {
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
		UserID:         run.UserID,
		ConversationID: run.ConversationID,
		RequestID:      strings.TrimSpace(requestID),
		Audience:       base.BaseURL,
		JTI:            uuid.NewString(),
		ExpiresAt:      time.Now().Add(mcpauth.DefaultTTL).Unix(),
	})
	if err != nil || token == "" {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user context signing failed")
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

// applyMCPSignedUserAssertion 在 MCP 服务启用 signed_jwt 模式时按需查询用户角色与白名单外部身份，
// 签发短时 JWT 并注入 X-FireCortex-User-Assertion 请求头；在 none 模式下剥离保留头。
// 未配置签名密钥、身份查询失败或模式非法时 fail-closed 拒绝调用；重试共享同一个 jti。
func (s *Service) applyMCPSignedUserAssertion(
	ctx context.Context,
	cfg config.Config,
	base portmcp.CallConfig,
	assertion mcpUserAssertionConfig,
	run domainagent.Run,
	requestID string,
) (portmcp.CallConfig, error) {
	mode := strings.ToLower(strings.TrimSpace(assertion.mode))
	if mode == "" || mode == domainmcp.UserAssertionModeNone {
		return stripMCPUserAssertionHeader(base), nil
	}
	if mode != domainmcp.UserAssertionModeSignedJWT {
		return portmcp.CallConfig{}, fmt.Errorf("unsupported mcp user assertion mode %q", assertion.mode)
	}
	if run.UserID == 0 {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user assertion requires authenticated user")
	}
	if strings.TrimSpace(cfg.MCPUserAssertionEd25519PrivateKey) == "" && strings.TrimSpace(cfg.MCPUserContextSecret) == "" {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user assertion signing failed: %w", mcpauth.ErrAssertionSigningKeyMissing)
	}
	audience, err := mcpauth.ResolveAssertionAudience(assertion.audience, base.BaseURL)
	if err != nil {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user assertion audience resolution failed: %w", err)
	}
	role, identities, err := s.resolveMCPUserAssertionSubject(ctx, run.UserID, assertion.providerSlugs)
	if err != nil {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user assertion identity lookup failed: %w", err)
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
		UserID:         run.UserID,
		Role:           role,
		Identities:     identities,
		ConversationID: run.ConversationID,
		RequestID:      strings.TrimSpace(requestID),
	})
	if err != nil || token == "" {
		return portmcp.CallConfig{}, fmt.Errorf("mcp user assertion signing failed: %w", err)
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

func stripMCPUserAssertionHeader(base portmcp.CallConfig) portmcp.CallConfig {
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

func (s *Service) resolveMCPUserAssertionSubject(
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

func (s *Service) callMCPWithRetry(
	ctx context.Context,
	cfg portmcp.CallConfig,
	input portmcp.CallInput,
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

func decodeToolArgs(raw string, dst any) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = "{}"
	}
	if err := json.Unmarshal([]byte(trimmed), dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %w", err)
	}
	return nil
}

func marshalToolOutput(payload any) string {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "{}"
	}
	return truncateString(string(raw), maxToolOutputChars)
}

func truncateString(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + "...[truncated]"
}

func formatOptionalConvID(id uint) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(uint64(id), 10)
}

func normalizeNameSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		if trimmed := strings.ToLower(strings.TrimSpace(n)); trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	return set
}

func dedupeUintIDs(items []uint) []uint {
	seen := make(map[uint]struct{}, len(items))
	out := make([]uint, 0, len(items))
	for _, id := range items {
		if id == 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func nextUniqueToolName(base string, used map[string]int) string {
	value := strings.TrimSpace(base)
	if value == "" {
		return ""
	}
	count := used[value]
	used[value] = count + 1
	if count == 0 {
		return value
	}
	suffix := "_" + strconv.Itoa(count+1)
	if len(value)+len(suffix) > 64 {
		value = value[:64-len(suffix)]
	}
	return value + suffix
}

func decryptMCPToken(cfg config.Config, encrypted string) (string, error) {
	if strings.TrimSpace(encrypted) == "" {
		return "", nil
	}
	keyring, err := cfg.Keyring()
	if err != nil {
		return "", err
	}
	return keyring.DecryptString(encrypted)
}

func parseJSONHeaders(raw string) map[string]string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]string{}
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(parsed))
	for k, v := range parsed {
		if key := strings.TrimSpace(k); key != "" {
			out[key] = strings.TrimSpace(v)
		}
	}
	return out
}
