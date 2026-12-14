import type {
  WorkspaceDeleteEntryResponse,
  WorkspaceEntryResponse,
  WorkspaceListEntriesResponse,
  WorkspaceMoveEntryRequest,
  WorkspaceMoveEntryResponse,
  WorkspaceQuotaResponse,
  WorkspaceReadFileResponse,
  WorkspaceSearchMatchResponse,
  WorkspaceSearchResponse,
  WorkspaceWriteFileRequest,
  WorkspaceWriteFileResponse,
} from "@firecortex/api-contract";

export type WorkspaceEntryDTO = WorkspaceEntryResponse;
export type WorkspaceListEntriesDTO = WorkspaceListEntriesResponse;
export type WorkspaceReadFileDTO = WorkspaceReadFileResponse;
export type WorkspaceWriteFilePayload = WorkspaceWriteFileRequest;
export type WorkspaceWriteFileDTO = WorkspaceWriteFileResponse;
export type WorkspaceDeleteEntryDTO = WorkspaceDeleteEntryResponse;
export type WorkspaceMoveEntryPayload = WorkspaceMoveEntryRequest;
export type WorkspaceMoveEntryDTO = WorkspaceMoveEntryResponse;
export type WorkspaceSearchMatchDTO = WorkspaceSearchMatchResponse;
export type WorkspaceSearchDTO = WorkspaceSearchResponse;
export type WorkspaceQuotaDTO = WorkspaceQuotaResponse;

export type WorkspaceListEntriesParams = {
  path?: string;
  depth?: number;
};

export type WorkspaceReadFileParams = {
  path: string;
  offset?: number;
  limit?: number;
};

export type WorkspaceWriteFileInput = {
  path: string;
  content?: string;
  contentBase64?: string;
  createDirs?: boolean;
};

export type WorkspaceUploadFileOptions = {
  path?: string;
  createDirs?: boolean;
  signal?: AbortSignal;
};

export type WorkspaceDeleteEntryParams = {
  path: string;
  recursive?: boolean;
};

export type WorkspaceSearchFilesParams = {
  query: string;
  glob?: string;
  maxResults?: number;
};

export type WorkspaceDownloadResult = {
  blob: Blob;
  contentType: string;
  fileName: string;
  size: number;
};
