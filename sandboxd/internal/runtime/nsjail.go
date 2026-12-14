package runtime

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
)

const defaultNSJailBinary = "nsjail"

// NSJailRuntime implements the Linux nsjail sandbox driver with a strict Kafel seccomp
// profile (explicitly blocking io_uring, bpf, userfaultfd, ptrace) and cgroups v2 limits.
type NSJailRuntime struct {
	binary      string
	rootfsDir   string
	uid         uint32
	gid         uint32
	limits      ResourceLimits
	mirrorProxy MirrorProxyConfig
	runner      CommandRunner
}

// NewNSJailRuntime constructs an nsjail runtime driver.
func NewNSJailRuntime(cfg Config) *NSJailRuntime {
	bin := cfg.NSJailBinary
	if bin == "" {
		bin = defaultNSJailBinary
	}
	rootfs := cfg.RootfsDir
	if rootfs == "" {
		rootfs = "/"
	}
	uid := cfg.UID
	if uid == 0 {
		uid = DefaultSandboxUID
	}
	gid := cfg.GID
	if gid == 0 {
		gid = DefaultSandboxGID
	}
	runner := cfg.Runner
	if runner == nil {
		runner = osCommandRunner{}
	}
	return &NSJailRuntime{
		binary:      bin,
		rootfsDir:   rootfs,
		uid:         uid,
		gid:         gid,
		limits:      cfg.Limits.Normalize(),
		mirrorProxy: cfg.MirrorProxy,
		runner:      runner,
	}
}

func (r *NSJailRuntime) Name() string { return DriverNSJail }

// BuildSeccompPolicy returns the Kafel seccomp-bpf policy blocking high-risk kernel attack
// surfaces: io_uring, bpf, userfaultfd, ptrace, process_vm_*, mount, and module loading.
func (r *NSJailRuntime) BuildSeccompPolicy() string {
	return strings.Join([]string{
		"KILL_PROCESS {",
		"  io_uring_setup,",
		"  io_uring_enter,",
		"  io_uring_register,",
		"  bpf,",
		"  userfaultfd,",
		"  ptrace,",
		"  process_vm_readv,",
		"  process_vm_writev,",
		"  kexec_load,",
		"  kexec_file_load,",
		"  init_module,",
		"  finit_module,",
		"  delete_module,",
		"  mount,",
		"  umount2,",
		"  pivot_root,",
		"  swapon,",
		"  swapoff,",
		"  reboot",
		"}",
		"DEFAULT ALLOW",
	}, "\n")
}

// BuildArgs builds the exact nsjail CLI invocation enforcing network isolation, cgroups v2,
// seccomp policy, read-only rootfs, size+inode-capped tmpfs /tmp, and /workspace bind mount.
func (r *NSJailRuntime) BuildArgs(workspaceDir string, limits ResourceLimits, req ExecRequest) []string {
	limits = limits.Normalize()
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = limits.DefaultTimeout
	}
	timeoutSec := max(1, int(timeout.Seconds()))
	cpuMSPerSec := max(100, int(limits.CPUCores*1000))

	cwd := "/workspace"
	if _, normWorkdir, err := wsfs.NormalizeWorkspacePath(req.Workdir, true); err == nil && normWorkdir != "" {
		cwd = path.Join("/workspace", normWorkdir)
	}

	tmpfsSpec := fmt.Sprintf("none:/tmp:tmpfs:nosuid,nodev,mode=1777,%s,nr_inodes=%d",
		formatTmpfsSize(limits.TmpfsSizeBytes), limits.TmpfsMaxInodes)

	args := []string{
		"--mode", "o",
		"--quiet",
		"--hostname", "sandbox",
		"--user", strconv.FormatUint(uint64(r.uid), 10),
		"--group", strconv.FormatUint(uint64(r.gid), 10),
		"--time_limit", strconv.Itoa(timeoutSec),
		"--iface_no_lo",
		"--use_cgroupv2",
		"--cgroup_mem_max", strconv.FormatInt(limits.MemoryBytes, 10),
		"--cgroup_mem_swap_max", "0",
		"--cgroup_pids_max", strconv.FormatInt(limits.PidsMax, 10),
		"--cgroup_cpu_ms_per_sec", strconv.Itoa(cpuMSPerSec),
		"--rlimit_nofile", "1024",
		"--rlimit_core", "0",
		"--seccomp_string", r.BuildSeccompPolicy(),
		"-R", r.rootfsDir,
		"-B", workspaceDir + ":/workspace",
		"-m", tmpfsSpec,
		"--cwd", cwd,
	}

	if r.mirrorProxy.Enabled && strings.TrimSpace(r.mirrorProxy.HostSocketPath) != "" {
		sandboxSock := r.mirrorProxy.SandboxSocket
		if sandboxSock == "" {
			sandboxSock = defaultMirrorSandboxSocket
		}
		args = append(args, "-R", r.mirrorProxy.HostSocketPath+":"+sandboxSock)
	}

	baseEnv := map[string]string{
		"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME":   "/workspace",
		"TMPDIR": "/tmp",
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
	}
	if r.mirrorProxy.Enabled && strings.TrimSpace(r.mirrorProxy.HostSocketPath) != "" {
		sandboxSock := r.mirrorProxy.SandboxSocket
		if sandboxSock == "" {
			sandboxSock = defaultMirrorSandboxSocket
		}
		baseEnv["SANDBOXD_MIRROR_PROXY_SOCKET"] = sandboxSock
	}
	envList := SanitizeEnv(baseEnv, req.Env)
	sort.Strings(envList)
	for _, kv := range envList {
		args = append(args, "--env", kv)
	}

	args = append(args, "--", "/bin/sh", "-c", req.Command)
	return args
}

