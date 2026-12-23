import { createMemo, createSignal, For, onMount, Show } from "solid-js";
import { desktopBridge } from "../desktop.ts";
import { errorMessage } from "../lib/format.ts";
import { folderName, splitFolder } from "../lib/workspace.ts";
import { createFolderBrowser } from "../state/folders.ts";
import { sessions } from "../state/sessions.ts";
import { dataOf, errorOf } from "../state/workspace.ts";
import { Button, TextInput } from "../ui/index.ts";

/**
 * The folder a session works in: typed, taken from the ones used before, or found with "Browse…", which opens the
 * system's picker in the desktop app and a list of folders below the field in a plain browser.
 */
export function FolderField(props: {
  id: string;
  value: string;
  placeholder: string;
  onChange: (path: string) => void;
  onError: (message: string) => void;
  inputRef: (el: HTMLInputElement) => void;
}) {
  const [browsing, setBrowsing] = createSignal(false);
  // Only the desktop app's window has the picker.
  const bridge = desktopBridge();
  // A server that starts no sessions does not list folders either.
  const canBrowse = () => bridge !== undefined || sessions()?.canCreate === true;
  const recent = () => (sessions()?.workspaces ?? []).slice(0, 6);

  function choose(path: string) {
    props.onChange(path);
    props.onError("");
  }

  async function browse() {
    if (!bridge) {
      setBrowsing(!browsing());
      return;
    }
    try {
      const folder = await bridge.pickDirectory(props.value.trim() || undefined);
      if (folder) choose(folder);
    } catch (err) {
      props.onError(`The folder picker could not be opened (${errorMessage(err)}).`);
    }
  }

  return (
    <>
      <label for={props.id}>Workspace folder</label>
      <div class="path-row">
        <TextInput
          id={props.id}
          class="path-field"
          ref={props.inputRef}
          list={`${props.id}-recent`}
          placeholder={props.placeholder}
          value={props.value}
          onInput={(e) => props.onChange(e.currentTarget.value)}
        />
        <Show when={canBrowse()}>
          <Button aria-expanded={bridge ? undefined : browsing()} onClick={browse}>
            Browse…
          </Button>
        </Show>
      </div>
      <datalist id={`${props.id}-recent`}>
        <For each={recent()}>{(w) => <option value={w} />}</For>
      </datalist>
      <Show when={browsing()}>
        <FolderBrowserList startAt={props.value} onChoose={choose} />
      </Show>
      <Show when={!browsing() && recent().length > 0}>
        <p class="muted">Used before</p>
        <ul class="plain recent">
          <For each={recent()}>
            {(w) => (
              <li>
                <Button variant="ghost" class="link-row" title={w} onClick={() => choose(w)}>
                  <span class="name">{folderName(w)}</span>
                  <span class="dir">{w}</span>
                </Button>
              </li>
            )}
          </For>
        </ul>
      </Show>
    </>
  );
}

/** Folders to click through. The one that is open is the one chosen, so there is no second step to pick it. */
function FolderBrowserList(props: { startAt: string; onChoose: (path: string) => void }) {
  let box!: HTMLFieldSetElement;
  let rows!: HTMLUListElement;
  const browser = createFolderBrowser();
  const list = createMemo(() => dataOf(browser.folder()));
  const here = () => splitFolder(list()?.path ?? "");

  onMount(() => void browser.start(props.startAt));

  async function open(path?: string) {
    const opened = await browser.open(path);
    if (!opened) return;
    if (opened.path) props.onChoose(opened.path);
    rows.scrollTop = 0;
    // The row that was clicked is gone, or "Up" is disabled now, and the keyboard's place in the dialog with it.
    if (box.querySelector(":focus:enabled")) return;
    (rows.querySelector("button") ?? box.querySelector<HTMLElement>("button:enabled"))?.focus();
  }

  return (
    <fieldset
      ref={box}
      class="folder-browser"
      aria-label="Browse folders"
      aria-busy={browser.folder().state === "loading"}
    >
      <div class="folder-browser-head">
        <Button size="sm" disabled={!list()?.path} onClick={() => open(list()?.parent)}>
          Up
        </Button>
        <span class="path" role="status" title={list()?.path}>
          <span class="dir">{here().dir}</span>
          <span class="name">{here().name || "Choose where to start"}</span>
        </span>
      </div>
      <ul ref={rows} class="plain folder-rows">
        <For each={list()?.folders}>
          {(f) => (
            <li>
              {/* The second click of a double-click would land on a folder inside the one the first has opened. */}
              <Button variant="ghost" class="link-row" title={f.path} onClick={(e) => e.detail < 2 && open(f.path)}>
                <span class="name">{f.name}</span>
                <Show when={!list()?.path && f.name !== f.path}>
                  <span class="dir">{f.path}</span>
                </Show>
              </Button>
            </li>
          )}
        </For>
      </ul>
      <Show when={list()?.folders.length === 0}>
        <p class="muted">There are no folders in here.</p>
      </Show>
      <Show when={list()?.truncated}>
        <p class="muted">Only the first {list()?.folders.length} folders are listed. Type the path of any other.</p>
      </Show>
      <Show when={errorOf(browser.folder())}>
        <p class="form-error" role="alert">
          {errorOf(browser.folder())}
        </p>
      </Show>
    </fieldset>
  );
}
