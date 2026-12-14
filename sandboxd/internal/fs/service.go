package fs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	iofs "io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
)

const (
	defaultListDepth      = 1
	maxListDepth          = 32
	defaultReadLimit      = 4 << 20  // 4 MiB
	maxReadLimit          = 32 << 20 // 32 MiB
	defaultSearchResults  = 100
	maxSearchResultsCap   = 1000
	maxSearchFileBytes    = 5 << 20 // 5 MiB per file
	maxSearchSnippetBytes = 240
	maxArtifactHashBytes  = 256 << 10 // 256 KiB
)

// AuditMeta carries optional correlation metadata for workspace filesystem operations.
type AuditMeta struct {
	ConversationID string
	RequestID      string
}

type auditMetaKey struct{}

// WithAuditMeta attaches conversation and request correlation IDs to ctx.
func WithAuditMeta(ctx context.Context, meta AuditMeta) context.Context {
	return context.WithValue(ctx, auditMetaKey{}, meta)
}

func auditMetaFromContext(ctx context.Context) AuditMeta {
	if ctx == nil {
		return AuditMeta{}
	}
	if meta, ok := ctx.Value(auditMetaKey{}).(AuditMeta); ok {
		return meta
	}
	return AuditMeta{}
}

// Entry represents a single file or directory in a user's workspace.
type Entry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	IsDir    bool      `json:"isDir"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	MimeType string    `json:"mimeType"`
}

// ListEntriesResult is returned by ListEntries.
type ListEntriesResult struct {
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
}

// ReadFileResult is returned by ReadFile.
type ReadFileResult struct {
	Path      string
	Content   []byte
	Size      int64
	Offset    int64
	Truncated bool
	MimeType  string
	ModTime   time.Time
}

// WriteFileResult is returned by WriteFile.
type WriteFileResult struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// MoveEntryResult is returned by MoveEntry.
type MoveEntryResult struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// SearchMatch represents a single matching line in SearchFiles.
type SearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

// SearchFilesResult is returned by SearchFiles.
type SearchFilesResult struct {
	Matches   []SearchMatch `json:"matches"`
	Truncated bool          `json:"truncated"`
}

// ChangedArtifact describes a workspace file mutation detected across a sandbox execution.
type ChangedArtifact struct {
	Path   string `json:"path"`
	Action string `json:"action"` // "created", "modified", "deleted"
	Size   int64  `json:"size"`
}

// FileSnapshotEntry holds metadata used to compute workspace diffs safely via os.Root.
type FileSnapshotEntry struct {
	Size        int64
	ModTimeUnix int64
	Hash        uint64
	HasHash     bool
}

// WorkspaceSnapshot maps normalized workspace paths to file metadata.
type WorkspaceSnapshot map[string]FileSnapshotEntry

// Service implements the zero-sandbox-cost Workspace FS Service.
// ALL host-side filesystem operations inside a user's workspace MUST go through Go stdlib os.OpenRoot.
type Service struct {
	workspacesDir string
	wsRoot        *os.Root
	quota         *QuotaManager
	audit         *audit.Logger

	userLocksMu sync.Mutex
	userLocks   map[string]*sync.Mutex

	quotaRejections   atomic.Int64
	symlinkRejections atomic.Int64
}

// NewService initializes a Workspace FS Service rooted at <dataDir>/workspaces.
func NewService(dataDir string, quota *QuotaManager, auditLogger *audit.Logger) (*Service, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: dataDir is required", ErrInvalidArgument)
	}
	absDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve dataDir: %w", err)
	}
	workspacesDir := filepath.Join(absDataDir, "workspaces")
	if err := os.MkdirAll(workspacesDir, 0o750); err != nil {
		return nil, fmt.Errorf("create workspaces dir: %w", err)
	}
	wsRoot, err := os.OpenRoot(workspacesDir)
	if err != nil {
		return nil, fmt.Errorf("open workspaces root: %w", err)
	}
	if quota == nil {
		quota = NewQuotaManager(DefaultMaxBytesPerUser, DefaultMaxInodesPerUser, nil)
	}
	return &Service{
		workspacesDir: workspacesDir,
		wsRoot:        wsRoot,
		quota:         quota,
		audit:         auditLogger,
		userLocks:     make(map[string]*sync.Mutex),
	}, nil
}

// Close closes the top-level workspaces os.Root handle.
func (s *Service) Close() error {
	if s.wsRoot != nil {
		return s.wsRoot.Close()
	}
	return nil
}

// QuotaManager returns the underlying quota manager.
func (s *Service) QuotaManager() *QuotaManager {
	return s.quota
}

// Counters returns cumulative quota and symlink/escape rejection counts.
func (s *Service) Counters() (quotaRejections, symlinkRejections int64) {
	return s.quotaRejections.Load(), s.symlinkRejections.Load()
}

// ValidateUserID enforces strict tenant directory isolation on userID.
func ValidateUserID(userID string) error {
	if userID == "" || len(userID) > 128 {
		return fmt.Errorf("%w: must be 1..128 characters", ErrInvalidUserID)
	}
	if userID == "." || userID == ".." {
		return fmt.Errorf("%w: reserved name", ErrInvalidUserID)
	}
	for i := 0; i < len(userID); i++ {
		c := userID[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return fmt.Errorf("%w: unsupported character %q", ErrInvalidUserID, c)
		}
	}
	return nil
}

func (s *Service) lockUser(userID string) func() {
	s.userLocksMu.Lock()
	mu, ok := s.userLocks[userID]
	if !ok {
		mu = &sync.Mutex{}
		s.userLocks[userID] = mu
	}
	s.userLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// EnsureWorkspace creates the user's workspace directory through os.Root, applies kernel project
// quota if supported, and returns the host directory path (for sandbox bind-mounting).
func (s *Service) EnsureWorkspace(userID string) (string, error) {
	if err := ValidateUserID(userID); err != nil {
		return "", err
	}
	unlock := s.lockUser(userID)
	defer unlock()

	return s.ensureWorkspaceLocked(userID)
}

func (s *Service) ensureWorkspaceLocked(userID string) (string, error) {
	if err := s.wsRoot.Mkdir(userID, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("create user workspace %q: %w", userID, err)
	}
	wsPath := filepath.Join(s.workspacesDir, userID)
	if err := s.quota.EnsureBackendQuota(userID, wsPath); err != nil {
		return "", fmt.Errorf("apply user quota %q: %w", userID, err)
	}
	return wsPath, nil
}

func (s *Service) openUserRootLocked(userID string) (*os.Root, string, error) {
	wsPath, err := s.ensureWorkspaceLocked(userID)
	if err != nil {
		return nil, "", err
	}
	root, err := s.wsRoot.OpenRoot(userID)
	if err != nil {
		return nil, "", fmt.Errorf("open user workspace root %q: %w", userID, err)
	}
	return root, wsPath, nil
}

// NormalizeWorkspacePath validates and normalizes a caller-supplied path relative to the workspace root.
// It rejects NUL bytes, double-leading slashes, and any segment traversal escaping above root.
// Returns (osRootRelPath, displayPath, error). For root, osRootRelPath is "." and displayPath is "".
func NormalizeWorkspacePath(raw string, allowRoot bool) (string, string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", "", fmt.Errorf("%w: NUL byte in path", ErrInvalidPath)
	}
	trimmed := raw
	if trimmed == "" || trimmed == "/" || trimmed == "." {
		if !allowRoot {
			return "", "", fmt.Errorf("%w: path must not be root", ErrInvalidPath)
		}
		return ".", "", nil
	}

	// Strip at most one leading slash so "/sub/file" maps to "sub/file",
	// while "//etc/passwd" or "/../etc/passwd" are caught as escapes.
	if strings.HasPrefix(trimmed, "/") {
		trimmed = trimmed[1:]
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", "", fmt.Errorf("%w: absolute path %q", ErrSymlinkEscape, raw)
	}

	// Track segment depth before cleaning so "../etc/passwd" or "a/../../etc/passwd"
	// is caught as an explicit escape attempt rather than silently clamped.
	depth := 0
	for _, seg := range strings.Split(trimmed, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			depth--
			if depth < 0 {
				return "", "", fmt.Errorf("%w: traversal in path %q", ErrSymlinkEscape, raw)
			}
		default:
			depth++
		}
	}

	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == "" {
		if !allowRoot {
			return "", "", fmt.Errorf("%w: path must not be root", ErrInvalidPath)
		}
		return ".", "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", "", fmt.Errorf("%w: path %q escapes root", ErrSymlinkEscape, raw)
	}
	return cleaned, cleaned, nil
}

func (s *Service) recordSymlinkRejection(ctx context.Context, userID, attemptedPath, detail string) error {
	s.symlinkRejections.Add(1)
	meta := auditMetaFromContext(ctx)
	s.audit.Log(audit.Event{
		Level:          "warn",
		Event:          audit.EventSymlinkRejected,
		UserID:         userID,
		ConversationID: meta.ConversationID,
		RequestID:      meta.RequestID,
		Path:           attemptedPath,
		ErrorCode:      "symlink_escape",
		Message:        detail,
	})
	return fmt.Errorf("%w: %s", ErrSymlinkEscape, detail)
}

func (s *Service) recordQuotaRejection(ctx context.Context, userID, targetPath string, qerr *QuotaExceededError) error {
	s.quotaRejections.Add(1)
	meta := auditMetaFromContext(ctx)
	s.audit.Log(audit.Event{
		Level:          "warn",
		Event:          audit.EventQuotaRejected,
		UserID:         userID,
		ConversationID: meta.ConversationID,
		RequestID:      meta.RequestID,
		Path:           targetPath,
		ErrorCode:      "quota_exceeded",
		Message:        qerr.Error(),
		Details: map[string]any{
			"resource": qerr.Resource,
			"used":     qerr.Used,
			"delta":    qerr.Delta,
			"limit":    qerr.Limit,
		},
	})
	return qerr
}

func (s *Service) mapRootErr(ctx context.Context, userID, targetPath string, err error) error {
	if err == nil {
		return nil
	}
	if isRootEscapeError(err) {
		return s.recordSymlinkRejection(ctx, userID, targetPath, err.Error())
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, targetPath)
	}
	return err
}

// ListEntries lists files and directories under reqPath up to depth (default 1) strictly via os.OpenRoot.
func (s *Service) ListEntries(ctx context.Context, userID, reqPath string, depth int) (*ListEntriesResult, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	rel, display, err := NormalizeWorkspacePath(reqPath, true)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return nil, s.recordSymlinkRejection(ctx, userID, reqPath, err.Error())
		}
		return nil, err
	}
	if depth <= 0 {
		depth = defaultListDepth
	}
	if depth > maxListDepth {
		depth = maxListDepth
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	info, err := root.Stat(rel)
	if err != nil {
		return nil, s.mapRootErr(ctx, userID, reqPath, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNotDirectory, display)
	}

	entries := make([]Entry, 0)
	var walk func(dirRel string, remaining int) error
	walk = func(dirRel string, remaining int) error {
		if remaining <= 0 {
			return nil
		}
		f, err := root.Open(dirRel)
		if err != nil {
			return s.mapRootErr(ctx, userID, dirRel, err)
		}
		dirEntries, readErr := f.ReadDir(-1)
		_ = f.Close()
		if readErr != nil {
			return readErr
		}

		for _, de := range dirEntries {
			childRel := de.Name()
			if dirRel != "." {
				childRel = path.Join(dirRel, de.Name())
			}
			// Always Lstat so symlinks are never dereferenced during directory listing.
			ci, statErr := root.Lstat(childRel)
			if statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					continue
				}
				return s.mapRootErr(ctx, userID, childRel, statErr)
			}
			isSymlink := ci.Mode()&iofs.ModeSymlink != 0
			isDir := ci.IsDir() && !isSymlink
			mimeType := ""
			if isSymlink {
				mimeType = "inode/symlink"
			} else if !isDir {
				mimeType = detectMimeByName(de.Name())
			}
			entries = append(entries, Entry{
				Name:     de.Name(),
				Path:     childRel,
				IsDir:    isDir,
				Size:     ci.Size(),
				ModTime:  ci.ModTime().UTC(),
				MimeType: mimeType,
			})
			if isDir && remaining > 1 {
				if err := walk(childRel, remaining-1); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := walk(rel, depth); err != nil {
		return nil, err
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Path < entries[j].Path
	})

	return &ListEntriesResult{
		Path:    display,
		Entries: entries,
	}, nil
}

// ReadFile reads a file slice strictly via os.OpenRoot.
func (s *Service) ReadFile(ctx context.Context, userID, reqPath string, offset, limit int64) (*ReadFileResult, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	rel, display, err := NormalizeWorkspacePath(reqPath, false)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return nil, s.recordSymlinkRejection(ctx, userID, reqPath, err.Error())
		}
		return nil, err
	}
	if offset < 0 {
		return nil, fmt.Errorf("%w: offset must be >= 0", ErrInvalidArgument)
	}
	if limit <= 0 {
		limit = defaultReadLimit
	}
	if limit > maxReadLimit {
		limit = maxReadLimit
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	preInfo, err := root.Stat(rel)
	if err != nil {
		return nil, s.mapRootErr(ctx, userID, reqPath, err)
	}
	if preInfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrIsDirectory, display)
	}
	if !preInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, display)
	}

	f, err := root.OpenFile(rel, os.O_RDONLY|openNonBlockFlag, 0)
	if err != nil {
		return nil, s.mapRootErr(ctx, userID, reqPath, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrIsDirectory, display)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, display)
	}

	totalSize := info.Size()
	if offset > totalSize {
		offset = totalSize
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	buf := make([]byte, min(limit, totalSize-offset))
	n, readErr := io.ReadFull(f, buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, readErr
	}
	content := buf[:n]
	truncated := offset+int64(n) < totalSize

	mimeType := detectMime(display, content)
	return &ReadFileResult{
		Path:      display,
		Content:   content,
		Size:      totalSize,
		Offset:    offset,
		Truncated: truncated,
		MimeType:  mimeType,
		ModTime:   info.ModTime().UTC(),
	}, nil
}

// WriteFile writes content to reqPath via os.OpenRoot while strictly enforcing byte and inode quotas.
func (s *Service) WriteFile(ctx context.Context, userID, reqPath string, content []byte, createDirs bool) (*WriteFileResult, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	rel, display, err := NormalizeWorkspacePath(reqPath, false)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return nil, s.recordSymlinkRejection(ctx, userID, reqPath, err.Error())
		}
		return nil, err
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	// Validate parent directory chain and count how many new directory inodes would be created.
	parentDir := path.Dir(rel)
	var newDirInodes int64
	if parentDir != "." {
		missingDirs, parentErr := countMissingDirs(root, parentDir)
		if parentErr != nil {
			return nil, s.mapRootErr(ctx, userID, reqPath, parentErr)
		}
		if missingDirs > 0 && !createDirs {
			return nil, fmt.Errorf("%w: parent directory %q does not exist", ErrNotFound, parentDir)
		}
		newDirInodes = missingDirs
	}

	// Inspect target via Lstat (never follows symlinks).
	var deltaBytes int64
	var deltaInodes int64 = newDirInodes
	existingInfo, lstatErr := root.Lstat(rel)
	if lstatErr == nil {
		if existingInfo.Mode()&iofs.ModeSymlink != 0 {
			// Follow symlink strictly within os.Root to validate escape, special files, and dangling target.
			targetInfo, statErr := root.Stat(rel)
			if statErr != nil {
				if isRootEscapeError(statErr) {
					return nil, s.recordSymlinkRejection(ctx, userID, reqPath, statErr.Error())
				}
				if errors.Is(statErr, os.ErrNotExist) {
					// Writing through a dangling internal symlink creates a new target file inode.
					deltaBytes = int64(len(content))
					deltaInodes++
				} else {
					return nil, s.mapRootErr(ctx, userID, reqPath, statErr)
				}
			} else {
				if targetInfo.IsDir() {
					return nil, fmt.Errorf("%w: %s", ErrIsDirectory, display)
				}
				if !targetInfo.Mode().IsRegular() {
					return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, display)
				}
				deltaBytes = int64(len(content)) - targetInfo.Size()
			}
		} else if existingInfo.IsDir() {
			return nil, fmt.Errorf("%w: %s", ErrIsDirectory, display)
		} else if !existingInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, display)
		} else {
			deltaBytes = int64(len(content)) - existingInfo.Size()
		}
	} else if errors.Is(lstatErr, os.ErrNotExist) {
		deltaBytes = int64(len(content))
		deltaInodes++ // new file inode
	} else {
		return nil, s.mapRootErr(ctx, userID, reqPath, lstatErr)
	}

	// Atomically check and reserve byte + inode quota BEFORE mutating the filesystem.
	if err := s.quota.CheckAndReserve(userID, root, deltaBytes, deltaInodes); err != nil {
		var qerr *QuotaExceededError
		if errors.As(err, &qerr) {
			return nil, s.recordQuotaRejection(ctx, userID, display, qerr)
		}
		return nil, err
	}

	if newDirInodes > 0 {
		if err := root.MkdirAll(parentDir, 0o750); err != nil {
			_, _ = s.quota.SyncFromRoot(userID, root)
			return nil, s.mapRootErr(ctx, userID, reqPath, err)
		}
	}

	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|openNonBlockFlag, 0o640)
	if err != nil {
		_, _ = s.quota.SyncFromRoot(userID, root)
		return nil, s.mapRootErr(ctx, userID, reqPath, err)
	}
	if openInfo, statErr := f.Stat(); statErr != nil || !openInfo.Mode().IsRegular() {
		_ = f.Close()
		_, _ = s.quota.SyncFromRoot(userID, root)
		if statErr != nil {
			return nil, statErr
		}
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, display)
	}
	_, writeErr := f.Write(content)
	closeErr := f.Close()
	if writeErr != nil {
		_, _ = s.quota.SyncFromRoot(userID, root)
		return nil, writeErr
	}
	if closeErr != nil {
		_, _ = s.quota.SyncFromRoot(userID, root)
		return nil, closeErr
	}

	statInfo, err := root.Stat(rel)
	if err != nil {
		return nil, s.mapRootErr(ctx, userID, reqPath, err)
	}

	meta := auditMetaFromContext(ctx)
	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventWorkspaceMutated,
		UserID:         userID,
		ConversationID: meta.ConversationID,
		RequestID:      meta.RequestID,
		Path:           display,
		Details: map[string]any{
			"op":   "write",
			"size": statInfo.Size(),
		},
	})

	return &WriteFileResult{
		Path:    display,
		Size:    statInfo.Size(),
		ModTime: statInfo.ModTime().UTC(),
	}, nil
}

// DeleteEntry deletes a file or directory strictly via os.OpenRoot and reconciles quota usage.
func (s *Service) DeleteEntry(ctx context.Context, userID, reqPath string, recursive bool) error {
	if err := ValidateUserID(userID); err != nil {
		return err
	}
	rel, display, err := NormalizeWorkspacePath(reqPath, false)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return s.recordSymlinkRejection(ctx, userID, reqPath, err.Error())
		}
		return err
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return err
	}
	defer root.Close()

	info, err := root.Lstat(rel)
	if err != nil {
		return s.mapRootErr(ctx, userID, reqPath, err)
	}

	if info.IsDir() && info.Mode()&iofs.ModeSymlink == 0 && recursive {
		err = root.RemoveAll(rel)
	} else {
		err = root.Remove(rel)
	}
	if err != nil {
		if isRootEscapeError(err) {
			return s.recordSymlinkRejection(ctx, userID, reqPath, err.Error())
		}
		if isDirNotEmptyErr(err) {
			return fmt.Errorf("%w: %s", ErrDirectoryNotEmpty, display)
		}
		return s.mapRootErr(ctx, userID, reqPath, err)
	}

	_, _ = s.quota.SyncFromRoot(userID, root)

	meta := auditMetaFromContext(ctx)
	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventWorkspaceMutated,
		UserID:         userID,
		ConversationID: meta.ConversationID,
		RequestID:      meta.RequestID,
		Path:           display,
		Details: map[string]any{
			"op":        "delete",
			"recursive": recursive,
		},
	})
	return nil
}

// MoveEntry renames/moves an entry within the user's workspace strictly via os.OpenRoot.
func (s *Service) MoveEntry(ctx context.Context, userID, src, dst string) (*MoveEntryResult, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	srcRel, srcDisplay, err := NormalizeWorkspacePath(src, false)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return nil, s.recordSymlinkRejection(ctx, userID, src, err.Error())
		}
		return nil, err
	}
	dstRel, dstDisplay, err := NormalizeWorkspacePath(dst, false)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return nil, s.recordSymlinkRejection(ctx, userID, dst, err.Error())
		}
		return nil, err
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	if _, err := root.Lstat(srcRel); err != nil {
		return nil, s.mapRootErr(ctx, userID, src, err)
	}

	// Ensure destination parent exists or check symlink safety on destination parent.
	dstParent := path.Dir(dstRel)
	if dstParent != "." {
		missingDirs, parentErr := countMissingDirs(root, dstParent)
		if parentErr != nil {
			return nil, s.mapRootErr(ctx, userID, dst, parentErr)
		}
		if missingDirs > 0 {
			if err := s.quota.CheckAndReserve(userID, root, 0, missingDirs); err != nil {
				var qerr *QuotaExceededError
				if errors.As(err, &qerr) {
					return nil, s.recordQuotaRejection(ctx, userID, dstDisplay, qerr)
				}
				return nil, err
			}
			if err := root.MkdirAll(dstParent, 0o750); err != nil {
				_, _ = s.quota.SyncFromRoot(userID, root)
				return nil, s.mapRootErr(ctx, userID, dst, err)
			}
		}
	}

	if err := root.Rename(srcRel, dstRel); err != nil {
		_, _ = s.quota.SyncFromRoot(userID, root)
		return nil, s.mapRootErr(ctx, userID, dst, err)
	}

	_, _ = s.quota.SyncFromRoot(userID, root)

	meta := auditMetaFromContext(ctx)
	s.audit.Log(audit.Event{
		Level:          "info",
		Event:          audit.EventWorkspaceMutated,
		UserID:         userID,
		ConversationID: meta.ConversationID,
		RequestID:      meta.RequestID,
		Path:           dstDisplay,
		Details: map[string]any{
			"op":  "move",
			"src": srcDisplay,
			"dst": dstDisplay,
		},
	})
	return &MoveEntryResult{Src: srcDisplay, Dst: dstDisplay}, nil
}

// SearchFiles searches text files inside the user's workspace strictly via os.OpenRoot,
// skipping symlinks and binary files.
func (s *Service) SearchFiles(ctx context.Context, userID, query, globPattern string, maxResults int) (*SearchFilesResult, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	if query == "" {
		return nil, fmt.Errorf("%w: query must not be empty", ErrInvalidArgument)
	}
	if maxResults <= 0 {
		maxResults = defaultSearchResults
	}
	if maxResults > maxSearchResultsCap {
		maxResults = maxSearchResultsCap
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	lowerQuery := strings.ToLower(query)
	matches := make([]SearchMatch, 0)
	truncated := false

	var walk func(relDir string) error
	walk = func(relDir string) error {
		if truncated {
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		f, err := root.Open(relDir)
		if err != nil {
			return err
		}
		dirEntries, readErr := f.ReadDir(-1)
		_ = f.Close()
		if readErr != nil {
			return readErr
		}
		sort.Slice(dirEntries, func(i, j int) bool {
			return dirEntries[i].Name() < dirEntries[j].Name()
		})

		for _, de := range dirEntries {
			if truncated {
				return nil
			}
			child := de.Name()
			if relDir != "." {
				child = path.Join(relDir, child)
			}
			info, statErr := root.Lstat(child)
			if statErr != nil {
				continue
			}
			// Never follow symlinks during search.
			if info.Mode()&iofs.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() || info.Size() > maxSearchFileBytes {
				continue
			}
			if globPattern != "" && !matchGlob(globPattern, child) {
				continue
			}
			if err := searchRegularFile(root, child, lowerQuery, maxResults, &matches, &truncated); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk("."); err != nil {
		return nil, err
	}

	return &SearchFilesResult{
		Matches:   matches,
		Truncated: truncated,
	}, nil
}

// GetQuota returns the user's current byte and inode quota usage and hard limits.
func (s *Service) GetQuota(ctx context.Context, userID string) (*QuotaInfo, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	unlock := s.lockUser(userID)
	defer unlock()

	root, wsPath, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	info, err := s.quota.GetQuota(userID, wsPath, root)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

// CheckQuotaAvailable verifies that the user has not exceeded hard byte or inode quotas.
func (s *Service) CheckQuotaAvailable(ctx context.Context, userID string) error {
	if err := ValidateUserID(userID); err != nil {
		return err
	}
	unlock := s.lockUser(userID)
	defer unlock()

	root, wsPath, err := s.openUserRootLocked(userID)
	if err != nil {
		return err
	}
	defer root.Close()

	if err := s.quota.CheckWithinLimits(userID, wsPath, root); err != nil {
		var qerr *QuotaExceededError
		if errors.As(err, &qerr) {
			return s.recordQuotaRejection(ctx, userID, "", qerr)
		}
		return err
	}
	return nil
}

// ReconcileQuota rescans a user's workspace strictly via os.OpenRoot after sandbox execution.
func (s *Service) ReconcileQuota(userID string) (QuotaInfo, error) {
	if err := ValidateUserID(userID); err != nil {
		return QuotaInfo{}, err
	}
	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return QuotaInfo{}, err
	}
	defer root.Close()

	return s.quota.SyncFromRoot(userID, root)
}

// ValidateWorkdir ensures a sandbox working directory stays strictly within the user's workspace via os.OpenRoot.
func (s *Service) ValidateWorkdir(ctx context.Context, userID, workdir string) (string, error) {
	if err := ValidateUserID(userID); err != nil {
		return "", err
	}
	rel, display, err := NormalizeWorkspacePath(workdir, true)
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return "", s.recordSymlinkRejection(ctx, userID, workdir, err.Error())
		}
		return "", err
	}

	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return "", err
	}
	defer root.Close()

	info, err := root.Stat(rel)
	if err != nil {
		return "", s.mapRootErr(ctx, userID, workdir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: workdir %q is not a directory", ErrNotDirectory, display)
	}
	return display, nil
}

// Snapshot captures a lightweight snapshot of regular files in userID's workspace strictly via os.OpenRoot.
func (s *Service) Snapshot(userID string) (WorkspaceSnapshot, error) {
	if err := ValidateUserID(userID); err != nil {
		return nil, err
	}
	unlock := s.lockUser(userID)
	defer unlock()

	root, _, err := s.openUserRootLocked(userID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	snap := make(WorkspaceSnapshot)
	var walk func(relDir string) error
	walk = func(relDir string) error {
		f, err := root.Open(relDir)
		if err != nil {
			return err
		}
		entries, readErr := f.ReadDir(-1)
		_ = f.Close()
		if readErr != nil {
			return readErr
		}
		for _, de := range entries {
			child := de.Name()
			if relDir != "." {
				child = path.Join(relDir, child)
			}
			info, statErr := root.Lstat(child)
			if statErr != nil {
				continue
			}
			if info.Mode()&iofs.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			entry := FileSnapshotEntry{
				Size:        info.Size(),
				ModTimeUnix: info.ModTime().UnixNano(),
			}
			if info.Size() <= maxArtifactHashBytes {
				if h, ok := hashRootFile(root, child); ok {
					entry.Hash = h
					entry.HasHash = true
				}
			}
			snap[child] = entry
		}
		return nil
	}
	if err := walk("."); err != nil {
		return nil, err
	}
	return snap, nil
}

// DiffSnapshots computes deterministic created/modified/deleted artifact changes.
func DiffSnapshots(before, after WorkspaceSnapshot) []ChangedArtifact {
	changes := make([]ChangedArtifact, 0)
	for p, afterMeta := range after {
		beforeMeta, existed := before[p]
		if !existed {
			changes = append(changes, ChangedArtifact{
				Path:   p,
				Action: "created",
				Size:   afterMeta.Size,
			})
			continue
		}
		changed := beforeMeta.Size != afterMeta.Size || beforeMeta.ModTimeUnix != afterMeta.ModTimeUnix
		if !changed && beforeMeta.HasHash && afterMeta.HasHash && beforeMeta.Hash != afterMeta.Hash {
			changed = true
		}
		if changed {
			changes = append(changes, ChangedArtifact{
				Path:   p,
				Action: "modified",
				Size:   afterMeta.Size,
			})
		}
	}
	for p := range before {
		if _, exists := after[p]; !exists {
			changes = append(changes, ChangedArtifact{
				Path:   p,
				Action: "deleted",
				Size:   0,
			})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].Path < changes[j].Path
	})
	return changes
}

func hashRootFile(root *os.Root, rel string) (uint64, bool) {
	f, err := root.OpenFile(rel, os.O_RDONLY|openNonBlockFlag, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	h := fnv.New64a()
	if _, err := io.Copy(h, io.LimitReader(f, maxArtifactHashBytes+1)); err != nil {
		return 0, false
	}
	return h.Sum64(), true
}

func countMissingDirs(root *os.Root, dirRel string) (int64, error) {
	parts := strings.Split(dirRel, "/")
	var missing int64
	cur := ""
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur = path.Join(cur, seg)
		}
		info, err := root.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return 0, fmt.Errorf("%w: %s", ErrNotDirectory, cur)
			}
			continue
		}
		if isRootEscapeError(err) {
			return 0, err
		}
		if errors.Is(err, os.ErrNotExist) {
			missing++
			continue
		}
		return 0, err
	}
	return missing, nil
}

func searchRegularFile(root *os.Root, rel, lowerQuery string, maxResults int, matches *[]SearchMatch, truncated *bool) error {
	f, err := root.OpenFile(rel, os.O_RDONLY|openNonBlockFlag, 0)
	if err != nil {
		return nil // skip unreadable files without aborting search
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil
	}

	// Peek first 512 bytes to skip binary files containing NUL bytes.
	var head [512]byte
	n, err := f.Read(head[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		if strings.Contains(strings.ToLower(line), lowerQuery) {
			if len(*matches) >= maxResults {
				*truncated = true
				return nil
			}
			snippet := strings.TrimSpace(line)
			if len(snippet) > maxSearchSnippetBytes {
				snippet = snippet[:maxSearchSnippetBytes] + "..."
			}
			*matches = append(*matches, SearchMatch{
				Path:    rel,
				Line:    lineNum,
				Snippet: snippet,
			})
		}
	}
	return nil
}

func matchGlob(pattern, relPath string) bool {
	if ok, err := path.Match(pattern, relPath); err == nil && ok {
		return true
	}
	if ok, err := path.Match(pattern, path.Base(relPath)); err == nil && ok {
		return true
	}
	// Support simple "**/suffix" recursive globs.
	if strings.HasPrefix(pattern, "**/") {
		sub := strings.TrimPrefix(pattern, "**/")
		if ok, err := path.Match(sub, relPath); err == nil && ok {
			return true
		}
		if ok, err := path.Match(sub, path.Base(relPath)); err == nil && ok {
			return true
		}
	}
	return false
}

func detectMimeByName(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	return "application/octet-stream"
}

func detectMime(name string, content []byte) string {
	ext := strings.ToLower(path.Ext(name))
	if ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	if len(content) == 0 {
		return "text/plain; charset=utf-8"
	}
	sample := content
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return http.DetectContentType(sample)
}

func isDirNotEmptyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "directory not empty") || strings.Contains(msg, "not empty")
}
