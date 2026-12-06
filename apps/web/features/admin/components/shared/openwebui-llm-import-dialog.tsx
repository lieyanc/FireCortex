"use client";

import * as React from "react";
import { AlertTriangle, Database } from "lucide-react";
import { useTranslations } from "next-intl";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogHeightTransition,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SpinnerLabel } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";
import type {
  ImportOpenWebUILLMData,
  ImportOpenWebUILLMRequest,
} from "@/features/admin/api/admin-types";
import { useFeature } from "@/shared/capabilities";

type OpenWebUILLMImportDialogProps = {
  open: boolean;
  pending: boolean;
  result: ImportOpenWebUILLMData | null;
  onOpenChange: (open: boolean) => void;
  onPreviewReset: () => void;
  onSubmit: (payload: ImportOpenWebUILLMRequest) => Promise<void>;
};

export function OpenWebUILLMImportDialog({
  open,
  pending,
  result,
  onOpenChange,
  onPreviewReset,
  onSubmit,
}: OpenWebUILLMImportDialogProps) {
  const t = useTranslations("adminUpstreams.importOpenWebUI");
  const multiUser = useFeature("multiUser");
  const [dsn, setDsn] = React.useState("");
  const [syncRemoteModels, setSyncRemoteModels] = React.useState(true);
  const previewReady = result !== null;

  React.useEffect(() => {
    if (open) {
      return;
    }
    setDsn("");
    setSyncRemoteModels(true);
  }, [open]);

  function handleDSNChange(value: string) {
    setDsn(value);
    if (result) {
      onPreviewReset();
    }
  }

  function handleSyncRemoteModelsChange(checked: boolean) {
    setSyncRemoteModels(checked);
    if (result) {
      onPreviewReset();
    }
  }

  async function handleSubmit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending || !dsn.trim()) {
      return;
    }
    await onSubmit({
      dsn: dsn.trim(),
      syncRemoteModels,
      dryRun: !previewReady,
    });
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[calc(100vw-2rem)] gap-0 overflow-hidden p-0 sm:max-w-[560px]">
        <DialogHeightTransition contentClassName="max-h-[min(86vh,760px)]">
          <DialogHeader className="shrink-0 px-4 py-4">
            <DialogTitle>{t("title")}</DialogTitle>
            <DialogDescription>{t("description")}</DialogDescription>
          </DialogHeader>

          <form className="flex min-h-0 flex-1 flex-col" onSubmit={handleSubmit}>
            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-2">
              <div className="flex items-start gap-3 rounded-md bg-muted/45 px-3 py-2">
                <Database className="mt-0.5 size-3.5 shrink-0 text-foreground" />
                <div className="min-w-0 space-y-0.5">
                  <div className="text-xs font-medium text-foreground">{t("dedupeTitle")}</div>
                  <div className="text-xs text-muted-foreground">{t("dedupeDescription")}</div>
                </div>
              </div>

              <div className="space-y-1">
                <Label htmlFor="openwebui-llm-dsn" className="text-xs font-normal text-muted-foreground">
                  {t("dsnLabel")}
                </Label>
                <Input
                  id="openwebui-llm-dsn"
                  value={dsn}
                  onChange={(event) => handleDSNChange(event.target.value)}
                  placeholder={t("dsnPlaceholder")}
                  disabled={pending}
                  autoComplete="off"
                />
              </div>

              <div className="flex items-start justify-between gap-3 rounded-md border border-border/60 px-3 py-2.5">
                <div className="min-w-0 space-y-0.5">
                  <Label htmlFor="openwebui-llm-sync-remote" className="text-xs font-medium text-foreground">
                    {t("syncRemoteModelsLabel")}
                  </Label>
                  <p className="text-xs text-muted-foreground">{t("syncRemoteModelsHint")}</p>
                </div>
                <Switch
                  id="openwebui-llm-sync-remote"
                  checked={syncRemoteModels}
                  onCheckedChange={handleSyncRemoteModelsChange}
                  disabled={pending}
                />
              </div>

              {result ? (
                <div className="space-y-2.5 rounded-md bg-muted/45 p-3 text-xs text-muted-foreground">
                  <div className="space-y-1.5">
                    <div className="font-medium text-foreground">{t("summary.upstreamsHeading")}</div>
                    <div className="grid grid-cols-2 gap-2">
                      <span>{t("summary.upstreamsScanned", { count: result.upstreamsScanned })}</span>
                      <span>{t("summary.upstreamsCreated", { count: result.upstreamsCreated })}</span>
                      <span>{t("summary.upstreamsMatched", { count: result.upstreamsMatched })}</span>
                      <span>{t("summary.upstreamsSkippedInvalid", { count: result.upstreamsSkippedInvalid })}</span>
                      {result.syncRemoteModels ? (
                        <>
                          <span>{t("summary.upstreamsRemoteSynced", { count: result.upstreamsRemoteSynced })}</span>
                          <span>{t("summary.upstreamsRemoteSyncFailed", { count: result.upstreamsRemoteSyncFailed })}</span>
                        </>
                      ) : null}
                    </div>
                  </div>

                  <div className="space-y-1.5 border-t border-border/60 pt-2">
                    <div className="font-medium text-foreground">{t("summary.modelsHeading")}</div>
                    <div className="grid grid-cols-2 gap-2">
                      <span>{t("summary.modelsScanned", { count: result.modelsScanned })}</span>
                      <span>{t("summary.modelsCreated", { count: result.modelsCreated })}</span>
                      <span>{t("summary.modelsMatched", { count: result.modelsMatched })}</span>
                      <span>{t("summary.routesCreated", { count: result.routesCreated })}</span>
                      <span>{t("summary.routesMatched", { count: result.routesMatched })}</span>
                      <span>{t("summary.modelsUnbound", { count: result.modelsUnbound })}</span>
                      {result.modelIconsUploaded > 0 ? (
                        <span>{t("summary.modelIconsUploaded", { count: result.modelIconsUploaded })}</span>
                      ) : null}
                      {result.displayGroupsCreated > 0 ? (
                        <span>{t("summary.displayGroupsCreated", { count: result.displayGroupsCreated })}</span>
                      ) : null}
                      {result.modelsSkippedInvalid > 0 ? (
                        <span>{t("summary.modelsSkippedInvalid", { count: result.modelsSkippedInvalid })}</span>
                      ) : null}
                    </div>
                  </div>

                  {multiUser || result.groupsCreated > 0 || result.modelPermissionBindingsAdded > 0 ? (
                    <div className="grid grid-cols-2 gap-2 border-t border-border/60 pt-2">
                      <span>{t("summary.groupsCreated", { count: result.groupsCreated })}</span>
                      <span>
                        {t("summary.modelPermissionBindingsAdded", { count: result.modelPermissionBindingsAdded })}
                      </span>
                    </div>
                  ) : null}

                  {result.upstreamsMissingAPIKey > 0 ? (
                    <div className="flex items-start gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-2 text-amber-700 dark:text-amber-300">
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                      <span>{t("summary.missingAPIKeyWarning", { count: result.upstreamsMissingAPIKey })}</span>
                    </div>
                  ) : null}
                </div>
              ) : null}
            </div>

            <DialogFooter className="shrink-0 px-4 py-3">
              <Button type="button" variant="ghost" disabled={pending} onClick={() => onOpenChange(false)}>
                {t("cancel")}
              </Button>
              <Button type="submit" disabled={pending || !dsn.trim()}>
                {pending ? (
                  <SpinnerLabel>{t(previewReady ? "importing" : "previewing")}</SpinnerLabel>
                ) : (
                  t(previewReady ? "submit" : "preview")
                )}
              </Button>
            </DialogFooter>
          </form>
        </DialogHeightTransition>
      </DialogContent>
    </Dialog>
  );
}
