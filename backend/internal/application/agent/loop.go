package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lieyanc/FireCortex/backend/internal/application/channel"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/ports/llm"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/background"
	"go.uber.org/zap"
)

const (
	streamDeltaFlushBytes    = 256
	streamDeltaFlushInterval = 120 * time.Millisecond
	approvalPollInterval     = 1 * time.Second
)

type runLoopParams struct {
	run                  domainagent.Run
	route                *channel.ResolvedRoute
	toolIDs              []uint
	requireApprovalTools []string
	meta                 RequestMeta
}

func (s *Service) executeRunLoop(ctx context.Context, params runLoopParams) {
	run := params.run
	route := params.route
	toolbox := s.buildToolbox(ctx, params.toolIDs, params.requireApprovalTools)

	toolNames := make([]string, 0, len(toolbox.definitions))
	for _, def := range toolbox.definitions {
		toolNames = append(toolNames, def.Name)
	}
	s.emitEvent(ctx, run.RunID, domainagent.EventTypePlan, map[string]any{
		"prompt":   run.Prompt,
		"model":    run.ModelName,
		"maxSteps": run.MaxSteps,
		"tools":    toolNames,
	})

	referer, title := s.llmAttribution()
	routeConfig := buildAgentRouteConfig(route, referer, title)
	messages := []llm.Message{
		{Role: "system", Content: agentSystemPrompt()},
		{Role: "user", Content: run.Prompt},
	}

	stepCount := 0
	var lastOutput *llm.GenerateOutput

	for step := 1; step <= run.MaxSteps; step++ {
		if ctx.Err() != nil {
			s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
			return
		}
		stepCount = step
		s.updateRunProgress(ctx, run.RunID, stepCount)

		output, err := s.invokeAgentStepLLM(ctx, run, route, routeConfig, messages, toolbox.definitions, false)
		if err != nil {
			if ctx.Err() != nil {
				s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
				return
			}
			s.routeResolver.MarkRouteFailure(ctx, route, err)
			s.finalizeRunFailed(ctx, run.RunID, stepCount, err.Error())
			return
		}
		s.routeResolver.MarkRouteSuccess(ctx, route)
		lastOutput = output

		if len(output.ToolCalls) == 0 {
			s.finalizeRunCompleted(ctx, run.RunID, stepCount, strings.TrimSpace(output.Text))
			return
		}

		assistantMsg := llm.Message{
			Role:      "assistant",
			Content:   output.Text,
			ToolCalls: output.ToolCalls,
		}
		if output.Reasoning != nil {
			assistantMsg.ReasoningContent = output.Reasoning.Text
		}

		toolResults := make([]llm.ToolResult, 0, len(output.ToolCalls))
		for _, call := range output.ToolCalls {
			if ctx.Err() != nil {
				s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
				return
			}
			result, canceled := s.handleSingleToolCall(ctx, run, step, params.meta.RequestID, toolbox, call)
			if canceled {
				s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
				return
			}
			toolResults = append(toolResults, result)
		}

		messages = append(messages,
			assistantMsg,
			llm.Message{
				Role:        "tool",
				ToolResults: toolResults,
			},
		)
	}

	// 达到最大步数上限后，执行一次禁用工具的收敛总结。
	if ctx.Err() != nil {
		s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
		return
	}
	synthesisMessages := append(messages, llm.Message{
		Role:    "user",
		Content: "The maximum step limit has been reached. Do not call any more tools; provide the best possible final answer summarizing your findings and any remaining gaps.",
	})
	finalOut, err := s.invokeAgentStepLLM(ctx, run, route, routeConfig, synthesisMessages, nil, true)
	if err != nil {
		if ctx.Err() != nil {
			s.finalizeRunCanceled(ctx, run.RunID, stepCount, "run canceled")
			return
		}
		if lastOutput != nil && strings.TrimSpace(lastOutput.Text) != "" {
			s.finalizeRunCompleted(ctx, run.RunID, stepCount, strings.TrimSpace(lastOutput.Text))
			return
		}
		s.finalizeRunFailed(ctx, run.RunID, stepCount, err.Error())
		return
	}
	s.finalizeRunCompleted(ctx, run.RunID, stepCount, strings.TrimSpace(finalOut.Text))
}

