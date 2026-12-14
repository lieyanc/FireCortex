"use client";

import { useTranslations } from "next-intl";
import * as React from "react";
import { toast } from "sonner";
import { getAdminAgentRuntimeStats } from "@/features/admin/api";
import type { AdminAgentRuntimeStatsDTO } from "@/features/admin/api/agent-runtime-types";
import { resolveAdminErrorMessage } from "@/features/admin/utils/admin-error";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";

const AUTO_REFRESH_INTERVAL_MS = 10_000;

export function useAdminAgentRuntimeStats() {
  const t = useTranslations("adminAgentRuntime");
  const [stats, setStats] = React.useState<AdminAgentRuntimeStatsDTO | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [refreshing, setRefreshing] = React.useState(false);
  const [errorMessage, setErrorMessage] = React.useState<string | null>(null);
  const [lastUpdatedAt, setLastUpdatedAt] = React.useState<string | null>(null);
  const [autoRefresh, setAutoRefresh] = React.useState(true);

  const mountedRef = React.useRef(true);
  const requestInFlightRef = React.useRef(false);
  const abortControllerRef = React.useRef<AbortController | null>(null);

  React.useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      abortControllerRef.current?.abort();
      abortControllerRef.current = null;
    };
  }, []);

  const loadStats = React.useCallback(
    async (silent = false) => {
      if (requestInFlightRef.current || !mountedRef.current) {
        return;
      }
      requestInFlightRef.current = true;
      const controller = new AbortController();
      abortControllerRef.current = controller;

      if (!silent && mountedRef.current) {
        setRefreshing(true);
      }
      try {
        const token = await resolveAccessToken();
        if (!mountedRef.current || controller.signal.aborted) {
          return;
        }
        if (!token) {
          if (!silent) {
            toast.error(t("toast.sessionExpired"), { description: t("toast.sessionExpiredDescription") });
          }
          setErrorMessage(t("toast.sessionExpired"));
          return;
        }
        const nextStats = await getAdminAgentRuntimeStats(token, controller.signal);
        if (!mountedRef.current || controller.signal.aborted) {
          return;
        }
        setStats(nextStats);
        setErrorMessage(null);
        setLastUpdatedAt(new Date().toISOString());
      } catch (error) {
        if (!mountedRef.current || controller.signal.aborted || (error instanceof Error && error.name === "AbortError")) {
          return;
        }
        const resolved = resolveAdminErrorMessage(error, t("toast.unknownError"));
        setErrorMessage(resolved);
        if (!silent) {
          toast.error(t("toast.loadFailed"), { description: resolved });
        }
      } finally {
        if (abortControllerRef.current === controller) {
          abortControllerRef.current = null;
        }
        requestInFlightRef.current = false;
        if (mountedRef.current) {
          setLoading(false);
          setRefreshing(false);
        }
      }
    },
    [t],
  );

  React.useEffect(() => {
    void loadStats(false);
  }, [loadStats]);

  React.useEffect(() => {
    if (!autoRefresh) {
      return;
    }
    const timer = window.setInterval(() => {
      void loadStats(true);
    }, AUTO_REFRESH_INTERVAL_MS);
    return () => {
      window.clearInterval(timer);
    };
  }, [autoRefresh, loadStats]);

  return {
    stats,
    loading,
    refreshing,
    errorMessage,
    lastUpdatedAt,
    autoRefresh,
    setAutoRefresh,
    refresh: () => loadStats(false),
  };
}