func (r *NSJailRuntime) CreateWarm(_ context.Context, opts CreateOptions) (Sandbox, error) {
	limits := opts.Limits
	if limits.MemoryBytes == 0 && limits.CPUCores == 0 && limits.PidsMax == 0 {
		limits = r.limits
	} else {
		limits = limits.Normalize()
	}
	return &nsjailSandbox{
		rt:     r,
		id:     opts.SandboxID,
		limits: limits,
	}, nil
}

func (r *NSJailRuntime) CreateBound(ctx context.Context, opts CreateOptions) (Sandbox, error) {
	sbx, err := r.CreateWarm(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := sbx.BindWorkspace(ctx, opts.UserID, opts.WorkspaceDir); err != nil {
		return nil, err
	}
	return sbx, nil
}

type nsjailSandbox struct {
	rt *NSJailRuntime
	id string

	mu           sync.Mutex
	userID       string
	workspaceDir string
	limits       ResourceLimits
	cancelActive context.CancelFunc
	destroyed    bool
	memBytes     atomic.Int64
}

func (s *nsjailSandbox) ID() string          { return s.id }
func (s *nsjailSandbox) RuntimeName() string { return DriverNSJail }
func (s *nsjailSandbox) MemoryBytes() int64  { return s.memBytes.Load() }

func (s *nsjailSandbox) BindWorkspace(_ context.Context, userID, workspaceDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyed {
		return ErrSandboxDestroyed
	}
	s.userID = userID
	s.workspaceDir = workspaceDir
	return nil
}

func (s *nsjailSandbox) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	if _, _, err := wsfs.NormalizeWorkspacePath(req.Workdir, true); err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return nil, ErrSandboxDestroyed
	}
	wsDir := s.workspaceDir
	limits := s.limits
	s.mu.Unlock()

	if wsDir == "" {
		return nil, ErrSandboxNotBound
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = limits.DefaultTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	s.mu.Lock()
	s.cancelActive = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.cancelActive = nil
		s.mu.Unlock()
	}()

	stdoutBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStdout)
	stderrBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStderr)

	args := s.rt.BuildArgs(wsDir, limits, req)
	start := time.Now()
	cmdRes := s.rt.runner.Run(execCtx, CommandSpec{
		Name:   s.rt.binary,
		Args:   args,
		Stdout: stdoutBuf,
		Stderr: stderrBuf,
	})
	durationMS := time.Since(start).Milliseconds()

	stdoutStr, stdoutTrunc := stdoutBuf.Result()
	stderrStr, stderrTrunc := stderrBuf.Result()
	timedOut := errors.Is(execCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	if !timedOut && ctx.Err() == nil && cmdRes.Err != nil {
		var exitErr *exec.ExitError
		if !errors.As(cmdRes.Err, &exitErr) {
			return nil, fmt.Errorf("exec nsjail sandbox %s: %w", s.id, cmdRes.Err)
		}
	}
	oomKilled := !timedOut && ctx.Err() == nil && (cmdRes.ExitCode == 137 || strings.Contains(strings.ToLower(stderrStr), "out of memory"))

	if cmdRes.ResourceUsage.PeakMemoryBytes > 0 {
		s.memBytes.Store(cmdRes.ResourceUsage.PeakMemoryBytes)
	}

	return &ExecResult{
		ExitCode:        cmdRes.ExitCode,
		Stdout:          stdoutStr,
		Stderr:          stderrStr,
		StdoutTruncated: stdoutTrunc,
		StderrTruncated: stderrTrunc,
		DurationMS:      durationMS,
		TimedOut:        timedOut,
		OOMKilled:       oomKilled,
		ResourceUsage:   cmdRes.ResourceUsage,
	}, nil
}

func (s *nsjailSandbox) Kill(_ context.Context) error {
	s.mu.Lock()
	cancel := s.cancelActive
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *nsjailSandbox) Destroy(ctx context.Context) error {
	s.mu.Lock()
	s.destroyed = true
	cancel := s.cancelActive
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.memBytes.Store(0)
	return nil
}
