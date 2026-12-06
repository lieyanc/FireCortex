"use client";

import * as React from "react";
import { AlertTriangle, Database } from "lucide-react";
import { useTranslations } from "next-intl";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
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
  ImportOpenWebUIData,
  ImportOpenWebUIRequest,
  OpenWebUIImportScope,
} from "@/features/admin/api/admin-types";
import { useFeature } from "@/shared/capabilities";

const ALL_SCOPES: readonly OpenWebUIImportScope[] = [
  "users",
  "llm",
  "prompts",
  "skills",
  "memories",
  "knowledge_bases",
  "mcp",
  "announcements",
  "settings",
  "redemption_codes",
  "conversations",
];

const MAX_RECENT_DAYS = 36500;
const RECENT_DAY_PRESETS = ["", "7", "30", "90"] as const;

function parseOptionalRecentDays(raw: string): { valid: boolean; value?: number } {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { valid: true, value: undefined };
  }
  if (!/^\d+$/.test(trimmed)) {
    return { valid: false };
  }
  const parsed = Number(trimmed);
  if (!Number.isSafeInteger(parsed) || parsed < 1 || parsed > MAX_RECENT_DAYS) {
    return { valid: false };
  }
  return { valid: true, value: parsed };
}

type OpenWebUIImportDialogProps = {
  open: boolean;
  pending: boolean;
  result: ImportOpenWebUIData | null;
  defaultScopes?: readonly OpenWebUIImportScope[];
  lockedScopes?: readonly OpenWebUIImportScope[];
  title?: string;
  description?: string;
  onOpenChange: (open: boolean) => void;
  onPreviewReset: () => void;
  onSubmit: (payload: ImportOpenWebUIRequest) => Promise<void>;
};

