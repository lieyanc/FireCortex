package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
	wsfs "github.com/lieyanc/FireCortex/sandboxd/internal/fs"
	"github.com/lieyanc/FireCortex/sandboxd/internal/runtime"
)

var (
	ErrQueueFull        = errors.New("sandbox wait queue is full")
	ErrQueueTimeout     = errors.New("timed out waiting for available sandbox slot")
	ErrSchedulerStopped = errors.New("sandbox scheduler is shutting down")
	ErrInvalidRequest   = errors.New("invalid sandbox execution request")
)

// SandboxState represents a sandbox's position in the §5.2 lifecycle state machine.
type SandboxState string

const (
	StateWarm      SandboxState = "Warm"
	StateActive    SandboxState = "Active"
	StateIdle      SandboxState = "Idle"
	StateReclaimed SandboxState = "Reclaimed"
)

// Config configures the Sandbox Pool Scheduler.
type Config struct {
	DataDir            string
	WarmPoolTarget     int
	MaxSandboxes       int
	MaxQueueDepth      int
	IdleTTL            time.Duration
	ActiveHoldDuration time.Duration // optional hold in Active before moving to Idle (0 = immediate Idle on exec end)
	QueueTimeout       time.Duration
	DefaultTimeout     time.Duration
	ReapInterval       time.Duration
	Limits             runtime.ResourceLimits
}

// Normalize applies production defaults to unset Config fields.
func (c Config) Normalize() Config {
	if c.WarmPoolTarget < 0 {
		c.WarmPoolTarget = 0
	}
	if c.MaxSandboxes <= 0 {
		c.MaxSandboxes = 60
	}
	if c.MaxQueueDepth <= 0 {
		c.MaxQueueDepth = 100
	}
	if c.IdleTTL <= 0 {
		c.IdleTTL = 3 * time.Minute
	}
	if c.QueueTimeout <= 0 {
		c.QueueTimeout = 30 * time.Second
	}
	if c.DefaultTimeout <= 0 {
		c.DefaultTimeout = 60 * time.Second
	}
	if c.ReapInterval <= 0 {
		interval := c.IdleTTL / 4
		if interval > 5*time.Second {
			interval = 5 * time.Second
		}
		if interval < 20*time.Millisecond {
			interval = 20 * time.Millisecond
		}
		c.ReapInterval = interval
	}
	c.Limits = c.Limits.Normalize()
	if c.Limits.DefaultTimeout <= 0 {
		c.Limits.DefaultTimeout = c.DefaultTimeout
	}
	return c
}

// ExecInput is the input to Scheduler.Exec and Scheduler.ExecStream.
type ExecInput struct {
	UserID         string
	SessionID      string
	ConversationID string
	RequestID      string
	Command        string
	Workdir        string
	Env            map[string]string
	TimeoutMS      int64
}

// StreamCallbacks receives real-time streaming updates during ExecStream.
type StreamCallbacks struct {
	OnStarted func(sandboxID string, reused bool)
	OnStdout  func(chunk string)
	OnStderr  func(chunk string)
}

// ExecOutput matches the Wire Contract v1 response for POST /v1/sandboxes/exec and SSE result event.
type ExecOutput struct {
	SandboxID        string                 `json:"sandboxId"`
	ExitCode         int                    `json:"exitCode"`
	Stdout           string                 `json:"stdout"`
	Stderr           string                 `json:"stderr"`
	StdoutTruncated  bool                   `json:"stdoutTruncated"`
	StderrTruncated  bool                   `json:"stderrTruncated"`
	DurationMS       int64                  `json:"durationMs"`
	TimedOut         bool                   `json:"timedOut"`
	OOMKilled        bool                   `json:"oomKilled"`
	ResourceUsage    runtime.ResourceUsage  `json:"resourceUsage"`
	ChangedArtifacts []wsfs.ChangedArtifact `json:"changedArtifacts"`
}

// Counters matches the Wire Contract v1 counters object in GET /v1/stats.
type Counters struct {
	TotalExecs        int64 `json:"totalExecs"`
	WarmHits          int64 `json:"warmHits"`
	ColdStarts        int64 `json:"coldStarts"`
	SessionReuses     int64 `json:"sessionReuses"`
	LRUEvictions      int64 `json:"lruEvictions"`
	Timeouts          int64 `json:"timeouts"`
	OOMKills          int64 `json:"oomKills"`
	QuotaRejections   int64 `json:"quotaRejections"`
	SymlinkRejections int64 `json:"symlinkRejections"`
}

