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

  const streamAbortRef = React.useRef<AbortController | null>(null);
  const lastEventSeqRef = React.useRef(0);
  const activeRunIdRef = React.useRef<string | null>(null);
  const onArtifactChangedRef = React.useRef(onArtifactChanged);
  onArtifactChangedRef.current = onArtifactChanged;

  const stopStream = React.useCallback(() => {
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
    setStreaming(false);
  }, []);

  const refreshPendingApprovals = React.useCallback(async () => {
    if (!enabled) {
      return;
    }
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      const res = await listAgentApprovals(token, {
        conversationId: conversationPublicID ?? undefined,
        status: "pending",
        pageSize: 50,
      });
      setPendingApprovals(res.results ?? []);
    } catch {
      // Non-fatal background sync.
    }
  }, [conversationPublicID, enabled]);

  const attachStream = React.useCallback(
    (runId: string, initialLastSeq: number) => {
      stopStream();
      const controller = new AbortController();
      streamAbortRef.current = controller;
      activeRunIdRef.current = runId;
      lastEventSeqRef.current = Math.max(0, initialLastSeq);
      setStreaming(true);

      const persistProgress = (seq: number) => {
        writeStoredAgentRunSession(scopeKey, {
          runId,
          lastEventSeq: seq,
          updatedAt: Date.now(),
        });
      };

      const runLoop = async () => {
        let attempt = 0;
        let reachedTerminal = false;

        while (!controller.signal.aborted && !reachedTerminal) {
          try {
            const token = await resolveAccessToken();
            if (!token || controller.signal.aborted) {
              break;
            }
            await streamAgentRun(token, runId, {
              lastEventId: lastEventSeqRef.current,
              signal: controller.signal,
              onEvent: (event) => {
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

            if (controller.signal.aborted || reachedTerminal) {
              break;
            }
            // Stream closed cleanly; verify final run status from detail endpoint.
            const tokenAfter = await resolveAccessToken();
            if (!tokenAfter || controller.signal.aborted) {
              break;
            }
            const detail = await getAgentRunDetail(tokenAfter, runId, controller.signal);
            if (controller.signal.aborted) {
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
            if (controller.signal.aborted || (error instanceof Error && error.name === "AbortError")) {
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
      stopStream();
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return;
        }
        const detail = await getAgentRunDetail(token, runId);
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
          attachStream(detail.run.runId, latestSeq);
        }
      } catch (error) {
        toast.error(t("toast.loadFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      }
    },
    [attachStream, enabled, scopeKey, stopStream, t],
  );

  const refreshRuns = React.useCallback(
    async (autoHydrate = false) => {
      if (!enabled) {
        return;
      }
      setLoadingRuns(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return;
        }
        const [runsRes, approvalsRes] = await Promise.all([
          listAgentRuns(token, {
            conversationId: conversationPublicID ?? undefined,
            pageSize: 20,
          }),
          listAgentApprovals(token, {
            conversationId: conversationPublicID ?? undefined,
            status: "pending",
            pageSize: 50,
          }),
        ]);
        const list = runsRes.results ?? [];
        setRuns(list);
        setPendingApprovals(approvalsRes.results ?? []);

        if (!autoHydrate) {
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

        const detail = await getAgentRunDetail(token, targetRunId);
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
          attachStream(detail.run.runId, latestSeq);
        }
      } catch (error) {
        toast.error(t("toast.loadFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      } finally {
        setLoadingRuns(false);
      }
    },
    [attachStream, conversationPublicID, enabled, scopeKey, t],
  );

  React.useEffect(() => {
    stopStream();
    setRuns([]);
    setActiveRun(null);
    setEvents([]);
    setPendingApprovals([]);
    activeRunIdRef.current = null;
    lastEventSeqRef.current = 0;

    if (!enabled) {
      return;
    }
    void refreshRuns(true);
    return () => {
      stopStream();
    };
  }, [enabled, refreshRuns, stopStream]);

  const startRun = React.useCallback(
    async (options: StartRunOptions): Promise<boolean> => {
      const prompt = options.prompt.trim();
      if (!enabled || !prompt || starting) {
        return false;
      }
      setStarting(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return false;
        }
        const created = await startAgentRun(token, {
          conversationPublicId: conversationPublicID ?? "",
          prompt,
          model: options.model?.trim() || "",
          toolIds: options.toolIds ?? [],
          maxSteps: options.maxSteps ?? 12,
        });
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
        attachStream(created.runId, 0);
        return true;
      } catch (error) {
        toast.error(t("toast.startFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        return false;
      } finally {
        setStarting(false);
      }
    },
    [attachStream, conversationPublicID, enabled, scopeKey, starting, t],
  );

  const cancelActiveRun = React.useCallback(async () => {
    const runId = activeRun?.runId;
    if (!runId || canceling) {
      return;
    }
    setCanceling(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      const canceled = await cancelAgentRun(token, runId);
      setActiveRun(canceled);
      setRuns((prev) => prev.map((item) => (item.runId === runId ? canceled : item)));
      toast.success(t("toast.runCanceled"));
    } catch (error) {
      toast.error(t("toast.cancelFailed"), {
        description: resolveLocalizedErrorMessage(error),
      });
    } finally {
      setCanceling(false);
    }
  }, [activeRun?.runId, canceling, t]);

  const releaseSandbox = React.useCallback(async () => {
    const runId = activeRun?.runId;
    if (!runId || releasing) {
      return;
    }
    setReleasing(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      await releaseAgentRunSandbox(token, runId);
      toast.success(tTerminal("sandboxReleased"));
    } catch (error) {
      toast.error(tTerminal("releaseFailed"), {
        description: resolveLocalizedErrorMessage(error),
      });
    } finally {
      setReleasing(false);
    }
  }, [activeRun?.runId, releasing, tTerminal]);

  const submitApprovalDecision = React.useCallback(
    async (approval: AgentApprovalDTO, approved: boolean, note = ""): Promise<boolean> => {
      if (decidingApprovalID) {
        return false;
      }
      setDecidingApprovalID(approval.approvalId);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return false;
        }
        await decideAgentApproval(token, approval.approvalId, { approved, note });
        setPendingApprovals((prev) => prev.filter((item) => item.approvalId !== approval.approvalId));
        toast.success(
          approved
            ? t("approval.approvedToast", { tool: approval.toolName })
            : t("approval.rejectedToast", { tool: approval.toolName }),
        );
        return true;
      } catch (error) {
        toast.error(t("approval.decisionFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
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
