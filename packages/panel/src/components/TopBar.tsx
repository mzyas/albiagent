import { Match, Show, Switch } from "solid-js";
import { attention } from "../lib/vault.ts";
import { folderName } from "../lib/workspace.ts";
import { vault } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import {
  paneOpen,
  setKeysOpen,
  setPaneOpen,
  setSidebarOpen,
  setWorkspaceDialogOpen,
  sidebarOpen,
} from "../state/ui.ts";
import { changes, dataOf } from "../state/workspace.ts";
import { Badge, Button } from "../ui/index.ts";
import { Logo } from "./Logo.tsx";
import { ModelSwitcher } from "./ModelSwitcher.tsx";

export function TopBar() {
  const state = () => {
    if (!chat.connected) return chat.ready ? "disconnected" : "connecting…";
    return chat.status;
  };
  const statusTone = () => {
    const s = state();
    if (s === "running") return "working";
    if (s === "disconnected") return "danger";
    return "neutral";
  };
  const alert = () => {
    const s = vault();
    return s ? attention(s, chat.provider) : { needed: false, reason: "" };
  };
  return (
    <header class="topbar">
      <Button
        variant="ghost"
        iconOnly
        class="sidebar-toggle"
        aria-pressed={sidebarOpen()}
        aria-label={sidebarOpen() ? "Hide the sessions" : "Show the sessions"}
        title="Sessions"
        onClick={() => setSidebarOpen(!sidebarOpen())}
      >
        ☰
      </Button>
      <div class="brand">
        <Logo />
        <span>Albiagent</span>
      </div>
      <Badge variant="pill" tone={statusTone()} data-state={state()} role="status">
        {state()}
      </Badge>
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
      <span class="spacer" />
      <ModelSwitcher />
      <Show when={vault()}>
        <Button
          class="keys-btn"
          onClick={() => setKeysOpen(true)}
          title={alert().reason}
          aria-label={alert().needed ? "API Keys (needs attention)" : "API Keys"}
        >
          API Keys
          <Show when={alert().needed}>
            <Badge variant="solid" tone="attention" aria-hidden="true">
              !
            </Badge>
          </Show>
        </Button>
      </Show>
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
