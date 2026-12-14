package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
)

type recordingRunner struct {
	mu      sync.Mutex
	calls   []CommandSpec
	handler func(ctx context.Context, spec CommandSpec) CommandResult
}

func (r *recordingRunner) Run(ctx context.Context, spec CommandSpec) CommandResult {
	r.mu.Lock()
	r.calls = append(r.calls, spec)
	h := r.handler
	r.mu.Unlock()
	if h != nil {
		return h(ctx, spec)
	}
	return CommandResult{ExitCode: 0}
}

func TestGVisorOCISpecHardening(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspaces", "user-1")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}

	rt := NewGVisorRuntime(Config{
		Driver:  DriverGVisor,
		DataDir: dataDir,
		Limits: ResourceLimits{
			CPUCores:       1.5,
			MemoryBytes:    1 << 30,
			PidsMax:        96,
			TmpfsSizeBytes: 256 << 20,
			TmpfsMaxInodes: 4096,
		},
	})

	spec, err := rt.BuildOCISpec(CreateOptions{
		SandboxID:    "sbx-test-1",
		UserID:       "user-1",
		WorkspaceDir: wsDir,
	})
	if err != nil {
		t.Fatalf("BuildOCISpec: %v", err)
	}

	// 1. Read-only rootfs.
	if !spec.Root.Readonly {
		t.Fatalf("expected root.readonly=true")
	}
	// 2. Non-root fixed UID/GID + noNewPrivileges + cap-drop=ALL.
	if spec.Process.User.UID != DefaultSandboxUID || spec.Process.User.GID != DefaultSandboxGID {
		t.Fatalf("unexpected uid/gid: %+v", spec.Process.User)
	}
	if !spec.Process.NoNewPrivileges {
		t.Fatalf("expected noNewPrivileges=true")
	}
	caps := spec.Process.Capabilities
	if len(caps.Bounding)+len(caps.Effective)+len(caps.Inheritable)+len(caps.Permitted)+len(caps.Ambient) != 0 {
		t.Fatalf("expected all capabilities dropped, got %+v", caps)
	}
	// 3. --network=none and isolated network namespace.
	if !slices.Contains(rt.RunscBaseArgs(), "--network=none") {
		t.Fatalf("expected --network=none in runsc args: %v", rt.RunscBaseArgs())
	}
	ctrArgs := rt.ContainerdRunArgs("sbx-test-1", "/tmp/config.json")
	if !slices.Contains(ctrArgs, containerdRunscRuntime) {
		t.Fatalf("expected io.containerd.runsc.v1 in ctr args: %v", ctrArgs)
	}
	hasNetNS := false
	for _, ns := range spec.Linux.Namespaces {
		if ns.Type == "network" {
			hasNetNS = true
		}
	}
	if !hasNetNS {
		t.Fatalf("expected network namespace in OCI spec")
	}
	// 4. cgroups v2 4D limits.
	u := spec.Linux.Resources.Unified
	if u["cpu.max"] != "150000 100000" {
		t.Fatalf("unexpected cpu.max: %q", u["cpu.max"])
	}
	if u["memory.max"] != "1073741824" {
		t.Fatalf("unexpected memory.max: %q", u["memory.max"])
	}
	if u["memory.swap.max"] != "0" {
		t.Fatalf("unexpected memory.swap.max: %q", u["memory.swap.max"])
	}
	if u["pids.max"] != "96" {
		t.Fatalf("unexpected pids.max: %q", u["pids.max"])
	}
	if !strings.Contains(u["io.max"], "rbps=") || !strings.Contains(u["io.max"], "wbps=") {
		t.Fatalf("unexpected io.max: %q", u["io.max"])
	}
	// 5. Masked /proc & /sys.
	if !slices.Contains(spec.Linux.MaskedPaths, "/proc/kcore") || !slices.Contains(spec.Linux.MaskedPaths, "/sys/firmware") {
		t.Fatalf("expected /proc/kcore and /sys/firmware masked: %v", spec.Linux.MaskedPaths)
	}
	// 6. tmpfs /tmp capped by size (256m) and nr_inodes (4096), ONLY /workspace bind-mounted.
	var bindMounts []OCIMount
	foundTmp := false
	for _, m := range spec.Mounts {
		if m.Destination == "/tmp" && m.Type == "tmpfs" {
			foundTmp = true
			if !slices.Contains(m.Options, "size=256m") || !slices.Contains(m.Options, "nr_inodes=4096") {
				t.Fatalf("expected /tmp size=256m and nr_inodes=4096, got %v", m.Options)
			}
		}
		if m.Type == "bind" {
			bindMounts = append(bindMounts, m)
		}
	}
	if !foundTmp {
		t.Fatalf("missing /tmp tmpfs mount")
	}
	if len(bindMounts) != 1 || bindMounts[0].Destination != "/workspace" || bindMounts[0].Source != wsDir {
		t.Fatalf("expected ONLY /workspace bind mount, got %+v", bindMounts)
	}
	for _, env := range spec.Process.Env {
		if strings.HasPrefix(env, "SANDBOXD_MIRROR_PROXY_SOCKET=") {
			t.Fatalf("mirror proxy env should be absent when disabled")
		}
	}

	// 7. Optional mirror proxy enabled explicitly.
	rtMirror := NewGVisorRuntime(Config{
		Driver:  DriverGVisor,
		DataDir: dataDir,
		MirrorProxy: MirrorProxyConfig{
			Enabled:        true,
			HostSocketPath: "/run/sandboxd/host-mirror.sock",
		},
	})
	specMirror, err := rtMirror.BuildOCISpec(CreateOptions{
		SandboxID:    "sbx-mirror",
		UserID:       "user-1",
		WorkspaceDir: wsDir,
	})
	if err != nil {
		t.Fatalf("BuildOCISpec with mirror proxy: %v", err)
	}
	hasMirrorMount := false
	for _, m := range specMirror.Mounts {
		if m.Destination == defaultMirrorSandboxSocket && m.Source == "/run/sandboxd/host-mirror.sock" {
			hasMirrorMount = true
		}
	}
	if !hasMirrorMount {
		t.Fatalf("expected mirror socket bind mount when explicitly enabled")
	}

	// 8. Fail-closed validation checks.
	badSpec := *spec
	badRoot := *spec.Root
	badRoot.Readonly = false
	badSpec.Root = &badRoot
	if err := ValidateOCISpec(&badSpec, wsDir, false); !errors.Is(err, ErrInvalidOCISpec) {
		t.Fatalf("expected writable rootfs rejected, got %v", err)
	}

	badSpec2 := *spec
	badProc := *spec.Process
	badProc.User.UID = 0
	badSpec2.Process = &badProc
	if err := ValidateOCISpec(&badSpec2, wsDir, false); !errors.Is(err, ErrInvalidOCISpec) {
		t.Fatalf("expected UID 0 rejected, got %v", err)
	}
}

