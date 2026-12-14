import type { WorkspaceEntryDTO } from "@/shared/api/workspace-types";
import { isOneOf } from "@/shared/lib/type-guards";

export const WORKSPACE_TABS = ["files", "preview", "terminal", "agent"] as const;
export type WorkspaceTab = (typeof WORKSPACE_TABS)[number];
export const isWorkspaceTab = isOneOf(WORKSPACE_TABS);

export type WorkspacePreviewKind = "markdown" | "image" | "table" | "html" | "pdf" | "code" | "binary";

export type WorkspaceTreeNode = {
  name: string;
  path: string;
  isDir: boolean;
  size: number;
  mimeType: string;
  modTime: string;
  children: WorkspaceTreeNode[];
};

export type ParsedDelimitedTable = {
  headers: string[];
  rows: string[][];
  totalRows: number;
  truncated: boolean;
};

export type TerminalChunkLine = {
  seq: number;
  toolCallId: string;
  sandboxId: string;
  stream: "stdout" | "stderr";
  chunk: string;
  createdAt: string;
};

export type ShellExecSummary = {
  seq: number;
  toolCallId: string;
  sandboxId: string;
  exitCode: number;
  durationMs: number;
  timedOut: boolean;
  oomKilled: boolean;
  status: string;
  error?: string;
};

export type ArtifactChangeItem = {
  seq: number;
  path: string;
  src?: string;
  action: string;
  size?: number;
  source: string;
  createdAt: string;
};

export type StoredAgentRunSession = {
  runId: string;
  lastEventSeq: number;
  updatedAt: number;
};

export type WorkspaceModelOption = {
  platformModelName: string;
  displayName: string;
};

export type WorkspaceEntryReference = Pick<WorkspaceEntryDTO, "path" | "name" | "isDir">;
