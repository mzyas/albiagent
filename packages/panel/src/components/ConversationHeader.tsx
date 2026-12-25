import { Show } from "solid-js";
import { sessionTitle } from "../lib/sessions.ts";
import { changeCount, foldersLabel, foldersTitle } from "../lib/workspace.ts";
import { vaultAttention } from "../state/secrets.ts";
import { activeSession } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { isNarrow, paneOpen, setPaneOpen, setSidebarOpen, sidebarOpen } from "../state/ui.ts";
import { changes, dataOf } from "../state/workspace.ts";
import { Badge, Button, Dot } from "../ui/index.ts";
import { FolderIcon, PanelIcon } from "./Icons.tsx";

/** One line over the conversation: which session, in which folders, and the way to the workspace pane. */
export function ConversationHeader() {
  const vaultAlert = () => vaultAttention(chat.provider);
  /** Settings needs attention, and neither the sidebar nor the floating Settings button (see App) is there to say so. */
  const settingsAlert = () => !sidebarOpen() && isNarrow() && vaultAlert().needed;
  const title = () => {
    const session = activeSession();
    return sessionTitle(session ?? { title: "" });
  };
  const changed = () => changeCount(dataOf(changes()));

  return (
    <header class="conv-header" data-offline={chat.connected ? undefined : "true"}>
      <Show when={!sidebarOpen()}>
        <Button
          variant="ghost"
          iconOnly
          class="sidebar-toggle"
          aria-label={`Show the sessions${settingsAlert() ? " (Settings needs attention)" : ""}`}
          title={settingsAlert() ? `Sessions — ${vaultAlert().reason || "Settings needs attention"}` : "Sessions"}
          onClick={() => setSidebarOpen(true)}
        >
          <PanelIcon side="left" />
          <Show when={settingsAlert()}>
            <Dot tone="attention" class="sidebar-toggle-alert" />
          </Show>
        </Button>
      </Show>
      <h2 class="conv-title" title={title()}>
        {title()}
      </h2>
      <Show when={chat.ready && chat.cwd}>
        <span class="conv-folder" title={foldersTitle(chat.roots)}>
          <FolderIcon />
          <span>{foldersLabel(chat.roots)}</span>
        </span>
      </Show>
      <span class="spacer" />
      <Button
        size="sm"
        class="pane-toggle"
        aria-pressed={paneOpen()}
        aria-label={paneOpen() ? "Hide the workspace pane" : "Show the workspace pane"}
        title="Changes, files and context"
        onClick={() => setPaneOpen(!paneOpen())}
      >
        Workspace
        <Show when={changed() > 0}>
          <Badge variant="count" tone="working">
            {changed()}
          </Badge>
        </Show>
        <PanelIcon side="right" />
      </Button>
    </header>
  );
}
