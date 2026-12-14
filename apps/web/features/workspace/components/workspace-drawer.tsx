"use client";

import { Bot, Eye, FolderTree, Terminal, X } from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { WorkspaceAgentTab } from "@/features/workspace/components/sections/workspace-agent-tab";
import { WorkspaceFilesTab } from "@/features/workspace/components/sections/workspace-files-tab";
import { WorkspacePreviewTab } from "@/features/workspace/components/sections/workspace-preview-tab";
import { WorkspaceTerminalTab } from "@/features/workspace/components/sections/workspace-terminal-tab";
import { useWorkspaceAgent } from "@/features/workspace/hooks/use-workspace-agent";
import { useWorkspaceFiles } from "@/features/workspace/hooks/use-workspace-files";
import { useWorkspacePreview } from "@/features/workspace/hooks/use-workspace-preview";
import { isTerminalAgentRunStatus } from "@/features/workspace/model/workspace-utils";
import {
  isWorkspaceTab,
  type WorkspaceModelOption,
  type WorkspaceTab,
} from "@/features/workspace/types/workspace";
import { cn } from "@/lib/utils";
import { useFeature } from "@/shared/capabilities";

export type WorkspaceDrawerBadgeState = {
  running: boolean;
  pendingApprovals: number;
};

export type WorkspaceDrawerProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  isInlineViewport: boolean;
  conversationPublicID: string | null;
  selectedModelName: string;
  modelOptions: WorkspaceModelOption[];
  selectedToolIDs: number[];
  onBadgeStateChange?: (state: WorkspaceDrawerBadgeState) => void;
};

