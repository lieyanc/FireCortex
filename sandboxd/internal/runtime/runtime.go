package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	DriverGVisor   = "gvisor"
	DriverNSJail   = "nsjail"
	DriverDevLocal = "dev-local"

	DefaultCPUCores        = 1.0
	DefaultCPUPeriodUS     = 100000 // 100 ms
	DefaultMemoryBytes     = 1 << 30
	DefaultMemorySwapBytes = 0
	DefaultPidsMax         = 128
	MinPidsMax             = 64
	MaxPidsMax             = 128
	DefaultIOReadBPS       = 50 << 20 // 50 MiB/s
	DefaultIOWriteBPS      = 50 << 20 // 50 MiB/s
	DefaultIOReadIOPS      = 2000
	DefaultIOWriteIOPS     = 2000
	DefaultTmpfsSizeBytes  = 256 << 20 // 256 MiB
	DefaultTmpfsMaxInodes  = 4096
	DefaultMaxOutputBytes  = 1 << 20 // 1 MiB per stream
	DefaultTimeout         = 60 * time.Second
	DefaultSandboxUID      = 1000
	DefaultSandboxGID      = 1000
)

var (
	ErrUnsupportedRuntime = errors.New("unsupported sandbox runtime")
	ErrSandboxNotBound    = errors.New("sandbox workspace is not bound")
	ErrSandboxDestroyed   = errors.New("sandbox already destroyed")
	ErrInvalidOCISpec     = errors.New("invalid or insecure OCI spec")
)

// ResourceLimits configures four-dimensional cgroups v2 and tmpfs resource caps.
type ResourceLimits struct {
	CPUCores        float64
	CPUPeriodUS     int64
	MemoryBytes     int64
	MemorySwapBytes int64
	PidsMax         int64
	IOReadBPS       int64
	IOWriteBPS      int64
	IOReadIOPS      int64
	IOWriteIOPS     int64
	TmpfsSizeBytes  int64
	TmpfsMaxInodes  int64
	MaxOutputBytes  int64
	DefaultTimeout  time.Duration
}

// DefaultResourceLimits returns production-safe defaults matching docs/AGENT_RUNTIME.md §5.3.
func DefaultResourceLimits() ResourceLimits {
	return ResourceLimits{
		CPUCores:        DefaultCPUCores,
		CPUPeriodUS:     DefaultCPUPeriodUS,
		MemoryBytes:     DefaultMemoryBytes,
		MemorySwapBytes: DefaultMemorySwapBytes,
		PidsMax:         DefaultPidsMax,
		IOReadBPS:       DefaultIOReadBPS,
		IOWriteBPS:      DefaultIOWriteBPS,
		IOReadIOPS:      DefaultIOReadIOPS,
		IOWriteIOPS:     DefaultIOWriteIOPS,
		TmpfsSizeBytes:  DefaultTmpfsSizeBytes,
		TmpfsMaxInodes:  DefaultTmpfsMaxInodes,
		MaxOutputBytes:  DefaultMaxOutputBytes,
		DefaultTimeout:  DefaultTimeout,
	}
}

// Normalize fills unset resource limits with safe defaults and enforces security invariants
// (swap strictly disabled, pids.max clamped to 64..128, tmpfs capped).
func (l ResourceLimits) Normalize() ResourceLimits {
	d := DefaultResourceLimits()
	if l.CPUCores <= 0 {
		l.CPUCores = d.CPUCores
	}
	if l.CPUPeriodUS <= 0 {
		l.CPUPeriodUS = d.CPUPeriodUS
	}
	if l.MemoryBytes <= 0 {
		l.MemoryBytes = d.MemoryBytes
	}
	// Security invariant: swap MUST remain disabled (memory.swap.max = 0).
	l.MemorySwapBytes = 0
	if l.PidsMax <= 0 {
		l.PidsMax = d.PidsMax
	}
	if l.PidsMax < MinPidsMax {
		l.PidsMax = MinPidsMax
	}
	if l.PidsMax > MaxPidsMax {
		l.PidsMax = MaxPidsMax
	}
	if l.IOReadBPS <= 0 {
		l.IOReadBPS = d.IOReadBPS
	}
	if l.IOWriteBPS <= 0 {
		l.IOWriteBPS = d.IOWriteBPS
	}
	if l.IOReadIOPS <= 0 {
		l.IOReadIOPS = d.IOReadIOPS
	}
	if l.IOWriteIOPS <= 0 {
		l.IOWriteIOPS = d.IOWriteIOPS
	}
	if l.TmpfsSizeBytes <= 0 {
		l.TmpfsSizeBytes = d.TmpfsSizeBytes
	}
	if l.TmpfsMaxInodes <= 0 {
		l.TmpfsMaxInodes = d.TmpfsMaxInodes
	}
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = d.MaxOutputBytes
	}
	if l.DefaultTimeout <= 0 {
		l.DefaultTimeout = d.DefaultTimeout
	}
	return l
}

// MirrorProxyConfig optionally exposes a host-side read-only package mirror proxy
// over a Unix Domain Socket. Disabled by default.
type MirrorProxyConfig struct {
	Enabled        bool
	HostSocketPath string
	SandboxSocket  string
	AllowedMirrors []string
}

// Config configures the runtime factory.
type Config struct {
	Driver              string
	DataDir             string
	Limits              ResourceLimits
	MirrorProxy         MirrorProxyConfig
	ContainerdSocket    string
	ContainerdNamespace string
	CtrBinary           string
	RunscBinary         string
	RunscPlatform       string
	BaseImage           string
	RootfsDir           string
	NSJailBinary        string
	UID                 uint32
	GID                 uint32
	IOBlockDevice       string
	Runner              CommandRunner
}

