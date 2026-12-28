//go:build !windows

package updater

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func setTestExecHooks(t *testing.T, exePath string, execFn func(string, []string, []string) error) {
	t.Helper()
	origResolved := resolvedExecutable
	origExec := execBinary
	resolvedExecutable = func() (string, error) { return exePath, nil }
	if execFn != nil {
		execBinary = execFn
	}
	t.Cleanup(func() {
		resolvedExecutable = origResolved
		execBinary = origExec
	})
}

func TestValidRollbackMarkerRequiresExactBackupPath(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "firecortex")
	t.Setenv(updateRollbackEnv, "")
	if validRollbackMarker(executable) {
		t.Fatal("missing update marker authorized rollback")
	}
	t.Setenv(updateRollbackEnv, executable+".bak.other")
	if validRollbackMarker(executable) {
		t.Fatal("mismatched update marker authorized rollback")
	}
	t.Setenv(updateRollbackEnv, executable+".bak")
	if !validRollbackMarker(executable) {
		t.Fatal("exact update backup marker did not authorize rollback")
	}
}

func TestReplaceProcessStagesAtomicallyAndInjectsRollbackEnv(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "firecortex")
	oldBytes := []byte("old-firecortex-binary")
	newBytes := []byte("new-firecortex-binary")
	if err := os.WriteFile(executable, oldBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	downloadPath := filepath.Join(t.TempDir(), "firecortex-v0.6.0")
	if err := os.WriteFile(downloadPath, newBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(updateRollbackEnv, "")

	var execCalled bool
	var execPath string
	var execEnv []string
	setTestExecHooks(t, executable, func(path string, _ []string, env []string) error {
		execCalled = true
		execPath = path
		execEnv = append([]string(nil), env...)
		return nil
	})

	beforeCalled := false
	u := testUpdater(Config{}, RestartHooks{
		BeforeExec: func(tag string) error {
			beforeCalled = true
			if tag != "v0.6.0" {
				t.Fatalf("unexpected tag %q", tag)
			}
			// Before BeforeExec runs, the live binary must still be intact.
			cur, err := os.ReadFile(executable)
			if err != nil || string(cur) != string(oldBytes) {
				t.Fatalf("executable modified before BeforeExec: %q %v", cur, err)
			}
			return nil
		},
	})

	if err := u.applyUpdate(downloadPath, "v0.6.0", sha256Hex(newBytes)); err != nil {
		t.Fatalf("applyUpdate: %v", err)
	}
	if !beforeCalled || !execCalled || execPath != executable {
		t.Fatalf("hooks/exec mismatch: before=%v exec=%v path=%q", beforeCalled, execCalled, execPath)
	}
	wantEnv := updateRollbackEnv + "=" + executable + ".bak"
	if !slices.Contains(execEnv, wantEnv) {
		t.Fatalf("exec env missing %q", wantEnv)
	}
	gotLive, err := os.ReadFile(executable)
	if err != nil || string(gotLive) != string(newBytes) {
		t.Fatalf("live binary = %q, %v; want new binary", gotLive, err)
	}
	info, err := os.Stat(executable)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("live binary mode = %o, err = %v; want 0755", info.Mode().Perm(), err)
	}
	gotBak, err := os.ReadFile(executable + ".bak")
	if err != nil || string(gotBak) != string(oldBytes) {
		t.Fatalf("backup binary = %q, %v; want old binary", gotBak, err)
	}
	if _, err := os.Stat(downloadPath); !os.IsNotExist(err) {
		t.Fatalf("downloaded temp file should be removed, err = %v", err)
	}

	// ConfirmHealthy must remove .bak and .failed and clear the rollback env var.
	if err := os.WriteFile(executable+".failed", []byte("stale-failed"), 0o755); err != nil {
		t.Fatal(err)
	}
	u.ConfirmHealthy()
	if _, err := os.Stat(executable + ".bak"); !os.IsNotExist(err) {
		t.Fatalf(".bak was not removed by ConfirmHealthy: %v", err)
	}
	if _, err := os.Stat(executable + ".failed"); !os.IsNotExist(err) {
		t.Fatalf(".failed was not removed by ConfirmHealthy: %v", err)
	}
	if got := os.Getenv(updateRollbackEnv); got != "" {
		t.Fatalf("%s not cleared after ConfirmHealthy: %q", updateRollbackEnv, got)
	}
}

