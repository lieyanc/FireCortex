import type {
  AgentApprovalDTO,
  AgentApprovalPageDTO,
  AgentReleaseSandboxDTO,
  AgentRunDetailDTO,
  AgentRunDTO,
  AgentRunPageDTO,
  AgentTrajectoryEventDTO,
  DecideAgentApprovalInput,
  DecideAgentApprovalPayload,
  ListAgentApprovalsParams,
  ListAgentRunsParams,
  StartAgentRunInput,
  StartAgentRunPayload,
  StreamAgentRunOptions,
} from "@/shared/api/agent-types";
import { isAgentTrajectoryEventType } from "@/shared/api/agent-types";
import { authedFetch, authedRequest } from "@/shared/api/authed-client";
import { ApiError, pathParam } from "@/shared/api/http-client";
import { isRecord, parseJSON, readFiniteNumber, readString } from "@/shared/lib/type-guards";

export async function startAgentRun(
  accessToken: string,
  input: StartAgentRunInput,
  signal?: AbortSignal,
): Promise<AgentRunDTO> {
  const body: StartAgentRunPayload = {
    conversationId: input.conversationId ?? 0,
    conversationPublicId: input.conversationPublicId ?? "",
    maxSteps: input.maxSteps ?? 0,
    model: input.model ?? "",
    prompt: input.prompt,
    requireApprovalTools: input.requireApprovalTools ?? [],
    toolIds: input.toolIds ?? [],
  };
  return authedRequest<AgentRunDTO>(
    "/api/v1/agent/runs",
    {
      method: "POST",
      accessToken,
      body,
      signal,
    },
    true,
  );
}

