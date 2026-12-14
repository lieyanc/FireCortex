package agent

import "github.com/lieyanc/FireCortex/backend/internal/shared/apperr"

var (
	ErrAgentDisabled           = apperr.New("agent.disabled", "agent workspace runtime is not enabled")
	ErrAgentUnavailable        = apperr.New("agent.unavailable", "agent runtime backend is unavailable")
	ErrInvalidInput            = apperr.New("agent.invalid_input", "invalid agent request")
	ErrRunNotFound             = apperr.New("agent.run_not_found", "agent run not found")
	ErrApprovalNotFound        = apperr.New("agent.approval_not_found", "agent approval not found")
	ErrApprovalAlreadyResolved = apperr.New("agent.approval_already_resolved", "agent approval has already been resolved")
	ErrConversationNotFound    = apperr.New("agent.conversation_not_found", "conversation not found")
	ErrModelUnavailable        = apperr.New("agent.model_unavailable", "no available model for agent run")
)