func TestReplaceProcessRestoresBackupWhenExecFails(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "firecortex")
	oldBytes := []byte("old-firecortex-binary")
	newBytes := []byte("new-firecortex-binary")
	if err := os.WriteFile(executable, oldBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	downloadPath := filepath.Join(t.TempDir(), "firecortex-v0.6.0")
	if err := os.WriteFile(downloadPath, newBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(updateRollbackEnv, "")

	setTestExecHooks(t, executable, func(string, []string, []string) error {
		return errors.New("exec format error")
	})

	execFailureNotified := false
	u := testUpdater(Config{}, RestartHooks{
		OnExecFailure: func(error) { execFailureNotified = true },
	})
	err := u.applyUpdate(downloadPath, "v0.6.0", sha256Hex(newBytes))
	if err == nil || !strings.Contains(err.Error(), "exec new binary") {
		t.Fatalf("expected exec error, got %v", err)
	}
	if !execFailureNotified {
		t.Fatal("OnExecFailure hook was not called")
	}
	gotLive, err := os.ReadFile(executable)
	if err != nil || string(gotLive) != string(oldBytes) {
		t.Fatalf("live binary not restored after exec failure: %q %v", gotLive, err)
	}
	if got := os.Getenv(updateRollbackEnv); got != "" {
		t.Fatalf("%s should be unset after failed exec, got %q", updateRollbackEnv, got)
	}
}

func TestTryRollbackFailedStartupRestoresBackupAndPreservesFailedBinary(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "firecortex")
	oldBytes := []byte("known-good-binary")
	badBytes := []byte("broken-new-binary")
	if err := os.WriteFile(executable, badBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable+".bak", oldBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	var rolledBackPath string
	var rolledBackEnv []string
	setTestExecHooks(t, executable, func(path string, _ []string, env []string) error {
		rolledBackPath = path
		rolledBackEnv = append([]string(nil), env...)
		return nil
	})

	// Without matching env marker, rollback does not trigger.
	t.Setenv(updateRollbackEnv, "")
	if attempted, err := TryRollbackFailedStartup(); attempted || err != nil {
		t.Fatalf("unexpected rollback without marker: attempted=%v err=%v", attempted, err)
	}

	// With exact marker, .bak replaces executable and broken binary is saved to .failed.
	t.Setenv(updateRollbackEnv, executable+".bak")
	attempted, err := TryRollbackFailedStartup()
	if !attempted || err != nil {
		t.Fatalf("TryRollbackFailedStartup() = (%v, %v), want (true, nil)", attempted, err)
	}
	if rolledBackPath != executable {
		t.Fatalf("exec path = %q, want %q", rolledBackPath, executable)
	}
	for _, entry := range rolledBackEnv {
		if strings.HasPrefix(entry, updateRollbackEnv+"=") {
			t.Fatalf("rollback exec env must strip %s, found %q", updateRollbackEnv, entry)
		}
	}
	gotLive, err := os.ReadFile(executable)
	if err != nil || string(gotLive) != string(oldBytes) {
		t.Fatalf("restored binary = %q, %v; want old binary", gotLive, err)
	}
	gotFailed, err := os.ReadFile(executable + ".failed")
	if err != nil || string(gotFailed) != string(badBytes) {
		t.Fatalf("preserved failed binary = %q, %v; want bad binary", gotFailed, err)
	}
	if _, err := os.Stat(executable + ".bak"); !os.IsNotExist(err) {
		t.Fatalf(".bak should have been moved into executable, err = %v", err)
	}
	// Calling cleanupSuccessfulBackup without marker is a safe no-op.
	t.Setenv(updateRollbackEnv, "")
	cleanupSuccessfulBackup(zap.NewNop())
	if _, err := os.Stat(executable + ".failed"); err != nil {
		t.Fatalf("cleanup without marker removed .failed: %v", err)
	}
}
