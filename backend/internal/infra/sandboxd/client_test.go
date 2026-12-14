package sandboxd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	portsandbox "github.com/lieyanc/FireCortex/backend/internal/ports/sandbox"
	portworkspace "github.com/lieyanc/FireCortex/backend/internal/ports/workspace"
)

func TestClientUnixSocketWorkspaceAndSandboxWireContract(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "fc-sbd-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "sandboxd.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	const expectedToken = "sandboxd-secret-token"
	var sawAuthHeader atomic.Bool
	var sawRequestID atomic.Bool
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	mux := http.NewServeMux()
	withAuth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+expectedToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
				return
			}
			sawAuthHeader.Store(true)
			if r.Header.Get("X-Request-Id") == "req-123" {
				sawRequestID.Store(true)
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/healthz", withAuth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))

	mux.HandleFunc("/v1/stats", withAuth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"runtime":          "gvisor",
			"warmPoolCount":    6,
			"warmPoolTarget":   8,
			"activeSandboxes":  3,
			"idleSandboxes":    2,
			"maxSandboxes":     64,
			"queueDepth":       1,
			"maxQueueDepth":    32,
			"diskUsedBytes":    1024,
			"diskTotalBytes":   1048576,
			"memoryUsedBytes":  2048,
			"memoryTotalBytes": 4096,
			"counters": map[string]any{
				"totalExecs":        42,
				"warmHits":          30,
				"coldStarts":        12,
				"sessionReuses":     15,
				"lruEvictions":      4,
				"timeouts":          1,
				"oomKills":          2,
				"quotaRejections":   3,
				"symlinkRejections": 5,
			},
		})
	}))

	mux.HandleFunc("/v1/workspaces/7/entries", withAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != "docs" || r.URL.Query().Get("depth") != "2" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path": "docs",
			"entries": []map[string]any{
				{"name": "hello.txt", "path": "docs/hello.txt", "isDir": false, "size": 5, "modTime": now, "mimeType": "text/plain"},
			},
		})
	}))

	mux.HandleFunc("/v1/workspaces/7/file", withAuth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"path":          r.URL.Query().Get("path"),
				"contentBase64": base64.StdEncoding.EncodeToString([]byte("hello world")),
				"size":          11,
				"offset":        0,
				"truncated":     false,
				"mimeType":      "text/plain",
				"modTime":       now,
			})
		case http.MethodPut:
			var body wireWriteFileRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			decoded, err := base64.StdEncoding.DecodeString(body.ContentBase64)
			if err != nil || string(decoded) != "new content" || !body.CreateDirs {
				http.Error(w, "unexpected write payload", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"path":    body.Path,
				"size":    len(decoded),
				"modTime": now,
			})
		}
	}))

	mux.HandleFunc("/v1/workspaces/7/entry", withAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Query().Get("path") != "old.txt" || r.URL.Query().Get("recursive") != "true" {
			http.Error(w, "bad delete", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"deleted":true}`))
	}))

	mux.HandleFunc("/v1/workspaces/7/move", withAuth(func(w http.ResponseWriter, r *http.Request) {
		var body wireMoveRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"src": body.Src, "dst": body.Dst})
	}))

	mux.HandleFunc("/v1/workspaces/7/search", withAuth(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"matches":   []map[string]any{{"path": "main.py", "line": 3, "snippet": "print('hi')"}},
			"truncated": false,
		})
	}))

	mux.HandleFunc("/v1/workspaces/7/quota", withAuth(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"usedBytes":  100,
			"maxBytes":   2000,
			"usedInodes": 4,
			"maxInodes":  200,
		})
	}))

	mux.HandleFunc("/v1/sandboxes/exec", withAuth(func(w http.ResponseWriter, r *http.Request) {
		var body wireExecRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.UserID != "7" || body.SessionID != "sess-1" || body.Command != "echo ok" {
			http.Error(w, "unexpected exec request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sandboxId":  "sb-1",
			"exitCode":   0,
			"stdout":     "ok\n",
			"stderr":     "",
			"durationMs": 15,
			"resourceUsage": map[string]any{
				"cpuTimeMs":       10,
				"peakMemoryBytes": 4096,
			},
			"changedArtifacts": []map[string]any{
				{"path": "out.txt", "action": "created", "size": 3},
			},
		})
	}))

	mux.HandleFunc("/v1/sandboxes/release", withAuth(func(w http.ResponseWriter, r *http.Request) {
		var body wireReleaseRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.UserID != "7" || body.SessionID != "sess-1" {
			http.Error(w, "bad release", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"released":true}`))
	}))

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	client, err := NewClient(ClientConfig{
		Endpoint:  "unix://" + sockPath,
		AuthToken: expectedToken,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.CloseIdleConnections()

	ctx := portworkspace.WithRequestMeta(context.Background(), portworkspace.RequestMeta{RequestID: "req-123"})

	if err := client.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}
	stats, err := client.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Runtime != "gvisor" || stats.WarmPoolCount != 6 || stats.Counters.SymlinkRejections != 5 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	entries, err := client.ListEntries(ctx, 7, "docs", 2)
	if err != nil || len(entries.Entries) != 1 || entries.Entries[0].Name != "hello.txt" {
		t.Fatalf("ListEntries: %+v err=%v", entries, err)
	}
	readRes, err := client.ReadFile(ctx, 7, "docs/hello.txt", 0, 100)
	if err != nil || string(readRes.Content) != "hello world" {
		t.Fatalf("ReadFile: %+v err=%v", readRes, err)
	}
	writeRes, err := client.WriteFile(ctx, 7, "docs/new.txt", []byte("new content"), true)
	if err != nil || writeRes.Size != 11 {
		t.Fatalf("WriteFile: %+v err=%v", writeRes, err)
	}
	if err := client.DeleteEntry(ctx, 7, "old.txt", true); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	moveRes, err := client.MoveEntry(ctx, 7, "a.txt", "b.txt")
	if err != nil || moveRes.Dst != "b.txt" {
		t.Fatalf("MoveEntry: %+v err=%v", moveRes, err)
	}
	searchRes, err := client.SearchFiles(ctx, 7, "print", "*.py", 10)
	if err != nil || len(searchRes.Matches) != 1 || searchRes.Matches[0].Line != 3 {
		t.Fatalf("SearchFiles: %+v err=%v", searchRes, err)
	}
	quota, err := client.GetQuota(ctx, 7)
	if err != nil || quota.UsedBytes != 100 || quota.MaxInodes != 200 {
		t.Fatalf("GetQuota: %+v err=%v", quota, err)
	}
	execRes, err := client.Exec(ctx, portsandbox.ExecRequest{
		UserID:    7,
		SessionID: "sess-1",
		Command:   "echo ok",
	})
	if err != nil || execRes.SandboxID != "sb-1" || len(execRes.ChangedArtifacts) != 1 {
		t.Fatalf("Exec: %+v err=%v", execRes, err)
	}
	if err := client.ReleaseSession(ctx, 7, "sess-1"); err != nil {
		t.Fatalf("ReleaseSession: %v", err)
	}
	if !sawAuthHeader.Load() || !sawRequestID.Load() {
		t.Fatalf("expected auth and request-id headers to be sent")
	}
}