// Stats matches the Wire Contract v1 response for GET /v1/stats.
type Stats struct {
	Runtime          string   `json:"runtime"`
	WarmPoolCount    int      `json:"warmPoolCount"`
	WarmPoolTarget   int      `json:"warmPoolTarget"`
	ActiveSandboxes  int      `json:"activeSandboxes"`
	IdleSandboxes    int      `json:"idleSandboxes"`
	MaxSandboxes     int      `json:"maxSandboxes"`
	QueueDepth       int      `json:"queueDepth"`
	MaxQueueDepth    int      `json:"maxQueueDepth"`
	DiskUsedBytes    int64    `json:"diskUsedBytes"`
	DiskTotalBytes   int64    `json:"diskTotalBytes"`
	MemoryUsedBytes  int64    `json:"memoryUsedBytes"`
	MemoryTotalBytes int64    `json:"memoryTotalBytes"`
	Counters         Counters `json:"counters"`
}

type sessionKey struct {
	userID    string
	sessionID string
}

type lease struct {
	key              sessionKey
	sandboxID        string
	sbx              runtime.Sandbox
	state            SandboxState
	creating         bool
	executing        bool
	reclaimRequested bool
	cancelExec       context.CancelFunc
	createdAt        time.Time
	lastUsedAt       time.Time
	idleSince        time.Time
	pendingSameSess  int
}

type waiter struct {
	key    sessionKey
	notify chan struct{}
}

// Scheduler implements the §5.2 sandbox lifecycle state machine:
// Warm pool -> Active claim/reuse -> Idle -> TTL/LRU Reclaimed, with per-user fairness
// (max 1 active sandbox per user) and a bounded wait queue.
type Scheduler struct {
	cfg   Config
	rt    runtime.Runtime
	fsSvc *wsfs.Service
	audit *audit.Logger

	mu           sync.Mutex
	warmPool     []runtime.Sandbox
	leases       map[sessionKey]*lease
	activeByUser map[string]int
	waiters      []*waiter
	stopped      bool

	replenishCh chan struct{}
	warmReadyCh chan struct{}
	shutdownCh  chan struct{}
	bgCancel    context.CancelFunc
	bgWG        sync.WaitGroup
	shutOnce    sync.Once

	totalExecs    atomic.Int64
	warmHits      atomic.Int64
	coldStarts    atomic.Int64
	sessionReuses atomic.Int64
	lruEvictions  atomic.Int64
	timeouts      atomic.Int64
	oomKills      atomic.Int64
}

// New creates and starts a Sandbox Pool Scheduler.
func New(cfg Config, rt runtime.Runtime, fsSvc *wsfs.Service, auditLogger *audit.Logger) *Scheduler {
	cfg = cfg.Normalize()
	bgCtx, bgCancel := context.WithCancel(context.Background())

	s := &Scheduler{
		cfg:          cfg,
		rt:           rt,
		fsSvc:        fsSvc,
		audit:        auditLogger,
		warmPool:     make([]runtime.Sandbox, 0, cfg.WarmPoolTarget),
		leases:       make(map[sessionKey]*lease),
		activeByUser: make(map[string]int),
		waiters:      make([]*waiter, 0),
		replenishCh:  make(chan struct{}, 1),
		warmReadyCh:  make(chan struct{}, 1),
		shutdownCh:   make(chan struct{}),
		bgCancel:     bgCancel,
	}

	if cfg.WarmPoolTarget > 0 {
		s.bgWG.Add(1)
		go s.warmPoolLoop(bgCtx)
		s.triggerReplenish()
	}

	s.bgWG.Add(1)
	go s.reapLoop(bgCtx)

	return s
}

