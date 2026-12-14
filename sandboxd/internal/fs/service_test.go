package fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/lieyanc/FireCortex/sandboxd/internal/audit"
)

func newTestService(t *testing.T, maxBytes, maxInodes int64, backend QuotaBackend) (*Service, string, *bytes.Buffer) {
	t.Helper()
	dataDir := t.TempDir()
	var auditBuf bytes.Buffer
	auditLogger := audit.NewLogger(&auditBuf)
	qm := NewQuotaManager(maxBytes, maxInodes, backend)
	svc, err := NewService(dataDir, qm, auditLogger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dataDir, &auditBuf
}

func TestWorkspaceCRUDAndSearch(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1000, nil)
	ctx := WithAuditMeta(context.Background(), AuditMeta{ConversationID: "conv-1", RequestID: "req-1"})

	// Write nested file without createDirs should fail with ErrNotFound.
	if _, err := svc.WriteFile(ctx, "user-1", "src/app.py", []byte("print('hi')"), false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound without createDirs, got %v", err)
	}

	// Write with createDirs=true.
	wr, err := svc.WriteFile(ctx, "user-1", "src/app.py", []byte("line1 hello world\nline2 FireCortex\n"), true)
	if err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if wr.Path != "src/app.py" || wr.Size != 35 {
		t.Fatalf("unexpected WriteFileResult: %+v", wr)
	}

	// Write a binary file and another text file.
	if _, err := svc.WriteFile(ctx, "user-1", "bin/data.bin", []byte{0x00, 0x01, 'h', 'e', 'l', 'l', 'o'}, true); err != nil {
		t.Fatalf("WriteFile binary: %v", err)
	}
	if _, err := svc.WriteFile(ctx, "user-1", "notes.md", []byte("# Hello\nWelcome to FireCortex\n"), false); err != nil {
		t.Fatalf("WriteFile notes: %v", err)
	}

	// Read with offset & limit.
	rd, err := svc.ReadFile(ctx, "user-1", "/src/app.py", 6, 11)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(rd.Content) != "hello world" || rd.Size != 35 || rd.Offset != 6 || !rd.Truncated {
		t.Fatalf("unexpected ReadFile slice: %+v (%q)", rd, string(rd.Content))
	}

	// Reading a directory must return ErrIsDirectory.
	if _, err := svc.ReadFile(ctx, "user-1", "src", 0, 0); !errors.Is(err, ErrIsDirectory) {
		t.Fatalf("expected ErrIsDirectory, got %v", err)
	}

	// List entries at depth 1 and depth 2.
	list1, err := svc.ListEntries(ctx, "user-1", "", 1)
	if err != nil {
		t.Fatalf("ListEntries depth=1: %v", err)
	}
	if len(list1.Entries) != 3 { // bin, src, notes.md
		t.Fatalf("expected 3 root entries, got %+v", list1.Entries)
	}
	list2, err := svc.ListEntries(ctx, "user-1", "", 2)
	if err != nil {
		t.Fatalf("ListEntries depth=2: %v", err)
	}
	if len(list2.Entries) != 5 { // bin, bin/data.bin, src, src/app.py, notes.md
		t.Fatalf("expected 5 entries at depth=2, got %+v", list2.Entries)
	}

	// Search across text files (binary skipped automatically) + glob filter.
	sr, err := svc.SearchFiles(ctx, "user-1", "hello", "", 10)
	if err != nil {
		t.Fatalf("SearchFiles: %v", err)
	}
	if len(sr.Matches) != 2 || sr.Truncated {
		t.Fatalf("expected 2 matches (binary skipped), got %+v", sr)
	}
	srGlob, err := svc.SearchFiles(ctx, "user-1", "firecortex", "*.py", 10)
	if err != nil {
		t.Fatalf("SearchFiles glob: %v", err)
	}
	if len(srGlob.Matches) != 1 || srGlob.Matches[0].Path != "src/app.py" || srGlob.Matches[0].Line != 2 {
		t.Fatalf("unexpected glob search result: %+v", srGlob)
	}
	srCap, err := svc.SearchFiles(ctx, "user-1", "hello", "", 1)
	if err != nil {
		t.Fatalf("SearchFiles cap: %v", err)
	}
	if len(srCap.Matches) != 1 || !srCap.Truncated {
		t.Fatalf("expected truncated search at maxResults=1, got %+v", srCap)
	}

	// Move file into a new subdirectory.
	mv, err := svc.MoveEntry(ctx, "user-1", "notes.md", "docs/readme.md")
	if err != nil {
		t.Fatalf("MoveEntry: %v", err)
	}
	if mv.Src != "notes.md" || mv.Dst != "docs/readme.md" {
		t.Fatalf("unexpected MoveEntryResult: %+v", mv)
	}
	if _, err := svc.ReadFile(ctx, "user-1", "notes.md", 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected old path gone, got %v", err)
	}

	// Non-recursive delete of non-empty directory must fail.
	if err := svc.DeleteEntry(ctx, "user-1", "src", false); !errors.Is(err, ErrDirectoryNotEmpty) {
		t.Fatalf("expected ErrDirectoryNotEmpty, got %v", err)
	}
	// Recursive delete succeeds.
	if err := svc.DeleteEntry(ctx, "user-1", "src", true); err != nil {
		t.Fatalf("DeleteEntry recursive: %v", err)
	}
	if _, err := svc.ReadFile(ctx, "user-1", "src/app.py", 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected deleted file gone, got %v", err)
	}
}