func TestClientExecStreamSSEAndCancellation(t *testing.T) {
	serverCanceled := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sandboxes/exec/stream" {
			http.NotFound(w, r)
			return
		}
		var req wireExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if req.Command == "hang" {
			_, _ = fmt.Fprint(w, "event: started\ndata: {\"sandboxId\":\"sb-hang\",\"reused\":false}\n\n")
			flusher.Flush()
			<-r.Context().Done()
			serverCanceled <- struct{}{}
			return
		}

		_, _ = fmt.Fprint(w, "event: started\ndata: {\"sandboxId\":\"sb-stream\",\"reused\":true}\n\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "event: stdout\ndata: {\"chunk\":\"line1\\n\"}\n\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "event: stderr\ndata: {\"chunk\":\"warn1\\n\"}\n\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "event: result\ndata: {\"sandboxId\":\"sb-stream\",\"exitCode\":0,\"stdout\":\"line1\\n\",\"stderr\":\"warn1\\n\",\"durationMs\":25,\"changedArtifacts\":[{\"path\":\"report.md\",\"action\":\"created\",\"size\":42}]}\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	client, err := NewClient(ClientConfig{Endpoint: srv.URL})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.CloseIdleConnections()

	var events []portsandbox.StreamEvent
	res, err := client.ExecStream(context.Background(), portsandbox.ExecRequest{
		UserID:    9,
		SessionID: "s-stream",
		Command:   "run",
	}, func(ev portsandbox.StreamEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("ExecStream: %v", err)
	}
	if res.SandboxID != "sb-stream" || len(res.ChangedArtifacts) != 1 || res.ChangedArtifacts[0].Path != "report.md" {
		t.Fatalf("unexpected stream result: %+v", res)
	}
	if len(events) != 4 || events[0].Type != "started" || !events[0].Reused || events[1].Chunk != "line1\n" || events[2].Chunk != "warn1\n" {
		t.Fatalf("unexpected events: %+v", events)
	}

	// Verify context cancellation immediately aborts HTTP stream (SIGKILL trigger on sandboxd).
	ctx, cancel := context.WithCancel(context.Background())
	_, err = client.ExecStream(ctx, portsandbox.ExecRequest{
		UserID:    9,
		SessionID: "s-hang",
		Command:   "hang",
	}, func(ev portsandbox.StreamEvent) error {
		if ev.Type == portsandbox.StreamEventStarted {
			cancel()
		}
		return nil
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	select {
	case <-serverCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected server request context to cancel promptly")
	}
}

func TestClientErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "quota-err"):
			w.WriteHeader(http.StatusInsufficientStorage)
			_, _ = w.Write([]byte(`{"error":{"code":"quota_exceeded","message":"disk full"}}`))
		case strings.Contains(r.URL.Path, "symlink-err"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"symlink_escape","message":"blocked"}}`))
		case r.URL.Path == "/v1/sandboxes/exec":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"queue_full","message":"busy"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"missing"}}`))
		}
	}))
	defer srv.Close()

	client, err := NewClient(ClientConfig{Endpoint: srv.URL})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.CloseIdleConnections()

	if _, err := client.ReadFile(context.Background(), 1, "missing.txt", 0, 0); !errors.Is(err, portworkspace.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := client.Exec(context.Background(), portsandbox.ExecRequest{UserID: 1, SessionID: "s", Command: "x"}); !errors.Is(err, portsandbox.ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}

	if err := parseWorkspaceHTTPError(http.StatusInsufficientStorage, []byte(`{"error":{"code":"quota_exceeded","message":"full"}}`)); !errors.Is(err, portworkspace.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}
	if err := parseWorkspaceHTTPError(http.StatusForbidden, []byte(`{"error":{"code":"symlink_escape","message":"no"}}`)); !errors.Is(err, portworkspace.ErrForbiddenPath) {
		t.Fatalf("expected ErrForbiddenPath, got %v", err)
	}
	if err := parseWorkspaceHTTPError(http.StatusBadRequest, []byte(`{"error":{"code":"directory_not_empty","message":"dir not empty"}}`)); !errors.Is(err, portworkspace.ErrConflict) {
		t.Fatalf("expected ErrConflict for directory_not_empty, got %v", err)
	}
}
