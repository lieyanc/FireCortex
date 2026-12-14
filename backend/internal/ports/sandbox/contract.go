// Package sandbox 定义按需断网 Shell 沙箱执行的出站端口契约。
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const (
	StreamEventStarted = "started"
	StreamEventStdout  = "stdout"
	StreamEventStderr  = "stderr"
	StreamEventResult  = "result"
	StreamEventError   = "error"
)

var (
	// ErrInvalidRequest 表示沙箱执行请求参数非法。
	ErrInvalidRequest = errors.New("sandbox invalid request")
	// ErrForbiddenPath 表示工作目录或符号链接越界被拒绝。
	ErrForbiddenPath = errors.New("sandbox path forbidden")
	// ErrQuotaExceeded 表示用户工作区或沙箱配额超限。
	ErrQuotaExceeded = errors.New("sandbox quota exceeded")
	// ErrQueueFull 表示沙箱等待队列已满。
	ErrQueueFull = errors.New("sandbox queue full")
	// ErrQueueTimeout 表示等待空闲沙箱槽位超时。
	ErrQueueTimeout = errors.New("sandbox queue timeout")
	// ErrUnavailable 表示 sandboxd 服务不可用。
	ErrUnavailable = errors.New("sandbox service unavailable")
)

// Error 包装底层 sandboxd 执行错误，同时保留哨兵语义和远端错误码。
type Error struct {
	Sentinel   error
	StatusCode int
	Code       string
	Message    string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		if strings.TrimSpace(e.Code) != "" {
			return fmt.Sprintf("sandbox error (%s): %s", e.Code, e.Message)
		}
		return e.Message
	}
	if e.Sentinel != nil {
		return e.Sentinel.Error()
	}
	return fmt.Sprintf("sandbox error (status=%d)", e.StatusCode)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Sentinel
}

// ExecRequest 定义单次沙箱命令执行请求。
type ExecRequest struct {
	UserID         uint
	SessionID      string
	ConversationID string
	RequestID      string
	Command        string
	Workdir        string
	Env            map[string]string
	TimeoutMS      int64
}

// ResourceUsage 记录单次命令执行的资源消耗。
type ResourceUsage struct {
	CPUTimeMS       int64
	PeakMemoryBytes int64
}

// ChangedArtifact 描述命令执行前后用户工作区的文件变更摘要。
type ChangedArtifact struct {
	Path   string
	Action string
	Size   int64
}

// ExecResponse 表示命令执行完成后的结构化结果。
type ExecResponse struct {
	SandboxID        string
	ExitCode         int
	Stdout           string
	Stderr           string
	StdoutTruncated  bool
	StderrTruncated  bool
	DurationMS       int64
	TimedOut         bool
	OOMKilled        bool
	ResourceUsage    ResourceUsage
	ChangedArtifacts []ChangedArtifact
}

// StreamEvent 表示 ExecStream 的增量 SSE 事件。
type StreamEvent struct {
	Type         string
	SandboxID    string
	Reused       bool
	Chunk        string
	Result       *ExecResponse
	ErrorCode    string
	ErrorMessage string
}

// StatsCounters 记录 sandboxd 累计运行指标。
type StatsCounters struct {
	TotalExecs        int64
	WarmHits          int64
	ColdStarts        int64
	SessionReuses     int64
	LRUEvictions      int64
	Timeouts          int64
	OOMKills          int64
	QuotaRejections   int64
	SymlinkRejections int64
}

// Stats 表示 sandboxd 健康与容量水位快照。
type Stats struct {
	Runtime          string
	WarmPoolCount    int
	WarmPoolTarget   int
	ActiveSandboxes  int
	IdleSandboxes    int
	MaxSandboxes     int
	QueueDepth       int
	MaxQueueDepth    int
	DiskUsedBytes    int64
	DiskTotalBytes   int64
	MemoryUsedBytes  int64
	MemoryTotalBytes int64
	Counters         StatsCounters
}

// Client 定义按需沙箱执行、会话释放与容量观测端口。
type Client interface {
	Exec(ctx context.Context, req ExecRequest) (*ExecResponse, error)
	ExecStream(ctx context.Context, req ExecRequest, onEvent func(StreamEvent) error) (*ExecResponse, error)
	ReleaseSession(ctx context.Context, userID uint, sessionID string) error
	Stats(ctx context.Context) (*Stats, error)
	Health(ctx context.Context) error
}