func TestOpenRootSymlinkEscapeAndTraversalDefense(t *testing.T) {
	svc, _, auditBuf := newTestService(t, 1<<20, 1000, nil)
	ctx := WithAuditMeta(context.Background(), AuditMeta{ConversationID: "conv-sec", RequestID: "req-sec"})

	// Create sensitive host files OUTSIDE the user's workspace.
	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "host-secret.txt")
	const secretContent = "TOP_SECRET_HOST_CREDENTIALS"
	if err := os.WriteFile(secretPath, []byte(secretContent), 0o600); err != nil {
		t.Fatalf("write host secret: %v", err)
	}

	wsDir, err := svc.EnsureWorkspace("attacker")
	if err != nil {
		t.Fatalf("EnsureWorkspace: %v", err)
	}

	// Write a legitimate workspace file.
	if _, err := svc.WriteFile(ctx, "attacker", "safe.txt", []byte("safe-content"), false); err != nil {
		t.Fatalf("WriteFile safe: %v", err)
	}

	// Simulate an attacker inside a sandbox creating hostile symlinks inside /workspace.
	if err := os.Symlink(secretPath, filepath.Join(wsDir, "leak-abs.txt")); err != nil {
		t.Fatalf("symlink abs: %v", err)
	}
	relToSecret, err := filepath.Rel(wsDir, secretPath)
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}
	if err := os.Symlink(relToSecret, filepath.Join(wsDir, "leak-rel.txt")); err != nil {
		t.Fatalf("symlink rel: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(wsDir, "escape-dir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	// Also create a legitimate relative symlink strictly inside workspace.
	if err := os.Symlink("safe.txt", filepath.Join(wsDir, "ok-link.txt")); err != nil {
		t.Fatalf("symlink internal: %v", err)
	}

	// 1. Direct path traversal attempts must all be blocked as ErrSymlinkEscape.
	traversalPaths := []string{
		"../host-secret.txt",
		"/../host-secret.txt",
		"sub/../../host-secret.txt",
		"//etc/passwd",
	}
	for _, p := range traversalPaths {
		if _, err := svc.ReadFile(ctx, "attacker", p, 0, 0); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("ReadFile(%q) expected ErrSymlinkEscape, got %v", p, err)
		}
	}

	// 2. Reading through absolute, relative, and directory-chained escaping symlinks MUST be blocked.
	for _, p := range []string{"leak-abs.txt", "leak-rel.txt", "escape-dir/host-secret.txt"} {
		if _, err := svc.ReadFile(ctx, "attacker", p, 0, 0); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("ReadFile(%q) expected ErrSymlinkEscape, got %v", p, err)
		}
	}

	// 3. Writing through escaping symlinks MUST be blocked and host secret MUST remain unmodified.
	for _, p := range []string{"leak-abs.txt", "leak-rel.txt", "escape-dir/host-secret.txt", "escape-dir/new.txt"} {
		if _, err := svc.WriteFile(ctx, "attacker", p, []byte("pwned"), true); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("WriteFile(%q) expected ErrSymlinkEscape, got %v", p, err)
		}
	}
	gotSecret, err := os.ReadFile(secretPath)
	if err != nil || string(gotSecret) != secretContent {
		t.Fatalf("host secret was modified or unreadable: err=%v content=%q", err, string(gotSecret))
	}

	// 4. ListEntries, MoveEntry, DeleteEntry, and ValidateWorkdir targeting escaping directory symlink MUST be blocked.
	if _, err := svc.ListEntries(ctx, "attacker", "escape-dir", 1); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("ListEntries(escape-dir) expected ErrSymlinkEscape, got %v", err)
	}
	if _, err := svc.MoveEntry(ctx, "attacker", "escape-dir/host-secret.txt", "stolen.txt"); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("MoveEntry from escape-dir expected ErrSymlinkEscape, got %v", err)
	}
	if _, err := svc.MoveEntry(ctx, "attacker", "safe.txt", "escape-dir/pwned.txt"); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("MoveEntry into escape-dir expected ErrSymlinkEscape, got %v", err)
	}
	if err := svc.DeleteEntry(ctx, "attacker", "escape-dir/host-secret.txt", false); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("DeleteEntry through escape-dir expected ErrSymlinkEscape, got %v", err)
	}
	if _, err := svc.ValidateWorkdir(ctx, "attacker", "escape-dir"); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("ValidateWorkdir(escape-dir) expected ErrSymlinkEscape, got %v", err)
	}

	// 5. SearchFiles MUST NOT follow symlinks or leak host secret content.
	searchRes, err := svc.SearchFiles(ctx, "attacker", "TOP_SECRET", "", 10)
	if err != nil {
		t.Fatalf("SearchFiles: %v", err)
	}
	if len(searchRes.Matches) != 0 {
		t.Fatalf("SearchFiles leaked host secret via symlink: %+v", searchRes.Matches)
	}

	// 6. Legitimate internal relative symlink stays allowed by os.OpenRoot.
	okRead, err := svc.ReadFile(ctx, "attacker", "ok-link.txt", 0, 0)
	if err != nil || string(okRead.Content) != "safe-content" {
		t.Fatalf("expected internal relative symlink readable, got err=%v content=%q", err, string(okRead.Content))
	}

	// 7. Deleting the escaping symlink itself unlinks only the link inside workspace, never the host file.
	if err := svc.DeleteEntry(ctx, "attacker", "leak-abs.txt", false); err != nil {
		t.Fatalf("DeleteEntry(leak-abs.txt): %v", err)
	}
	if _, err := os.Stat(secretPath); err != nil {
		t.Fatalf("host secret deleted when removing symlink: %v", err)
	}

	// 8. Malicious userID values must be rejected.
	for _, badUID := range []string{"", ".", "..", "../other", "a/b", "a\\b", "bad user"} {
		if err := ValidateUserID(badUID); !errors.Is(err, ErrInvalidUserID) {
			t.Fatalf("ValidateUserID(%q) expected ErrInvalidUserID, got %v", badUID, err)
		}
	}

	// Verify counters and audit events recorded symlink rejections.
	_, symRej := svc.Counters()
	if symRej == 0 {
		t.Fatalf("expected symlinkRejections > 0")
	}
	if !strings.Contains(auditBuf.String(), audit.EventSymlinkRejected) {
		t.Fatalf("expected %s in audit log, got: %s", audit.EventSymlinkRejected, auditBuf.String())
	}
}

