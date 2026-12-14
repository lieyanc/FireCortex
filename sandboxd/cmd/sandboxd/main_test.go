package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCLIGracefulShutdownAndUnixSocketCleanup(t *testing.T) {
	dataDir := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "sbx-cli-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "sandboxd.sock")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, []string{
			"--listen", "unix://" + sockPath,
			"--data-dir", dataDir,
			"--runtime", "dev-local",
			"--warm-pool", "1",
			"--max-sandboxes", "2",
			"--max-queue", "2",
			"--idle-ttl", "10s",
			"--max-bytes-per-user", "1048576",
			"--max-inodes-per-user", "500",
			"--default-timeout", "5s",
			"--auth-token", "cli-tok",
		})
	}()

	// Wait for Unix socket to come up and respond to /healthz.
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}

	var healthy bool
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://unix/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				healthy = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !healthy {
		cancel()
		t.Fatalf("sandboxd did not become healthy on unix socket (run err=%v)", <-errCh)
	}

	// Trigger graceful shutdown and ensure exit err is nil and Unix socket is removed.
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("graceful shutdown returned error: %v", err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected unix socket removed on graceful shutdown, stat err=%v", err)
	}
}

func TestCLIRejectsInvalidTLSConfig(t *testing.T) {
	err := run(context.Background(), []string{
		"--listen", "https://127.0.0.1:0",
		"--data-dir", t.TempDir(),
		"--runtime", "dev-local",
	})
	if err == nil {
		t.Fatalf("expected error when https:// listen has no cert/key")
	}
}
