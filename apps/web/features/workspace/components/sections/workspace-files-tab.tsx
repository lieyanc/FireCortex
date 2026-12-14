"use client";

import {
  ChevronDown,
  ChevronRight,
  Download,
  FileCode2,
  FileImage,
  FilePlus,
  FileSpreadsheet,
  FileText,
  Folder,
  FolderOpen,
  FolderPlus,
  HardDrive,
  Loader2,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Search,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import {
  detectWorkspacePreviewKind,
  formatWorkspaceBytes,
  formatWorkspacePercent,
  joinWorkspacePath,
} from "@/features/workspace/model/workspace-utils";
import type { WorkspaceTreeNode } from "@/features/workspace/types/workspace";
import { cn } from "@/lib/utils";
import type { WorkspaceQuotaDTO, WorkspaceSearchMatchDTO } from "@/shared/api/workspace-types";

type WorkspaceFilesTabProps = {
  tree: WorkspaceTreeNode[];
  quota: WorkspaceQuotaDTO | null;
  selectedPath: string | null;
  loading: boolean;
  mutating: boolean;
  uploading: boolean;
  searchQuery: string;
  searchGlob: string;
  searching: boolean;
  searchResults: WorkspaceSearchMatchDTO[] | null;
  searchTruncated: boolean;
  onSearchQueryChange: (value: string) => void;
  onSearchGlobChange: (value: string) => void;
  onRunSearch: () => void;
  onClearSearch: () => void;
  onRefresh: () => void;
  onOpenFile: (path: string) => void;
  onCreateFile: (path: string) => Promise<string | null>;
  onCreateFolder: (path: string) => Promise<boolean>;
  onMoveEntry: (src: string, dst: string) => Promise<string | null>;
  onDeleteEntry: (path: string, recursive: boolean) => Promise<boolean>;
  onUploadFiles: (files: File[], targetDir?: string) => Promise<string[]>;
  onDownloadFile: (path: string) => Promise<void>;
};

function FileNodeIcon({ path, mimeType }: { path: string; mimeType: string }) {
  const kind = detectWorkspacePreviewKind(path, mimeType, false);
  switch (kind) {
    case "image":
      return <FileImage className="size-3.5 shrink-0 text-sky-500" />;
    case "table":
      return <FileSpreadsheet className="size-3.5 shrink-0 text-emerald-500" />;
    case "markdown":
    case "pdf":
      return <FileText className="size-3.5 shrink-0 text-amber-500" />;
    default:
      return <FileCode2 className="size-3.5 shrink-0 text-muted-foreground" />;
  }
}

function quotaBarClass(percent: number): string {
  if (percent >= 90) {
    return "bg-destructive";
  }
  if (percent >= 75) {
    return "bg-amber-500";
  }
  return "bg-primary";
}

export function WorkspaceFilesTab({
  tree,
  quota,
  selectedPath,
  loading,
  mutating,
  uploading,
  searchQuery,
  searchGlob,
  searching,
  searchResults,
  searchTruncated,
  onSearchQueryChange,
  onSearchGlobChange,
  onRunSearch,
  onClearSearch,
  onRefresh,
  onOpenFile,
  onCreateFile,
  onCreateFolder,
  onMoveEntry,
  onDeleteEntry,
  onUploadFiles,
  onDownloadFile,
}: WorkspaceFilesTabProps) {
  const t = useTranslations("workspace.files");
  const tActions = useTranslations("common.actions");
  const fileInputRef = React.useRef<HTMLInputElement | null>(null);

  const [expandedDirs, setExpandedDirs] = React.useState<Set<string>>(() => new Set());
  const [dragActive, setDragActive] = React.useState(false);

  const [createMode, setCreateMode] = React.useState<"file" | "folder" | null>(null);
  const [createPath, setCreatePath] = React.useState("");
  const [moveTarget, setMoveTarget] = React.useState<WorkspaceTreeNode | null>(null);
  const [moveDst, setMoveDst] = React.useState("");
  const [deleteTarget, setDeleteTarget] = React.useState<WorkspaceTreeNode | null>(null);

  const toggleDir = React.useCallback((dirPath: string) => {
    setExpandedDirs((prev) => {
      const next = new Set(prev);
      if (next.has(dirPath)) {
        next.delete(dirPath);
      } else {
        next.add(dirPath);
      }
      return next;
    });
  }, []);

  const openCreateDialog = React.useCallback((mode: "file" | "folder", baseDir = "") => {
    setCreateMode(mode);
    setCreatePath(baseDir ? `${baseDir}/` : "");
  }, []);

  const submitCreate = React.useCallback(async () => {
    const trimmed = createPath.trim();
    if (!trimmed || !createMode) {
      return;
    }
    if (createMode === "file") {
      const created = await onCreateFile(trimmed);
      if (created) {
        setCreateMode(null);
        setCreatePath("");
        onOpenFile(created);
      }
    } else {
      const ok = await onCreateFolder(trimmed);
      if (ok) {
        setExpandedDirs((prev) => new Set(prev).add(trimmed.replace(/^\/+|\/+$/g, "")));
        setCreateMode(null);
        setCreatePath("");
      }
    }
  }, [createMode, createPath, onCreateFile, onCreateFolder, onOpenFile]);

  const submitMove = React.useCallback(async () => {
    if (!moveTarget || !moveDst.trim()) {
      return;
    }
    const moved = await onMoveEntry(moveTarget.path, moveDst.trim());
    if (moved) {
      setMoveTarget(null);
      setMoveDst("");
    }
  }, [moveDst, moveTarget, onMoveEntry]);

  const submitDelete = React.useCallback(async () => {
    if (!deleteTarget) {
      return;
    }
    const ok = await onDeleteEntry(deleteTarget.path, deleteTarget.isDir);
    if (ok) {
      setDeleteTarget(null);
    }
  }, [deleteTarget, onDeleteEntry]);

  const handleFileInputChange = React.useCallback(
    (event: React.ChangeEvent<HTMLInputElement>) => {
      const list = event.target.files ? Array.from(event.target.files) : [];
      event.target.value = "";
      if (list.length > 0) {
        void onUploadFiles(list);
      }
    },
    [onUploadFiles],
  );

  const handleDrop = React.useCallback(
    (event: React.DragEvent<HTMLDivElement>) => {
      event.preventDefault();
      event.stopPropagation();
      setDragActive(false);
      const dropped = Array.from(event.dataTransfer.files ?? []);
      if (dropped.length > 0) {
        void onUploadFiles(dropped);
      }
    },
    [onUploadFiles],
  );

  const renderTreeNodes = (nodes: WorkspaceTreeNode[], depth = 0): React.ReactNode =>
    nodes.map((node) => {
      const isExpanded = expandedDirs.has(node.path);
      const isSelected = !node.isDir && selectedPath === node.path;

      return (
        <div key={node.path}>
          <div
            className={cn(
              "group flex items-center gap-1 rounded-md px-1.5 py-1 text-xs transition-colors",
              isSelected
                ? "bg-accent text-accent-foreground font-medium"
                : "text-foreground/90 hover:bg-muted/60",
            )}
            style={{ paddingLeft: `${depth * 14 + 6}px` }}
          >
            <button
              type="button"
              className="flex min-w-0 flex-1 items-center gap-1.5 text-left outline-none"
              aria-label={t("openFile", { name: node.name })}
              onClick={() => {
                if (node.isDir) {
                  toggleDir(node.path);
                } else {
                  onOpenFile(node.path);
                }
              }}
            >
              {node.isDir ? (
                <>
                  {isExpanded ? (
                    <ChevronDown className="size-3 shrink-0 text-muted-foreground" />
                  ) : (
                    <ChevronRight className="size-3 shrink-0 text-muted-foreground" />
                  )}
                  {isExpanded ? (
                    <FolderOpen className="size-3.5 shrink-0 text-amber-500" />
                  ) : (
                    <Folder className="size-3.5 shrink-0 text-amber-500" />
                  )}
                </>
              ) : (
                <>
                  <span className="w-3 shrink-0" />
                  <FileNodeIcon path={node.path} mimeType={node.mimeType} />
                </>
              )}
              <span className="min-w-0 flex-1 truncate">{node.name}</span>
              {!node.isDir ? (
                <span className="shrink-0 font-mono text-[10px] text-muted-foreground tabular-nums">
                  {formatWorkspaceBytes(node.size)}
                </span>
              ) : null}
            </button>

            <DropdownMenu modal={false}>
              <DropdownMenuTrigger asChild>
                <Button
                  type="button"
                  size="icon-xs"
                  variant="ghost"
                  className="size-5 shrink-0 opacity-70 hover:opacity-100 md:opacity-0 md:group-hover:opacity-100 md:focus-visible:opacity-100"
                  aria-label={t("folderAction", { name: node.name })}
                >
                  <MoreHorizontal className="size-3" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-40">
                {node.isDir ? (
                  <>
                    <DropdownMenuItem onSelect={() => openCreateDialog("file", node.path)}>
                      <FilePlus className="size-3.5" />
                      {t("newFile")}
                    </DropdownMenuItem>
                    <DropdownMenuItem onSelect={() => openCreateDialog("folder", node.path)}>
                      <FolderPlus className="size-3.5" />
                      {t("newFolder")}
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                  </>
                ) : (
                  <DropdownMenuItem onSelect={() => void onDownloadFile(node.path)}>
                    <Download className="size-3.5" />
                    {t("download")}
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem
                  onSelect={() => {
                    setMoveTarget(node);
                    setMoveDst(node.path);
                  }}
                >
                  <Pencil className="size-3.5" />
                  {t("rename")}
                </DropdownMenuItem>
                <DropdownMenuItem
                  variant="destructive"
                  onSelect={() => setDeleteTarget(node)}
                >
                  <Trash2 className="size-3.5" />
                  {t("delete")}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>

          {node.isDir && isExpanded && node.children.length > 0 ? (
            <div>{renderTreeNodes(node.children, depth + 1)}</div>
          ) : null}
        </div>
      );
    });

  const bytePercent = quota ? formatWorkspacePercent(quota.usedBytes, quota.maxBytes) : 0;
  const inodePercent = quota ? formatWorkspacePercent(quota.usedInodes, quota.maxInodes) : 0;

  return (
    <div
      className="relative flex min-h-0 flex-1 flex-col overflow-hidden"
      onDragOver={(event) => {
        event.preventDefault();
        event.stopPropagation();
        if (!dragActive) {
          setDragActive(true);
        }
      }}
      onDragLeave={(event) => {
        event.preventDefault();
        event.stopPropagation();
        if (!event.currentTarget.contains(event.relatedTarget instanceof Node ? event.relatedTarget : null)) {
          setDragActive(false);
        }
      }}
      onDrop={handleDrop}
    >
      <input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={handleFileInputChange}
      />

      {dragActive ? (
        <div className="pointer-events-none absolute inset-2 z-20 flex flex-col items-center justify-center gap-2 rounded-lg border-2 border-dashed border-primary bg-background/90 text-xs font-medium text-primary backdrop-blur-xs">
          <Upload className="size-5" />
          <span>{t("dropHint")}</span>
        </div>
      ) : null}

      <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b border-border/60 px-3 py-2">
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="h-7 gap-1 px-2 text-xs"
          onClick={() => openCreateDialog("file")}
          disabled={mutating}
        >
          <FilePlus className="size-3.5" />
          {t("newFile")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="h-7 gap-1 px-2 text-xs"
          onClick={() => openCreateDialog("folder")}
          disabled={mutating}
        >
          <FolderPlus className="size-3.5" />
          {t("newFolder")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="h-7 gap-1 px-2 text-xs"
          onClick={() => fileInputRef.current?.click()}
          disabled={uploading}
        >
          {uploading ? <Loader2 className="size-3.5 animate-spin" /> : <Upload className="size-3.5" />}
          {t("upload")}
        </Button>
        <Button
          type="button"
          size="icon-xs"
          variant="ghost"
          className="ml-auto"
          aria-label={t("refresh")}
          title={t("refresh")}
          disabled={loading}
          onClick={onRefresh}
        >
          <RefreshCw className={cn("size-3.5", loading && "animate-spin")} />
        </Button>
      </div>

      <form
        className="flex shrink-0 flex-col gap-1.5 border-b border-border/60 px-3 py-2"
        onSubmit={(event) => {
          event.preventDefault();
          onRunSearch();
        }}
      >
        <div className="flex items-center gap-1.5">
          <div className="relative min-w-0 flex-1">
            <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={searchQuery}
              onChange={(event) => onSearchQueryChange(event.target.value)}
              placeholder={t("searchPlaceholder")}
              className="h-7 pl-7 pr-7 text-xs"
            />
            {searchQuery || searchResults !== null ? (
              <button
                type="button"
                className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
                aria-label={t("clearSearch")}
                onClick={onClearSearch}
              >
                <X className="size-3" />
              </button>
            ) : null}
          </div>
          <Input
            value={searchGlob}
            onChange={(event) => onSearchGlobChange(event.target.value)}
            placeholder={t("globPlaceholder")}
            className="h-7 w-28 shrink-0 font-mono text-xs"
          />
          <Button type="submit" size="sm" variant="secondary" className="h-7 px-2.5 text-xs" disabled={searching || !searchQuery.trim()}>
            {searching ? <Loader2 className="size-3 animate-spin" /> : t("searchAction")}
          </Button>
        </div>
      </form>

      <div className="min-h-0 flex-1 overflow-y-auto px-2 py-2">
        {searchResults !== null ? (
          <div className="space-y-1.5 px-1">
            <div className="flex items-center justify-between text-[11px] text-muted-foreground">
              <span>{t("searchResultsTitle", { count: searchResults.length })}</span>
              <button
                type="button"
                className="underline hover:text-foreground"
                onClick={onClearSearch}
              >
                {t("clearSearch")}
              </button>
            </div>
            {searchTruncated ? (
              <p className="text-[11px] text-amber-600 dark:text-amber-400">{t("searchTruncated")}</p>
            ) : null}
            {searchResults.length === 0 ? (
              <p className="py-6 text-center text-xs text-muted-foreground">{t("searchEmpty")}</p>
            ) : (
              <div className="space-y-1">
                {searchResults.map((match, idx) => (
                  <button
                    key={`${match.path}:${match.line}:${idx}`}
                    type="button"
                    className="block w-full rounded-md border border-border/60 bg-card px-2.5 py-1.5 text-left transition-colors hover:bg-muted/60"
                    onClick={() => onOpenFile(match.path)}
                  >
                    <div className="flex items-center justify-between gap-2 text-xs font-medium">
                      <span className="truncate font-mono">{match.path}</span>
                      <span className="shrink-0 font-mono text-[10px] text-muted-foreground">
                        L{match.line}
                      </span>
                    </div>
                    <p className="mt-0.5 line-clamp-2 font-mono text-[11px] text-muted-foreground">
                      {match.snippet}
                    </p>
                  </button>
                ))}
              </div>
            )}
          </div>
        ) : loading && tree.length === 0 ? (
          <div className="flex items-center justify-center py-12">
            <Loader2 className="size-5 animate-spin text-muted-foreground" />
          </div>
        ) : tree.length === 0 ? (
          <div className="flex flex-col items-center justify-center gap-2 px-4 py-12 text-center text-xs text-muted-foreground">
            <Folder className="size-7 opacity-40" />
            <p>{t("emptyTree")}</p>
          </div>
        ) : (
          <div className="space-y-0.5">{renderTreeNodes(tree)}</div>
        )}
      </div>

      {quota ? (
        <div className="shrink-0 space-y-2 border-t border-border/60 bg-muted/20 px-3 py-2.5">
          <div className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
            <HardDrive className="size-3.5" />
            <span>{t("quotaTitle")}</span>
          </div>
          <div className="space-y-1">
            <div className="flex items-center justify-between text-[11px]">
              <span className="text-muted-foreground">{t("quotaStorage")}</span>
              <span className="font-mono text-[10px] tabular-nums">
                {formatWorkspaceBytes(quota.usedBytes)} / {formatWorkspaceBytes(quota.maxBytes)} ({bytePercent}%)
              </span>
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className={cn("h-full rounded-full transition-all", quotaBarClass(bytePercent))}
                style={{ width: `${bytePercent}%` }}
              />
            </div>
          </div>
          <div className="space-y-1">
            <div className="flex items-center justify-between text-[11px]">
              <span className="text-muted-foreground">{t("quotaInodes")}</span>
              <span className="font-mono text-[10px] tabular-nums">
                {quota.usedInodes.toLocaleString()} / {quota.maxInodes.toLocaleString()} ({inodePercent}%)
              </span>
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className={cn("h-full rounded-full transition-all", quotaBarClass(inodePercent))}
                style={{ width: `${inodePercent}%` }}
              />
            </div>
          </div>
        </div>
      ) : null}

      <Dialog open={createMode !== null} onOpenChange={(open) => !open && setCreateMode(null)}>
        <DialogContent className="sm:max-w-[420px]">
          <form
            className="space-y-4"
            onSubmit={(event) => {
              event.preventDefault();
              void submitCreate();
            }}
          >
            <DialogHeader>
              <DialogTitle>
                {createMode === "folder" ? t("createFolderTitle") : t("createFileTitle")}
              </DialogTitle>
              <DialogDescription>
                {createMode === "folder" ? t("createFolderDescription") : t("createFileDescription")}
              </DialogDescription>
            </DialogHeader>
            <Input
              value={createPath}
              onChange={(event) => setCreatePath(event.target.value)}
              placeholder={createMode === "folder" ? t("folderPathPlaceholder") : t("pathPlaceholder")}
              className="font-mono text-xs"
              required
            />
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={() => setCreateMode(null)} disabled={mutating}>
                {tActions("cancel")}
              </Button>
              <Button type="submit" disabled={mutating || !createPath.trim()}>
                {tActions("create")}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <Dialog open={moveTarget !== null} onOpenChange={(open) => !open && setMoveTarget(null)}>
        <DialogContent className="sm:max-w-[420px]">
          <form
            className="space-y-4"
            onSubmit={(event) => {
              event.preventDefault();
              void submitMove();
            }}
          >
            <DialogHeader>
              <DialogTitle>{t("moveTitle")}</DialogTitle>
              <DialogDescription>
                {t("moveDescription", { src: moveTarget?.path ?? "" })}
              </DialogDescription>
            </DialogHeader>
            <Input
              value={moveDst}
              onChange={(event) => setMoveDst(event.target.value)}
              placeholder={t("movePlaceholder")}
              className="font-mono text-xs"
              required
            />
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={() => setMoveTarget(null)} disabled={mutating}>
                {tActions("cancel")}
              </Button>
              <Button type="submit" disabled={mutating || !moveDst.trim()}>
                {tActions("save")}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <AlertDialog open={deleteTarget !== null} onOpenChange={(open) => !open && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("deleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("deleteDescription", { path: deleteTarget?.path ?? "" })}
              {deleteTarget?.isDir ? ` ${t("deleteFolderWarning")}` : ""}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={mutating}>{tActions("cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={mutating}
              onClick={(event) => {
                event.preventDefault();
                void submitDelete();
              }}
            >
              {tActions("delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

export { joinWorkspacePath };
