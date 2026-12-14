//go:build !linux

package fs

// LogicalOnlyQuotaBackend is the non-Linux fallback stub; QuotaManager enforces
// strict byte and inode hard quotas via its atomic logical tracker.
type LogicalOnlyQuotaBackend struct{}

// NewDefaultQuotaBackend returns the logical-only fallback backend on non-Linux hosts.
func NewDefaultQuotaBackend() QuotaBackend {
	return &LogicalOnlyQuotaBackend{}
}

func (b *LogicalOnlyQuotaBackend) Name() string {
	return "logical"
}

func (b *LogicalOnlyQuotaBackend) EnsureUserQuota(_, _ string, _, _ int64) error {
	return ErrProjectQuotaUnsupported
}

func (b *LogicalOnlyQuotaBackend) GetUsage(_, _ string) (int64, int64, bool, error) {
	return 0, 0, false, ErrProjectQuotaUnsupported
}
