"use client";

import {
  Bot,
  Check,
  ChevronDown,
  ChevronRight,
  FileCode2,
  Loader2,
  Play,
  PowerOff,
  RefreshCw,
  ShieldAlert,
  Sparkles,
  Square,
  Terminal,
  Wrench,
  X,
} from "lucide-react";
import { useLocale, useTranslations } from "next-intl";
import * as React from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import {
  extractMessageDeltaText,
  formatPayloadJSON,
  isTerminalAgentRunStatus,
} from "@/features/workspace/model/workspace-utils";
import type { WorkspaceModelOption } from "@/features/workspace/types/workspace";
import { cn } from "@/lib/utils";
import type {
  AgentApprovalDTO,
  AgentRunDTO,
  AgentTrajectoryEventDTO,
} from "@/shared/api/agent-types";
import { StreamdownRender } from "@/shared/components/markdown/streamdown-render";
import {
  isRecord,
  isStringArray,
  readFiniteNumber,
  readString,
} from "@/shared/lib/type-guards";

type WorkspaceAgentTabProps = {
  runs: AgentRunDTO[];
  loadingRuns: boolean;
  activeRun: AgentRunDTO | null;
  events: AgentTrajectoryEventDTO[];
  pendingApprovals: AgentApprovalDTO[];
  streaming: boolean;
  starting: boolean;
  canceling: boolean;
  releasing: boolean;
  decidingApprovalID: string | null;
  selectedModelName: string;
  modelOptions: WorkspaceModelOption[];
  selectedToolIDs: number[];
  onStartRun: (options: {
    prompt: string;
    model?: string;
    toolIds?: number[];
    maxSteps?: number;
  }) => Promise<boolean>;
  onSelectRun: (runId: string) => Promise<void>;
  onRefreshRuns: () => Promise<void>;
  onCancelRun: () => Promise<void>;
  onReleaseSandbox: () => Promise<void>;
  onDecideApproval: (approval: AgentApprovalDTO, approved: boolean, note?: string) => Promise<boolean>;
  onOpenArtifact: (path: string) => void;
  onOpenTerminal: () => void;
};

const DEFAULT_MODEL_SENTINEL = "__workspace_default_model__";

function statusBadgeVariant(status: AgentRunDTO["status"]): "default" | "secondary" | "destructive" | "outline" {
  switch (status) {
    case "running":
      return "default";
    case "waiting_approval":
      return "secondary";
    case "failed":
      return "destructive";
    default:
      return "outline";
  }
}

function riskBadgeVariant(risk: AgentApprovalDTO["riskLevel"]): "destructive" | "secondary" | "outline" {
  if (risk === "high") {
    return "destructive";
  }
  if (risk === "medium") {
    return "secondary";
  }
  return "outline";
}

function formatShortTime(value: string | undefined, locale: string): string {
  if (!value) {
    return "";
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return "";
  }
  return new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).format(date);
}

