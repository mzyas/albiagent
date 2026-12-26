import { createSignal, For, Match, onMount, Show, Switch } from "solid-js";
import { typedFolders } from "../lib/workspace.ts";
import type { UpdateWorkspaceBody, WorkspaceMode } from "../protocol.ts";
import { activeId, defaultFolders, updateWorkspace } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import type { WorkspaceTask } from "../state/ui.ts";
import { Button, Dialog } from "../ui/index.ts";
import { FolderField } from "./FolderField.tsx";

const TITLE: Record<WorkspaceTask, string> = {
  attach: "Attach workspace",
  add: "Add folder",
  upgrade: "Enable Coding mode",
};

/**
 * Attaches a workspace folder to a `none` session, adds folders to one that has some, or upgrades a `general` session to
 * `coding` mode.
 */
export function WorkspaceDialog(props: { task: WorkspaceTask | undefined; onClose: () => void }) {
  const title = () => TITLE[props.task ?? "attach"];
  return (
    <Dialog open={props.task !== undefined} onClose={props.onClose} title={title()} size="md" class="new-session">
      <Show when={props.task} keyed>
        {(task) => <WorkspaceForm task={task} onClose={props.onClose} />}
      </Show>
    </Dialog>
  );
}

/** What is in the dialog, made anew each time it opens. */
function WorkspaceForm(props: { task: WorkspaceTask; onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [folders, setFolders] = createSignal<string[]>(props.task === "add" ? [""] : defaultFolders());
  const [mode, setMode] = createSignal<Extract<WorkspaceMode, "general" | "coding">>("general");
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);

  const running = () => chat.status === "running";
  const current = () => chat.roots.map((r) => r.path);

  // Later, once the dialog is shown.
  onMount(() => queueMicrotask(() => field?.select()));

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const id = activeId();
    // Opened from the menu of another session, the dialog is there before that session's folders are.
    if (!id || !chat.ready) return;
    if (running()) {
      setError("Wait for the current turn to finish before changing the workspace.");
      return;
    }

    const chosen = typedFolders(folders());
    if (props.task !== "upgrade" && chosen.length === 0) {
      setError("Enter the folder the session should work in.");
      return;
    }
    const bodies: Record<WorkspaceTask, UpdateWorkspaceBody> = {
      attach: { workspaceMode: mode(), folders: chosen },
      add: { workspaceMode: chat.workspaceMode, folders: [...current(), ...chosen] },
      upgrade: { workspaceMode: "coding" },
    };
    setBusy(true);
    const problem = await updateWorkspace(id, bodies[props.task]);
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  const FolderFields = () => (
    <FolderField
      id="attach-workspace-cwd"
      value={folders()}
      placeholder="An absolute path, e.g. D:\work\notes"
      taken={props.task === "add" ? current() : undefined}
      onChange={setFolders}
      onError={setError}
      inputRef={(el) => {
        field = el;
      }}
    />
  );
  const CurrentFolders = () => (
    <p class="muted current-folders">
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
  );

  return (
    <form class="stack" onSubmit={submit}>
      <Switch>
        <Match when={props.task === "attach"}>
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
          <FolderFields />
          <p class="muted">
            {mode() === "general"
              ? "General workspaces allow reading and writing files (Markdown, HTML, data) inside the folder, without terminal command execution."
              : "Coding workspaces add shell command execution (run_command), asking before writing or running commands."}
          </p>
        </Match>
        <Match when={props.task === "add"}>
          <CurrentFolders />
          <FolderFields />
          <p class="muted">
            The agent goes on in all of these folders, and names files by folder from then on. What you allowed for this
            session is asked again. A folder can't be removed later.
          </p>
        </Match>
        <Match when={props.task === "upgrade"}>
          <CurrentFolders />
          <p class="muted">
            Upgrading to Coding mode enables <code>run_command</code> in this workspace. Commands still require your
            approval before running, and workspace mode cannot be downgraded afterwards.
          </p>
        </Match>
      </Switch>
      <Show when={running()}>
        <p class="warn">Wait for the current turn to finish before changing the workspace.</p>
      </Show>
      <Show when={error()}>
        <p class="form-error" role="alert">
          {error()}
        </p>
      </Show>
      <div class="actions">
        <Button type="submit" variant="primary" disabled={busy() || running() || !chat.ready}>
          {busy() ? "Saving…" : TITLE[props.task]}
        </Button>
        <Button onClick={props.onClose}>Cancel</Button>
      </div>
    </form>
  );
}