export function WorkspaceDrawer({
  open,
  onOpenChange,
  isInlineViewport,
  conversationPublicID,
  selectedModelName,
  modelOptions,
  selectedToolIDs,
  onBadgeStateChange,
}: WorkspaceDrawerProps) {
  const agentWorkspaceEnabled = useFeature("agentWorkspace");
  const t = useTranslations("workspace");
  const [activeTab, setActiveTab] = React.useState<WorkspaceTab>("files");
  const [selectedPath, setSelectedPath] = React.useState<string | null>(null);

  const files = useWorkspaceFiles({
    enabled: agentWorkspaceEnabled,
    open,
  });

  const refreshFilesSilently = React.useCallback(() => {
    void files.refresh(true);
  }, [files.refresh]);

  const preview = useWorkspacePreview({
    path: selectedPath,
    enabled: agentWorkspaceEnabled && open,
    onSaved: refreshFilesSilently,
  });

  const handleArtifactChanged = React.useCallback(
    (changedPath: string) => {
      void files.refresh(true);
      if (selectedPath && changedPath === selectedPath) {
        preview.reload();
      }
    },
    [files.refresh, preview.reload, selectedPath],
  );

  const agent = useWorkspaceAgent({
    conversationPublicID,
    enabled: agentWorkspaceEnabled,
    onArtifactChanged: handleArtifactChanged,
  });

  const isAgentRunning = Boolean(
    agent.streaming || (agent.activeRun && !isTerminalAgentRunStatus(agent.activeRun.status)),
  );
  const pendingApprovalCount = agent.pendingApprovals.length;

  React.useEffect(() => {
    onBadgeStateChange?.({
      running: isAgentRunning,
      pendingApprovals: pendingApprovalCount,
    });
  }, [isAgentRunning, onBadgeStateChange, pendingApprovalCount]);

  // Surface HITL approval requests cleanly when new approvals arrive while the drawer is open.
  const prevApprovalCountRef = React.useRef(0);
  React.useEffect(() => {
    if (pendingApprovalCount > prevApprovalCountRef.current && open) {
      setActiveTab("agent");
    }
    prevApprovalCountRef.current = pendingApprovalCount;
  }, [open, pendingApprovalCount]);

  const openFileInPreview = React.useCallback((path: string) => {
    setSelectedPath(path);
    setActiveTab("preview");
  }, []);

  const handleMoveEntry = React.useCallback(
    async (src: string, dst: string) => {
      const moved = await files.moveEntry(src, dst);
      if (moved && selectedPath === src) {
        setSelectedPath(moved);
      }
      return moved;
    },
    [files.moveEntry, selectedPath],
  );

  const handleDeleteEntry = React.useCallback(
    async (path: string, recursive: boolean) => {
      const ok = await files.deleteEntry(path, recursive);
      if (ok && selectedPath && (selectedPath === path || selectedPath.startsWith(`${path}/`))) {
        setSelectedPath(null);
      }
      return ok;
    },
    [files.deleteEntry, selectedPath],
  );

  if (!agentWorkspaceEnabled) {
    return null;
  }

  const panelContent = (
    <Tabs
      value={activeTab}
      onValueChange={(value) => {
        if (isWorkspaceTab(value)) {
          setActiveTab(value);
        }
      }}
      className="flex min-h-0 flex-1 flex-col gap-0 overflow-hidden"
    >
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border/70 px-3 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-sm font-semibold">{t("title")}</span>
          {pendingApprovalCount > 0 ? (
            <Badge variant="destructive" className="h-5 shrink-0 px-1.5 text-[10px]">
              {t("pendingApprovalsBadge", { count: pendingApprovalCount })}
            </Badge>
          ) : null}
        </div>
        {isInlineViewport ? (
          <Button
            type="button"
            size="icon-xs"
            variant="ghost"
            aria-label={t("toggleClose")}
            title={t("toggleClose")}
            onClick={() => onOpenChange(false)}
          >
            <X className="size-4" />
          </Button>
        ) : null}
      </div>

      <div className="shrink-0 border-b border-border/60 px-3 py-1.5">
        <TabsList className="grid h-8 w-full grid-cols-4">
          <TabsTrigger value="files" className="gap-1 px-1.5 text-xs">
            <FolderTree className="size-3.5 shrink-0" />
            <span className="truncate">{t("tabs.files")}</span>
          </TabsTrigger>
          <TabsTrigger value="preview" className="gap-1 px-1.5 text-xs">
            <Eye className="size-3.5 shrink-0" />
            <span className="truncate">{t("tabs.preview")}</span>
          </TabsTrigger>
          <TabsTrigger value="terminal" className="gap-1 px-1.5 text-xs">
            <Terminal className="size-3.5 shrink-0" />
            <span className="truncate">{t("tabs.terminal")}</span>
          </TabsTrigger>
          <TabsTrigger value="agent" className="relative gap-1 px-1.5 text-xs">
            <Bot className="size-3.5 shrink-0" />
            <span className="truncate">{t("tabs.agent")}</span>
            {pendingApprovalCount > 0 ? (
              <span className="inline-flex size-4 shrink-0 items-center justify-center rounded-full bg-destructive text-[10px] font-semibold text-destructive-foreground">
                {pendingApprovalCount}
              </span>
            ) : isAgentRunning ? (
              <span className="size-1.5 shrink-0 animate-pulse rounded-full bg-primary" />
            ) : null}
          </TabsTrigger>
        </TabsList>
      </div>

      <TabsContent value="files" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkspaceFilesTab
          tree={files.tree}
          quota={files.quota}
          selectedPath={selectedPath}
          loading={files.loading}
          mutating={files.mutating}
          uploading={files.uploading}
          searchQuery={files.searchQuery}
          searchGlob={files.searchGlob}
          searching={files.searching}
          searchResults={files.searchResults}
          searchTruncated={files.searchTruncated}
          onSearchQueryChange={files.setSearchQuery}
          onSearchGlobChange={files.setSearchGlob}
          onRunSearch={() => void files.runSearch()}
          onClearSearch={files.clearSearch}
          onRefresh={() => void files.refresh(false)}
          onOpenFile={openFileInPreview}
          onCreateFile={files.createFile}
          onCreateFolder={files.createFolder}
          onMoveEntry={handleMoveEntry}
          onDeleteEntry={handleDeleteEntry}
          onUploadFiles={files.uploadFiles}
          onDownloadFile={files.downloadFile}
        />
      </TabsContent>

      <TabsContent value="preview" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkspacePreviewTab
          path={selectedPath}
          loading={preview.loading}
          saving={preview.saving}
          errorMessage={preview.errorMessage}
          previewKind={preview.previewKind}
          mimeType={preview.mimeType}
          size={preview.size}
          truncated={preview.truncated}
          content={preview.content}
          draftContent={preview.draftContent}
          blobURL={preview.blobURL}
          editable={preview.editable}
          dirty={preview.dirty}
          onDraftChange={preview.setDraftContent}
          onSave={preview.saveFile}
          onDownload={preview.downloadCurrent}
          onReload={preview.reload}
        />
      </TabsContent>

      <TabsContent value="terminal" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkspaceTerminalTab
          activeRun={agent.activeRun}
          chunks={agent.terminalChunks}
          summaries={agent.shellSummaries}
          artifactChanges={agent.artifactChanges}
          streaming={agent.streaming}
          canceling={agent.canceling}
          releasing={agent.releasing}
          onCancelRun={agent.cancelActiveRun}
          onReleaseSandbox={agent.releaseSandbox}
          onOpenArtifact={openFileInPreview}
        />
      </TabsContent>

      <TabsContent value="agent" className="mt-0 flex min-h-0 flex-1 flex-col overflow-hidden">
        <WorkspaceAgentTab
          runs={agent.runs}
          loadingRuns={agent.loadingRuns}
          activeRun={agent.activeRun}
          events={agent.events}
          pendingApprovals={agent.pendingApprovals}
          streaming={agent.streaming}
          starting={agent.starting}
          canceling={agent.canceling}
          releasing={agent.releasing}
          decidingApprovalID={agent.decidingApprovalID}
          selectedModelName={selectedModelName}
          modelOptions={modelOptions}
          selectedToolIDs={selectedToolIDs}
          onStartRun={agent.startRun}
          onSelectRun={agent.selectRun}
          onRefreshRuns={agent.refreshRuns}
          onCancelRun={agent.cancelActiveRun}
          onReleaseSandbox={agent.releaseSandbox}
          onDecideApproval={agent.submitApprovalDecision}
          onOpenArtifact={openFileInPreview}
          onOpenTerminal={() => setActiveTab("terminal")}
        />
      </TabsContent>
    </Tabs>
  );

  if (!isInlineViewport) {
    return (
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent
          side="right"
          className="flex w-full max-w-full flex-col gap-0 p-0 sm:max-w-lg"
        >
          <SheetHeader className="sr-only">
            <SheetTitle>{t("title")}</SheetTitle>
            <SheetDescription>{t("files.title")}</SheetDescription>
          </SheetHeader>
          {panelContent}
        </SheetContent>
      </Sheet>
    );
  }

  if (!open) {
    return null;
  }

  return (
    <aside
      aria-label={t("title")}
      className={cn(
        "flex h-full min-h-0 w-[400px] shrink-0 flex-col border-l border-border/70 bg-background lg:w-[440px] xl:w-[480px]",
      )}
    >
      {panelContent}
    </aside>
  );
}
