import type {
  AgentApprovalPageData,
  AgentApprovalResponse,
  AgentReleaseSandboxResponse,
  AgentRunDetailResponse,
  AgentRunPageData,
  AgentRunResponse,
  AgentTrajectoryEventResponse,
  DecideAgentApprovalRequest,
  StartAgentRunRequest,
} from "@firecortex/api-contract";
import { isOneOf } from "@/shared/lib/type-guards";

export type AgentRunDTO = AgentRunResponse;
export type AgentRunStatus = AgentRunResponse["status"];
export type AgentRunPageDTO = AgentRunPageData;
export type AgentRunDetailDTO = AgentRunDetailResponse;
export type AgentTrajectoryEventDTO = AgentTrajectoryEventResponse;
export type AgentTrajectoryEventType = AgentTrajectoryEventResponse["eventType"];
export type AgentApprovalDTO = AgentApprovalResponse;
export type AgentApprovalStatus = AgentApprovalResponse["status"];
export type AgentApprovalRiskLevel = AgentApprovalResponse["riskLevel"];
export type AgentApprovalToolSource = AgentApprovalResponse["toolSource"];
export type AgentApprovalPageDTO = AgentApprovalPageData;
export type AgentReleaseSandboxDTO = AgentReleaseSandboxResponse;
export type StartAgentRunPayload = StartAgentRunRequest;
export type DecideAgentApprovalPayload = DecideAgentApprovalRequest;

export const AGENT_TRAJECTORY_EVENT_TYPES = [
  "plan",
  "thought",
  "tool_call",
  "tool_output",
  "terminal_chunk",
  "artifact_changed",
  "approval_required",
  "approval_resolved",
  "message_delta",
  "completed",
  "failed",
  "canceled",
] as const satisfies readonly AgentTrajectoryEventType[];

export const isAgentTrajectoryEventType = isOneOf(AGENT_TRAJECTORY_EVENT_TYPES);

export type StartAgentRunInput = {
  conversationId?: number;
  conversationPublicId?: string;
  maxSteps?: number;
  model?: string;
  prompt: string;
  requireApprovalTools?: string[];
  toolIds?: number[];
};

export type ListAgentRunsParams = {
  conversationId?: string;
  status?: AgentRunStatus | "";
  page?: number;
  pageSize?: number;
};

export type ListAgentApprovalsParams = {
  conversationId?: string;
  status?: AgentApprovalStatus | "";
  page?: number;
  pageSize?: number;
};

export type DecideAgentApprovalInput = {
  approved: boolean;
  note?: string;
};

export type StreamAgentRunOptions = {
  lastEventId?: number;
  signal?: AbortSignal;
  onEvent: (event: AgentTrajectoryEventDTO) => void;
};
