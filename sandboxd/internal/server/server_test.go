package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
	"github.com/lieyanc/FireCortex/sandboxd/internal/scheduler"
)

type testStack struct {
	srv      *Server
	sched    *scheduler.Scheduler
	fsSvc    *wsfs.Service
	auditBuf *bytes.Buffer
}

func newTestStack(t *testing.T, authToken string, maxBytes, maxInodes int64, schedCfg scheduler.Config) *testStack {
	t.Helper()
	dataDir := t.TempDir()
	var auditBuf bytes.Buffer
	auditLogger := audit.NewLogger(&auditBuf)

	qm := wsfs.NewQuotaManager(maxBytes, maxInodes, nil)
	fsSvc, err := wsfs.NewService(dataDir, qm, auditLogger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	rt, err := runtime.NewDevLocalRuntime(runtime.Config{
		Driver:  runtime.DriverDevLocal,
		DataDir: dataDir,
		Limits:  runtime.DefaultResourceLimits(),
	})
	if err != nil {
		t.Fatalf("NewDevLocalRuntime: %v", err)
	}
	schedCfg.DataDir = dataDir
	sched := scheduler.New(schedCfg, rt, fsSvc, auditLogger)
	apiSrv := New(fsSvc, sched, auditLogger, authToken)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = sched.Shutdown(ctx)
		_ = fsSvc.Close()
	})
	return &testStack{
		srv:      apiSrv,
		sched:    sched,
		fsSvc:    fsSvc,
		auditBuf: &auditBuf,
	}
}

func startHTTPServer(t *testing.T, ln *Listener, handler http.Handler) {
	t.Helper()
	httpSrv := &http.Server{Handler: handler}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		_ = ln.Close()
	})
}

func doJSONReq(t *testing.T, client *http.Client, method, url, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp, raw
}