// WaitWarmPoolReady waits until the warm pool reaches its target count or ctx expires.
func (s *Scheduler) WaitWarmPoolReady(ctx context.Context) error {
	if s.cfg.WarmPoolTarget <= 0 {
		return nil
	}
	for {
		s.mu.Lock()
		ready := len(s.warmPool) >= s.cfg.WarmPoolTarget || s.stopped
		s.mu.Unlock()
		if ready {
			return nil
		}
		select {
		case <-s.warmReadyCh:
		case <-s.shutdownCh:
			return ErrSchedulerStopped
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Scheduler) triggerReplenish() {
	select {
	case s.replenishCh <- struct{}{}:
	default:
	}
}

func (s *Scheduler) warmPoolLoop(ctx context.Context) {
	defer s.bgWG.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		s.replenishOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.replenishCh:
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) replenishOnce(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		stopped := s.stopped
		deficit := s.cfg.WarmPoolTarget - len(s.warmPool)
		s.mu.Unlock()
		if stopped || deficit <= 0 {
			select {
			case s.warmReadyCh <- struct{}{}:
			default:
			}
			return
		}

		sbxID := newSandboxID()
		sbx, err := s.rt.CreateWarm(ctx, runtime.CreateOptions{
			SandboxID: sbxID,
			Limits:    s.cfg.Limits,
		})
		if err != nil {
			// Avoid hot spinning if runtime cannot create warm containers right now.
			select {
			case <-ctx.Done():
			case <-time.After(250 * time.Millisecond):
			}
			return
		}

		s.mu.Lock()
		if s.stopped || len(s.warmPool) >= s.cfg.WarmPoolTarget {
			s.mu.Unlock()
			destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = sbx.Destroy(destroyCtx)
			cancel()
			return
		}
		s.warmPool = append(s.warmPool, sbx)
		reachedTarget := len(s.warmPool) >= s.cfg.WarmPoolTarget
		s.mu.Unlock()

		if reachedTarget {
			select {
			case s.warmReadyCh <- struct{}{}:
			default:
			}
		}
	}
}

func (s *Scheduler) reapLoop(ctx context.Context) {
	defer s.bgWG.Done()
	ticker := time.NewTicker(s.cfg.ReapInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.reapExpired()
		}
	}
}

func (s *Scheduler) reapExpired() {
	now := time.Now()
	var toDestroy []struct {
		key sessionKey
		sbx runtime.Sandbox
		id  string
	}

	s.mu.Lock()
	for key, l := range s.leases {
		if l.creating || l.executing {
			continue
		}
		if l.state == StateActive && now.Sub(l.lastUsedAt) >= s.cfg.ActiveHoldDuration {
			if s.cfg.ActiveHoldDuration > 0 || !s.hasWaiterForKeyLocked(key) {
				l.state = StateIdle
				l.idleSince = now
				s.decrementActiveUserLocked(key.userID)
				s.audit.Log(audit.Event{
					Level:     "info",
					Event:     audit.EventLeaseIdle,
					UserID:    key.userID,
					SessionID: key.sessionID,
					SandboxID: l.sandboxID,
					Runtime:   s.rt.Name(),
				})
				s.notifyWaitersLocked()
			}
		}
		if l.state == StateIdle && now.Sub(l.idleSince) >= s.cfg.IdleTTL {
			delete(s.leases, key)
			l.state = StateReclaimed
			if l.sbx != nil {
				toDestroy = append(toDestroy, struct {
					key sessionKey
					sbx runtime.Sandbox
					id  string
				}{key: key, sbx: l.sbx, id: l.sandboxID})
			}
			s.notifyWaitersLocked()
		}
	}
	s.mu.Unlock()

	for _, item := range toDestroy {
		destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = item.sbx.Destroy(destroyCtx)
		cancel()
		s.audit.Log(audit.Event{
			Level:     "info",
			Event:     audit.EventLeaseReclaim,
			UserID:    item.key.userID,
			SessionID: item.key.sessionID,
			SandboxID: item.id,
			Runtime:   s.rt.Name(),
			Message:   "idle TTL expired",
		})
	}
}

// Exec runs a command synchronously in a sandbox leased for (userId, sessionId).
func (s *Scheduler) Exec(ctx context.Context, in ExecInput) (*ExecOutput, error) {
	return s.ExecStream(ctx, in, StreamCallbacks{})
}

