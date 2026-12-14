package bench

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
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	sbxruntime "github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
	"github.com/lieyanc/FireCortex/sandboxd/internal/server"
)

// Config configures a concurrent conversation load benchmark modeling docs/AGENT_RUNTIME.md §6.1.
type Config struct {
	Endpoint         string
	AuthToken        string
	TLSCAFile        string
	TLSCertFile      string
	TLSKeyFile       string
	Conversations    int
	ShellRatio       float64
	MaxSandboxes     int
	WarmPool         int
	MaxQueue         int
	IdleTTL          time.Duration
	QueueTimeout     time.Duration
	DefaultTimeout   time.Duration
	Duration         time.Duration
	Rounds           int
	ThinkDelay       time.Duration
	MaxBytesPerUser  int64
	MaxInodesPerUser int64
}

// Normalize applies safe defaults matching docs/AGENT_RUNTIME.md §6.1.
func (c Config) Normalize() Config {
	if c.Conversations <= 0 {
		c.Conversations = 300
	}
	if c.ShellRatio < 0 {
		c.ShellRatio = 0
	}
	if c.ShellRatio > 1 {
		c.ShellRatio = 1
	}
	if c.MaxSandboxes <= 0 {
		c.MaxSandboxes = 60
	}
	if c.WarmPool < 0 {
		c.WarmPool = 0
	}
	if c.MaxQueue <= 0 {
		c.MaxQueue = max(c.Conversations, 100)
	}
	if c.IdleTTL <= 0 {
		c.IdleTTL = 30 * time.Second
	}
	if c.QueueTimeout <= 0 {
		c.QueueTimeout = 30 * time.Second
	}
	if c.DefaultTimeout <= 0 {
		c.DefaultTimeout = 30 * time.Second
	}
	if c.Rounds <= 0 && c.Duration <= 0 {
		c.Duration = 10 * time.Second
	}
	if c.ThinkDelay < 0 {
		c.ThinkDelay = 0
	}
	if c.MaxBytesPerUser <= 0 {
		c.MaxBytesPerUser = 64 << 20 // 64 MiB per virtual user
	}
	if c.MaxInodesPerUser <= 0 {
		c.MaxInodesPerUser = 2000
	}
	return c
}

// LatencySummary reports distribution percentiles in milliseconds.
type LatencySummary struct {
	Count int     `json:"count"`
	MinMS float64 `json:"minMs"`
	P50MS float64 `json:"p50Ms"`
	P95MS float64 `json:"p95Ms"`
	P99MS float64 `json:"p99Ms"`
	MaxMS float64 `json:"maxMs"`
	AvgMS float64 `json:"avgMs"`
}

// RuntimeMemReport captures Go runtime heap, allocation, GC, and goroutine stats.
type RuntimeMemReport struct {
	HeapAllocBytes       uint64 `json:"heapAllocBytes"`
	HeapInuseBytes       uint64 `json:"heapInuseBytes"`
	HeapObjects          uint64 `json:"heapObjects"`
	TotalAllocDeltaBytes uint64 `json:"totalAllocDeltaBytes"`
	NumGCDelta           uint32 `json:"numGCDelta"`
	Goroutines           int    `json:"goroutines"`
}

// SchedulerReport summarizes sandboxd pool counters and computed efficiency ratios.
type SchedulerReport struct {
	Runtime           string  `json:"runtime"`
	MaxSandboxes      int     `json:"maxSandboxes"`
	WarmPoolTarget    int     `json:"warmPoolTarget"`
	FinalWarmPool     int     `json:"finalWarmPool"`
	FinalActive       int     `json:"finalActive"`
	FinalIdle         int     `json:"finalIdle"`
	TotalExecs        int64   `json:"totalExecs"`
	WarmHits          int64   `json:"warmHits"`
	ColdStarts        int64   `json:"coldStarts"`
	SessionReuses     int64   `json:"sessionReuses"`
	LRUEvictions      int64   `json:"lruEvictions"`
	Timeouts          int64   `json:"timeouts"`
	OOMKills          int64   `json:"oomKills"`
	QuotaRejections   int64   `json:"quotaRejections"`
	SymlinkRejections int64   `json:"symlinkRejections"`
	WarmPoolHitRate   float64 `json:"warmPoolHitRate"`
	SessionReuseRate  float64 `json:"sessionReuseRate"`
	FastPathHitRate   float64 `json:"fastPathHitRate"`
	DiskUsedBytes     int64   `json:"diskUsedBytes"`
	DiskTotalBytes    int64   `json:"diskTotalBytes"`
	MemoryUsedBytes   int64   `json:"memoryUsedBytes"`
	MemoryTotalBytes  int64   `json:"memoryTotalBytes"`
}

