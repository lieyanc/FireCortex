// Package sandboxd 提供纯 Go 的 sandboxd Wire Contract v1 客户端适配器，
// 同时实现 ports/workspace.Client 与 ports/sandbox.Client。
// 支持同机 Unix Domain Socket（unix://）以及远程 HTTP/HTTPS（含可选 mTLS 与 Bearer 鉴权）。
package sandboxd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	platformtracing "github.com/lieyanc/FireCortex/backend/internal/infra/observability/tracing"
	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
)

const (
	defaultRPCTimeout      = 60 * time.Second
	maxResponseBodyBytes   = 64 * 1024 * 1024 // 64 MiB
	maxSSELineBytes        = 16 * 1024 * 1024 // 16 MiB
	unixSyntheticBaseHost  = "http://sandboxd.local"
	defaultConnectTimeout  = 10 * time.Second
	defaultIdleConnTimeout = 90 * time.Second
)

// ClientConfig 描述 sandboxd 客户端连接配置。
type ClientConfig struct {
	Endpoint    string
	AuthToken   string
	TLSCAFile   string
	TLSCertFile string
	TLSKeyFile  string
	Timeout     time.Duration
}

// Client 实现与独立 sandboxd 进程的通信。
type Client struct {
	baseURL      string
	authToken    string
	transport    *http.Transport
	rpcClient    *http.Client
	streamClient *http.Client
}

var (
	_ portworkspace.Client = (*Client)(nil)
	_ portsandbox.Client   = (*Client)(nil)
)