func TestUnixSocketEndToEndWireContractV1(t *testing.T) {
	const token = "secret-bearer-token"
	stack := newTestStack(t, token, 500, 10, scheduler.Config{
		WarmPoolTarget: 1,
		MaxSandboxes:   4,
		MaxQueueDepth:  4,
		IdleTTL:        5 * time.Second,
		DefaultTimeout: 5 * time.Second,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := stack.sched.WaitWarmPoolReady(ctx); err != nil {
		t.Fatalf("WaitWarmPoolReady: %v", err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "sbx-sock-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "sandboxd.sock")

	ln, err := Listen(ListenConfig{Address: "unix://" + sockPath})
	if err != nil {
		t.Fatalf("Listen unix: %v", err)
	}
	startHTTPServer(t, ln, stack.srv.Handler())

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	base := "http://unix"

	// 1. /healthz works without auth.
	resp, raw := doJSONReq(t, client, http.MethodGet, base+"/healthz", "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"ok"`) {
		t.Fatalf("healthz failed: %d %s", resp.StatusCode, raw)
	}

	// 2. /v1/stats requires Bearer auth.
	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/stats", "", nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(raw), `"code":"unauthorized"`) {
		t.Fatalf("expected 401 unauthorized, got %d %s", resp.StatusCode, raw)
	}

	// 3. /v1/stats with valid token returns exact schema.
	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/stats", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stats failed: %d %s", resp.StatusCode, raw)
	}
	var stats map[string]any
	if err := json.Unmarshal(raw, &stats); err != nil {
		t.Fatalf("unmarshal stats: %v", err)
	}
	for _, key := range []string{
		"runtime", "warmPoolCount", "warmPoolTarget", "activeSandboxes",
		"idleSandboxes", "maxSandboxes", "queueDepth", "maxQueueDepth",
		"diskUsedBytes", "diskTotalBytes", "memoryUsedBytes", "memoryTotalBytes", "counters",
	} {
		if _, ok := stats[key]; !ok {
			t.Fatalf("stats missing key %q: %s", key, raw)
		}
	}

	// 4. Workspace FS endpoints: PUT, GET, entries, move, search, quota, DELETE.
	resp, raw = doJSONReq(t, client, http.MethodPut, base+"/v1/workspaces/alice/file", token, map[string]any{
		"path":          "notes/hello.txt",
		"contentBase64": base64.StdEncoding.EncodeToString([]byte("Hello FireCortex\nLine two\n")),
		"createDirs":    true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT file failed: %d %s", resp.StatusCode, raw)
	}

	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/file?path=notes/hello.txt&offset=0&limit=5", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET file failed: %d %s", resp.StatusCode, raw)
	}
	var readResp struct {
		Path          string `json:"path"`
		ContentBase64 string `json:"contentBase64"`
		Size          int64  `json:"size"`
		Offset        int64  `json:"offset"`
		Truncated     bool   `json:"truncated"`
		MimeType      string `json:"mimeType"`
		ModTime       string `json:"modTime"`
	}
	if err := json.Unmarshal(raw, &readResp); err != nil {
		t.Fatalf("unmarshal readResp: %v", err)
	}
	decoded, _ := base64.StdEncoding.DecodeString(readResp.ContentBase64)
	if string(decoded) != "Hello" || !readResp.Truncated || readResp.ModTime == "" {
		t.Fatalf("unexpected readResp: %+v (%q)", readResp, string(decoded))
	}

	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/entries?path=&depth=2", token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"notes/hello.txt"`) {
		t.Fatalf("GET entries failed: %d %s", resp.StatusCode, raw)
	}

	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/search?query=firecortex&glob=*.txt&maxResults=5", token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"line":1`) {
		t.Fatalf("GET search failed: %d %s", resp.StatusCode, raw)
	}

	resp, raw = doJSONReq(t, client, http.MethodPost, base+"/v1/workspaces/alice/move", token, map[string]string{
		"src": "notes/hello.txt",
		"dst": "notes/greet.txt",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST move failed: %d %s", resp.StatusCode, raw)
	}

	// Quota exceeded (maxBytes=500) must return HTTP 507.
	resp, raw = doJSONReq(t, client, http.MethodPut, base+"/v1/workspaces/alice/file", token, map[string]any{
		"path":          "huge.bin",
		"contentBase64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), 600)),
		"createDirs":    false,
	})
	if resp.StatusCode != http.StatusInsufficientStorage || !strings.Contains(string(raw), `"code":"quota_exceeded"`) {
		t.Fatalf("expected 507 quota_exceeded, got %d %s", resp.StatusCode, raw)
	}

	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/quota", token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"maxBytes":500`) {
		t.Fatalf("GET quota failed: %d %s", resp.StatusCode, raw)
	}

	// 5. POST /v1/sandboxes/exec: create artifact + plant hostile symlink -> verify 403 symlink_escape!
	resp, raw = doJSONReq(t, client, http.MethodPost, base+"/v1/sandboxes/exec", token, map[string]any{
		"userId":         "alice",
		"sessionId":      "sess-1",
		"conversationId": "conv-1",
		"requestId":      "req-1",
		"command":        `echo "computed=42" > result.txt && ln -s /etc/hosts leak.txt && echo done`,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST exec failed: %d %s", resp.StatusCode, raw)
	}
	var execResp scheduler.ExecOutput
	if err := json.Unmarshal(raw, &execResp); err != nil {
		t.Fatalf("unmarshal execResp: %v", err)
	}
	if execResp.ExitCode != 0 || strings.TrimSpace(execResp.Stdout) != "done" || execResp.SandboxID == "" {
		t.Fatalf("unexpected execResp: %+v", execResp)
	}
	if len(execResp.ChangedArtifacts) != 1 || execResp.ChangedArtifacts[0].Path != "result.txt" || execResp.ChangedArtifacts[0].Action != "created" {
		t.Fatalf("expected result.txt artifact created, got %+v", execResp.ChangedArtifacts)
	}

	// Attempting to read the planted /etc/hosts symlink MUST return HTTP 403 symlink_escape!
	resp, raw = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/file?path=leak.txt", token, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"code":"symlink_escape"`) {
		t.Fatalf("expected 403 symlink_escape, got %d %s", resp.StatusCode, raw)
	}

	// Delete the symlink cleanly, then delete notes recursively.
	resp, raw = doJSONReq(t, client, http.MethodDelete, base+"/v1/workspaces/alice/entry?path=leak.txt", token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"deleted":true`) {
		t.Fatalf("DELETE symlink failed: %d %s", resp.StatusCode, raw)
	}

	// 6. POST /v1/sandboxes/release releases the session sandbox while preserving result.txt.
	resp, raw = doJSONReq(t, client, http.MethodPost, base+"/v1/sandboxes/release", token, map[string]string{
		"userId":    "alice",
		"sessionId": "sess-1",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"released":true`) {
		t.Fatalf("POST release failed: %d %s", resp.StatusCode, raw)
	}
	resp, _ = doJSONReq(t, client, http.MethodGet, base+"/v1/workspaces/alice/file?path=result.txt", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("workspace file should persist after sandbox release, got %d", resp.StatusCode)
	}
}

