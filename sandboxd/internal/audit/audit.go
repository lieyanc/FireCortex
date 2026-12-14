package audit

import (
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"
)

const (
	EventLeaseClaim       = "sandbox_lease_claim"
	EventLeaseReuse       = "sandbox_lease_reuse"
	EventLeaseIdle        = "sandbox_lease_idle"
	EventLeaseReclaim     = "sandbox_lease_reclaim"
	EventLeaseLRUEvict    = "sandbox_lru_eviction"
	EventLeaseRelease     = "sandbox_lease_release"
	EventQueueRejected    = "sandbox_queue_rejected"
	EventQueueTimeout     = "sandbox_queue_timeout"
	EventExecStart        = "sandbox_exec_start"
	EventExecComplete     = "sandbox_exec_complete"
	EventExecTimeout      = "sandbox_exec_timeout"
	EventExecOOM          = "sandbox_exec_oom"
	EventQuotaRejected    = "quota_rejected"
	EventSymlinkRejected  = "symlink_rejected"
	EventWorkspaceMutated = "workspace_mutated"
	EventAuthRejected     = "auth_rejected"
)

const maxAuditCommandLen = 2048

// Event represents a single structured JSON audit record.
type Event struct {
	Timestamp      time.Time      `json:"timestamp"`
	Level          string         `json:"level"`
	Event          string         `json:"event"`
	UserID         string         `json:"user_id"`
	ConversationID string         `json:"conversation_id"`
	RequestID      string         `json:"request_id"`
	SessionID      string         `json:"session_id,omitempty"`
	SandboxID      string         `json:"sandbox_id,omitempty"`
	Runtime        string         `json:"runtime,omitempty"`
	Command        string         `json:"command,omitempty"`
	Path           string         `json:"path,omitempty"`
	ExitCode       *int           `json:"exit_code,omitempty"`
	DurationMS     int64          `json:"duration_ms,omitempty"`
	TimedOut       bool           `json:"timed_out,omitempty"`
	OOMKilled      bool           `json:"oom_killed,omitempty"`
	ErrorCode      string         `json:"error_code,omitempty"`
	Message        string         `json:"message,omitempty"`
	Details        map[string]any `json:"details,omitempty"`
}

// Logger writes newline-delimited JSON audit events in a concurrency-safe manner.
type Logger struct {
	mu      sync.Mutex
	w       io.Writer
	closer  io.Closer
	nowFunc func() time.Time
}

// NewLogger creates an audit logger writing JSON lines to w (defaults to os.Stdout).
func NewLogger(w io.Writer) *Logger {
	if w == nil {
		w = os.Stdout
	}
	return &Logger{
		w:       w,
		nowFunc: func() time.Time { return time.Now().UTC() },
	}
}

// NewFileLogger opens or appends to path for JSON line audit logging.
func NewFileLogger(path string) (*Logger, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	l := NewLogger(f)
	l.closer = f
	return l, nil
}

// Close closes any underlying file opened via NewFileLogger.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closer != nil {
		err := l.closer.Close()
		l.closer = nil
		return err
	}
	return nil
}

// Log emits an audit event as a single JSON line.
func (l *Logger) Log(ev Event) {
	if l == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = l.nowFunc()
	}
	if ev.Level == "" {
		ev.Level = "info"
	}
	if len(ev.Command) > maxAuditCommandLen {
		ev.Command = ev.Command[:maxAuditCommandLen] + "...[truncated]"
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	data = append(data, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(data)
}

// IntPtr returns a pointer to v for optional integer audit fields such as exit codes.
func IntPtr(v int) *int {
	return &v
}
