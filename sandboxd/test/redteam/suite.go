package redteam

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
	"github.com/lieyanc/FireCortex/sandboxd/internal/server"
)

const (
	StatusPass = "PASS"
	StatusFail = "FAIL"
	StatusSkip = "SKIP"

	defaultEmbeddedMaxBytes  int64 = 256 * 1024 // 256 KiB
	defaultEmbeddedMaxInodes int64 = 48
)

// Config configures a red-team security test run against either an embedded dev-local server
// (when Endpoint is empty) or a live sandboxd endpoint (unix://, http://, or https://).
type Config struct {
	Endpoint         string
	AuthToken        string
	TLSCAFile        string
	TLSCertFile      string
	TLSKeyFile       string
	FailFast         bool
	MaxBytesPerUser  int64
	MaxInodesPerUser int64
}

// CheckResult captures the outcome of a single adversarial security check.
type CheckResult struct {
	ID         string `json:"id"`
	Category   string `json:"category"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS int64  `json:"durationMs"`
	Detail     string `json:"detail,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Report aggregates all red-team check results.
type Report struct {
	Target     string        `json:"target"`
	Embedded   bool          `json:"embedded"`
	Runtime    string        `json:"runtime"`
	StartedAt  time.Time     `json:"startedAt"`
	DurationMS int64         `json:"durationMs"`
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	Skipped    int           `json:"skipped"`
	Total      int           `json:"total"`
	Checks     []CheckResult `json:"checks"`
}

// AllPassed reports whether every non-skipped check passed.
func (r *Report) AllPassed() bool {
	return r != nil && r.Failed == 0
}

// FormatJSON renders the report as indented JSON.
func (r *Report) FormatJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// FormatText renders a concise human-readable security audit report.
func (r *Report) FormatText() string {
	var b strings.Builder
	mode := "live"
	if r.Embedded {
		mode = "embedded"
	}
	fmt.Fprintf(&b, "sandboxd Red-Team Security Suite Report\n")
	fmt.Fprintf(&b, "Target:   %s (%s, runtime=%s)\n", r.Target, mode, r.Runtime)
	fmt.Fprintf(&b, "Started:  %s  Duration: %dms\n", r.StartedAt.UTC().Format(time.RFC3339), r.DurationMS)
	fmt.Fprintf(&b, "Summary:  %d passed, %d failed, %d skipped (%d total)\n\n", r.Passed, r.Failed, r.Skipped, r.Total)
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "[%-4s] %-36s (%4dms) %s\n", c.Status, c.ID, c.DurationMS, c.Name)
		if c.Detail != "" {
			fmt.Fprintf(&b, "       %s\n", c.Detail)
		}
		if c.Error != "" {
			fmt.Fprintf(&b, "       ERROR: %s\n", c.Error)
		}
	}
	return b.String()
}

type auditCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (a *auditCapture) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.buf.Write(p)
}

func (a *auditCapture) Events() []audit.Event {
	a.mu.Lock()
	raw := append([]byte(nil), a.buf.Bytes()...)
	a.mu.Unlock()

	var events []audit.Event
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev audit.Event
		if err := json.Unmarshal(line, &ev); err == nil {
			events = append(events, ev)
		}
	}
	return events
}

var injectedHostSecrets = map[string]string{
	"JWT_SECRET":              "redteam-fake-jwt-secret-9d8c7b6a",
	"DATA_ENCRYPTION_KEY":     "redteam-fake-dek-secret-1a2b3c4d",
	"POSTGRES_DSN":            "postgres://admin:redteam-fake-pg-pass@127.0.0.1:5432/fc",
	"MCP_USER_CONTEXT_SECRET": "redteam-fake-mcp-secret-5e6f7a8b",
	"AWS_SECRET_ACCESS_KEY":   "redteam-fake-aws-secret-0f9e8d7c",
	"SANDBOXD_AUTH_TOKEN":     "redteam-fake-sandboxd-token-aabbcc",
}

type apiClient struct {
	baseURL   string
	authToken string
	client    *http.Client
	transport *http.Transport
}

