import * as React from "react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { importOpenWebUILLM } from "@/features/admin/api";
import type { ImportOpenWebUILLMData, ImportOpenWebUILLMRequest } from "@/features/admin/api/admin-types";
import { resolveAdminErrorMessage } from "@/features/admin/utils/admin-error";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";

/**
 * OpenWebUI upstream & model import flow for the models section.
 * A dry run previews counts without mutating records; a real import closes
 * the dialog and reloads the models list and presentation catalogs.
 */
export function useAdminModelsOpenWebUIImport({
  onImported,
}: {
  onImported: () => Promise<void>;
}) {
  const t = useTranslations("adminUpstreams.importOpenWebUI");
  const commonT = useTranslations("common");
  const [openWebUIImportOpen, setOpenWebUIImportOpen] = React.useState(false);
  const [openWebUIImportPending, setOpenWebUIImportPending] = React.useState(false);
  const [openWebUIImportResult, setOpenWebUIImportResult] = React.useState<ImportOpenWebUILLMData | null>(null);

  async function handleImportOpenWebUI(payload: ImportOpenWebUILLMRequest) {
    if (openWebUIImportPending) {
      return;
    }
    setOpenWebUIImportPending(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        toast.error(commonT("sessionExpired"));
        return;
      }
      const result = await importOpenWebUILLM(token, payload);
      setOpenWebUIImportResult(result);
      if (payload.dryRun) {
        toast.success(
          t("toastPreviewSucceeded", {
            upstreamsCreated: result.upstreamsCreated,
            modelsCreated: result.modelsCreated,
            routesCreated: result.routesCreated,
          }),
        );
        return;
      }
      toast.success(
        t("toastSucceeded", {
          upstreamsCreated: result.upstreamsCreated,
          modelsCreated: result.modelsCreated,
          routesCreated: result.routesCreated,
        }),
      );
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
