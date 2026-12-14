package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
	"github.com/lieyanc/FireCortex/sandboxd/internal/server"
)

func main() {
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(sigCtx, os.Args[1:]); err != nil {
		log.Printf("sandboxd fatal: %v", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	fsFlags := flag.NewFlagSet("sandboxd", flag.ContinueOnError)

	var (
		listenAddr       = fsFlags.String("listen", "unix:///run/sandboxd/sandboxd.sock", "Listen address (unix:///path/to/sandboxd.sock or host:port / http:// / https://)")
		tlsCert          = fsFlags.String("tls-cert", "", "Path to TLS server certificate PEM")
		tlsKey           = fsFlags.String("tls-key", "", "Path to TLS server private key PEM")
		tlsClientCA      = fsFlags.String("tls-client-ca", "", "Path to client CA PEM for mTLS verification")
		authToken        = fsFlags.String("auth-token", "", "Optional Bearer auth token (or SANDBOXD_AUTH_TOKEN env)")
		dataDir          = fsFlags.String("data-dir", "/var/lib/sandboxd", "Root data directory for persistent user workspaces and runtime state")
		runtimeDriver    = fsFlags.String("runtime", runtime.DriverGVisor, "Sandbox runtime driver: gvisor, nsjail, dev-local")
		warmPool         = fsFlags.Int("warm-pool", 5, "Number of pre-warmed unassigned sandboxes to keep ready")
		maxSandboxes     = fsFlags.Int("max-sandboxes", 60, "Maximum concurrent bound sandboxes (active + idle)")
		maxQueue         = fsFlags.Int("max-queue", 100, "Maximum bounded wait queue depth")
		idleTTL          = fsFlags.Duration("idle-ttl", 3*time.Minute, "Idle sandbox TTL before reclamation")
		maxBytesPerUser  = fsFlags.Int64("max-bytes-per-user", wsfs.DefaultMaxBytesPerUser, "Per-user workspace hard byte quota")
		maxInodesPerUser = fsFlags.Int64("max-inodes-per-user", wsfs.DefaultMaxInodesPerUser, "Per-user workspace hard inode quota")
		defaultTimeout   = fsFlags.Duration("default-timeout", runtime.DefaultTimeout, "Default hard command execution timeout")

		queueTimeout     = fsFlags.Duration("queue-timeout", 30*time.Second, "Maximum time a request waits in the sandbox queue")
		containerdSocket = fsFlags.String("containerd-socket", "/run/containerd/containerd.sock", "containerd Unix socket path for gVisor driver")
		runscBinary      = fsFlags.String("runsc-binary", "runsc", "Path to gVisor runsc binary")
		nsjailBinary     = fsFlags.String("nsjail-binary", "nsjail", "Path to nsjail binary")
		sandboxImage     = fsFlags.String("sandbox-image", "firecortex/sandbox-base:latest", "Read-only sandbox base OCI image")
		sandboxCPU       = fsFlags.Float64("sandbox-cpu", runtime.DefaultCPUCores, "Per-sandbox CPU core limit (cgroups v2 cpu.max)")
		sandboxMemoryMB  = fsFlags.Int64("sandbox-memory-mb", runtime.DefaultMemoryBytes/(1<<20), "Per-sandbox memory limit in MiB (swap always 0)")
		sandboxPids      = fsFlags.Int64("sandbox-pids", runtime.DefaultPidsMax, "Per-sandbox max PIDs (clamped to 64..128)")
		mirrorProxySock  = fsFlags.String("mirror-proxy-socket", "", "Optional host Unix socket for read-only package mirror proxy (disabled when empty)")
		auditLogPath     = fsFlags.String("audit-log", "", "Optional file path for JSON audit logs (defaults to stdout)")
	)

	if err := fsFlags.Parse(args); err != nil {
		return err
	}

	token := *authToken
	if token == "" {
		token = os.Getenv("SANDBOXD_AUTH_TOKEN")
	}

	var auditLogger *audit.Logger
	if *auditLogPath != "" {
		var err error
		auditLogger, err = audit.NewFileLogger(*auditLogPath)
		if err != nil {
			return fmt.Errorf("open audit log: %w", err)
		}
		defer auditLogger.Close()
	} else {
		auditLogger = audit.NewLogger(os.Stdout)
	}

	quotaMgr := wsfs.NewQuotaManager(*maxBytesPerUser, *maxInodesPerUser, nil)
	fsSvc, err := wsfs.NewService(*dataDir, quotaMgr, auditLogger)
	if err != nil {
		return fmt.Errorf("init workspace fs service: %w", err)
	}
	defer fsSvc.Close()

	limits := runtime.DefaultResourceLimits()
	limits.CPUCores = *sandboxCPU
	limits.MemoryBytes = *sandboxMemoryMB << 20
	limits.PidsMax = *sandboxPids
	limits.DefaultTimeout = *defaultTimeout
	limits = limits.Normalize()

	rt, err := runtime.New(runtime.Config{
		Driver:           *runtimeDriver,
		DataDir:          *dataDir,
		Limits:           limits,
		ContainerdSocket: *containerdSocket,
		RunscBinary:      *runscBinary,
		NSJailBinary:     *nsjailBinary,
		BaseImage:        *sandboxImage,
		MirrorProxy: runtime.MirrorProxyConfig{
			Enabled:        *mirrorProxySock != "",
			HostSocketPath: *mirrorProxySock,
		},
	})
	if err != nil {
		return fmt.Errorf("init runtime driver: %w", err)
	}

	sched := scheduler.New(scheduler.Config{
		DataDir:        *dataDir,
		WarmPoolTarget: *warmPool,
		MaxSandboxes:   *maxSandboxes,
		MaxQueueDepth:  *maxQueue,
		IdleTTL:        *idleTTL,
		QueueTimeout:   *queueTimeout,
		DefaultTimeout: *defaultTimeout,
		Limits:         limits,
	}, rt, fsSvc, auditLogger)

	apiServer := server.New(fsSvc, sched, auditLogger, token)

	ln, err := server.Listen(server.ListenConfig{
		Address:     *listenAddr,
		TLSCertFile: *tlsCert,
		TLSKeyFile:  *tlsKey,
		TLSClientCA: *tlsClientCA,
	})
	if err != nil {
		_ = sched.Shutdown(context.Background())
		return fmt.Errorf("listen %q: %w", *listenAddr, err)
	}
	defer ln.Close()

	httpServer := &http.Server{
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("sandboxd listening on %s (runtime=%s, warmPool=%d, maxSandboxes=%d, quotaBackend=%s)",
			*listenAddr, rt.Name(), *warmPool, *maxSandboxes, quotaMgr.BackendName())
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
		log.Printf("sandboxd shutting down gracefully...")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("http server shutdown warning: %v", err)
	}
	if err := sched.Shutdown(shutdownCtx); err != nil {
		log.Printf("scheduler shutdown warning: %v", err)
	}
	return serveErr
}
