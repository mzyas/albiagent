import { createEffect, createSignal, For, Show } from "solid-js";
import { desktopBridge } from "../desktop.ts";
import { errorMessage } from "../lib/format.ts";
import { folderName } from "../lib/workspace.ts";
import { sessions, startSession } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog, TextInput } from "../ui/index.ts";

/**
 * Starts a session in a workspace: one used before (a click), any absolute path (typed), or, in the
 * desktop app, a folder from the system's picker. The server checks that it is a real folder. A plain
 * browser has no folder browser: a web page can't be handed the file system.
 */
export function NewSessionDialog(props: { open: boolean; onClose: () => void }) {
  let field: HTMLInputElement | undefined;
  const [cwd, setCwd] = createSignal("");
  const [error, setError] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  // Only the desktop app's window has the picker.
  const bridge = desktopBridge();

  async function browse() {
    if (!bridge) return;
    try {
      const folder = await bridge.pickDirectory(cwd().trim() || undefined);
      if (folder) {
        setCwd(folder);
        setError("");
      }
    } catch (err) {
      setError(`The folder picker could not be opened (${errorMessage(err)}).`);
    }
  }

  const recent = () => (sessions()?.workspaces ?? []).slice(0, 6);

  createEffect(() => {
    if (!props.open) return;
    // It starts where the session being looked at works: the likeliest wish.
    setCwd(chat.cwd || sessions()?.cwd || "");
    setError("");
    queueMicrotask(() => field?.select());
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const folder = cwd().trim();
    if (!folder) {
      setError("Enter the folder the session should work in.");
      return;
    }
    setBusy(true);
    // The new session starts on the provider in use now, with that provider's default model.
    const problem = await startSession({ cwd: folder, provider: chat.provider || undefined });
    setBusy(false);
    if (problem) setError(problem);
    else props.onClose();
  }

  return (
    <Dialog open={props.open} onClose={props.onClose} title="New session" size="md" class="new-session">
      <form class="stack" onSubmit={submit}>
        <label for="new-session-cwd">Workspace folder</label>
        <div class="path-row">
          <TextInput
            id="new-session-cwd"
            class="path-field"
            ref={(el) => {
              field = el;
            }}
            list="new-session-recent"
            placeholder="An absolute path, e.g. D:\work\project"
            value={cwd()}
            onInput={(e) => setCwd(e.currentTarget.value)}
          />
          <Show when={bridge}>
            <Button onClick={browse}>Browse…</Button>
          </Show>
        </div>
        <datalist id="new-session-recent">
          <For each={recent()}>{(w) => <option value={w} />}</For>
        </datalist>
        <Show when={recent().length > 0}>
          <p class="muted">Used before</p>
          <ul class="plain recent">
            <For each={recent()}>
              {(w) => (
                <li>
                  <Button variant="ghost" class="link-row" title={w} onClick={() => setCwd(w)}>
                    <span class="name">{folderName(w)}</span>
                    <span class="dir">{w}</span>
                  </Button>
                </li>
              )}
            </For>
          </ul>
        </Show>
        <p class="muted">The agent can read here without asking, and asks before it writes or runs anything.</p>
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