// NewClient 根据配置构造 sandboxd 客户端（支持 unix://、http://、https:// 及可选 mTLS）。
func NewClient(cfg ClientConfig) (*Client, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, errors.New("sandboxd endpoint is empty")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed == nil {
		return nil, fmt.Errorf("invalid sandboxd endpoint %q: %w", endpoint, err)
	}

	dialer := &net.Dialer{
		Timeout:   defaultConnectTimeout,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       defaultIdleConnTimeout,
		TLSHandshakeTimeout:   defaultConnectTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}

	var baseURL string
	switch strings.ToLower(strings.TrimSpace(parsed.Scheme)) {
	case "unix":
		socketPath := resolveUnixSocketPath(parsed)
		if socketPath == "" {
			return nil, fmt.Errorf("sandboxd unix endpoint %q is missing socket path", endpoint)
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		}
		baseURL = unixSyntheticBaseHost
	case "http":
		if strings.TrimSpace(parsed.Host) == "" {
			return nil, fmt.Errorf("sandboxd http endpoint %q is missing host", endpoint)
		}
		transport.DialContext = dialer.DialContext
		baseURL = strings.TrimRight(parsed.String(), "/")
	case "https":
		if strings.TrimSpace(parsed.Host) == "" {
			return nil, fmt.Errorf("sandboxd https endpoint %q is missing host", endpoint)
		}
		tlsCfg, tlsErr := buildTLSConfig(cfg.TLSCAFile, cfg.TLSCertFile, cfg.TLSKeyFile)
		if tlsErr != nil {
			return nil, tlsErr
		}
		transport.DialContext = dialer.DialContext
		transport.TLSClientConfig = tlsCfg
		baseURL = strings.TrimRight(parsed.String(), "/")
	default:
		return nil, fmt.Errorf("unsupported sandboxd endpoint scheme %q", parsed.Scheme)
	}

	rpcTimeout := cfg.Timeout
	if rpcTimeout <= 0 {
		rpcTimeout = defaultRPCTimeout
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	rt := platformtracing.NewHTTPTransport(transport)
	return &Client{
		baseURL:   baseURL,
		authToken: strings.TrimSpace(cfg.AuthToken),
		transport: transport,
		rpcClient: &http.Client{
			Transport:     rt,
			Timeout:       rpcTimeout,
			CheckRedirect: noRedirect,
		},
		streamClient: &http.Client{
			Transport:     rt,
			CheckRedirect: noRedirect,
		},
	}, nil
}

// CloseIdleConnections 释放底层空闲连接。
func (c *Client) CloseIdleConnections() {
	if c == nil || c.transport == nil {
		return
	}
	c.transport.CloseIdleConnections()
}

func resolveUnixSocketPath(parsed *url.URL) string {
	if parsed == nil {
		return ""
	}
	if parsed.Host != "" {
		return filepathJoinUnix(parsed.Host, parsed.Path)
	}
	return strings.TrimSpace(parsed.Path)
}

func filepathJoinUnix(host string, path string) string {
	if path == "" {
		return host
	}
	if strings.HasPrefix(path, "/") {
		return host + path
	}
	return host + "/" + path
}

func buildTLSConfig(caFile string, certFile string, keyFile string) (*tls.Config, error) {
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	caPath := strings.TrimSpace(caFile)
	if caPath != "" {
		pemBytes, err := os.ReadFile(caPath)
		if err != nil {
			return nil, fmt.Errorf("read sandboxd tls ca file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("parse sandboxd tls ca file %q: no valid certificates", caPath)
		}
		tlsCfg.RootCAs = pool
	}
	certPath := strings.TrimSpace(certFile)
	keyPath := strings.TrimSpace(keyFile)
	if certPath != "" || keyPath != "" {
		if certPath == "" || keyPath == "" {
			return nil, errors.New("sandboxd mTLS requires both cert and key files")
		}
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("load sandboxd mTLS keypair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	return tlsCfg, nil
}

// ── Wire DTOs (matching sandboxd Wire Contract v1) ─────────────────────────

type wireErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type wireEntry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	IsDir    bool      `json:"isDir"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	MimeType string    `json:"mimeType"`
}

type wireListEntriesResponse struct {
	Path    string      `json:"path"`
	Entries []wireEntry `json:"entries"`
}

type wireReadFileResponse struct {
	Path          string    `json:"path"`
	ContentBase64 string    `json:"contentBase64"`
	Size          int64     `json:"size"`
	Offset        int64     `json:"offset"`
	Truncated     bool      `json:"truncated"`
	MimeType      string    `json:"mimeType"`
	ModTime       time.Time `json:"modTime"`
}

type wireWriteFileRequest struct {
	Path          string `json:"path"`
	ContentBase64 string `json:"contentBase64"`
	CreateDirs    bool   `json:"createDirs"`
}

type wireWriteFileResponse struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

type wireMoveRequest struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

type wireMoveResponse struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

type wireSearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

type wireSearchResponse struct {
	Matches   []wireSearchMatch `json:"matches"`
	Truncated bool              `json:"truncated"`
}

type wireQuotaResponse struct {
	UsedBytes  int64 `json:"usedBytes"`
	MaxBytes   int64 `json:"maxBytes"`
	UsedInodes int64 `json:"usedInodes"`
	MaxInodes  int64 `json:"maxInodes"`
}

type wireExecRequest struct {
	UserID         string            `json:"userId"`
	SessionID      string            `json:"sessionId"`
	ConversationID string            `json:"conversationId,omitempty"`
	RequestID      string            `json:"requestId,omitempty"`
	Command        string            `json:"command"`
	Workdir        string            `json:"workdir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutMS      int64             `json:"timeoutMs,omitempty"`
}

type wireResourceUsage struct {
	CPUTimeMS       int64 `json:"cpuTimeMs"`
	PeakMemoryBytes int64 `json:"peakMemoryBytes"`
}

type wireChangedArtifact struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Size   int64  `json:"size"`
}

type wireExecResponse struct {
	SandboxID        string                `json:"sandboxId"`
	ExitCode         int                   `json:"exitCode"`
	Stdout           string                `json:"stdout"`
	Stderr           string                `json:"stderr"`
	StdoutTruncated  bool                  `json:"stdoutTruncated"`
	StderrTruncated  bool                  `json:"stderrTruncated"`
	DurationMS       int64                 `json:"durationMs"`
	TimedOut         bool                  `json:"timedOut"`
	OOMKilled        bool                  `json:"oomKilled"`
	ResourceUsage    wireResourceUsage     `json:"resourceUsage"`
	ChangedArtifacts []wireChangedArtifact `json:"changedArtifacts"`
}

type wireReleaseRequest struct {
	UserID    string `json:"userId"`
	SessionID string `json:"sessionId"`
}

type wireStatsCounters struct {
	TotalExecs        int64 `json:"totalExecs"`
	WarmHits          int64 `json:"warmHits"`
	ColdStarts        int64 `json:"coldStarts"`
	SessionReuses     int64 `json:"sessionReuses"`
	LRUEvictions      int64 `json:"lruEvictions"`
	Timeouts          int64 `json:"timeouts"`
	OOMKills          int64 `json:"oomKills"`
	QuotaRejections   int64 `json:"quotaRejections"`
	SymlinkRejections int64 `json:"symlinkRejections"`
}

type wireStatsResponse struct {
	Runtime          string            `json:"runtime"`
	WarmPoolCount    int               `json:"warmPoolCount"`
	WarmPoolTarget   int               `json:"warmPoolTarget"`
	ActiveSandboxes  int               `json:"activeSandboxes"`
	IdleSandboxes    int               `json:"idleSandboxes"`
	MaxSandboxes     int               `json:"maxSandboxes"`
	QueueDepth       int               `json:"queueDepth"`
	MaxQueueDepth    int               `json:"maxQueueDepth"`
	DiskUsedBytes    int64             `json:"diskUsedBytes"`
	DiskTotalBytes   int64             `json:"diskTotalBytes"`
	MemoryUsedBytes  int64             `json:"memoryUsedBytes"`
	MemoryTotalBytes int64             `json:"memoryTotalBytes"`
	Counters         wireStatsCounters `json:"counters"`
}

// ── Workspace Port Implementation ──────────────────────────────────────────

func formatUserID(userID uint) string {
	return strconv.FormatUint(uint64(userID), 10)
}

func (c *Client) ListEntries(ctx context.Context, userID uint, path string, depth int) (*portworkspace.ListEntriesResult, error) {
	query := url.Values{}
	if path != "" {
		query.Set("path", path)
	}
	if depth > 0 {
		query.Set("depth", strconv.Itoa(depth))
	}
	endpoint := fmt.Sprintf("/v1/workspaces/%s/entries", url.PathEscape(formatUserID(userID)))
	if encoded := query.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	var wire wireListEntriesResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodGet, endpoint, nil, &wire); err != nil {
		return nil, err
	}
	entries := make([]portworkspace.Entry, 0, len(wire.Entries))
	for _, item := range wire.Entries {
		entries = append(entries, portworkspace.Entry{
			Name:     item.Name,
			Path:     item.Path,
			IsDir:    item.IsDir,
			Size:     item.Size,
			ModTime:  item.ModTime,
			MimeType: item.MimeType,
		})
	}
	return &portworkspace.ListEntriesResult{
		Path:    wire.Path,
		Entries: entries,
	}, nil
}

func (c *Client) ReadFile(ctx context.Context, userID uint, path string, offset int64, limit int64) (*portworkspace.ReadFileResult, error) {
	query := url.Values{}
	query.Set("path", path)
	if offset > 0 {
		query.Set("offset", strconv.FormatInt(offset, 10))
	}
	if limit > 0 {
		query.Set("limit", strconv.FormatInt(limit, 10))
	}
	endpoint := fmt.Sprintf("/v1/workspaces/%s/file?%s", url.PathEscape(formatUserID(userID)), query.Encode())

	var wire wireReadFileResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodGet, endpoint, nil, &wire); err != nil {
		return nil, err
	}
	decoded, err := base64.StdEncoding.DecodeString(wire.ContentBase64)
	if err != nil {
		return nil, fmt.Errorf("decode sandboxd file content: %w", err)
	}
	return &portworkspace.ReadFileResult{
		Path:      wire.Path,
		Content:   decoded,
		Size:      wire.Size,
		Offset:    wire.Offset,
		Truncated: wire.Truncated,
		MimeType:  wire.MimeType,
		ModTime:   wire.ModTime,
	}, nil
}

