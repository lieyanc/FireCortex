"use client";

import type { JobEventResponse, JobSnapshotResponse, PullProgressDTO } from "@firecortex/api-contract";
import {
  CheckCircle2,
  ChevronDown,
  Circle,
  Clock,
  FileCode2,
  Loader2,
  Terminal,
  XCircle,
} from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { cn } from "@/lib/utils";
import {
  formatTransferBytes,
  ImagePullProgress,
  type ImagePullProgressLabels,
} from "@/shared/components/image-pull-progress";
import { isOneOf } from "@/shared/lib/type-guards";
import type { CacheMode, DatabaseMode } from "../hooks/use-setup-wizard";

const STAGE_ORDER = ["preflight", "postgres", "redis", "compose", "migrate", "config", "restart"] as const;
type StageKey = (typeof STAGE_ORDER)[number];
type StageStatus = "pending" | "running" | "done" | "failed";

type StageState = {
  key: StageKey;
  status: StageStatus;
  substep?: string;
  latestMessage?: string;
  pull?: PullProgressDTO;
  hasService: boolean;
};

const isStageKey = isOneOf(STAGE_ORDER);

function formatDuration(seconds: number): string {
  const clamped = Math.max(0, Math.floor(seconds));
  const mins = Math.floor(clamped / 60);
  const secs = clamped % 60;
  return `${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
}

function formatLogTime(timestamp: string): string {
  const date = new Date(timestamp);
  if (Number.isNaN(date.getTime())) {
    return "--:--:--";
  }
  return date.toTimeString().slice(0, 8);
}

export function SetupProgressPanel({
  job,
  events,
  latestPercent,
  jobDone,
  jobFailed,
  databaseMode,
  cacheMode,
  composeSync,
  onBackToEdit,
}: {
  job: JobSnapshotResponse | null;
  events: JobEventResponse[];
  latestPercent: number;
  jobDone: boolean;
  jobFailed: boolean;
  databaseMode: DatabaseMode;
  cacheMode: CacheMode;
  composeSync: boolean;
  onBackToEdit: () => void;
}) {
  const t = useTranslations("setup");
  const [logsOpen, setLogsOpen] = React.useState(false);
  const logsContainerRef = React.useRef<HTMLDivElement | null>(null);
  const fallbackStartRef = React.useRef<number>(Date.now());
  const [elapsedSec, setElapsedSec] = React.useState(0);

  // Auto-open logs when deployment fails so diagnostics are immediately visible.
  React.useEffect(() => {
    if (jobFailed) {
      setLogsOpen(true);
    }
  }, [jobFailed]);

  // Keep raw log drawer scrolled to the latest entry while open.
  const eventCount = events.length;
  React.useEffect(() => {
    if (!logsOpen || eventCount === 0) return;
    const el = logsContainerRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [eventCount, logsOpen]);

  // Track elapsed wall time from the first event until completion/failure.
  const firstEventTimestamp = events[0]?.timestamp;
  const lastEventTimestamp = events[events.length - 1]?.timestamp;
  React.useEffect(() => {
    const parsedStart = firstEventTimestamp ? Date.parse(firstEventTimestamp) : Number.NaN;
    const startMs = Number.isFinite(parsedStart) ? parsedStart : fallbackStartRef.current;

    if (jobDone || jobFailed) {
      const parsedEnd = lastEventTimestamp ? Date.parse(lastEventTimestamp) : Date.now();
      const endMs = Number.isFinite(parsedEnd) ? parsedEnd : Date.now();
      setElapsedSec(Math.max(0, Math.floor((endMs - startMs) / 1000)));
      return;
    }

    const update = () => setElapsedSec(Math.max(0, Math.floor((Date.now() - startMs) / 1000)));
    update();
    const timer = window.setInterval(update, 1000);
    return () => window.clearInterval(timer);
  }, [firstEventTimestamp, jobDone, jobFailed, lastEventTimestamp]);

  const stages = React.useMemo<StageState[]>(() => {
    const byStep = new Map<StageKey, StageState>();
    let highestSeenIdx = -1;

    for (const evt of events) {
      if (!isStageKey(evt.step)) {
        continue;
      }
      const idx = STAGE_ORDER.indexOf(evt.step);
      if (idx > highestSeenIdx) {
        highestSeenIdx = idx;
      }
      const prev = byStep.get(evt.step);
      const nextStatus: StageStatus =
        evt.status === "failed"
          ? "failed"
          : evt.status === "done"
            ? "done"
            : prev?.status === "failed"
              ? "failed"
              : "running";

      byStep.set(evt.step, {
        key: evt.step,
        status: nextStatus,
        substep: evt.substep || prev?.substep,
        latestMessage: evt.message,
        pull: evt.pull ?? prev?.pull,
        hasService: Boolean(evt.service) || Boolean(prev?.hasService),
      });
    }

    const usesDocker = databaseMode === "managed" || cacheMode === "managed_redis";
    const visible: StageState[] = [];

    for (let idx = 0; idx < STAGE_ORDER.length; idx++) {
      const key = STAGE_ORDER[idx];
      const existing = byStep.get(key);

      if (!existing) {
        if (key === "preflight" && (!usesDocker || highestSeenIdx >= 1)) {
          continue;
        }
        if (key === "compose" && (!usesDocker || !composeSync || highestSeenIdx >= 4)) {
          continue;
        }
        visible.push({
          key,
          status: jobDone ? "done" : "pending",
          hasService: false,
        });
        continue;
      }

      // If a subsequent stage already began while this one wasn't explicitly failed, mark it done.
      let resolvedStatus = existing.status;
      if (resolvedStatus === "running" && (jobDone || idx < highestSeenIdx)) {
        resolvedStatus = "done";
      }
      visible.push({ ...existing, status: resolvedStatus });
    }

    return visible;
  }, [cacheMode, composeSync, databaseMode, events, jobDone]);

  const pullLabels = React.useMemo<ImagePullProgressLabels>(
    () => ({
      resolving: t("progress.pull.resolving"),
      downloading: t("progress.pull.downloading"),
      extracting: t("progress.pull.extracting"),
      done: t("progress.pull.done"),
      layers: (done, total) => t("progress.pull.layers", { done, total }),
    }),
    [t],
  );

  const stageTitle = React.useCallback(
    (stage: StageState): string => {
      switch (stage.key) {
        case "preflight":
          return t("progress.stages.preflight");
        case "postgres":
          return databaseMode === "external" && !stage.pull
            ? t("progress.stages.postgresExternal")
            : t("progress.stages.postgres");
        case "redis":
          if (!stage.pull && !stage.hasService && (cacheMode === "memory" || stage.latestMessage?.toLowerCase().includes("memory"))) {
            return t("progress.stages.redisMemory");
          }
          return t("progress.stages.redis");
        case "compose":
          return t("progress.stages.compose");
        case "migrate":
          return t("progress.stages.migrate");
        case "config":
          return t("progress.stages.config");
        case "restart":
          return t("progress.stages.restart");
      }
    },
    [cacheMode, databaseMode, t],
  );

  const substepLabel = React.useCallback(
    (substep?: string, pull?: PullProgressDTO): string | null => {
      if (!substep) return null;
      if (substep === "pull" && pull) {
        if (pull.phase === "downloading") return t("progress.pull.downloading");
        if (pull.phase === "extracting") return t("progress.pull.extracting");
        if (pull.phase === "done") return t("progress.pull.done");
        return t("progress.pull.resolving");
      }
      switch (substep) {
        case "network":
        case "inspect":
          return t("progress.substeps.prepare");
        case "pull":
          return t("progress.substeps.pull");
        case "create":
        case "start":
          return t("progress.substeps.start");
        case "health":
          return t("progress.substeps.health");
        default:
          return null;
      }
    },
    [t],
  );

  const activeStage = stages.find((s) => s.status === "running");
  const failedStage = stages.find((s) => s.status === "failed");
  const clampedPercent = Math.max(0, Math.min(100, Math.round(latestPercent)));

  const overallStatusLabel = React.useMemo(() => {
    if (jobDone) {
      return t("progress.waitingReady");
    }
    if (jobFailed) {
      return failedStage ? `${stageTitle(failedStage)} · ${t("progress.statusFailed")}` : t("progress.failedTitle");
    }
    if (activeStage) {
      const sub = substepLabel(activeStage.substep, activeStage.pull);
      return sub ? `${stageTitle(activeStage)} · ${sub}` : stageTitle(activeStage);
    }
    return t("progress.preparing");
  }, [activeStage, failedStage, jobDone, jobFailed, stageTitle, substepLabel, t]);

  const failureMessage = job?.error || failedStage?.latestMessage;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-lg">
          {jobDone ? (
            <CheckCircle2 className="size-5 text-emerald-500" />
          ) : jobFailed ? (
            <XCircle className="size-5 text-destructive" />
          ) : (
            <Loader2 className="size-5 animate-spin text-primary" />
          )}
          {jobDone ? t("progress.doneTitle") : jobFailed ? t("progress.failedTitle") : t("progress.title")}
        </CardTitle>
        <CardDescription>{jobDone ? t("progress.doneDesc") : t("progress.subtitle")}</CardDescription>
      </CardHeader>

      <CardContent className="space-y-4">
        {/* Overall progress bar */}
        <div className="space-y-2">
          <div className="flex items-center justify-between gap-3 text-xs">
            <span className="truncate font-medium text-foreground">{overallStatusLabel}</span>
            <div className="flex shrink-0 items-center gap-2.5 text-muted-foreground">
              {elapsedSec > 0 ? (
                <span className="inline-flex items-center gap-1 font-mono text-[11px] tabular-nums">
                  <Clock className="size-3 opacity-70" />
                  {formatDuration(elapsedSec)}
                </span>
              ) : null}
              <span className="font-mono font-semibold tabular-nums text-foreground">{clampedPercent}%</span>
            </div>
          </div>
          <div className="h-2 w-full overflow-hidden rounded-full bg-muted">
            <div
              className={cn(
                "h-full rounded-full transition-[width] duration-300 ease-out",
                jobFailed ? "bg-destructive" : jobDone ? "bg-emerald-500" : "bg-primary",
              )}
              style={{ width: `${clampedPercent}%` }}
            />
          </div>
        </div>

        {/* Structured pipeline checklist */}
        <ol className="space-y-2">
          {stages.map((stage) => {
            const sub = stage.status === "running" ? substepLabel(stage.substep, stage.pull) : null;
            const showPullBar =
              Boolean(stage.pull) &&
              stage.status === "running" &&
              (stage.substep === "pull" || stage.pull?.phase !== "done");

            const donePullMeta =
              stage.status === "done" && stage.pull && stage.pull.totalBytes > 0
                ? formatTransferBytes(stage.pull.totalBytes)
                : null;

            return (
              <li
                key={stage.key}
                className={cn(
                  "rounded-lg border px-3.5 py-2.5 transition-colors",
                  stage.status === "running" && "border-primary/40 bg-primary/5",
                  stage.status === "done" && "border-border/60 bg-muted/20",
                  stage.status === "failed" && "border-destructive/40 bg-destructive/5",
                  stage.status === "pending" && "border-border/40 bg-transparent opacity-65",
                )}
              >
                <div className="flex items-center justify-between gap-3">
                  <div className="flex min-w-0 items-center gap-2.5">
                    {stage.status === "done" ? (
                      <CheckCircle2 className="size-4 shrink-0 text-emerald-500" />
                    ) : stage.status === "running" ? (
                      <Loader2 className="size-4 shrink-0 animate-spin text-primary" />
                    ) : stage.status === "failed" ? (
                      <XCircle className="size-4 shrink-0 text-destructive" />
                    ) : (
                      <Circle className="size-3.5 shrink-0 text-muted-foreground/50" />
                    )}
                    <span
                      className={cn(
                        "truncate text-sm",
                        stage.status === "running" ? "font-semibold text-foreground" : "font-medium text-foreground",
                        stage.status === "pending" && "font-normal text-muted-foreground",
                      )}
                    >
                      {stageTitle(stage)}
                    </span>
                  </div>

                  <div className="flex shrink-0 items-center gap-2 text-xs">
                    {donePullMeta ? (
                      <span className="font-mono text-[11px] text-muted-foreground">{donePullMeta}</span>
                    ) : null}
                    <span
                      className={cn(
                        "rounded-full px-2 py-0.5 text-[11px] font-medium",
                        stage.status === "done" && "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400",
                        stage.status === "running" && "bg-primary/10 text-primary",
                        stage.status === "failed" && "bg-destructive/10 text-destructive",
                        stage.status === "pending" && "text-muted-foreground",
                      )}
                    >
                      {stage.status === "done"
                        ? t("progress.statusDone")
                        : stage.status === "failed"
                          ? t("progress.statusFailed")
                          : stage.status === "running"
                            ? sub || t("progress.statusRunning")
                            : t("progress.statusPending")}
                    </span>
                  </div>
                </div>

                {showPullBar && stage.pull ? (
                  <ImagePullProgress pull={stage.pull} labels={pullLabels} className="mt-2.5" />
                ) : null}
              </li>
            );
          })}
        </ol>

        {/* Explicit error banner on failure */}
        {jobFailed && failureMessage ? (
          <Alert variant="destructive">
            <XCircle className="size-4" />
            <AlertDescription className="break-all text-xs">{failureMessage}</AlertDescription>
          </Alert>
        ) : null}

        {/* Persisted config / compose paths */}
        {job?.composePath || job?.configPath ? (
          <div className="space-y-1 rounded-lg border bg-muted/30 p-3 font-mono text-xs">
            {job.configPath ? (
              <div className="flex items-center gap-2">
                <FileCode2 className="size-3.5 shrink-0 text-muted-foreground" />
                <span className="truncate">
                  {t("progress.configSaved")}: {job.configPath}
                </span>
              </div>
            ) : null}
            {job.composePath ? (
              <div className="flex items-center gap-2">
                <FileCode2 className="size-3.5 shrink-0 text-muted-foreground" />
                <span className="truncate">
                  {t("progress.composeSaved")}: {job.composePath}
                </span>
              </div>
            ) : null}
          </div>
        ) : null}

        {/* Collapsible raw event logs (collapsed by default, auto-opens on error) */}
        <Collapsible open={logsOpen} onOpenChange={setLogsOpen}>
          <CollapsibleTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 w-full justify-between px-2 text-xs text-muted-foreground hover:text-foreground"
            >
              <span className="inline-flex items-center gap-1.5">
                <Terminal className="size-3.5" />
                {logsOpen
                  ? t("progress.hideLogs", { count: events.length })
                  : t("progress.showLogs", { count: events.length })}
              </span>
              <ChevronDown className={cn("size-4 transition-transform duration-200", logsOpen && "rotate-180")} />
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            <div
              ref={logsContainerRef}
              className="mt-1.5 max-h-56 space-y-1 overflow-y-auto rounded-lg border bg-muted/20 p-3 font-mono text-[11px]"
            >
              {events.length === 0 ? (
                <div className="text-muted-foreground">{t("progress.preparing")}</div>
              ) : (
                events.map((evt, idx) => (
                  <div
                    key={`${evt.timestamp}-${evt.step}-${evt.substep ?? ""}-${idx}`}
                    className={cn(
                      "flex items-start gap-2 leading-relaxed",
                      evt.status === "failed" && "text-destructive",
                      evt.status === "done" && "text-emerald-600 dark:text-emerald-400",
                    )}
                  >
                    <span className="shrink-0 opacity-45 tabular-nums">{formatLogTime(evt.timestamp)}</span>
                    <span className="shrink-0 opacity-65">
                      [{evt.substep ? `${evt.step}/${evt.substep}` : evt.step}]
                    </span>
                    <span className="break-all">{evt.message}</span>
                  </div>
                ))
              )}
            </div>
          </CollapsibleContent>
        </Collapsible>
      </CardContent>

      <CardFooter className="justify-end gap-2">
        {jobFailed ? (
          <Button type="button" variant="outline" onClick={onBackToEdit}>
            {t("progress.backToEdit")}
          </Button>
        ) : null}
        {jobDone ? (
          <Button type="button" onClick={() => window.location.replace("/login")}>
            {t("progress.goLogin")}
          </Button>
        ) : null}
      </CardFooter>
    </Card>
  );
}