func TestByteAndInodeHardQuotas(t *testing.T) {
	ctx := WithAuditMeta(context.Background(), AuditMeta{ConversationID: "conv-q", RequestID: "req-q"})

	t.Run("ByteQuotaEnforced", func(t *testing.T) {
		svc, _, auditBuf := newTestService(t, 100, 100, nil)

		if _, err := svc.WriteFile(ctx, "u-bytes", "a.bin", bytes.Repeat([]byte("a"), 60), false); err != nil {
			t.Fatalf("initial write 60B: %v", err)
		}
		// Adding 50B would reach 110B > 100B -> rejected!
		_, err := svc.WriteFile(ctx, "u-bytes", "b.bin", bytes.Repeat([]byte("b"), 50), false)
		var qerr *QuotaExceededError
		if !errors.As(err, &qerr) || qerr.Resource != "bytes" {
			t.Fatalf("expected bytes QuotaExceededError, got %v", err)
		}
		if _, err := svc.ReadFile(ctx, "u-bytes", "b.bin", 0, 0); !errors.Is(err, ErrNotFound) {
			t.Fatalf("rejected file should not exist, got %v", err)
		}

		// Overwriting a.bin with 101B must fail and preserve original 60B content.
		if _, err := svc.WriteFile(ctx, "u-bytes", "a.bin", bytes.Repeat([]byte("x"), 101), false); !IsQuotaExceeded(err) {
			t.Fatalf("expected overwrite >100B rejected, got %v", err)
		}
		rd, err := svc.ReadFile(ctx, "u-bytes", "a.bin", 0, 0)
		if err != nil || len(rd.Content) != 60 {
			t.Fatalf("original file should be preserved at 60B, got err=%v len=%d", err, len(rd.Content))
		}

		// Overwriting a.bin to 80B succeeds, then writing 20B b.bin fills exactly 100B.
		if _, err := svc.WriteFile(ctx, "u-bytes", "a.bin", bytes.Repeat([]byte("a"), 80), false); err != nil {
			t.Fatalf("overwrite 80B: %v", err)
		}
		if _, err := svc.WriteFile(ctx, "u-bytes", "b.bin", bytes.Repeat([]byte("b"), 20), false); err != nil {
			t.Fatalf("write 20B at exact limit: %v", err)
		}
		info, err := svc.GetQuota(ctx, "u-bytes")
		if err != nil || info.UsedBytes != 100 || info.MaxBytes != 100 {
			t.Fatalf("unexpected quota info: %+v err=%v", info, err)
		}

		// Deleting a.bin frees 80B and allows another 70B write.
		if err := svc.DeleteEntry(ctx, "u-bytes", "a.bin", false); err != nil {
			t.Fatalf("DeleteEntry: %v", err)
		}
		if _, err := svc.WriteFile(ctx, "u-bytes", "c.bin", bytes.Repeat([]byte("c"), 70), false); err != nil {
			t.Fatalf("write after delete: %v", err)
		}

		qRej, _ := svc.Counters()
		if qRej < 2 {
			t.Fatalf("expected >=2 quota rejections, got %d", qRej)
		}
		if !strings.Contains(auditBuf.String(), audit.EventQuotaRejected) {
			t.Fatalf("expected %s in audit log", audit.EventQuotaRejected)
		}
	})

	t.Run("InodeQuotaEnforced", func(t *testing.T) {
		svc, _, _ := newTestService(t, 1<<20, 3, nil)

		// Creating d1/d2/d3/f.txt needs 4 inodes (> 3): must be rejected BEFORE creating d1.
		_, err := svc.WriteFile(ctx, "u-ino", "d1/d2/d3/f.txt", []byte("x"), true)
		var qerr *QuotaExceededError
		if !errors.As(err, &qerr) || qerr.Resource != "inodes" {
			t.Fatalf("expected inodes QuotaExceededError, got %v", err)
		}
		list, err := svc.ListEntries(ctx, "u-ino", "", 1)
		if err != nil || len(list.Entries) != 0 {
			t.Fatalf("expected no orphan directories created on rejected write, got %+v err=%v", list, err)
		}

		// Creating a/b/f.txt uses exactly 3 inodes (a, a/b, a/b/f.txt).
		if _, err := svc.WriteFile(ctx, "u-ino", "a/b/f.txt", []byte("ok"), true); err != nil {
			t.Fatalf("write 3 inodes: %v", err)
		}
		// 4th inode must fail.
		if _, err := svc.WriteFile(ctx, "u-ino", "extra.txt", []byte("no"), false); !IsQuotaExceeded(err) {
			t.Fatalf("expected 4th inode rejected, got %v", err)
		}
		// Overwriting existing file uses 0 new inodes and must succeed.
		if _, err := svc.WriteFile(ctx, "u-ino", "a/b/f.txt", []byte("updated"), false); err != nil {
			t.Fatalf("overwrite existing file at max inodes should succeed, got %v", err)
		}
		// Recursive delete frees all 3 inodes.
		if err := svc.DeleteEntry(ctx, "u-ino", "a", true); err != nil {
			t.Fatalf("DeleteEntry recursive: %v", err)
		}
		info, err := svc.GetQuota(ctx, "u-ino")
		if err != nil || info.UsedInodes != 0 || info.UsedBytes != 0 {
			t.Fatalf("expected 0 usage after recursive delete, got %+v err=%v", info, err)
		}
	})

	t.Run("ConcurrentQuotaSafety", func(t *testing.T) {
		svc, _, _ := newTestService(t, 1<<20, 10, nil)
		var wg sync.WaitGroup
		var succeeded int
		var mu sync.Mutex
		for i := 0; i < 25; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				name := fmt.Sprintf("f-%02d.txt", idx)
				if _, err := svc.WriteFile(ctx, "u-race", name, []byte("data"), false); err == nil {
					mu.Lock()
					succeeded++
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if succeeded != 10 {
			t.Fatalf("expected exactly 10 files to succeed under maxInodes=10, got %d", succeeded)
		}
		info, err := svc.GetQuota(ctx, "u-race")
		if err != nil || info.UsedInodes != 10 {
			t.Fatalf("expected usedInodes=10, got %+v err=%v", info, err)
		}
	})
}

type fakeQuotaBackend struct {
	ensured   int
	usedBytes int64
	usedIno   int64
	supported bool
}

func (f *fakeQuotaBackend) Name() string { return "fake-xfs" }
func (f *fakeQuotaBackend) EnsureUserQuota(_, _ string, _, _ int64) error {
	f.ensured++
	if !f.supported {
		return ErrProjectQuotaUnsupported
	}
	return nil
}
func (f *fakeQuotaBackend) GetUsage(_, _ string) (int64, int64, bool, error) {
	if !f.supported {
		return 0, 0, false, ErrProjectQuotaUnsupported
	}
	return f.usedBytes, f.usedIno, true, nil
}

func TestPluggableQuotaBackendAndSnapshots(t *testing.T) {
	backend := &fakeQuotaBackend{supported: true, usedBytes: 512, usedIno: 7}
	svc, _, _ := newTestService(t, 4096, 100, backend)
	ctx := context.Background()

	q, err := svc.GetQuota(ctx, "u-xfs")
	if err != nil {
		t.Fatalf("GetQuota: %v", err)
	}
	if backend.ensured == 0 || q.UsedBytes != 512 || q.UsedInodes != 7 {
		t.Fatalf("expected fake backend usage 512/7, got %+v ensured=%d", q, backend.ensured)
	}
	if ProjectIDForUser("u-xfs") < 10000 {
		t.Fatalf("expected deterministic project ID >= 10000")
	}

	// Test Snapshot & DiffSnapshots (created, same-size modified, deleted).
	if _, err := svc.WriteFile(ctx, "u-snap", "keep.txt", []byte("aaaa"), false); err != nil {
		t.Fatalf("write keep: %v", err)
	}
	if _, err := svc.WriteFile(ctx, "u-snap", "remove.txt", []byte("bye"), false); err != nil {
		t.Fatalf("write remove: %v", err)
	}
	before, err := svc.Snapshot("u-snap")
	if err != nil {
		t.Fatalf("Snapshot before: %v", err)
	}

	// Same-size overwrite + create + delete.
	if _, err := svc.WriteFile(ctx, "u-snap", "keep.txt", []byte("bbbb"), false); err != nil {
		t.Fatalf("overwrite keep: %v", err)
	}
	if _, err := svc.WriteFile(ctx, "u-snap", "new.txt", []byte("hello"), false); err != nil {
		t.Fatalf("write new: %v", err)
	}
	if err := svc.DeleteEntry(ctx, "u-snap", "remove.txt", false); err != nil {
		t.Fatalf("delete remove: %v", err)
	}
	after, err := svc.Snapshot("u-snap")
	if err != nil {
		t.Fatalf("Snapshot after: %v", err)
	}
	diff := DiffSnapshots(before, after)
	if len(diff) != 3 {
		t.Fatalf("expected 3 changed artifacts, got %+v", diff)
	}
	expected := map[string]string{
		"keep.txt":   "modified",
		"new.txt":    "created",
		"remove.txt": "deleted",
	}
	for _, ch := range diff {
		if expected[ch.Path] != ch.Action {
			t.Fatalf("unexpected diff item %+v", ch)
		}
	}
}

func TestFIFOOpenDoSDefenseAndDanglingSymlinkQuota(t *testing.T) {
	ctx := context.Background()

	t.Run("FIFORejectedWithoutBlocking", func(t *testing.T) {
		svc, _, _ := newTestService(t, 1<<20, 100, nil)
		wsDir, err := svc.EnsureWorkspace("u-fifo")
		if err != nil {
			t.Fatalf("EnsureWorkspace: %v", err)
		}
		fifoPath := filepath.Join(wsDir, "hang.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		if err := os.Symlink("hang.fifo", filepath.Join(wsDir, "link-to-fifo")); err != nil {
			t.Fatalf("Symlink to fifo: %v", err)
		}

		// Direct and symlinked FIFO ReadFile/WriteFile must fail immediately with ErrNotRegularFile.
		for _, target := range []string{"hang.fifo", "link-to-fifo"} {
			if _, err := svc.ReadFile(ctx, "u-fifo", target, 0, 0); !errors.Is(err, ErrNotRegularFile) {
				t.Fatalf("ReadFile(%q) expected ErrNotRegularFile, got %v", target, err)
			}
			if _, err := svc.WriteFile(ctx, "u-fifo", target, []byte("x"), false); !errors.Is(err, ErrNotRegularFile) {
				t.Fatalf("WriteFile(%q) expected ErrNotRegularFile, got %v", target, err)
			}
		}
		// SearchFiles and Snapshot must skip FIFOs cleanly without blocking.
		if _, err := svc.SearchFiles(ctx, "u-fifo", "anything", "", 10); err != nil {
			t.Fatalf("SearchFiles with fifo: %v", err)
		}
		if _, err := svc.Snapshot("u-fifo"); err != nil {
			t.Fatalf("Snapshot with fifo: %v", err)
		}
	})

	t.Run("DanglingSymlinkRespectsInodeQuotaAndRejectsLoops", func(t *testing.T) {
		svc, _, _ := newTestService(t, 1<<20, 1, nil)
		wsDir, err := svc.EnsureWorkspace("u-dangle")
		if err != nil {
			t.Fatalf("EnsureWorkspace: %v", err)
		}
		// Plant dangling internal symlink (uses 1 inode out of maxInodes=1).
		if err := os.Symlink("new-target.txt", filepath.Join(wsDir, "dangling")); err != nil {
			t.Fatalf("Symlink dangling: %v", err)
		}
		// Writing through dangling symlink would create new-target.txt (2nd inode > maxInodes=1) -> must reject!
		_, err = svc.WriteFile(ctx, "u-dangle", "dangling", []byte("boom"), false)
		var qerr *QuotaExceededError
		if !errors.As(err, &qerr) || qerr.Resource != "inodes" {
			t.Fatalf("expected inodes QuotaExceededError for dangling symlink write, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(wsDir, "new-target.txt")); !os.IsNotExist(statErr) {
			t.Fatalf("target file should not have been created on quota rejection")
		}

		// With maxInodes=2, writing through dangling symlink succeeds and counts 2 inodes.
		svc2, _, _ := newTestService(t, 1<<20, 2, nil)
		wsDir2, err := svc2.EnsureWorkspace("u-dangle2")
		if err != nil {
			t.Fatalf("EnsureWorkspace 2: %v", err)
		}
		if err := os.Symlink("new-target.txt", filepath.Join(wsDir2, "dangling")); err != nil {
			t.Fatalf("Symlink dangling 2: %v", err)
		}
		if _, err := svc2.WriteFile(ctx, "u-dangle2", "dangling", []byte("ok"), false); err != nil {
			t.Fatalf("WriteFile through dangling symlink with budget: %v", err)
		}
		qInfo, err := svc2.GetQuota(ctx, "u-dangle2")
		if err != nil || qInfo.UsedInodes != 2 || qInfo.UsedBytes != 2 {
			t.Fatalf("expected usedInodes=2 usedBytes=2, got %+v err=%v", qInfo, err)
		}

		// Symlink loop must fail cleanly instead of being treated as a dangling symlink.
		svcLoop, _, _ := newTestService(t, 1<<20, 10, nil)
		wsLoop, _ := svcLoop.EnsureWorkspace("u-loop")
		_ = os.Symlink("b", filepath.Join(wsLoop, "a"))
		_ = os.Symlink("a", filepath.Join(wsLoop, "b"))
		if _, err := svcLoop.WriteFile(ctx, "u-loop", "a", []byte("x"), false); err == nil {
			t.Fatalf("expected symlink loop write to fail")
		}
	})
}