func (c *Client) WriteFile(ctx context.Context, userID uint, path string, content []byte, createDirs bool) (*portworkspace.WriteFileResult, error) {
	endpoint := fmt.Sprintf("/v1/workspaces/%s/file", url.PathEscape(formatUserID(userID)))
	payload := wireWriteFileRequest{
		Path:          path,
		ContentBase64: base64.StdEncoding.EncodeToString(content),
		CreateDirs:    createDirs,
	}
	var wire wireWriteFileResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodPut, endpoint, payload, &wire); err != nil {
		return nil, err
	}
	return &portworkspace.WriteFileResult{
		Path:    wire.Path,
		Size:    wire.Size,
		ModTime: wire.ModTime,
	}, nil
}

func (c *Client) DeleteEntry(ctx context.Context, userID uint, path string, recursive bool) error {
	query := url.Values{}
	query.Set("path", path)
	if recursive {
		query.Set("recursive", "true")
	}
	endpoint := fmt.Sprintf("/v1/workspaces/%s/entry?%s", url.PathEscape(formatUserID(userID)), query.Encode())
	return c.doWorkspaceJSON(ctx, http.MethodDelete, endpoint, nil, nil)
}

func (c *Client) MoveEntry(ctx context.Context, userID uint, src string, dst string) (*portworkspace.MoveEntryResult, error) {
	endpoint := fmt.Sprintf("/v1/workspaces/%s/move", url.PathEscape(formatUserID(userID)))
	var wire wireMoveResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodPost, endpoint, wireMoveRequest{Src: src, Dst: dst}, &wire); err != nil {
		return nil, err
	}
	return &portworkspace.MoveEntryResult{
		Src: wire.Src,
		Dst: wire.Dst,
	}, nil
}

