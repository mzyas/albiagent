import { createSignal, onMount, Show } from "solid-js";
import { typedFolders } from "../lib/workspace.ts";
import type { WorkspaceMode } from "../protocol.ts";
import { sessions, startSession } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog } from "../ui/index.ts";
import { FolderField } from "./FolderField.tsx";

/**
 * Starts a session with no workspace or in a workspace folder (General or Coding mode).
 */
export function NewSessionDialog(props: { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={props.open} onClose={props.onClose} title="New session" size="md" class="new-session">
      <NewSessionForm onClose={props.onClose} />
    </Dialog>
  );
}

/** What is in the dialog, made anew each time it opens: the defaults are those of that moment. */
function NewSessionForm(props: { onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [mode, setMode] = createSignal<WorkspaceMode>(
    chat.ready && chat.workspaceMode
      ? chat.workspaceMode
      : (sessions()?.defaultWorkspaceMode ?? (sessions()?.cwd ? "coding" : "none")),
  );
  const [folders, setFolders] = createSignal<string[]>(
    chat.roots.length > 0 ? chat.roots.map((r) => r.path) : [sessions()?.cwd || sessions()?.workspaces[0] || ""],
  );
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);

  const where = () => (folders().length > 1 ? "these folders" : "this folder");

  // Later, once the dialog is shown.
  onMount(() => queueMicrotask(() => field?.select()));

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const chosenMode = mode();
    if (chosenMode === "none") {
      setBusy(true);
      const problem = await startSession({ workspaceMode: "none", provider: chat.provider || undefined });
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
    // The new session starts on the provider in use now, with that provider's default model.
    const problem = await startSession({
      folders: chosen,
      workspaceMode: chosenMode,
      provider: chat.provider || undefined,
    });
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  return (
    <form class="stack" onSubmit={submit}>
      <div class="mode-field">
        <span class="field-label">Workspace mode</span>
        <fieldset class="mode-pills" aria-label="Workspace mode">
          <Button
            variant={mode() === "none" ? "primary" : "default"}
            aria-pressed={mode() === "none"}
            onClick={() => {
              setMode("none");
              setError("");
            }}
          >
            No workspace
          </Button>
          <Button
            variant={mode() === "general" ? "primary" : "default"}
            aria-pressed={mode() === "general"}
            onClick={() => {
              setMode("general");
              setError("");
              queueMicrotask(() => field?.select());
            }}
          >
            General
          </Button>
          <Button
            variant={mode() === "coding" ? "primary" : "default"}
            aria-pressed={mode() === "coding"}
            onClick={() => {
              setMode("coding");
              setError("");
              queueMicrotask(() => field?.select());
            }}
          >
            Coding
          </Button>
        </fieldset>
      </div>
      <Show
        when={mode() !== "none"}
        fallback={
          <p class="muted">
            Starts as a general-purpose assistant with no local folder access. You can attach a workspace folder later
            at any time.
          </p>
        }
      >
        <FolderField
          id="new-session-cwd"
          value={folders()}
          placeholder="An absolute path, e.g. D:\work\project"
          onChange={setFolders}
          onError={setError}
          inputRef={(el) => {
            field = el;
          }}
        />
        <p class="muted">
          {mode() === "general"
            ? `General workspace: read and save files (Markdown, HTML, data) inside ${where()}; no shell execution.`
            : "Coding workspace: reads without asking, and asks before writing files or running shell commands."}
        </p>
      </Show>
      <Show when={error()}>
        <p class="form-error" role="alert">
          {error()}
        </p>
      </Show>
      <div class="actions">
        <Button type="submit" variant="primary" disabled={busy()}>
          {busy() ? "Starting…" : "Start session"}
        </Button>
        <Button onClick={props.onClose}>Cancel</Button>
      </div>
    </form>
  );
}