// Report aggregates all metrics produced by a benchmark run.
type Report struct {
	Target             string           `json:"target"`
	Embedded           bool             `json:"embedded"`
	StartedAt          time.Time        `json:"startedAt"`
	ElapsedMS          int64            `json:"elapsedMs"`
	Conversations      int              `json:"conversations"`
	ShellConversations int              `json:"shellConversations"`
	FSConversations    int              `json:"fsConversations"`
	ShellRatio         float64          `json:"shellRatio"`
	Rounds             int              `json:"rounds,omitempty"`
	DurationSeconds    float64          `json:"durationSeconds,omitempty"`
	TotalOps           int64            `json:"totalOps"`
	ShellOps           int64            `json:"shellOps"`
	FSOps              int64            `json:"fsOps"`
	SucceededOps       int64            `json:"succeededOps"`
	FailedOps          int64            `json:"failedOps"`
	QueueFullErrors    int64            `json:"queueFullErrors"`
	QueueTimeoutErrors int64            `json:"queueTimeoutErrors"`
	OpsPerSecond       float64          `json:"opsPerSecond"`
	WaitQueueLatency   LatencySummary   `json:"waitQueueLatency"`
	ExecLatency        LatencySummary   `json:"execLatency"`
	ShellTotalLatency  LatencySummary   `json:"shellTotalLatency"`
	FSLatency          LatencySummary   `json:"fsLatency"`
	Scheduler          SchedulerReport  `json:"scheduler"`
	GoRuntime          RuntimeMemReport `json:"goRuntime"`
	SampleErrors       []string         `json:"sampleErrors,omitempty"`
}

