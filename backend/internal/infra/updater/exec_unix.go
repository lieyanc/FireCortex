//go:build !windows

package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"go.uber.org/zap"
)

const updateRollbackEnv = "FIRECORTEX_UPDATE_ROLLBACK_FILE"

var (
	execBinary         = syscall.Exec
	resolvedExecutable = defaultResolvedExecutable
)

func cleanupSuccessfulBackup(logger *zap.Logger) {
	executable, err := resolvedExecutable()
	if err != nil {
		return
	}
	if !validRollbackMarker(executable) {
		return
	}
	defer os.Unsetenv(updateRollbackEnv)
	for _, path := range []string{executable + ".bak", executable + ".failed"} {
		if err := os.Remove(path); err == nil && logger != nil {
			logger.Info("self_update_removed_rollback_file", zap.String("path", path))
		}
	}
}

// TryRollbackFailedStartup restores the previous binary when a freshly applied
// OTA update fails during startup, preserving the broken binary as .failed and
// re-executing the restored binary in place.
func TryRollbackFailedStartup() (bool, error) {
	executable, err := resolvedExecutable()
	if err != nil {
		return false, err
	}
	if !validRollbackMarker(executable) {
		return false, nil
	}
	backupPath := executable + ".bak"
	if _, err := os.Stat(backupPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect update backup: %w", err)
	}

	failedPath := executable + ".failed"
	if err := os.Remove(failedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("remove stale failed update: %w", err)
	}
	// Snapshot via hard link rather than moving executable away, so the install
	// path never briefly stops existing.
	if err := snapshotFile(executable, failedPath); err != nil {
		return true, fmt.Errorf("preserve failed update: %w", err)
	}
	if err := os.Rename(backupPath, executable); err != nil {
		removeErr := os.Remove(failedPath)
		return true, errors.Join(fmt.Errorf("restore update backup: %w", err), wrapRollbackError(removeErr))
	}
	_ = syncDirectory(filepath.Dir(executable))
	if err := execBinary(executable, os.Args, envWithoutKey(os.Environ(), updateRollbackEnv)); err != nil {
		removeErr := os.Remove(executable)
		restoreErr := os.Rename(failedPath, executable)
		_ = syncDirectory(filepath.Dir(executable))
		return true, errors.Join(fmt.Errorf("exec rollback binary: %w", err), wrapRollbackError(removeErr), wrapRollbackError(restoreErr))
	}
	return true, nil
}

func (u *Updater) replaceProcess(newBinaryPath, tag, expectedHash string) error {
	executable, err := resolvedExecutable()
	if err != nil {
		return err
	}
	directory := filepath.Dir(executable)
	stage, err := os.CreateTemp(directory, ".firecortex-update-*")
	if err != nil {
		return fmt.Errorf("create install staging file: %w", err)
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath)
	if err := stage.Chmod(0o755); err != nil {
		_ = stage.Close()
		return fmt.Errorf("chmod staged binary: %w", err)
	}
	if err := copyFileContents(newBinaryPath, stage); err != nil {
		_ = stage.Close()
		return fmt.Errorf("stage new binary: %w", err)
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		return fmt.Errorf("sync staged binary metadata: %w", err)
	}
	if err := stage.Close(); err != nil {
		return fmt.Errorf("close staged binary: %w", err)
	}
	// Re-verify the exact staged bytes that os.Rename will make executable.
	if err := verifyFileDigest(stagePath, expectedHash); err != nil {
		return fmt.Errorf("verify staged binary: %w", err)
	}

	backupPath := executable + ".bak"
	if err := os.Remove(backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale backup: %w", err)
	}
	if u.hooks.BeforeExec != nil {
		if err := u.hooks.BeforeExec(tag); err != nil {
			return fmt.Errorf("prepare restart: %w", err)
		}
	}

	// Snapshot the old inode with a hard link rather than renaming it away, so
	// the executable path stays resolvable throughout the swap.
	if err := snapshotFile(executable, backupPath); err != nil {
		return u.failAfterStop(fmt.Errorf("back up current binary: %w", err))
	}
	if err := os.Rename(stagePath, executable); err != nil {
		removeErr := os.Remove(backupPath)
		return u.failAfterStop(errors.Join(fmt.Errorf("install staged binary: %w", err), wrapRollbackError(removeErr)))
	}
	if err := syncDirectory(directory); err != nil {
		u.logger.Warn("self_update_sync_dir_failed", zap.String("dir", directory), zap.Error(err))
	}
	_ = os.Remove(newBinaryPath)
	u.markApplyComplete()
	u.logger.Info("self_update_restarting", zap.String("tag", tag))
	_ = u.logger.Sync()

	if err := os.Setenv(updateRollbackEnv, backupPath); err != nil {
		removeErr := os.Remove(executable)
		rollbackErr := os.Rename(backupPath, executable)
		_ = syncDirectory(directory)
		return u.failAfterStop(errors.Join(fmt.Errorf("set update rollback marker: %w", err), wrapRollbackError(removeErr), wrapRollbackError(rollbackErr)))
	}
	if err := execBinary(executable, os.Args, os.Environ()); err != nil {
		_ = os.Unsetenv(updateRollbackEnv)
		removeErr := os.Remove(executable)
		rollbackErr := os.Rename(backupPath, executable)
		_ = syncDirectory(directory)
		return u.failAfterStop(errors.Join(fmt.Errorf("exec new binary: %w", err), wrapRollbackError(removeErr), wrapRollbackError(rollbackErr)))
	}
	return nil
}

func validRollbackMarker(executable string) bool {
	marker := strings.TrimSpace(os.Getenv(updateRollbackEnv))
	if marker == "" {
		return false
	}
	return filepath.Clean(marker) == filepath.Clean(executable+".bak")
}

func envWithoutKey(environ []string, key string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(environ))
	for _, entry := range environ {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// snapshotFile creates a second name for source's current contents at
// destination without unlinking source. A hard link is preferred; filesystems
// that disallow links fall back to a full synced copy.
func snapshotFile(source, destination string) error {
	if err := os.Link(source, destination); err == nil {
		return nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(destination)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(destination)
		return err
	}
	return out.Close()
}

func copyFileContents(source string, destination *os.File) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	if _, err := io.Copy(destination, input); err != nil {
		return err
	}
	return destination.Sync()
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func defaultResolvedExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve executable symlinks: %w", err)
	}
	return executable, nil
}

func wrapRollbackError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("rollback failed: %w", err)
}
