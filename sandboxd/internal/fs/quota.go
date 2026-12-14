package fs

import (
	"errors"
	"fmt"
	"hash/fnv"
	iofs "io/fs"
	"os"
	"path"
	"sync"
)

const (
	DefaultMaxBytesPerUser  int64 = 2 << 30 // 2 GiB
	DefaultMaxInodesPerUser int64 = 20000   // 20,000 inodes
)

// QuotaInfo describes current and maximum workspace resource usage for a user.
type QuotaInfo struct {
	UsedBytes  int64 `json:"usedBytes"`
	MaxBytes   int64 `json:"maxBytes"`
	UsedInodes int64 `json:"usedInodes"`
	MaxInodes  int64 `json:"maxInodes"`
}

// QuotaBackend is an optional kernel/filesystem-level quota adapter (e.g. Linux XFS/ext4 Project Quota).
type QuotaBackend interface {
	Name() string
	EnsureUserQuota(userID, workspaceDir string, maxBytes, maxInodes int64) error
	GetUsage(userID, workspaceDir string) (usedBytes, usedInodes int64, ok bool, err error)
}

type userQuotaState struct {
	usedBytes   int64
	usedInodes  int64
	initialized bool
}

// QuotaManager enforces per-user byte and inode hard limits.
// It uses a pluggable kernel QuotaBackend (XFS/ext4 Project Quota on Linux) when supported,
// and always maintains an atomic logical byte+inode enforcer so hard limits are strictly
// enforced and testable on every platform and filesystem.
type QuotaManager struct {
	maxBytes  int64
	maxInodes int64
	backend   QuotaBackend

	mu    sync.Mutex
	users map[string]*userQuotaState
}

// NewQuotaManager creates a QuotaManager with the configured per-user byte and inode limits.
func NewQuotaManager(maxBytes, maxInodes int64, backend QuotaBackend) *QuotaManager {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytesPerUser
	}
	if maxInodes <= 0 {
		maxInodes = DefaultMaxInodesPerUser
	}
	if backend == nil {
		backend = NewDefaultQuotaBackend()
	}
	return &QuotaManager{
		maxBytes:  maxBytes,
		maxInodes: maxInodes,
		backend:   backend,
		users:     make(map[string]*userQuotaState),
	}
}

// MaxBytes returns the configured hard byte limit per user.
func (q *QuotaManager) MaxBytes() int64 { return q.maxBytes }

// MaxInodes returns the configured hard inode limit per user.
func (q *QuotaManager) MaxInodes() int64 { return q.maxInodes }

// BackendName returns the name of the configured filesystem quota backend.
func (q *QuotaManager) BackendName() string {
	if q.backend == nil {
		return "logical"
	}
	return q.backend.Name()
}

// EnsureBackendQuota applies kernel-level project quota when supported by the host filesystem.
// Unsupported filesystems fall back cleanly to the logical tracker without returning an error.
func (q *QuotaManager) EnsureBackendQuota(userID, workspaceDir string) error {
	if q.backend == nil {
		return nil
	}
	err := q.backend.EnsureUserQuota(userID, workspaceDir, q.maxBytes, q.maxInodes)
	if err != nil && errors.Is(err, ErrProjectQuotaUnsupported) {
		return nil
	}
	return err
}

// SyncFromRoot scans a user's workspace strictly through os.Root (never following symlinks)
// and updates the tracked byte and inode usage.
func (q *QuotaManager) SyncFromRoot(userID string, root *os.Root) (QuotaInfo, error) {
	usedBytes, usedInodes, err := measureRootUsage(root)
	if err != nil {
		return QuotaInfo{}, err
	}
	q.mu.Lock()
	st := q.stateLocked(userID)
	st.usedBytes = usedBytes
	st.usedInodes = usedInodes
	st.initialized = true
	info := QuotaInfo{
		UsedBytes:  st.usedBytes,
		MaxBytes:   q.maxBytes,
		UsedInodes: st.usedInodes,
		MaxInodes:  q.maxInodes,
	}
	q.mu.Unlock()
	return info, nil
}

// GetQuota returns the current byte and inode usage for userID.
func (q *QuotaManager) GetQuota(userID, workspaceDir string, root *os.Root) (QuotaInfo, error) {
	if q.backend != nil && workspaceDir != "" {
		if b, ino, ok, err := q.backend.GetUsage(userID, workspaceDir); err == nil && ok {
			q.mu.Lock()
			st := q.stateLocked(userID)
			st.usedBytes = b
			st.usedInodes = ino
			st.initialized = true
			q.mu.Unlock()
			return QuotaInfo{
				UsedBytes:  b,
				MaxBytes:   q.maxBytes,
				UsedInodes: ino,
				MaxInodes:  q.maxInodes,
			}, nil
		}
	}
	return q.SyncFromRoot(userID, root)
}

