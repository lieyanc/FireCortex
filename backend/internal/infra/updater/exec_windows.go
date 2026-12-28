//go:build windows

package updater

import (
	"errors"

	"go.uber.org/zap"
)

func cleanupSuccessfulBackup(*zap.Logger) {}

// TryRollbackFailedStartup is a no-op on Windows where in-place Go OTA is not supported.
func TryRollbackFailedStartup() (bool, error) {
	return false, nil
}

// Windows cannot replace a running executable in place and is not a server OTA target.
func (u *Updater) replaceProcess(string, string, string) error {
	return errors.New("self-update is not supported on windows")
}
