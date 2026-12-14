import type {
  AgentRunStatus,
  AgentTrajectoryEventDTO,
} from "@/shared/api/agent-types";
import type { WorkspaceEntryDTO } from "@/shared/api/workspace-types";
import {
  isRecord,
  parseJSON,
  readBoolean,
  readFiniteNumber,
  readString,
} from "@/shared/lib/type-guards";
import type {
  ArtifactChangeItem,
  ParsedDelimitedTable,
  ShellExecSummary,
  StoredAgentRunSession,
  TerminalChunkLine,
  WorkspacePreviewKind,
  WorkspaceTreeNode,
} from "@/features/workspace/types/workspace";

const AGENT_SESSION_STORAGE_PREFIX = "firecortex.workspace.agentRun.";

export function normalizeWorkspacePath(raw: string): string {
  return raw
    .replaceAll("\\", "/")
    .replace(/^\/+/, "")
    .replace(/\/+$/, "")
    .replace(/\/{2,}/g, "/");
}

export function joinWorkspacePath(dir: string, name: string): string {
  const cleanDir = normalizeWorkspacePath(dir);
  const cleanName = normalizeWorkspacePath(name);
  if (!cleanDir) {
    return cleanName;
  }
  if (!cleanName) {
    return cleanDir;
  }
  return `${cleanDir}/${cleanName}`;
}

export function parentWorkspacePath(path: string): string {
  const clean = normalizeWorkspacePath(path);
  const idx = clean.lastIndexOf("/");
  return idx === -1 ? "" : clean.slice(0, idx);
}

export function baseWorkspaceName(path: string): string {
  const clean = normalizeWorkspacePath(path);
  const idx = clean.lastIndexOf("/");
  return idx === -1 ? clean : clean.slice(idx + 1);
}

function sortTreeNodes(nodes: WorkspaceTreeNode[]): WorkspaceTreeNode[] {
  nodes.sort((left, right) => {
    if (left.isDir !== right.isDir) {
      return left.isDir ? -1 : 1;
    }
    return left.name.localeCompare(right.name, undefined, { sensitivity: "base" });
  });
  for (const node of nodes) {
    if (node.children.length > 0) {
      sortTreeNodes(node.children);
    }
  }
  return nodes;
}

export function buildWorkspaceTree(entries: WorkspaceEntryDTO[]): WorkspaceTreeNode[] {
  const nodeMap = new Map<string, WorkspaceTreeNode>();
  const roots: WorkspaceTreeNode[] = [];

  const ensureNode = (entry: WorkspaceEntryDTO): WorkspaceTreeNode => {
    const cleanPath = normalizeWorkspacePath(entry.path);
    const existing = nodeMap.get(cleanPath);
    if (existing) {
      existing.isDir = existing.isDir || entry.isDir;
      existing.size = entry.size;
      existing.mimeType = entry.mimeType || existing.mimeType;
      existing.modTime = entry.modTime || existing.modTime;
      return existing;
    }
    const created: WorkspaceTreeNode = {
      name: entry.name || baseWorkspaceName(cleanPath),
      path: cleanPath,
      isDir: entry.isDir,
      size: entry.size,
      mimeType: entry.mimeType,
      modTime: entry.modTime,
      children: [],
    };
    nodeMap.set(cleanPath, created);
    return created;
  };

  for (const entry of entries) {
    const cleanPath = normalizeWorkspacePath(entry.path);
    if (!cleanPath) {
      continue;
    }
    ensureNode(entry);
    // Ensure intermediate directories exist even if API returned flat file paths.
    const parts = cleanPath.split("/");
    for (let i = 1; i < parts.length; i += 1) {
      const ancestorPath = parts.slice(0, i).join("/");
      if (!nodeMap.has(ancestorPath)) {
        nodeMap.set(ancestorPath, {
          name: parts[i - 1] ?? ancestorPath,
          path: ancestorPath,
          isDir: true,
          size: 0,
          mimeType: "",
          modTime: "",
          children: [],
        });
      }
    }
  }

  for (const node of nodeMap.values()) {
    const parent = parentWorkspacePath(node.path);
    if (!parent) {
      roots.push(node);
      continue;
    }
    const parentNode = nodeMap.get(parent);
    if (parentNode) {
      parentNode.children.push(node);
    } else {
      roots.push(node);
    }
  }

  return sortTreeNodes(roots);
}

export function getFileExtension(path: string): string {
  const name = baseWorkspaceName(path).toLowerCase();
  const dot = name.lastIndexOf(".");
  return dot <= 0 ? "" : name.slice(dot + 1);
}

