import { createSignal, For, onMount, Show } from "solid-js";
import { desktopBridge, pickFolder } from "../desktop.ts";
import { addFolders, makePrimary } from "../lib/projects.ts";
import { folderName, typedFolders } from "../lib/workspace.ts";
import { removeProject, saveProject } from "../state/projects.ts";
import type { ProjectDraft } from "../state/ui.ts";
import { Button, Dialog, TextInput } from "../ui/index.ts";
import { FolderField, ProjectFolderRow } from "./FolderField.tsx";
import { FolderPlusIcon } from "./Icons.tsx";

/** Makes a project, or changes the name and the folders of one. */
export function ProjectDialog(props: { draft: ProjectDraft | undefined; onClose: () => void }) {
  return (
    <Dialog
      open={props.draft !== undefined}
      onClose={props.onClose}
      title={props.draft?.id === undefined ? "New project" : "Edit project"}
      size="md"
      class="new-session"
    >
      <Show when={props.draft} keyed>
        {(draft) => <ProjectForm draft={draft} onClose={props.onClose} />}
      </Show>
    </Dialog>
  );
}

/** What is in the dialog, made anew each time it opens. Nothing is saved before Save. */
function ProjectForm(props: { draft: ProjectDraft; onClose: () => void }) {
  let nameInput!: HTMLInputElement;
  const [name, setName] = createSignal(props.draft.name);
  const [folders, setFolders] = createSignal<string[]>([...props.draft.folders]);
  /** What is in the field for another folder, while it is open. */
  const [typed, setTyped] = createSignal<string[]>();
  const [removing, setRemoving] = createSignal(false);
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const bridge = desktopBridge();

  // Later, once the dialog is shown.
  onMount(() => queueMicrotask(() => nameInput.select()));

  const withTyped = () => addFolders(folders(), typedFolders(typed() ?? []));

  function take() {
    setFolders(withTyped());
    setTyped(undefined);
    setError("");
  }

  async function add() {
    if (!bridge) {
      setTyped([""]);
      return;
    }
    const folder = await pickFolder(bridge, folders()[0], setError);
    if (folder) setFolders(addFolders(folders(), [folder]));
  }

  async function finish(change: Promise<string | null>) {
    setBusy(true);
    const problem = await change;
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  function submit(e: SubmitEvent) {
    e.preventDefault();
    const { id, sessions } = props.draft;
    void finish(saveProject(id, { name: name().trim(), folders: withTyped(), sessions }));
  }

  return (
    <form class="stack" onSubmit={submit}>
      <label for="project-name">Name</label>
      <TextInput
        id="project-name"
        ref={nameInput}
        value={name()}
        placeholder={folders()[0] ? folderName(folders()[0] ?? "") : "What the project is called"}
        onInput={(e) => setName(e.currentTarget.value)}
      />
      <span class="label" id="project-folders">
        Folders
      </span>
      <ul class="plain project-folders" aria-labelledby="project-folders">
        <For each={folders()}>
          {(folder, i) => (
            <ProjectFolderRow path={folder} primary={i() === 0}>
              <Show when={i() > 0}>
                <Button
                  variant="ghost"
                  size="sm"
                  aria-label={`Set ${folderName(folder)} as the primary folder`}
                  onClick={() => setFolders(makePrimary(folders(), i()))}
                >
                  Set as primary
                </Button>
              </Show>
              <Button
                variant="ghost"
                size="sm"
                iconOnly
                aria-label={`Remove ${folderName(folder)}`}
                title="Remove from the project; the folder stays on disk"
                onClick={() => {
                  setFolders(folders().filter((_, j) => j !== i()));
                  setError("");
                }}
              >
                ×
              </Button>
            </ProjectFolderRow>
          )}
        </For>
        <Show when={typed() === undefined}>
          <li>
            <Button variant="ghost" class="project-add" onClick={add}>
              <FolderPlusIcon /> Add folder
            </Button>
          </li>
        </Show>
      </ul>
      <Show when={typed()}>
        {(value) => (
          <div class="stack project-typed">
            <FolderField
              id="project-folder"
              value={value()}
              placeholder="An absolute path, e.g. D:\work\project"
              taken={folders()}
              single
              onChange={setTyped}
              onError={setError}
              inputRef={(el) => queueMicrotask(() => el.focus())}
            />
            <div class="actions">
              <Button size="sm" disabled={typedFolders(value()).length === 0} onClick={take}>
                Add to the list
              </Button>
              <Button size="sm" variant="ghost" onClick={() => setTyped(undefined)}>
                Never mind
              </Button>
            </div>
          </div>
        )}
      </Show>
      <p class="muted">
        New sessions work in these folders and start in the primary one. Sessions already in the project get the folders
        you add, but keep the ones you remove and their own first folder.
      </p>
      <Show when={error()}>
        <p class="form-error" role="alert">
          {error()}
        </p>
      </Show>
      <Show
        when={!removing()}
        fallback={
          <div class="actions">
            <span class="muted project-remove-note">Its sessions and folders stay.</span>
            <Button onClick={() => setRemoving(false)}>Keep</Button>
            <Button
              variant="danger"
              disabled={busy()}
              onClick={() => props.draft.id !== undefined && void finish(removeProject(props.draft.id))}
            >
              Remove project
            </Button>
          </div>
        }
      >
        <div class="actions">
          <Show when={props.draft.id !== undefined}>
            <Button variant="danger" class="project-remove" onClick={() => setRemoving(true)}>
              Remove project…
            </Button>
          </Show>
          <Button onClick={props.onClose}>Cancel</Button>
          <Button type="submit" variant="primary" disabled={busy()}>
            {busy() ? "Saving…" : "Save"}
          </Button>
        </div>
      </Show>
    </form>
  );
}