export async function listAgentRuns(
  accessToken: string,
  params: ListAgentRunsParams = {},
  signal?: AbortSignal,
): Promise<AgentRunPageDTO> {
  const searchParams = new URLSearchParams();
  if (params.conversationId?.trim()) {
    searchParams.set("conversationId", params.conversationId.trim());
  }
  if (params.status?.trim()) {
    searchParams.set("status", params.status.trim());
  }
  if (typeof params.page === "number" && Number.isFinite(params.page) && params.page > 0) {
    searchParams.set("page", String(params.page));
  }
  if (typeof params.pageSize === "number" && Number.isFinite(params.pageSize) && params.pageSize > 0) {
    searchParams.set("page_size", String(params.pageSize));
  }
  const suffix = searchParams.toString();
  return authedRequest<AgentRunPageDTO>(
    suffix ? `/api/v1/agent/runs?${suffix}` : "/api/v1/agent/runs",
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

export async function getAgentRunDetail(
  accessToken: string,
  runId: string,
  signal?: AbortSignal,
): Promise<AgentRunDetailDTO> {
  return authedRequest<AgentRunDetailDTO>(
    `/api/v1/agent/runs/${pathParam(runId)}`,
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

function parseTrajectoryEventFrame(
  dataText: string,
  fallbackEventType: string,
  fallbackSeq: number,
  fallbackRunId: string,
): AgentTrajectoryEventDTO | null {
  const parsed = parseJSON(dataText);
  if (!isRecord(parsed)) {
    return null;
  }
  const rawEventType = readString(parsed, "eventType") ?? fallbackEventType;
  if (!isAgentTrajectoryEventType(rawEventType)) {
    return null;
  }
  const seq = readFiniteNumber(parsed, "seq") ?? fallbackSeq;
  if (seq <= 0) {
    return null;
  }
  const payload = isRecord(parsed.payload) ? parsed.payload : {};
  return {
    id: readFiniteNumber(parsed, "id") ?? seq,
    runId: readString(parsed, "runId") ?? fallbackRunId,
    seq,
    eventType: rawEventType,
    payload,
    createdAt: readString(parsed, "createdAt") ?? new Date().toISOString(),
  };
}

function dispatchSSEBlock(
  block: string,
  runId: string,
  onEvent: (event: AgentTrajectoryEventDTO) => void,
): void {
  const lines = block.split("\n");
  let eventName = "";
  let frameId = 0;
  const dataLines: string[] = [];

  for (const rawLine of lines) {
    const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
    if (!line || line.startsWith(":")) {
      continue;
    }
    const colonIdx = line.indexOf(":");
    const field = colonIdx === -1 ? line : line.slice(0, colonIdx);
    const rawValue = colonIdx === -1 ? "" : line.slice(colonIdx + 1);
    const value = rawValue.startsWith(" ") ? rawValue.slice(1) : rawValue;

    if (field === "event") {
      eventName = value.trim();
    } else if (field === "id") {
      const parsedId = Number.parseInt(value.trim(), 10);
      if (Number.isFinite(parsedId) && parsedId > 0) {
        frameId = parsedId;
      }
    } else if (field === "data") {
      dataLines.push(value);
    }
  }

  if (dataLines.length === 0) {
    return;
  }
  const event = parseTrajectoryEventFrame(dataLines.join("\n"), eventName, frameId, runId);
  if (event) {
    onEvent(event);
  }
}

export async function streamAgentRun(
  accessToken: string,
  runId: string,
  options: StreamAgentRunOptions,
): Promise<void> {
  const lastEventId =
    typeof options.lastEventId === "number" && Number.isFinite(options.lastEventId) && options.lastEventId > 0
      ? Math.floor(options.lastEventId)
      : 0;

  const searchParams = new URLSearchParams();
  if (lastEventId > 0) {
    searchParams.set("last_event_id", String(lastEventId));
  }
  const suffix = searchParams.toString();
  const headers: Record<string, string> = {
    Accept: "text/event-stream",
  };
  if (lastEventId > 0) {
    headers["Last-Event-ID"] = String(lastEventId);
  }

  const response = await authedFetch(
    suffix
      ? `/api/v1/agent/runs/${pathParam(runId)}/stream?${suffix}`
      : `/api/v1/agent/runs/${pathParam(runId)}/stream`,
    {
      method: "GET",
      accessToken,
      headers,
      cache: "no-store",
      signal: options.signal,
    },
    true,
  );

  if (!response.body) {
    throw new ApiError("agent trajectory stream body is empty", response.status || 500);
  }

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";

  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) {
        break;
      }
      buffer += decoder.decode(value, { stream: true }).replaceAll("\r\n", "\n");
      const blocks = buffer.split("\n\n");
      buffer = blocks.pop() ?? "";
      for (const block of blocks) {
        dispatchSSEBlock(block, runId, options.onEvent);
      }
    }
    const tail = `${buffer}${decoder.decode()}`.trim();
    if (tail) {
      dispatchSSEBlock(tail, runId, options.onEvent);
    }
  } finally {
    reader.releaseLock();
  }
}

export async function cancelAgentRun(
  accessToken: string,
  runId: string,
  signal?: AbortSignal,
): Promise<AgentRunDTO> {
  return authedRequest<AgentRunDTO>(
    `/api/v1/agent/runs/${pathParam(runId)}/cancel`,
    {
      method: "POST",
      accessToken,
      signal,
    },
    true,
  );
}

export async function releaseAgentRunSandbox(
  accessToken: string,
  runId: string,
  signal?: AbortSignal,
): Promise<AgentReleaseSandboxDTO> {
  return authedRequest<AgentReleaseSandboxDTO>(
    `/api/v1/agent/runs/${pathParam(runId)}/release-sandbox`,
    {
      method: "POST",
      accessToken,
      signal,
    },
    true,
  );
}

export async function listAgentApprovals(
  accessToken: string,
  params: ListAgentApprovalsParams = {},
  signal?: AbortSignal,
): Promise<AgentApprovalPageDTO> {
  const searchParams = new URLSearchParams();
  if (params.conversationId?.trim()) {
    searchParams.set("conversationId", params.conversationId.trim());
  }
  if (params.status?.trim()) {
    searchParams.set("status", params.status.trim());
  }
  if (typeof params.page === "number" && Number.isFinite(params.page) && params.page > 0) {
    searchParams.set("page", String(params.page));
  }
  if (typeof params.pageSize === "number" && Number.isFinite(params.pageSize) && params.pageSize > 0) {
    searchParams.set("page_size", String(params.pageSize));
  }
  const suffix = searchParams.toString();
  return authedRequest<AgentApprovalPageDTO>(
    suffix ? `/api/v1/agent/approvals?${suffix}` : "/api/v1/agent/approvals",
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

export async function decideAgentApproval(
  accessToken: string,
  approvalId: string,
  input: DecideAgentApprovalInput,
  signal?: AbortSignal,
): Promise<AgentApprovalDTO> {
  const body: DecideAgentApprovalPayload = {
    approved: input.approved,
    note: input.note?.trim() ?? "",
  };
  return authedRequest<AgentApprovalDTO>(
    `/api/v1/agent/approvals/${pathParam(approvalId)}/decision`,
    {
      method: "POST",
      accessToken,
      body,
      signal,
    },
    true,
  );
}
