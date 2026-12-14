package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
)

const (
	defaultContainerdSocket    = "/run/containerd/containerd.sock"
	defaultContainerdNamespace = "sandboxd"
	defaultCtrBinary           = "ctr"
	defaultRunscBinary         = "runsc"
	defaultRunscPlatform       = "systrap"
	defaultBaseImage           = "firecortex/sandbox-base:latest"
	defaultIOBlockDevice       = "8:0"
	defaultMirrorSandboxSocket = "/run/sandboxd/mirror.sock"
	containerdRunscRuntime     = "io.containerd.runsc.v1"
)

// OCISpec models the OCI Runtime Specification (v1.0.2+) generated for gVisor (runsc) / containerd.
type OCISpec struct {
	OCIVersion string      `json:"ociVersion"`
	Process    *OCIProcess `json:"process"`
	Root       *OCIRoot    `json:"root"`
	Hostname   string      `json:"hostname"`
	Mounts     []OCIMount  `json:"mounts"`
	Linux      *OCILinux   `json:"linux"`
}

type OCIProcess struct {
	Terminal        bool             `json:"terminal"`
	User            OCIUser          `json:"user"`
	Args            []string         `json:"args"`
	Env             []string         `json:"env"`
	Cwd             string           `json:"cwd"`
	Capabilities    *OCICapabilities `json:"capabilities"`
	Rlimits         []OCIRlimit      `json:"rlimits,omitempty"`
	NoNewPrivileges bool             `json:"noNewPrivileges"`
}

type OCIUser struct {
	UID            uint32   `json:"uid"`
	GID            uint32   `json:"gid"`
	AdditionalGids []uint32 `json:"additionalGids"`
}

type OCICapabilities struct {
	Bounding    []string `json:"bounding"`
	Effective   []string `json:"effective"`
	Inheritable []string `json:"inheritable"`
	Permitted   []string `json:"permitted"`
	Ambient     []string `json:"ambient"`
}

type OCIRlimit struct {
	Type string `json:"type"`
	Hard uint64 `json:"hard"`
	Soft uint64 `json:"soft"`
}

type OCIRoot struct {
	Path     string `json:"path"`
	Readonly bool   `json:"readonly"`
}

