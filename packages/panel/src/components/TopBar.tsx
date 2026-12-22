import { Match, Show, Switch } from "solid-js";
import { folderName } from "../lib/workspace.ts";
import { vaultAttention } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import { isNarrow, paneOpen, setPaneOpen, setSidebarOpen, setWorkspaceDialogOpen, sidebarOpen } from "../state/ui.ts";
import { changes, dataOf } from "../state/workspace.ts";
import { Badge, Button, Dot } from "../ui/index.ts";
import { Logo } from "./Logo.tsx";
import { ModelSwitcher } from "./ModelSwitcher.tsx";
import { RunPhase } from "./RunPhase.tsx";

export function TopBar() {
  const vaultAlert = () => vaultAttention(chat.provider);
  /** Settings needs attention, and neither the sidebar nor the floating Settings button (see App) is there to say so. */
  const settingsAlert = () => !sidebarOpen() && isNarrow() && vaultAlert().needed;

  return (
    <header class="topbar" data-offline={chat.connected ? undefined : "true"}>
      <Button
        variant="ghost"
        iconOnly
        class="sidebar-toggle"
        aria-pressed={sidebarOpen()}
        aria-label={`${sidebarOpen() ? "Hide" : "Show"} the sessions${settingsAlert() ? " (Settings needs attention)" : ""}`}
        title={settingsAlert() ? `Sessions — ${vaultAlert().reason || "Settings needs attention"}` : "Sessions"}
        onClick={() => setSidebarOpen(!sidebarOpen())}
      >
        ☰
        <Show when={settingsAlert()}>
          <Dot tone="attention" class="sidebar-toggle-alert" />
        </Show>
      </Button>
      <div class="brand">
        <Logo />
        <span>Albiagent</span>
      </div>
      <div class="topbar-status">
        <RunPhase />
        <Show when={chat.ready}>
          <Switch>
            <Match when={chat.workspaceMode === "none"}>
              <Button
                variant="ghost"
                size="sm"
                class="workspace-chip-btn"
                disabled={chat.status === "running"}
                title="Attach a workspace folder to read or save files"
                onClick={() => setWorkspaceDialogOpen(true)}
              >
                + Add workspace
              </Button>
            </Match>
            <Match when={chat.workspaceMode === "general" && chat.cwd}>
              <Button
                variant="ghost"
                size="sm"
                class="workspace-chip-btn"
                disabled={chat.status === "running"}
                title={`${chat.cwd} (General mode — click to enable Coding mode)`}
                onClick={() => setWorkspaceDialogOpen(true)}
              >
                {folderName(chat.cwd)} · General
              </Button>
            </Match>
            <Match when={chat.cwd}>
              <span class="workspace-chip" title={`${chat.cwd} (Coding mode)`}>
                {folderName(chat.cwd)} · Coding
              </span>
            </Match>
          </Switch>
        </Show>
      </div>
      <ModelSwitcher />
      <Button
        class="pane-toggle"
        aria-pressed={paneOpen()}
        aria-label={paneOpen() ? "Hide the workspace pane" : "Show the workspace pane"}
        title="Changes, files and context"
        onClick={() => setPaneOpen(!paneOpen())}
      >
        Workspace
        <Show when={(dataOf(changes())?.files.length ?? 0) > 0}>
          <Badge variant="count" tone="working">
            {dataOf(changes())?.files.length}
          </Badge>
        </Show>
      </Button>
    </header>
  );
}