func TestGVisorLifecycleWithMockRunner(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspaces", "u1")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}

	runner := &recordingRunner{
		handler: func(_ context.Context, spec CommandSpec) CommandResult {
			if slices.Contains(spec.Args, "exec") {
				if spec.Stdout != nil {
					_, _ = spec.Stdout.Write([]byte("from-gvisor\n"))
				}
				return CommandResult{ExitCode: 0}
			}
			return CommandResult{ExitCode: 0}
		},
	}

	rt := NewGVisorRuntime(Config{
		Driver:           DriverGVisor,
		DataDir:          dataDir,
		ContainerdSocket: filepath.Join(dataDir, "nonexistent-containerd.sock"),
		Runner:           runner,
	})

	ctx := context.Background()
	sbx, err := rt.CreateWarm(ctx, CreateOptions{SandboxID: "sbx-gv-1"})
	if err != nil {
		t.Fatalf("CreateWarm: %v", err)
	}
	if err := sbx.BindWorkspace(ctx, "u1", wsDir); err != nil {
		t.Fatalf("BindWorkspace: %v", err)
	}
	// Verify config.json was written in bundle dir.
	if _, err := os.Stat(filepath.Join(dataDir, "bundles", "sbx-gv-1", "config.json")); err != nil {
		t.Fatalf("expected config.json written: %v", err)
	}

	res, err := sbx.Exec(ctx, ExecRequest{Command: "echo hi"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 || res.Stdout != "from-gvisor\n" {
		t.Fatalf("unexpected exec result: %+v", res)
	}
	if err := sbx.Destroy(ctx); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	// Ensure runsc was invoked with --network=none.
	if len(runner.calls) < 4 {
		t.Fatalf("expected create/start/exec/kill/delete calls, got %d", len(runner.calls))
	}
	for _, c := range runner.calls {
		if !slices.Contains(c.Args, "--network=none") {
			t.Fatalf("expected --network=none on every runsc call, got %v", c.Args)
		}
	}
}

func TestGVisorAndNSJailFailClosedAndWorkdirDefense(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspaces", "u1")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	ctx := context.Background()

	// 1. gVisor: fail-closed on non-ExitError spawn failure, persist backend choice, workdir escape defense, mirror proxy env.
	sockPath := filepath.Join(dataDir, "fake-containerd.sock")
	if err := os.WriteFile(sockPath, nil, 0o600); err != nil {
		t.Fatalf("write fake sock: %v", err)
	}
	gvRunner := &recordingRunner{
		handler: func(_ context.Context, spec CommandSpec) CommandResult {
			if slices.Contains(spec.Args, "exec") {
				return CommandResult{ExitCode: -1, Err: exec.ErrNotFound}
			}
			return CommandResult{ExitCode: 0}
		},
	}
	gvRT := NewGVisorRuntime(Config{
		Driver:           DriverGVisor,
		DataDir:          dataDir,
		ContainerdSocket: sockPath,
		MirrorProxy: MirrorProxyConfig{
			Enabled:        true,
			HostSocketPath: "/run/sandboxd/mirror-host.sock",
		},
		Runner: gvRunner,
	})
	gvSbx, err := gvRT.CreateBound(ctx, CreateOptions{SandboxID: "sbx-fc-1", UserID: "u1", WorkspaceDir: wsDir})
	if err != nil {
		t.Fatalf("CreateBound gvisor: %v", err)
	}
	// Reject traversal workdir directly at runtime layer.
	if _, err := gvSbx.Exec(ctx, ExecRequest{Command: "pwd", Workdir: "../../etc"}); !errors.Is(err, wsfs.ErrSymlinkEscape) {
		t.Fatalf("expected ErrSymlinkEscape for gVisor ../ workdir, got %v", err)
	}
	// Fail closed when exec binary fails to spawn (not *exec.ExitError).
	if _, err := gvSbx.Exec(ctx, ExecRequest{Command: "echo hi"}); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("expected exec.ErrNotFound propagated fail-closed, got %v", err)
	}
	// Remove socket file AFTER start: Destroy must still use ctr (persisted usingContainerd=true).
	_ = os.Remove(sockPath)
	_ = gvSbx.Destroy(ctx)

	var sawMirrorEnv bool
	for _, c := range gvRunner.calls {
		if c.Name != defaultCtrBinary {
			t.Fatalf("expected all lifecycle calls to stay on ctr after socket removal, got %s %v", c.Name, c.Args)
		}
		if slices.Contains(c.Args, "SANDBOXD_MIRROR_PROXY_SOCKET="+defaultMirrorSandboxSocket) {
			sawMirrorEnv = true
		}
	}
	if !sawMirrorEnv {
		t.Fatalf("expected SANDBOXD_MIRROR_PROXY_SOCKET passed to gVisor exec env")
	}

	// 2. nsjail: fail-closed on spawn failure & reject ../ workdir.
	nsRunner := &recordingRunner{
		handler: func(_ context.Context, _ CommandSpec) CommandResult {
			return CommandResult{ExitCode: -1, Err: exec.ErrNotFound}
		},
	}
	nsRT := NewNSJailRuntime(Config{
		Driver:  DriverNSJail,
		DataDir: dataDir,
		Runner:  nsRunner,
	})
	nsSbx, err := nsRT.CreateBound(ctx, CreateOptions{SandboxID: "sbx-ns-1", UserID: "u1", WorkspaceDir: wsDir})
	if err != nil {
		t.Fatalf("CreateBound nsjail: %v", err)
	}
	if _, err := nsSbx.Exec(ctx, ExecRequest{Command: "pwd", Workdir: "../escape"}); !errors.Is(err, wsfs.ErrSymlinkEscape) {
		t.Fatalf("expected ErrSymlinkEscape for nsjail ../ workdir, got %v", err)
	}
	if _, err := nsSbx.Exec(ctx, ExecRequest{Command: "echo hi"}); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("expected exec.ErrNotFound propagated fail-closed from nsjail, got %v", err)
	}
}