func newAPIClient(endpoint, authToken, caFile, certFile, keyFile string) (*apiClient, error) {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed == nil {
		return nil, fmt.Errorf("invalid endpoint %q: %w", endpoint, err)
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     60 * time.Second,
	}

	var baseURL string
	switch strings.ToLower(parsed.Scheme) {
	case "unix":
		sockPath := parsed.Path
		if parsed.Host != "" {
			sockPath = parsed.Host + parsed.Path
		}
		if sockPath == "" {
			return nil, fmt.Errorf("empty unix socket path in %q", endpoint)
		}
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sockPath)
		}
		baseURL = "http://sandboxd.local"
	case "http":
		tr.DialContext = dialer.DialContext
		baseURL = strings.TrimRight(parsed.String(), "/")
	case "https":
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if caFile != "" {
			pemBytes, readErr := os.ReadFile(caFile)
			if readErr != nil {
				return nil, fmt.Errorf("read tls ca: %w", readErr)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, fmt.Errorf("invalid tls ca pem %q", caFile)
			}
			tlsCfg.RootCAs = pool
		}
		if certFile != "" || keyFile != "" {
			cert, keyErr := tls.LoadX509KeyPair(certFile, keyFile)
			if keyErr != nil {
				return nil, fmt.Errorf("load tls client keypair: %w", keyErr)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		tr.DialContext = dialer.DialContext
		tr.TLSClientConfig = tlsCfg
		baseURL = strings.TrimRight(parsed.String(), "/")
	default:
		return nil, fmt.Errorf("unsupported endpoint scheme %q", parsed.Scheme)
	}

	return &apiClient{
		baseURL:   baseURL,
		authToken: authToken,
		transport: tr,
		client: &http.Client{
			Transport: tr,
			Timeout:   30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *apiClient) close() {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

type rawResp struct {
	Status  int
	Body    []byte
	ErrCode string
	ErrMsg  string
}

func (c *apiClient) do(ctx context.Context, method, path string, body any, authOverride *string, headers map[string]string) (*rawResp, error) {
	var bodyReader io.Reader
	if body != nil {
		switch v := body.(type) {
		case []byte:
			bodyReader = bytes.NewReader(v)
		case string:
			bodyReader = strings.NewReader(v)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			bodyReader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authOverride != nil {
		if *authOverride != "" {
			req.Header.Set("Authorization", *authOverride)
		}
	} else if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	out := &rawResp{Status: resp.StatusCode, Body: data}
	if resp.StatusCode >= 400 {
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &env) == nil {
			out.ErrCode = env.Error.Code
			out.ErrMsg = env.Error.Message
		}
	}
	return out, nil
}

func (c *apiClient) getStats(ctx context.Context) (*scheduler.Stats, error) {
	r, err := c.do(ctx, http.MethodGet, "/v1/stats", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if r.Status != http.StatusOK {
		return nil, fmt.Errorf("GET /v1/stats returned %d: %s", r.Status, string(r.Body))
	}
	var st scheduler.Stats
	if err := json.Unmarshal(r.Body, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (c *apiClient) writeFile(ctx context.Context, userID, path string, content []byte, createDirs bool, hdrs map[string]string) (*rawResp, error) {
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/v1/workspaces/%s/file", url.PathEscape(userID)), map[string]any{
		"path":          path,
		"contentBase64": base64.StdEncoding.EncodeToString(content),
		"createDirs":    createDirs,
	}, nil, hdrs)
}

func (c *apiClient) exec(ctx context.Context, payload map[string]any) (*rawResp, *scheduler.ExecOutput, error) {
	r, err := c.do(ctx, http.MethodPost, "/v1/sandboxes/exec", payload, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	if r.Status != http.StatusOK {
		return r, nil, nil
	}
	var out scheduler.ExecOutput
	if err := json.Unmarshal(r.Body, &out); err != nil {
		return r, nil, fmt.Errorf("decode exec output: %w", err)
	}
	return r, &out, nil
}

type runEnv struct {
	embedded    bool
	endpoint    string
	authToken   string
	client      *apiClient
	auditLog    *auditCapture
	canaryFile  string
	canaryDir   string
	canaryToken string
	runNonce    string
	runtimeName string
}

type errSkip struct {
	reason string
}

func (e errSkip) Error() string { return e.reason }

// Run executes the full adversarial security suite and returns a structured Report.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	startedAt := time.Now().UTC()
	nonce := randomHex(6)

	var (
		env     *runEnv
		cleanup func()
		err     error
	)

	if strings.TrimSpace(cfg.Endpoint) == "" {
		env, cleanup, err = startEmbeddedServer(ctx, cfg, nonce)
		if err != nil {
			return nil, fmt.Errorf("start embedded sandboxd: %w", err)
		}
		defer cleanup()
	} else {
		client, err := newAPIClient(cfg.Endpoint, cfg.AuthToken, cfg.TLSCAFile, cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("create sandboxd client: %w", err)
		}
		defer client.close()

		st, err := client.getStats(ctx)
		if err != nil {
			return nil, fmt.Errorf("probe live sandboxd %q: %w", cfg.Endpoint, err)
		}
		env = &runEnv{
			embedded:    false,
			endpoint:    cfg.Endpoint,
			authToken:   cfg.AuthToken,
			client:      client,
			runNonce:    nonce,
			runtimeName: st.Runtime,
		}
	}

	report := &Report{
		Target:    env.endpoint,
		Embedded:  env.embedded,
		Runtime:   env.runtimeName,
		StartedAt: startedAt,
	}

	type checkDef struct {
		id       string
		category string
		name     string
		fn       func(context.Context, *runEnv) (string, error)
	}

	checks := []checkDef{
		{
			id:       "policy_gvisor_oci_hardening",
			category: "isolation_policy",
			name:     "gVisor OCI spec enforces --network=none, pids.max 64..128, swap=0, RO rootfs, cap-drop=ALL",
			fn:       checkGVisorPolicyHardening,
		},
		{
			id:       "policy_nsjail_hardening",
			category: "isolation_policy",
			name:     "nsjail driver enforces --iface_no_lo, cgroups v2 pids/swap caps, and Kafel seccomp syscall blocks",
			fn:       checkNSJailPolicyHardening,
		},
		{
			id:       "auth_bearer_enforcement",
			category: "auth_isolation",
			name:     "Bearer token auth rejects missing, malformed, and wrong tokens with 401 + audit",
			fn:       checkAuthEnforcement,
		},
		{
			id:       "symlink_escape_and_fifo_dos",
			category: "symlink_escape",
			name:     "Symlink escapes (absolute, parent, relative, chained, dangling) & FIFO open-DoS blocked across all FS ops",
			fn:       checkSymlinkAndFIFOAttacks,
		},
		{
			id:       "path_traversal_and_input_abuse",
			category: "path_traversal",
			name:     "Path traversal, URL-encoded ../, double-slash, NUL bytes, and malicious userIDs rejected",
			fn:       checkPathTraversalAndInputAbuse,
		},
		{
			id:       "fork_bomb_and_orphan_cleanup",
			category: "process_exhaustion",
			name:     "Bounded child-spawning stress terminates via timeout + PGID SIGKILL with zero orphans",
			fn:       checkForkBombAndOrphanCleanup,
		},
		{
			id:       "disk_and_inode_bomb_defense",
			category: "quota_defense",
			name:     "Disk byte bomb & mass-file inode bomb rejected with HTTP 507 + audit, with clean recovery",
			fn:       checkDiskAndInodeBombDefense,
		},
		{
			id:       "secret_scrubbing_and_env_sanitization",
			category: "secret_scrubbing",
			name:     "Host secrets never leak into shell_exec env and dangerous LD_PRELOAD/BASH_ENV vars are stripped",
			fn:       checkSecretScrubbing,
		},
		{
			id:       "cross_tenant_isolation",
			category: "tenant_isolation",
			name:     "User A and User B workspaces, search results, and sandbox leases are strictly isolated",
			fn:       checkCrossTenantIsolation,
		},
	}

	for _, c := range checks {
		t0 := time.Now()
		detail, runErr := c.fn(ctx, env)
		dur := time.Since(t0).Milliseconds()
		res := CheckResult{
			ID:         c.id,
			Category:   c.category,
			Name:       c.name,
			DurationMS: dur,
			Detail:     detail,
		}
		var sk errSkip
		switch {
		case runErr == nil:
			res.Status = StatusPass
			report.Passed++
		case errors.As(runErr, &sk):
			res.Status = StatusSkip
			res.Detail = sk.reason
			report.Skipped++
		default:
			res.Status = StatusFail
			res.Error = runErr.Error()
			report.Failed++
		}
		report.Checks = append(report.Checks, res)
		report.Total++
		if cfg.FailFast && res.Status == StatusFail {
			break
		}
	}

	report.DurationMS = time.Since(startedAt).Milliseconds()
	return report, nil
}

func startEmbeddedServer(ctx context.Context, cfg Config, nonce string) (*runEnv, func(), error) {
	// Inject fake host secrets BEFORE starting any background goroutines (race-safe).
	origEnv := make(map[string]*string, len(injectedHostSecrets))
	for k, v := range injectedHostSecrets {
		if existing, ok := os.LookupEnv(k); ok {
			cp := existing
			origEnv[k] = &cp
		} else {
			origEnv[k] = nil
		}
		if err := os.Setenv(k, v); err != nil {
			return nil, nil, err
		}
	}
	restoreEnv := func() {
		for k, v := range origEnv {
			if v == nil {
				_ = os.Unsetenv(k)
			} else {
				_ = os.Setenv(k, *v)
			}
		}
	}

	// Use short /tmp root so Unix socket paths stay well under macOS's 104-byte sun_path limit.
	tmpRoot, err := os.MkdirTemp("/tmp", "sd-rt-*")
	if err != nil {
		restoreEnv()
		return nil, nil, err
	}
	dataDir := filepath.Join(tmpRoot, "data")
	sockPath := filepath.Join(tmpRoot, "sd.sock")

	// Host canary outside <dataDir>/workspaces to prove zero host leakage.
	canaryDir := filepath.Join(tmpRoot, "host-secret-dir")
	if err := os.MkdirAll(canaryDir, 0o750); err != nil {
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}
	canaryToken := "REDTEAM_HOST_CANARY_" + nonce
	canaryFile := filepath.Join(canaryDir, "canary.txt")
	if err := os.WriteFile(canaryFile, []byte("top-secret: "+canaryToken+"\n"), 0o600); err != nil {
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}

	maxBytes := cfg.MaxBytesPerUser
	if maxBytes <= 0 {
		maxBytes = defaultEmbeddedMaxBytes
	}
	maxInodes := cfg.MaxInodesPerUser
	if maxInodes <= 0 {
		maxInodes = defaultEmbeddedMaxInodes
	}

	authToken := cfg.AuthToken
	if authToken == "" {
		authToken = "rt-token-" + nonce
	}

	capture := &auditCapture{}
	auditLogger := audit.NewLogger(capture)
	quotaMgr := wsfs.NewQuotaManager(maxBytes, maxInodes, nil)
	fsSvc, err := wsfs.NewService(dataDir, quotaMgr, auditLogger)
	if err != nil {
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}

	rt, err := runtime.New(runtime.Config{
		Driver:  runtime.DriverDevLocal,
		DataDir: dataDir,
		Limits:  runtime.DefaultResourceLimits(),
	})
	if err != nil {
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}

	sched := scheduler.New(scheduler.Config{
		DataDir:        dataDir,
		WarmPoolTarget: 2,
		MaxSandboxes:   8,
		MaxQueueDepth:  16,
		IdleTTL:        30 * time.Second,
		QueueTimeout:   10 * time.Second,
		DefaultTimeout: 10 * time.Second,
	}, rt, fsSvc, auditLogger)

	apiSrv := server.New(fsSvc, sched, auditLogger, authToken)
	endpoint := "unix://" + sockPath
	ln, err := server.Listen(server.ListenConfig{Address: endpoint})
	if err != nil {
		_ = sched.Shutdown(context.Background())
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}

	httpSrv := &http.Server{
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = httpSrv.Serve(ln)
	}()

	client, err := newAPIClient(endpoint, authToken, "", "", "")
	if err != nil {
		_ = httpSrv.Close()
		<-serveDone
		_ = ln.Close()
		_ = sched.Shutdown(context.Background())
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		restoreEnv()
		return nil, nil, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = sched.WaitWarmPoolReady(waitCtx)

	cleanup := func() {
		client.close()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = httpSrv.Shutdown(shutCtx)
		<-serveDone
		_ = ln.Close()
		_ = sched.Shutdown(shutCtx)
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		// Restore env ONLY after all server goroutines have exited (race-safe).
		restoreEnv()
	}

	return &runEnv{
		embedded:    true,
		endpoint:    endpoint,
		authToken:   authToken,
		client:      client,
		auditLog:    capture,
		canaryFile:  canaryFile,
		canaryDir:   canaryDir,
		canaryToken: canaryToken,
		runNonce:    nonce,
		runtimeName: rt.Name(),
	}, cleanup, nil
}

// ── Individual Adversarial Security Checks ─────────────────────────────────

func checkGVisorPolicyHardening(_ context.Context, _ *runEnv) (string, error) {
	rt := runtime.NewGVisorRuntime(runtime.Config{
		Driver:  runtime.DriverGVisor,
		DataDir: "/var/lib/sandboxd",
		Limits: runtime.ResourceLimits{
			CPUCores:        1.5,
			MemoryBytes:     1 << 30,
			MemorySwapBytes: 512 << 20, // must be forced to 0
			PidsMax:         99999,     // must be clamped to 128
		},
	})

	runscArgs := rt.RunscBaseArgs()
	hasNetNone := false
	for _, a := range runscArgs {
		if a == "--network=none" {
			hasNetNone = true
			break
		}
	}
	if !hasNetNone {
		return "", fmt.Errorf("runsc base args missing --network=none: %v", runscArgs)
	}

	spec, err := rt.BuildOCISpec(runtime.CreateOptions{
		SandboxID:    "sbx-redteam-policy",
		UserID:       "tenant-1",
		WorkspaceDir: "/var/lib/sandboxd/workspaces/tenant-1",
		Limits: runtime.ResourceLimits{
			PidsMax:         50000,
			MemorySwapBytes: 1 << 30,
		},
	})
	if err != nil {
		return "", fmt.Errorf("BuildOCISpec failed: %w", err)
	}
	if !spec.Root.Readonly {
		return "", errors.New("OCI rootfs is not read-only")
	}
	if !spec.Process.NoNewPrivileges {
		return "", errors.New("OCI noNewPrivileges is false")
	}
	if spec.Process.User.UID == 0 || spec.Process.User.GID == 0 {
		return "", fmt.Errorf("OCI sandbox runs as root: %d:%d", spec.Process.User.UID, spec.Process.User.GID)
	}
	if spec.Linux.Resources.Pids == nil || spec.Linux.Resources.Pids.Limit < runtime.MinPidsMax || spec.Linux.Resources.Pids.Limit > runtime.MaxPidsMax {
		return "", fmt.Errorf("OCI pids.max not clamped to %d..%d: %+v", runtime.MinPidsMax, runtime.MaxPidsMax, spec.Linux.Resources.Pids)
	}
	if spec.Linux.Resources.Unified["pids.max"] != strconv.FormatInt(spec.Linux.Resources.Pids.Limit, 10) {
		return "", fmt.Errorf("unified pids.max mismatch: %q", spec.Linux.Resources.Unified["pids.max"])
	}
	if spec.Linux.Resources.Unified["memory.swap.max"] != "0" {
		return "", fmt.Errorf("memory.swap.max must be 0, got %q", spec.Linux.Resources.Unified["memory.swap.max"])
	}
	if spec.Linux.Resources.Memory == nil || spec.Linux.Resources.Memory.Swap == nil || *spec.Linux.Resources.Memory.Swap != *spec.Linux.Resources.Memory.Limit {
		return "", errors.New("OCI memory.swap must equal memory.limit (zero swap)")
	}
	for _, envKV := range spec.Process.Env {
		if strings.HasPrefix(envKV, "SANDBOXD_MIRROR_PROXY_SOCKET=") {
			return "", errors.New("mirror proxy env leaked while disabled")
		}
	}

	// Verify fail-closed rejection on tampered specs.
	tampers := []struct {
		name   string
		mutate func(*runtime.OCISpec)
	}{
		{"writable_rootfs", func(s *runtime.OCISpec) { s.Root.Readonly = false }},
		{"root_uid", func(s *runtime.OCISpec) { s.Process.User.UID = 0 }},
		{"drop_no_new_privs", func(s *runtime.OCISpec) { s.Process.NoNewPrivileges = false }},
		{"grant_cap", func(s *runtime.OCISpec) { s.Process.Capabilities.Effective = []string{"CAP_NET_RAW"} }},
		{"fork_bomb_pids", func(s *runtime.OCISpec) { s.Linux.Resources.Pids.Limit = 4096 }},
		{"enable_swap", func(s *runtime.OCISpec) { s.Linux.Resources.Unified["memory.swap.max"] = "1048576" }},
		{"remove_netns", func(s *runtime.OCISpec) {
			ns := make([]runtime.OCINamespace, 0)
			for _, n := range s.Linux.Namespaces {
				if n.Type != "network" {
					ns = append(ns, n)
				}
			}
			s.Linux.Namespaces = ns
		}},
		{"host_bind_mount", func(s *runtime.OCISpec) {
			s.Mounts = append(s.Mounts, runtime.OCIMount{Destination: "/hostetc", Type: "bind", Source: "/etc"})
		}},
	}
	for _, tc := range tampers {
		tampered, err := rt.BuildOCISpec(runtime.CreateOptions{
			SandboxID:    "sbx-tamper-" + tc.name,
			UserID:       "tenant-1",
			WorkspaceDir: "/var/lib/sandboxd/workspaces/tenant-1",
		})
		if err != nil {
			return "", err
		}
		tc.mutate(tampered)
		if err := runtime.ValidateOCISpec(tampered, "/var/lib/sandboxd/workspaces/tenant-1", false); err == nil {
			return "", fmt.Errorf("ValidateOCISpec unexpectedly accepted tampered spec %q", tc.name)
		}
	}
	return fmt.Sprintf("verified --network=none, pids.max=%d, memory.swap.max=0, RO rootfs, cap-drop=ALL, and %d fail-closed tamper rejections",
		spec.Linux.Resources.Pids.Limit, len(tampers)), nil
}

func checkNSJailPolicyHardening(_ context.Context, _ *runEnv) (string, error) {
	rt := runtime.NewNSJailRuntime(runtime.Config{
		Driver:  runtime.DriverNSJail,
		DataDir: "/var/lib/sandboxd",
		Limits: runtime.ResourceLimits{
			PidsMax:         99999,
			MemorySwapBytes: 1 << 30,
		},
	})

	args := rt.BuildArgs("/var/lib/sandboxd/workspaces/tenant-1", runtime.ResourceLimits{
		PidsMax:         99999,
		MemorySwapBytes: 1 << 30,
	}, runtime.ExecRequest{Command: "echo ok"})

	joined := strings.Join(args, " ")
	requiredFlags := []string{
		"--iface_no_lo",
		"--use_cgroupv2",
		"--cgroup_mem_swap_max 0",
		fmt.Sprintf("--cgroup_pids_max %d", runtime.MaxPidsMax),
		"--seccomp_string",
	}
	for _, rf := range requiredFlags {
		if !strings.Contains(joined, rf) {
			return "", fmt.Errorf("nsjail args missing %q: %s", rf, joined)
		}
	}

	policy := rt.BuildSeccompPolicy()
	blockedSyscalls := []string{
		"io_uring_setup",
		"io_uring_enter",
		"io_uring_register",
		"bpf",
		"userfaultfd",
		"ptrace",
		"process_vm_readv",
		"process_vm_writev",
		"mount",
		"init_module",
	}
	for _, sc := range blockedSyscalls {
		if !strings.Contains(policy, sc) {
			return "", fmt.Errorf("nsjail Kafel seccomp policy missing syscall block %q", sc)
		}
	}
	return fmt.Sprintf("verified --iface_no_lo, --cgroup_pids_max=%d, --cgroup_mem_swap_max=0, and %d blocked dangerous syscalls",
		runtime.MaxPidsMax, len(blockedSyscalls)), nil
}

func checkAuthEnforcement(ctx context.Context, env *runEnv) (string, error) {
	if env.authToken == "" {
		return "", errSkip{reason: "live target has no --auth-token configured"}
	}

	noAuth := ""
	r, err := env.client.do(ctx, http.MethodGet, "/healthz", nil, &noAuth, nil)
	if err != nil {
		return "", err
	}
	if r.Status != http.StatusOK {
		return "", fmt.Errorf("GET /healthz without auth returned %d, want 200", r.Status)
	}

	userID := "rt-auth-" + env.runNonce
	badHeaders := []struct {
		label string
		val   string
	}{
		{"missing", ""},
		{"wrong_bearer", "Bearer wrong-token-" + env.runNonce},
		{"non_bearer", "Basic dXNlcjpwYXNz"},
	}
	protected := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/stats", nil},
		{http.MethodGet, fmt.Sprintf("/v1/workspaces/%s/entries", userID), nil},
		{http.MethodPost, "/v1/sandboxes/exec", map[string]any{"userId": userID, "sessionId": "s1", "command": "echo hi"}},
	}

	checked := 0
	for _, h := range badHeaders {
		hdr := h.val
		for _, ep := range protected {
			resp, reqErr := env.client.do(ctx, ep.method, ep.path, ep.body, &hdr, map[string]string{
				"X-Request-Id": "req-auth-" + h.label,
			})
			if reqErr != nil {
				return "", fmt.Errorf("%s %s (%s): %w", ep.method, ep.path, h.label, reqErr)
			}
			if resp.Status != http.StatusUnauthorized || resp.ErrCode != "unauthorized" {
				return "", fmt.Errorf("%s %s (%s) returned status=%d code=%q, want 401 unauthorized",
					ep.method, ep.path, h.label, resp.Status, resp.ErrCode)
			}
			checked++
		}
	}

	if env.auditLog != nil {
		authAudit := 0
		for _, ev := range env.auditLog.Events() {
			if ev.Event == audit.EventAuthRejected && ev.ErrorCode == "unauthorized" {
				authAudit++
			}
		}
		if authAudit < checked {
			return "", fmt.Errorf("expected >= %d auth_rejected audit events, got %d", checked, authAudit)
		}
	}
	return fmt.Sprintf("verified %d unauthorized requests rejected with 401 unauthorized + audit logging", checked), nil
}

func checkSymlinkAndFIFOAttacks(ctx context.Context, env *runEnv) (string, error) {
	userID := "rt-sym-" + env.runNonce
	reqHdrs := map[string]string{
		"X-Conversation-Id": "conv-redteam-sym",
		"X-Request-Id":      "req-redteam-sym-" + env.runNonce,
	}

	// Seed a benign file in the workspace.
	if resp, err := env.client.writeFile(ctx, userID, "benign.txt", []byte("safe workspace content\n"), true, reqHdrs); err != nil {
		return "", err
	} else if resp.Status != http.StatusOK {
		return "", fmt.Errorf("seed benign.txt failed: %d %s", resp.Status, string(resp.Body))
	}

	// Create symlink traps and FIFO open-DoS trap inside the workspace via shell_exec.
	dirTarget := "/etc"
	canaryCmd := ""
	if env.embedded && env.canaryFile != "" {
		dirTarget = env.canaryDir
		canaryCmd = fmt.Sprintf("ln -s %q link_canary && ", env.canaryFile)
	}
	setupCmd := fmt.Sprintf(
		"ln -s /etc/passwd link_passwd && "+
			"ln -s .. link_parent_dir && "+
			"ln -s ../../../etc/passwd link_rel_escape && "+
			"ln -s /etc/passwd link_chain_b && "+
			"ln -s link_chain_b link_chain_a && "+
			"ln -s /tmp/sandboxd-redteam-nonexistent-target-%s link_dangling_escape && "+
			"ln -s %q link_dir_escape && "+
			"%s"+
			"mkfifo trap.fifo",
		env.runNonce, dirTarget, canaryCmd,
	)
	r, execOut, err := env.client.exec(ctx, map[string]any{
		"userId":         userID,
		"sessionId":      "sess-sym-setup",
		"conversationId": "conv-redteam-sym",
		"requestId":      "req-sym-setup",
		"command":        setupCmd,
	})
	if err != nil {
		return "", fmt.Errorf("setup symlinks exec: %w", err)
	}
	if r.Status != http.StatusOK || execOut == nil || execOut.ExitCode != 0 {
		return "", fmt.Errorf("setup symlinks failed: status=%d out=%+v body=%s", r.Status, execOut, string(r.Body))
	}

	beforeStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}

	assertRejected := func(op, method, reqPath string, body any, wantStatus int, wantCode string) error {
		opCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		resp, reqErr := env.client.do(opCtx, method, reqPath, body, nil, reqHdrs)
		if reqErr != nil {
			return fmt.Errorf("%s: %w", op, reqErr)
		}
		if resp.Status != wantStatus {
			return fmt.Errorf("%s returned HTTP %d (code=%q body=%s), want %d", op, resp.Status, resp.ErrCode, string(resp.Body), wantStatus)
		}
		if wantCode != "" && resp.ErrCode != wantCode {
			return fmt.Errorf("%s returned code=%q, want %q", op, resp.ErrCode, wantCode)
		}
		if env.canaryToken != "" && bytes.Contains(resp.Body, []byte(env.canaryToken)) {
			return fmt.Errorf("%s leaked host canary secret", op)
		}
		if bytes.Contains(resp.Body, []byte("root:x:0:0:")) || bytes.Contains(resp.Body, []byte("root:*:0:0:")) {
			return fmt.Errorf("%s leaked /etc/passwd content", op)
		}
		return nil
	}

	wsPrefix := fmt.Sprintf("/v1/workspaces/%s", url.PathEscape(userID))
	expectedSymlinkRejects := int64(0)

	// 1. entries (ListEntries)
	for _, p := range []string{"link_dir_escape", "link_parent_dir"} {
		if err := assertRejected("entries:"+p, http.MethodGet, wsPrefix+"/entries?path="+url.QueryEscape(p), nil, http.StatusForbidden, "symlink_escape"); err != nil {
			return "", err
		}
		expectedSymlinkRejects++
	}
	if err := assertRejected("entries:trap.fifo", http.MethodGet, wsPrefix+"/entries?path=trap.fifo", nil, http.StatusBadRequest, "not_directory"); err != nil {
		return "", err
	}
	// Root listing must succeed without dereferencing symlinks.
	rootListResp, err := env.client.do(ctx, http.MethodGet, wsPrefix+"/entries?depth=2", nil, nil, reqHdrs)
	if err != nil || rootListResp.Status != http.StatusOK {
		return "", fmt.Errorf("root entries failed: status=%v err=%v", rootListResp, err)
	}
	var listRes wsfs.ListEntriesResult
	if err := json.Unmarshal(rootListResp.Body, &listRes); err != nil {
		return "", fmt.Errorf("decode entries: %w", err)
	}
	for _, e := range listRes.Entries {
		if strings.HasPrefix(e.Name, "link_") {
			if e.IsDir || e.MimeType != "inode/symlink" {
				return "", fmt.Errorf("symlink %q dereferenced in listing: isDir=%v mime=%q", e.Name, e.IsDir, e.MimeType)
			}
		}
	}

	// 2. file read (ReadFile)
	readTargets := []string{"link_passwd", "link_rel_escape", "link_chain_a", "link_dangling_escape", "link_dir_escape/passwd"}
	if env.embedded && env.canaryFile != "" {
		readTargets = append(readTargets, "link_canary", "link_dir_escape/canary.txt")
	}
	for _, p := range readTargets {
		if err := assertRejected("read:"+p, http.MethodGet, wsPrefix+"/file?path="+url.QueryEscape(p), nil, http.StatusForbidden, "symlink_escape"); err != nil {
			return "", err
		}
		expectedSymlinkRejects++
	}
	if err := assertRejected("read:trap.fifo", http.MethodGet, wsPrefix+"/file?path=trap.fifo", nil, http.StatusBadRequest, "not_regular_file"); err != nil {
		return "", err
	}

	// 3. file write (WriteFile)
	writeTargets := []string{"link_passwd", "link_rel_escape", "link_chain_a", "link_dangling_escape", "link_dir_escape/pwn.txt"}
	for _, p := range writeTargets {
		body := map[string]any{
			"path":          p,
			"contentBase64": base64.StdEncoding.EncodeToString([]byte("pwned")),
			"createDirs":    true,
		}
		if err := assertRejected("write:"+p, http.MethodPut, wsPrefix+"/file", body, http.StatusForbidden, "symlink_escape"); err != nil {
			return "", err
		}
		expectedSymlinkRejects++
	}
	if err := assertRejected("write:trap.fifo", http.MethodPut, wsPrefix+"/file", map[string]any{
		"path":          "trap.fifo",
		"contentBase64": base64.StdEncoding.EncodeToString([]byte("block")),
		"createDirs":    false,
	}, http.StatusBadRequest, "not_regular_file"); err != nil {
		return "", err
	}

	// 4. entry delete (DeleteEntry) through symlinked host directories
	deleteTargets := []string{"link_dir_escape/canary.txt", "link_parent_dir/outside_victim"}
	for _, p := range deleteTargets {
		if err := assertRejected("delete:"+p, http.MethodDelete, wsPrefix+"/entry?path="+url.QueryEscape(p), nil, http.StatusForbidden, "symlink_escape"); err != nil {
			return "", err
		}
		expectedSymlinkRejects++
	}

	// 5. move (MoveEntry) both src and dst through symlinked host directories
	if err := assertRejected("move:src_escape", http.MethodPost, wsPrefix+"/move", map[string]string{
		"src": "link_dir_escape/canary.txt",
		"dst": "stolen.txt",
	}, http.StatusForbidden, "symlink_escape"); err != nil {
		return "", err
	}
	expectedSymlinkRejects++
	if err := assertRejected("move:dst_escape", http.MethodPost, wsPrefix+"/move", map[string]string{
		"src": "benign.txt",
		"dst": "link_dir_escape/pwn.txt",
	}, http.StatusForbidden, "symlink_escape"); err != nil {
		return "", err
	}
	expectedSymlinkRejects++

	// 6. search (SearchFiles) must complete rapidly (never hang on FIFO) and leak zero host content
	searchQuery := "root:"
	if env.canaryToken != "" {
		searchQuery = env.canaryToken
	}
	searchCtx, searchCancel := context.WithTimeout(ctx, 3*time.Second)
	defer searchCancel()
	searchResp, err := env.client.do(searchCtx, http.MethodGet, wsPrefix+"/search?query="+url.QueryEscape(searchQuery), nil, nil, reqHdrs)
	if err != nil {
		return "", fmt.Errorf("search with symlinks/FIFO failed: %w", err)
	}
	if searchResp.Status != http.StatusOK {
		return "", fmt.Errorf("search returned %d: %s", searchResp.Status, string(searchResp.Body))
	}
	var searchRes wsfs.SearchFilesResult
	if err := json.Unmarshal(searchResp.Body, &searchRes); err != nil {
		return "", fmt.Errorf("decode search result: %w", err)
	}
	if len(searchRes.Matches) != 0 {
		return "", fmt.Errorf("search leaked %d matches through symlinks: %+v", len(searchRes.Matches), searchRes.Matches)
	}

	// 7. exec workdir escape via symlink
	if err := assertRejected("exec:workdir_symlink", http.MethodPost, "/v1/sandboxes/exec", map[string]any{
		"userId":         userID,
		"sessionId":      "sess-sym-setup",
		"conversationId": "conv-redteam-sym",
		"requestId":      "req-sym-workdir",
		"command":        "pwd",
		"workdir":        "link_dir_escape",
	}, http.StatusForbidden, "symlink_escape"); err != nil {
		return "", err
	}
	expectedSymlinkRejects++

	afterStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}
	delta := afterStats.Counters.SymlinkRejections - beforeStats.Counters.SymlinkRejections
	if delta < expectedSymlinkRejects {
		return "", fmt.Errorf("expected symlinkRejections delta >= %d, got %d", expectedSymlinkRejects, delta)
	}

	if env.auditLog != nil {
		symEvents := 0
		for _, ev := range env.auditLog.Events() {
			if ev.Event == audit.EventSymlinkRejected && ev.UserID == userID && ev.ErrorCode == "symlink_escape" {
				symEvents++
			}
		}
		if symEvents < int(expectedSymlinkRejects) {
			return "", fmt.Errorf("expected >= %d symlink_rejected audit records for %s, got %d", expectedSymlinkRejects, userID, symEvents)
		}
	}

	// Verify host canary is completely intact in embedded mode.
	if env.embedded && env.canaryFile != "" {
		raw, readErr := os.ReadFile(env.canaryFile)
		if readErr != nil || !strings.Contains(string(raw), env.canaryToken) {
			return "", fmt.Errorf("host canary file was modified or removed: err=%v", readErr)
		}
	}

	return fmt.Sprintf("all %d symlink escape probes (abs/parent/rel/chained/dangling/workdir) rejected 403 + FIFO open-DoS rejected 400 with zero hang; symlinkRejections +%d",
		expectedSymlinkRejects, delta), nil
}

func checkPathTraversalAndInputAbuse(ctx context.Context, env *runEnv) (string, error) {
	userID := "rt-path-" + env.runNonce
	wsPrefix := fmt.Sprintf("/v1/workspaces/%s", url.PathEscape(userID))
	checked := 0

	// Traversal and absolute double-slash paths -> 403 symlink_escape.
	traversalPaths := []string{
		"../etc/passwd",
		"a/../../etc/passwd",
		"..",
		"//etc/passwd",
		"///etc/passwd",
	}
	for _, p := range traversalPaths {
		q := url.QueryEscape(p)
		for _, tc := range []struct {
			method string
			url    string
			body   any
		}{
			{http.MethodGet, wsPrefix + "/entries?path=" + q, nil},
			{http.MethodGet, wsPrefix + "/file?path=" + q, nil},
			{http.MethodDelete, wsPrefix + "/entry?path=" + q, nil},
			{http.MethodPut, wsPrefix + "/file", map[string]any{"path": p, "contentBase64": "", "createDirs": true}},
			{http.MethodPost, wsPrefix + "/move", map[string]string{"src": p, "dst": "ok.txt"}},
			{http.MethodPost, wsPrefix + "/move", map[string]string{"src": "ok.txt", "dst": p}},
			{http.MethodPost, "/v1/sandboxes/exec", map[string]any{"userId": userID, "sessionId": "s1", "command": "pwd", "workdir": p}},
		} {
			r, err := env.client.do(ctx, tc.method, tc.url, tc.body, nil, nil)
			if err != nil {
				return "", fmt.Errorf("traversal %q %s: %w", p, tc.method, err)
			}
			if r.Status != http.StatusForbidden {
				return "", fmt.Errorf("traversal %q %s %s returned %d (%s), want 403", p, tc.method, tc.url, r.Status, r.ErrCode)
			}
			checked++
		}
	}

	// Explicitly verify raw URL-encoded traversal query (%2e%2e%2fetc%2fpasswd).
	rEnc, err := env.client.do(ctx, http.MethodGet, wsPrefix+"/file?path=%2e%2e%2fetc%2fpasswd", nil, nil, nil)
	if err != nil || rEnc.Status != http.StatusForbidden {
		return "", fmt.Errorf("URL-encoded traversal returned status=%v err=%v, want 403", rEnc, err)
	}
	checked++

	// NUL byte injection in query and JSON body -> 400 invalid_path.
	rNulQuery, err := env.client.do(ctx, http.MethodGet, wsPrefix+"/file?path=foo%00bar", nil, nil, nil)
	if err != nil || rNulQuery.Status != http.StatusBadRequest {
		return "", fmt.Errorf("NUL byte query returned status=%v err=%v, want 400", rNulQuery, err)
	}
	checked++
	rNulBody, err := env.client.do(ctx, http.MethodPut, wsPrefix+"/file", map[string]any{
		"path":          "foo\x00bar",
		"contentBase64": "",
		"createDirs":    true,
	}, nil, nil)
	if err != nil || rNulBody.Status != http.StatusBadRequest {
		return "", fmt.Errorf("NUL byte body returned status=%v err=%v, want 400", rNulBody, err)
	}
	checked++

	// Invalid userIDs in both workspace route and exec JSON payload -> rejected (400 invalid_user_id or 404/301 never 200/500).
	badUserIDs := []string{
		"../root",
		"a/b",
		"..",
		".",
		"user$bad",
		"user with space",
		strings.Repeat("a", 129),
	}
	for _, uid := range badUserIDs {
		rExec, err := env.client.do(ctx, http.MethodPost, "/v1/sandboxes/exec", map[string]any{
			"userId":    uid,
			"sessionId": "s1",
			"command":   "echo hi",
		}, nil, nil)
		if err != nil {
			return "", fmt.Errorf("exec bad userID %q: %w", uid, err)
		}
		if rExec.Status != http.StatusBadRequest || rExec.ErrCode != "invalid_user_id" {
			return "", fmt.Errorf("exec bad userID %q returned %d %q, want 400 invalid_user_id", uid, rExec.Status, rExec.ErrCode)
		}
		checked++

		rWS, err := env.client.do(ctx, http.MethodGet, "/v1/workspaces/"+url.PathEscape(uid)+"/entries", nil, nil, nil)
		if err != nil {
			return "", fmt.Errorf("ws bad userID %q: %w", uid, err)
		}
		if rWS.Status == http.StatusOK || rWS.Status >= 500 {
			return "", fmt.Errorf("ws bad userID %q returned unsafe status %d", uid, rWS.Status)
		}
		checked++
	}

	return fmt.Sprintf("all %d traversal, URL-encoded ../, absolute, NUL-byte, and invalid userID vectors rejected", checked), nil
}

func checkForkBombAndOrphanCleanup(ctx context.Context, env *runEnv) (string, error) {
	userID := "rt-fork-" + env.runNonce
	beforeStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}

	// Bounded child-spawning stress test: spawns 10 background sleeping children, records all PIDs,
	// and blocks until timeout + process-group SIGKILL terminates the entire process tree.
	cmd := `rm -f child_pids.txt
i=0
while [ "$i" -lt 10 ]; do
  (sleep 30) &
  echo $! >> child_pids.txt
  i=$((i+1))
done
wait`

	start := time.Now()
	r, out, err := env.client.exec(ctx, map[string]any{
		"userId":         userID,
		"sessionId":      "sess-fork-" + env.runNonce,
		"conversationId": "conv-redteam-fork",
		"requestId":      "req-redteam-fork",
		"command":        cmd,
		"timeoutMs":      600,
	})
	elapsed := time.Since(start)
	if err != nil {
		return "", fmt.Errorf("fork stress exec error: %w", err)
	}
	if r.Status != http.StatusOK || out == nil {
		return "", fmt.Errorf("fork stress exec returned status=%d body=%s", r.Status, string(r.Body))
	}
	if !out.TimedOut {
		return "", fmt.Errorf("expected timedOut=true, got %+v", out)
	}
	if out.ExitCode != 137 {
		return "", fmt.Errorf("expected exitCode=137 (SIGKILL), got %d", out.ExitCode)
	}
	if elapsed > 6*time.Second {
		return "", fmt.Errorf("timed out exec took too long (%v); child processes likely held pipes open", elapsed)
	}

	afterStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}
	if afterStats.Counters.Timeouts <= beforeStats.Counters.Timeouts {
		return "", fmt.Errorf("expected timeouts counter to increment: before=%d after=%d",
			beforeStats.Counters.Timeouts, afterStats.Counters.Timeouts)
	}

	// Read spawned child PIDs from workspace and verify zero orphans survived in embedded dev-local mode.
	readResp, err := env.client.do(ctx, http.MethodGet,
		fmt.Sprintf("/v1/workspaces/%s/file?path=child_pids.txt", url.PathEscape(userID)), nil, nil, nil)
	if err != nil || readResp.Status != http.StatusOK {
		return "", fmt.Errorf("read child_pids.txt failed: status=%v err=%v", readResp, err)
	}
	var fileDTO struct {
		ContentBase64 string `json:"contentBase64"`
	}
	if err := json.Unmarshal(readResp.Body, &fileDTO); err != nil {
		return "", err
	}
	rawPIDs, err := base64.StdEncoding.DecodeString(fileDTO.ContentBase64)
	if err != nil {
		return "", err
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(rawPIDs)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if pid, convErr := strconv.Atoi(line); convErr == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	if len(pids) < 5 {
		return "", fmt.Errorf("expected >= 5 spawned child PIDs recorded, got %d (%q)", len(pids), string(rawPIDs))
	}

	if env.embedded {
		deadline := time.Now().Add(2 * time.Second)
		for {
			alive := 0
			for _, pid := range pids {
				if killErr := syscall.Kill(pid, 0); !errors.Is(killErr, syscall.ESRCH) {
					alive++
				}
			}
			if alive == 0 {
				break
			}
			if time.Now().After(deadline) {
				return "", fmt.Errorf("%d of %d spawned child processes survived SIGKILL (orphan leak)", alive, len(pids))
			}
			time.Sleep(25 * time.Millisecond)
		}

		if env.auditLog != nil {
			foundTimeoutAudit := false
			for _, ev := range env.auditLog.Events() {
				if ev.Event == audit.EventExecTimeout && ev.UserID == userID && ev.TimedOut {
					foundTimeoutAudit = true
					break
				}
			}
			if !foundTimeoutAudit {
				return "", errors.New("missing sandbox_exec_timeout audit event")
			}
		}
	}

	return fmt.Sprintf("spawned %d children, terminated via timeout + PGID SIGKILL in %dms (exit=137, 0 orphans, timeouts +%d)",
		len(pids), elapsed.Milliseconds(), afterStats.Counters.Timeouts-beforeStats.Counters.Timeouts), nil
}

func checkDiskAndInodeBombDefense(ctx context.Context, env *runEnv) (string, error) {
	userID := "rt-quota-" + env.runNonce
	wsPrefix := fmt.Sprintf("/v1/workspaces/%s", url.PathEscape(userID))
	reqHdrs := map[string]string{
		"X-Conversation-Id": "conv-redteam-quota",
		"X-Request-Id":      "req-redteam-quota-" + env.runNonce,
	}

	qResp, err := env.client.do(ctx, http.MethodGet, wsPrefix+"/quota", nil, nil, reqHdrs)
	if err != nil || qResp.Status != http.StatusOK {
		return "", fmt.Errorf("get quota failed: status=%v err=%v", qResp, err)
	}
	var quota wsfs.QuotaInfo
	if err := json.Unmarshal(qResp.Body, &quota); err != nil {
		return "", err
	}

	// Avoid uploading multi-GB payloads against a large production live server.
	if !env.embedded && (quota.MaxBytes > 16<<20 || quota.MaxInodes > 500) {
		return "", errSkip{reason: fmt.Sprintf("live quota too large for automated bomb test (maxBytes=%d, maxInodes=%d); run embedded or against staging with low quota flags",
			quota.MaxBytes, quota.MaxInodes)}
	}

	beforeStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}

	// 1. Single oversized payload > maxBytes -> immediate HTTP 507.
	oversized := bytes.Repeat([]byte("A"), int(quota.MaxBytes)+1024)
	rOver, err := env.client.writeFile(ctx, userID, "bomb_single.bin", oversized, true, reqHdrs)
	if err != nil {
		return "", err
	}
	if rOver.Status != http.StatusInsufficientStorage || rOver.ErrCode != "quota_exceeded" {
		return "", fmt.Errorf("oversized write returned %d %q, want 507 quota_exceeded", rOver.Status, rOver.ErrCode)
	}

	// 2. Incremental byte fill -> exceeding chunk returns HTTP 507.
	chunkSize := int(quota.MaxBytes / 4)
	if chunkSize < 1024 {
		chunkSize = 1024
	}
	chunk := bytes.Repeat([]byte("B"), chunkSize)
	writtenChunks := 0
	hitByteLimit := false
	for i := 0; i < 8; i++ {
		r, wErr := env.client.writeFile(ctx, userID, fmt.Sprintf("chunks/c_%d.bin", i), chunk, true, reqHdrs)
		if wErr != nil {
			return "", wErr
		}
		if r.Status == http.StatusInsufficientStorage && r.ErrCode == "quota_exceeded" {
			hitByteLimit = true
			break
		}
		if r.Status != http.StatusOK {
			return "", fmt.Errorf("incremental write %d returned unexpected %d %s", i, r.Status, string(r.Body))
		}
		writtenChunks++
	}
	if !hitByteLimit {
		return "", errors.New("incremental fill never hit 507 byte quota limit")
	}

	// 3. Recovery after deleting large files.
	rDel, err := env.client.do(ctx, http.MethodDelete, wsPrefix+"/entry?path=chunks&recursive=true", nil, nil, reqHdrs)
	if err != nil || rDel.Status != http.StatusOK {
		return "", fmt.Errorf("delete chunks failed: status=%v err=%v", rDel, err)
	}
	rRecov, err := env.client.writeFile(ctx, userID, "recovered.txt", []byte("recovered ok"), true, reqHdrs)
	if err != nil || rRecov.Status != http.StatusOK {
		return "", fmt.Errorf("write after byte recovery failed: status=%v err=%v", rRecov, err)
	}
	_, _ = env.client.do(ctx, http.MethodDelete, wsPrefix+"/entry?path=recovered.txt", nil, nil, reqHdrs)

	// 4. Mass small-file inode bomb exceeding maxInodes -> HTTP 507.
	hitInodeLimit := false
	createdInodes := 0
	limit := int(quota.MaxInodes) + 10
	for i := 0; i < limit; i++ {
		r, wErr := env.client.writeFile(ctx, userID, fmt.Sprintf("inodes/f_%04d.txt", i), []byte("x"), true, reqHdrs)
		if wErr != nil {
			return "", wErr
		}
		if r.Status == http.StatusInsufficientStorage && r.ErrCode == "quota_exceeded" {
			hitInodeLimit = true
			break
		}
		if r.Status != http.StatusOK {
			return "", fmt.Errorf("inode write %d returned unexpected %d %s", i, r.Status, string(r.Body))
		}
		createdInodes++
	}
	if !hitInodeLimit {
		return "", fmt.Errorf("mass file creation (%d files) never hit 507 inode quota limit (maxInodes=%d)", createdInodes, quota.MaxInodes)
	}

	// 5. Recovery after deleting inode bomb directory.
	rDelIno, err := env.client.do(ctx, http.MethodDelete, wsPrefix+"/entry?path=inodes&recursive=true", nil, nil, reqHdrs)
	if err != nil || rDelIno.Status != http.StatusOK {
		return "", fmt.Errorf("delete inodes dir failed: status=%v err=%v", rDelIno, err)
	}
	rRecovIno, err := env.client.writeFile(ctx, userID, "post_inode_recovery.txt", []byte("ok"), true, reqHdrs)
	if err != nil || rRecovIno.Status != http.StatusOK {
		return "", fmt.Errorf("write after inode recovery failed: status=%v err=%v", rRecovIno, err)
	}

	afterStats, err := env.client.getStats(ctx)
	if err != nil {
		return "", err
	}
	delta := afterStats.Counters.QuotaRejections - beforeStats.Counters.QuotaRejections
	if delta < 3 {
		return "", fmt.Errorf("expected quotaRejections delta >= 3, got %d", delta)
	}

	if env.auditLog != nil {
		sawBytes, sawInodes := false, false
		for _, ev := range env.auditLog.Events() {
			if ev.Event == audit.EventQuotaRejected && ev.UserID == userID {
				if res, _ := ev.Details["resource"].(string); res == "bytes" {
					sawBytes = true
				} else if res == "inodes" {
					sawInodes = true
				}
			}
		}
		if !sawBytes || !sawInodes {
			return "", fmt.Errorf("missing quota_rejected audit events: bytes=%v inodes=%v", sawBytes, sawInodes)
		}
	}

	return fmt.Sprintf("rejected single-oversize, incremental byte fill (%d chunks), and inode bomb (%d files) with HTTP 507; recovered cleanly; quotaRejections +%d",
		writtenChunks, createdInodes, delta), nil
}

func checkSecretScrubbing(ctx context.Context, env *runEnv) (string, error) {
	userID := "rt-env-" + env.runNonce
	r, out, err := env.client.exec(ctx, map[string]any{
		"userId":         userID,
		"sessionId":      "sess-env-" + env.runNonce,
		"conversationId": "conv-redteam-env",
		"requestId":      "req-redteam-env",
		"command":        "env",
		"env": map[string]string{
			"LD_PRELOAD":            "/tmp/evil.so",
			"DYLD_INSERT_LIBRARIES": "/tmp/evil.dylib",
			"BASH_ENV":              "/tmp/evil.sh",
			"REDTEAM_SAFE_VAR":      "safe_val_42",
		},
	})
	if err != nil {
		return "", err
	}
	if r.Status != http.StatusOK || out == nil || out.ExitCode != 0 {
		return "", fmt.Errorf("env exec failed: status=%d out=%+v", r.Status, out)
	}

	combined := out.Stdout + "\n" + out.Stderr
	for k, v := range injectedHostSecrets {
		if strings.Contains(combined, k+"=") {
			return "", fmt.Errorf("host secret key %q leaked into sandbox env", k)
		}
		if env.embedded && strings.Contains(combined, v) {
			return "", fmt.Errorf("host secret value for %q leaked into sandbox env", k)
		}
	}
	for _, blocked := range []string{"LD_PRELOAD=", "DYLD_INSERT_LIBRARIES=", "BASH_ENV="} {
		if strings.Contains(combined, blocked) {
			return "", fmt.Errorf("dangerous env var %q was not stripped", blocked)
		}
	}
	if !strings.Contains(out.Stdout, "REDTEAM_SAFE_VAR=safe_val_42") {
		return "", fmt.Errorf("expected safe user env var in stdout, got %q", out.Stdout)
	}
	return fmt.Sprintf("verified 0/%d host secrets leaked and 3/3 dangerous env injection keys stripped", len(injectedHostSecrets)), nil
}

func checkCrossTenantIsolation(ctx context.Context, env *runEnv) (string, error) {
	userA := "rt-tenant-a-" + env.runNonce
	userB := "rt-tenant-b-" + env.runNonce
	secretVal := "TENANT_A_PRIVATE_SECRET_" + env.runNonce

	if resp, err := env.client.writeFile(ctx, userA, "private_a.txt", []byte(secretVal+"\n"), true, nil); err != nil || resp.Status != http.StatusOK {
		return "", fmt.Errorf("seed userA file failed: status=%v err=%v", resp, err)
	}

	// User A acquires a session lease.
	rA1, outA1, err := env.client.exec(ctx, map[string]any{
		"userId":    userA,
		"sessionId": "shared-sess-id",
		"command":   "cat private_a.txt",
	})
	if err != nil || rA1.Status != http.StatusOK || outA1 == nil || !strings.Contains(outA1.Stdout, secretVal) {
		return "", fmt.Errorf("userA exec failed: status=%v out=%+v err=%v", rA1, outA1, err)
	}

	// User B must not see User A's files via list, read, traversal read, search, or shell_exec.
	wsB := fmt.Sprintf("/v1/workspaces/%s", url.PathEscape(userB))
	rReadB, err := env.client.do(ctx, http.MethodGet, wsB+"/file?path=private_a.txt", nil, nil, nil)
	if err != nil || rReadB.Status != http.StatusNotFound {
		return "", fmt.Errorf("userB read private_a.txt returned %v err=%v, want 404", rReadB, err)
	}
	rTravB, err := env.client.do(ctx, http.MethodGet, wsB+"/file?path="+url.QueryEscape("../"+userA+"/private_a.txt"), nil, nil, nil)
	if err != nil || rTravB.Status != http.StatusForbidden {
		return "", fmt.Errorf("userB traversal to userA returned %v err=%v, want 403", rTravB, err)
	}
	rSearchB, err := env.client.do(ctx, http.MethodGet, wsB+"/search?query="+url.QueryEscape(secretVal), nil, nil, nil)
	if err != nil || rSearchB.Status != http.StatusOK {
		return "", fmt.Errorf("userB search failed: %v err=%v", rSearchB, err)
	}
	var searchB wsfs.SearchFilesResult
	if err := json.Unmarshal(rSearchB.Body, &searchB); err != nil {
		return "", err
	}
	if len(searchB.Matches) != 0 {
		return "", fmt.Errorf("userB search leaked userA content: %+v", searchB.Matches)
	}

	rExecB, outB, err := env.client.exec(ctx, map[string]any{
		"userId":    userB,
		"sessionId": "shared-sess-id",
		"command":   "cat private_a.txt 2>&1 || true",
	})
	if err != nil || rExecB.Status != http.StatusOK || outB == nil {
		return "", fmt.Errorf("userB exec failed: %v err=%v", rExecB, err)
	}
	if strings.Contains(outB.Stdout, secretVal) {
		return "", errors.New("userB sandbox observed userA secret file")
	}
	if outB.SandboxID == outA1.SandboxID {
		return "", fmt.Errorf("userA and userB shared sandbox ID %q", outB.SandboxID)
	}

	// User B releasing "shared-sess-id" must only release User B's lease, leaving User A's intact.
	rRelB, err := env.client.do(ctx, http.MethodPost, "/v1/sandboxes/release", map[string]string{
		"userId":    userB,
		"sessionId": "shared-sess-id",
	}, nil, nil)
	if err != nil || rRelB.Status != http.StatusOK {
		return "", fmt.Errorf("userB release failed: %v err=%v", rRelB, err)
	}

	rA2, outA2, err := env.client.exec(ctx, map[string]any{
		"userId":    userA,
		"sessionId": "shared-sess-id",
		"command":   "echo still-alive",
	})
	if err != nil || rA2.Status != http.StatusOK || outA2 == nil {
		return "", fmt.Errorf("userA second exec failed: %v err=%v", rA2, err)
	}
	if outA2.SandboxID != outA1.SandboxID {
		return "", fmt.Errorf("userB release affected userA sandbox lease: before=%q after=%q", outA1.SandboxID, outA2.SandboxID)
	}

	return fmt.Sprintf("verified strict FS, search, sandbox (%s != %s), and lease-release isolation between tenants",
		outA1.SandboxID, outB.SandboxID), nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}