// ExecStream runs a command with real-time stdout/stderr streaming and cancellation/SIGKILL support.
func (s *Scheduler) ExecStream(ctx context.Context, in ExecInput, cb StreamCallbacks) (*ExecOutput, error) {
	if err := wsfs.ValidateUserID(in.UserID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.SessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(in.Command) == "" {
		return nil, fmt.Errorf("%w: command is required", ErrInvalidRequest)
	}

	auditCtx := wsfs.WithAuditMeta(ctx, wsfs.AuditMeta{
		ConversationID: in.ConversationID,
		RequestID:      in.RequestID,
	})

	// Ensure user workspace exists, enforce pre-exec hard quota check, and validate workdir via os.OpenRoot.
	wsDir, err := s.fsSvc.EnsureWorkspace(in.UserID)
	if err != nil {
		return nil, err
	}
	if err := s.fsSvc.CheckQuotaAvailable(auditCtx, in.UserID); err != nil {
		return nil, err
	}
	normalizedWorkdir, err := s.fsSvc.ValidateWorkdir(auditCtx, in.UserID, in.Workdir)
	if err != nil {
		return nil, err
	}

	l, reused, err := s.acquireLease(ctx, in, wsDir)
	if err != nil {
		return nil, err
	}

	s.totalExecs.Add(1)
	if cb.OnStarted != nil {
		cb.OnStarted(l.sandboxID, reused)
	}

	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventExecStart,
		UserID:         in.UserID,
		SessionID:      in.SessionID,
		ConversationID: in.ConversationID,
		RequestID:      in.RequestID,
		SandboxID:      l.sandboxID,
		Runtime:        s.rt.Name(),
		Command:        in.Command,
		Details: map[string]any{
			"reused":  reused,
			"workdir": normalizedWorkdir,
		},
	})

	beforeSnap, _ := s.fsSvc.Snapshot(in.UserID)

	timeout := s.cfg.DefaultTimeout
	if in.TimeoutMS > 0 {
		timeout = time.Duration(in.TimeoutMS) * time.Millisecond
	}

	execCtx, cancelExec := context.WithCancel(ctx)
	s.mu.Lock()
	l.cancelExec = cancelExec
	if l.reclaimRequested {
		s.mu.Unlock()
		cancelExec()
		s.finishLease(l, true, "released before execution", in)
		return nil, context.Canceled
	}
	sbx := l.sbx
	s.mu.Unlock()

	execReq := runtime.ExecRequest{
		Command: in.Command,
		Workdir: normalizedWorkdir,
		Env:     in.Env,
		Timeout: timeout,
	}
	if cb.OnStdout != nil {
		execReq.OnStdout = func(chunk []byte) {
			cb.OnStdout(string(chunk))
		}
	}
	if cb.OnStderr != nil {
		execReq.OnStderr = func(chunk []byte) {
			cb.OnStderr(string(chunk))
		}
	}

	res, execErr := sbx.Exec(execCtx, execReq)
	cancelExec()

	afterSnap, _ := s.fsSvc.Snapshot(in.UserID)
	_, _ = s.fsSvc.ReconcileQuota(in.UserID)
	changed := wsfs.DiffSnapshots(beforeSnap, afterSnap)

	if execErr != nil {
		s.finishLease(l, true, "execution error", in)
		return nil, execErr
	}

	reclaim := false
	reclaimReason := ""
	if res.OOMKilled {
		s.oomKills.Add(1)
		reclaim = true
		reclaimReason = "oom_killed"
		s.audit.Log(audit.Event{
			Level:          "warn",
			Event:          audit.EventExecOOM,
			UserID:         in.UserID,
			SessionID:      in.SessionID,
			ConversationID: in.ConversationID,
			RequestID:      in.RequestID,
			SandboxID:      l.sandboxID,
			Runtime:        s.rt.Name(),
			Command:        in.Command,
			ExitCode:       audit.IntPtr(res.ExitCode),
			DurationMS:     res.DurationMS,
			OOMKilled:      true,
		})
	}
	if res.TimedOut {
		s.timeouts.Add(1)
		reclaim = true
		reclaimReason = "timed_out"
		s.audit.Log(audit.Event{
			Level:          "warn",
			Event:          audit.EventExecTimeout,
			UserID:         in.UserID,
			SessionID:      in.SessionID,
			ConversationID: in.ConversationID,
			RequestID:      in.RequestID,
			SandboxID:      l.sandboxID,
			Runtime:        s.rt.Name(),
			Command:        in.Command,
			ExitCode:       audit.IntPtr(res.ExitCode),
			DurationMS:     res.DurationMS,
			TimedOut:       true,
		})
	}
	if ctx.Err() != nil {
		reclaim = true
		reclaimReason = "client_canceled"
	}

	s.finishLease(l, reclaim, reclaimReason, in)

	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventExecComplete,
		UserID:         in.UserID,
		SessionID:      in.SessionID,
		ConversationID: in.ConversationID,
		RequestID:      in.RequestID,
		SandboxID:      l.sandboxID,
		Runtime:        s.rt.Name(),
		Command:        in.Command,
		ExitCode:       audit.IntPtr(res.ExitCode),
		DurationMS:     res.DurationMS,
		TimedOut:       res.TimedOut,
		OOMKilled:      res.OOMKilled,
		Details: map[string]any{
			"changedArtifacts": len(changed),
			"cpuTimeMs":        res.ResourceUsage.CPUTimeMS,
			"peakMemoryBytes":  res.ResourceUsage.PeakMemoryBytes,
		},
	})

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	return &ExecOutput{
		SandboxID:        l.sandboxID,
		ExitCode:         res.ExitCode,
		Stdout:           res.Stdout,
		Stderr:           res.Stderr,
		StdoutTruncated:  res.StdoutTruncated,
		StderrTruncated:  res.StderrTruncated,
		DurationMS:       res.DurationMS,
		TimedOut:         res.TimedOut,
		OOMKilled:        res.OOMKilled,
		ResourceUsage:    res.ResourceUsage,
		ChangedArtifacts: changed,
	}, nil
}