func (s *Service) handleSingleToolCall(
	ctx context.Context,
	run domainagent.Run,
	step int,
	requestID string,
	toolbox agentToolbox,
	call llm.ToolCall,
) (llm.ToolResult, bool) {
	tool, known := toolbox.byModelName[call.ToolName]
	source := ""
	if known {
		source = tool.source
	}

	s.emitEvent(ctx, run.RunID, domainagent.EventTypeToolCall, map[string]any{
		"step":       step,
		"toolCallId": call.ToolCallID,
		"toolName":   call.ToolName,
		"toolSource": source,
		"arguments":  parseRawJSONOrString(call.ArgumentsJSON),
	})

	if !known {
		errMsg := fmt.Sprintf("unknown tool %q", call.ToolName)
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeToolOutput, map[string]any{
			"step":       step,
			"toolCallId": call.ToolCallID,
			"toolName":   call.ToolName,
			"toolSource": source,
			"status":     "error",
			"error":      errMsg,
		})
		return llm.ToolResult{
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			Status:     "error",
			Error:      errMsg,
			OutputJSON: marshalToolOutput(map[string]any{"error": errMsg}),
		}, false
	}

	if tool.requiresApproval {
		decision, canceled := s.requestAndAwaitApproval(ctx, run, tool, call)
		if canceled {
			return llm.ToolResult{}, true
		}
		if decision.status != domainagent.ApprovalStatusApproved {
			reason := fmt.Sprintf("tool execution %s by user policy", decision.status)
			if decision.status == domainagent.ApprovalStatusExpired {
				reason = "tool execution approval expired before a user decision was provided"
			}
			if strings.TrimSpace(decision.note) != "" {
				reason = reason + ": " + strings.TrimSpace(decision.note)
			}
			outputJSON := marshalToolOutput(map[string]any{
				"status": decision.status,
				"error":  reason,
				"note":   decision.note,
			})
			s.emitEvent(ctx, run.RunID, domainagent.EventTypeToolOutput, map[string]any{
				"step":       step,
				"toolCallId": call.ToolCallID,
				"toolName":   call.ToolName,
				"toolSource": source,
				"status":     decision.status,
				"output":     parseRawJSONOrString(outputJSON),
				"error":      reason,
			})
			return llm.ToolResult{
				ToolCallID: call.ToolCallID,
				ToolName:   call.ToolName,
				Status:     decision.status,
				Error:      reason,
				OutputJSON: outputJSON,
			}, false
		}
	}

	startedAt := time.Now()
	outputJSON, execErr := s.executeToolCall(ctx, run, requestID, tool, call)
	durationMS := time.Since(startedAt).Milliseconds()
	if execErr != nil {
		if ctx.Err() != nil {
			return llm.ToolResult{}, true
		}
		errMsg := execErr.Error()
		s.emitEvent(ctx, run.RunID, domainagent.EventTypeToolOutput, map[string]any{
			"step":       step,
			"toolCallId": call.ToolCallID,
			"toolName":   call.ToolName,
			"toolSource": source,
			"status":     "error",
			"error":      errMsg,
			"durationMs": durationMS,
		})
		return llm.ToolResult{
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			Status:     "error",
			Error:      errMsg,
			OutputJSON: marshalToolOutput(map[string]any{"error": errMsg}),
		}, false
	}

	s.emitEvent(ctx, run.RunID, domainagent.EventTypeToolOutput, map[string]any{
		"step":       step,
		"toolCallId": call.ToolCallID,
		"toolName":   call.ToolName,
		"toolSource": source,
		"status":     "completed",
		"output":     parseRawJSONOrString(outputJSON),
		"durationMs": durationMS,
	})
	return llm.ToolResult{
		ToolCallID: call.ToolCallID,
		ToolName:   call.ToolName,
		Status:     "completed",
		OutputJSON: outputJSON,
	}, false
}

