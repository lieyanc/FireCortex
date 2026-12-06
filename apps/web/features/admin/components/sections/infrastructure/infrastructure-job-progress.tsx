"use client";

import type { InfraJobEventDTO, InfraJobSnapshotResponse } from "@firecortex/api-contract";
import { CheckCircle2, ChevronDown, Loader2, Terminal, XCircle } from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { cn } from "@/lib/utils";
import { ImagePullProgress, type ImagePullProgressLabels } from "@/shared/components/image-pull-progress";

function formatLogTime(timestamp: string): string {
  const date = new Date(timestamp);
  if (Number.isNaN(date.getTime())) {
    return "--:--:--";
  }
  return date.toTimeString().slice(0, 8);
}

export function InfrastructureJobProgress({
  job,
  events,
}: {
  job: InfraJobSnapshotResponse;
  events: InfraJobEventDTO[];
}) {
  const t = useTranslations("adminInfrastructure");
  const [logsOpen, setLogsOpen] = React.useState(false);
  const logsRef = React.useRef<HTMLDivElement | null>(null);

  React.useEffect(() => {
    if (job.state === "failed") {
      setLogsOpen(true);
    }
  }, [job.state]);

  const eventCount = events.length;
  React.useEffect(() => {
    if (!logsOpen || eventCount === 0) return;
    const el = logsRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [eventCount, logsOpen]);

  const latestEvent = events[events.length - 1];
  const latestPct = job.state === "done" ? 100 : events.reduce((max, evt) => Math.max(max, evt.percent), 0);
  const clampedPct = Math.max(0, Math.min(100, Math.round(latestPct)));

  const latestPull = React.useMemo(() => {
    for (let i = events.length - 1; i >= 0; i--) {
      if (events[i].pull) {
        return events[i].pull;
      }
    }
    return undefined;
  }, [events]);

  const pullLabels = React.useMemo<ImagePullProgressLabels>(
    () => ({
      resolving: t("services.pull.resolving"),
      downloading: t("services.pull.downloading"),
      extracting: t("services.pull.extracting"),
      done: t("services.pull.done"),
      layers: (done, total) => t("services.pull.layers", { done, total }),
    }),
    [t],
  );

  const showPullCard = Boolean(latestPull) && (latestEvent?.step === "pull" || latestPull?.phase !== "done");

  return (
    <Card
      className={cn(
        job.state === "failed"
          ? "border-destructive/40 bg-destructive/5"
          : job.state === "done"
            ? "border-emerald-500/35 bg-emerald-500/5"
            : "border-primary/40 bg-primary/5",
      )}
    >
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center gap-2 text-sm">
          {job.state === "running" ? (
            <Loader2 className="size-4 animate-spin text-primary" />
          ) : job.state === "done" ? (
            <CheckCircle2 className="size-4 text-emerald-500" />
          ) : (
            <XCircle className="size-4 text-destructive" />
          )}
          <span>
            {job.state === "running"
              ? t("services.jobRunning", {
                  action: job.action,
                  service: job.serviceID,
                })
              : job.state === "done"
                ? t("services.jobDone")
                : t("services.jobFailed")}
          </span>
          <span className="ml-auto font-mono text-xs font-semibold tabular-nums">{clampedPct}%</span>
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <div className="space-y-1.5">
          {latestEvent && !showPullCard ? (
            <div
              className={cn(
                "truncate text-xs",
                job.state === "failed" ? "text-destructive" : "text-muted-foreground",
              )}
            >
              {latestEvent.message}
            </div>
          ) : null}
          <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
            <div
              className={cn(
                "h-full rounded-full transition-[width] duration-300 ease-out",
                job.state === "failed" ? "bg-destructive" : job.state === "done" ? "bg-emerald-500" : "bg-primary",
              )}
              style={{ width: `${clampedPct}%` }}
            />
          </div>
        </div>

        {showPullCard && latestPull ? <ImagePullProgress pull={latestPull} labels={pullLabels} /> : null}

        <Collapsible open={logsOpen} onOpenChange={setLogsOpen}>
          <CollapsibleTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 w-full justify-between px-2 text-xs text-muted-foreground hover:text-foreground"
            >
              <span className="inline-flex items-center gap-1.5">
                <Terminal className="size-3.5" />
                {logsOpen
                  ? t("services.hideJobLogs", { count: events.length })
                  : t("services.showJobLogs", { count: events.length })}
              </span>
              <ChevronDown className={cn("size-3.5 transition-transform duration-200", logsOpen && "rotate-180")} />
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            <div
              ref={logsRef}
              className="mt-1.5 max-h-40 space-y-1 overflow-y-auto rounded-md border bg-background/80 p-2.5 font-mono text-[11px]"
            >
              {events.map((evt, idx) => (
                <div
                  key={`${evt.timestamp}-${evt.step}-${idx}`}
                  className={cn(
                    "flex items-start gap-2",
                    evt.status === "failed" && "text-destructive",
                    evt.status === "done" && "text-emerald-600 dark:text-emerald-400",
                  )}
                >
                  <span className="shrink-0 opacity-45 tabular-nums">{formatLogTime(evt.timestamp)}</span>
                  <span className="shrink-0 opacity-65">[{evt.step}]</span>
                  <span className="break-all">{evt.message}</span>
                </div>
              ))}
            </div>
          </CollapsibleContent>
        </Collapsible>
      </CardContent>
    </Card>
  );
}