type acquirePlan struct {
	lease      *lease
	reused     bool
	warmSbx    runtime.Sandbox
	evictedSbx runtime.Sandbox
	evictedKey sessionKey
	evictedID  string
	needsBind  bool
	needsCold  bool
}

func (s *Scheduler) acquireLease(ctx context.Context, in ExecInput, wsDir string) (*lease, bool, error) {
	key := sessionKey{userID: in.UserID, sessionID: in.SessionID}

	var w *waiter
	var queueTimer *time.Timer
	defer func() {
		if queueTimer != nil {
			queueTimer.Stop()
		}
		if w != nil {
			s.mu.Lock()
			s.removeWaiterLocked(w)
			s.mu.Unlock()
		}
	}()

	for {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return nil, false, ErrSchedulerStopped
		}

		plan, ok := s.tryAcquireLocked(key)
		if ok {
			if w != nil {
				s.removeWaiterLocked(w)
				w = nil
			}
			s.mu.Unlock()
			return s.finalizeAcquire(ctx, in, wsDir, plan)
		}

		// Register into bounded wait queue on first miss.
		if w == nil {
			if len(s.waiters) >= s.cfg.MaxQueueDepth {
				s.mu.Unlock()
				s.audit.Log(audit.Event{
					Level:          "warn",
					Event:          audit.EventQueueRejected,
					UserID:         in.UserID,
					SessionID:      in.SessionID,
					ConversationID: in.ConversationID,
					RequestID:      in.RequestID,
					ErrorCode:      "queue_full",
					Message:        "sandbox wait queue full",
				})
				return nil, false, ErrQueueFull
			}
			w = &waiter{
				key:    key,
				notify: make(chan struct{}, 1),
			}
			s.waiters = append(s.waiters, w)
			queueTimer = time.NewTimer(s.cfg.QueueTimeout)
		}
		s.mu.Unlock()

		select {
		case <-w.notify:
			continue
		case <-queueTimer.C:
			s.audit.Log(audit.Event{
				Level:          "warn",
				Event:          audit.EventQueueTimeout,
				UserID:         in.UserID,
				SessionID:      in.SessionID,
				ConversationID: in.ConversationID,
				RequestID:      in.RequestID,
				ErrorCode:      "queue_timeout",
				Message:        "timed out waiting for sandbox slot",
			})
			return nil, false, ErrQueueTimeout
		case <-s.shutdownCh:
			return nil, false, ErrSchedulerStopped
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

func (s *Scheduler) tryAcquireLocked(key sessionKey) (acquirePlan, bool) {
	now := time.Now()

	// 1. Check existing lease for the exact (userID, sessionID).
	if existing, ok := s.leases[key]; ok {
		if existing.creating || existing.executing || existing.reclaimRequested {
			// Same session is busy: wait for current command to complete.
			return acquirePlan{}, false
		}
		if existing.state == StateIdle {
			// Fairness: ensure this user has no other active sandbox simultaneously.
			if s.activeByUser[key.userID] >= 1 {
				return acquirePlan{}, false
			}
			existing.state = StateActive
			s.activeByUser[key.userID]++
		}
		existing.executing = true
		existing.lastUsedAt = now
		return acquirePlan{
			lease:  existing,
			reused: true,
		}, true
	}

	// 2. Fair scheduling: max 1 active sandbox per user.
	if s.activeByUser[key.userID] >= 1 {
		return acquirePlan{}, false
	}

	// 3. Global capacity check: evict LRU Idle sandbox if all slots are occupied.
	var plan acquirePlan
	if len(s.leases) >= s.cfg.MaxSandboxes {
		victimKey, victim := s.findLRUIdleLocked()
		if victim == nil {
			// All slots are actively executing; must queue.
			return acquirePlan{}, false
		}
		delete(s.leases, victimKey)
		victim.state = StateReclaimed
		plan.evictedSbx = victim.sbx
		plan.evictedKey = victimKey
		plan.evictedID = victim.sandboxID
		s.lruEvictions.Add(1)
	}

	// 4. Claim a pre-warmed sandbox if available, otherwise cold-start.
	var sbxID string
	if len(s.warmPool) > 0 {
		plan.warmSbx = s.warmPool[0]
		s.warmPool = s.warmPool[1:]
		sbxID = plan.warmSbx.ID()
		plan.needsBind = true
	} else {
		sbxID = newSandboxID()
		plan.needsCold = true
	}

	l := &lease{
		key:        key,
		sandboxID:  sbxID,
		sbx:        plan.warmSbx,
		state:      StateActive,
		creating:   true,
		executing:  true,
		createdAt:  now,
		lastUsedAt: now,
	}
	s.leases[key] = l
	s.activeByUser[key.userID]++
	plan.lease = l
	return plan, true
}

func (s *Scheduler) finalizeAcquire(ctx context.Context, in ExecInput, wsDir string, plan acquirePlan) (*lease, bool, error) {
	if plan.evictedSbx != nil {
		destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = plan.evictedSbx.Destroy(destroyCtx)
		cancel()
		s.audit.Log(audit.Event{
			Level:          "info",
			Event:          audit.EventLeaseLRUEvict,
			UserID:         plan.evictedKey.userID,
			SessionID:      plan.evictedKey.sessionID,
			ConversationID: in.ConversationID,
			RequestID:      in.RequestID,
			SandboxID:      plan.evictedID,
			Runtime:        s.rt.Name(),
			Message:        "evicted idle sandbox via LRU for slot pressure",
		})
	}

	if plan.reused {
		s.sessionReuses.Add(1)
		s.audit.Log(audit.Event{
			Level:          "info",
			Event:          audit.EventLeaseReuse,
			UserID:         in.UserID,
			SessionID:      in.SessionID,
			ConversationID: in.ConversationID,
			RequestID:      in.RequestID,
			SandboxID:      plan.lease.sandboxID,
			Runtime:        s.rt.Name(),
		})
		return plan.lease, true, nil
	}

	var sbx runtime.Sandbox
	var err error
	if plan.needsBind {
		sbx = plan.warmSbx
		err = sbx.BindWorkspace(ctx, in.UserID, wsDir)
		s.triggerReplenish()
		if err == nil {
			s.warmHits.Add(1)
		} else {
			destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = sbx.Destroy(destroyCtx)
			cancel()
		}
	} else if plan.needsCold {
		sbx, err = s.rt.CreateBound(ctx, runtime.CreateOptions{
			SandboxID:    plan.lease.sandboxID,
			UserID:       in.UserID,
			WorkspaceDir: wsDir,
			Limits:       s.cfg.Limits,
		})
		if err == nil {
			s.coldStarts.Add(1)
		}
	}

	if err != nil {
		s.mu.Lock()
		if cur, ok := s.leases[plan.lease.key]; ok && cur == plan.lease {
			delete(s.leases, plan.lease.key)
		}
		s.decrementActiveUserLocked(plan.lease.key.userID)
		s.notifyWaitersLocked()
		s.mu.Unlock()
		return nil, false, err
	}

	s.mu.Lock()
	plan.lease.sbx = sbx
	plan.lease.creating = false
	reclaimNow := plan.lease.reclaimRequested || s.stopped
	if reclaimNow {
		if cur, ok := s.leases[plan.lease.key]; ok && cur == plan.lease {
			delete(s.leases, plan.lease.key)
		}
		plan.lease.state = StateReclaimed
		plan.lease.executing = false
		s.decrementActiveUserLocked(plan.lease.key.userID)
		s.notifyWaitersLocked()
		s.mu.Unlock()
		destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sbx.Destroy(destroyCtx)
		cancel()
		return nil, false, ErrSchedulerStopped
	}
	s.mu.Unlock()

	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventLeaseClaim,
		UserID:         in.UserID,
		SessionID:      in.SessionID,
		ConversationID: in.ConversationID,
		RequestID:      in.RequestID,
		SandboxID:      plan.lease.sandboxID,
		Runtime:        s.rt.Name(),
		Details: map[string]any{
			"warmHit": plan.needsBind,
		},
	})
	return plan.lease, false, nil
}