func TestNSJailSeccompAndCgroupsV2Args(t *testing.T) {
	rt := NewNSJailRuntime(Config{
		Driver:  DriverNSJail,
		DataDir: t.TempDir(),
		Limits: ResourceLimits{
			CPUCores:       2.0,
			MemoryBytes:    512 << 20,
			PidsMax:        64,
			TmpfsSizeBytes: 256 << 20,
			TmpfsMaxInodes: 4096,
		},
	})

	policy := rt.BuildSeccompPolicy()
	for _, banned := range []string{"io_uring_setup", "io_uring_enter", "io_uring_register", "bpf", "userfaultfd", "ptrace"} {
		if !strings.Contains(policy, banned) {
			t.Fatalf("expected seccomp policy to block %q, policy:\n%s", banned, policy)
		}
	}

	args := rt.BuildArgs("/data/workspaces/u1", rt.limits, ExecRequest{
		Command: "python3 main.py",
		Workdir: "sub",
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--use_cgroupv2",
		"--cgroup_mem_swap_max 0",
		"--cgroup_pids_max 64",
		"--iface_no_lo",
		"-B /data/workspaces/u1:/workspace",
		"size=256m,nr_inodes=4096",
		"--cwd /workspace/sub",
		"--seccomp_string",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in nsjail args: %s", want, joined)
		}
	}
}