func (c *Client) SearchFiles(ctx context.Context, userID uint, queryText string, glob string, maxResults int) (*portworkspace.SearchResult, error) {
	query := url.Values{}
	query.Set("query", queryText)
	if strings.TrimSpace(glob) != "" {
		query.Set("glob", strings.TrimSpace(glob))
	}
	if maxResults > 0 {
		query.Set("maxResults", strconv.Itoa(maxResults))
	}
	endpoint := fmt.Sprintf("/v1/workspaces/%s/search?%s", url.PathEscape(formatUserID(userID)), query.Encode())

	var wire wireSearchResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodGet, endpoint, nil, &wire); err != nil {
		return nil, err
	}
	matches := make([]portworkspace.SearchMatch, 0, len(wire.Matches))
	for _, m := range wire.Matches {
		matches = append(matches, portworkspace.SearchMatch{
			Path:    m.Path,
			Line:    m.Line,
			Snippet: m.Snippet,
		})
	}
	return &portworkspace.SearchResult{
		Matches:   matches,
		Truncated: wire.Truncated,
	}, nil
}

func (c *Client) GetQuota(ctx context.Context, userID uint) (*portworkspace.Quota, error) {
	endpoint := fmt.Sprintf("/v1/workspaces/%s/quota", url.PathEscape(formatUserID(userID)))
	var wire wireQuotaResponse
	if err := c.doWorkspaceJSON(ctx, http.MethodGet, endpoint, nil, &wire); err != nil {
		return nil, err
	}
	return &portworkspace.Quota{
		UsedBytes:  wire.UsedBytes,
		MaxBytes:   wire.MaxBytes,
		UsedInodes: wire.UsedInodes,
		MaxInodes:  wire.MaxInodes,
	}, nil
}

// ── Sandbox Port Implementation ────────────────────────────────────────────

func (c *Client) Health(ctx context.Context) error {
	return c.doSandboxJSON(ctx, c.rpcClient, http.MethodGet, "/healthz", nil, nil)
}

func (c *Client) Stats(ctx context.Context) (*portsandbox.Stats, error) {
	var wire wireStatsResponse
	if err := c.doSandboxJSON(ctx, c.rpcClient, http.MethodGet, "/v1/stats", nil, &wire); err != nil {
		return nil, err
	}
	return &portsandbox.Stats{
		Runtime:          wire.Runtime,
		WarmPoolCount:    wire.WarmPoolCount,
		WarmPoolTarget:   wire.WarmPoolTarget,
		ActiveSandboxes:  wire.ActiveSandboxes,
		IdleSandboxes:    wire.IdleSandboxes,
		MaxSandboxes:     wire.MaxSandboxes,
		QueueDepth:       wire.QueueDepth,
		MaxQueueDepth:    wire.MaxQueueDepth,
		DiskUsedBytes:    wire.DiskUsedBytes,
		DiskTotalBytes:   wire.DiskTotalBytes,
		MemoryUsedBytes:  wire.MemoryUsedBytes,
		MemoryTotalBytes: wire.MemoryTotalBytes,
		Counters: portsandbox.StatsCounters{
			TotalExecs:        wire.Counters.TotalExecs,
			WarmHits:          wire.Counters.WarmHits,
			ColdStarts:        wire.Counters.ColdStarts,
			SessionReuses:     wire.Counters.SessionReuses,
			LRUEvictions:      wire.Counters.LRUEvictions,
			Timeouts:          wire.Counters.Timeouts,
			OOMKills:          wire.Counters.OOMKills,
			QuotaRejections:   wire.Counters.QuotaRejections,
			SymlinkRejections: wire.Counters.SymlinkRejections,
		},
	}, nil
}