func (s *Scheduler) finishLease(l *lease, reclaim bool, reason string, in ExecInput) {
	now := time.Now()
	var sbxToDestroy runtime.Sandbox

	s.mu.Lock()
	l.executing = false
	l.cancelExec = nil
	l.lastUsedAt = now

	shouldReclaim := reclaim || l.reclaimRequested || s.stopped
	if shouldReclaim {
		if cur, ok := s.leases[l.key]; ok && cur == l {
			delete(s.leases, l.key)
		}
		if l.state == StateActive {
			s.decrementActiveUserLocked(l.key.userID)
		}
		l.state = StateReclaimed
		sbxToDestroy = l.sbx
		s.notifyWaitersLocked()
	} else {
		// If another command for the exact same session is already waiting, stay Active -> Active;
		// otherwise if ActiveHoldDuration == 0, transition immediately Active -> Idle.
		hasSameSessionWaiter := false
		for _, w := range s.waiters {
			if w.key == l.key {
				hasSameSessionWaiter = true
				break
			}
		}
		if hasSameSessionWaiter || s.cfg.ActiveHoldDuration > 0 {
			l.state = StateActive
		} else {
			l.state = StateIdle
			l.idleSince = now
			s.decrementActiveUserLocked(l.key.userID)
			s.audit.Log(audit.Event{
				Level:          "info",
				Event:          audit.EventLeaseIdle,
				UserID:         l.key.userID,
				SessionID:      l.key.sessionID,
				ConversationID: in.ConversationID,
				RequestID:      in.RequestID,
				SandboxID:      l.sandboxID,
				Runtime:        s.rt.Name(),
			})
		}
		s.notifyWaitersLocked()
	}
	s.mu.Unlock()

	if sbxToDestroy != nil {
		destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sbxToDestroy.Destroy(destroyCtx)
		cancel()
		s.audit.Log(audit.Event{
			Level:          "info",
			Event:          audit.EventLeaseReclaim,
			UserID:         l.key.userID,
			SessionID:      l.key.sessionID,
			ConversationID: in.ConversationID,
			RequestID:      in.RequestID,
			SandboxID:      l.sandboxID,
			Runtime:        s.rt.Name(),
			Message:        reason,
		})
	}
}