export function detectWorkspacePreviewKind(
  path: string,
  mimeType = "",
  isBinary = false,
): WorkspacePreviewKind {
  const ext = getFileExtension(path);
  const mime = mimeType.toLowerCase();

  if (ext === "md" || ext === "markdown" || ext === "mdx" || mime.includes("markdown")) {
    return "markdown";
  }
  if (
    ext === "png" ||
    ext === "jpg" ||
    ext === "jpeg" ||
    ext === "gif" ||
    ext === "webp" ||
    ext === "bmp" ||
    ext === "ico" ||
    ext === "svg" ||
    mime.startsWith("image/")
  ) {
    return "image";
  }
  if (ext === "pdf" || mime === "application/pdf") {
    return "pdf";
  }
  if (ext === "html" || ext === "htm" || mime.includes("text/html")) {
    return "html";
  }
  if (ext === "csv" || ext === "tsv" || mime.includes("text/csv") || mime.includes("tab-separated-values")) {
    return "table";
  }
  if (isBinary) {
    return "binary";
  }
  return "code";
}

export function isBinaryPreviewPath(path: string, mimeType = ""): boolean {
  const kind = detectWorkspacePreviewKind(path, mimeType, false);
  return kind === "image" || kind === "pdf";
}

export function parseDelimitedTable(
  source: string,
  delimiter: "," | "\t",
  maxRows = 500,
): ParsedDelimitedTable {
  const records: string[][] = [];
  let row: string[] = [];
  let field = "";
  let inQuotes = false;

  for (let i = 0; i < source.length; i += 1) {
    const ch = source[i];
    const next = source[i + 1];

    if (inQuotes) {
      if (ch === '"') {
        if (next === '"') {
          field += '"';
          i += 1;
        } else {
          inQuotes = false;
        }
      } else {
        field += ch;
      }
      continue;
    }

    if (ch === '"' && field.length === 0) {
      inQuotes = true;
      continue;
    }
    if (ch === delimiter) {
      row.push(field);
      field = "";
      continue;
    }
    if (ch === "\r" || ch === "\n") {
      if (ch === "\r" && next === "\n") {
        i += 1;
      }
      row.push(field);
      field = "";
      if (row.some((cell) => cell.length > 0)) {
        records.push(row);
      }
      row = [];
      continue;
    }
    field += ch;
  }

  if (field.length > 0 || row.length > 0) {
    row.push(field);
    if (row.some((cell) => cell.length > 0)) {
      records.push(row);
    }
  }

  if (records.length === 0) {
    return { headers: [], rows: [], totalRows: 0, truncated: false };
  }

  const headers = records[0] ?? [];
  const dataRows = records.slice(1);
  const columnCount = Math.max(
    headers.length,
    ...dataRows.slice(0, maxRows).map((item) => item.length),
  );
  const normalizedHeaders = Array.from({ length: columnCount }, (_, idx) => headers[idx] ?? `Col ${idx + 1}`);
  const truncated = dataRows.length > maxRows;
  const visibleRows = dataRows.slice(0, maxRows).map((item) =>
    Array.from({ length: columnCount }, (_, idx) => item[idx] ?? ""),
  );

  return {
    headers: normalizedHeaders,
    rows: visibleRows,
    totalRows: dataRows.length,
    truncated,
  };
}

