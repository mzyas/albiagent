import { createEffect } from "solid-js";
import { ApprovalCard } from "./components/ApprovalCard.tsx";
import { Composer } from "./components/Composer.tsx";
import { Conversation } from "./components/Conversation.tsx";
import { KeysDialog } from "./components/KeysDialog.tsx";
import { NewSessionDialog } from "./components/NewSessionDialog.tsx";
import { RollbackDialog } from "./components/RollbackDialog.tsx";
import { Sidebar } from "./components/Sidebar.tsx";
import { SidePane } from "./components/SidePane.tsx";
import { TaskTray } from "./components/TaskTray.tsx";
import { TopBar } from "./components/TopBar.tsx";
import { WorkspaceDialog } from "./components/WorkspaceDialog.tsx";
import { waitingCount } from "./lib/sessions.ts";
import { sessions } from "./state/sessions.ts";
import {
  keysOpen,
  newSessionOpen,
  paneOpen,
  paneWide,
  paneWidth,
  setKeysOpen,
  setNewSessionOpen,
  setPaneWidth,
  setSidebarWidth,
  setWorkspaceDialogOpen,
  sidebarOpen,
  sidebarWidth,
  workspaceDialogOpen,
} from "./state/ui.ts";
import { SplitPane } from "./ui/index.ts";

export function App() {
  // A session in the background that needs an answer shows in the tab's title.
  createEffect(() => {
    const waiting = waitingCount(sessions()?.sessions ?? []);
    document.title = waiting > 0 ? `(${waiting}) Albiagent: needs your answer` : "Albiagent";
  });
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
      <KeysDialog open={keysOpen()} onClose={() => setKeysOpen(false)} />
      <NewSessionDialog open={newSessionOpen()} onClose={() => setNewSessionOpen(false)} />
      <WorkspaceDialog open={workspaceDialogOpen()} onClose={() => setWorkspaceDialogOpen(false)} />
      <RollbackDialog />
    </div>
  );
}
