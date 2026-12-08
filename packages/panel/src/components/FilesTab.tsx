import { createEffect, createSignal, For, Match, on, Show, Switch } from "solid-js";
import { formatBytes, previewKind, splitPath } from "../lib/workspace.ts";
import { chat } from "../state/store.ts";
import {
  dataOf,
  errorOf,
  fileList,
  fileQuery,
  openFile,
  openFileInBrowser,
  preview,
  previewPath,
  searchFiles,
} from "../state/workspace.ts";
import { Button, TextInput } from "../ui/index.ts";
import { Markdown } from "./Markdown.tsx";

function FileList() {
  createEffect(() => {
    if (chat.cwd && fileList().state === "idle") searchFiles(fileQuery(), 0);
  });
  const list = () => dataOf(fileList());
  return (
    <>
      <div class="pane-row">
        <TextInput
          type="search"
          class="grow"
          placeholder="Find a file…"
          aria-label="Find a file"
          value={fileQuery()}
          onInput={(e) => searchFiles(e.currentTarget.value)}
        />
      </div>
      <Show when={errorOf(fileList())}>
        {(message) => (
          <p class="form-error" role="alert">
            {message()}
          </p>
        )}
      </Show>
      <Show when={list()} fallback={<p class="muted pane-empty">{fileList().state === "loading" ? "Loading…" : ""}</p>}>
        {(l) => (
          <Show
            when={l().files.length > 0}
            fallback={
              <p class="muted pane-empty">
                {chat.cwd ? "No file matches." : "Attach a workspace folder to browse files."}
              </p>
            }
          >
            <ul class="file-list" aria-label="Files">
              <For each={l().files}>
                {(path) => (
                  <li>
                    <Button variant="ghost" class="file-row" onClick={() => void openFile(path)}>
                      <span class="file-path">
                        <span class="dir">{splitPath(path).dir}</span>
                        <span class="name">{splitPath(path).name}</span>
                      </span>
                    </Button>
                  </li>
                )}
              </For>
            </ul>
            <p class="muted">
              {l().files.length < l().total
                ? `Showing ${l().files.length} of ${l().total} files. Type to narrow it down.`
                : `${l().total} files`}
            </p>
          </Show>
        )}
      </Show>
    </>
  );
}

function FilePreview() {
  const [viewMode, setViewMode] = createSignal<"preview" | "source">("preview");
  const [opening, setOpening] = createSignal(false);
  const [openErr, setOpenErr] = createSignal("");
  const kind = () => previewKind(previewPath() ?? "");

  createEffect(
    on(previewPath, () => {
      setViewMode("preview");
      setOpenErr("");
    }),
  );

  async function launchInBrowser() {
    const path = previewPath();
    if (!path || opening()) return;
    setOpening(true);
    setOpenErr("");
    const err = await openFileInBrowser(path);
    setOpening(false);
    if (err) setOpenErr(err);
  }

  return (
    <>
      <div class="pane-row">
        <Button variant="ghost" onClick={() => void openFile(null)}>
          ← Files
        </Button>
        <div class="file-preview-actions">
          <Show when={kind() !== "text" && dataOf(preview()) && !dataOf(preview())?.binary}>
            <fieldset class="mode-pills" aria-label="File view mode">
              <Button
                size="sm"
                variant={viewMode() === "preview" ? "primary" : "ghost"}
                aria-pressed={viewMode() === "preview"}
                onClick={() => setViewMode("preview")}
              >
                Preview
              </Button>
              <Button
                size="sm"
                variant={viewMode() === "source" ? "primary" : "ghost"}
                aria-pressed={viewMode() === "source"}
                onClick={() => setViewMode("source")}
              >
                Source
              </Button>
            </fieldset>
          </Show>
          <Show when={kind() === "html" && dataOf(preview()) && !dataOf(preview())?.binary}>
            <Button size="sm" variant="default" disabled={opening()} onClick={() => void launchInBrowser()}>
              {opening() ? "Opening…" : "Open in browser"}
            </Button>
          </Show>
          <Show when={dataOf(preview())}>{(p) => <span class="muted">{formatBytes(p().size)}</span>}</Show>
        </div>
      </div>
      <p class="detail-path">{previewPath()}</p>
      <Show when={openErr()}>
        {(message) => (
          <p class="form-error" role="alert">
            {message()}
          </p>
        )}
      </Show>
      <Show when={errorOf(preview())}>
        {(message) => (
          <p class="form-error" role="alert">
            {message()}
          </p>
        )}
      </Show>
      <Show when={dataOf(preview())} fallback={<p class="muted">{preview().state === "loading" ? "Loading…" : ""}</p>}>
        {(p) => (
          <Show when={!p().binary} fallback={<p class="muted">This is a binary file, so it is not shown.</p>}>
            <Switch
              fallback={
                <>
                  <pre class="file-view">{p().content}</pre>
                  <Show when={p().truncated}>
                    <p class="muted">The file is long; only the first part is shown.</p>
                  </Show>
                </>
              }
            >
              <Match when={kind() === "markdown" && viewMode() === "preview"}>
                <div class="file-preview-md">
                  <Markdown text={p().content} />
                </div>
                <Show when={p().truncated}>
                  <p class="muted">The file is long; only the first part is shown.</p>
                </Show>
              </Match>
              <Match when={kind() === "html" && viewMode() === "preview"}>
                <Show when={p().truncated}>
                  <p class="warn">
                    The HTML file was truncated for inline preview; click “Open in browser” to inspect the full page.
                  </p>
                </Show>
                <iframe
                  class="html-preview-frame"
                  title={previewPath() ?? "HTML preview"}
                  sandbox="allow-scripts"
                  referrerpolicy="no-referrer"
                  srcdoc={p().content}
                />
              </Match>
            </Switch>
          </Show>
        )}
      </Show>
    </>
  );
}

export function FilesTab() {
  return (
    <Show when={previewPath() !== null} fallback={<FileList />}>
      <FilePreview />
    </Show>
  );
}
