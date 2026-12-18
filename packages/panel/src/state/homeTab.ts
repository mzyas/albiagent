// The side pane's tab for a workspace mode. `App` follows it, not `SidePane`: that one is only there while the pane
// is open, so opening it at a tab (`openPane`) would count as a change of mode and lose the tab.
import { createEffect, createMemo } from "solid-js";
import type { WorkspaceMode } from "../protocol.ts";
import type { ChatState } from "./chat.ts";
import type { PaneTab } from "./ui.ts";

const HOME_TAB: Record<WorkspaceMode, PaneTab> = { none: "context", general: "files", coding: "changes" };

/**
 * Calls `show` with the tab to start at whenever another session or another workspace mode is shown. Until a
 * session's first snapshot its mode is not known (`createChatState` says "none"), so nothing happens before that.
 * A later snapshot of the same session changes nothing here, and the tab the user chose stays.
 */
export function followHomeTab(chat: Pick<ChatState, "ready" | "workspaceMode">, show: (tab: PaneTab) => void): void {
  // A memo: applying a snapshot writes the mode several times, and only the outcome counts.
  const mode = createMemo(() => (chat.ready ? chat.workspaceMode : undefined));
  createEffect(() => {
    const m = mode();
    if (m) show(HOME_TAB[m]);
  });
}
