"use client";

import { useTranslations } from "next-intl";
import * as React from "react";
import { toast } from "sonner";
import {
  clearStoredAgentRunSession,
  extractArtifactChanges,
  extractShellExecSummaries,
  extractTerminalChunks,
  isTerminalAgentRunStatus,
  maxTrajectorySeq,
  mergeTrajectoryEvents,
  readStoredAgentRunSession,
  writeStoredAgentRunSession,
} from "@/features/workspace/model/workspace-utils";
import { resolveLocalizedErrorMessage } from "@/i18n/resolve-error-message";
import {
  cancelAgentRun,
  decideAgentApproval,
  getAgentRunDetail,
  listAgentApprovals,
  listAgentRuns,
  releaseAgentRunSandbox,
  startAgentRun,
  streamAgentRun,
} from "@/shared/api/agent";
import type {
  AgentApprovalDTO,
  AgentRunDTO,
  AgentTrajectoryEventDTO,
} from "@/shared/api/agent-types";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";
import { isRecord, readString } from "@/shared/lib/type-guards";

type UseWorkspaceAgentParams = {
  conversationPublicID: string | null;
  enabled: boolean;
  onArtifactChanged?: (path: string) => void;
};

type StartRunOptions = {
  prompt: string;
  model?: string;
  toolIds?: number[];
  maxSteps?: number;
};

const MAX_STREAM_RECONNECT_ATTEMPTS = 3;

function isAbortError(error: unknown): boolean {
  return error instanceof Error && error.name === "AbortError";
}