type OCIMount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type,omitempty"`
	Source      string   `json:"source,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type OCILinux struct {
	Namespaces    []OCINamespace `json:"namespaces"`
	Resources     *OCIResources  `json:"resources"`
	CgroupsPath   string         `json:"cgroupsPath,omitempty"`
	MaskedPaths   []string       `json:"maskedPaths"`
	ReadonlyPaths []string       `json:"readonlyPaths"`
}

type OCINamespace struct {
	Type string `json:"type"`
}

type OCIResources struct {
	CPU     *OCICPU           `json:"cpu,omitempty"`
	Memory  *OCIMemory        `json:"memory,omitempty"`
	Pids    *OCIPids          `json:"pids,omitempty"`
	Unified map[string]string `json:"unified,omitempty"`
}

type OCICPU struct {
	Quota  *int64  `json:"quota,omitempty"`
	Period *uint64 `json:"period,omitempty"`
}

type OCIMemory struct {
	Limit *int64 `json:"limit,omitempty"`
	Swap  *int64 `json:"swap,omitempty"`
}

type OCIPids struct {
	Limit int64 `json:"limit"`
}

// GVisorRuntime runs sandboxes via containerd + gVisor (runsc) with strict OCI isolation.
type GVisorRuntime struct {
	containerdSocket    string
	containerdNamespace string
	ctrBinary           string
	runscBinary         string
	runscPlatform       string
	runscRoot           string
	bundleBaseDir       string
	rootfsDir           string
	baseImage           string
	uid                 uint32
	gid                 uint32
	ioBlockDevice       string
	limits              ResourceLimits
	mirrorProxy         MirrorProxyConfig
	runner              CommandRunner
}

// NewGVisorRuntime creates a production gVisor (runsc) + containerd runtime driver.
func NewGVisorRuntime(cfg Config) *GVisorRuntime {
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = "/var/lib/sandboxd"
	}
	containerdSocket := cfg.ContainerdSocket
	if containerdSocket == "" {
		containerdSocket = defaultContainerdSocket
	}
	containerdNS := cfg.ContainerdNamespace
	if containerdNS == "" {
		containerdNS = defaultContainerdNamespace
	}
	ctrBin := cfg.CtrBinary
	if ctrBin == "" {
		ctrBin = defaultCtrBinary
	}
	runscBin := cfg.RunscBinary
	if runscBin == "" {
		runscBin = defaultRunscBinary
	}
	platform := cfg.RunscPlatform
	if platform == "" {
		platform = defaultRunscPlatform
	}
	baseImage := cfg.BaseImage
	if baseImage == "" {
		baseImage = defaultBaseImage
	}
	rootfsDir := cfg.RootfsDir
	if rootfsDir == "" {
		rootfsDir = filepath.Join(dataDir, "rootfs")
	}
	uid := cfg.UID
	if uid == 0 {
		uid = DefaultSandboxUID
	}
	gid := cfg.GID
	if gid == 0 {
		gid = DefaultSandboxGID
	}
	ioDev := cfg.IOBlockDevice
	if ioDev == "" {
		ioDev = defaultIOBlockDevice
	}
	mirror := cfg.MirrorProxy
	if mirror.SandboxSocket == "" {
		mirror.SandboxSocket = defaultMirrorSandboxSocket
	}
	runner := cfg.Runner
	if runner == nil {
		runner = osCommandRunner{}
	}
	return &GVisorRuntime{
		containerdSocket:    containerdSocket,
		containerdNamespace: containerdNS,
		ctrBinary:           ctrBin,
		runscBinary:         runscBin,
		runscPlatform:       platform,
		runscRoot:           filepath.Join(dataDir, "runsc-state"),
		bundleBaseDir:       filepath.Join(dataDir, "bundles"),
		rootfsDir:           rootfsDir,
		baseImage:           baseImage,
		uid:                 uid,
		gid:                 gid,
		ioBlockDevice:       ioDev,
		limits:              cfg.Limits.Normalize(),
		mirrorProxy:         mirror,
		runner:              runner,
	}
}

func (r *GVisorRuntime) Name() string { return DriverGVisor }

// BuildOCISpec constructs a hardened OCI Runtime Spec for gVisor (runsc) / containerd.
func (r *GVisorRuntime) BuildOCISpec(opts CreateOptions) (*OCISpec, error) {
	if strings.TrimSpace(opts.SandboxID) == "" {
		return nil, fmt.Errorf("%w: sandboxID is required", ErrInvalidOCISpec)
	}
	if strings.TrimSpace(opts.WorkspaceDir) == "" {
		return nil, fmt.Errorf("%w: workspaceDir is required", ErrInvalidOCISpec)
	}
	limits := opts.Limits
	if limits.MemoryBytes == 0 && limits.CPUCores == 0 && limits.PidsMax == 0 {
		limits = r.limits
	} else {
		limits = limits.Normalize()
	}

	period := uint64(limits.CPUPeriodUS)
	quota := int64(limits.CPUCores * float64(limits.CPUPeriodUS))
	if quota < 1000 {
		quota = 1000
	}
	memLimit := limits.MemoryBytes
	// OCI memory.swap represents memory + swap combined; setting swap == limit enforces 0 swap.
	memSwap := memLimit

	tmpfsSizeOpt := formatTmpfsSize(limits.TmpfsSizeBytes)
	tmpfsInodesOpt := fmt.Sprintf("nr_inodes=%d", limits.TmpfsMaxInodes)

	baseEnv := map[string]string{
		"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME":   "/workspace",
		"TMPDIR": "/tmp",
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
		"TERM":   "xterm-256color",
	}

	mounts := []OCIMount{
		{
			Destination: "/proc",
			Type:        "proc",
			Source:      "proc",
			Options:     []string{"nosuid", "noexec", "nodev"},
		},
		{
			Destination: "/dev",
			Type:        "tmpfs",
			Source:      "tmpfs",
			Options:     []string{"nosuid", "strictatime", "mode=755", "size=65536k"},
		},
		{
			Destination: "/dev/pts",
			Type:        "devpts",
			Source:      "devpts",
			Options:     []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"},
		},
		{
			Destination: "/sys",
			Type:        "sysfs",
			Source:      "sysfs",
			Options:     []string{"nosuid", "noexec", "nodev", "ro"},
		},
		{
			Destination: "/tmp",
			Type:        "tmpfs",
			Source:      "tmpfs",
			Options:     []string{"nosuid", "nodev", "mode=1777", tmpfsSizeOpt, tmpfsInodesOpt},
		},
		{
			Destination: "/workspace",
			Type:        "bind",
			Source:      opts.WorkspaceDir,
			Options:     []string{"rbind", "rw", "nosuid", "nodev"},
		},
	}

	// Optional read-only package mirror Unix socket proxy (strictly disabled by default).
	if r.mirrorProxy.Enabled && strings.TrimSpace(r.mirrorProxy.HostSocketPath) != "" {
		mounts = append(mounts, OCIMount{
			Destination: r.mirrorProxy.SandboxSocket,
			Type:        "bind",
			Source:      r.mirrorProxy.HostSocketPath,
			Options:     []string{"bind", "ro", "nosuid", "nodev", "noexec"},
		})
		baseEnv["SANDBOXD_MIRROR_PROXY_SOCKET"] = r.mirrorProxy.SandboxSocket
	}

	envList := SanitizeEnv(baseEnv, nil)
	sort.Strings(envList)

	spec := &OCISpec{
		OCIVersion: "1.0.2",
		Hostname:   "sandbox",
		Root: &OCIRoot{
			Path:     r.rootfsDir,
			Readonly: true,
		},
		Process: &OCIProcess{
			Terminal: false,
			User: OCIUser{
				UID:            r.uid,
				GID:            r.gid,
				AdditionalGids: []uint32{},
			},
			Args: []string{"/bin/sleep", "infinity"},
			Env:  envList,
			Cwd:  "/workspace",
			Capabilities: &OCICapabilities{
				Bounding:    []string{},
				Effective:   []string{},
				Inheritable: []string{},
				Permitted:   []string{},
				Ambient:     []string{},
			},
			Rlimits: []OCIRlimit{
				{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
				{Type: "RLIMIT_CORE", Hard: 0, Soft: 0},
			},
			NoNewPrivileges: true,
		},
		Mounts: mounts,
		Linux: &OCILinux{
			CgroupsPath: "/sandboxd/" + opts.SandboxID,
			Namespaces: []OCINamespace{
				{Type: "pid"},
				{Type: "ipc"},
				{Type: "uts"},
				{Type: "mount"},
				{Type: "network"},
				{Type: "cgroup"},
			},
			Resources: &OCIResources{
				CPU: &OCICPU{
					Quota:  &quota,
					Period: &period,
				},
				Memory: &OCIMemory{
					Limit: &memLimit,
					Swap:  &memSwap,
				},
				Pids: &OCIPids{
					Limit: limits.PidsMax,
				},
				Unified: map[string]string{
					"cpu.max":         fmt.Sprintf("%d %d", quota, period),
					"memory.max":      strconv.FormatInt(memLimit, 10),
					"memory.swap.max": "0",
					"pids.max":        strconv.FormatInt(limits.PidsMax, 10),
					"io.max": fmt.Sprintf("%s rbps=%d wbps=%d riops=%d wiops=%d",
						r.ioBlockDevice, limits.IOReadBPS, limits.IOWriteBPS, limits.IOReadIOPS, limits.IOWriteIOPS),
				},
			},
			MaskedPaths: []string{
				"/proc/acpi",
				"/proc/asound",
				"/proc/kcore",
				"/proc/keys",
				"/proc/latency_stats",
				"/proc/timer_list",
				"/proc/timer_stats",
				"/proc/sched_debug",
				"/proc/scsi",
				"/sys/firmware",
				"/sys/devices/virtual/powercap",
			},
			ReadonlyPaths: []string{
				"/proc/bus",
				"/proc/fs",
				"/proc/irq",
				"/proc/sys",
				"/proc/sysrq-trigger",
			},
		},
	}

	if err := ValidateOCISpec(spec, opts.WorkspaceDir, r.mirrorProxy.Enabled); err != nil {
		return nil, err
	}
	return spec, nil
}

// ValidateOCISpec enforces fail-closed verification of every security invariant before execution.
func ValidateOCISpec(spec *OCISpec, expectedWorkspaceDir string, allowMirrorMount bool) error {
	if spec == nil || spec.Root == nil || spec.Process == nil || spec.Linux == nil || spec.Linux.Resources == nil {
		return fmt.Errorf("%w: incomplete OCI spec", ErrInvalidOCISpec)
	}
	if !spec.Root.Readonly {
		return fmt.Errorf("%w: rootfs must be read-only", ErrInvalidOCISpec)
	}
	if spec.Process.User.UID == 0 || spec.Process.User.GID == 0 {
		return fmt.Errorf("%w: sandbox must run as non-root UID/GID", ErrInvalidOCISpec)
	}
	if !spec.Process.NoNewPrivileges {
		return fmt.Errorf("%w: noNewPrivileges must be true", ErrInvalidOCISpec)
	}
	caps := spec.Process.Capabilities
	if caps == nil ||
		len(caps.Bounding) != 0 ||
		len(caps.Effective) != 0 ||
		len(caps.Inheritable) != 0 ||
		len(caps.Permitted) != 0 ||
		len(caps.Ambient) != 0 {
		return fmt.Errorf("%w: all capabilities must be dropped", ErrInvalidOCISpec)
	}

	hasNetNS := false
	for _, ns := range spec.Linux.Namespaces {
		if ns.Type == "network" {
			hasNetNS = true
			break
		}
	}
	if !hasNetNS {
		return fmt.Errorf("%w: isolated network namespace is required", ErrInvalidOCISpec)
	}

	unified := spec.Linux.Resources.Unified
	for _, key := range []string{"cpu.max", "memory.max", "memory.swap.max", "pids.max", "io.max"} {
		if strings.TrimSpace(unified[key]) == "" {
			return fmt.Errorf("%w: missing cgroups v2 unified limit %q", ErrInvalidOCISpec, key)
		}
	}
	if unified["memory.swap.max"] != "0" {
		return fmt.Errorf("%w: memory.swap.max must be 0", ErrInvalidOCISpec)
	}
	if spec.Linux.Resources.Pids == nil || spec.Linux.Resources.Pids.Limit < MinPidsMax || spec.Linux.Resources.Pids.Limit > MaxPidsMax {
		return fmt.Errorf("%w: pids.max must be within %d..%d", ErrInvalidOCISpec, MinPidsMax, MaxPidsMax)
	}
	if len(spec.Linux.MaskedPaths) == 0 || len(spec.Linux.ReadonlyPaths) == 0 {
		return fmt.Errorf("%w: /proc and /sys paths must be masked and read-only", ErrInvalidOCISpec)
	}

	hasTmpfs := false
	hasWorkspace := false
	for _, m := range spec.Mounts {
		if m.Destination == "/tmp" && m.Type == "tmpfs" {
			hasSize := false
			hasInodes := false
			for _, o := range m.Options {
				if strings.HasPrefix(o, "size=") {
					hasSize = true
				}
				if strings.HasPrefix(o, "nr_inodes=") {
					hasInodes = true
				}
			}
			if !hasSize || !hasInodes {
				return fmt.Errorf("%w: /tmp tmpfs must cap both size and nr_inodes", ErrInvalidOCISpec)
			}
			hasTmpfs = true
		}
		if m.Type == "bind" {
			if m.Destination == "/workspace" {
				if expectedWorkspaceDir != "" && m.Source != expectedWorkspaceDir {
					return fmt.Errorf("%w: /workspace bind mount source mismatch", ErrInvalidOCISpec)
				}
				hasWorkspace = true
			} else if allowMirrorMount && strings.HasPrefix(m.Destination, "/run/sandboxd/") {
				continue
			} else {
				return fmt.Errorf("%w: unexpected bind mount %q -> %q", ErrInvalidOCISpec, m.Source, m.Destination)
			}
		}
	}
	if !hasTmpfs {
		return fmt.Errorf("%w: /tmp tmpfs mount is required", ErrInvalidOCISpec)
	}
	if !hasWorkspace {
		return fmt.Errorf("%w: /workspace bind mount is required", ErrInvalidOCISpec)
	}
	return nil
}

// RunscBaseArgs returns the mandatory gVisor runsc invocation flags enforcing --network=none.
func (r *GVisorRuntime) RunscBaseArgs() []string {
	return []string{
		"--network=none",
		"--platform=" + r.runscPlatform,
		"--root=" + r.runscRoot,
	}
}

// ContainerdRunArgs returns the ctr arguments to launch a sandbox with containerd + gVisor runsc.
func (r *GVisorRuntime) ContainerdRunArgs(sandboxID, configPath string) []string {
	return []string{
		"--address", r.containerdSocket,
		"--namespace", r.containerdNamespace,
		"run",
		"--detach",
		"--runtime", containerdRunscRuntime,
		"--config", configPath,
		r.baseImage,
		sandboxID,
	}
}

// CreateWarm pre-creates a clean unassigned bundle directory for fast claiming.
func (r *GVisorRuntime) CreateWarm(_ context.Context, opts CreateOptions) (Sandbox, error) {
	if opts.SandboxID == "" {
		return nil, fmt.Errorf("%w: sandboxID is required", ErrInvalidOCISpec)
	}
	bundleDir := filepath.Join(r.bundleBaseDir, opts.SandboxID)
	if err := os.MkdirAll(bundleDir, 0o750); err != nil {
		return nil, fmt.Errorf("create warm bundle dir: %w", err)
	}
	limits := opts.Limits
	if limits.MemoryBytes == 0 && limits.CPUCores == 0 && limits.PidsMax == 0 {
		limits = r.limits
	} else {
		limits = limits.Normalize()
	}
	return &gvisorSandbox{
		rt:        r,
		id:        opts.SandboxID,
		bundleDir: bundleDir,
		limits:    limits,
	}, nil
}

// CreateBound creates a sandbox immediately bound to the user's workspace directory.
func (r *GVisorRuntime) CreateBound(ctx context.Context, opts CreateOptions) (Sandbox, error) {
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

type gvisorSandbox struct {
	rt *GVisorRuntime
	id string

	mu              sync.Mutex
	userID          string
	workspaceDir    string
	bundleDir       string
	configPath      string
	limits          ResourceLimits
	started         bool
	usingContainerd bool
	destroyed       bool
	memBytes        atomic.Int64
}

func (s *gvisorSandbox) ID() string          { return s.id }
func (s *gvisorSandbox) RuntimeName() string { return DriverGVisor }
func (s *gvisorSandbox) MemoryBytes() int64  { return s.memBytes.Load() }

func (s *gvisorSandbox) BindWorkspace(_ context.Context, userID, workspaceDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyed {
		return ErrSandboxDestroyed
	}
	spec, err := s.rt.BuildOCISpec(CreateOptions{
		SandboxID:    s.id,
		UserID:       userID,
		WorkspaceDir: workspaceDir,
		Limits:       s.limits,
	})
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal OCI spec: %w", err)
	}
	cfgPath := filepath.Join(s.bundleDir, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		return fmt.Errorf("write OCI config.json: %w", err)
	}
	s.userID = userID
	s.workspaceDir = workspaceDir
	s.configPath = cfgPath
	return nil
}

func (s *gvisorSandbox) ensureStartedLocked(ctx context.Context) error {
	if s.started {
		return nil
	}
	if s.workspaceDir == "" || s.configPath == "" {
		return ErrSandboxNotBound
	}

	// Use containerd + io.containerd.runsc.v1 when containerd socket exists; otherwise invoke runsc directly.
	if _, err := os.Stat(s.rt.containerdSocket); err == nil {
		res := s.rt.runner.Run(ctx, CommandSpec{
			Name: s.rt.ctrBinary,
			Args: s.rt.ContainerdRunArgs(s.id, s.configPath),
		})
		if res.Err != nil {
			return fmt.Errorf("containerd start sandbox %s: %w", s.id, res.Err)
		}
		s.usingContainerd = true
		s.started = true
		return nil
	}

	createArgs := append(s.rt.RunscBaseArgs(), "create", "--bundle", s.bundleDir, s.id)
	if res := s.rt.runner.Run(ctx, CommandSpec{Name: s.rt.runscBinary, Args: createArgs}); res.Err != nil {
		return fmt.Errorf("runsc create %s: %w", s.id, res.Err)
	}
	startArgs := append(s.rt.RunscBaseArgs(), "start", s.id)
	if res := s.rt.runner.Run(ctx, CommandSpec{Name: s.rt.runscBinary, Args: startArgs}); res.Err != nil {
		return fmt.Errorf("runsc start %s: %w", s.id, res.Err)
	}
	s.usingContainerd = false
	s.started = true
	return nil
}

func (s *gvisorSandbox) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	_, normWorkdir, err := wsfs.NormalizeWorkspacePath(req.Workdir, true)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return nil, ErrSandboxDestroyed
	}
	if err := s.ensureStartedLocked(ctx); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	limits := s.limits
	useContainerd := s.usingContainerd
	s.mu.Unlock()

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = limits.DefaultTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cwd := "/workspace"
	if normWorkdir != "" {
		cwd = path.Join("/workspace", normWorkdir)
	}

	baseEnv := map[string]string{
		"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME":   "/workspace",
		"TMPDIR": "/tmp",
		"LANG":   "C.UTF-8",
		"LC_ALL": "C.UTF-8",
	}
	if s.rt.mirrorProxy.Enabled && strings.TrimSpace(s.rt.mirrorProxy.HostSocketPath) != "" {
		baseEnv["SANDBOXD_MIRROR_PROXY_SOCKET"] = s.rt.mirrorProxy.SandboxSocket
	}
	envList := SanitizeEnv(baseEnv, req.Env)
	sort.Strings(envList)

	stdoutBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStdout)
	stderrBuf := NewLimitedCaptureWriter(limits.MaxOutputBytes, req.OnStderr)

	var spec CommandSpec
	if useContainerd {
		args := []string{
			"--address", s.rt.containerdSocket,
			"--namespace", s.rt.containerdNamespace,
			"tasks", "exec",
			"--exec-id", fmt.Sprintf("exec-%d", time.Now().UnixNano()),
			"--cwd", cwd,
			"--user", fmt.Sprintf("%d:%d", s.rt.uid, s.rt.gid),
		}
		for _, kv := range envList {
			args = append(args, "--env", kv)
		}
		args = append(args, s.id, "/bin/sh", "-c", req.Command)
		spec = CommandSpec{
			Name:   s.rt.ctrBinary,
			Args:   args,
			Stdout: stdoutBuf,
			Stderr: stderrBuf,
		}
	} else {
		args := append(s.rt.RunscBaseArgs(),
			"exec",
			"--cwd", cwd,
			"--user", fmt.Sprintf("%d:%d", s.rt.uid, s.rt.gid),
		)
		for _, kv := range envList {
			args = append(args, "--env", kv)
		}
		args = append(args, s.id, "/bin/sh", "-c", req.Command)
		spec = CommandSpec{
			Name:   s.rt.runscBinary,
			Args:   args,
			Stdout: stdoutBuf,
			Stderr: stderrBuf,
		}
	}

	start := time.Now()
	cmdRes := s.rt.runner.Run(execCtx, spec)
	durationMS := time.Since(start).Milliseconds()

	timedOut := errors.Is(execCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	if timedOut || ctx.Err() != nil {
		killCtx, killCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.Kill(killCtx)
		killCancel()
	} else if cmdRes.Err != nil {
		var exitErr *exec.ExitError
		if !errors.As(cmdRes.Err, &exitErr) {
			return nil, fmt.Errorf("exec gvisor sandbox %s: %w", s.id, cmdRes.Err)
		}
	}

	stdoutStr, stdoutTrunc := stdoutBuf.Result()
	stderrStr, stderrTrunc := stderrBuf.Result()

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

func (s *gvisorSandbox) Kill(ctx context.Context) error {
	s.mu.Lock()
	started := s.started
	useContainerd := s.usingContainerd
	s.mu.Unlock()
	if !started {
		return nil
	}
	if useContainerd {
		_ = s.rt.runner.Run(ctx, CommandSpec{
			Name: s.rt.ctrBinary,
			Args: []string{
				"--address", s.rt.containerdSocket,
				"--namespace", s.rt.containerdNamespace,
				"tasks", "kill", "--all", "--signal", "SIGKILL", s.id,
			},
		})
		return nil
	}
	args := append(s.rt.RunscBaseArgs(), "kill", "--all", s.id, "SIGKILL")
	_ = s.rt.runner.Run(ctx, CommandSpec{Name: s.rt.runscBinary, Args: args})
	return nil
}

func (s *gvisorSandbox) Destroy(ctx context.Context) error {
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return nil
	}
	s.destroyed = true
	started := s.started
	useContainerd := s.usingContainerd
	bundleDir := s.bundleDir
	s.mu.Unlock()

	if started {
		_ = s.Kill(ctx)
		if useContainerd {
			_ = s.rt.runner.Run(ctx, CommandSpec{
				Name: s.rt.ctrBinary,
				Args: []string{
					"--address", s.rt.containerdSocket,
					"--namespace", s.rt.containerdNamespace,
					"tasks", "delete", "--force", s.id,
				},
			})
			_ = s.rt.runner.Run(ctx, CommandSpec{
				Name: s.rt.ctrBinary,
				Args: []string{
					"--address", s.rt.containerdSocket,
					"--namespace", s.rt.containerdNamespace,
					"containers", "delete", s.id,
				},
			})
		} else {
			args := append(s.rt.RunscBaseArgs(), "delete", "--force", s.id)
			_ = s.rt.runner.Run(ctx, CommandSpec{Name: s.rt.runscBinary, Args: args})
		}
	}
	s.memBytes.Store(0)
	if bundleDir != "" {
		_ = os.RemoveAll(bundleDir)
	}
	return nil
}

func formatTmpfsSize(sizeBytes int64) string {
	const mib = 1 << 20
	if sizeBytes >= mib && sizeBytes%mib == 0 {
		return fmt.Sprintf("size=%dm", sizeBytes/mib)
	}
	return fmt.Sprintf("size=%d", sizeBytes)
}