func (c *Client) Exec(ctx context.Context, req portsandbox.ExecRequest) (*portsandbox.ExecResponse, error) {
	payload := wireExecRequest{
		UserID:         formatUserID(req.UserID),
		SessionID:      strings.TrimSpace(req.SessionID),
		ConversationID: strings.TrimSpace(req.ConversationID),
		RequestID:      strings.TrimSpace(req.RequestID),
		Command:        req.Command,
		Workdir:        strings.TrimSpace(req.Workdir),
		Env:            req.Env,
		TimeoutMS:      req.TimeoutMS,
	}
	var wire wireExecResponse
	if err := c.doSandboxJSON(ctx, c.streamClient, http.MethodPost, "/v1/sandboxes/exec", payload, &wire); err != nil {
		return nil, err
	}
	res := wireExecToPort(wire)
	return &res, nil
}

func (c *Client) ExecStream(ctx context.Context, req portsandbox.ExecRequest, onEvent func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
	payload := wireExecRequest{
		UserID:         formatUserID(req.UserID),
		SessionID:      strings.TrimSpace(req.SessionID),
		ConversationID: strings.TrimSpace(req.ConversationID),
		RequestID:      strings.TrimSpace(req.RequestID),
		Command:        req.Command,
		Workdir:        strings.TrimSpace(req.Workdir),
		Env:            req.Env,
		TimeoutMS:      req.TimeoutMS,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal sandboxd exec stream request: %w", err)
	}
	httpReq, err := c.newRequest(ctx, http.MethodPost, "/v1/sandboxes/exec/stream", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if req.RequestID != "" {
		httpReq.Header.Set("X-Request-Id", req.RequestID)
	}
	if req.ConversationID != "" {
		httpReq.Header.Set("X-Conversation-Id", req.ConversationID)
	}

	resp, err := c.streamClient.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &portsandbox.Error{Sentinel: portsandbox.ErrUnavailable, Message: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, parseSandboxHTTPError(resp.StatusCode, raw)
	}

	return readExecSSEStream(resp.Body, onEvent)
}

func (c *Client) ReleaseSession(ctx context.Context, userID uint, sessionID string) error {
	payload := wireReleaseRequest{
		UserID:    formatUserID(userID),
		SessionID: strings.TrimSpace(sessionID),
	}
	return c.doSandboxJSON(ctx, c.rpcClient, http.MethodPost, "/v1/sandboxes/release", payload, nil)
}

// ── Internal HTTP & SSE Helpers ────────────────────────────────────────────

func (c *Client) newRequest(ctx context.Context, method string, endpoint string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+endpoint, body)
	if err != nil {
		return nil, err
	}
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
	if meta := portworkspace.RequestMetaFromContext(ctx); meta.RequestID != "" || meta.ConversationID != "" {
		if meta.RequestID != "" {
			req.Header.Set("X-Request-Id", meta.RequestID)
		}
		if meta.ConversationID != "" {
			req.Header.Set("X-Conversation-Id", meta.ConversationID)
		}
	}
	return req, nil
}

func (c *Client) doWorkspaceJSON(ctx context.Context, method string, endpoint string, reqBody any, out any) error {
	raw, statusCode, err := c.doRawJSON(ctx, c.rpcClient, method, endpoint, reqBody)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &portworkspace.Error{Sentinel: portworkspace.ErrUnavailable, Message: err.Error()}
	}
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return parseWorkspaceHTTPError(statusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode sandboxd workspace response: %w", err)
		}
	}
	return nil
}

