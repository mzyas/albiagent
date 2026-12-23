// The folders of the machine the server runs on (`GET /folders`), one level at a time, for choosing a workspace in a
// plain browser. The desktop app has the system's own picker instead.
import { createSignal, onCleanup } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { FolderList } from "../protocol.ts";
import { dataOf, errorOf, type Remote } from "./workspace.ts";

export function createFolderBrowser() {
  /** The folder shown. Its `data` stays the one before while another is loading, and when that can't be opened. */
  const [folder, setFolder] = createSignal<Remote<FolderList>>({ state: "idle" });
  /** One request at a time: a folder that is slow to answer must not hold up the page's other requests. */
  let request: AbortController | undefined;
  onCleanup(() => request?.abort());

  /**
   * Shows the folders inside `path`, or the places to start looking from without one. Resolves to what is shown
   * now, or null when it could not be opened or another folder was opened meanwhile.
   */
  async function open(path = ""): Promise<FolderList | null> {
    request?.abort();
    request = new AbortController();
    const { signal } = request;
    const data = dataOf(folder());
    setFolder({ state: "loading", data });
    try {
      const url = path ? `/folders?path=${encodeURIComponent(path)}` : "/folders";
      const next = await api<FolderList>(url, undefined, "GET", signal);
      if (signal.aborted) return null;
      setFolder({ state: "ready", data: next });
      return next;
    } catch (err) {
      if (!signal.aborted) setFolder({ state: "error", error: errorMessage(err), data });
      return null;
    }
  }

  /** Opens the folder typed in a field, or the starting places when that is not (yet) one. */
  async function start(typed: string): Promise<void> {
    const path = typed.trim();
    await open(path);
    if (path && errorOf(folder())) await open();
  }

  return { folder, open, start };
}
