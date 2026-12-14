"use client";

import {
  AlertTriangle,
  Code2,
  Download,
  Eye,
  FileCode2,
  FileWarning,
  Loader2,
  RefreshCw,
  Save,
  ShieldCheck,
} from "lucide-react";
import { useTranslations } from "next-intl";
import * as React from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import {
  formatWorkspaceBytes,
  getFileExtension,
  parseDelimitedTable,
} from "@/features/workspace/model/workspace-utils";
import type { WorkspacePreviewKind } from "@/features/workspace/types/workspace";
import { cn } from "@/lib/utils";
import { StreamdownRender } from "@/shared/components/markdown/streamdown-render";

type WorkspacePreviewTabProps = {
  path: string | null;
  loading: boolean;
  saving: boolean;
  errorMessage: string | null;
  previewKind: WorkspacePreviewKind;
  mimeType: string;
  size: number;
  truncated: boolean;
  content: string;
  draftContent: string;
  blobURL: string | null;
  editable: boolean;
  dirty: boolean;
  onDraftChange: (next: string) => void;
  onSave: () => Promise<void>;
  onDownload: () => Promise<void>;
  onReload: () => void;
};

const MAX_TABLE_ROWS = 500;

export function WorkspacePreviewTab({
  path,
  loading,
  saving,
  errorMessage,
  previewKind,
  mimeType,
  size,
  truncated,
  content,
  draftContent,
  blobURL,
  editable,
  dirty,
  onDraftChange,
  onSave,
  onDownload,
  onReload,
}: WorkspacePreviewTabProps) {
  const t = useTranslations("workspace.preview");
  const supportsRichPreview =
    previewKind === "markdown" || previewKind === "table" || previewKind === "html";
  const [editMode, setEditMode] = React.useState(false);

  React.useEffect(() => {
    setEditMode(previewKind === "code");
  }, [path, previewKind]);

  const parsedTable = React.useMemo(() => {
    if (previewKind !== "table" || !path) {
      return null;
    }
    const ext = getFileExtension(path);
    const delimiter = ext === "tsv" || mimeType.includes("tab-separated-values") ? "\t" : ",";
    return parseDelimitedTable(draftContent || content, delimiter, MAX_TABLE_ROWS);
  }, [content, draftContent, mimeType, path, previewKind]);

  const lineCount = React.useMemo(() => {
    const text = draftContent || content;
    if (!text) {
      return 0;
    }
    return text.split("\n").length;
  }, [content, draftContent]);

  if (!path) {
    return (
      <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-2 px-6 py-12 text-center">
        <FileCode2 className="size-8 text-muted-foreground/40" />
        <p className="text-sm font-medium">{t("emptyTitle")}</p>
        <p className="max-w-xs text-xs leading-5 text-muted-foreground">{t("emptyDescription")}</p>
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/60 px-3 py-2">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          <span className="truncate font-mono text-xs font-medium" title={path}>
            {path}
          </span>
          <Badge variant="outline" className="h-5 shrink-0 font-mono text-[10px]">
            {formatWorkspaceBytes(size)}
          </Badge>
          {dirty ? (
            <Badge variant="secondary" className="h-5 shrink-0 text-[10px]">
              {t("unsavedChanges")}
            </Badge>
          ) : null}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {supportsRichPreview && editable ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 gap-1 px-2 text-xs"
              onClick={() => setEditMode((current) => !current)}
            >
              {editMode ? <Eye className="size-3.5" /> : <Code2 className="size-3.5" />}
              {editMode ? t("modePreview") : t("modeEdit")}
            </Button>
          ) : null}

          {editable && (editMode || previewKind === "code") ? (
            <Button
              type="button"
              size="sm"
              className="h-7 gap-1 px-2.5 text-xs"
              disabled={!dirty || saving}
              onClick={() => void onSave()}
            >
              {saving ? <Loader2 className="size-3.5 animate-spin" /> : <Save className="size-3.5" />}
              {saving ? t("saving") : t("save")}
            </Button>
          ) : null}

          <Button
            type="button"
            size="icon-xs"
            variant="ghost"
            aria-label={t("download")}
            title={t("download")}
            onClick={() => void onDownload()}
          >
            <Download className="size-3.5" />
          </Button>
          <Button
            type="button"
            size="icon-xs"
            variant="ghost"
            aria-label={t("refresh")}
            title={t("refresh")}
            disabled={loading}
            onClick={onReload}
          >
            <RefreshCw className={cn("size-3.5", loading && "animate-spin")} />
          </Button>
        </div>
      </div>

      {truncated ? (
        <div className="shrink-0 px-3 pt-2">
          <Alert className="py-2">
            <AlertTriangle className="size-3.5" />
            <AlertDescription className="text-xs">{t("truncatedWarning")}</AlertDescription>
          </Alert>
        </div>
      ) : null}

      <div className="min-h-0 flex-1 overflow-auto p-3">
        {loading ? (
          <div className="flex items-center justify-center py-12">
            <Loader2 className="size-5 animate-spin text-muted-foreground" />
          </div>
        ) : errorMessage ? (
          <Alert variant="destructive">
            <AlertTriangle className="size-4" />
            <AlertDescription className="text-xs">{errorMessage}</AlertDescription>
          </Alert>
        ) : previewKind === "image" && blobURL ? (
          <div className="flex min-h-full items-center justify-center rounded-md border border-border/60 bg-muted/20 p-4">
            <img
              src={blobURL}
              alt={path}
              className="max-h-[70vh] max-w-full rounded object-contain"
            />
          </div>
        ) : previewKind === "pdf" && blobURL ? (
          <div className="flex h-full min-h-[420px] flex-col gap-2">
            <iframe
              src={blobURL}
              title={t("pdfFrameTitle", { path })}
              className="min-h-[420px] w-full flex-1 rounded-md border border-border/60 bg-background"
            />
            <p className="text-center text-[11px] text-muted-foreground">{t("pdfFallback")}</p>
          </div>
        ) : previewKind === "binary" ? (
          <div className="flex flex-col items-center justify-center gap-3 py-12 text-center">
            <FileWarning className="size-8 text-muted-foreground/50" />
            <div className="space-y-1">
              <p className="text-sm font-medium">{t("binaryTitle")}</p>
              <p className="text-xs text-muted-foreground">
                {t("binaryDescription", { mimeType: mimeType || "application/octet-stream" })}
              </p>
            </div>
            <Button type="button" size="sm" variant="outline" onClick={() => void onDownload()}>
              <Download className="size-3.5" />
              {t("download")}
            </Button>
          </div>
        ) : previewKind === "html" && !editMode ? (
          <div className="flex h-full min-h-[420px] flex-col gap-2">
            <div className="flex items-center gap-1.5 rounded-md border border-border/60 bg-muted/30 px-2.5 py-1.5 text-[11px] text-muted-foreground">
              <ShieldCheck className="size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />
              <span>{t("htmlSandboxedNotice")}</span>
            </div>
            {/* Strictly empty sandbox attribute disables scripts, forms, popups, and same-origin access. */}
            <iframe
              sandbox=""
              srcDoc={draftContent || content}
              title={t("htmlFrameTitle", { path })}
              className="min-h-[380px] w-full flex-1 rounded-md border border-border/60 bg-white"
            />
          </div>
        ) : previewKind === "markdown" && !editMode ? (
          <div className="prose-sm max-w-none">
            <StreamdownRender content={draftContent || content} />
          </div>
        ) : previewKind === "table" && !editMode && parsedTable ? (
          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-muted-foreground">
              <span>
                {t("tableSummary", {
                  rows: parsedTable.totalRows,
                  columns: parsedTable.headers.length,
                })}
              </span>
              {parsedTable.truncated ? (
                <span>{t("tableTruncated", { limit: MAX_TABLE_ROWS })}</span>
              ) : null}
            </div>
            <div className="overflow-auto rounded-md border border-border/60">
              <Table>
                <TableHeader>
                  <TableRow>
                    {parsedTable.headers.map((header, idx) => (
                      <TableHead key={`h-${idx}`} className="whitespace-nowrap text-xs font-medium">
                        {header}
                      </TableHead>
                    ))}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {parsedTable.rows.map((cells, rowIdx) => (
                    <TableRow key={`r-${rowIdx}`}>
                      {cells.map((cell, cellIdx) => (
                        <TableCell key={`c-${rowIdx}-${cellIdx}`} className="max-w-[260px] truncate py-1.5 font-mono text-xs">
                          {cell}
                        </TableCell>
                      ))}
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </div>
        ) : (
          <div className="flex h-full min-h-[360px] flex-col gap-1.5">
            <div className="flex items-center justify-between text-[11px] text-muted-foreground">
              <span className="font-mono">{mimeType || "text/plain"}</span>
              <span className="font-mono tabular-nums">{t("linesCount", { count: lineCount })}</span>
            </div>
            <Textarea
              value={draftContent}
              readOnly={!editable}
              aria-label={t("editorAriaLabel", { path })}
              className="min-h-[340px] flex-1 resize-none font-mono text-xs leading-5"
              onChange={(event) => onDraftChange(event.target.value)}
              onKeyDown={(event) => {
                if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
                  event.preventDefault();
                  if (dirty && !saving) {
                    void onSave();
                  }
                }
              }}
            />
          </div>
        )}
      </div>
    </div>
  );
}
