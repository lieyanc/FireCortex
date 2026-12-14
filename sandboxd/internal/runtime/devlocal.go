package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
)

// DevLocalRuntime is an explicit opt-in local runtime for macOS/Linux development and CI testing
// without containerd. It locks execution to the user's workspace via os.OpenRoot, scrubs host
// environment secrets, applies POSIX rlimits where available, caps stdout/stderr, and kills the
// entire process group (SIGKILL) on timeout or cancellation.
type DevLocalRuntime struct {
	tmpBaseDir string
	limits     ResourceLimits
}

// NewDevLocalRuntime constructs the opt-in dev-local runtime driver.
func NewDevLocalRuntime(cfg Config) (*DevLocalRuntime, error) {
	baseDir := cfg.DataDir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = os.TempDir()
	}
	tmpBase := filepath.Join(baseDir, "dev-local-tmp")
	if err := os.MkdirAll(tmpBase, 0o750); err != nil {
		return nil, fmt.Errorf("create dev-local tmp dir: %w", err)
	}
	return &DevLocalRuntime{
		tmpBaseDir: tmpBase,
		limits:     cfg.Limits.Normalize(),
	}, nil
}

func (r *DevLocalRuntime) Name() string { return DriverDevLocal }

func (r *DevLocalRuntime) CreateWarm(_ context.Context, opts CreateOptions) (Sandbox, error) {
	if strings.TrimSpace(opts.SandboxID) == "" {
		return nil, fmt.Errorf("sandboxID is required")
	}
	tmpDir := filepath.Join(r.tmpBaseDir, opts.SandboxID)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("create sandbox tmp dir: %w", err)
	}
	limits := opts.Limits
	if limits.MemoryBytes == 0 && limits.CPUCores == 0 && limits.PidsMax == 0 {
		limits = r.limits
	} else {
		limits = limits.Normalize()
	}
	return &devLocalSandbox{
		id:     opts.SandboxID,
		tmpDir: tmpDir,
		limits: limits,
	}, nil
}

