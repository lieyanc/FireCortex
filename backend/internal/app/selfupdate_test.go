package app

import (
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/infra/updater"
	"github.com/lieyanc/FireCortex/backend/internal/shared/lifecycle"
	"go.uber.org/zap"
)

func TestRunServerRollbackSkipsEnvironmentErrors(t *testing.T) {
	origRun := runServerInstance
	origRollback := tryRollbackFailedStartup
	t.Cleanup(func() {
		runServerInstance = origRun
		tryRollbackFailedStartup = origRollback
	})

	t.Run("skips rollback on EnvironmentError", func(t *testing.T) {
		rollbackCalls := 0
		runServerInstance = func(Options) error {
			return EnvironmentError{err: errors.New("address already in use")}
		}
		tryRollbackFailedStartup = func() (bool, error) {
			rollbackCalls++
			return true, nil
		}

		err := RunServer(Options{})
		if err == nil {
			t.Fatal("expected environment error to be returned")
		}
		if rollbackCalls != 0 {
			t.Fatalf("rollback must be skipped for EnvironmentError, called %d times", rollbackCalls)
		}
	})

	t.Run("skips rollback on raw EADDRINUSE", func(t *testing.T) {
		rollbackCalls := 0
		runServerInstance = func(Options) error { return syscall.EADDRINUSE }
		tryRollbackFailedStartup = func() (bool, error) {
			rollbackCalls++
			return true, nil
		}
		if err := RunServer(Options{}); !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("expected EADDRINUSE, got %v", err)
		}
		if rollbackCalls != 0 {
			t.Fatalf("rollback must be skipped for EADDRINUSE, called %d times", rollbackCalls)
		}
	})

	t.Run("triggers rollback on non-environment startup failure", func(t *testing.T) {
		rollbackCalls := 0
		runServerInstance = func(Options) error { return errors.New("broken migration") }
		tryRollbackFailedStartup = func() (bool, error) {
			rollbackCalls++
			return false, nil
		}
		err := RunServer(Options{})
		if err == nil || rollbackCalls != 1 {
			t.Fatalf("expected rollback attempt once, err=%v calls=%d", err, rollbackCalls)
		}
	})
}

func TestServeStartupHealthProbePassAndFail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origTimeout := startupHealthTimeout
	origPoll := startupHealthPollDelay
	origConfirm := startupConfirmDelay
	startupHealthTimeout = 300 * time.Millisecond
	startupHealthPollDelay = 10 * time.Millisecond
	startupConfirmDelay = 50 * time.Millisecond
	t.Cleanup(func() {
		startupHealthTimeout = origTimeout
		startupHealthPollDelay = origPoll
		startupConfirmDelay = origConfirm
	})

	t.Run("healthy /healthz passes startup probe and confirms healthy after delay", func(t *testing.T) {
		origConfirmFn := confirmStartupHealthy
		var confirmed atomic.Int32
		confirmStartupHealthy = func(*updater.Updater) { confirmed.Add(1) }
		t.Cleanup(func() { confirmStartupHealthy = origConfirmFn })

		engine := gin.New()
		engine.GET("/healthz", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"status": "ok"})
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := &App{
			cfg:         config.Config{HTTPShutdownTimeoutSeconds: 1},
			engine:      engine,
			logger:      zap.NewNop(),
			shutdown:    lifecycle.NewShutdown(),
			selfUpdater: updater.New(func() updater.Config { return updater.Config{} }, nil, nil, updater.RestartHooks{}),
			stopCh:      make(chan struct{}),
		}
		done := make(chan error, 1)
		go func() { done <- a.Serve(ln) }()

		deadline := time.Now().Add(time.Second)
		for confirmed.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		a.RequestShutdown()
		if err := <-done; err != nil {
			t.Fatalf("Serve returned error on healthy server: %v", err)
		}
		if got := confirmed.Load(); got != 1 {
			t.Fatalf("expected ConfirmHealthy to be called once, got %d", got)
		}
	})

	t.Run("unhealthy /healthz fails startup probe without confirming healthy", func(t *testing.T) {
		origConfirmFn := confirmStartupHealthy
		var confirmed atomic.Int32
		confirmStartupHealthy = func(*updater.Updater) { confirmed.Add(1) }
		t.Cleanup(func() { confirmStartupHealthy = origConfirmFn })

		engine := gin.New()
		engine.GET("/healthz", func(c *gin.Context) {
			c.JSON(http.StatusInternalServerError, gin.H{"status": "broken"})
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := &App{
			cfg:         config.Config{HTTPShutdownTimeoutSeconds: 1},
			engine:      engine,
			logger:      zap.NewNop(),
			shutdown:    lifecycle.NewShutdown(),
			selfUpdater: updater.New(func() updater.Config { return updater.Config{} }, nil, nil, updater.RestartHooks{}),
			stopCh:      make(chan struct{}),
		}
		err = a.Serve(ln)
		if err == nil {
			t.Fatal("expected Serve to fail when /healthz returns 500")
		}
		if got := confirmed.Load(); got != 0 {
			t.Fatalf("ConfirmHealthy must not run on failed startup probe, got %d", got)
		}
	})

	t.Run("local desktop mode skips OTA health probe and ConfirmHealthy", func(t *testing.T) {
		origConfirmFn := confirmStartupHealthy
		var confirmed atomic.Int32
		confirmStartupHealthy = func(*updater.Updater) { confirmed.Add(1) }
		t.Cleanup(func() { confirmStartupHealthy = origConfirmFn })

		engine := gin.New()
		engine.GET("/healthz", func(c *gin.Context) {
			c.JSON(http.StatusInternalServerError, gin.H{"status": "ignored"})
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := &App{
			cfg:         config.Config{LocalMode: true, HTTPShutdownTimeoutSeconds: 1},
			engine:      engine,
			logger:      zap.NewNop(),
			shutdown:    lifecycle.NewShutdown(),
			selfUpdater: updater.New(func() updater.Config { return updater.Config{} }, nil, nil, updater.RestartHooks{}),
			stopCh:      make(chan struct{}),
		}
		done := make(chan error, 1)
		go func() { done <- a.Serve(ln) }()

		time.Sleep(100 * time.Millisecond)
		a.RequestShutdown()
		if err := <-done; err != nil {
			t.Fatalf("local mode Serve failed: %v", err)
		}
		if got := confirmed.Load(); got != 0 {
			t.Fatalf("local mode must not call ConfirmHealthy, got %d", got)
		}
	})
}