func TestHTTPExecStreamAndDisconnectSIGKILL(t *testing.T) {
	stack := newTestStack(t, "", 1<<20, 1000, scheduler.Config{
		WarmPoolTarget: 1,
		MaxSandboxes:   2,
		MaxQueueDepth:  1,
		QueueTimeout:   150 * time.Millisecond,
		DefaultTimeout: 5 * time.Second,
	})

	ln, err := Listen(ListenConfig{Address: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Listen tcp: %v", err)
	}
	startHTTPServer(t, ln, stack.srv.Handler())
	base := "http://" + ln.Addr().String()
	client := &http.Client{}

	// 1. Streaming SSE events: started, stdout, stderr, result.
	body, _ := json.Marshal(map[string]any{
		"userId":         "bob",
		"sessionId":      "s-stream",
		"conversationId": "c-stream",
		"requestId":      "r-stream",
		"command":        `echo out1; echo err1 >&2; echo "artifact" > art.txt`,
	})
	resp, err := client.Post(base+"/v1/sandboxes/exec/stream", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST exec/stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected 200 text/event-stream, got %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	events := parseSSEEvents(t, resp.Body)
	var sawStarted, sawStdout, sawStderr, sawResult bool
	for _, ev := range events {
		switch ev.event {
		case "started":
			sawStarted = strings.Contains(ev.data, `"sandboxId"`)
		case "stdout":
			if strings.Contains(ev.data, "out1") {
				sawStdout = true
			}
		case "stderr":
			if strings.Contains(ev.data, "err1") {
				sawStderr = true
			}
		case "result":
			sawResult = strings.Contains(ev.data, `"exitCode":0`) && strings.Contains(ev.data, `"art.txt"`)
		}
	}
	if !sawStarted || !sawStdout || !sawStderr || !sawResult {
		t.Fatalf("missing SSE events: started=%v stdout=%v stderr=%v result=%v events=%+v",
			sawStarted, sawStdout, sawStderr, sawResult, events)
	}

	// 2. Client closing SSE stream cancels & SIGKILLs the running command promptly.
	cancelCtx, cancel := context.WithCancel(context.Background())
	longBody, _ := json.Marshal(map[string]any{
		"userId":    "bob",
		"sessionId": "s-cancel",
		"command":   `echo ready; sleep 30`,
	})
	req, _ := http.NewRequestWithContext(cancelCtx, http.MethodPost, base+"/v1/sandboxes/exec/stream", bytes.NewReader(longBody))
	req.Header.Set("Content-Type", "application/json")
	streamResp, err := client.Do(req)
	if err != nil {
		t.Fatalf("stream cancel start: %v", err)
	}
	sc := bufio.NewScanner(streamResp.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), "ready") {
			break
		}
	}
	// Disconnect client immediately -> server must SIGKILL sleep 30 and reclaim the sandbox.
	cancel()
	_ = streamResp.Body.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := stack.sched.Stats()
		if st.ActiveSandboxes == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected active sandbox SIGKILLed and reclaimed after SSE disconnect, stats=%+v", stack.sched.Stats())
}