func TestDevLocalExecutionScrubbedEnvTimeoutCancelAndTruncation(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspaces", "u-dev")
	subDir := filepath.Join(wsDir, "sub")
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}

	// Set a secret host env var that MUST NOT leak into dev-local sandbox.
	t.Setenv("FIRECORTEX_HOST_SECRET_KEY", "SUPER_SECRET_VALUE")

	rt, err := NewDevLocalRuntime(Config{
		Driver:  DriverDevLocal,
		DataDir: dataDir,
		Limits: ResourceLimits{
			MaxOutputBytes: 64,
			DefaultTimeout: 5 * time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewDevLocalRuntime: %v", err)
	}

	ctx := context.Background()
	sbx, err := rt.CreateBound(ctx, CreateOptions{
		SandboxID:    "sbx-dev-1",
		UserID:       "u-dev",
		WorkspaceDir: wsDir,
	})
	if err != nil {
		t.Fatalf("CreateBound: %v", err)
	}
	defer func() { _ = sbx.Destroy(context.Background()) }()

	// 1. Scrubbed env + safe user env + blocked LD_PRELOAD + relative workdir.
	res, err := sbx.Exec(ctx, ExecRequest{
		Command: `printf "secret=%s;safe=%s;ld=%s;pwd=%s" "$FIRECORTEX_HOST_SECRET_KEY" "$SAFE_VAR" "$LD_PRELOAD" "$(basename "$(pwd)")"`,
		Workdir: "sub",
		Env: map[string]string{
			"SAFE_VAR":   "hello",
			"LD_PRELOAD": "/evil.so",
		},
	})
	if err != nil {
		t.Fatalf("Exec env test: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d stderr=%q", res.ExitCode, res.Stderr)
	}
	if res.Stdout != "secret=;safe=hello;ld=;pwd=sub" {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}

	// 2. Workdir traversal & escaping symlink rejected via os.OpenRoot.
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(wsDir, "escape-wd")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := sbx.Exec(ctx, ExecRequest{Command: "pwd", Workdir: "../"}); !errors.Is(err, wsfs.ErrSymlinkEscape) {
		t.Fatalf("expected ErrSymlinkEscape for ../ workdir, got %v", err)
	}
	if _, err := sbx.Exec(ctx, ExecRequest{Command: "pwd", Workdir: "escape-wd"}); !errors.Is(err, wsfs.ErrSymlinkEscape) {
		t.Fatalf("expected ErrSymlinkEscape for symlink workdir, got %v", err)
	}

	// 3. Output truncation + streaming callbacks.
	var streamedOut, streamedErr strings.Builder
	resTrunc, err := sbx.Exec(ctx, ExecRequest{
		Command:  `head -c 200 /dev/zero | tr '\0' 'A'; head -c 200 /dev/zero | tr '\0' 'B' >&2`,
		OnStdout: func(b []byte) { streamedOut.Write(b) },
		OnStderr: func(b []byte) { streamedErr.Write(b) },
	})
	if err != nil {
		t.Fatalf("Exec truncation: %v", err)
	}
	if !resTrunc.StdoutTruncated || len(resTrunc.Stdout) != 64 || streamedOut.Len() != 64 {
		t.Fatalf("expected stdout truncated at 64B, got trunc=%v len=%d streamed=%d",
			resTrunc.StdoutTruncated, len(resTrunc.Stdout), streamedOut.Len())
	}
	if !resTrunc.StderrTruncated || len(resTrunc.Stderr) != 64 || streamedErr.Len() != 64 {
		t.Fatalf("expected stderr truncated at 64B, got trunc=%v len=%d streamed=%d",
			resTrunc.StderrTruncated, len(resTrunc.Stderr), streamedErr.Len())
	}

	// 4. Hard timeout kills entire process group (including background child).
	start := time.Now()
	resTO, err := sbx.Exec(ctx, ExecRequest{
		Command: "sleep 30 & wait",
		Timeout: 200 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Exec timeout: %v", err)
	}
	if !resTO.TimedOut || resTO.ExitCode != 137 {
		t.Fatalf("expected TimedOut=true ExitCode=137, got %+v", resTO)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long (orphan child leaked?): %v", elapsed)
	}

	// 5. Context cancellation kills running command promptly.
	cancelCtx, cancel := context.WithCancel(ctx)
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start = time.Now()
	resCancel, err := sbx.Exec(cancelCtx, ExecRequest{
		Command: "sleep 30",
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec cancel: %v", err)
	}
	if resCancel.TimedOut || resCancel.ExitCode != 137 {
		t.Fatalf("expected canceled ExitCode=137 TimedOut=false, got %+v", resCancel)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("cancel took too long: %v", time.Since(start))
	}
}
