import * as React from "react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { importOpenWebUI } from "@/features/admin/api";
import type { ImportOpenWebUIData, ImportOpenWebUIRequest } from "@/features/admin/api/admin-types";
import { resolveAdminErrorMessage } from "@/features/admin/utils/admin-error";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";

/**
 * Unified OpenWebUI full migration dialog flow for the conversation admin section.
 */
export function useAdminConversationOpenWebUIMigration() {
  const t = useTranslations("adminConversation");
  const [migrationOpen, setMigrationOpen] = React.useState(false);
  const [migrationPending, setMigrationPending] = React.useState(false);
  const [migrationResult, setMigrationResult] = React.useState<ImportOpenWebUIData | null>(null);

  async function handleRunOpenWebUIMigration(payload: ImportOpenWebUIRequest) {
    if (migrationPending) {
      return;
    }
    setMigrationPending(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        toast.error(t("toast.sessionExpired"), { description: t("toast.signInAgain") });
        return;
      }
      const result = await importOpenWebUI(token, payload);
      setMigrationResult(result);
      if (payload.dryRun) {
        toast.success(t("openWebUIMigration.toastPreviewSucceeded", { scopes: result.scopes.length }));
        return;
      }
      toast.success(t("openWebUIMigration.toastSucceeded", { scopes: result.scopes.length }));
      setMigrationOpen(false);
    } catch (error) {
      toast.error(t("openWebUIMigration.toastFailed"), { description: resolveAdminErrorMessage(error) });
    } finally {
      setMigrationPending(false);
    }
  }

  return {
    migrationOpen,
    setMigrationOpen,
    migrationPending,
    migrationResult,
    setMigrationResult,
    handleRunOpenWebUIMigration,
  };
}