func TestHTTPQueueFull429AndTimeout503(t *testing.T) {
	stack := newTestStack(t, "", 1<<20, 1000, scheduler.Config{
		WarmPoolTarget: 0,
		MaxSandboxes:   1,
		MaxQueueDepth:  1,
		QueueTimeout:   180 * time.Millisecond,
		DefaultTimeout: 5 * time.Second,
	})
	ln, err := Listen(ListenConfig{Address: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Listen tcp: %v", err)
	}
	startHTTPServer(t, ln, stack.srv.Handler())
	base := "http://" + ln.Addr().String()
	client := &http.Client{}

	// Occupy the single sandbox slot via streaming so we know exactly when it started.
	slotCtx, cancelSlot := context.WithCancel(context.Background())
	defer cancelSlot()
	b1, _ := json.Marshal(map[string]any{
		"userId":    "u1",
		"sessionId": "s1",
		"command":   "echo hold; sleep 5",
	})
	req1, _ := http.NewRequestWithContext(slotCtx, http.MethodPost, base+"/v1/sandboxes/exec/stream", bytes.NewReader(b1))
	req1.Header.Set("Content-Type", "application/json")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("slot req: %v", err)
	}
	defer resp1.Body.Close()
	sc := bufio.NewScanner(resp1.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), "hold") {
			break
		}
	}

	// Request 2 queues and should hit 503 queue_timeout.
	res2Ch := make(chan int, 1)
	go func() {
		r2, _ := doJSONReq(t, client, http.MethodPost, base+"/v1/sandboxes/exec", "", map[string]any{
			"userId":    "u2",
			"sessionId": "s2",
			"command":   "echo q",
		})
		res2Ch <- r2.StatusCode
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && stack.sched.Stats().QueueDepth < 1 {
		time.Sleep(5 * time.Millisecond)
	}

	// Request 3 hits 429 queue_full immediately.
	resp3, raw3 := doJSONReq(t, client, http.MethodPost, base+"/v1/sandboxes/exec", "", map[string]any{
		"userId":    "u3",
		"sessionId": "s3",
		"command":   "echo full",
	})
	if resp3.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw3), `"code":"queue_full"`) {
		t.Fatalf("expected 429 queue_full, got %d %s", resp3.StatusCode, raw3)
	}

	if code2 := <-res2Ch; code2 != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 queue_timeout for queued request, got %d", code2)
	}
	cancelSlot()
}

func TestHTTPSWithMTLS(t *testing.T) {
	certsDir := t.TempDir()
	caCertPEM, caKey, caCert := generateTestCA(t)
	caPath := filepath.Join(certsDir, "ca.pem")
	if err := os.WriteFile(caPath, caCertPEM, 0o600); err != nil {
		t.Fatalf("write ca: %v", err)
	}

	srvCertPEM, srvKeyPEM := generateSignedCert(t, caCert, caKey, true)
	srvCertPath := filepath.Join(certsDir, "server.crt")
	srvKeyPath := filepath.Join(certsDir, "server.key")
	_ = os.WriteFile(srvCertPath, srvCertPEM, 0o600)
	_ = os.WriteFile(srvKeyPath, srvKeyPEM, 0o600)

	cliCertPEM, cliKeyPEM := generateSignedCert(t, caCert, caKey, false)
	cliKeyPair, err := tls.X509KeyPair(cliCertPEM, cliKeyPEM)
	if err != nil {
		t.Fatalf("load client keypair: %v", err)
	}

	stack := newTestStack(t, "", 1<<20, 100, scheduler.Config{
		WarmPoolTarget: 0,
		MaxSandboxes:   2,
	})
	ln, err := Listen(ListenConfig{
		Address:     "https://127.0.0.1:0",
		TLSCertFile: srvCertPath,
		TLSKeyFile:  srvKeyPath,
		TLSClientCA: caPath,
	})
	if err != nil {
		t.Fatalf("Listen mTLS: %v", err)
	}
	startHTTPServer(t, ln, stack.srv.Handler())
	base := "https://" + ln.Addr().String()

	rootPool := x509.NewCertPool()
	rootPool.AppendCertsFromPEM(caCertPEM)

	// Client WITH valid mTLS cert succeeds.
	mtlsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:      rootPool,
				Certificates: []tls.Certificate{cliKeyPair},
			},
		},
	}
	resp, raw := doJSONReq(t, mtlsClient, http.MethodGet, base+"/healthz", "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"ok"`) {
		t.Fatalf("mTLS client failed: %d %s", resp.StatusCode, raw)
	}

	// Client WITHOUT client certificate MUST fail TLS handshake.
	noCertClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs: rootPool,
			},
		},
	}
	if _, err := noCertClient.Get(base + "/healthz"); err == nil {
		t.Fatalf("expected client without mTLS cert to fail handshake")
	}
}

type sseEvent struct {
	event string
	data  string
}

func parseSSEEvents(t *testing.T, r io.Reader) []sseEvent {
	t.Helper()
	var out []sseEvent
	var cur sseEvent
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if cur.event != "" || cur.data != "" {
				out = append(out, cur)
				cur = sseEvent{}
			}
			continue
		}
		if strings.HasPrefix(line, "event: ") {
			cur.event = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			cur.data = strings.TrimPrefix(line, "data: ")
		}
	}
	return out
}

func generateTestCA(t *testing.T) ([]byte, *ecdsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey CA: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sandboxd-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate CA: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate CA: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), key, cert
}

func generateSignedCert(t *testing.T, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, isServer bool) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "sandboxd-test-leaf"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
	}
	if isServer {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("CreateCertificate leaf: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
