package fs

import (
	"errors"
	"fmt"
	"strings"
)

var (
	ErrInvalidUserID           = errors.New("invalid user id")
	ErrInvalidPath             = errors.New("invalid workspace path")
	ErrInvalidArgument         = errors.New("invalid argument")
	ErrSymlinkEscape           = errors.New("path or symlink escapes workspace root")
	ErrNotFound                = errors.New("entry not found")
	ErrIsDirectory             = errors.New("path is a directory")
	ErrNotDirectory            = errors.New("path is not a directory")
	ErrNotRegularFile          = errors.New("path is not a regular file")
	ErrDirectoryNotEmpty       = errors.New("directory is not empty")
	ErrProjectQuotaUnsupported = errors.New("filesystem project quota unsupported")
)

// QuotaExceededError indicates that a workspace operation would violate a user's byte or inode quota.
type QuotaExceededError struct {
	Resource string // "bytes" or "inodes"
	Used     int64
	Delta    int64
	Limit    int64
}

func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("workspace %s quota exceeded: used=%d delta=%d limit=%d", e.Resource, e.Used, e.Delta, e.Limit)
}

// IsQuotaExceeded reports whether err is or wraps a QuotaExceededError.
func IsQuotaExceeded(err error) bool {
	var qerr *QuotaExceededError
	return errors.As(err, &qerr)
}

// isRootEscapeError detects Go os.Root escape errors across platforms.
func isRootEscapeError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrSymlinkEscape) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "escapes from parent") ||
		strings.Contains(msg, "path escapes")
}
