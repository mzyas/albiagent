import { createSignal, For, onMount, Show } from "solid-js";
import { typedFolders } from "../lib/workspace.ts";
import type { WorkspaceMode } from "../protocol.ts";
import { activeId, sessions, updateWorkspace } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog } from "../ui/index.ts";
import { FolderField } from "./FolderField.tsx";

const isUpgrade = () => chat.workspaceMode === "general";

/**
 * Attaches a workspace folder to a `none` session, or upgrades a `general` session to `coding` mode.
 */
export function WorkspaceDialog(props: { open: boolean; onClose: () => void }) {
  return (
    <Dialog
      open={props.open}
      onClose={props.onClose}
      title={isUpgrade() ? "Enable Coding mode" : "Attach workspace"}
      size="md"
      class="new-session"
    >
      <WorkspaceForm onClose={props.onClose} />
    </Dialog>
  );
}

/** What is in the dialog, made anew each time it opens. */
function WorkspaceForm(props: { onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [folders, setFolders] = createSignal<string[]>([sessions()?.cwd || ""]);
  const [mode, setMode] = createSignal<Extract<WorkspaceMode, "general" | "coding">>("general");
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);

  const running = () => chat.status === "running";

  // Later, once the dialog is shown.
  onMount(() => queueMicrotask(() => field?.select()));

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

    const chosen = typedFolders(folders());
    if (chosen.length === 0) {
      setError("Enter the folder the session should work in.");
      return;
    }
    setBusy(true);
    const problem = await updateWorkspace(id, { folders: chosen, workspaceMode: mode() });
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  return (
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
              value={folders()}
              placeholder="An absolute path, e.g. D:\work\notes"
              onChange={setFolders}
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
          {chat.roots.length > 1 ? "Current folders: " : "Current folder: "}
          <For each={chat.roots}>
            {(root, i) => (
              <>
                {i() > 0 && ", "}
                <code>{root.path}</code>
              </>
            )}
          </For>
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
  );
}