export function OpenWebUIImportDialog({
  open,
  pending,
  result,
  defaultScopes,
  lockedScopes,
  title,
  description,
  onOpenChange,
  onPreviewReset,
  onSubmit,
}: OpenWebUIImportDialogProps) {
  const t = useTranslations("adminConversation.openWebUIMigration");
  const multiUser = useFeature("multiUser");
  const announcementsEnabled = useFeature("announcements");
  const billingGating = useFeature("billingGating");

  const availableScopes = React.useMemo(
    () =>
      ALL_SCOPES.filter((scope) => {
        if (scope === "users") return multiUser;
        if (scope === "announcements") return announcementsEnabled;
        if (scope === "redemption_codes") return multiUser && billingGating;
        return true;
      }),
    [announcementsEnabled, billingGating, multiUser],
  );

  const initialScopes = React.useMemo<OpenWebUIImportScope[]>(() => {
    const source = lockedScopes ?? defaultScopes;
    if (source && source.length > 0) {
      return source.filter((scope) => availableScopes.includes(scope));
    }
    return [...availableScopes];
  }, [availableScopes, defaultScopes, lockedScopes]);

  const [dsn, setDsn] = React.useState("");
  const [dataDir, setDataDir] = React.useState("");
  const [selectedScopes, setSelectedScopes] = React.useState<OpenWebUIImportScope[]>(initialScopes);
  const [creditMultiplier, setCreditMultiplier] = React.useState("1");
  const [recentDays, setRecentDays] = React.useState("");
  const [syncRemoteModels, setSyncRemoteModels] = React.useState(true);
  const [syncMCPTools, setSyncMCPTools] = React.useState(true);

  const previewReady = result !== null;
  const isLocked = Boolean(lockedScopes && lockedScopes.length > 0);
  const activeScopes = isLocked ? initialScopes : selectedScopes;
  const scopeSet = React.useMemo(() => new Set<OpenWebUIImportScope>(activeScopes), [activeScopes]);

  const showDataDir = scopeSet.has("knowledge_bases") || scopeSet.has("conversations");
  const showCreditMultiplier = scopeSet.has("users") || scopeSet.has("redemption_codes");
  const showRecentDays = scopeSet.has("conversations");
  const showSyncRemoteModels = scopeSet.has("llm");
  const showSyncMCPTools = scopeSet.has("mcp");

  const parsedRecentDays = React.useMemo(() => parseOptionalRecentDays(recentDays), [recentDays]);
  const parsedMultiplier = Number(creditMultiplier);
  const multiplierValid = !showCreditMultiplier || (Number.isFinite(parsedMultiplier) && parsedMultiplier >= 0);

  React.useEffect(() => {
    if (open) {
      setSelectedScopes(initialScopes);
      return;
    }
    setDsn("");
    setDataDir("");
    setCreditMultiplier("1");
    setRecentDays("");
    setSyncRemoteModels(true);
    setSyncMCPTools(true);
    setSelectedScopes(initialScopes);
  }, [initialScopes, open]);

  function resetPreviewIfNeeded() {
    if (result) {
      onPreviewReset();
    }
  }

  function toggleScope(scope: OpenWebUIImportScope, checked: boolean) {
    setSelectedScopes((prev) => {
      const next = new Set(prev);
      if (checked) {
        next.add(scope);
      } else {
        next.delete(scope);
      }
      return availableScopes.filter((item) => next.has(item));
    });
    resetPreviewIfNeeded();
  }

  async function handleSubmit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (
      pending ||
      !dsn.trim() ||
      activeScopes.length === 0 ||
      !multiplierValid ||
      (showRecentDays && !parsedRecentDays.valid)
    ) {
      return;
    }
    await onSubmit({
      dsn: dsn.trim(),
      ...(showDataDir && dataDir.trim() ? { dataDir: dataDir.trim() } : {}),
      scopes: activeScopes,
      ...(showCreditMultiplier ? { creditMultiplier: parsedMultiplier } : {}),
      ...(showRecentDays && parsedRecentDays.value !== undefined ? { recentDays: parsedRecentDays.value } : {}),
      ...(showSyncRemoteModels ? { syncRemoteModels } : {}),
      ...(showSyncMCPTools ? { syncMCPTools } : {}),
      dryRun: !previewReady,
    });
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[calc(100vw-2rem)] gap-0 overflow-hidden p-0 sm:max-w-[640px]">
        <DialogHeightTransition contentClassName="max-h-[min(88vh,820px)]">
          <DialogHeader className="shrink-0 px-4 py-4">
            <DialogTitle>{title ?? t("title")}</DialogTitle>
            <DialogDescription>{description ?? t("description")}</DialogDescription>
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
                <Label htmlFor="openwebui-full-dsn" className="text-xs font-normal text-muted-foreground">
                  {t("dsnLabel")}
                </Label>
                <Input
                  id="openwebui-full-dsn"
                  value={dsn}
                  onChange={(event) => {
                    setDsn(event.target.value);
                    resetPreviewIfNeeded();
                  }}
                  placeholder={t("dsnPlaceholder")}
                  disabled={pending}
                  autoComplete="off"
                />
              </div>

              {!isLocked ? (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <Label className="text-xs font-normal text-muted-foreground">{t("scopesLabel")}</Label>
                    <div className="flex items-center gap-1">
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-6 px-2 text-xs font-normal"
                        disabled={pending}
                        onClick={() => {
                          setSelectedScopes([...availableScopes]);
                          resetPreviewIfNeeded();
                        }}
                      >
                        {t("selectAll")}
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-6 px-2 text-xs font-normal"
                        disabled={pending}
                        onClick={() => {
                          setSelectedScopes([]);
                          resetPreviewIfNeeded();
                        }}
                      >
                        {t("clearAll")}
                      </Button>
                    </div>
                  </div>
                  <div className="grid grid-cols-2 gap-2 rounded-md border border-border/60 p-2.5 sm:grid-cols-3">
                    {availableScopes.map((scope) => {
                      const checked = scopeSet.has(scope);
                      const id = `openwebui-scope-${scope}`;
                      return (
                        <label
                          key={scope}
                          htmlFor={id}
                          className="flex cursor-pointer items-center gap-2 text-xs text-foreground"
                        >
                          <Checkbox
                            id={id}
                            checked={checked}
                            disabled={pending}
                            onCheckedChange={(value) => toggleScope(scope, value === true)}
                          />
                          <span className="truncate">{t(`scopes.${scope}`)}</span>
                        </label>
                      );
                    })}
                  </div>
                </div>
              ) : null}

              {showDataDir ? (
                <div className="space-y-1">
                  <Label htmlFor="openwebui-full-datadir" className="text-xs font-normal text-muted-foreground">
                    {t("dataDirLabel")}
                  </Label>
                  <Input
                    id="openwebui-full-datadir"
                    value={dataDir}
                    onChange={(event) => {
                      setDataDir(event.target.value);
                      resetPreviewIfNeeded();
                    }}
                    placeholder={t("dataDirPlaceholder")}
                    disabled={pending}
                    autoComplete="off"
                  />
                  <p className="text-xs text-muted-foreground">{t("dataDirHint")}</p>
                </div>
              ) : null}

              {showCreditMultiplier ? (
                <div className="space-y-1">
                  <Label htmlFor="openwebui-full-multiplier" className="text-xs font-normal text-muted-foreground">
                    {t("creditMultiplierLabel")}
                  </Label>
                  <Input
                    id="openwebui-full-multiplier"
                    type="number"
                    min="0"
                    step="0.000001"
                    value={creditMultiplier}
                    onChange={(event) => {
                      setCreditMultiplier(event.target.value);
                      resetPreviewIfNeeded();
                    }}
                    placeholder="1"
                    disabled={pending}
                  />
                </div>
              ) : null}

              {showRecentDays ? (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <Label htmlFor="openwebui-full-recent-days" className="text-xs font-normal text-muted-foreground">
                      {t("recentDaysLabel")}
                    </Label>
                    <div className="flex flex-wrap items-center gap-1">
                      {RECENT_DAY_PRESETS.map((preset) => (
                        <Button
                          key={preset || "all"}
                          type="button"
                          variant={recentDays.trim() === preset ? "secondary" : "outline"}
                          size="sm"
                          className="h-6 px-2 text-xs font-normal"
                          disabled={pending}
                          onClick={() => {
                            setRecentDays(preset);
                            resetPreviewIfNeeded();
                          }}
                        >
                          {preset === "" ? t("presets.all") : t("presets.days", { days: Number(preset) })}
                        </Button>
                      ))}
                    </div>
                  </div>
                  <Input
                    id="openwebui-full-recent-days"
                    type="number"
                    min="1"
                    max={MAX_RECENT_DAYS}
                    step="1"
                    value={recentDays}
                    onChange={(event) => {
                      setRecentDays(event.target.value);
                      resetPreviewIfNeeded();
                    }}
                    placeholder={t("recentDaysPlaceholder")}
                    disabled={pending}
                  />
                  {!parsedRecentDays.valid ? (
                    <p className="text-xs text-destructive">{t("recentDaysInvalid")}</p>
                  ) : null}
                </div>
              ) : null}

              {showSyncRemoteModels ? (
                <div className="flex items-start justify-between gap-3 rounded-md border border-border/60 px-3 py-2.5">
                  <div className="min-w-0 space-y-0.5">
                    <Label htmlFor="openwebui-full-sync-models" className="text-xs font-medium text-foreground">
                      {t("syncRemoteModelsLabel")}
                    </Label>
                    <p className="text-xs text-muted-foreground">{t("syncRemoteModelsHint")}</p>
                  </div>
                  <Switch
                    id="openwebui-full-sync-models"
                    checked={syncRemoteModels}
                    onCheckedChange={(checked) => {
                      setSyncRemoteModels(checked);
                      resetPreviewIfNeeded();
                    }}
                    disabled={pending}
                  />
                </div>
              ) : null}

              {showSyncMCPTools ? (
                <div className="flex items-start justify-between gap-3 rounded-md border border-border/60 px-3 py-2.5">
                  <div className="min-w-0 space-y-0.5">
                    <Label htmlFor="openwebui-full-sync-mcp" className="text-xs font-medium text-foreground">
                      {t("syncMCPToolsLabel")}
                    </Label>
                    <p className="text-xs text-muted-foreground">{t("syncMCPToolsHint")}</p>
                  </div>
                  <Switch
                    id="openwebui-full-sync-mcp"
                    checked={syncMCPTools}
                    onCheckedChange={(checked) => {
                      setSyncMCPTools(checked);
                      resetPreviewIfNeeded();
                    }}
                    disabled={pending}
                  />
                </div>
              ) : null}

              {result ? (
                <div className="space-y-2.5 rounded-md bg-muted/45 p-3 text-xs text-muted-foreground">
                  {result.users ? (
                    <div className="space-y-1">
                      <div className="font-medium text-foreground">{t("scopes.users")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.imported", { count: result.users.imported })}</span>
                        <span>{t("summary.passwordsPreserved", { count: result.users.passwordsPreserved })}</span>
                        <span>{t("summary.groupsCreated", { count: result.users.groupsCreated })}</span>
                        <span>{t("summary.userSettings", { count: result.users.userSettingsImported })}</span>
                        <span>{t("summary.personalProviders", { count: result.users.personalProvidersCreated })}</span>
                        <span>{t("summary.skipped", { count: result.users.skippedExistingEmail + result.users.skippedDuplicateSourceEmail })}</span>
                      </div>
                    </div>
                  ) : null}

                  {result.llm ? (
                    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
                      <div className="font-medium text-foreground">{t("scopes.llm")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.upstreamsCreated", { count: result.llm.upstreamsCreated })}</span>
                        <span>{t("summary.modelsCreated", { count: result.llm.modelsCreated })}</span>
                        <span>{t("summary.routesCreated", { count: result.llm.routesCreated })}</span>
                        <span>{t("summary.modelIcons", { count: result.llm.modelIconsUploaded })}</span>
                        <span>{t("summary.displayGroups", { count: result.llm.displayGroupsCreated })}</span>
                        <span>{t("summary.matched", { count: result.llm.upstreamsMatched + result.llm.modelsMatched })}</span>
                      </div>
                      {result.llm.upstreamsMissingAPIKey > 0 ? (
                        <div className="mt-1 flex items-start gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 text-amber-700 dark:text-amber-300">
                          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                          <span>{t("summary.missingAPIKeyWarning", { count: result.llm.upstreamsMissingAPIKey })}</span>
                        </div>
                      ) : null}
                    </div>
                  ) : null}

                  {result.prompts ? (
                    <EntitySummaryRow heading={t("scopes.prompts")} item={result.prompts} t={t} />
                  ) : null}
                  {result.skills ? (
                    <EntitySummaryRow heading={t("scopes.skills")} item={result.skills} t={t} />
                  ) : null}
                  {result.memories ? (
                    <EntitySummaryRow heading={t("scopes.memories")} item={result.memories} t={t} />
                  ) : null}

                  {result.knowledgeBases ? (
                    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
                      <div className="font-medium text-foreground">{t("scopes.knowledge_bases")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.kbCreated", { count: result.knowledgeBases.knowledgeCreated })}</span>
                        <span>{t("summary.kbMatched", { count: result.knowledgeBases.knowledgeMatched })}</span>
                        <span>{t("summary.filesImported", { count: result.knowledgeBases.filesImported })}</span>
                        <span>{t("summary.filesReused", { count: result.knowledgeBases.filesReused })}</span>
                        {result.knowledgeBases.filesSkipped > 0 ? (
                          <span>{t("summary.filesSkipped", { count: result.knowledgeBases.filesSkipped })}</span>
                        ) : null}
                        {result.knowledgeBases.unmatchedUser > 0 ? (
                          <span>{t("summary.unmatchedUser", { count: result.knowledgeBases.unmatchedUser })}</span>
                        ) : null}
                      </div>
                    </div>
                  ) : null}

                  {result.mcpServers ? (
                    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
                      <div className="font-medium text-foreground">{t("scopes.mcp")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.scanned", { count: result.mcpServers.scanned })}</span>
                        <span>{t("summary.created", { count: result.mcpServers.created })}</span>
                        <span>{t("summary.matched", { count: result.mcpServers.matched })}</span>
                        <span>{t("summary.skipped", { count: result.mcpServers.skipped })}</span>
                        {result.mcpServers.toolsSynced > 0 || result.mcpServers.toolSyncFailed > 0 ? (
                          <>
                            <span>{t("summary.toolsSynced", { count: result.mcpServers.toolsSynced })}</span>
                            <span>{t("summary.toolSyncFailed", { count: result.mcpServers.toolSyncFailed })}</span>
                          </>
                        ) : null}
                      </div>
                    </div>
                  ) : null}

                  {result.announcements ? (
                    <EntitySummaryRow heading={t("scopes.announcements")} item={result.announcements} t={t} />
                  ) : null}

                  {result.systemSettings ? (
                    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
                      <div className="font-medium text-foreground">{t("scopes.settings")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.scanned", { count: result.systemSettings.scanned })}</span>
                        <span>{t("summary.settingsUpdated", { count: result.systemSettings.updated })}</span>
                        <span>{t("summary.skipped", { count: result.systemSettings.skipped })}</span>
                      </div>
                    </div>
                  ) : null}

                  {result.redemptionCodes ? (
                    <EntitySummaryRow heading={t("scopes.redemption_codes")} item={result.redemptionCodes} t={t} />
                  ) : null}

                  {result.conversations ? (
                    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
                      <div className="font-medium text-foreground">{t("scopes.conversations")}</div>
                      <div className="grid grid-cols-2 gap-1.5">
                        <span>{t("summary.imported", { count: result.conversations.imported })}</span>
                        <span>{t("summary.messages", { count: result.conversations.importedMessages })}</span>
                        <span>{t("summary.projectsCreated", { count: result.conversations.projectsCreated })}</span>
                        <span>{t("summary.sharesCreated", { count: result.conversations.sharesCreated })}</span>
                        <span>{t("summary.feedbacks", { count: result.conversations.feedbacksImported })}</span>
                        <span>{t("summary.attachments", { count: result.conversations.attachmentsImported })}</span>
                      </div>
                    </div>
                  ) : null}
                </div>
              ) : null}
            </div>

            <DialogFooter className="shrink-0 px-4 py-3">
              <Button type="button" variant="ghost" disabled={pending} onClick={() => onOpenChange(false)}>
                {t("cancel")}
              </Button>
              <Button
                type="submit"
                disabled={
                  pending ||
                  !dsn.trim() ||
                  activeScopes.length === 0 ||
                  !multiplierValid ||
                  (showRecentDays && !parsedRecentDays.valid)
                }
              >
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

function EntitySummaryRow({
  heading,
  item,
  t,
}: {
  heading: string;
  item: { scanned: number; created: number; matched: number; skipped: number; unmatchedUser: number };
  t: (key: string, values?: Record<string, number>) => string;
}) {
  return (
    <div className="space-y-1 border-t border-border/60 pt-2 first:border-t-0 first:pt-0">
      <div className="font-medium text-foreground">{heading}</div>
      <div className="grid grid-cols-2 gap-1.5">
        <span>{t("summary.scanned", { count: item.scanned })}</span>
        <span>{t("summary.created", { count: item.created })}</span>
        <span>{t("summary.matched", { count: item.matched })}</span>
        <span>{t("summary.skipped", { count: item.skipped })}</span>
        {item.unmatchedUser > 0 ? (
          <span>{t("summary.unmatchedUser", { count: item.unmatchedUser })}</span>
        ) : null}
      </div>
    </div>
  );
}
