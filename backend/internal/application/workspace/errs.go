package workspace

import "github.com/lieyanc/FireCortex/backend/internal/shared/apperr"

var (
	ErrWorkspaceDisabled    = apperr.New("workspace.disabled", "agent workspace is not enabled")
	ErrWorkspaceUnavailable = apperr.New("workspace.unavailable", "agent workspace service is unavailable")
	ErrInvalidInput         = apperr.New("workspace.invalid_input", "invalid workspace request")
	ErrInvalidPath          = apperr.New("workspace.invalid_path", "invalid workspace path")
	ErrForbiddenPath        = apperr.New("workspace.forbidden_path", "workspace path is not allowed")
	ErrEntryNotFound        = apperr.New("workspace.not_found", "workspace entry not found")
	ErrConflict             = apperr.New("workspace.conflict", "workspace operation conflict")
	ErrQuotaExceeded        = apperr.New("workspace.quota_exceeded", "workspace storage quota exceeded")
	ErrFileTooLarge         = apperr.New("workspace.file_too_large", "file exceeds maximum allowed size")
)
