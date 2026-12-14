package scheduler

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
)

func newTestScheduler(t *testing.T, cfg Config, rt runtime.Runtime) (*Scheduler, *wsfs.Service, *bytes.Buffer) {
	t.Helper()
	dataDir := t.TempDir()
	var auditBuf bytes.Buffer
	auditLogger := audit.NewLogger(&auditBuf)
	qm := wsfs.NewQuotaManager(10<<20, 1000, nil)
	fsSvc, err := wsfs.NewService(dataDir, qm, auditLogger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if rt == nil {
		rt, err = runtime.NewDevLocalRuntime(runtime.Config{
			Driver:  runtime.DriverDevLocal,
			DataDir: dataDir,
			Limits:  runtime.DefaultResourceLimits(),
		})
		if err != nil {
			t.Fatalf("NewDevLocalRuntime: %v", err)
		}
	}
	cfg.DataDir = dataDir
	sched := New(cfg, rt, fsSvc, auditLogger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = sched.Shutdown(ctx)
		_ = fsSvc.Close()
	})
	return sched, fsSvc, &auditBuf
}

func TestWarmPoolClaimSessionReuseAndArtifactDiff(t *testing.T) {
	sched, _, _ := newTestScheduler(t, Config{
		WarmPoolTarget: 2,
		MaxSandboxes:   4,
		MaxQueueDepth:  4,
		IdleTTL:        5 * time.Second,
		DefaultTimeout: 5 * time.Second,
	}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sched.WaitWarmPoolReady(ctx); err != nil {
		t.Fatalf("WaitWarmPoolReady: %v", err)
	}
	if st := sched.Stats(); st.WarmPoolCount != 2 {
		t.Fatalf("expected warmPoolCount=2, got %d", st.WarmPoolCount)
	}

	// First exec claims from warm pool and creates a file + writes to sandbox TMPDIR.
	out1, err := sched.Exec(ctx, ExecInput{
		UserID:         "u1",
		SessionID:      "s1",
		ConversationID: "c1",
		RequestID:      "r1",
		Command:        `echo "v1" > report.txt && echo "tmp-state" > "$TMPDIR/state.txt" && echo ok1`,
	})
	if err != nil {
		t.Fatalf("Exec 1: %v", err)
	}
	if out1.ExitCode != 0 || strings.TrimSpace(out1.Stdout) != "ok1" {
		t.Fatalf("unexpected out1: %+v", out1)
	}
	if len(out1.ChangedArtifacts) != 1 || out1.ChangedArtifacts[0].Path != "report.txt" || out1.ChangedArtifacts[0].Action != "created" {
		t.Fatalf("expected created report.txt artifact, got %+v", out1.ChangedArtifacts)
	}

	// Second exec on same (userId, sessionId) reuses the exact same sandbox (Idle -> Active) and sees TMPDIR state!
	var startedID string
	var startedReused bool
	out2, err := sched.ExecStream(ctx, ExecInput{
		UserID:    "u1",
		SessionID: "s1",
		Command:   `cat "$TMPDIR/state.txt" && echo "v2-longer" > report.txt`,
	}, StreamCallbacks{
		OnStarted: func(id string, reused bool) {
			startedID = id
			startedReused = reused
		},
	})
	if err != nil {
		t.Fatalf("Exec 2: %v", err)
	}
	if !startedReused || startedID != out1.SandboxID || out2.SandboxID != out1.SandboxID {
		t.Fatalf("expected reused sandbox %s, got started=%s/%v out2=%s", out1.SandboxID, startedID, startedReused, out2.SandboxID)
	}
	if strings.TrimSpace(out2.Stdout) != "tmp-state" {
		t.Fatalf("expected persisted TMPDIR state on session reuse, got %q", out2.Stdout)
	}
	if len(out2.ChangedArtifacts) != 1 || out2.ChangedArtifacts[0].Action != "modified" {
		t.Fatalf("expected modified report.txt artifact, got %+v", out2.ChangedArtifacts)
	}

	// Wait for warm pool replenishment back to 2.
	if err := sched.WaitWarmPoolReady(ctx); err != nil {
		t.Fatalf("WaitWarmPoolReady replenish: %v", err)
	}
	st := sched.Stats()
	if st.Counters.WarmHits != 1 || st.Counters.ColdStarts != 0 || st.Counters.SessionReuses != 1 || st.Counters.TotalExecs != 2 {
		t.Fatalf("unexpected counters: %+v", st.Counters)
	}
	if st.IdleSandboxes != 1 || st.ActiveSandboxes != 0 || st.WarmPoolCount != 2 {
		t.Fatalf("unexpected pool counts: %+v", st)
	}

	// Explicit ReleaseSession reclaims sandbox while keeping workspace files intact.
	released, err := sched.ReleaseSession(ctx, "u1", "s1")
	if err != nil || !released {
		t.Fatalf("ReleaseSession: released=%v err=%v", released, err)
	}
	if st := sched.Stats(); st.IdleSandboxes != 0 || st.ActiveSandboxes != 0 {
		t.Fatalf("expected 0 bound sandboxes after release, got %+v", st)
	}
}

func TestIdleTTLExpirationAndLRUEviction(t *testing.T) {
	t.Run("IdleTTLExpiration", func(t *testing.T) {
		sched, _, _ := newTestScheduler(t, Config{
			WarmPoolTarget: 0,
			MaxSandboxes:   2,
			IdleTTL:        80 * time.Millisecond,
			ReapInterval:   20 * time.Millisecond,
		}, nil)

		ctx := context.Background()
		if _, err := sched.Exec(ctx, ExecInput{UserID: "u1", SessionID: "s1", Command: "echo hi"}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if st := sched.Stats(); st.IdleSandboxes != 1 || st.Counters.ColdStarts != 1 {
			t.Fatalf("expected 1 idle sandbox, got %+v", st)
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if sched.Stats().IdleSandboxes == 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("idle sandbox was not reclaimed after IdleTTL: %+v", sched.Stats())
	})

	t.Run("LRUEvictionWhenGlobalSlotsFull", func(t *testing.T) {
		sched, _, _ := newTestScheduler(t, Config{
			WarmPoolTarget: 0,
			MaxSandboxes:   2,
			IdleTTL:        10 * time.Second,
		}, nil)

		ctx := context.Background()
		out1, err := sched.Exec(ctx, ExecInput{UserID: "u1", SessionID: "s1", Command: "echo 1"})
		if err != nil {
			t.Fatalf("Exec u1: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
		out2, err := sched.Exec(ctx, ExecInput{UserID: "u2", SessionID: "s2", Command: "echo 2"})
		if err != nil {
			t.Fatalf("Exec u2: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
		// Touch u1/s1 so u2/s2 becomes the Least Recently Used idle sandbox.
		if _, err := sched.Exec(ctx, ExecInput{UserID: "u1", SessionID: "s1", Command: "echo 1-again"}); err != nil {
			t.Fatalf("Exec u1 touch: %v", err)
		}

		// u3/s3 must LRU-evict u2/s2 (keeping u1/s1 alive).
		if _, err := sched.Exec(ctx, ExecInput{UserID: "u3", SessionID: "s3", Command: "echo 3"}); err != nil {
			t.Fatalf("Exec u3: %v", err)
		}
		st := sched.Stats()
		if st.Counters.LRUEvictions != 1 {
			t.Fatalf("expected 1 LRU eviction, got %+v", st.Counters)
		}

		// u1/s1 must still be reused (same sandboxId); u2/s2 must get a new sandboxId.
		out1Again, err := sched.Exec(ctx, ExecInput{UserID: "u1", SessionID: "s1", Command: "echo 1-check"})
		if err != nil {
			t.Fatalf("Exec u1 check: %v", err)
		}
		if out1Again.SandboxID != out1.SandboxID {
			t.Fatalf("expected u1/s1 to survive LRU eviction (want %s, got %s)", out1.SandboxID, out1Again.SandboxID)
		}
		out2Again, err := sched.Exec(ctx, ExecInput{UserID: "u2", SessionID: "s2", Command: "echo 2-new"})
		if err != nil {
			t.Fatalf("Exec u2 new: %v", err)
		}
		if out2Again.SandboxID == out2.SandboxID {
			t.Fatalf("expected evicted u2/s2 to get a new sandboxId, got same %s", out2Again.SandboxID)
		}
	})
}

func TestFairSchedulingAndBoundedQueue(t *testing.T) {
	t.Run("MaxOneActiveSandboxPerUser", func(t *testing.T) {
		sched, _, _ := newTestScheduler(t, Config{
			WarmPoolTarget: 0,
			MaxSandboxes:   4,
			MaxQueueDepth:  4,
			QueueTimeout:   5 * time.Second,
		}, nil)

		ctx := context.Background()
		startedS1 := make(chan struct{})
		doneS1 := make(chan error, 1)

		// u1/s1 holds user u1's single active slot for ~350ms.
		go func() {
			_, err := sched.ExecStream(ctx, ExecInput{
				UserID:    "u1",
				SessionID: "s1",
				Command:   "echo go && sleep 0.35",
			}, StreamCallbacks{
				OnStarted: func(string, bool) { close(startedS1) },
			})
			doneS1 <- err
		}()
		<-startedS1

		// u1/s2 starts while u1/s1 is active -> must queue (never run concurrently for u1!).
		s2Start := time.Now()
		doneS2 := make(chan time.Duration, 1)
		go func() {
			_, err := sched.Exec(ctx, ExecInput{
				UserID:    "u1",
				SessionID: "s2",
				Command:   "echo from-s2",
			})
			if err != nil {
				t.Errorf("u1/s2 exec: %v", err)
			}
			doneS2 <- time.Since(s2Start)
		}()

		// Meanwhile u2/s1 MUST NOT be blocked by u1 and finishes immediately!
		u2Start := time.Now()
		if _, err := sched.Exec(ctx, ExecInput{
			UserID:    "u2",
			SessionID: "s1",
			Command:   "echo u2-fast",
		}); err != nil {
			t.Fatalf("u2/s1 exec: %v", err)
		}
		if time.Since(u2Start) > 300*time.Millisecond {
			t.Fatalf("u2 should not have been blocked by u1 (took %v)", time.Since(u2Start))
		}

		if err := <-doneS1; err != nil {
			t.Fatalf("u1/s1 failed: %v", err)
		}
		s2Elapsed := <-doneS2
		if s2Elapsed < 200*time.Millisecond {
			t.Fatalf("u1/s2 ran concurrently with u1/s1 instead of waiting (elapsed=%v)", s2Elapsed)
		}
	})

	t.Run("BoundedQueueFullAndTimeout", func(t *testing.T) {
		sched, _, _ := newTestScheduler(t, Config{
			WarmPoolTarget: 0,
			MaxSandboxes:   1,
			MaxQueueDepth:  1,
			QueueTimeout:   180 * time.Millisecond,
		}, nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		started1 := make(chan struct{})
		done1 := make(chan error, 1)
		go func() {
			_, err := sched.ExecStream(ctx, ExecInput{
				UserID:    "u1",
				SessionID: "s1",
				Command:   "sleep 5",
			}, StreamCallbacks{
				OnStarted: func(string, bool) { close(started1) },
			})
			done1 <- err
		}()
		<-started1

		// Request 2 fills the single queue slot and will time out after ~180ms.
		done2 := make(chan error, 1)
		go func() {
			_, err := sched.Exec(context.Background(), ExecInput{
				UserID:    "u2",
				SessionID: "s2",
				Command:   "echo q",
			})
			done2 <- err
		}()

		// Wait until queueDepth == 1.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && sched.Stats().QueueDepth < 1 {
			time.Sleep(5 * time.Millisecond)
		}
		if sched.Stats().QueueDepth != 1 {
			t.Fatalf("expected queueDepth=1, got %d", sched.Stats().QueueDepth)
		}

		// Request 3 sees full queue and is rejected immediately with ErrQueueFull.
		_, err3 := sched.Exec(context.Background(), ExecInput{
			UserID:    "u3",
			SessionID: "s3",
			Command:   "echo full",
		})
		if !errors.Is(err3, ErrQueueFull) {
			t.Fatalf("expected ErrQueueFull, got %v", err3)
		}

		// Request 2 times out with ErrQueueTimeout.
		if err2 := <-done2; !errors.Is(err2, ErrQueueTimeout) {
			t.Fatalf("expected ErrQueueTimeout, got %v", err2)
		}

		cancel()
		<-done1
	})
}

type mockOOMRuntime struct {
	destroyed atomic.Int64
}

func (m *mockOOMRuntime) Name() string { return "mock-oom" }
func (m *mockOOMRuntime) CreateWarm(_ context.Context, opts runtime.CreateOptions) (runtime.Sandbox, error) {
	return &mockOOMSandbox{id: opts.SandboxID, destroyed: &m.destroyed}, nil
}
func (m *mockOOMRuntime) CreateBound(ctx context.Context, opts runtime.CreateOptions) (runtime.Sandbox, error) {
	return m.CreateWarm(ctx, opts)
}

type mockOOMSandbox struct {
	id        string
	destroyed *atomic.Int64
}

func (s *mockOOMSandbox) ID() string                                         { return s.id }
func (s *mockOOMSandbox) RuntimeName() string                                { return "mock-oom" }
func (s *mockOOMSandbox) BindWorkspace(_ context.Context, _, _ string) error { return nil }
func (s *mockOOMSandbox) Kill(_ context.Context) error                       { return nil }
func (s *mockOOMSandbox) MemoryBytes() int64                                 { return 1024 }
func (s *mockOOMSandbox) Destroy(_ context.Context) error                    { s.destroyed.Add(1); return nil }
func (s *mockOOMSandbox) Exec(_ context.Context, _ runtime.ExecRequest) (*runtime.ExecResult, error) {
	return &runtime.ExecResult{
		ExitCode:  137,
		Stderr:    "killed: out of memory",
		OOMKilled: true,
	}, nil
}

func TestOOMReclaimsSandboxAndCountsOOMKill(t *testing.T) {
	mockRT := &mockOOMRuntime{}
	sched, _, auditBuf := newTestScheduler(t, Config{
		WarmPoolTarget: 0,
		MaxSandboxes:   2,
	}, mockRT)

	out, err := sched.Exec(context.Background(), ExecInput{
		UserID:         "u-oom",
		SessionID:      "s-oom",
		ConversationID: "conv-oom",
		RequestID:      "req-oom",
		Command:        "python3 -c 'x = bytearray(10**10)'",
	})
	if err != nil {
		t.Fatalf("Exec OOM: %v", err)
	}
	if !out.OOMKilled || out.ExitCode != 137 {
		t.Fatalf("expected OOMKilled=true ExitCode=137, got %+v", out)
	}
	st := sched.Stats()
	if st.Counters.OOMKills != 1 || st.IdleSandboxes != 0 || st.ActiveSandboxes != 0 {
		t.Fatalf("expected OOM sandbox immediately reclaimed and counted, got %+v", st)
	}
	if mockRT.destroyed.Load() != 1 {
		t.Fatalf("expected Destroy called once on OOM sandbox, got %d", mockRT.destroyed.Load())
	}
	if !strings.Contains(auditBuf.String(), audit.EventExecOOM) {
		t.Fatalf("expected %s in audit log", audit.EventExecOOM)
	}
}

func TestConcurrentSameSessionPipelining(t *testing.T) {
	sched, _, _ := newTestScheduler(t, Config{
		WarmPoolTarget: 1,
		MaxSandboxes:   2,
		MaxQueueDepth:  10,
		QueueTimeout:   5 * time.Second,
	}, nil)

	ctx := context.Background()
	var wg sync.WaitGroup
	ids := make([]string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, err := sched.Exec(ctx, ExecInput{
				UserID:    "u-pipe",
				SessionID: "s-pipe",
				Command:   "sleep 0.05 && echo ok",
			})
			if err != nil {
				t.Errorf("exec %d: %v", idx, err)
				return
			}
			ids[idx] = out.SandboxID
		}(i)
	}
	wg.Wait()

	if ids[0] == "" || ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("expected all 3 pipelined commands on same session to reuse 1 sandbox, got %v", ids)
	}
	if st := sched.Stats(); st.Counters.SessionReuses != 2 {
		t.Fatalf("expected 2 session reuses, got %+v", st.Counters)
	}
}