export function useWorkspaceAgent({
  conversationPublicID,
  enabled,
  onArtifactChanged,
}: UseWorkspaceAgentParams) {
  const t = useTranslations("workspace.agent");
  const tTerminal = useTranslations("workspace.terminal");
  const scopeKey = conversationPublicID?.trim() || "default";

  const [runs, setRuns] = React.useState<AgentRunDTO[]>([]);
  const [loadingRuns, setLoadingRuns] = React.useState(false);
  const [activeRun, setActiveRun] = React.useState<AgentRunDTO | null>(null);
  const [events, setEvents] = React.useState<AgentTrajectoryEventDTO[]>([]);
  const [pendingApprovals, setPendingApprovals] = React.useState<AgentApprovalDTO[]>([]);
  const [streaming, setStreaming] = React.useState(false);
  const [starting, setStarting] = React.useState(false);
  const [canceling, setCanceling] = React.useState(false);
  const [releasing, setReleasing] = React.useState(false);
  const [decidingApprovalID, setDecidingApprovalID] = React.useState<string | null>(null);

  const scopeGenerationRef = React.useRef(0);
  const selectionGenerationRef = React.useRef(0);
  const streamAbortRef = React.useRef<AbortController | null>(null);
  const runsFetchAbortRef = React.useRef<AbortController | null>(null);
  const selectFetchAbortRef = React.useRef<AbortController | null>(null);
  const approvalsFetchAbortRef = React.useRef<AbortController | null>(null);
  const lastEventSeqRef = React.useRef(0);
  const activeRunIdRef = React.useRef<string | null>(null);
  const onArtifactChangedRef = React.useRef(onArtifactChanged);
  onArtifactChangedRef.current = onArtifactChanged;

  const stopStream = React.useCallback(() => {
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
    setStreaming(false);
  }, []);

  const abortAllRequests = React.useCallback(() => {
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
    runsFetchAbortRef.current?.abort();
    runsFetchAbortRef.current = null;
    selectFetchAbortRef.current?.abort();
    selectFetchAbortRef.current = null;
    approvalsFetchAbortRef.current?.abort();
    approvalsFetchAbortRef.current = null;
    setStreaming(false);
  }, []);

  const refreshPendingApprovals = React.useCallback(async () => {
    if (!enabled) {
      return;
    }
    const expectedScopeGen = scopeGenerationRef.current;
    approvalsFetchAbortRef.current?.abort();
    const controller = new AbortController();
    approvalsFetchAbortRef.current = controller;

    try {
      const token = await resolveAccessToken();
      if (!token || controller.signal.aborted || scopeGenerationRef.current !== expectedScopeGen) {
        return;
      }
      const res = await listAgentApprovals(
        token,
        {
          conversationId: conversationPublicID ?? undefined,
          status: "pending",
          pageSize: 50,
        },
        controller.signal,
      );
      if (controller.signal.aborted || scopeGenerationRef.current !== expectedScopeGen) {
        return;
      }
      setPendingApprovals(res.results ?? []);
    } catch {
      // Non-fatal background sync (including aborts on scope change).
    } finally {
      if (approvalsFetchAbortRef.current === controller) {
        approvalsFetchAbortRef.current = null;
      }
    }
  }, [conversationPublicID, enabled]);

  const attachStream = React.useCallback(
    (runId: string, initialLastSeq: number, expectedScopeGen: number, expectedSelectionGen: number) => {
      if (
        scopeGenerationRef.current !== expectedScopeGen ||
        selectionGenerationRef.current !== expectedSelectionGen
      ) {
        return;
      }
      stopStream();
      const controller = new AbortController();
      streamAbortRef.current = controller;
      activeRunIdRef.current = runId;
      lastEventSeqRef.current = Math.max(0, initialLastSeq);
      setStreaming(true);

      const isCurrent = () =>
        !controller.signal.aborted &&
        scopeGenerationRef.current === expectedScopeGen &&
        selectionGenerationRef.current === expectedSelectionGen;

      const persistProgress = (seq: number) => {
        if (!isCurrent()) {
          return;
        }
        writeStoredAgentRunSession(scopeKey, {
          runId,
          lastEventSeq: seq,
          updatedAt: Date.now(),
        });
      };

      const runLoop = async () => {
        let attempt = 0;
        let reachedTerminal = false;

        while (isCurrent() && !reachedTerminal) {
          try {
            const token = await resolveAccessToken();
            if (!token || !isCurrent()) {
              break;
            }
            await streamAgentRun(token, runId, {
              lastEventId: lastEventSeqRef.current,
              signal: controller.signal,
              onEvent: (event) => {
                if (!isCurrent()) {
                  return;
                }
                attempt = 0;
                if (event.seq > lastEventSeqRef.current) {
                  lastEventSeqRef.current = event.seq;
                  persistProgress(event.seq);
                }
                setEvents((prev) => mergeTrajectoryEvents(prev, [event]));

                if (event.eventType === "artifact_changed" && isRecord(event.payload)) {
                  const changedPath = readString(event.payload, "path");
                  if (changedPath) {
                    onArtifactChangedRef.current?.(changedPath);
                  }
                }

                if (event.eventType === "approval_required") {
                  setActiveRun((prev) =>
                    prev && prev.runId === runId ? { ...prev, status: "waiting_approval" } : prev,
                  );
                  void refreshPendingApprovals();
                } else if (event.eventType === "approval_resolved") {
                  setActiveRun((prev) =>
                    prev && prev.runId === runId ? { ...prev, status: "running" } : prev,
                  );
                  void refreshPendingApprovals();
                } else if (
                  event.eventType === "completed" ||
                  event.eventType === "failed" ||
                  event.eventType === "canceled"
                ) {
                  reachedTerminal = true;
                  const nextStatus = event.eventType;
                  const payload = isRecord(event.payload) ? event.payload : null;
                  const finalOutput = payload ? readString(payload, "finalOutput") : undefined;
                  const errorMsg = payload
                    ? (readString(payload, "error") ?? readString(payload, "reason"))
                    : undefined;
                  setActiveRun((prev) =>
                    prev && prev.runId === runId
                      ? {
                          ...prev,
                          status: nextStatus,
                          finalOutput: finalOutput ?? prev.finalOutput,
                          errorMessage: errorMsg ?? prev.errorMessage,
                        }
                      : prev,
                  );
                  setRuns((prev) =>
                    prev.map((item) => (item.runId === runId ? { ...item, status: nextStatus } : item)),
                  );
                  void refreshPendingApprovals();
                }
              },
            });

            if (!isCurrent() || reachedTerminal) {
              break;
            }
            // Stream closed cleanly; verify final run status from detail endpoint.
            const tokenAfter = await resolveAccessToken();
            if (!tokenAfter || !isCurrent()) {
              break;
            }
            const detail = await getAgentRunDetail(tokenAfter, runId, controller.signal);
            if (!isCurrent()) {
              break;
            }
            setActiveRun(detail.run);
            setEvents((prev) => {
              const merged = mergeTrajectoryEvents(prev, detail.events ?? []);
              const latestSeq = maxTrajectorySeq(merged);
              if (latestSeq > lastEventSeqRef.current) {
                lastEventSeqRef.current = latestSeq;
                persistProgress(latestSeq);
              }
              return merged;
            });
            setPendingApprovals(detail.pendingApprovals ?? []);
            setRuns((prev) => prev.map((item) => (item.runId === runId ? detail.run : item)));
            if (isTerminalAgentRunStatus(detail.run.status)) {
              reachedTerminal = true;
              break;
            }
            attempt += 1;
            if (attempt > MAX_STREAM_RECONNECT_ATTEMPTS) {
              break;
            }
            await new Promise((resolve) => window.setTimeout(resolve, 600 * attempt));
          } catch (error) {
            if (!isCurrent() || isAbortError(error)) {
              break;
            }
            attempt += 1;
            if (attempt > MAX_STREAM_RECONNECT_ATTEMPTS) {
              toast.error(t("toast.streamError"), {
                description: resolveLocalizedErrorMessage(error),
              });
              break;
            }
            await new Promise((resolve) => window.setTimeout(resolve, 800 * attempt));
          }
        }

        if (streamAbortRef.current === controller) {
          streamAbortRef.current = null;
          setStreaming(false);
        }
      };

      void runLoop();
    },
    [refreshPendingApprovals, scopeKey, stopStream, t],
  );

  const selectRun = React.useCallback(
    async (runId: string) => {
      if (!enabled || !runId.trim()) {
        return;
      }
      const expectedScopeGen = scopeGenerationRef.current;
      selectionGenerationRef.current += 1;
      const expectedSelectionGen = selectionGenerationRef.current;

      stopStream();
      selectFetchAbortRef.current?.abort();
      const controller = new AbortController();
      selectFetchAbortRef.current = controller;

      try {
        const token = await resolveAccessToken();
        if (
          !token ||
          controller.signal.aborted ||
          scopeGenerationRef.current !== expectedScopeGen ||
          selectionGenerationRef.current !== expectedSelectionGen
        ) {
          return;
        }
        const detail = await getAgentRunDetail(token, runId, controller.signal);
        if (
          controller.signal.aborted ||
          scopeGenerationRef.current !== expectedScopeGen ||
          selectionGenerationRef.current !== expectedSelectionGen
        ) {
          return;
        }
        const detailEvents = detail.events ?? [];
        const latestSeq = maxTrajectorySeq(detailEvents);
        setActiveRun(detail.run);
        setEvents(detailEvents);
        setPendingApprovals(detail.pendingApprovals ?? []);
        activeRunIdRef.current = detail.run.runId;
        lastEventSeqRef.current = latestSeq;
        writeStoredAgentRunSession(scopeKey, {
          runId: detail.run.runId,
          lastEventSeq: latestSeq,
          updatedAt: Date.now(),
        });

        if (!isTerminalAgentRunStatus(detail.run.status)) {
          attachStream(detail.run.runId, latestSeq, expectedScopeGen, expectedSelectionGen);
        }
      } catch (error) {
        if (
          controller.signal.aborted ||
          isAbortError(error) ||
          scopeGenerationRef.current !== expectedScopeGen ||
          selectionGenerationRef.current !== expectedSelectionGen
        ) {
          return;
        }
        toast.error(t("toast.loadFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      } finally {
        if (selectFetchAbortRef.current === controller) {
          selectFetchAbortRef.current = null;
        }
      }
    },
    [attachStream, enabled, scopeKey, stopStream, t],
  );

  const refreshRuns = React.useCallback(
    async (autoHydrate = false) => {
      if (!enabled) {
        return;
      }
      const expectedScopeGen = scopeGenerationRef.current;
      if (autoHydrate) {
        selectionGenerationRef.current += 1;
      }
      const expectedSelectionGen = selectionGenerationRef.current;

      runsFetchAbortRef.current?.abort();
      const controller = new AbortController();
      runsFetchAbortRef.current = controller;

      setLoadingRuns(true);
      try {
        const token = await resolveAccessToken();
        if (!token || controller.signal.aborted || scopeGenerationRef.current !== expectedScopeGen) {
          return;
        }
        const [runsRes, approvalsRes] = await Promise.all([
          listAgentRuns(
            token,
            {
              conversationId: conversationPublicID ?? undefined,
              pageSize: 20,
            },
            controller.signal,
          ),
          listAgentApprovals(
            token,
            {
              conversationId: conversationPublicID ?? undefined,
              status: "pending",
              pageSize: 50,
            },
            controller.signal,
          ),
        ]);
        if (controller.signal.aborted || scopeGenerationRef.current !== expectedScopeGen) {
          return;
        }
        const list = runsRes.results ?? [];
        setRuns(list);
        setPendingApprovals(approvalsRes.results ?? []);

        if (!autoHydrate || selectionGenerationRef.current !== expectedSelectionGen) {
          return;
        }

        const stored = readStoredAgentRunSession(scopeKey);
        const storedRunExists = stored ? list.some((item) => item.runId === stored.runId) : false;
        const activeInList = list.find((item) => !isTerminalAgentRunStatus(item.status));
        const targetRunId = storedRunExists
          ? stored?.runId
          : (activeInList?.runId ?? list[0]?.runId ?? null);

        if (!targetRunId) {
          if (stored) {
            clearStoredAgentRunSession(scopeKey);
          }
          setActiveRun(null);
          setEvents([]);
          return;
        }

        const detail = await getAgentRunDetail(token, targetRunId, controller.signal);
        if (
          controller.signal.aborted ||
          scopeGenerationRef.current !== expectedScopeGen ||
          selectionGenerationRef.current !== expectedSelectionGen
        ) {
          return;
        }
        const detailEvents = detail.events ?? [];
        const latestSeq = maxTrajectorySeq(detailEvents);
        setActiveRun(detail.run);
        setEvents(detailEvents);
        if ((detail.pendingApprovals ?? []).length > 0) {
          setPendingApprovals(detail.pendingApprovals ?? []);
        }
        activeRunIdRef.current = detail.run.runId;
        lastEventSeqRef.current = latestSeq;
        writeStoredAgentRunSession(scopeKey, {
          runId: detail.run.runId,
          lastEventSeq: latestSeq,
          updatedAt: Date.now(),
        });

        if (!isTerminalAgentRunStatus(detail.run.status)) {
          attachStream(detail.run.runId, latestSeq, expectedScopeGen, expectedSelectionGen);
        }
      } catch (error) {
        if (controller.signal.aborted || isAbortError(error) || scopeGenerationRef.current !== expectedScopeGen) {
          return;
        }
        toast.error(t("toast.loadFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      } finally {
        if (runsFetchAbortRef.current === controller) {
          runsFetchAbortRef.current = null;
        }
        if (scopeGenerationRef.current === expectedScopeGen) {
          setLoadingRuns(false);
        }
      }
    },
    [attachStream, conversationPublicID, enabled, scopeKey, t],
  );

  React.useEffect(() => {
    scopeGenerationRef.current += 1;
    selectionGenerationRef.current += 1;
    abortAllRequests();
    setRuns([]);
    setActiveRun(null);
    setEvents([]);
    setPendingApprovals([]);
    setLoadingRuns(false);
    activeRunIdRef.current = null;
    lastEventSeqRef.current = 0;

    if (!enabled) {
      return;
    }
    void refreshRuns(true);
    return () => {
      scopeGenerationRef.current += 1;
      selectionGenerationRef.current += 1;
      abortAllRequests();
    };
  }, [abortAllRequests, enabled, refreshRuns]);

  const startRun = React.useCallback(
    async (options: StartRunOptions): Promise<boolean> => {
      const prompt = options.prompt.trim();
      if (!enabled || !prompt || starting) {
        return false;
      }
      const expectedScopeGen = scopeGenerationRef.current;
      selectionGenerationRef.current += 1;
      const expectedSelectionGen = selectionGenerationRef.current;

      stopStream();
      selectFetchAbortRef.current?.abort();
      setStarting(true);
      try {
        const token = await resolveAccessToken();
        if (!token || scopeGenerationRef.current !== expectedScopeGen) {
          return false;
        }
        const created = await startAgentRun(token, {
          conversationPublicId: conversationPublicID ?? "",
          prompt,
          model: options.model?.trim() || "",
          toolIds: options.toolIds ?? [],
          maxSteps: options.maxSteps ?? 12,
        });
        if (
          scopeGenerationRef.current !== expectedScopeGen ||
          selectionGenerationRef.current !== expectedSelectionGen
        ) {
          return false;
        }
        setRuns((prev) => [created, ...prev.filter((item) => item.runId !== created.runId)]);
        setActiveRun(created);
        setEvents([]);
        activeRunIdRef.current = created.runId;
        lastEventSeqRef.current = 0;
        writeStoredAgentRunSession(scopeKey, {
          runId: created.runId,
          lastEventSeq: 0,
          updatedAt: Date.now(),
        });
        toast.success(t("toast.runStarted"));
        attachStream(created.runId, 0, expectedScopeGen, expectedSelectionGen);
        return true;
      } catch (error) {
        if (scopeGenerationRef.current === expectedScopeGen) {
          toast.error(t("toast.startFailed"), {
            description: resolveLocalizedErrorMessage(error),
          });
        }
        return false;
      } finally {
        setStarting(false);
      }
    },
    [attachStream, conversationPublicID, enabled, scopeKey, starting, stopStream, t],
  );

  const cancelActiveRun = React.useCallback(async () => {
    const runId = activeRun?.runId;
    if (!runId || canceling) {
      return;
    }
    const expectedScopeGen = scopeGenerationRef.current;
    setCanceling(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      const canceled = await cancelAgentRun(token, runId);
      if (scopeGenerationRef.current !== expectedScopeGen) {
        return;
      }
      setActiveRun((prev) => (prev && prev.runId === runId ? canceled : prev));
      setRuns((prev) => prev.map((item) => (item.runId === runId ? canceled : item)));
      toast.success(t("toast.runCanceled"));
    } catch (error) {
      if (scopeGenerationRef.current === expectedScopeGen) {
        toast.error(t("toast.cancelFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      }
    } finally {
      setCanceling(false);
    }
  }, [activeRun?.runId, canceling, t]);

  const releaseSandbox = React.useCallback(async () => {
    const runId = activeRun?.runId;
    if (!runId || releasing) {
      return;
    }
    const expectedScopeGen = scopeGenerationRef.current;
    setReleasing(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      await releaseAgentRunSandbox(token, runId);
      if (scopeGenerationRef.current === expectedScopeGen) {
        toast.success(tTerminal("sandboxReleased"));
      }
    } catch (error) {
      if (scopeGenerationRef.current === expectedScopeGen) {
        toast.error(tTerminal("releaseFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      }
    } finally {
      setReleasing(false);
    }
  }, [activeRun?.runId, releasing, tTerminal]);

  const submitApprovalDecision = React.useCallback(
    async (approval: AgentApprovalDTO, approved: boolean, note = ""): Promise<boolean> => {
      if (decidingApprovalID) {
        return false;
      }
      const expectedScopeGen = scopeGenerationRef.current;
      setDecidingApprovalID(approval.approvalId);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return false;
        }
        await decideAgentApproval(token, approval.approvalId, { approved, note });
        if (scopeGenerationRef.current === expectedScopeGen) {
          setPendingApprovals((prev) => prev.filter((item) => item.approvalId !== approval.approvalId));
          toast.success(
            approved
              ? t("approval.approvedToast", { tool: approval.toolName })
              : t("approval.rejectedToast", { tool: approval.toolName }),
          );
        }
        return true;
      } catch (error) {
        if (scopeGenerationRef.current === expectedScopeGen) {
          toast.error(t("approval.decisionFailed"), {
            description: resolveLocalizedErrorMessage(error),
          });
        }
        return false;
      } finally {
        setDecidingApprovalID(null);
      }
    },
    [decidingApprovalID, t],
  );

  const terminalChunks = React.useMemo(() => extractTerminalChunks(events), [events]);
  const shellSummaries = React.useMemo(() => extractShellExecSummaries(events), [events]);
  const artifactChanges = React.useMemo(() => extractArtifactChanges(events), [events]);

  return {
    runs,
    loadingRuns,
    activeRun,
    events,
    pendingApprovals,
    terminalChunks,
    shellSummaries,
    artifactChanges,
    streaming,
    starting,
    canceling,
    releasing,
    decidingApprovalID,
    startRun,
    selectRun,
    cancelActiveRun,
    releaseSandbox,
    submitApprovalDecision,
    refreshRuns: () => refreshRuns(false),
  };
}
