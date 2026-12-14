package workspace

import "github.com/lieyanc/FireCortex/backend/internal/shared/apperr"

var (
	errPathRequired         = apperr.New("workspace.path_required", "path is required")
	errQueryRequired        = apperr.New("workspace.query_required", "query is required")
	errFileRequired         = apperr.New("workspace.file_required", "file is required")
	errInvalidBase64Content = apperr.New("workspace.invalid_base64", "invalid base64 file content")
	errInvalidFileUpload    = apperr.New("workspace.invalid_upload", "failed to read uploaded file")
)