// CheckAndReserve atomically checks byte and inode hard limits and reserves deltas.
// Callers must hold the per-user workspace lock or call Release on failure.
func (q *QuotaManager) CheckAndReserve(userID string, root *os.Root, deltaBytes, deltaInodes int64) error {
	q.mu.Lock()
	st := q.stateLocked(userID)
	needsInit := !st.initialized
	q.mu.Unlock()

	if needsInit {
		if _, err := q.SyncFromRoot(userID, root); err != nil {
			return err
		}
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	st = q.stateLocked(userID)

	if deltaBytes > 0 && st.usedBytes+deltaBytes > q.maxBytes {
		return &QuotaExceededError{
			Resource: "bytes",
			Used:     st.usedBytes,
			Delta:    deltaBytes,
			Limit:    q.maxBytes,
		}
	}
	if deltaInodes > 0 && st.usedInodes+deltaInodes > q.maxInodes {
		return &QuotaExceededError{
			Resource: "inodes",
			Used:     st.usedInodes,
			Delta:    deltaInodes,
			Limit:    q.maxInodes,
		}
	}

	st.usedBytes += deltaBytes
	if st.usedBytes < 0 {
		st.usedBytes = 0
	}
	st.usedInodes += deltaInodes
	if st.usedInodes < 0 {
		st.usedInodes = 0
	}
	return nil
}

// Release rolls back a previously reserved delta if an operation fails.
func (q *QuotaManager) Release(userID string, deltaBytes, deltaInodes int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st := q.stateLocked(userID)
	st.usedBytes -= deltaBytes
	if st.usedBytes < 0 {
		st.usedBytes = 0
	}
	st.usedInodes -= deltaInodes
	if st.usedInodes < 0 {
		st.usedInodes = 0
	}
}

// CheckWithinLimits returns a QuotaExceededError if the user has already exceeded hard limits.
func (q *QuotaManager) CheckWithinLimits(userID, workspaceDir string, root *os.Root) error {
	info, err := q.GetQuota(userID, workspaceDir, root)
	if err != nil {
		return err
	}
	if info.UsedBytes > info.MaxBytes {
		return &QuotaExceededError{
			Resource: "bytes",
			Used:     info.UsedBytes,
			Delta:    0,
			Limit:    info.MaxBytes,
		}
	}
	if info.UsedInodes > info.MaxInodes {
		return &QuotaExceededError{
			Resource: "inodes",
			Used:     info.UsedInodes,
			Delta:    0,
			Limit:    info.MaxInodes,
		}
	}
	return nil
}

func (q *QuotaManager) stateLocked(userID string) *userQuotaState {
	st, ok := q.users[userID]
	if !ok {
		st = &userQuotaState{}
		q.users[userID] = st
	}
	return st
}

// ProjectIDForUser derives a stable non-zero project quota ID in [10000, 0x7fffffff].
func ProjectIDForUser(userID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID))
	const minProjID = 10000
	const span = 0x7fffffff - minProjID
	return minProjID + (h.Sum32() % span)
}

// measureRootUsage traverses root strictly through os.Root using Lstat/ReadDir without following symlinks.
func measureRootUsage(root *os.Root) (bytesCount, inodesCount int64, err error) {
	var walk func(relDir string) error
	walk = func(relDir string) error {
		f, err := root.Open(relDir)
		if err != nil {
			return fmt.Errorf("open workspace dir %q: %w", relDir, err)
		}
		entries, readErr := f.ReadDir(-1)
		_ = f.Close()
		if readErr != nil {
			return fmt.Errorf("readdir workspace dir %q: %w", relDir, readErr)
		}

		for _, entry := range entries {
			child := entry.Name()
			if relDir != "." {
				child = path.Join(relDir, child)
			}
			info, statErr := root.Lstat(child)
			if statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					continue
				}
				return statErr
			}
			inodesCount++
			mode := info.Mode()
			if mode.IsRegular() {
				bytesCount += info.Size()
			} else if mode.IsDir() && mode&iofs.ModeSymlink == 0 {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := walk("."); err != nil {
		return 0, 0, err
	}
	return bytesCount, inodesCount, nil
}
