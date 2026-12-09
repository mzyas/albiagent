import { Show } from "solid-js";
import { attention } from "../lib/vault.ts";
import { vault } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import { openSettings } from "../state/ui.ts";
import { Button } from "../ui/index.ts";
import { Logo } from "./Logo.tsx";

export function Welcome() {
  const needsSetup = () => {
    const s = vault();
    return s ? attention(s, chat.provider) : { needed: false, reason: "" };
  };
  return (
    <div class="welcome">
      <Logo size={40} />
      <h1>Albiagent</h1>
      <p>
        {chat.workspaceMode === "none"
          ? "Ask anything, brainstorm, or attach a workspace folder when you want Albiagent to read and save files."
          : chat.workspaceMode === "general"
            ? "Ask for drafts, analysis, or files. Albiagent can read and write files in the attached workspace."
            : "Ask for a change, a review, or an explanation. Albiagent reads and edits files in the workspace it was started in."}
      </p>
      <Show when={chat.ready && needsSetup().needed}>
        <div class="callout">
          <p>{needsSetup().reason}</p>
          <Button variant="primary" onClick={() => openSettings("providers")}>
            Open Settings
          </Button>
        </div>
      </Show>
    </div>
  );
}