func (s *Service) requestAndAwaitApproval(
	ctx context.Context,
	run domainagent.Run,
	tool resolvedTool,
	call llm.ToolCall,
) (approvalDecision, bool) {
	approvalID := "agapr_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now().UTC()
	expiresAt := now.Add(s.resolveHITLTimeout())
	summary := fmt.Sprintf("Approve execution of %s (%s)", tool.rawName, tool.source)
	argsJSON := strings.TrimSpace(call.ArgumentsJSON)
	if argsJSON == "" {
		argsJSON = "{}"
	}

	approval := &domainagent.Approval{
		ApprovalID:     approvalID,
		RunID:          run.RunID,
		UserID:         run.UserID,
		ConversationID: run.ConversationID,
		ToolName:       tool.rawName,
		ToolSource:     tool.source,
		RiskLevel:      tool.riskLevel,
		Summary:        summary,
		ArgumentsJSON:  argsJSON,
		Status:         domainagent.ApprovalStatusPending,
		ExpiresAt:      &expiresAt,
		CreatedAt:      now,
	}

	waitCh := s.registerApprovalWaiter(approvalID)
	defer s.unregisterApprovalWaiter(approvalID)

	persistCtx, persistCancel := background.WithTimeout(ctx, 5*time.Second)
	err := s.repo.CreateApproval(persistCtx, approval)
	persistCancel()
	if err != nil {
		s.logger.Warn("agent_create_approval_failed", zap.String("run_id", run.RunID), zap.Error(err))
		return approvalDecision{status: domainagent.ApprovalStatusRejected, note: "failed to persist approval"}, false
	}

	waitingStatus := domainagent.RunStatusWaitingApproval
	s.updateRunStatus(ctx, run.RunID, waitingStatus)

	s.emitEvent(ctx, run.RunID, domainagent.EventTypeApprovalRequired, map[string]any{
		"approvalId": approvalID,
		"toolCallId": call.ToolCallID,
		"toolName":   tool.rawName,
		"toolSource": tool.source,
		"riskLevel":  tool.riskLevel,
		"summary":    summary,
		"arguments":  parseRawJSONOrString(argsJSON),
		"expiresAt":  expiresAt,
	})

	timer := time.NewTimer(time.Until(expiresAt))
	defer timer.Stop()
	pollTicker := time.NewTicker(approvalPollInterval)
	defer pollTicker.Stop()

	var decision approvalDecision
	for {
		select {
		case <-ctx.Done():
			expCtx, expCancel := background.WithTimeout(ctx, 3*time.Second)
			_, _ = s.repo.ExpirePendingApproval(expCtx, approvalID, time.Now().UTC())
			expCancel()
			return approvalDecision{}, true

		case d := <-waitCh:
			decision = d
			goto resolved

		case <-pollTicker.C:
			current, getErr := s.repo.GetApprovalByID(ctx, run.UserID, approvalID)
			if getErr == nil && current != nil && current.Status != domainagent.ApprovalStatusPending {
				decision = approvalDecision{status: current.Status, note: current.DecisionNote}
				goto resolved
			}

		case <-timer.C:
			expCtx, expCancel := background.WithTimeout(ctx, 5*time.Second)
			expiredNow, _ := s.repo.ExpirePendingApproval(expCtx, approvalID, time.Now().UTC())
			if expiredNow {
				decision = approvalDecision{status: domainagent.ApprovalStatusExpired}
			} else if current, getErr := s.repo.GetApprovalByID(expCtx, run.UserID, approvalID); getErr == nil && current != nil {
				decision = approvalDecision{status: current.Status, note: current.DecisionNote}
			} else {
				decision = approvalDecision{status: domainagent.ApprovalStatusExpired}
			}
			expCancel()
			goto resolved
		}
	}

resolved:
	s.updateRunStatus(ctx, run.RunID, domainagent.RunStatusRunning)
	s.emitEvent(ctx, run.RunID, domainagent.EventTypeApprovalResolved, map[string]any{
		"approvalId": approvalID,
		"toolCallId": call.ToolCallID,
		"toolName":   tool.rawName,
		"status":     decision.status,
		"note":       decision.note,
	})
	return decision, false
}

