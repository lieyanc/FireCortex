package redteam_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
	"github.com/lieyanc/FireCortex/sandboxd/internal/server"
	"github.com/lieyanc/FireCortex/sandboxd/test/redteam"
)

func TestRedTeamSecuritySuite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	report, err := redteam.Run(ctx, redteam.Config{})
	if err != nil {
		t.Fatalf("redteam.Run failed: %v", err)
	}

	t.Log("\n" + report.FormatText())

	if report.Total < 9 {
		t.Fatalf("expected at least 9 security checks, got %d", report.Total)
	}
	if report.Skipped != 0 {
		t.Fatalf("expected 0 skipped checks in embedded mode, got %d", report.Skipped)
	}
	for _, check := range report.Checks {
		if check.Status != redteam.StatusPass {
			t.Errorf("check %s (%s) failed: %s", check.ID, check.Category, check.Error)
		}
	}
	if !report.AllPassed() {
		t.Fatalf("red-team suite reported %d failed check(s)", report.Failed)
	}

	// Verify JSON serialization round-trip.
	raw, err := report.FormatJSON()
	if err != nil {
		t.Fatalf("FormatJSON failed: %v", err)
	}
	var decoded redteam.Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal report JSON: %v", err)
	}
	if decoded.Passed != report.Passed || decoded.Failed != 0 {
		t.Fatalf("unexpected decoded JSON report: %+v", decoded)
	}
}

func TestRedTeamLiveEndpointMode(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "sd-rt-live-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	dataDir := filepath.Join(tmpDir, "data")
	sockPath := filepath.Join(tmpDir, "live.sock")
	endpoint := "unix://" + sockPath
	const token = "live-redteam-token"

	auditLogger := audit.NewLogger(io.Discard)
	qm := wsfs.NewQuotaManager(256*1024, 48, nil)
	fsSvc, err := wsfs.NewService(dataDir, qm, auditLogger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = fsSvc.Close() })

	rt, err := runtime.NewDevLocalRuntime(runtime.Config{
		Driver:  runtime.DriverDevLocal,
		DataDir: dataDir,
		Limits:  runtime.DefaultResourceLimits(),
	})
	if err != nil {
		t.Fatalf("NewDevLocalRuntime: %v", err)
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
	t.Cleanup(func() { _ = sched.Shutdown(context.Background()) })

	apiSrv := server.New(fsSvc, sched, auditLogger, token)
	ln, err := server.Listen(server.ListenConfig{Address: endpoint})
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	httpSrv := &http.Server{Handler: apiSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = httpSrv.Serve(ln)
	}()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		<-serveDone
		_ = ln.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	report, err := redteam.Run(ctx, redteam.Config{
		Endpoint:  endpoint,
		AuthToken: token,
	})
	if err != nil {
		t.Fatalf("redteam.Run live failed: %v", err)
	}
	if report.Embedded {
		t.Fatalf("expected Embedded=false for live endpoint run")
	}
	if !report.AllPassed() || report.Passed != 9 || report.Skipped != 0 {
		t.Fatalf("live endpoint red-team run did not pass all 9 checks:\n%s", report.FormatText())
	}
}