// FormatJSON renders the benchmark report as indented JSON.
func (r *Report) FormatJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// FormatText renders a structured human-readable benchmark report.
func (r *Report) FormatText() string {
	var b strings.Builder
	mode := "live"
	if r.Embedded {
		mode = "embedded"
	}
	fmt.Fprintf(&b, "sandboxd Concurrent Load Benchmark Report\n")
	fmt.Fprintf(&b, "Target:         %s (%s, runtime=%s)\n", r.Target, mode, r.Scheduler.Runtime)
	fmt.Fprintf(&b, "Workload:       %d concurrent conversations (%d shell / %d FS, shellRatio=%.0f%%)",
		r.Conversations, r.ShellConversations, r.FSConversations, r.ShellRatio*100)
	if r.Rounds > 0 {
		fmt.Fprintf(&b, ", rounds=%d\n", r.Rounds)
	} else {
		fmt.Fprintf(&b, ", duration=%.1fs\n", r.DurationSeconds)
	}
	fmt.Fprintf(&b, "Pool Config:    maxSandboxes=%d, warmPool=%d\n", r.Scheduler.MaxSandboxes, r.Scheduler.WarmPoolTarget)
	fmt.Fprintf(&b, "Elapsed:        %dms (%.1f ops/sec)\n\n", r.ElapsedMS, r.OpsPerSecond)

	fmt.Fprintf(&b, "Operations:\n")
	fmt.Fprintf(&b, "  Total=%d (Shell=%d, FS=%d)  Succeeded=%d  Failed=%d  QueueFull=%d  QueueTimeout=%d\n\n",
		r.TotalOps, r.ShellOps, r.FSOps, r.SucceededOps, r.FailedOps, r.QueueFullErrors, r.QueueTimeoutErrors)

	fmt.Fprintf(&b, "Scheduler & Pool Efficiency:\n")
	fmt.Fprintf(&b, "  Execs=%d  WarmHits=%d  ColdStarts=%d  SessionReuses=%d  LRUEvictions=%d\n",
		r.Scheduler.TotalExecs, r.Scheduler.WarmHits, r.Scheduler.ColdStarts, r.Scheduler.SessionReuses, r.Scheduler.LRUEvictions)
	fmt.Fprintf(&b, "  WarmPoolHitRate=%.1f%%  SessionReuseRate=%.1f%%  FastPathHitRate=%.1f%%\n",
		r.Scheduler.WarmPoolHitRate*100, r.Scheduler.SessionReuseRate*100, r.Scheduler.FastPathHitRate*100)
	fmt.Fprintf(&b, "  Timeouts=%d  OOMKills=%d  QuotaRejections=%d  SymlinkRejections=%d\n\n",
		r.Scheduler.Timeouts, r.Scheduler.OOMKills, r.Scheduler.QuotaRejections, r.Scheduler.SymlinkRejections)

	fmt.Fprintf(&b, "Latencies (ms):\n")
	fmt.Fprintf(&b, "  Wait Queue (n=%4d): P50=%6.2f  P95=%6.2f  P99=%6.2f  Max=%6.2f  Avg=%6.2f\n",
		r.WaitQueueLatency.Count, r.WaitQueueLatency.P50MS, r.WaitQueueLatency.P95MS, r.WaitQueueLatency.P99MS, r.WaitQueueLatency.MaxMS, r.WaitQueueLatency.AvgMS)
	fmt.Fprintf(&b, "  Shell Exec (n=%4d): P50=%6.2f  P95=%6.2f  P99=%6.2f  Max=%6.2f  Avg=%6.2f\n",
		r.ExecLatency.Count, r.ExecLatency.P50MS, r.ExecLatency.P95MS, r.ExecLatency.P99MS, r.ExecLatency.MaxMS, r.ExecLatency.AvgMS)
	fmt.Fprintf(&b, "  Shell E2E  (n=%4d): P50=%6.2f  P95=%6.2f  P99=%6.2f  Max=%6.2f  Avg=%6.2f\n",
		r.ShellTotalLatency.Count, r.ShellTotalLatency.P50MS, r.ShellTotalLatency.P95MS, r.ShellTotalLatency.P99MS, r.ShellTotalLatency.MaxMS, r.ShellTotalLatency.AvgMS)
	fmt.Fprintf(&b, "  Workspace  (n=%4d): P50=%6.2f  P95=%6.2f  P99=%6.2f  Max=%6.2f  Avg=%6.2f\n\n",
		r.FSLatency.Count, r.FSLatency.P50MS, r.FSLatency.P95MS, r.FSLatency.P99MS, r.FSLatency.MaxMS, r.FSLatency.AvgMS)

	fmt.Fprintf(&b, "Go Runtime Memory:\n")
	fmt.Fprintf(&b, "  HeapAlloc=%.2f MiB  HeapInuse=%.2f MiB  TotalAllocDelta=%.2f MiB  NumGCDelta=%d  Goroutines=%d\n",
		float64(r.GoRuntime.HeapAllocBytes)/(1<<20),
		float64(r.GoRuntime.HeapInuseBytes)/(1<<20),
		float64(r.GoRuntime.TotalAllocDeltaBytes)/(1<<20),
		r.GoRuntime.NumGCDelta,
		r.GoRuntime.Goroutines,
	)
	if len(r.SampleErrors) > 0 {
		fmt.Fprintf(&b, "\nSample Errors (%d):\n", len(r.SampleErrors))
		for _, e := range r.SampleErrors {
			fmt.Fprintf(&b, "  - %s\n", e)
		}
	}
	return b.String()
}

type benchClient struct {
	baseURL         string
	authToken       string
	fsTransport     *http.Transport
	streamTransport *http.Transport
	fsHTTP          *http.Client
	streamHTTP      *http.Client
}

