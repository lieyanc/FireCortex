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

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	domainmcp "github.com/lieyanc/FireCortex/backend/internal/domain/mcp"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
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

type mcpBinding struct {
	config     portmcp.CallConfig
	serverID   uint
	serverName string
	toolName   string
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

	timeoutMS := cfg.MCPToolTimeoutSeconds * 1000
	if timeoutMS <= 0 {
		timeoutMS = defaultMCPToolTimeoutSec * 1000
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
			},
		}
	}
}

// mcpToolRequiresApproval 判定指定 MCP 工具是否需要人工审批（HITL）。
// Phase 0 合并 tool.RequiresApproval 字段后可在此处直接叠加校验。
func mcpToolRequiresApproval(tool domainmcp.Tool, modelName string, explicitApprovals map[string]struct{}) bool {
	if _, ok := explicitApprovals[strings.ToLower(strings.TrimSpace(modelName))]; ok {
		return true
	}
	if _, ok := explicitApprovals[strings.ToLower(strings.TrimSpace(tool.Name))]; ok {
		return true
	}
	return false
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
	output, err := s.mcpClient.CallTool(ctx, tool.mcpBinding.config, portmcp.CallInput{
		ToolName:       tool.mcpBinding.toolName,
		ArgumentsJSON:  argsJSON,
		UserID:         run.UserID,
		ConversationID: run.ConversationID,
		RequestID:      requestID,
	})
	if err != nil {
		return "", err
	}
	return truncateString(output, maxToolOutputChars), nil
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