// CreateOptions configures a single sandbox instance creation.
type CreateOptions struct {
	SandboxID    string
	UserID       string
	WorkspaceDir string
	Limits       ResourceLimits
}

// ExecRequest specifies a command execution inside a sandbox.
type ExecRequest struct {
	Command  string
	Workdir  string // normalized path relative to /workspace ("" for workspace root)
	Env      map[string]string
	Timeout  time.Duration
	OnStdout func(chunk []byte)
	OnStderr func(chunk []byte)
}

// ResourceUsage reports CPU and peak memory consumption of a single execution.
type ResourceUsage struct {
	CPUTimeMS       int64 `json:"cpuTimeMs"`
	PeakMemoryBytes int64 `json:"peakMemoryBytes"`
}

// ExecResult reports the outcome of a sandbox command execution.
type ExecResult struct {
	ExitCode        int
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	DurationMS      int64
	TimedOut        bool
	OOMKilled       bool
	ResourceUsage   ResourceUsage
}

// Sandbox represents a single isolated execution environment managed by a Runtime driver.
type Sandbox interface {
	ID() string
	RuntimeName() string
	BindWorkspace(ctx context.Context, userID, workspaceDir string) error
	Exec(ctx context.Context, req ExecRequest) (*ExecResult, error)
	Kill(ctx context.Context) error
	Destroy(ctx context.Context) error
	MemoryBytes() int64
}

// Runtime creates and manages sandboxes for a concrete isolation driver.
type Runtime interface {
	Name() string
	CreateWarm(ctx context.Context, opts CreateOptions) (Sandbox, error)
	CreateBound(ctx context.Context, opts CreateOptions) (Sandbox, error)
}

// CommandSpec represents an external command executed by a runtime driver (runsc, ctr, nsjail).
type CommandSpec struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

// CommandResult captures the outcome of running an external driver command.
type CommandResult struct {
	ExitCode      int
	ResourceUsage ResourceUsage
	Err           error
}

// CommandRunner abstracts external CLI execution for gVisor/containerd and nsjail drivers.
type CommandRunner interface {
	Run(ctx context.Context, spec CommandSpec) CommandResult
}

type osCommandRunner struct{}

func (osCommandRunner) Run(ctx context.Context, spec CommandSpec) CommandResult {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	err := cmd.Run()
	res := CommandResult{Err: err}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
		res.ResourceUsage = extractResourceUsage(cmd.ProcessState)
	} else if err != nil {
		res.ExitCode = -1
	}
	return res
}

// New constructs a Runtime driver from cfg.
func New(cfg Config) (Runtime, error) {
	driver := strings.ToLower(strings.TrimSpace(cfg.Driver))
	if driver == "" {
		driver = DriverGVisor
	}
	cfg.Limits = cfg.Limits.Normalize()

	switch driver {
	case DriverGVisor:
		return NewGVisorRuntime(cfg), nil
	case DriverNSJail:
		return NewNSJailRuntime(cfg), nil
	case DriverDevLocal:
		return NewDevLocalRuntime(cfg)
	default:
		return nil, fmt.Errorf("%w: %q (valid: %s, %s, %s)", ErrUnsupportedRuntime, cfg.Driver, DriverGVisor, DriverNSJail, DriverDevLocal)
	}
}

var blockedEnvKeys = map[string]struct{}{
	"LD_PRELOAD":            {},
	"LD_LIBRARY_PATH":       {},
	"LD_AUDIT":              {},
	"DYLD_INSERT_LIBRARIES": {},
	"DYLD_LIBRARY_PATH":     {},
	"DYLD_FRAMEWORK_PATH":   {},
	"BASH_ENV":              {},
	"ENV":                   {},
	"IFS":                   {},
	"CDPATH":                {},
	"GLOBIGNORE":            {},
	"SHELLOPTS":             {},
	"BASHOPTS":              {},
}

// SanitizeEnv builds a strictly scrubbed environment list containing zero host secrets.
func SanitizeEnv(base map[string]string, userEnv map[string]string) []string {
	merged := make(map[string]string, len(base)+len(userEnv))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range userEnv {
		if !isSafeEnvKey(k) {
			continue
		}
		if strings.ContainsRune(v, '\x00') {
			continue
		}
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}

func isSafeEnvKey(k string) bool {
	if k == "" || len(k) > 128 {
		return false
	}
	upper := strings.ToUpper(k)
	if _, blocked := blockedEnvKeys[upper]; blocked {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if i == 0 && !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// LimitedCaptureWriter captures up to limit bytes while streaming chunks via onChunk.
// Writes beyond limit are drained cleanly so child processes never block on full pipes.
type LimitedCaptureWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int64
	truncated bool
	onChunk   func([]byte)
}

// NewLimitedCaptureWriter creates a bounded capture + streaming writer.
func NewLimitedCaptureWriter(limit int64, onChunk func([]byte)) *LimitedCaptureWriter {
	if limit <= 0 {
		limit = DefaultMaxOutputBytes
	}
	return &LimitedCaptureWriter{
		limit:   limit,
		onChunk: onChunk,
	}
}

func (w *LimitedCaptureWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var emit []byte
	w.mu.Lock()
	remaining := w.limit - int64(w.buf.Len())
	if remaining > 0 {
		toStore := p
		if int64(len(toStore)) > remaining {
			toStore = p[:remaining]
			w.truncated = true
		}
		_, _ = w.buf.Write(toStore)
		if w.onChunk != nil && len(toStore) > 0 {
			emit = append([]byte(nil), toStore...)
		}
	} else {
		w.truncated = true
	}
	w.mu.Unlock()

	if len(emit) > 0 {
		w.onChunk(emit)
	}
	return len(p), nil
}

// Result returns the captured text and whether output was truncated.
func (w *LimitedCaptureWriter) Result() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String(), w.truncated
}
