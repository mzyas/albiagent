import { createEffect, createMemo, createSignal, For, Index, type JSX, on, onMount, Show } from "solid-js";
import { desktopBridge, pickFolder } from "../desktop.ts";
import { workspaceKey } from "../lib/sessions.ts";
import { folderName, splitFolder } from "../lib/workspace.ts";
import { createFolderBrowser } from "../state/folders.ts";
import { sessions } from "../state/sessions.ts";
import { dataOf, errorOf } from "../state/workspace.ts";
import { Badge, Button, TextInput, type TextInputProps } from "../ui/index.ts";
import { FolderIcon } from "./Icons.tsx";

/**
 * The folders a session works in, one field for each: typed, taken from the ones used before, or found with "Browse…",
 * which opens the system's picker in the desktop app and a list of folders below the fields in a plain browser.
 */
export function FolderField(props: {
  id: string;
  /** What is in the fields. There is always at least one. */
  value: readonly string[];
  placeholder: string;
  /** Folders that are there already, for a field that adds to them. */
  taken?: readonly string[];
  /** There is only the one field: whoever shows it has a list of its own. */
  single?: boolean;
  onChange: (folders: string[]) => void;
  onError: (message: string) => void;
  /** The first field. */
  inputRef: (el: HTMLInputElement) => void;
}) {
  /** The field that a folder used before goes into: the one the user was in last. */
  const [active, setActive] = createSignal(0);
  /** The field that the list of folders is open for. */
  const [browsing, setBrowsing] = createSignal<{ field: number }>();
  // Only the desktop app's window has the picker.
  const bridge = desktopBridge();
  // A server that starts no sessions does not list folders either.
  const canBrowse = () => bridge !== undefined || sessions()?.canCreate === true;
  const adding = () => props.taken !== undefined;
  const several = () => props.value.length > 1;
  const fieldId = (i: number) => (i === 0 ? props.id : `${props.id}-${i + 1}`);
  const focusField = (i: number) => queueMicrotask(() => document.getElementById(fieldId(i))?.focus());
  const recent = () => {
    const chosen = new Set([...(props.taken ?? []), ...(several() ? props.value : [])].map(workspaceKey));
    return (sessions()?.workspaces ?? []).filter((w) => !chosen.has(workspaceKey(w))).slice(0, 6);
  };

  const fill = (i: number, path: string) => props.onChange(props.value.map((old, j) => (j === i ? path : old)));

  function choose(i: number, path: string) {
    fill(i, path);
    props.onError("");
  }

  function add() {
    const i = props.value.length;
    props.onChange([...props.value, ""]);
    setBrowsing(undefined);
    setActive(i);
    focusField(i);
  }

  function remove(i: number) {
    props.onChange(props.value.filter((_, j) => j !== i));
    props.onError("");
    setBrowsing(undefined);
    const next = Math.max(0, i - 1);
    setActive(next);
    focusField(next);
  }

  async function browse(i: number) {
    setActive(i);
    if (!bridge) {
      setBrowsing(browsing()?.field === i ? undefined : { field: i });
      return;
    }
    const folder = await pickFolder(bridge, props.value[i]?.trim() || undefined, props.onError);
    if (folder) choose(i, folder);
  }

  return (
    <>
      <label for={props.id}>{`${adding() ? "New" : "Workspace"} ${several() ? "folders" : "folder"}`}</label>
      <div class="stack">
        <Index each={props.value}>
          {(folder, i) => (
            <div class="path-row">
              <PathInput
                id={fieldId(i)}
                ref={(el) => i === 0 && props.inputRef(el)}
                aria-label={i === 0 ? undefined : `Workspace folder ${i + 1}`}
                list={`${props.id}-recent`}
                placeholder={props.placeholder}
                value={folder()}
                onFocus={() => setActive(i)}
                onInput={(e) => fill(i, e.currentTarget.value)}
              />
              <Show when={canBrowse()}>
                <Button aria-expanded={bridge ? undefined : browsing()?.field === i} onClick={() => browse(i)}>
                  Browse…
                </Button>
              </Show>
              <Show when={several()}>
                <Button
                  variant="ghost"
                  iconOnly
                  aria-label={`Remove folder ${i + 1}`}
                  title="Remove this folder"
                  onClick={() => remove(i)}
                >
                  ×
                </Button>
              </Show>
            </div>
          )}
        </Index>
      </div>
      <datalist id={`${props.id}-recent`}>
        <For each={recent()}>{(w) => <option value={w} />}</For>
      </datalist>
      {/* Opened anew for another field, because it starts at the folder in there. */}
      <Show when={browsing()} keyed>
        {(open) => (
          <FolderBrowserList startAt={props.value[open.field] ?? ""} onChoose={(path) => choose(open.field, path)} />
        )}
      </Show>
      <Show when={!props.single}>
        <div class="path-add">
          <Button size="sm" disabled={props.value.some((f) => !f.trim())} onClick={add}>
            {adding() ? "+ Another folder" : "+ Add folder"}
          </Button>
          <Show when={several() && !adding()}>
            <span class="muted">The agent works in all of these. You can add more later, but not remove any.</span>
          </Show>
        </div>
      </Show>
      <Show when={!browsing() && recent().length > 0}>
        <p class="muted">{several() ? `Used before (for folder ${active() + 1})` : "Used before"}</p>
        <ul class="plain recent">
          <For each={recent()}>
            {(w) => (
              <li>
                <Button variant="ghost" class="link-row" title={w} onClick={() => choose(active(), w)}>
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

/** A row in a list of a project's folders. The children are its buttons. */
export function ProjectFolderRow(props: { path: string; primary: boolean; children?: JSX.Element }) {
  return (
    <li class="project-folder" title={props.path}>
      <FolderIcon />
      <span class="name">{folderName(props.path)}</span>
      <span class="dir">{props.path}</span>
      <Show when={props.primary}>
        <Badge>Primary</Badge>
      </Show>
      {props.children}
    </li>
  );
}

/** A field for a path. One that is too long shows its end while nobody is typing in it: that is where paths differ. */
function PathInput(props: TextInputProps & { value: string; ref: (el: HTMLInputElement) => void }) {
  let input!: HTMLInputElement;
  // Later: the dialog may not be open yet, and a browser goes back to the start of a field that is left.
  const showEnd = () =>
    setTimeout(() => {
      if (document.activeElement !== input) input.scrollLeft = input.scrollWidth;
    });
  createEffect(on(() => props.value, showEnd));
  return (
    <TextInput
      {...props}
      class="path-field"
      title={props.value || undefined}
      ref={(el: HTMLInputElement) => {
        input = el;
        props.ref(el);
      }}
      onBlur={showEnd}
    />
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