func (s *Service) invokeAgentStepLLM(
	ctx context.Context,
	run domainagent.Run,
	route *channel.ResolvedRoute,
	routeConfig llm.RouteConfig,
	messages []llm.Message,
	tools []llm.ToolDefinition,
	disableTools bool,
) (*llm.GenerateOutput, error) {
	input := llm.GenerateInput{
		RequestID:      run.RunID,
		ConversationID: run.ConversationID,
		Messages:       messages,
		Tools:          tools,
		DisableTools:   disableTools,
	}
	if !llm.SupportsStreamingAdapter(route.Protocol) {
		out, err := s.llmClient.Generate(ctx, routeConfig, input)
		if err != nil {
			return nil, err
		}
		s.emitNonStreamLLMOutput(ctx, run.RunID, out)
		return out, nil
	}

	var (
		thoughtBuf   strings.Builder
		deltaBuf     strings.Builder
		fullDelta    strings.Builder
		lastThought  = time.Now()
		lastDelta    = time.Now()
		flushThought = func() {
			if thoughtBuf.Len() == 0 {
				return
			}
			s.emitEvent(ctx, run.RunID, domainagent.EventTypeThought, map[string]any{"delta": thoughtBuf.String()})
			thoughtBuf.Reset()
			lastThought = time.Now()
		}
		flushDelta = func() {
			if deltaBuf.Len() == 0 {
				return
			}
			s.emitEvent(ctx, run.RunID, domainagent.EventTypeMessageDelta, map[string]any{"delta": deltaBuf.String()})
			deltaBuf.Reset()
			lastDelta = time.Now()
		}
	)

	out, err := s.llmClient.GenerateStream(ctx, routeConfig, input, func(ev llm.GenerateStreamEvent) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ev.Reasoning != nil && ev.Reasoning.Text != "" {
			thoughtBuf.WriteString(ev.Reasoning.Text)
			if thoughtBuf.Len() >= streamDeltaFlushBytes || time.Since(lastThought) >= streamDeltaFlushInterval {
				flushThought()
			}
		}
		if ev.Delta != "" {
			if thoughtBuf.Len() > 0 {
				flushThought()
			}
			fullDelta.WriteString(ev.Delta)
			deltaBuf.WriteString(ev.Delta)
			if deltaBuf.Len() >= streamDeltaFlushBytes || time.Since(lastDelta) >= streamDeltaFlushInterval {
				flushDelta()
			}
		}
		return nil
	})
	flushThought()
	flushDelta()
	if err != nil && errors.Is(err, llm.ErrUnsupportedStream) {
		fallbackOut, fallbackErr := s.llmClient.Generate(ctx, routeConfig, input)
		if fallbackErr != nil {
			return nil, fallbackErr
		}
		s.emitNonStreamLLMOutput(ctx, run.RunID, fallbackOut)
		return fallbackOut, nil
	}
	if err == nil && out != nil && out.Text == "" && fullDelta.Len() > 0 {
		out.Text = fullDelta.String()
	}
	return out, err
}

func (s *Service) emitNonStreamLLMOutput(ctx context.Context, runID string, out *llm.GenerateOutput) {
	if out == nil {
		return
	}
	if out.Reasoning != nil && strings.TrimSpace(out.Reasoning.Text) != "" {
		s.emitEvent(ctx, runID, domainagent.EventTypeThought, map[string]any{"delta": out.Reasoning.Text})
	}
	if out.Text != "" {
		s.emitEvent(ctx, runID, domainagent.EventTypeMessageDelta, map[string]any{"delta": out.Text})
	}
}

func (s *Service) updateRunProgress(ctx context.Context, runID string, stepCount int) {
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = s.repo.UpdateRun(persistCtx, runID, repository.AgentRunUpdate{
		StepCount: &stepCount,
	})
}

