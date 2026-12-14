package agent

import "github.com/lieyanc/FireCortex/backend/internal/shared/apperr"

var (
	errInvalidRunID      = apperr.New("agent.invalid_run_id", "invalid agent run id")
	errInvalidApprovalID = apperr.New("agent.invalid_approval_id", "invalid approval id")
)
