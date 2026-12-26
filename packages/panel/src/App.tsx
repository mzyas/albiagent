import { createEffect, Show } from "solid-js";
import { ApprovalCard } from "./components/ApprovalCard.tsx";
import { Composer } from "./components/Composer.tsx";
import { Conversation } from "./components/Conversation.tsx";
import { ConversationHeader } from "./components/ConversationHeader.tsx";
import { NewSessionDialog } from "./components/NewSessionDialog.tsx";
import { ProjectDialog } from "./components/ProjectDialog.tsx";
import { RollbackDialog } from "./components/RollbackDialog.tsx";
import { RunPhase } from "./components/RunPhase.tsx";
import { SettingsDialog } from "./components/SettingsDialog.tsx";
import { SettingsIcon } from "./components/SettingsIcon.tsx";
import { Sidebar } from "./components/Sidebar.tsx";
import { SidePane } from "./components/SidePane.tsx";
import { TaskTray } from "./components/TaskTray.tsx";
import { WorkspaceDialog } from "./components/WorkspaceDialog.tsx";
import { waitingCount } from "./lib/sessions.ts";
import { followHomeTab } from "./state/homeTab.ts";
import { vaultAttention } from "./state/secrets.ts";
import { sessions } from "./state/sessions.ts";
import { chat } from "./state/store.ts";
import {
  closeSettings,
  isNarrow,
  newSession,
  openSettings,
  paneOpen,
  paneWide,
  paneWidth,
  projectDraft,
  setNewSession,
  setPaneTab,
  setPaneWidth,
  setProjectDraft,
  setSidebarWidth,
  settingsOpen,
  setWorkspaceTask,
  sidebarOpen,
  sidebarWidth,
  workspaceTask,
} from "./state/ui.ts";
import { Badge, Button, SplitPane } from "./ui/index.ts";

export function App() {
  // A session in the background that needs an answer shows in the tab's title.
  createEffect(() => {
    const waiting = waitingCount(sessions()?.sessions ?? []);
    document.title = waiting > 0 ? `(${waiting}) Albiagent: needs your answer` : "Albiagent";
  });
  followHomeTab(chat, setPaneTab);
  const vaultAlert = () => vaultAttention(chat.provider);
  // The floating Settings button, while the sidebar with its own is closed. Not on a narrow window, where it would
  // lie over the composer: the sessions button carries the alert there (see ConversationHeader).
  const settingsFab = () => !sidebarOpen() && !isNarrow();

  return (
    <div class="app" data-settings-fab={settingsFab() ? "true" : undefined}>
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
        <div class="conversation-column">
          <ConversationHeader />
          <Conversation />
        </div>
        <div class="dock">
          <RunPhase />
          <TaskTray />
          <ApprovalCard />
          <Composer />
        </div>
      </SplitPane>
      <Show when={settingsFab()}>
        <Button
          iconOnly
          class="settings-fab"
          title={vaultAlert().reason || "Settings"}
          aria-label={vaultAlert().needed ? "Settings (needs attention)" : "Open Settings"}
          onClick={() => openSettings("providers")}
        >
          <SettingsIcon />
          <Show when={vaultAlert().needed}>
            <Badge variant="solid" tone="attention" class="settings-fab-alert" aria-hidden="true">
              !
            </Badge>
          </Show>
        </Button>
      </Show>
      <SettingsDialog open={settingsOpen()} onClose={closeSettings} />
      <NewSessionDialog request={newSession()} onClose={() => setNewSession(undefined)} />
      <ProjectDialog draft={projectDraft()} onClose={() => setProjectDraft(undefined)} />
      <WorkspaceDialog task={workspaceTask()} onClose={() => setWorkspaceTask(undefined)} />
      <RollbackDialog />
    </div>
  );
}