func newBenchClient(endpoint, authToken, caFile, certFile, keyFile string, shellConvs int) (*benchClient, error) {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed == nil {
		return nil, fmt.Errorf("invalid endpoint %q: %w", endpoint, err)
	}

	makeTransport := func(maxConns int) (*http.Transport, string, error) {
		dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		tr := &http.Transport{
			MaxIdleConns:        maxConns,
			MaxIdleConnsPerHost: maxConns,
			MaxConnsPerHost:     maxConns,
			IdleConnTimeout:     60 * time.Second,
		}
		switch strings.ToLower(parsed.Scheme) {
		case "unix":
			sockPath := parsed.Path
			if parsed.Host != "" {
				sockPath = parsed.Host + parsed.Path
			}
			if sockPath == "" {
				return nil, "", fmt.Errorf("empty unix socket path in %q", endpoint)
			}
			tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				var lastErr error
				for attempt := 0; attempt < 6; attempt++ {
					conn, dialErr := dialer.DialContext(ctx, "unix", sockPath)
					if dialErr == nil {
						return conn, nil
					}
					lastErr = dialErr
					if !isTransientDialErr(dialErr) || ctx.Err() != nil {
						return nil, dialErr
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(time.Duration(10*(attempt+1)) * time.Millisecond):
					}
				}
				return nil, lastErr
			}
			return tr, "http://sandboxd.local", nil
		case "http":
			tr.DialContext = dialer.DialContext
			return tr, strings.TrimRight(parsed.String(), "/"), nil
		case "https":
			tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
			if caFile != "" {
				pemBytes, readErr := os.ReadFile(caFile)
				if readErr != nil {
					return nil, "", readErr
				}
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM(pemBytes) {
					return nil, "", fmt.Errorf("invalid tls ca pem %q", caFile)
				}
				tlsCfg.RootCAs = pool
			}
			if certFile != "" || keyFile != "" {
				cert, keyErr := tls.LoadX509KeyPair(certFile, keyFile)
				if keyErr != nil {
					return nil, "", keyErr
				}
				tlsCfg.Certificates = []tls.Certificate{cert}
			}
			tr.DialContext = dialer.DialContext
			tr.TLSClientConfig = tlsCfg
			return tr, strings.TrimRight(parsed.String(), "/"), nil
		default:
			return nil, "", fmt.Errorf("unsupported endpoint scheme %q", parsed.Scheme)
		}
	}

	// Keep separate connection pools for streaming shell exec vs fast workspace FS so FS ops
	// are never head-of-line blocked by queued SSE streams and macOS unix backlog is respected.
	streamPoolSize := max(shellConvs+16, 64)
	fsTr, baseURL, err := makeTransport(48)
	if err != nil {
		return nil, err
	}
	streamTr, _, err := makeTransport(streamPoolSize)
	if err != nil {
		fsTr.CloseIdleConnections()
		return nil, err
	}

	return &benchClient{
		baseURL:         baseURL,
		authToken:       authToken,
		fsTransport:     fsTr,
		streamTransport: streamTr,
		fsHTTP:          &http.Client{Transport: fsTr, Timeout: 30 * time.Second},
		streamHTTP:      &http.Client{Transport: streamTr, Timeout: 60 * time.Second},
	}, nil
}

func isTransientDialErr(err error) bool {
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "resource temporarily unavailable") || strings.Contains(msg, "connection refused")
}

func (c *benchClient) close() {
	if c.fsTransport != nil {
		c.fsTransport.CloseIdleConnections()
	}
	if c.streamTransport != nil {
		c.streamTransport.CloseIdleConnections()
	}
}

func (c *benchClient) getStats(ctx context.Context) (*scheduler.Stats, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/stats", nil)
	if err != nil {
		return nil, err
	}
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
	resp, err := c.fsHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /v1/stats status=%d body=%s", resp.StatusCode, string(body))
	}
	var st scheduler.Stats
	if err := json.Unmarshal(body, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (c *benchClient) doFS(ctx context.Context, method, endpoint string, body any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+endpoint, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
	resp, err := c.fsHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s status=%d body=%s", method, endpoint, resp.StatusCode, string(raw))
	}
	return nil
}

type execStreamMetrics struct {
	waitQueueMS float64
	execMS      float64
	totalMS     float64
	errCode     string
	err         error
}

