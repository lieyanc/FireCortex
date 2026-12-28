package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/infra/updater"
	"github.com/lieyanc/FireCortex/backend/internal/shared/security"
	"go.uber.org/zap"
)

// restartGrace bounds how long the updater waits for Run to finish draining
// beyond the configured HTTP shutdown timeout before it re-execs anyway.
const restartGrace = time.Minute

var (
	startupHealthTimeout     = 3 * time.Second
	startupHealthPollDelay   = 25 * time.Millisecond
	startupConfirmDelay      = 3 * time.Second
	tryRollbackFailedStartup = updater.TryRollbackFailedStartup
	runServerInstance        = runServerOnce
	confirmStartupHealthy    = func(u *updater.Updater) { u.ConfirmHealthy() }
)

// EnvironmentError marks a startup failure caused by host environment
// conditions (such as an already-bound listen address) rather than a defective
// binary. Automatic OTA rollback skips these errors.
type EnvironmentError struct {
	err error
}

func (e EnvironmentError) Error() string { return e.err.Error() }
func (e EnvironmentError) Unwrap() error { return e.err }

func isEnvironmentStartupError(err error) bool {
	if err == nil {
		return false
	}
	var envErr EnvironmentError
	if errors.As(err, &envErr) {
		return true
	}
	return errors.Is(err, syscall.EADDRINUSE) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EADDRNOTAVAIL)
}

// RunServer boots FireCortex in standard server mode and automatically rolls
// back to the previous binary (.bak) if a freshly applied OTA update fails
// startup or fails its startup health probe. Host environment errors (such as
// port-in-use) do not trigger rollback.
func RunServer(opts Options) error {
	err := runServerInstance(opts)
	if err == nil {
		return nil
	}
	if isEnvironmentStartupError(err) {
		return err
	}
	if attempted, rollbackErr := tryRollbackFailedStartup(); attempted {
		return fmt.Errorf("startup failed after update (%w); rollback failed: %v", err, rollbackErr)
	} else if rollbackErr != nil {
		fmt.Fprintf(os.Stderr, "warning: inspect update rollback state: %v\n", rollbackErr)
	}
	return err
}

func runServerOnce(opts Options) error {
	var (
		instance *App
		err      error
	)
	if opts == (Options{}) {
		instance, err = NewApp()
	} else {
		instance, err = NewAppWithOptions(opts)
	}
	if err != nil {
		return err
	}
	defer instance.Close()
	return instance.Run()
}

// restartCoordinator hands control from the updater to App.Run for a graceful
// stop, then back to the updater, which replaces the process with exec.
type restartCoordinator struct {
	requested chan struct{}
	ready     chan struct{}
	once      sync.Once
	timeout   time.Duration
	logger    *zap.Logger
}

func newRestartCoordinator(drainTimeout time.Duration, logger *zap.Logger) *restartCoordinator {
	return &restartCoordinator{
		requested: make(chan struct{}),
		ready:     make(chan struct{}),
		timeout:   drainTimeout + restartGrace,
		logger:    logger,
	}
}

// beforeExec asks App.Run to drain and release resources, and blocks until it has.
func (r *restartCoordinator) beforeExec(tag string) error {
	r.logger.Info("self_update_stopping_server", zap.String("tag", tag))
	r.once.Do(func() { close(r.requested) })
	select {
	case <-r.ready:
	case <-time.After(r.timeout):
		r.logger.Warn("self_update_stop_timeout", zap.Duration("timeout", r.timeout))
	}
	return nil
}

// onExecFailure exits so a service manager can restart the process: the
// server has already stopped serving, and the previous binary was restored.
func (r *restartCoordinator) onExecFailure(err error) {
	r.logger.Error("self_update_exec_failed", zap.Error(err))
	_ = r.logger.Sync()
	os.Exit(1)
}

func newSelfUpdater(runtimeCfg *config.Runtime, logger *zap.Logger, restart *restartCoordinator, isBusy func() bool) *updater.Updater {
	initial := runtimeCfg.Snapshot()
	return updater.New(func() updater.Config {
		cfg := runtimeCfg.Snapshot()
		return updater.Config{
			Enabled:       cfg.UpdateEnabled,
			Channel:       cfg.UpdateChannel,
			CheckInterval: cfg.UpdateCheckIntervalSeconds,
			Source:        cfg.UpdateSource,
			ProxyBaseURL:  cfg.UpdateProxyBaseURL,
			Repo:          cfg.UpdateRepo,
			DownloadDir:   cfg.UpdateDownloadDir,
		}
	}, updateHTTPClient(initial, logger), logger.Named("updater"), updater.RestartHooks{
		BeforeExec:    restart.beforeExec,
		OnExecFailure: restart.onExecFailure,
		IsBusy:        isBusy,
	})
}

// updateHTTPClient follows the configured SSRF policy; the operator-configured
// proxy mirror is trusted like other explicitly configured integrations.
func updateHTTPClient(cfg config.Config, logger *zap.Logger) *http.Client {
	policy := cfg.TrustedOutboundPolicy()
	if proxyURL := strings.TrimSpace(cfg.UpdateProxyBaseURL); proxyURL != "" {
		trusted, err := policy.WithTrustedHTTPURLs(proxyURL)
		if err != nil {
			logger.Warn("self_update_proxy_url_invalid", zap.String("proxy_base_url", proxyURL), zap.Error(err))
		} else {
			policy = trusted
		}
	}
	return security.NewOutboundHTTPClient(policy, 0)
}

func startupHealthURL(addr net.Addr) string {
	host := addr.String()
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr.IP.IsUnspecified() {
		loopback := "127.0.0.1"
		if tcpAddr.IP.To4() == nil {
			loopback = "::1"
		}
		host = net.JoinHostPort(loopback, strconv.Itoa(tcpAddr.Port))
	}
	return "http://" + host + "/healthz"
}

// waitForHTTPReady polls the local /healthz endpoint directly over loopback
// (bypassing HTTP proxies and never following redirects) until the server
// responds with HTTP 200 or ctx expires.
func waitForHTTPReady(ctx context.Context, addr net.Addr) error {
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	targetURL := startupHealthURL(addr)
	ticker := time.NewTicker(startupHealthPollDelay)
	defer ticker.Stop()

	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("health endpoint returned HTTP %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}
