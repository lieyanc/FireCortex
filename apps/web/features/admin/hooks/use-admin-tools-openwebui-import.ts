import * as React from "react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { importOpenWebUI } from "@/features/admin/api";
import type { ImportOpenWebUIData, ImportOpenWebUIRequest } from "@/features/admin/api/admin-types";
import { resolveAdminErrorMessage } from "@/features/admin/utils/admin-error";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";

/**
 * OpenWebUI MCP servers import flow for the admin tools section.
 */
export function useAdminToolsOpenWebUIImport({
  onImported,
}: {
  onImported: () => Promise<void>;
}) {
  const t = useTranslations("adminConversation.openWebUIMigration");
  const toolsT = useTranslations("adminTools");
  const [openWebUIImportOpen, setOpenWebUIImportOpen] = React.useState(false);
  const [openWebUIImportPending, setOpenWebUIImportPending] = React.useState(false);
  const [openWebUIImportResult, setOpenWebUIImportResult] = React.useState<ImportOpenWebUIData | null>(null);

  async function handleImportOpenWebUI(payload: ImportOpenWebUIRequest) {
    if (openWebUIImportPending) {
      return;
    }
    setOpenWebUIImportPending(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        toast.error(toolsT("toast.sessionExpired"), { description: toolsT("toast.sessionExpiredDescription") });
        return;
      }
      const result = await importOpenWebUI(token, { ...payload, scopes: ["mcp"] });
      setOpenWebUIImportResult(result);
      if (payload.dryRun) {
        toast.success(t("toastPreviewSucceeded", { scopes: result.scopes.length }));
        return;
      }
      toast.success(t("toastSucceeded", { scopes: result.scopes.length }));
      setOpenWebUIImportOpen(false);
      await onImported();
    } catch (error) {
      toast.error(t("toastFailed"), { description: resolveAdminErrorMessage(error) });
    } finally {
      setOpenWebUIImportPending(false);
    }
  }

  return {
    openWebUIImportOpen,
    setOpenWebUIImportOpen,
    openWebUIImportPending,
    openWebUIImportResult,
    setOpenWebUIImportResult,
    handleImportOpenWebUI,
  };
}