export function formatWorkspaceBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let index = 0;
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024;
    index += 1;
  }
  return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${units[index]}`;
}

export function formatWorkspacePercent(used: number, max: number): number {
  if (!Number.isFinite(used) || !Number.isFinite(max) || max <= 0) {
    return 0;
  }
  return Math.max(0, Math.min(100, Math.round((used / max) * 100)));
}

export function isTerminalAgentRunStatus(status: AgentRunStatus | undefined): boolean {
  return status === "completed" || status === "failed" || status === "canceled";
}

function sessionStorageKey(scopeKey: string): string {
  return `${AGENT_SESSION_STORAGE_PREFIX}${scopeKey || "default"}`;
}

export function readStoredAgentRunSession(scopeKey: string): StoredAgentRunSession | null {
  if (typeof window === "undefined") {
    return null;
  }
  try {
    const raw = window.sessionStorage.getItem(sessionStorageKey(scopeKey));
    if (!raw) {
      return null;
    }
    const parsed = parseJSON(raw);
    if (!isRecord(parsed)) {
      return null;
    }
    const runId = readString(parsed, "runId")?.trim();
    const lastEventSeq = readFiniteNumber(parsed, "lastEventSeq") ?? 0;
    const updatedAt = readFiniteNumber(parsed, "updatedAt") ?? 0;
    if (!runId) {
      return null;
    }
    return {
      runId,
      lastEventSeq: Math.max(0, Math.floor(lastEventSeq)),
      updatedAt,
    };
  } catch {
    return null;
  }
}

export function writeStoredAgentRunSession(scopeKey: string, session: StoredAgentRunSession): void {
  if (typeof window === "undefined") {
    return;
  }
  try {
    window.sessionStorage.setItem(sessionStorageKey(scopeKey), JSON.stringify(session));
  } catch {
    // Ignore storage quota or private-mode failures.
  }
}

export function clearStoredAgentRunSession(scopeKey: string): void {
  if (typeof window === "undefined") {
    return;
  }
  try {
    window.sessionStorage.removeItem(sessionStorageKey(scopeKey));
  } catch {
    // Ignore storage errors.
  }
}

export function mergeTrajectoryEvents(
  existing: AgentTrajectoryEventDTO[],
  incoming: AgentTrajectoryEventDTO[],
): AgentTrajectoryEventDTO[] {
  if (incoming.length === 0) {
    return existing;
  }
  const bySeq = new Map<number, AgentTrajectoryEventDTO>();
  for (const ev of existing) {
    bySeq.set(ev.seq, ev);
  }
  let changed = false;
  for (const ev of incoming) {
    if (!bySeq.has(ev.seq)) {
      bySeq.set(ev.seq, ev);
      changed = true;
    }
  }
  if (!changed) {
    return existing;
  }
  return [...bySeq.values()].sort((left, right) => left.seq - right.seq);
}

export function maxTrajectorySeq(events: AgentTrajectoryEventDTO[]): number {
  let maxSeq = 0;
  for (const ev of events) {
    if (ev.seq > maxSeq) {
      maxSeq = ev.seq;
    }
  }
  return maxSeq;
}

export function extractTerminalChunks(events: AgentTrajectoryEventDTO[]): TerminalChunkLine[] {
  const lines: TerminalChunkLine[] = [];
  for (const event of events) {
    if (event.eventType !== "terminal_chunk" || !isRecord(event.payload)) {
      continue;
    }
    const chunk = readString(event.payload, "chunk") ?? "";
    if (!chunk) {
      continue;
    }
    const stream = readString(event.payload, "stream") === "stderr" ? "stderr" : "stdout";
    lines.push({
      seq: event.seq,
      toolCallId: readString(event.payload, "toolCallId") ?? "",
      sandboxId: readString(event.payload, "sandboxId") ?? "",
      stream,
      chunk,
      createdAt: event.createdAt,
    });
  }
  return lines;
}

export function extractShellExecSummaries(events: AgentTrajectoryEventDTO[]): ShellExecSummary[] {
  const summaries: ShellExecSummary[] = [];
  for (const event of events) {
    if (event.eventType !== "tool_output" || !isRecord(event.payload)) {
      continue;
    }
    const toolSource = readString(event.payload, "toolSource");
    const toolName = readString(event.payload, "toolName");
    if (toolSource !== "sandbox" && toolName !== "shell_exec") {
      continue;
    }
    const output = isRecord(event.payload.output) ? event.payload.output : null;
    summaries.push({
      seq: event.seq,
      toolCallId: readString(event.payload, "toolCallId") ?? "",
      sandboxId: output ? (readString(output, "sandboxId") ?? "") : "",
      exitCode: output ? (readFiniteNumber(output, "exitCode") ?? 0) : 1,
      durationMs:
        (output ? readFiniteNumber(output, "durationMs") : undefined) ??
        readFiniteNumber(event.payload, "durationMs") ??
        0,
      timedOut: output ? (readBoolean(output, "timedOut") ?? false) : false,
      oomKilled: output ? (readBoolean(output, "oomKilled") ?? false) : false,
      status: readString(event.payload, "status") ?? "completed",
      error: readString(event.payload, "error"),
    });
  }
  return summaries;
}

export function extractArtifactChanges(events: AgentTrajectoryEventDTO[]): ArtifactChangeItem[] {
  const items: ArtifactChangeItem[] = [];
  for (const event of events) {
    if (event.eventType !== "artifact_changed" || !isRecord(event.payload)) {
      continue;
    }
    const path = readString(event.payload, "path");
    if (!path) {
      continue;
    }
    items.push({
      seq: event.seq,
      path: normalizeWorkspacePath(path),
      src: readString(event.payload, "src"),
      action: readString(event.payload, "action") ?? "modified",
      size: readFiniteNumber(event.payload, "size"),
      source: readString(event.payload, "source") ?? "workspace",
      createdAt: event.createdAt,
    });
  }
  return items;
}

export function extractMessageDeltaText(events: AgentTrajectoryEventDTO[]): string {
  const parts: string[] = [];
  for (const event of events) {
    if (event.eventType !== "message_delta" || !isRecord(event.payload)) {
      continue;
    }
    const delta = readString(event.payload, "delta");
    if (delta) {
      parts.push(delta);
    }
  }
  return parts.join("");
}

export function formatPayloadJSON(value: unknown): string {
  if (typeof value === "string") {
    const parsed = parseJSON(value);
    if (parsed !== undefined) {
      return JSON.stringify(parsed, null, 2);
    }
    return value;
  }
  try {
    return JSON.stringify(value ?? {}, null, 2);
  } catch {
    return "{}";
  }
}