func (r *DevLocalRuntime) CreateBound(ctx context.Context, opts CreateOptions) (Sandbox, error) {
	sbx, err := r.CreateWarm(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := sbx.BindWorkspace(ctx, opts.UserID, opts.WorkspaceDir); err != nil {
		_ = sbx.Destroy(ctx)
		return nil, err
	}
	return sbx, nil
}

type devLocalSandbox struct {
	id     string
	tmpDir string
	limits ResourceLimits

	mu           sync.Mutex
	userID       string
	workspaceDir string
	activePGID   int
	destroyed    bool
	memBytes     atomic.Int64
}

func (s *devLocalSandbox) ID() string          { return s.id }
func (s *devLocalSandbox) RuntimeName() string { return DriverDevLocal }
func (s *devLocalSandbox) MemoryBytes() int64  { return s.memBytes.Load() }

func (s *devLocalSandbox) BindWorkspace(_ context.Context, userID, workspaceDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyed {
		return ErrSandboxDestroyed
	}
	if strings.TrimSpace(workspaceDir) == "" {
		return ErrSandboxNotBound
	}
	absDir, err := filepath.Abs(workspaceDir)
	if err != nil {
		return err
	}
	s.userID = userID
	s.workspaceDir = absDir
	return nil
}

func (s *devLocalSandbox) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return nil, ErrSandboxDestroyed
	}
	wsDir := s.workspaceDir
	tmpDir := s.tmpDir
	limits := s.limits
	s.mu.Unlock()

	if wsDir == "" {
		return nil, ErrSandboxNotBound
	}

	execDir, err := resolveSafeWorkdir(wsDir, req.Workdir)
	if err != nil {
		return nil, err
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = limits.DefaultTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Scrubbed environment: zero host secrets inherited from sandboxd process.
	envList := SanitizeEnv(map[string]string{
		"PATH":      "/usr/local/bin:/usr/bin:/bin",
		"HOME":      wsDir,
		"TMPDIR":    tmpDir,
		"WORKSPACE": wsDir,
		"LANG":      "C.UTF-8",
		"LC_ALL":    "C.UTF-8",
	}, req.Env)
	sort.Strings(envList)

	// Apply POSIX soft rlimits best-effort before running the user command.
	cpuSec := max(1, int(timeout.Seconds())+1)
	maxFileBlocks := max(1024, int(limits.TmpfsSizeBytes/512))
	wrappedCmd := fmt.Sprintf("ulimit -S -n 1024 2>/dev/null || true; ulimit -S -f %d 2>/dev/null || true; ulimit -S -t %d 2>/dev/null || true\n%s",
		maxFileBlocks, cpuSec, req.Command)

	stdoutBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStdout)
	stderrBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStderr)

	cmd := exec.Command("/bin/sh", "-c", wrappedCmd)
	cmd.Dir = execDir
	cmd.Env = envList
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start dev-local command: %w", err)
	}

	pgid := cmd.Process.Pid
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
		return nil, ErrSandboxDestroyed
	}
	s.activePGID = pgid
	s.mu.Unlock()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	var killedByTimeout bool
	var killedByCancel bool

	select {
	case waitErr = <-waitDone:
		// Ensure any detached background child in this command's process group is cleaned up.
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	case <-execCtx.Done():
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			killedByTimeout = true
		} else {
			killedByCancel = true
		}
		// Repeatedly SIGKILL the entire process group until cmd.Wait returns so any child
		// forked concurrently with the first signal cannot survive holding pipe FDs open.
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		killTicker := time.NewTicker(15 * time.Millisecond)
		defer killTicker.Stop()
	killLoop:
		for {
			select {
			case waitErr = <-waitDone:
				break killLoop
			case <-killTicker.C:
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}

	s.mu.Lock()
	if s.activePGID == pgid {
		s.activePGID = 0
	}
	s.mu.Unlock()

	durationMS := time.Since(start).Milliseconds()
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	} else if waitErr != nil {
		exitCode = -1
	}
	if killedByTimeout || killedByCancel {
		exitCode = 137
	}

	usage := extractResourceUsage(cmd.ProcessState)
	if usage.PeakMemoryBytes > 0 {
		s.memBytes.Store(usage.PeakMemoryBytes)
	}
	stdoutStr, stdoutTrunc := stdoutBuf.Result()
	stderrStr, stderrTrunc := stderrBuf.Result()

	return &ExecResult{
		ExitCode:        exitCode,
		Stdout:          stdoutStr,
		Stderr:          stderrStr,
		StdoutTruncated: stdoutTrunc,
		StderrTruncated: stderrTrunc,
		DurationMS:      durationMS,
		TimedOut:        killedByTimeout,
		OOMKilled:       false,
		ResourceUsage:   usage,
	}, nil
}

func (s *devLocalSandbox) Kill(_ context.Context) error {
	s.mu.Lock()
	pgid := s.activePGID
	s.mu.Unlock()
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	return nil
}

func (s *devLocalSandbox) Destroy(ctx context.Context) error {
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return nil
	}
	s.destroyed = true
	pgid := s.activePGID
	tmpDir := s.tmpDir
	s.mu.Unlock()

	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	s.memBytes.Store(0)
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	return nil
}

// resolveSafeWorkdir validates workdir strictly inside workspaceDir using Go stdlib os.OpenRoot.
func resolveSafeWorkdir(workspaceDir, workdir string) (string, error) {
	rel, display, err := wsfs.NormalizeWorkspacePath(workdir, true)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(workspaceDir)
	if err != nil {
		return "", fmt.Errorf("open workspace root: %w", err)
	}
	defer root.Close()

	info, err := root.Stat(rel)
	if err != nil {
		if strings.Contains(err.Error(), "escapes from parent") || strings.Contains(err.Error(), "path escapes") {
			return "", fmt.Errorf("%w: %s", wsfs.ErrSymlinkEscape, err.Error())
		}
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: workdir %q", wsfs.ErrNotFound, display)
		}
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: workdir %q", wsfs.ErrNotDirectory, display)
	}
	if display == "" {
		return workspaceDir, nil
	}
	return filepath.Join(workspaceDir, filepath.FromSlash(display)), nil
}
