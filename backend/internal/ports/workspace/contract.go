// Package workspace 定义云端持久化用户工作区（零沙箱开销）的出站端口契约。
package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrNotFound 表示工作区目标文件或目录不存在。
	ErrNotFound = errors.New("workspace entry not found")
	// ErrQuotaExceeded 表示用户工作区磁盘容量或 Inode 配额已满。
	ErrQuotaExceeded = errors.New("workspace quota exceeded")
	// ErrInvalidPath 表示工作区路径非法。
	ErrInvalidPath = errors.New("workspace invalid path")
	// ErrForbiddenPath 表示路径逃逸或符号链接越界被拒绝。
	ErrForbiddenPath = errors.New("workspace path forbidden")
	// ErrConflict 表示目标冲突（例如删除非空目录未指定 recursive 或移动冲突）。
	ErrConflict = errors.New("workspace conflict")
	// ErrUnavailable 表示后端工作区服务不可用。
	ErrUnavailable = errors.New("workspace service unavailable")
)

// Error 包装底层 sandboxd 工作区错误，同时保留哨兵语义和远端错误码。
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
			return fmt.Sprintf("workspace error (%s): %s", e.Code, e.Message)
		}
		return e.Message
	}
	if e.Sentinel != nil {
		return e.Sentinel.Error()
	}
	return fmt.Sprintf("workspace error (status=%d)", e.StatusCode)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Sentinel
}

// RequestMeta 携带透传给 sandboxd 的审计关联头（X-Request-Id / X-Conversation-Id）。
type RequestMeta struct {
	RequestID      string
	ConversationID string
}

type requestMetaContextKey struct{}

// WithRequestMeta 将请求关联元数据附加到上下文中。
func WithRequestMeta(ctx context.Context, meta RequestMeta) context.Context {
	return context.WithValue(ctx, requestMetaContextKey{}, meta)
}

// RequestMetaFromContext 从上下文读取请求关联元数据。
func RequestMetaFromContext(ctx context.Context) RequestMeta {
	if ctx == nil {
		return RequestMeta{}
	}
	if meta, ok := ctx.Value(requestMetaContextKey{}).(RequestMeta); ok {
		return meta
	}
	return RequestMeta{}
}

// Entry 表示工作区中的文件或目录条目。
type Entry struct {
	Name     string
	Path     string
	IsDir    bool
	Size     int64
	ModTime  time.Time
	MimeType string
}

// ListEntriesResult 表示列目录结果。
type ListEntriesResult struct {
	Path    string
	Entries []Entry
}

// ReadFileResult 表示读取文件内容的结果。
type ReadFileResult struct {
	Path      string
	Content   []byte
	Size      int64
	Offset    int64
	Truncated bool
	MimeType  string
	ModTime   time.Time
}

// WriteFileResult 表示写入文件的结果。
type WriteFileResult struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// MoveEntryResult 表示移动或重命名结果。
type MoveEntryResult struct {
	Src string
	Dst string
}

// SearchMatch 表示单条全文搜索命中。
type SearchMatch struct {
	Path    string
	Line    int
	Snippet string
}

// SearchResult 表示工作区全文搜索结果。
type SearchResult struct {
	Matches   []SearchMatch
	Truncated bool
}

// Quota 表示用户工作区容量与 Inode 使用量。
type Quota struct {
	UsedBytes  int64
	MaxBytes   int64
	UsedInodes int64
	MaxInodes  int64
}

// Client 定义用户工作区文件操作端口（零容器开销）。
type Client interface {
	ListEntries(ctx context.Context, userID uint, path string, depth int) (*ListEntriesResult, error)
	ReadFile(ctx context.Context, userID uint, path string, offset int64, limit int64) (*ReadFileResult, error)
	WriteFile(ctx context.Context, userID uint, path string, content []byte, createDirs bool) (*WriteFileResult, error)
	DeleteEntry(ctx context.Context, userID uint, path string, recursive bool) error
	MoveEntry(ctx context.Context, userID uint, src string, dst string) (*MoveEntryResult, error)
	SearchFiles(ctx context.Context, userID uint, query string, glob string, maxResults int) (*SearchResult, error)
	GetQuota(ctx context.Context, userID uint) (*Quota, error)
}
