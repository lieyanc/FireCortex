"use client";

import { useTranslations } from "next-intl";
import * as React from "react";
import { toast } from "sonner";
import {
  buildWorkspaceTree,
  joinWorkspacePath,
  normalizeWorkspacePath,
} from "@/features/workspace/model/workspace-utils";
import type { WorkspaceTreeNode } from "@/features/workspace/types/workspace";
import { resolveLocalizedErrorMessage } from "@/i18n/resolve-error-message";
import {
  deleteWorkspaceEntry,
  downloadWorkspaceFile,
  getWorkspaceQuota,
  listWorkspaceEntries,
  moveWorkspaceEntry,
  searchWorkspaceFiles,
  uploadWorkspaceFile,
  writeWorkspaceFile,
} from "@/shared/api/workspace";
import type {
  WorkspaceEntryDTO,
  WorkspaceQuotaDTO,
  WorkspaceSearchMatchDTO,
} from "@/shared/api/workspace-types";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";
import { downloadBlob } from "@/shared/lib/export-download";

type UseWorkspaceFilesParams = {
  enabled: boolean;
  open: boolean;
};

export function useWorkspaceFiles({ enabled, open }: UseWorkspaceFilesParams) {
  const t = useTranslations("workspace.files");
  const [entries, setEntries] = React.useState<WorkspaceEntryDTO[]>([]);
  const [quota, setQuota] = React.useState<WorkspaceQuotaDTO | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [mutating, setMutating] = React.useState(false);
  const [uploading, setUploading] = React.useState(false);

  const [searchQuery, setSearchQuery] = React.useState("");
  const [searchGlob, setSearchGlob] = React.useState("");
  const [searching, setSearching] = React.useState(false);
  const [searchResults, setSearchResults] = React.useState<WorkspaceSearchMatchDTO[] | null>(null);
  const [searchTruncated, setSearchTruncated] = React.useState(false);

  const loadedOnceRef = React.useRef(false);

  const tree: WorkspaceTreeNode[] = React.useMemo(() => buildWorkspaceTree(entries), [entries]);

  const refresh = React.useCallback(
    async (silent = false) => {
      if (!enabled) {
        return;
      }
      if (!silent) {
        setLoading(true);
      }
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return;
        }
        const [listRes, quotaRes] = await Promise.all([
          listWorkspaceEntries(token, { path: "", depth: 10 }),
          getWorkspaceQuota(token),
        ]);
        setEntries(listRes.entries ?? []);
        setQuota(quotaRes);
        loadedOnceRef.current = true;
      } catch (error) {
        if (!silent) {
          toast.error(t("loadFailed"), {
            description: resolveLocalizedErrorMessage(error),
          });
        }
      } finally {
        if (!silent) {
          setLoading(false);
        }
      }
    },
    [enabled, t],
  );

  React.useEffect(() => {
    if (!enabled || !open || loadedOnceRef.current) {
      return;
    }
    void refresh(false);
  }, [enabled, open, refresh]);

  const createFile = React.useCallback(
    async (rawPath: string, content = ""): Promise<string | null> => {
      const normalized = normalizeWorkspacePath(rawPath);
      if (!normalized) {
        return null;
      }
      setMutating(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return null;
        }
        const created = await writeWorkspaceFile(token, {
          path: normalized,
          content,
          createDirs: true,
        });
        toast.success(t("created", { path: created.path }));
        await refresh(true);
        return created.path;
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        return null;
      } finally {
        setMutating(false);
      }
    },
    [refresh, t],
  );

  const createFolder = React.useCallback(
    async (rawFolderPath: string): Promise<boolean> => {
      const normalized = normalizeWorkspacePath(rawFolderPath);
      if (!normalized) {
        return false;
      }
      setMutating(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return false;
        }
        await writeWorkspaceFile(token, {
          path: joinWorkspacePath(normalized, ".gitkeep"),
          content: "",
          createDirs: true,
        });
        toast.success(t("folderCreated", { path: normalized }));
        await refresh(true);
        return true;
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        return false;
      } finally {
        setMutating(false);
      }
    },
    [refresh, t],
  );

  const moveEntry = React.useCallback(
    async (src: string, rawDst: string): Promise<string | null> => {
      const normalizedSrc = normalizeWorkspacePath(src);
      const normalizedDst = normalizeWorkspacePath(rawDst);
      if (!normalizedSrc || !normalizedDst || normalizedSrc === normalizedDst) {
        return null;
      }
      setMutating(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return null;
        }
        const moved = await moveWorkspaceEntry(token, {
          src: normalizedSrc,
          dst: normalizedDst,
        });
        toast.success(t("moved", { dst: moved.dst }));
        await refresh(true);
        return moved.dst;
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        return null;
      } finally {
        setMutating(false);
      }
    },
    [refresh, t],
  );

  const deleteEntry = React.useCallback(
    async (path: string, recursive: boolean): Promise<boolean> => {
      const normalized = normalizeWorkspacePath(path);
      if (!normalized) {
        return false;
      }
      setMutating(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return false;
        }
        await deleteWorkspaceEntry(token, { path: normalized, recursive });
        toast.success(t("deleted", { path: normalized }));
        await refresh(true);
        return true;
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        return false;
      } finally {
        setMutating(false);
      }
    },
    [refresh, t],
  );

  const uploadFiles = React.useCallback(
    async (files: File[], targetDir = ""): Promise<string[]> => {
      if (files.length === 0) {
        return [];
      }
      setUploading(true);
      const uploadedPaths: string[] = [];
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return [];
        }
        const cleanDir = normalizeWorkspacePath(targetDir);
        for (const file of files) {
          const targetPath = cleanDir ? joinWorkspacePath(cleanDir, file.name) : file.name;
          const res = await uploadWorkspaceFile(token, file, {
            path: targetPath,
            createDirs: true,
          });
          uploadedPaths.push(res.path);
        }
        toast.success(t("uploaded", { count: uploadedPaths.length }));
        await refresh(true);
        return uploadedPaths;
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
        if (uploadedPaths.length > 0) {
          await refresh(true);
        }
        return uploadedPaths;
      } finally {
        setUploading(false);
      }
    },
    [refresh, t],
  );

  const downloadFile = React.useCallback(
    async (path: string): Promise<void> => {
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return;
        }
        const result = await downloadWorkspaceFile(token, path);
        downloadBlob(result.blob, result.fileName);
      } catch (error) {
        toast.error(t("downloadFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      }
    },
    [t],
  );

  const runSearch = React.useCallback(
    async (queryOverride?: string, globOverride?: string) => {
      const q = (queryOverride ?? searchQuery).trim();
      const glob = (globOverride ?? searchGlob).trim();
      if (!q) {
        setSearchResults(null);
        setSearchTruncated(false);
        return;
      }
      setSearching(true);
      try {
        const token = await resolveAccessToken();
        if (!token) {
          return;
        }
        const res = await searchWorkspaceFiles(token, {
          query: q,
          glob: glob || undefined,
          maxResults: 100,
        });
        setSearchResults(res.matches ?? []);
        setSearchTruncated(Boolean(res.truncated));
      } catch (error) {
        toast.error(t("operationFailed"), {
          description: resolveLocalizedErrorMessage(error),
        });
      } finally {
        setSearching(false);
      }
    },
    [searchGlob, searchQuery, t],
  );

  const clearSearch = React.useCallback(() => {
    setSearchQuery("");
    setSearchGlob("");
    setSearchResults(null);
    setSearchTruncated(false);
  }, []);

  return {
    entries,
    tree,
    quota,
    loading,
    mutating,
    uploading,
    searchQuery,
    setSearchQuery,
    searchGlob,
    setSearchGlob,
    searching,
    searchResults,
    searchTruncated,
    refresh,
    createFile,
    createFolder,
    moveEntry,
    deleteEntry,
    uploadFiles,
    downloadFile,
    runSearch,
    clearSearch,
  };
}
