import { workspaceKey } from "./sessions.ts";

/** `folders` with those of `more` after them that are not in the list yet, however they are written. */
export function addFolders(folders: readonly string[], more: readonly string[]): string[] {
  const all = [...folders];
  for (const folder of more) {
    if (!all.some((f) => workspaceKey(f) === workspaceKey(folder))) all.push(folder);
  }
  return all;
}

/** The folder at `index` becomes the first, which is what makes it the primary one. The others keep their order. */
export function makePrimary(folders: readonly string[], index: number): string[] {
  const chosen = folders[index];
  return chosen === undefined ? [...folders] : [chosen, ...folders.filter((_, i) => i !== index)];
}
