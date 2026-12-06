"use client";

import { CheckCircle2, Download, Layers, Loader2, Package } from "lucide-react";
import * as React from "react";
import { cn } from "@/lib/utils";

export type ImagePullProgressData = {
  image: string;
  phase: string;
  currentBytes: number;
  totalBytes: number;
  layersDone: number;
  layersTotal: number;
  percent: number;
};

export type ImagePullProgressLabels = {
  resolving: string;
  downloading: string;
  extracting: string;
  done: string;
  layers: (done: number, total: number) => string;
};

export function formatTransferBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }
  return idx === 0 ? `${Math.round(value)} B` : `${value.toFixed(1)} ${units[idx]}`;
}

export function ImagePullProgress({
  pull,
  labels,
  className,
}: {
  pull: ImagePullProgressData;
  labels: ImagePullProgressLabels;
  className?: string;
}) {
  const [speedBps, setSpeedBps] = React.useState(0);
  const sampleRef = React.useRef<{ image: string; bytes: number; atMs: number; speed: number }>({
    image: "",
    bytes: 0,
    atMs: 0,
    speed: 0,
  });

  React.useEffect(() => {
    const now = Date.now();
    const prev = sampleRef.current;

    if (pull.phase !== "downloading" || pull.totalBytes <= 0) {
      sampleRef.current = { image: pull.image, bytes: pull.currentBytes, atMs: now, speed: 0 };
      setSpeedBps(0);
      return;
    }

    if (prev.image !== pull.image || prev.atMs === 0 || pull.currentBytes < prev.bytes) {
      sampleRef.current = { image: pull.image, bytes: pull.currentBytes, atMs: now, speed: 0 };
      setSpeedBps(0);
      return;
    }

    const dtMs = now - prev.atMs;
    const dBytes = pull.currentBytes - prev.bytes;
    if (dtMs >= 400 && dBytes > 0) {
      const instant = (dBytes * 1000) / dtMs;
      const smoothed = prev.speed > 0 ? prev.speed * 0.65 + instant * 0.35 : instant;
      sampleRef.current = { image: pull.image, bytes: pull.currentBytes, atMs: now, speed: smoothed };
      setSpeedBps(smoothed);
    }
  }, [pull.currentBytes, pull.image, pull.phase, pull.totalBytes]);

  const pct = Math.max(0, Math.min(100, Math.round(pull.percent)));
  const isDone = pull.phase === "done";
  const isResolving = pull.phase === "resolving" && pct === 0;

  const phaseLabel =
    pull.phase === "done"
      ? labels.done
      : pull.phase === "extracting"
        ? labels.extracting
        : pull.phase === "downloading"
          ? labels.downloading
          : labels.resolving;

  const PhaseIcon = isDone ? CheckCircle2 : pull.phase === "extracting" ? Package : pull.phase === "downloading" ? Download : Loader2;

  return (
    <div className={cn("space-y-2 rounded-lg border bg-background/80 px-3 py-2.5", className)}>
      <div className="flex items-center justify-between gap-2 text-xs">
        <div className="flex min-w-0 items-center gap-1.5">
          <PhaseIcon
            className={cn(
              "size-3.5 shrink-0",
              isDone ? "text-emerald-500" : "text-primary",
              pull.phase === "resolving" && "animate-spin",
            )}
          />
          <span className="truncate font-mono text-[11px] font-medium text-foreground" title={pull.image}>
            {pull.image}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">{phaseLabel}</span>
          <span className="w-9 text-right font-mono text-[11px] font-semibold tabular-nums text-foreground">
            {pct}%
          </span>
        </div>
      </div>

      <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
        <div
          className={cn(
            "h-full rounded-full transition-[width] duration-300 ease-out",
            isDone ? "bg-emerald-500" : "bg-primary",
            isResolving && "w-1/3 animate-pulse opacity-70",
          )}
          style={isResolving ? undefined : { width: `${pct}%` }}
        />
      </div>

      {pull.totalBytes > 0 || pull.layersTotal > 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-[11px] tabular-nums text-muted-foreground">
          <div className="flex items-center gap-1.5 font-mono">
            {pull.totalBytes > 0 ? (
              isDone ? (
                <span>{formatTransferBytes(pull.totalBytes)}</span>
              ) : (
                <span>
                  {formatTransferBytes(pull.currentBytes)} / {formatTransferBytes(pull.totalBytes)}
                </span>
              )
            ) : null}
            {speedBps > 0 && pull.phase === "downloading" ? (
              <>
                <span className="opacity-50">·</span>
                <span className="text-foreground/80">{formatTransferBytes(speedBps)}/s</span>
              </>
            ) : null}
          </div>
          {pull.layersTotal > 0 ? (
            <div className="flex items-center gap-1">
              <Layers className="size-3 opacity-70" />
              <span>{labels.layers(pull.layersDone, pull.layersTotal)}</span>
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