func (c *Client) doSandboxJSON(ctx context.Context, client *http.Client, method string, endpoint string, reqBody any, out any) error {
	raw, statusCode, err := c.doRawJSON(ctx, client, method, endpoint, reqBody)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &portsandbox.Error{Sentinel: portsandbox.ErrUnavailable, Message: err.Error()}
	}
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return parseSandboxHTTPError(statusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode sandboxd response: %w", err)
		}
	}
	return nil
}

func (c *Client) doRawJSON(ctx context.Context, client *http.Client, method string, endpoint string, reqBody any) ([]byte, int, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		encoded, err := json.Marshal(reqBody)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := c.newRequest(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	limited, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(limited) > maxResponseBodyBytes {
		return nil, resp.StatusCode, errors.New("sandboxd response exceeded maximum allowed size")
	}
	return limited, resp.StatusCode, nil
}

func readExecSSEStream(body io.Reader, onEvent func(portsandbox.StreamEvent) error) (*portsandbox.ExecResponse, error) {
	reader := bufio.NewReaderSize(body, 32*1024)
	var (
		eventName string
		dataLines []string
		finalResp *portsandbox.ExecResponse
	)

	dispatch := func() error {
		if eventName == "" && len(dataLines) == 0 {
			return nil
		}
		name := strings.TrimSpace(eventName)
		data := strings.Join(dataLines, "\n")
		eventName = ""
		dataLines = dataLines[:0]

		switch name {
		case portsandbox.StreamEventStarted:
			var payload struct {
				SandboxID string `json:"sandboxId"`
				Reused    bool   `json:"reused"`
			}
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				return fmt.Errorf("decode sandboxd started event: %w", err)
			}
			if onEvent != nil {
				return onEvent(portsandbox.StreamEvent{
					Type:      portsandbox.StreamEventStarted,
					SandboxID: payload.SandboxID,
					Reused:    payload.Reused,
				})
			}
		case portsandbox.StreamEventStdout, portsandbox.StreamEventStderr:
			var payload struct {
				Chunk string `json:"chunk"`
			}
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				return fmt.Errorf("decode sandboxd %s event: %w", name, err)
			}
			if onEvent != nil {
				return onEvent(portsandbox.StreamEvent{
					Type:  name,
					Chunk: payload.Chunk,
				})
			}
		case portsandbox.StreamEventResult:
			var wire wireExecResponse
			if err := json.Unmarshal([]byte(data), &wire); err != nil {
				return fmt.Errorf("decode sandboxd result event: %w", err)
			}
			res := wireExecToPort(wire)
			finalResp = &res
			if onEvent != nil {
				return onEvent(portsandbox.StreamEvent{
					Type:      portsandbox.StreamEventResult,
					SandboxID: res.SandboxID,
					Result:    &res,
				})
			}
		case portsandbox.StreamEventError:
			var payload struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				return fmt.Errorf("decode sandboxd error event: %w", err)
			}
			if onEvent != nil {
				_ = onEvent(portsandbox.StreamEvent{
					Type:         portsandbox.StreamEventError,
					ErrorCode:    payload.Code,
					ErrorMessage: payload.Message,
				})
			}
			return &portsandbox.Error{
				Sentinel: mapSandboxCodeSentinel(0, payload.Code),
				Code:     payload.Code,
				Message:  payload.Message,
			}
		}
		return nil
	}

	for {
		line, err := readLineLimited(reader, maxSSELineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if dispatchErr := dispatch(); dispatchErr != nil {
				return nil, dispatchErr
			}
		} else if !strings.HasPrefix(trimmed, ":") {
			field, value, found := strings.Cut(trimmed, ":")
			if found {
				value = strings.TrimPrefix(value, " ")
			}
			switch field {
			case "event":
				eventName = value
			case "data":
				dataLines = append(dataLines, value)
			}
		}
		if errors.Is(err, io.EOF) {
			if dispatchErr := dispatch(); dispatchErr != nil {
				return nil, dispatchErr
			}
			break
		}
	}
	if finalResp == nil {
		return nil, &portsandbox.Error{
			Sentinel: portsandbox.ErrUnavailable,
			Code:     "incomplete_stream",
			Message:  "sandboxd stream ended without a result event",
		}
	}
	return finalResp, nil
}

