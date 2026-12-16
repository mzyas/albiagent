import { createEffect, on, Show } from "solid-js";
import { ApprovalCard } from "./components/ApprovalCard.tsx";
import { Composer } from "./components/Composer.tsx";
import { Conversation } from "./components/Conversation.tsx";
import { NewSessionDialog } from "./components/NewSessionDialog.tsx";
import { RollbackDialog } from "./components/RollbackDialog.tsx";
import { SettingsDialog } from "./components/SettingsDialog.tsx";
import { SettingsIcon } from "./components/SettingsIcon.tsx";
import { Sidebar } from "./components/Sidebar.tsx";
import { SidePane } from "./components/SidePane.tsx";
import { TaskTray } from "./components/TaskTray.tsx";
import { TopBar } from "./components/TopBar.tsx";
import { WorkspaceDialog } from "./components/WorkspaceDialog.tsx";
import { waitingCount } from "./lib/sessions.ts";
import { vaultAttention } from "./state/secrets.ts";
import { activeId, sessions } from "./state/sessions.ts";
import { chat } from "./state/store.ts";
import {
  closeSettings,
  newSessionOpen,
  openSettings,
  paneOpen,
  paneWide,
  paneWidth,
  setNewSessionOpen,
  setPaneTab,
  setPaneWidth,
  setSidebarWidth,
  settingsOpen,
  setWorkspaceDialogOpen,
  sidebarOpen,
  sidebarWidth,
  workspaceDialogOpen,
} from "./state/ui.ts";
import { Badge, Button, SplitPane } from "./ui/index.ts";

export function App() {
  // A session in the background that needs an answer shows in the tab's title.
  createEffect(() => {
    const waiting = waitingCount(sessions()?.sessions ?? []);
    document.title = waiting > 0 ? `(${waiting}) Albiagent: needs your answer` : "Albiagent";
  });
  // Another session or workspace mode starts at the pane's tab for that mode. Not in `SidePane`: that one is only
  // there while the pane is open, so opening it at a tab (`openPane`) would count as such a change and lose the tab.
  createEffect(
    on(
      () => [activeId(), chat.workspaceMode] as const,
      ([, mode]) => {
        if (mode === "none") setPaneTab("context");
        else if (mode === "general") setPaneTab("files");
      },
    ),
  );
  const vaultAlert = () => vaultAttention(chat.provider);

  return (
    <div class="app">
      <TopBar />
      <SplitPane
        leftOpen={sidebarOpen()}
        left={<Sidebar />}
        leftWidth={sidebarWidth()}
        onLeftResize={setSidebarWidth}
        rightOpen={paneOpen()}
        right={<SidePane />}
        rightWidth={paneWidth()}
        rightWide={paneWide()}
        onRightResize={setPaneWidth}
      >
        <Conversation />
        <div class="dock">
          <TaskTray />
          <ApprovalCard />
          <Composer />
        </div>
      </SplitPane>
      <Show when={!sidebarOpen()}>
        <Button
          class="settings-fab"
          title={vaultAlert().reason || "Open Settings"}
          aria-label={vaultAlert().needed ? "Settings (needs attention)" : "Open Settings"}
          onClick={() => openSettings("providers")}
        >
          <SettingsIcon />
          <span>Settings</span>
          <Show when={vaultAlert().needed}>
            <Badge variant="solid" tone="attention" aria-hidden="true">
              !
            </Badge>
          </Show>
        </Button>
      </Show>
      <SettingsDialog open={settingsOpen()} onClose={closeSettings} />
      <NewSessionDialog open={newSessionOpen()} onClose={() => setNewSessionOpen(false)} />
      <WorkspaceDialog open={workspaceDialogOpen()} onClose={() => setWorkspaceDialogOpen(false)} />
      <RollbackDialog />
    </div>
  );
}