// ReleaseSession explicitly reclaims the sandbox bound to (userID, sessionID),
// leaving all persistent user workspace files untouched.
func (s *Scheduler) ReleaseSession(ctx context.Context, userID, sessionID string) (bool, error) {
	if err := wsfs.ValidateUserID(userID); err != nil {
		return false, err
	}
	if strings.TrimSpace(sessionID) == "" {
		return false, fmt.Errorf("%w: sessionId is required", ErrInvalidRequest)
	}
	key := sessionKey{userID: userID, sessionID: sessionID}

	var sbxToDestroy runtime.Sandbox
	var sbxToKill runtime.Sandbox
	var cancelExec context.CancelFunc
	var sbxID string

	s.mu.Lock()
	l, exists := s.leases[key]
	if !exists {
		s.mu.Unlock()
		return false, nil
	}
	sbxID = l.sandboxID
	if l.creating || l.executing {
		l.reclaimRequested = true
		cancelExec = l.cancelExec
		sbxToKill = l.sbx
		s.mu.Unlock()
		if cancelExec != nil {
			cancelExec()
		}
		if sbxToKill != nil {
			_ = sbxToKill.Kill(ctx)
		}
	} else {
		delete(s.leases, key)
		if l.state == StateActive {
			s.decrementActiveUserLocked(userID)
		}
		l.state = StateReclaimed
		sbxToDestroy = l.sbx
		s.notifyWaitersLocked()
		s.mu.Unlock()
		if sbxToDestroy != nil {
			_ = sbxToDestroy.Destroy(ctx)
		}
	}

	s.audit.Log(audit.Event{
		Level:     "info",
		Event:     audit.EventLeaseRelease,
		UserID:    userID,
		SessionID: sessionID,
		SandboxID: sbxID,
		Runtime:   s.rt.Name(),
	})
	return true, nil
}

