import { Match, Show, Switch } from "solid-js";
import { foldersTitle } from "../lib/workspace.ts";
import { chat } from "../state/store.ts";
import { setWorkspaceDialogOpen } from "../state/ui.ts";
import { Button } from "../ui/index.ts";

/** The session's workspace mode, under the message box; where it can still be raised, it opens the dialog. */
export function ModeChip() {
  const running = () => chat.status === "running";
  return (
    <Show when={chat.ready}>
      <Switch>
        <Match when={chat.workspaceMode === "none"}>
          <Button
            variant="ghost"
            class="mode-chip"
            disabled={running()}
            title="Attach a workspace folder to read or save files"
            onClick={() => setWorkspaceDialogOpen(true)}
          >
            + Add workspace
          </Button>
        </Match>
        <Match when={chat.workspaceMode === "general" && chat.cwd}>
          <Button
            variant="ghost"
            class="mode-chip"
            disabled={running()}
            title={foldersTitle(chat.roots, "(General mode — click to enable Coding mode)")}
            onClick={() => setWorkspaceDialogOpen(true)}
          >
            General
          </Button>
        </Match>
        <Match when={chat.cwd}>
          <span class="mode-chip" title={foldersTitle(chat.roots, "(Coding mode)")}>
            Coding
          </span>
        </Match>
      </Switch>
    </Show>
  );
}
