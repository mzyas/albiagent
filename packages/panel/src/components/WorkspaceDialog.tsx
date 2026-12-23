import { createEffect, createSignal, Show } from "solid-js";
import type { WorkspaceMode } from "../protocol.ts";
import { activeId, sessions, updateWorkspace } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog } from "../ui/index.ts";
import { FolderField } from "./FolderField.tsx";

/**
 * Attaches a workspace folder to a `none` session, or upgrades a `general` session to `coding` mode.
 */
export function WorkspaceDialog(props: { open: boolean; onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [cwd, setCwd] = createSignal("");
  const [mode, setMode] = createSignal<Extract<WorkspaceMode, "general" | "coding">>("general");
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);

  const isUpgrade = () => chat.workspaceMode === "general";
  const running = () => chat.status === "running";

  createEffect(() => {
    if (!props.open) return;
    setError("");
    if (chat.workspaceMode === "general") {
      setCwd(chat.cwd);
      setMode("coding");
    } else {
      setCwd(sessions()?.cwd || "");
      setMode("general");
      queueMicrotask(() => field?.select());
    }
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const id = activeId();
    if (!id) return;
    if (running()) {
      setError("Wait for the current turn to finish before changing the workspace.");
      return;
    }

    if (isUpgrade()) {
      setBusy(true);
      const problem = await updateWorkspace(id, { workspaceMode: "coding" });
      setBusy(false);
      if (problem) setError(problem);
      else props.onClose();
      return;
    }

    const folder = cwd().trim();
    if (!folder) {
      setError("Enter the folder the session should work in.");
      return;
    }
    setBusy(true);
    const problem = await updateWorkspace(id, { cwd: folder, workspaceMode: mode() });
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  return (
    <Dialog
      open={props.open}
      onClose={props.onClose}
      title={isUpgrade() ? "Enable Coding mode" : "Attach workspace"}
      size="md"
      class="new-session"
    >
      <form class="stack" onSubmit={submit}>
        <Show
          when={isUpgrade()}
          fallback={
            <>
              <div class="mode-field">
                <span class="field-label">Workspace type</span>
                <fieldset class="mode-pills" aria-label="Workspace type">
                  <Button
                    variant={mode() === "general" ? "primary" : "default"}
                    aria-pressed={mode() === "general"}
                    onClick={() => setMode("general")}
                  >
                    General
                  </Button>
                  <Button
                    variant={mode() === "coding" ? "primary" : "default"}
                    aria-pressed={mode() === "coding"}
                    onClick={() => setMode("coding")}
                  >
                    Coding
                  </Button>
                </fieldset>
              </div>
              <FolderField
                id="attach-workspace-cwd"
                value={cwd()}
                placeholder="An absolute path, e.g. D:\work\notes"
                onChange={setCwd}
                onError={setError}
                inputRef={(el) => {
                  field = el;
                }}
              />
              <p class="muted">
                {mode() === "general"
                  ? "General workspaces allow reading and writing files (Markdown, HTML, data) inside the folder, without terminal command execution."
                  : "Coding workspaces add shell command execution (run_command), asking before writing or running commands."}
              </p>
            </>
          }
        >
          <p class="muted">
            Current folder: <code>{chat.cwd}</code>
          </p>
          <p class="muted">
            Upgrading to Coding mode enables <code>run_command</code> in this workspace. Commands still require your
            approval before running, and workspace mode cannot be downgraded afterwards.
          </p>
        </Show>
        <Show when={running()}>
          <p class="warn">Wait for the current turn to finish before changing the workspace.</p>
        </Show>
        <Show when={error()}>
          <p class="form-error" role="alert">
            {error()}
          </p>
        </Show>
        <div class="actions">
          <Button type="submit" variant="primary" disabled={busy() || running()}>
            {busy() ? "Saving…" : isUpgrade() ? "Enable Coding mode" : "Attach workspace"}
          </Button>
          <Button onClick={props.onClose}>Cancel</Button>
        </div>
      </form>
    </Dialog>
  );
}