func (s *Service) updateRunStatus(ctx context.Context, runID string, status string) {
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = s.repo.UpdateRun(persistCtx, runID, repository.AgentRunUpdate{
		Status: &status,
	})
}

func (s *Service) finalizeRunCompleted(ctx context.Context, runID string, stepCount int, finalOutput string) {
	now := time.Now().UTC()
	status := domainagent.RunStatusCompleted
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// 先落盘并广播终态轨迹事件，再将运行状态置为终态，确保观测到终态的 SSE 订阅者一定能读到终态事件。
	s.emitEvent(persistCtx, runID, domainagent.EventTypeCompleted, map[string]any{
		"finalOutput": finalOutput,
		"stepCount":   stepCount,
	})
	_ = s.repo.UpdateRun(persistCtx, runID, repository.AgentRunUpdate{
		Status:      &status,
		FinalOutput: &finalOutput,
		StepCount:   &stepCount,
		CompletedAt: &now,
	})
}

func (s *Service) finalizeRunFailed(ctx context.Context, runID string, stepCount int, errMsg string) {
	now := time.Now().UTC()
	status := domainagent.RunStatusFailed
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s.emitEvent(persistCtx, runID, domainagent.EventTypeFailed, map[string]any{
		"error":     errMsg,
		"stepCount": stepCount,
	})
	_ = s.repo.UpdateRun(persistCtx, runID, repository.AgentRunUpdate{
		Status:       &status,
		StepCount:    &stepCount,
		ErrorMessage: &errMsg,
		CompletedAt:  &now,
	})
}

func (s *Service) finalizeRunCanceled(ctx context.Context, runID string, stepCount int, reason string) {
	now := time.Now().UTC()
	status := domainagent.RunStatusCanceled
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s.emitEvent(persistCtx, runID, domainagent.EventTypeCanceled, map[string]any{
		"reason":    reason,
		"stepCount": stepCount,
	})
	_ = s.repo.UpdateRun(persistCtx, runID, repository.AgentRunUpdate{
		Status:       &status,
		StepCount:    &stepCount,
		ErrorMessage: &reason,
		CompletedAt:  &now,
	})
}

func (s *Service) llmAttribution() (string, string) {
	if s == nil || s.cfg == nil {
		return "", ""
	}
	snap := s.cfg.Snapshot()
	return snap.PublicWebBaseURL, snap.AppName
}

func buildAgentRouteConfig(route *channel.ResolvedRoute, referer string, title string) llm.RouteConfig {
	return llm.RouteConfig{
		Protocol:            route.Protocol,
		BaseURL:             route.BaseURL,
		APIKey:              route.APIKey,
		HeadersJSON:         route.HeadersJSON,
		ConnectTimeoutMS:    route.ConnectTimeoutMS,
		ReadTimeoutMS:       route.ReadTimeoutMS,
		StreamIdleTimeoutMS: route.StreamIdleTimeoutMS,
		Endpoint:            llm.DefaultEndpointForAdapter(route.Protocol),
		UpstreamModel:       route.UpstreamModel,
		AttributionReferer:  referer,
		AttributionTitle:    title,
		UntrustedEndpoint:   route.UntrustedEndpoint,
	}
}

func agentSystemPrompt() string {
	return strings.TrimSpace(`You are an autonomous cloud workspace agent operating on the user's persistent cloud workspace and an isolated, network-disabled shell sandbox.
Guidelines:
- Prefer fast zero-sandbox workspace tools (workspace_list, workspace_read, workspace_write, workspace_delete, workspace_move, workspace_search) for reading, editing, organizing, and searching files.
- Use shell_exec only when running scripts, compilers, tests, or CLI tools inside /workspace. Remember the sandbox has no outbound network access.
- If a tool call is rejected or expires during human-in-the-loop approval, respect that decision and continue safely without retrying the exact rejected action.
- Produce a clear, concise final response summarizing actions taken, artifacts created or modified, and any open issues.`)
}

func parseRawJSONOrString(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		return parsed
	}
	return trimmed
}