function ApprovalCard({
  approval,
  deciding,
  onDecide,
}: {
  approval: AgentApprovalDTO;
  deciding: boolean;
  onDecide: (approval: AgentApprovalDTO, approved: boolean, note: string) => Promise<boolean>;
}) {
  const t = useTranslations("workspace.agent.approval");
  const locale = useLocale();
  const [note, setNote] = React.useState("");
  const formattedArgs = React.useMemo(() => formatPayloadJSON(approval.arguments), [approval.arguments]);
  const expiresLabel = React.useMemo(
    () => formatShortTime(approval.expiresAt, locale),
    [approval.expiresAt, locale],
  );

  return (
    <Card className="border-amber-500/40 bg-amber-500/5">
      <CardHeader className="space-y-1.5 pb-2">
        <div className="flex flex-wrap items-center justify-between gap-1.5">
          <CardTitle className="flex items-center gap-1.5 text-xs font-semibold text-amber-800 dark:text-amber-300">
            <ShieldAlert className="size-3.5 shrink-0" />
            <span className="font-mono">{approval.toolName}</span>
          </CardTitle>
          <div className="flex items-center gap-1">
            <Badge variant="outline" className="h-5 text-[10px]">
              {t(`source.${approval.toolSource}`)}
            </Badge>
            <Badge variant={riskBadgeVariant(approval.riskLevel)} className="h-5 text-[10px]">
              {t(`risk.${approval.riskLevel}`)}
            </Badge>
          </div>
        </div>
        {approval.summary ? (
          <p className="text-xs leading-5 text-foreground/90">{approval.summary}</p>
        ) : null}
        {expiresLabel ? (
          <p className="text-[11px] text-muted-foreground">{t("expiresAt", { time: expiresLabel })}</p>
        ) : null}
      </CardHeader>
      <CardContent className="space-y-2.5">
        <div className="space-y-1">
          <p className="text-[11px] font-medium text-muted-foreground">{t("arguments")}</p>
          <pre className="max-h-36 overflow-auto rounded-md border border-border/60 bg-background p-2 font-mono text-[11px] leading-4">
            <code>{formattedArgs}</code>
          </pre>
        </div>

        <Input
          value={note}
          onChange={(event) => setNote(event.target.value)}
          placeholder={t("notePlaceholder")}
          aria-label={t("noteAriaLabel", { tool: approval.toolName })}
          className="h-8 text-xs"
          disabled={deciding}
        />

        <div className="flex items-center justify-end gap-2">
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-7 gap-1 px-2.5 text-xs"
            disabled={deciding}
            onClick={() => void onDecide(approval, false, note)}
          >
            <X className="size-3.5" />
            {t("reject")}
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-7 gap-1 px-2.5 text-xs"
            disabled={deciding}
            onClick={() => void onDecide(approval, true, note)}
          >
            {deciding ? <Loader2 className="size-3.5 animate-spin" /> : <Check className="size-3.5" />}
            {t("approve")}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

type TimelineItem =
  | { kind: "thought"; seq: number; text: string }
  | { kind: "terminal_group"; seq: number; count: number }
  | { kind: "event"; event: AgentTrajectoryEventDTO };

function buildTimelineItems(events: AgentTrajectoryEventDTO[]): TimelineItem[] {
  const items: TimelineItem[] = [];
  for (const event of events) {
    if (event.eventType === "message_delta") {
      // Rendered together as the Agent response markdown block below.
      continue;
    }
    if (event.eventType === "thought" && isRecord(event.payload)) {
      const delta = readString(event.payload, "delta") ?? "";
      if (!delta) {
        continue;
      }
      const last = items.at(-1);
      if (last && last.kind === "thought") {
        last.text += delta;
      } else {
        items.push({ kind: "thought", seq: event.seq, text: delta });
      }
      continue;
    }
    if (event.eventType === "terminal_chunk") {
      const last = items.at(-1);
      if (last && last.kind === "terminal_group") {
        last.count += 1;
      } else {
        items.push({ kind: "terminal_group", seq: event.seq, count: 1 });
      }
      continue;
    }
    items.push({ kind: "event", event });
  }
  return items;
}

function CollapsibleThought({ text }: { text: string }) {
  const t = useTranslations("workspace.agent.trajectory");
  const [open, setOpen] = React.useState(false);

  return (
    <div className="rounded-md border border-border/60 bg-muted/25">
      <button
        type="button"
        className="flex w-full items-center gap-1.5 px-2.5 py-1.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground"
        onClick={() => setOpen((current) => !current)}
      >
        {open ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
        <Sparkles className="size-3" />
        <span>{t("thought")}</span>
      </button>
      {open ? (
        <div className="border-t border-border/50 px-2.5 py-2 whitespace-pre-wrap text-xs leading-5 text-muted-foreground">
          {text}
        </div>
      ) : null}
    </div>
  );
}

export function WorkspaceAgentTab({
  runs,
  loadingRuns,
  activeRun,
  events,
  pendingApprovals,
  streaming,
  starting,
  canceling,
  releasing,
  decidingApprovalID,
  selectedModelName,
  modelOptions,
  selectedToolIDs,
  onStartRun,
  onSelectRun,
  onRefreshRuns,
  onCancelRun,
  onReleaseSandbox,
  onDecideApproval,
  onOpenArtifact,
  onOpenTerminal,
}: WorkspaceAgentTabProps) {
  const t = useTranslations("workspace.agent");
  const [prompt, setPrompt] = React.useState("");
  const [modelOverride, setModelOverride] = React.useState(selectedModelName || DEFAULT_MODEL_SENTINEL);
  const [maxStepsInput, setMaxStepsInput] = React.useState("12");

  React.useEffect(() => {
    if (selectedModelName) {
      setModelOverride(selectedModelName);
    }
  }, [selectedModelName]);

  const timelineItems = React.useMemo(() => buildTimelineItems(events), [events]);
  const streamedResponseText = React.useMemo(() => extractMessageDeltaText(events), [events]);
  const displayFinalText = streamedResponseText || activeRun?.finalOutput || "";
  const canCancel = Boolean(activeRun && !isTerminalAgentRunStatus(activeRun.status));

  const handleSubmit = React.useCallback(
    async (event: React.FormEvent) => {
      event.preventDefault();
      const trimmed = prompt.trim();
      if (!trimmed) {
        return;
      }
      const parsedSteps = Number.parseInt(maxStepsInput, 10);
      const maxSteps = Number.isFinite(parsedSteps) && parsedSteps > 0 ? Math.min(50, parsedSteps) : 12;
      const resolvedModel = modelOverride === DEFAULT_MODEL_SENTINEL ? "" : modelOverride;
      const started = await onStartRun({
        prompt: trimmed,
        model: resolvedModel,
        toolIds: selectedToolIDs,
        maxSteps,
      });
      if (started) {
        setPrompt("");
      }
    },
    [maxStepsInput, modelOverride, onStartRun, prompt, selectedToolIDs],
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <form
        className="shrink-0 space-y-2 border-b border-border/60 p-3"
        onSubmit={(event) => void handleSubmit(event)}
      >
        <div className="flex items-center justify-between gap-2">
          <span className="flex items-center gap-1.5 text-xs font-semibold">
            <Bot className="size-3.5 text-primary" />
            {t("launcherTitle")}
          </span>
          {selectedToolIDs.length > 0 ? (
            <Badge variant="secondary" className="h-5 text-[10px]">
              {t("mcpToolsCount", { count: selectedToolIDs.length })}
            </Badge>
          ) : null}
        </div>

        <Textarea
          value={prompt}
          onChange={(event) => setPrompt(event.target.value)}
          placeholder={t("promptPlaceholder")}
          className="h-20 resize-none text-xs leading-5"
          disabled={starting}
        />

        <div className="flex flex-wrap items-center gap-2">
          {modelOptions.length > 0 ? (
            <Select value={modelOverride} onValueChange={setModelOverride}>
              <SelectTrigger className="h-7 min-w-0 flex-1 text-xs" aria-label={t("modelLabel")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={DEFAULT_MODEL_SENTINEL}>{t("defaultModel")}</SelectItem>
                {modelOptions.map((item) => (
                  <SelectItem key={item.platformModelName} value={item.platformModelName}>
                    {item.displayName}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : null}

          <div className="flex items-center gap-1">
            <span className="text-[11px] text-muted-foreground">{t("maxSteps")}</span>
            <Input
              type="number"
              min={1}
              max={50}
              value={maxStepsInput}
              onChange={(event) => setMaxStepsInput(event.target.value)}
              aria-label={t("maxSteps")}
              className="h-7 w-16 text-xs"
            />
          </div>

          <Button
            type="submit"
            size="sm"
            className="ml-auto h-7 gap-1 px-3 text-xs"
            disabled={starting || !prompt.trim()}
          >
            {starting ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3.5" />}
            {starting ? t("starting") : t("startRun")}
          </Button>
        </div>
      </form>

      <div className="flex shrink-0 items-center gap-2 border-b border-border/60 bg-muted/20 px-3 py-2">
        <div className="min-w-0 flex-1">
          {runs.length > 0 ? (
            <Select
              value={activeRun?.runId ?? ""}
              onValueChange={(value) => void onSelectRun(value)}
            >
              <SelectTrigger className="h-7 text-xs" aria-label={t("selectRun")}>
                <SelectValue placeholder={t("recentRuns")} />
              </SelectTrigger>
              <SelectContent>
                {runs.map((run) => (
                  <SelectItem key={run.runId} value={run.runId}>
                    <span className="truncate">
                      [{t(`status.${run.status}`)}] {run.prompt.slice(0, 48)}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : (
            <p className="text-xs text-muted-foreground">{t("noRuns")}</p>
          )}
        </div>

        <Button
          type="button"
          size="icon-xs"
          variant="ghost"
          aria-label={t("refreshRuns")}
          title={t("refreshRuns")}
          disabled={loadingRuns}
          onClick={() => void onRefreshRuns()}
        >
          <RefreshCw className={cn("size-3.5", loadingRuns && "animate-spin")} />
        </Button>
      </div>

      <div className="min-h-0 flex-1 space-y-3 overflow-y-auto p-3">
        {pendingApprovals.length > 0 ? (
          <div className="space-y-2">
            <p className="text-xs font-semibold text-amber-700 dark:text-amber-300">
              {t("approval.pendingSection", { count: pendingApprovals.length })}
            </p>
            {pendingApprovals.map((approval) => (
              <ApprovalCard
                key={approval.approvalId}
                approval={approval}
                deciding={decidingApprovalID === approval.approvalId}
                onDecide={onDecideApproval}
              />
            ))}
          </div>
        ) : null}

        {activeRun ? (
          <div className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border/60 bg-card px-3 py-2">
              <div className="flex flex-wrap items-center gap-1.5">
                <Badge variant={statusBadgeVariant(activeRun.status)} className="h-5 gap-1 text-[10px]">
                  {streaming ? <Loader2 className="size-2.5 animate-spin" /> : null}
                  {t(`status.${activeRun.status}`)}
                </Badge>
                <span className="font-mono text-[11px] text-muted-foreground tabular-nums">
                  {t("stepProgress", { step: activeRun.stepCount, maxSteps: activeRun.maxSteps })}
                </span>
              </div>

              <div className="flex items-center gap-1.5">
                {canCancel ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="destructive"
                    className="h-6 gap-1 px-2 text-[11px]"
                    disabled={canceling}
                    onClick={() => void onCancelRun()}
                  >
                    <Square className="size-3" />
                    {t("cancelRun")}
                  </Button>
                ) : null}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-6 gap-1 px-2 text-[11px]"
                  disabled={releasing}
                  onClick={() => void onReleaseSandbox()}
                >
                  <PowerOff className="size-3" />
                  {t("releaseSandbox")}
                </Button>
              </div>
            </div>

            {timelineItems.length === 0 && !displayFinalText ? (
              <p className="py-6 text-center text-xs text-muted-foreground">{t("trajectory.empty")}</p>
            ) : (
              <div className="space-y-2">
                {timelineItems.map((item) => {
                  if (item.kind === "thought") {
                    return <CollapsibleThought key={`thought-${item.seq}`} text={item.text} />;
                  }

                  if (item.kind === "terminal_group") {
                    return (
                      <div
                        key={`term-${item.seq}`}
                        className="flex items-center justify-between rounded-md border border-border/60 bg-muted/20 px-2.5 py-1.5 text-xs"
                      >
                        <span className="flex items-center gap-1.5 text-muted-foreground">
                          <Terminal className="size-3.5" />
                          {t("trajectory.terminalChunk")}
                        </span>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="h-6 px-2 text-[11px]"
                          onClick={onOpenTerminal}
                        >
                          {t("trajectory.viewInTerminal")}
                        </Button>
                      </div>
                    );
                  }

                  const { event } = item;
                  const payload = isRecord(event.payload) ? event.payload : {};

                  if (event.eventType === "plan") {
                    const maxSteps = readFiniteNumber(payload, "maxSteps") ?? activeRun.maxSteps;
                    const tools = isStringArray(payload.tools) ? payload.tools : [];
                    return (
                      <div
                        key={event.seq}
                        className="rounded-md border border-border/60 bg-muted/20 px-2.5 py-2 text-xs"
                      >
                        <p className="font-medium">{t("trajectory.plan")}</p>
                        <p className="mt-0.5 text-[11px] text-muted-foreground">
                          {t("trajectory.planSummary", { maxSteps, toolCount: tools.length })}
                        </p>
                      </div>
                    );
                  }

                  if (event.eventType === "tool_call") {
                    const toolName = readString(payload, "toolName") ?? "tool";
                    const toolSource = readString(payload, "toolSource") ?? "";
                    return (
                      <div
                        key={event.seq}
                        className="space-y-1 rounded-md border border-border/60 bg-card px-2.5 py-2 text-xs"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="flex items-center gap-1.5 font-mono font-medium">
                            <Wrench className="size-3 text-muted-foreground" />
                            {toolName}
                          </span>
                          {toolSource ? (
                            <Badge variant="outline" className="h-4 text-[10px]">
                              {toolSource}
                            </Badge>
                          ) : null}
                        </div>
                        <pre className="max-h-28 overflow-auto rounded bg-muted/40 p-1.5 font-mono text-[10px] leading-4 text-muted-foreground">
                          <code>{formatPayloadJSON(payload.arguments)}</code>
                        </pre>
                      </div>
                    );
                  }

                  if (event.eventType === "tool_output") {
                    const toolName = readString(payload, "toolName") ?? "tool";
                    const status = readString(payload, "status") ?? "completed";
                    const durationMs = readFiniteNumber(payload, "durationMs");
                    const errText = readString(payload, "error");
                    const isError = status === "error" || status === "rejected" || status === "expired";
                    return (
                      <div
                        key={event.seq}
                        className={cn(
                          "space-y-1 rounded-md border px-2.5 py-2 text-xs",
                          isError ? "border-destructive/40 bg-destructive/5" : "border-border/60 bg-muted/15",
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono text-[11px] font-medium">
                            {t("trajectory.toolOutput")} · {toolName}
                          </span>
                          <div className="flex items-center gap-1">
                            {durationMs !== undefined ? (
                              <span className="font-mono text-[10px] text-muted-foreground">
                                {durationMs} ms
                              </span>
                            ) : null}
                            <Badge variant={isError ? "destructive" : "secondary"} className="h-4 text-[10px]">
                              {status}
                            </Badge>
                          </div>
                        </div>
                        {errText ? (
                          <p className="text-[11px] text-destructive">{errText}</p>
                        ) : (
                          <pre className="max-h-28 overflow-auto rounded bg-background/70 p-1.5 font-mono text-[10px] leading-4 text-muted-foreground">
                            <code>{formatPayloadJSON(payload.output)}</code>
                          </pre>
                        )}
                      </div>
                    );
                  }

                  if (event.eventType === "artifact_changed") {
                    const artifactPath = readString(payload, "path") ?? "";
                    const action = readString(payload, "action") ?? "modified";
                    const deleted = action === "deleted";
                    return (
                      <div
                        key={event.seq}
                        className="flex items-center justify-between gap-2 rounded-md border border-border/60 bg-card px-2.5 py-1.5 text-xs"
                      >
                        <span className="flex min-w-0 items-center gap-1.5">
                          <FileCode2 className="size-3.5 shrink-0 text-primary" />
                          <span className="truncate font-mono text-[11px]">{artifactPath}</span>
                        </span>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="h-6 shrink-0 px-2 text-[11px]"
                          disabled={deleted || !artifactPath}
                          onClick={() => artifactPath && onOpenArtifact(artifactPath)}
                        >
                          {t("trajectory.artifactChanged", { action })}
                        </Button>
                      </div>
                    );
                  }

                  if (event.eventType === "approval_required" || event.eventType === "approval_resolved") {
                    const toolName = readString(payload, "toolName") ?? "";
                    const resolvedStatus = readString(payload, "status") ?? "";
                    const note = readString(payload, "note");
                    return (
                      <div
                        key={event.seq}
                        className="rounded-md border border-amber-500/30 bg-amber-500/5 px-2.5 py-1.5 text-xs"
                      >
                        <span className="font-medium">
                          {event.eventType === "approval_required"
                            ? t("trajectory.approvalRequired")
                            : t("trajectory.approvalResolved", { status: resolvedStatus })}
                        </span>
                        {toolName ? <span className="ml-1.5 font-mono text-[11px]">{toolName}</span> : null}
                        {note ? <p className="mt-0.5 text-[11px] text-muted-foreground">{note}</p> : null}
                      </div>
                    );
                  }

                  if (event.eventType === "failed" || event.eventType === "canceled") {
                    const message = readString(payload, "error") ?? readString(payload, "reason") ?? "";
                    return (
                      <Alert key={event.seq} variant="destructive" className="py-2">
                        <AlertDescription className="text-xs">
                          <span className="font-medium">
                            {event.eventType === "failed" ? t("trajectory.failed") : t("trajectory.canceled")}
                          </span>
                          {message ? `: ${message}` : ""}
                        </AlertDescription>
                      </Alert>
                    );
                  }

                  if (event.eventType === "completed") {
                    return (
                      <div
                        key={event.seq}
                        className="rounded-md border border-emerald-500/30 bg-emerald-500/5 px-2.5 py-1.5 text-xs font-medium text-emerald-700 dark:text-emerald-300"
                      >
                        {t("trajectory.completed")}
                      </div>
                    );
                  }

                  return null;
                })}
              </div>
            )}

            {displayFinalText ? (
              <Card>
                <CardHeader className="pb-2">
                  <CardTitle className="text-xs font-semibold">{t("trajectory.response")}</CardTitle>
                </CardHeader>
                <CardContent className="prose-sm max-w-none text-xs">
                  <StreamdownRender content={displayFinalText} streaming={streaming} />
                </CardContent>
              </Card>
            ) : null}
          </div>
        ) : null}
      </div>
    </div>
  );
}
