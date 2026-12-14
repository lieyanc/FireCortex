"use client";

import { useTranslations } from "next-intl";
import * as React from "react";
import { toast } from "sonner";
import {
  detectWorkspacePreviewKind,
  isBinaryPreviewPath,
} from "@/features/workspace/model/workspace-utils";
import type { WorkspacePreviewKind } from "@/features/workspace/types/workspace";
import { resolveLocalizedErrorMessage } from "@/i18n/resolve-error-message";
import {
  downloadWorkspaceFile,
  readWorkspaceFile,
  writeWorkspaceFile,
} from "@/shared/api/workspace";
import { resolveAccessToken } from "@/shared/auth/resolve-access-token";
import { downloadBlob } from "@/shared/lib/export-download";

type UseWorkspacePreviewParams = {
  path: string | null;
  enabled: boolean;
  onSaved?: () => void;
};

const MAX_INLINE_PREVIEW_BYTES = 1024 * 1024;

export function useWorkspacePreview({ path, enabled, onSaved }: UseWorkspacePreviewParams) {
  const t = useTranslations("workspace.preview");
  const [loading, setLoading] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [errorMessage, setErrorMessage] = React.useState<string | null>(null);
  const [previewKind, setPreviewKind] = React.useState<WorkspacePreviewKind>("code");
  const [mimeType, setMimeType] = React.useState("");
  const [size, setSize] = React.useState(0);
  const [truncated, setTruncated] = React.useState(false);
  const [content, setContent] = React.useState("");
  const [draftContent, setDraftContent] = React.useState("");
  const [blobURL, setBlobURL] = React.useState<string | null>(null);
  const [reloadToken, setReloadToken] = React.useState(0);

  const blobURLRef = React.useRef<string | null>(null);
  const revokeCurrentBlobURL = React.useCallback(() => {
    if (blobURLRef.current) {
      URL.revokeObjectURL(blobURLRef.current);
      blobURLRef.current = null;
    }
    setBlobURL(null);
  }, []);

  React.useEffect(() => revokeCurrentBlobURL, [revokeCurrentBlobURL]);

  React.useEffect(() => {
    if (!enabled || !path) {
      revokeCurrentBlobURL();
      setContent("");
      setDraftContent("");
      setErrorMessage(null);
      setSize(0);
      setMimeType("");
      setTruncated(false);
      return;
    }

    const controller = new AbortController();
    let active = true;
    const targetPath = path;

    const load = async () => {
      setLoading(true);
      setErrorMessage(null);
      revokeCurrentBlobURL();
      try {
        const token = await resolveAccessToken();
        if (!token || !active) {
          return;
        }

        if (isBinaryPreviewPath(targetPath)) {
          const downloaded = await downloadWorkspaceFile(token, targetPath, controller.signal);
          if (!active) {
            return;
          }
          const nextURL = URL.createObjectURL(downloaded.blob);
          blobURLRef.current = nextURL;
          setBlobURL(nextURL);
          setMimeType(downloaded.contentType);
          setSize(downloaded.size);
          setTruncated(false);
          setContent("");
          setDraftContent("");
          setPreviewKind(detectWorkspacePreviewKind(targetPath, downloaded.contentType, true));
          return;
        }

        const file = await readWorkspaceFile(
          token,
          { path: targetPath, limit: MAX_INLINE_PREVIEW_BYTES },
          controller.signal,
        );
        if (!active) {
          return;
        }
        const kind = detectWorkspacePreviewKind(targetPath, file.mimeType, file.isBinary);
        setPreviewKind(kind);
        setMimeType(file.mimeType || "text/plain");
        setSize(file.size);
        setTruncated(Boolean(file.truncated));

        if (kind === "image" || kind === "pdf") {
          const downloaded = await downloadWorkspaceFile(token, targetPath, controller.signal);
          if (!active) {
            return;
          }
          const nextURL = URL.createObjectURL(downloaded.blob);
          blobURLRef.current = nextURL;
          setBlobURL(nextURL);
          setContent("");
          setDraftContent("");
        } else if (file.isBinary) {
          setContent("");
          setDraftContent("");
        } else {
          const text = file.content ?? "";
          setContent(text);
          setDraftContent(text);
        }
      } catch (error) {
        if (!active || (error instanceof Error && error.name === "AbortError")) {
          return;
        }
        const msg = resolveLocalizedErrorMessage(error, t("loadFailed"));
        setErrorMessage(msg);
      } finally {
        if (active) {
          setLoading(false);
        }
      }
    };

    void load();

    return () => {
      active = false;
      controller.abort();
    };
  }, [enabled, path, reloadToken, revokeCurrentBlobURL, t]);

  const editable =
    Boolean(path) &&
    !loading &&
    !errorMessage &&
    !truncated &&
    previewKind !== "image" &&
    previewKind !== "pdf" &&
    previewKind !== "binary";

  const dirty = editable && draftContent !== content;

  const saveFile = React.useCallback(async () => {
    if (!path || !editable || saving) {
      return;
    }
    setSaving(true);
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      const res = await writeWorkspaceFile(token, {
        path,
        content: draftContent,
        createDirs: true,
      });
      setContent(draftContent);
      setSize(res.size);
      toast.success(t("saved", { path: res.path }));
      onSaved?.();
    } catch (error) {
      toast.error(t("saveFailed"), {
        description: resolveLocalizedErrorMessage(error),
      });
    } finally {
      setSaving(false);
    }
  }, [draftContent, editable, onSaved, path, saving, t]);

  const downloadCurrent = React.useCallback(async () => {
    if (!path) {
      return;
    }
    try {
      const token = await resolveAccessToken();
      if (!token) {
        return;
      }
      const result = await downloadWorkspaceFile(token, path);
      downloadBlob(result.blob, result.fileName);
    } catch (error) {
      toast.error(t("loadFailed"), {
        description: resolveLocalizedErrorMessage(error),
      });
    }
  }, [path, t]);

  const reload = React.useCallback(() => {
    setReloadToken((current) => current + 1);
  }, []);

  return {
    loading,
    saving,
    errorMessage,
    previewKind,
    mimeType,
    size,
    truncated,
    content,
    draftContent,
    setDraftContent,
    blobURL,
    editable,
    dirty,
    saveFile,
    downloadCurrent,
    reload,
  };
}
