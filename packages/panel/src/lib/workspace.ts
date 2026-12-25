import type { ChangeStatus, Changes, FolderChanges, WorkspaceRoot } from "../protocol.ts";

/** "src/lib/a.ts" → directory "src/lib/" and name "a.ts" (the directory is empty for a top-level file). */
export function splitPath(path: string): { dir: string; name: string } {
  const slash = path.lastIndexOf("/");
  return { dir: path.slice(0, slash + 1), name: path.slice(slash + 1) };
}

/** A path the kernel gave, without the name of its folder in front: for where that name is shown already. */
export function pathInFolder(path: string, folder: string): string {
  return path.startsWith(`${folder}/`) ? path.slice(folder.length + 1) : path;
}

/** What the header calls a session's folders: "api", or "api +2" when there are two more. */
export function foldersLabel(roots: readonly WorkspaceRoot[]): string {
  const first = roots[0]?.name ?? "";
  return roots.length > 1 ? `${first} +${roots.length - 1}` : first;
}

/** A tooltip with the paths of a session's folders, one on each line, and a note if there is one. */
export function foldersTitle(roots: readonly WorkspaceRoot[], note?: string): string {
  return [...roots.map((r) => r.path), ...(note ? [note] : [])].join(roots.length > 1 ? "\n" : " ");
}

/** The folders filled in, out of the ones a dialog has a field for. */
export function typedFolders(fields: readonly string[]): string[] {
  return fields.map((f) => f.trim()).filter(Boolean);
}

/** The last folder of a path. Handles both separators. */
export function folderName(cwd: string): string {
  const parts = cwd.split(/[\\/]+/).filter(Boolean);
  return parts[parts.length - 1] ?? cwd;
}

/** A folder's path as the part before its last folder and that folder's name. A root ("C:\\", "/") is all name. */
export function splitFolder(path: string): { dir: string; name: string } {
  const at = Math.max(path.lastIndexOf("/"), path.lastIndexOf("\\")) + 1;
  return at === path.length ? { dir: "", name: path } : { dir: path.slice(0, at), name: path.slice(at) };
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

export const STATUS_LETTER: Record<ChangeStatus, string> = {
  modified: "M",
  added: "A",
  deleted: "D",
  renamed: "R",
  untracked: "U",
  conflicted: "!",
};

export const STATUS_LABEL: Record<ChangeStatus, string> = {
  modified: "Modified",
  added: "Added",
  deleted: "Deleted",
  renamed: "Renamed",
  untracked: "Untracked",
  conflicted: "Conflict",
};

export type FilePreviewKind = "markdown" | "html" | "text";

/** Classifies a file path for preview rendering in FilesTab. */
export function previewKind(path: string): FilePreviewKind {
  const lower = path.trim().toLowerCase();
  if (lower.endsWith(".md") || lower.endsWith(".markdown")) return "markdown";
  if (lower.endsWith(".html") || lower.endsWith(".htm")) return "html";
  return "text";
}

/** Why a folder has no changed files to list. */
export function noChangesReason(c: FolderChanges): string {
  if (c.git) return "No changes.";
  if (c.reason === "failed") return "Git failed in this folder, so its changes can't be listed.";
  return c.reason === "no-git"
    ? "Git is not installed, so changes can't be listed."
    : "This folder is not a git repository, so changes can't be listed.";
}

/** The branch a folder is on and how much changed in it. Empty for a folder that git says nothing about. */
export function changesSummary(c: FolderChanges): string {
  if (!c.git) return "";
  const n = c.files.length;
  return `${c.detached ? "detached HEAD" : (c.branch ?? "no branch")} · ${n === 1 ? "1 file" : `${n} files`} changed`;
}

/** How many files changed, in all folders. */
export function changeCount(c: Changes | undefined): number {
  return (c?.folders ?? []).reduce((n, f) => n + f.files.length, 0);
}
