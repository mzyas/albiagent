import { createEffect, createSignal, Show } from "solid-js";
import type { WorkspaceMode } from "../protocol.ts";
import { sessions, startSession } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog } from "../ui/index.ts";
import { FolderField } from "./FolderField.tsx";

/**
 * Starts a session with no workspace or in a workspace folder (General or Coding mode).
 */
export function NewSessionDialog(props: { open: boolean; onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [mode, setMode] = createSignal<WorkspaceMode>("none");
  const [cwd, setCwd] = createSignal("");
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);

  createEffect(() => {
    if (!props.open) return;
    const defaultMode: WorkspaceMode =
      chat.ready && chat.workspaceMode
        ? chat.workspaceMode
        : (sessions()?.defaultWorkspaceMode ?? (sessions()?.cwd ? "coding" : "none"));
    setMode(defaultMode);
    setCwd(chat.cwd || sessions()?.cwd || sessions()?.workspaces[0] || "");
    setError("");
    if (defaultMode !== "none") {
      queueMicrotask(() => field?.select());
    }
  });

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

    const folder = cwd().trim();
    if (!folder) {
      setError("Enter the folder the session should work in.");
      return;
    }
    setBusy(true);
    // The new session starts on the provider in use now, with that provider's default model.
    const problem = await startSession({
      cwd: folder,
      workspaceMode: chosenMode,
      provider: chat.provider || undefined,
    });
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  return (
    <Dialog open={props.open} onClose={props.onClose} title="New session" size="md" class="new-session">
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
            value={cwd()}
            placeholder="An absolute path, e.g. D:\work\project"
            onChange={setCwd}
            onError={setError}
            inputRef={(el) => {
              field = el;
            }}
          />
          <p class="muted">
            {mode() === "general"
              ? "General workspace: read and save files (Markdown, HTML, data) inside this folder; no shell execution."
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
    </Dialog>
  );
}