// Stats returns live scheduler capacity, pool state, host disk/memory watermarks, and counters.
func (s *Scheduler) Stats() Stats {
	s.mu.Lock()
	warmCount := len(s.warmPool)
	activeCount := 0
	idleCount := 0
	var sandboxMem int64
	for _, l := range s.leases {
		switch l.state {
		case StateActive:
			activeCount++
		case StateIdle:
			idleCount++
		}
		if l.sbx != nil {
			sandboxMem += l.sbx.MemoryBytes()
		}
	}
	queueDepth := len(s.waiters)
	s.mu.Unlock()

	diskUsed, diskTotal := readDiskUsage(s.cfg.DataDir)
	memUsed, memTotal := readMemoryUsage(sandboxMem)
	quotaRej, symlinkRej := s.fsSvc.Counters()

	return Stats{
		Runtime:          s.rt.Name(),
		WarmPoolCount:    warmCount,
		WarmPoolTarget:   s.cfg.WarmPoolTarget,
		ActiveSandboxes:  activeCount,
		IdleSandboxes:    idleCount,
		MaxSandboxes:     s.cfg.MaxSandboxes,
		QueueDepth:       queueDepth,
		MaxQueueDepth:    s.cfg.MaxQueueDepth,
		DiskUsedBytes:    diskUsed,
		DiskTotalBytes:   diskTotal,
		MemoryUsedBytes:  memUsed,
		MemoryTotalBytes: memTotal,
		Counters: Counters{
			TotalExecs:        s.totalExecs.Load(),
			WarmHits:          s.warmHits.Load(),
			ColdStarts:        s.coldStarts.Load(),
			SessionReuses:     s.sessionReuses.Load(),
			LRUEvictions:      s.lruEvictions.Load(),
			Timeouts:          s.timeouts.Load(),
			OOMKills:          s.oomKills.Load(),
			QuotaRejections:   quotaRej,
			SymlinkRejections: symlinkRej,
		},
	}
}

// Shutdown gracefully stops background workers, cancels running commands, and reclaims all
// active, idle, and pre-warmed sandboxes.
func (s *Scheduler) Shutdown(ctx context.Context) error {
	s.shutOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		close(s.shutdownCh)
		s.notifyWaitersLocked()
		s.mu.Unlock()

		s.bgCancel()
	})

	// Wait for background warm pool & reaper goroutines to exit.
	bgDone := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
	case <-ctx.Done():
	}

	var toDestroy []runtime.Sandbox
	var toKill []runtime.Sandbox
	var cancels []context.CancelFunc

	s.mu.Lock()
	toDestroy = append(toDestroy, s.warmPool...)
	s.warmPool = nil
	for key, l := range s.leases {
		l.reclaimRequested = true
		if l.cancelExec != nil {
			cancels = append(cancels, l.cancelExec)
		}
		if l.executing || l.creating {
			if l.sbx != nil {
				toKill = append(toKill, l.sbx)
			}
		} else {
			delete(s.leases, key)
			if l.state == StateActive {
				s.decrementActiveUserLocked(key.userID)
			}
			l.state = StateReclaimed
			if l.sbx != nil {
				toDestroy = append(toDestroy, l.sbx)
			}
		}
	}
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, sbx := range toKill {
		_ = sbx.Kill(ctx)
	}
	for _, sbx := range toDestroy {
		_ = sbx.Destroy(ctx)
	}
	return nil
}

func (s *Scheduler) findLRUIdleLocked() (sessionKey, *lease) {
	var oldestKey sessionKey
	var oldest *lease
	for k, l := range s.leases {
		if l.state != StateIdle || l.creating || l.executing || l.reclaimRequested {
			continue
		}
		if oldest == nil || l.lastUsedAt.Before(oldest.lastUsedAt) {
			oldest = l
			oldestKey = k
		}
	}
	return oldestKey, oldest
}

func (s *Scheduler) decrementActiveUserLocked(userID string) {
	if s.activeByUser[userID] <= 1 {
		delete(s.activeByUser, userID)
		return
	}
	s.activeByUser[userID]--
}

func (s *Scheduler) notifyWaitersLocked() {
	for _, w := range s.waiters {
		select {
		case w.notify <- struct{}{}:
		default:
		}
	}
}

func (s *Scheduler) hasWaiterForKeyLocked(key sessionKey) bool {
	for _, w := range s.waiters {
		if w.key == key {
			return true
		}
	}
	return false
}

func (s *Scheduler) removeWaiterLocked(target *waiter) {
	removed := false
	for i, w := range s.waiters {
		if w == target {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			removed = true
			break
		}
	}
	if !removed || s.cfg.ActiveHoldDuration > 0 {
		return
	}
	if l, ok := s.leases[target.key]; ok && l.state == StateActive && !l.creating && !l.executing && !s.hasWaiterForKeyLocked(target.key) {
		l.state = StateIdle
		l.idleSince = time.Now()
		s.decrementActiveUserLocked(target.key.userID)
		s.notifyWaitersLocked()
	}
}

func newSandboxID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sbx-" + hex.EncodeToString(b[:])
}