func readLineLimited(reader *bufio.Reader, maxBytes int) (string, error) {
	var buf bytes.Buffer
	for {
		fragment, isPrefix, err := reader.ReadLine()
		if len(fragment) > 0 {
			if buf.Len()+len(fragment) > maxBytes {
				return "", errors.New("sandboxd SSE line exceeded max size")
			}
			buf.Write(fragment)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				return buf.String(), io.EOF
			}
			return "", err
		}
		if !isPrefix {
			return buf.String(), nil
		}
	}
}

func wireExecToPort(wire wireExecResponse) portsandbox.ExecResponse {
	artifacts := make([]portsandbox.ChangedArtifact, 0, len(wire.ChangedArtifacts))
	for _, a := range wire.ChangedArtifacts {
		artifacts = append(artifacts, portsandbox.ChangedArtifact{
			Path:   a.Path,
			Action: a.Action,
			Size:   a.Size,
		})
	}
	return portsandbox.ExecResponse{
		SandboxID:       wire.SandboxID,
		ExitCode:        wire.ExitCode,
		Stdout:          wire.Stdout,
		Stderr:          wire.Stderr,
		StdoutTruncated: wire.StdoutTruncated,
		StderrTruncated: wire.StderrTruncated,
		DurationMS:      wire.DurationMS,
		TimedOut:        wire.TimedOut,
		OOMKilled:       wire.OOMKilled,
		ResourceUsage: portsandbox.ResourceUsage{
			CPUTimeMS:       wire.ResourceUsage.CPUTimeMS,
			PeakMemoryBytes: wire.ResourceUsage.PeakMemoryBytes,
		},
		ChangedArtifacts: artifacts,
	}
}

func parseWorkspaceHTTPError(statusCode int, raw []byte) error {
	var env wireErrorEnvelope
	_ = json.Unmarshal(raw, &env)
	code := strings.TrimSpace(env.Error.Code)
	msg := strings.TrimSpace(env.Error.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	var sentinel error
	switch {
	case statusCode == http.StatusNotFound || code == "not_found":
		sentinel = portworkspace.ErrNotFound
	case statusCode == http.StatusInsufficientStorage || statusCode == http.StatusRequestEntityTooLarge || strings.Contains(code, "quota"):
		sentinel = portworkspace.ErrQuotaExceeded
	case statusCode == http.StatusForbidden || strings.Contains(code, "symlink") || strings.Contains(code, "escape"):
		sentinel = portworkspace.ErrForbiddenPath
	case statusCode == http.StatusConflict || code == "conflict" || strings.Contains(code, "not_empty"):
		sentinel = portworkspace.ErrConflict
	case statusCode == http.StatusBadRequest:
		sentinel = portworkspace.ErrInvalidPath
	default:
		sentinel = portworkspace.ErrUnavailable
	}
	return &portworkspace.Error{
		Sentinel:   sentinel,
		StatusCode: statusCode,
		Code:       code,
		Message:    msg,
	}
}

func parseSandboxHTTPError(statusCode int, raw []byte) error {
	var env wireErrorEnvelope
	_ = json.Unmarshal(raw, &env)
	code := strings.TrimSpace(env.Error.Code)
	msg := strings.TrimSpace(env.Error.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	return &portsandbox.Error{
		Sentinel:   mapSandboxCodeSentinel(statusCode, code),
		StatusCode: statusCode,
		Code:       code,
		Message:    msg,
	}
}

func mapSandboxCodeSentinel(statusCode int, code string) error {
	switch {
	case statusCode == http.StatusInsufficientStorage || strings.Contains(code, "quota"):
		return portsandbox.ErrQuotaExceeded
	case statusCode == http.StatusForbidden || strings.Contains(code, "symlink") || strings.Contains(code, "escape"):
		return portsandbox.ErrForbiddenPath
	case statusCode == http.StatusTooManyRequests || code == "queue_full":
		return portsandbox.ErrQueueFull
	case code == "queue_timeout":
		return portsandbox.ErrQueueTimeout
	case statusCode == http.StatusBadRequest || code == "invalid_request":
		return portsandbox.ErrInvalidRequest
	default:
		return portsandbox.ErrUnavailable
	}
}
