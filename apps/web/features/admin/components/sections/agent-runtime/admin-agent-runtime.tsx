"use client";

import {
  Activity,
  AlertTriangle,
  Box,
  Cpu,
  Flame,
  HardDrive,
  Layers,
  Loader2,
  MemoryStick,
  RefreshCw,
  ShieldAlert,
  Timer,
} from "lucide-react";
import { useLocale, useTranslations } from "next-intl";
import * as React from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Switch } from "@/components/ui/switch";
import { useAdminAgentRuntimeStats } from "@/features/admin/hooks/use-admin-agent-runtime-stats";
import { cn } from "@/lib/utils";
import { SettingsPage } from "@/shared/components/settings-layout";

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${units[unitIndex]}`;
}

function clampPercent(used: number, total: number): number {
  if (!Number.isFinite(used) || !Number.isFinite(total) || total <= 0) {
    return 0;
  }
  return Math.max(0, Math.min(100, Math.round((used / total) * 100)));
}

function barColorClass(percent: number): string {
  if (percent >= 90) {
    return "bg-destructive";
  }
  if (percent >= 75) {
    return "bg-amber-500";
  }
  return "bg-primary";
}

function formatClock(iso: string | null, locale: string): string {
  if (!iso) {
    return "";
  }
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) {
    return "";
  }
  return new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).format(date);
}

type UsageMeterProps = {
  icon: React.ReactNode;
  label: string;
  usedBytes: number;
  totalBytes: number;
  summaryText: string;
};

function UsageMeter({ icon, label, usedBytes, totalBytes, summaryText }: UsageMeterProps) {
  const percent = clampPercent(usedBytes, totalBytes);
  return (
    <Card>
      <CardHeader className="pb-2">
        <div className="flex items-center justify-between gap-2">
          <CardTitle className="flex items-center gap-2 text-sm font-medium">
            {icon}
            <span>{label}</span>
          </CardTitle>
          <span className="font-mono text-xs text-muted-foreground tabular-nums">{percent}%</span>
        </div>
      </CardHeader>
      <CardContent className="space-y-2">
        <div className="h-2 w-full overflow-hidden rounded-full bg-muted">
          <div
            className={cn("h-full rounded-full transition-all duration-300", barColorClass(percent))}
            style={{ width: `${percent}%` }}
          />
        </div>
        <p className="font-mono text-xs text-muted-foreground tabular-nums">{summaryText}</p>
      </CardContent>
    </Card>
  );
}

type CounterTileProps = {
  label: string;
  value: number;
  sublabel?: string;
  alertOnNonZero?: boolean;
};

function CounterTile({ label, value, sublabel, alertOnNonZero = false }: CounterTileProps) {
  const highlighted = alertOnNonZero && value > 0;
  return (
    <div
      className={cn(
        "rounded-lg border p-3 transition-colors",
        highlighted ? "border-destructive/40 bg-destructive/5" : "border-border/70 bg-card",
      )}
    >
      <p className="text-xs text-muted-foreground">{label}</p>
      <p
        className={cn(
          "mt-1 font-mono text-xl font-semibold tabular-nums",
          highlighted ? "text-destructive" : "text-foreground",
        )}
      >
        {value.toLocaleString()}
      </p>
      {sublabel ? <p className="mt-0.5 text-[11px] text-muted-foreground">{sublabel}</p> : null}
    </div>
  );
}

export function AdminAgentRuntimePage() {
  const t = useTranslations("adminAgentRuntime");
  const locale = useLocale();
  const {
    stats,
    loading,
    refreshing,
    errorMessage,
    lastUpdatedAt,
    autoRefresh,
    setAutoRefresh,
    refresh,
  } = useAdminAgentRuntimeStats();

  const sandbox = stats?.sandbox;
  const counters = sandbox?.counters;
  const diskPercent = sandbox ? clampPercent(sandbox.diskUsedBytes, sandbox.diskTotalBytes) : 0;
  const memoryPercent = sandbox ? clampPercent(sandbox.memoryUsedBytes, sandbox.memoryTotalBytes) : 0;
  const totalPoolClaims = counters ? counters.warmHits + counters.coldStarts : 0;
  const warmHitRate =
    counters && totalPoolClaims > 0 ? Math.round((counters.warmHits / totalPoolClaims) * 100) : 0;
  const totalOccupiedSandboxes = sandbox ? sandbox.activeSandboxes + sandbox.idleSandboxes : 0;
  const sandboxOccupancyPercent = sandbox ? clampPercent(totalOccupiedSandboxes, sandbox.maxSandboxes) : 0;
  const formattedUpdatedAt = React.useMemo(() => formatClock(lastUpdatedAt, locale), [lastUpdatedAt, locale]);

  if (loading) {
    return (
      <SettingsPage>
        <div className="space-y-1">
          <h2 className="text-lg font-semibold">{t("title")}</h2>
          <p className="text-sm text-muted-foreground">{t("description")}</p>
        </div>
        <div className="flex items-center justify-center py-16">
          <Loader2 className="size-6 animate-spin text-muted-foreground" />
        </div>
      </SettingsPage>
    );
  }

  return (
    <SettingsPage>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <h2 className="text-lg font-semibold">{t("title")}</h2>
          <p className="text-sm text-muted-foreground">{t("description")}</p>
        </div>
        <div className="flex flex-wrap items-center gap-3">
          {formattedUpdatedAt ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("lastUpdated", { time: formattedUpdatedAt })}
            </span>
          ) : null}
          <div className="flex items-center gap-2">
            <span className="text-xs text-muted-foreground">{t("autoRefresh")}</span>
            <Switch
              size="sm"
              checked={autoRefresh}
              onCheckedChange={setAutoRefresh}
              aria-label={t("autoRefresh")}
            />
          </div>
          <Button type="button" size="sm" variant="outline" onClick={() => void refresh()} disabled={refreshing}>
            <RefreshCw className={cn("size-3.5", refreshing && "animate-spin")} />
            {t("refresh")}
          </Button>
        </div>
      </div>

      {errorMessage ? (
        <Alert variant="destructive">
          <AlertTriangle className="size-4" />
          <AlertDescription>{errorMessage}</AlertDescription>
        </Alert>
      ) : null}

      {stats?.error ? (
        <Alert variant="destructive">
          <ShieldAlert className="size-4" />
          <AlertDescription className="font-mono text-xs">{stats.error}</AlertDescription>
        </Alert>
      ) : null}

      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-sm font-semibold">
            <Activity className="size-4 text-muted-foreground" />
            <span>{t("status.title")}</span>
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant={stats?.enabled ? "default" : "secondary"}>
              {stats?.enabled ? t("status.enabled") : t("status.disabled")}
            </Badge>
            <Badge variant={stats?.configured ? "default" : "outline"}>
              {stats?.configured ? t("status.configured") : t("status.notConfigured")}
            </Badge>
            <Badge variant={stats?.endpointConfigured ? "secondary" : "outline"}>
              {stats?.endpointConfigured ? t("status.endpointConfigured") : t("status.endpointMissing")}
            </Badge>
            <Badge variant={stats?.healthy ? "default" : "destructive"}>
              {stats?.healthy ? t("status.healthy") : t("status.unhealthy")}
            </Badge>
            <Badge variant="outline" className="gap-1 font-mono text-xs">
              <Cpu className="size-3" />
              <span>
                {t("status.engine")}: {sandbox?.runtime || t("status.unknownEngine")}
              </span>
            </Badge>
          </div>

          {!stats?.enabled || !stats?.configured ? (
            <p className="rounded-md border border-border/60 bg-muted/30 px-3 py-2.5 text-xs leading-5 text-muted-foreground">
              {t("notConfiguredHint")}
            </p>
          ) : null}
        </CardContent>
      </Card>

      <div className="space-y-3">
        <h3 className="text-sm font-semibold">{t("capacity.title")}</h3>
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                <span>{t("capacity.activeRuns")}</span>
                <Activity className="size-4" />
              </CardTitle>
            </CardHeader>
            <CardContent>
              <p className="font-mono text-2xl font-semibold tabular-nums">{stats?.activeRuns ?? 0}</p>
              <p className="mt-1 text-[11px] leading-4 text-muted-foreground">{t("capacity.activeRunsHint")}</p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                <span>{t("capacity.warmPool")}</span>
                <Flame className="size-4" />
              </CardTitle>
            </CardHeader>
            <CardContent>
              <p className="font-mono text-2xl font-semibold tabular-nums">
                {sandbox ? `${sandbox.warmPoolCount} / ${sandbox.warmPoolTarget}` : "-"}
              </p>
              <p className="mt-1 text-[11px] leading-4 text-muted-foreground">{t("capacity.warmPoolHint")}</p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                <span>{t("capacity.sandboxes")}</span>
                <Box className="size-4" />
              </CardTitle>
            </CardHeader>
            <CardContent className="space-y-2">
              <p className="font-mono text-2xl font-semibold tabular-nums">
                {sandbox ? `${sandbox.activeSandboxes} / ${sandbox.maxSandboxes}` : "-"}
              </p>
              {sandbox ? (
                <>
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                    <div
                      className={cn("h-full rounded-full transition-all", barColorClass(sandboxOccupancyPercent))}
                      style={{ width: `${sandboxOccupancyPercent}%` }}
                    />
                  </div>
                  <p className="text-[11px] text-muted-foreground tabular-nums">
                    {t("capacity.sandboxesDetail", {
                      active: sandbox.activeSandboxes,
                      idle: sandbox.idleSandboxes,
                      max: sandbox.maxSandboxes,
                    })}
                  </p>
                </>
              ) : null}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="pb-2">
              <CardTitle className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                <span>{t("capacity.waitQueue")}</span>
                <Layers className="size-4" />
              </CardTitle>
            </CardHeader>
            <CardContent>
              <p className="font-mono text-2xl font-semibold tabular-nums">
                {sandbox ? sandbox.queueDepth : "-"}
              </p>
              {sandbox ? (
                <p className="mt-1 text-[11px] text-muted-foreground tabular-nums">
                  {t("capacity.waitQueueDetail", {
                    depth: sandbox.queueDepth,
                    max: sandbox.maxQueueDepth,
                  })}
                </p>
              ) : null}
            </CardContent>
          </Card>
        </div>
      </div>

      {sandbox ? (
        <div className="space-y-3">
          <h3 className="text-sm font-semibold">{t("resources.title")}</h3>
          <div className="grid gap-3 md:grid-cols-2">
            <UsageMeter
              icon={<HardDrive className="size-4 text-muted-foreground" />}
              label={t("resources.disk")}
              usedBytes={sandbox.diskUsedBytes}
              totalBytes={sandbox.diskTotalBytes}
              summaryText={t("resources.usedOfTotal", {
                used: formatBytes(sandbox.diskUsedBytes),
                total: formatBytes(sandbox.diskTotalBytes),
                percent: diskPercent,
              })}
            />
            <UsageMeter
              icon={<MemoryStick className="size-4 text-muted-foreground" />}
              label={t("resources.memory")}
              usedBytes={sandbox.memoryUsedBytes}
              totalBytes={sandbox.memoryTotalBytes}
              summaryText={t("resources.usedOfTotal", {
                used: formatBytes(sandbox.memoryUsedBytes),
                total: formatBytes(sandbox.memoryTotalBytes),
                percent: memoryPercent,
              })}
            />
          </div>
        </div>
      ) : null}

      {counters ? (
        <Card>
          <CardHeader className="pb-3">
            <CardTitle className="flex items-center gap-2 text-sm font-semibold">
              <Timer className="size-4 text-muted-foreground" />
              <span>{t("counters.title")}</span>
            </CardTitle>
            <CardDescription className="text-xs">{t("counters.description")}</CardDescription>
          </CardHeader>
          <CardContent>
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
              <CounterTile label={t("counters.totalExecs")} value={counters.totalExecs} />
              <CounterTile
                label={t("counters.warmHits")}
                value={counters.warmHits}
                sublabel={totalPoolClaims > 0 ? t("counters.warmHitRate", { rate: warmHitRate }) : undefined}
              />
              <CounterTile label={t("counters.coldStarts")} value={counters.coldStarts} />
              <CounterTile label={t("counters.sessionReuses")} value={counters.sessionReuses} />
              <CounterTile label={t("counters.lruEvictions")} value={counters.lruEvictions} />
              <CounterTile label={t("counters.timeouts")} value={counters.timeouts} alertOnNonZero />
              <CounterTile label={t("counters.oomKills")} value={counters.oomKills} alertOnNonZero />
              <CounterTile label={t("counters.quotaRejections")} value={counters.quotaRejections} alertOnNonZero />
              <CounterTile
                label={t("counters.symlinkRejections")}
                value={counters.symlinkRejections}
                alertOnNonZero
              />
            </div>
          </CardContent>
        </Card>
      ) : null}
    </SettingsPage>
  );
}
