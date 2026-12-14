"use client";

import {
  FileCode2,
  Loader2,
  PowerOff,
  Square,
  Terminal,
  Trash2,
} from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { isTerminalAgentRunStatus } from "@/features/workspace/model/workspace-utils";
import type {
  ArtifactChangeItem,
  ShellExecSummary,
  TerminalChunkLine,
} from "@/features/workspace/types/workspace";
import { cn } from "@/lib/utils";
import type { AgentRunDTO } from "@/shared/api/agent-types";

type WorkspaceTerminalTabProps = {
  activeRun: AgentRunDTO | null;
  chunks: TerminalChunkLine[];
  summaries: ShellExecSummary[];
  artifactChanges: ArtifactChangeItem[];
  streaming: boolean;
  canceling: boolean;
  releasing: boolean;
  onCancelRun: () => Promise<void>;
  onReleaseSandbox: () => Promise<void>;
  onOpenArtifact: (path: string) => void;
};

export function WorkspaceTerminalTab({
  activeRun,
  chunks,
  summaries,
  artifactChanges,
  streaming,
  canceling,
  releasing,
  onCancelRun,
  onReleaseSandbox,
  onOpenArtifact,
}: WorkspaceTerminalTabProps) {
  const t = useTranslations("workspace.terminal");
  const bottomRef = React.useRef<HTMLDivElement | null>(null);
  const canCancel = Boolean(activeRun && !isTerminalAgentRunStatus(activeRun.status));

  React.useEffect(() => {
    if (chunks.length > 0) {
      bottomRef.current?.scrollIntoView({ block: "end" });
    }
  }, [chunks.length]);

  const latestSummary = summaries.at(-1) ?? null;

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/60 px-3 py-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge variant={streaming ? "default" : "secondary"} className="h-5 gap-1 text-[10px]">
            {streaming ? <Loader2 className="size-2.5 animate-spin" /> : <Terminal className="size-2.5" />}
            {streaming ? t("streaming") : t("idle")}
          </Badge>
          {latestSummary ? (
            <>
              <Badge
                variant={latestSummary.exitCode === 0 ? "outline" : "destructive"}
                className="h-5 font-mono text-[10px]"
              >
                {t("exitCode", { code: latestSummary.exitCode })}
              </Badge>
              <Badge variant="outline" className="h-5 font-mono text-[10px]">
                {t("duration", { ms: latestSummary.durationMs })}
              </Badge>
              {latestSummary.timedOut ? (
                <Badge variant="destructive" className="h-5 text-[10px]">
                  {t("timedOut")}
                </Badge>
              ) : null}
              {latestSummary.oomKilled ? (
                <Badge variant="destructive" className="h-5 text-[10px]">
                  {t("oomKilled")}
                </Badge>
              ) : null}
            </>
          ) : null}
        </div>

        <div className="flex items-center gap-1.5">
          {canCancel ? (
            <Button
              type="button"
              size="sm"
              variant="destructive"
              className="h-7 gap-1 px-2 text-xs"
              disabled={canceling}
              onClick={() => void onCancelRun()}
            >
              {canceling ? <Loader2 className="size-3 animate-spin" /> : <Square className="size-3" />}
              {t("cancelRun")}
            </Button>
          ) : null}
          {activeRun ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 gap-1 px-2 text-xs"
              disabled={releasing}
              onClick={() => void onReleaseSandbox()}
            >
              {releasing ? <Loader2 className="size-3 animate-spin" /> : <PowerOff className="size-3" />}
              {t("releaseSandbox")}
            </Button>
          ) : null}
        </div>
      </div>

      {artifactChanges.length > 0 ? (
        <div className="shrink-0 space-y-1.5 border-b border-border/60 bg-muted/20 px-3 py-2">
          <p className="text-[11px] font-medium text-muted-foreground">{t("artifactsTitle")}</p>
          <div className="flex flex-wrap gap-1.5">
            {artifactChanges.map((item) => {
              const deleted = item.action === "deleted";
              return (
                <button
                  key={`${item.seq}:${item.path}`}
                  type="button"
                  disabled={deleted}
                  aria-label={t("openArtifact", { path: item.path })}
                  className={cn(
                    "inline-flex max-w-full items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[11px] transition-colors",
                    deleted
                      ? "cursor-not-allowed border-border/50 bg-muted/40 text-muted-foreground line-through"
                      : "border-border bg-background hover:border-primary/50 hover:bg-accent",
                  )}
                  onClick={() => {
                    if (!deleted) {
                      onOpenArtifact(item.path);
                    }
                  }}
                >
                  {deleted ? (
                    <Trash2 className="size-3 shrink-0 text-destructive" />
                  ) : (
                    <FileCode2 className="size-3 shrink-0 text-primary" />
                  )}
                  <span className="truncate">{item.path}</span>
                  <span className="shrink-0 text-[10px] text-muted-foreground">({item.action})</span>
                </button>
              );
            })}
          </div>
        </div>
      ) : null}

      <div className="min-h-0 flex-1 overflow-auto bg-zinc-950 p-3 font-mono text-xs leading-5 text-zinc-100">
        {chunks.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center gap-2 px-4 text-center text-zinc-400">
            <Terminal className="size-7 opacity-40" />
            <p className="text-xs font-medium text-zinc-300">{t("emptyTitle")}</p>
            <p className="max-w-xs text-[11px] leading-5">{t("emptyDescription")}</p>
          </div>
        ) : (
          <div className="whitespace-pre-wrap break-words">
            {chunks.map((line) => (
              <span
                key={line.seq}
                className={cn(line.stream === "stderr" ? "text-rose-400" : "text-zinc-100")}
              >
                {line.chunk}
              </span>
            ))}
            <div ref={bottomRef} />
          </div>
        )}
      </div>
    </div>
  );
}