// execStream invokes POST /v1/sandboxes/exec/stream so we measure exact wait-queue latency
// (request send -> SSE `started` event) separately from command execution latency (`started` -> `result`).
func (c *benchClient) execStream(ctx context.Context, userID, sessionID, convID, reqID, command string) execStreamMetrics {
	payload, err := json.Marshal(map[string]any{
		"userId":         userID,
		"sessionId":      sessionID,
		"conversationId": convID,
		"requestId":      reqID,
		"command":        command,
	})
	if err != nil {
		return execStreamMetrics{err: err}
	}

	tStart := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/sandboxes/exec/stream", bytes.NewReader(payload))
	if err != nil {
		return execStreamMetrics{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}

	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return execStreamMetrics{totalMS: durationMS(time.Since(tStart)), err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &env)
		return execStreamMetrics{
			waitQueueMS: durationMS(time.Since(tStart)),
			totalMS:     durationMS(time.Since(tStart)),
			errCode:     env.Error.Code,
			err:         fmt.Errorf("exec/stream status=%d code=%s msg=%s", resp.StatusCode, env.Error.Code, env.Error.Message),
		}
	}

	var (
		tSlotAcquired time.Time
		gotStarted    bool
		gotResult     bool
		eventName     string
		dataLines     []string
		streamErr     error
		errCode       string
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	dispatch := func() {
		if eventName == "" && len(dataLines) == 0 {
			return
		}
		ev := strings.TrimSpace(eventName)
		data := strings.Join(dataLines, "\n")
		eventName = ""
		dataLines = dataLines[:0]

		switch ev {
		case "started":
			if !gotStarted {
				tSlotAcquired = time.Now()
				gotStarted = true
			}
		case "result":
			var out scheduler.ExecOutput
			if uErr := json.Unmarshal([]byte(data), &out); uErr != nil {
				streamErr = fmt.Errorf("decode result: %w", uErr)
				return
			}
			if out.ExitCode != 0 {
				streamErr = fmt.Errorf("command exited %d: %s", out.ExitCode, out.Stderr)
				return
			}
			gotResult = true
		case "error":
			var e struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal([]byte(data), &e)
			errCode = e.Code
			streamErr = fmt.Errorf("sse error %s: %s", e.Code, e.Message)
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			dispatch()
			if streamErr != nil {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	dispatch()

	tDone := time.Now()
	if streamErr == nil {
		if scanErr := scanner.Err(); scanErr != nil {
			streamErr = scanErr
		} else if !gotResult {
			streamErr = errors.New("exec stream closed without result event")
		}
	}
	if !gotStarted {
		tSlotAcquired = tDone
	}

	return execStreamMetrics{
		waitQueueMS: durationMS(tSlotAcquired.Sub(tStart)),
		execMS:      durationMS(tDone.Sub(tSlotAcquired)),
		totalMS:     durationMS(tDone.Sub(tStart)),
		errCode:     errCode,
		err:         streamErr,
	}
}

// Run executes the concurrent conversation load benchmark and returns a structured Report.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	cfg = cfg.Normalize()

	shellConvs := int(math.Round(float64(cfg.Conversations) * cfg.ShellRatio))
	if cfg.ShellRatio > 0 && shellConvs == 0 {
		shellConvs = 1
	}
	if shellConvs > cfg.Conversations {
		shellConvs = cfg.Conversations
	}
	fsConvs := cfg.Conversations - shellConvs

	embedded := strings.TrimSpace(cfg.Endpoint) == ""
	endpoint := cfg.Endpoint
	authToken := cfg.AuthToken

	var cleanup func()
	if embedded {
		var err error
		endpoint, authToken, cleanup, err = startEmbeddedBenchServer(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("start embedded bench server: %w", err)
		}
		defer cleanup()
	}

	client, err := newBenchClient(endpoint, authToken, cfg.TLSCAFile, cfg.TLSCertFile, cfg.TLSKeyFile, shellConvs)
	if err != nil {
		return nil, err
	}
	defer client.close()

	beforeStats, err := client.getStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("initial stats: %w", err)
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	runNonce := fmt.Sprintf("%x", time.Now().UnixNano()&0xffff)
	startedAt := time.Now().UTC()

	var (
		benchCtx    context.Context
		benchCancel context.CancelFunc
	)
	if cfg.Rounds > 0 {
		benchCtx, benchCancel = context.WithCancel(ctx)
	} else {
		benchCtx, benchCancel = context.WithTimeout(ctx, cfg.Duration)
	}
	defer benchCancel()

	var (
		totalOps     atomic.Int64
		shellOps     atomic.Int64
		fsOps        atomic.Int64
		succeededOps atomic.Int64
		failedOps    atomic.Int64
		queueFull    atomic.Int64
		queueTimeout atomic.Int64

		latMu          sync.Mutex
		waitSamples    []float64
		execSamples    []float64
		shellTotSample []float64
		fsSamples      []float64
		sampleErrs     []string
	)

	recordErr := func(errCode string, err error) {
		failedOps.Add(1)
		switch errCode {
		case "queue_full":
			queueFull.Add(1)
		case "queue_timeout":
			queueTimeout.Add(1)
		}
		latMu.Lock()
		if len(sampleErrs) < 10 {
			sampleErrs = append(sampleErrs, err.Error())
		}
		latMu.Unlock()
	}

	var wg sync.WaitGroup
	for i := 0; i < cfg.Conversations; i++ {
		isShell := i < shellConvs
		wg.Add(1)
		go func(idx int, runShell bool) {
			defer wg.Done()

			userID := fmt.Sprintf("bench-%s-u%03d", runNonce, idx)
			sessionID := fmt.Sprintf("conv-%03d", idx)
			convID := fmt.Sprintf("bench-conv-%03d", idx)

			// Spread initial connection burst over ~40ms while preserving full concurrent overlap.
			if stagger := time.Duration(idx%40) * time.Millisecond; stagger > 0 {
				select {
				case <-benchCtx.Done():
					return
				case <-time.After(stagger):
				}
			}

			wsPrefix := "/v1/workspaces/" + url.PathEscape(userID)
			seeded := false

			for round := 0; ; round++ {
				if cfg.Rounds > 0 && round >= cfg.Rounds {
					return
				}
				if benchCtx.Err() != nil {
					return
				}

				reqID := fmt.Sprintf("req-%s-%03d-%d", runNonce, idx, round)
				if runShell {
					totalOps.Add(1)
					shellOps.Add(1)
					cmd := fmt.Sprintf("echo u%03d-r%d > out.txt && cat out.txt", idx, round)
					m := client.execStream(benchCtx, userID, sessionID, convID, reqID, cmd)
					// When duration expires mid-request, ignore context deadline errors after duration end.
					if m.err != nil && cfg.Rounds == 0 && benchCtx.Err() != nil && errors.Is(m.err, context.DeadlineExceeded) {
						totalOps.Add(-1)
						shellOps.Add(-1)
						return
					}
					if m.err != nil {
						recordErr(m.errCode, m.err)
					} else {
						succeededOps.Add(1)
						latMu.Lock()
						waitSamples = append(waitSamples, m.waitQueueMS)
						execSamples = append(execSamples, m.execMS)
						shellTotSample = append(shellTotSample, m.totalMS)
						latMu.Unlock()
					}
				} else {
					totalOps.Add(1)
					fsOps.Add(1)
					t0 := time.Now()
					var opErr error
					switch {
					case !seeded || round%4 == 0:
						content := fmt.Sprintf("conversation %d round %d notes keyword=firecortex\n", idx, round)
						opErr = client.doFS(benchCtx, http.MethodPut, wsPrefix+"/file", map[string]any{
							"path":          "notes.md",
							"contentBase64": base64.StdEncoding.EncodeToString([]byte(content)),
							"createDirs":    true,
						})
						if opErr == nil {
							seeded = true
						}
					case round%4 == 1:
						opErr = client.doFS(benchCtx, http.MethodGet, wsPrefix+"/file?path=notes.md", nil)
					case round%4 == 2:
						opErr = client.doFS(benchCtx, http.MethodGet, wsPrefix+"/entries?depth=2", nil)
					default:
						opErr = client.doFS(benchCtx, http.MethodGet, wsPrefix+"/search?query=firecortex", nil)
					}
					elapsedMS := durationMS(time.Since(t0))
					if opErr != nil && cfg.Rounds == 0 && benchCtx.Err() != nil && errors.Is(opErr, context.DeadlineExceeded) {
						totalOps.Add(-1)
						fsOps.Add(-1)
						return
					}
					if opErr != nil {
						recordErr("", opErr)
					} else {
						succeededOps.Add(1)
						latMu.Lock()
						fsSamples = append(fsSamples, elapsedMS)
						latMu.Unlock()
					}
				}

				if cfg.ThinkDelay > 0 && (cfg.Rounds == 0 || round+1 < cfg.Rounds) {
					select {
					case <-benchCtx.Done():
						return
					case <-time.After(cfg.ThinkDelay):
					}
				}
			}
		}(i, isShell)
	}

	wg.Wait()
	elapsed := time.Since(startedAt)

	afterStats, err := client.getStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("final stats: %w", err)
	}

	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)

	deltaExecs := afterStats.Counters.TotalExecs - beforeStats.Counters.TotalExecs
	deltaWarm := afterStats.Counters.WarmHits - beforeStats.Counters.WarmHits
	deltaCold := afterStats.Counters.ColdStarts - beforeStats.Counters.ColdStarts
	deltaReuse := afterStats.Counters.SessionReuses - beforeStats.Counters.SessionReuses
	deltaLRU := afterStats.Counters.LRUEvictions - beforeStats.Counters.LRUEvictions
	deltaTimeouts := afterStats.Counters.Timeouts - beforeStats.Counters.Timeouts
	deltaOOM := afterStats.Counters.OOMKills - beforeStats.Counters.OOMKills
	deltaQuota := afterStats.Counters.QuotaRejections - beforeStats.Counters.QuotaRejections
	deltaSymlink := afterStats.Counters.SymlinkRejections - beforeStats.Counters.SymlinkRejections

	var warmRate, reuseRate, fastPathRate float64
	if newClaims := deltaWarm + deltaCold; newClaims > 0 {
		warmRate = float64(deltaWarm) / float64(newClaims)
	}
	if deltaExecs > 0 {
		reuseRate = float64(deltaReuse) / float64(deltaExecs)
		fastPathRate = float64(deltaWarm+deltaReuse) / float64(deltaExecs)
	}

	totOps := totalOps.Load()
	opsPerSec := 0.0
	if elapsed.Seconds() > 0 {
		opsPerSec = float64(totOps) / elapsed.Seconds()
	}

	var totalAllocDelta uint64
	if memAfter.TotalAlloc >= memBefore.TotalAlloc {
		totalAllocDelta = memAfter.TotalAlloc - memBefore.TotalAlloc
	}
	var numGCDelta uint32
	if memAfter.NumGC >= memBefore.NumGC {
		numGCDelta = memAfter.NumGC - memBefore.NumGC
	}

	return &Report{
		Target:             endpoint,
		Embedded:           embedded,
		StartedAt:          startedAt,
		ElapsedMS:          elapsed.Milliseconds(),
		Conversations:      cfg.Conversations,
		ShellConversations: shellConvs,
		FSConversations:    fsConvs,
		ShellRatio:         cfg.ShellRatio,
		Rounds:             cfg.Rounds,
		DurationSeconds:    cfg.Duration.Seconds(),
		TotalOps:           totOps,
		ShellOps:           shellOps.Load(),
		FSOps:              fsOps.Load(),
		SucceededOps:       succeededOps.Load(),
		FailedOps:          failedOps.Load(),
		QueueFullErrors:    queueFull.Load(),
		QueueTimeoutErrors: queueTimeout.Load(),
		OpsPerSecond:       opsPerSec,
		WaitQueueLatency:   summarizeLatencies(waitSamples),
		ExecLatency:        summarizeLatencies(execSamples),
		ShellTotalLatency:  summarizeLatencies(shellTotSample),
		FSLatency:          summarizeLatencies(fsSamples),
		Scheduler: SchedulerReport{
			Runtime:           afterStats.Runtime,
			MaxSandboxes:      afterStats.MaxSandboxes,
			WarmPoolTarget:    afterStats.WarmPoolTarget,
			FinalWarmPool:     afterStats.WarmPoolCount,
			FinalActive:       afterStats.ActiveSandboxes,
			FinalIdle:         afterStats.IdleSandboxes,
			TotalExecs:        deltaExecs,
			WarmHits:          deltaWarm,
			ColdStarts:        deltaCold,
			SessionReuses:     deltaReuse,
			LRUEvictions:      deltaLRU,
			Timeouts:          deltaTimeouts,
			OOMKills:          deltaOOM,
			QuotaRejections:   deltaQuota,
			SymlinkRejections: deltaSymlink,
			WarmPoolHitRate:   warmRate,
			SessionReuseRate:  reuseRate,
			FastPathHitRate:   fastPathRate,
			DiskUsedBytes:     afterStats.DiskUsedBytes,
			DiskTotalBytes:    afterStats.DiskTotalBytes,
			MemoryUsedBytes:   afterStats.MemoryUsedBytes,
			MemoryTotalBytes:  afterStats.MemoryTotalBytes,
		},
		GoRuntime: RuntimeMemReport{
			HeapAllocBytes:       memAfter.HeapAlloc,
			HeapInuseBytes:       memAfter.HeapInuse,
			HeapObjects:          memAfter.HeapObjects,
			TotalAllocDeltaBytes: totalAllocDelta,
			NumGCDelta:           numGCDelta,
			Goroutines:           runtime.NumGoroutine(),
		},
		SampleErrors: sampleErrs,
	}, nil
}

func startEmbeddedBenchServer(ctx context.Context, cfg Config) (endpoint string, token string, cleanup func(), err error) {
	tmpRoot, err := os.MkdirTemp("/tmp", "sd-bench-*")
	if err != nil {
		return "", "", nil, err
	}
	dataDir := filepath.Join(tmpRoot, "data")
	sockPath := filepath.Join(tmpRoot, "sd.sock")
	endpoint = "unix://" + sockPath
	token = cfg.AuthToken
	if token == "" {
		token = "bench-token"
	}

	auditLogger := audit.NewLogger(io.Discard)
	qm := wsfs.NewQuotaManager(cfg.MaxBytesPerUser, cfg.MaxInodesPerUser, nil)
	fsSvc, err := wsfs.NewService(dataDir, qm, auditLogger)
	if err != nil {
		_ = os.RemoveAll(tmpRoot)
		return "", "", nil, err
	}
	rt, err := sbxruntime.NewDevLocalRuntime(sbxruntime.Config{
		Driver:  sbxruntime.DriverDevLocal,
		DataDir: dataDir,
		Limits:  sbxruntime.DefaultResourceLimits(),
	})
	if err != nil {
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		return "", "", nil, err
	}
	sched := scheduler.New(scheduler.Config{
		DataDir:        dataDir,
		WarmPoolTarget: cfg.WarmPool,
		MaxSandboxes:   cfg.MaxSandboxes,
		MaxQueueDepth:  cfg.MaxQueue,
		IdleTTL:        cfg.IdleTTL,
		QueueTimeout:   cfg.QueueTimeout,
		DefaultTimeout: cfg.DefaultTimeout,
	}, rt, fsSvc, auditLogger)

	apiSrv := server.New(fsSvc, sched, auditLogger, token)
	ln, err := server.Listen(server.ListenConfig{Address: endpoint})
	if err != nil {
		_ = sched.Shutdown(context.Background())
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
		return "", "", nil, err
	}

	httpSrv := &http.Server{
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = httpSrv.Serve(ln)
	}()

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = sched.WaitWarmPoolReady(waitCtx)

	cleanup = func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()
		_ = httpSrv.Shutdown(shutCtx)
		<-serveDone
		_ = ln.Close()
		_ = sched.Shutdown(shutCtx)
		_ = fsSvc.Close()
		_ = os.RemoveAll(tmpRoot)
	}
	return endpoint, token, cleanup, nil
}

func durationMS(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000.0
}

func summarizeLatencies(samples []float64) LatencySummary {
	if len(samples) == 0 {
		return LatencySummary{}
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	var sum float64
	for _, v := range cp {
		sum += v
	}
	return LatencySummary{
		Count: len(cp),
		MinMS: cp[0],
		P50MS: percentile(cp, 0.50),
		P95MS: percentile(cp, 0.95),
		P99MS: percentile(cp, 0.99),
		MaxMS: cp[len(cp)-1],
		AvgMS: sum / float64(len(cp)),
	}
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
