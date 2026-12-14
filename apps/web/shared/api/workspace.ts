import { authedFetch, authedRequest } from "@/shared/api/authed-client";
import type {
  WorkspaceDeleteEntryDTO,
  WorkspaceDeleteEntryParams,
  WorkspaceDownloadResult,
  WorkspaceListEntriesDTO,
  WorkspaceListEntriesParams,
  WorkspaceMoveEntryDTO,
  WorkspaceMoveEntryPayload,
  WorkspaceQuotaDTO,
  WorkspaceReadFileDTO,
  WorkspaceReadFileParams,
  WorkspaceSearchDTO,
  WorkspaceSearchFilesParams,
  WorkspaceUploadFileOptions,
  WorkspaceWriteFileDTO,
  WorkspaceWriteFileInput,
  WorkspaceWriteFilePayload,
} from "@/shared/api/workspace-types";

function parseFileNameFromPath(path: string): string {
  const normalized = path.replaceAll("\\", "/").replace(/\/+$/, "");
  const segment = normalized.split("/").at(-1)?.trim();
  return segment && segment !== "." && segment !== ".." ? segment : "download";
}

function parseDispositionFileName(disposition: string | null): string | null {
  if (!disposition) {
    return null;
  }
  const utf8Match = /filename\*=UTF-8''([^;]+)/i.exec(disposition);
  if (utf8Match?.[1]) {
    try {
      return decodeURIComponent(utf8Match[1].trim());
    } catch {
      return utf8Match[1].trim();
    }
  }
  const quotedMatch = /filename="([^"]+)"/i.exec(disposition);
  if (quotedMatch?.[1]) {
    return quotedMatch[1].trim();
  }
  const plainMatch = /filename=([^;]+)/i.exec(disposition);
  return plainMatch?.[1]?.trim() || null;
}

export async function listWorkspaceEntries(
  accessToken: string,
  params: WorkspaceListEntriesParams = {},
  signal?: AbortSignal,
): Promise<WorkspaceListEntriesDTO> {
  const searchParams = new URLSearchParams();
  if (params.path?.trim()) {
    searchParams.set("path", params.path.trim());
  }
  if (typeof params.depth === "number" && Number.isFinite(params.depth)) {
    searchParams.set("depth", String(params.depth));
  }
  const suffix = searchParams.toString();
  return authedRequest<WorkspaceListEntriesDTO>(
    suffix ? `/api/v1/workspace/entries?${suffix}` : "/api/v1/workspace/entries",
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

export async function readWorkspaceFile(
  accessToken: string,
  params: WorkspaceReadFileParams,
  signal?: AbortSignal,
): Promise<WorkspaceReadFileDTO> {
  const searchParams = new URLSearchParams();
  searchParams.set("path", params.path);
  if (typeof params.offset === "number" && Number.isFinite(params.offset) && params.offset > 0) {
    searchParams.set("offset", String(params.offset));
  }
  if (typeof params.limit === "number" && Number.isFinite(params.limit) && params.limit > 0) {
    searchParams.set("limit", String(params.limit));
  }
  return authedRequest<WorkspaceReadFileDTO>(
    `/api/v1/workspace/file?${searchParams.toString()}`,
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

export async function downloadWorkspaceFile(
  accessToken: string,
  path: string,
  signal?: AbortSignal,
): Promise<WorkspaceDownloadResult> {
  const searchParams = new URLSearchParams();
  searchParams.set("path", path);
  searchParams.set("download", "1");
  const response = await authedFetch(
    `/api/v1/workspace/file?${searchParams.toString()}`,
    {
      method: "GET",
      accessToken,
      cache: "no-store",
      signal,
    },
    true,
  );
  const blob = await response.blob();
  const contentType = response.headers.get("content-type") || blob.type || "application/octet-stream";
  const fileName = parseDispositionFileName(response.headers.get("content-disposition")) ?? parseFileNameFromPath(path);
  return {
    blob,
    contentType,
    fileName,
    size: blob.size,
  };
}

export async function writeWorkspaceFile(
  accessToken: string,
  input: WorkspaceWriteFileInput,
  signal?: AbortSignal,
): Promise<WorkspaceWriteFileDTO> {
  const body: WorkspaceWriteFilePayload = {
    path: input.path,
    content: input.content ?? "",
    contentBase64: input.contentBase64 ?? "",
    createDirs: input.createDirs ?? true,
  };
  return authedRequest<WorkspaceWriteFileDTO>(
    "/api/v1/workspace/file",
    {
      method: "PUT",
      accessToken,
      body,
      signal,
    },
    true,
  );
}

export async function uploadWorkspaceFile(
  accessToken: string,
  file: File,
  options: WorkspaceUploadFileOptions = {},
): Promise<WorkspaceWriteFileDTO> {
  const formData = new FormData();
  formData.append("file", file);
  if (options.path?.trim()) {
    formData.append("path", options.path.trim());
  }
  if (typeof options.createDirs === "boolean") {
    formData.append("createDirs", String(options.createDirs));
  }
  return authedRequest<WorkspaceWriteFileDTO>(
    "/api/v1/workspace/upload",
    {
      method: "POST",
      accessToken,
      body: formData,
      signal: options.signal,
    },
    true,
  );
}

export async function deleteWorkspaceEntry(
  accessToken: string,
  params: WorkspaceDeleteEntryParams,
  signal?: AbortSignal,
): Promise<WorkspaceDeleteEntryDTO> {
  const searchParams = new URLSearchParams();
  searchParams.set("path", params.path);
  if (params.recursive) {
    searchParams.set("recursive", "true");
  }
  return authedRequest<WorkspaceDeleteEntryDTO>(
    `/api/v1/workspace/entry?${searchParams.toString()}`,
    {
      method: "DELETE",
      accessToken,
      signal,
    },
    true,
  );
}

export async function moveWorkspaceEntry(
  accessToken: string,
  payload: WorkspaceMoveEntryPayload,
  signal?: AbortSignal,
): Promise<WorkspaceMoveEntryDTO> {
  return authedRequest<WorkspaceMoveEntryDTO>(
    "/api/v1/workspace/move",
    {
      method: "POST",
      accessToken,
      body: payload,
      signal,
    },
    true,
  );
}

export async function searchWorkspaceFiles(
  accessToken: string,
  params: WorkspaceSearchFilesParams,
  signal?: AbortSignal,
): Promise<WorkspaceSearchDTO> {
  const searchParams = new URLSearchParams();
  searchParams.set("query", params.query);
  if (params.glob?.trim()) {
    searchParams.set("glob", params.glob.trim());
  }
  if (typeof params.maxResults === "number" && Number.isFinite(params.maxResults) && params.maxResults > 0) {
    searchParams.set("maxResults", String(params.maxResults));
  }
  return authedRequest<WorkspaceSearchDTO>(
    `/api/v1/workspace/search?${searchParams.toString()}`,
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}

export async function getWorkspaceQuota(
  accessToken: string,
  signal?: AbortSignal,
): Promise<WorkspaceQuotaDTO> {
  return authedRequest<WorkspaceQuotaDTO>(
    "/api/v1/workspace/quota",
    {
      method: "GET",
      accessToken,
      signal,
    },
    true,
  );
}
