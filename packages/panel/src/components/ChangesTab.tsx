import { For, Index, Show } from "solid-js";
import {
  changesSummary,
  noChangesReason,
  pathInFolder,
  STATUS_LABEL,
  STATUS_LETTER,
  splitPath,
} from "../lib/workspace.ts";
import type { ChangedFile, FolderChanges } from "../protocol.ts";
import { changes, dataOf, diff, errorOf, refreshChanges, selectChange, selectedChange } from "../state/workspace.ts";
import { Button } from "../ui/index.ts";
import { DiffView } from "./DiffView.tsx";

/** `folder` is the name in the heading above the row, if there is one: it is not said again in the row. */
function FileRow(props: { file: ChangedFile; folder?: string }) {
  const shown = (path: string) => (props.folder === undefined ? path : pathInFolder(path, props.folder));
  const parts = () => splitPath(shown(props.file.path));
  return (
    <li>
      <Button variant="ghost" class="file-row" onClick={() => selectChange(props.file)}>
        <span class="status" data-status={props.file.status} title={STATUS_LABEL[props.file.status]}>
          {STATUS_LETTER[props.file.status]}
        </span>
        <span class="file-path">
          <span class="dir">{parts().dir}</span>
          <span class="name">{parts().name}</span>
          <Show when={props.file.from}>{(from) => <span class="from"> ← {shown(from())}</span>}</Show>
        </span>
      </Button>
    </li>
  );
}

function ChangeList() {
  const folders = () => dataOf(changes())?.folders ?? [];
  const several = () => folders().length > 1;
  /** With several folders, each has a heading with its own. */
  const summary = () => (several() ? "" : folders().map(changesSummary)[0]);
  return (
    <>
      <div class="pane-row">
        <span class="muted">{summary()}</span>
        <Button variant="ghost" onClick={() => void refreshChanges()} disabled={changes().state === "loading"}>
          Refresh
        </Button>
      </div>
      <Show when={errorOf(changes())}>
        {(message) => (
          <p class="form-error" role="alert">
            {message()}
          </p>
        )}
      </Show>
      <Show
        when={dataOf(changes())}
        fallback={<p class="muted pane-empty">{changes().state === "loading" ? "Loading…" : ""}</p>}
      >
        <Index
          each={folders()}
          fallback={<p class="muted pane-empty">Attach a workspace folder to view files and changes.</p>}
        >
          {(folder) => (
            <Show when={several()} fallback={<Files changes={folder()} />}>
              <section class="folder-changes" aria-label={folder().name}>
                <h3>
                  {folder().name} <span class="muted">{changesSummary(folder())}</span>
                </h3>
                <Files changes={folder()} folder={folder().name} />
              </section>
            </Show>
          )}
        </Index>
      </Show>
    </>
  );
}

function Files(props: { changes: FolderChanges; folder?: string }) {
  return (
    <Show
      when={props.changes.files.length > 0}
      fallback={<p class="muted pane-empty">{noChangesReason(props.changes)}</p>}
    >
      <ul class="file-list" aria-label={props.folder ? `Changed files in ${props.folder}` : "Changed files"}>
        <For each={props.changes.files}>{(file) => <FileRow file={file} folder={props.folder} />}</For>
      </ul>
      <Show when={props.changes.truncated}>
        <p class="muted">More files changed than are listed.</p>
      </Show>
    </Show>
  );
}

function ChangeDetail(props: { file: ChangedFile }) {
  return (
    <>
      <div class="pane-row">
        <Button variant="ghost" onClick={() => selectChange(null)}>
          ← Changes
        </Button>
        <span class="status" data-status={props.file.status}>
          {STATUS_LABEL[props.file.status]}
        </span>
      </div>
      <p class="detail-path">{props.file.path}</p>
      <Show when={errorOf(diff())}>
        {(message) => (
          <p class="form-error" role="alert">
            {message()}
          </p>
        )}
      </Show>
      <Show when={dataOf(diff())} fallback={<p class="muted">{diff().state === "loading" ? "Loading…" : ""}</p>}>
        {(d) => (
          <Show when={d().diff.trim() !== ""} fallback={<p class="muted">No changes in this file any more.</p>}>
            <DiffView text={d().diff} truncated={d().truncated} />
          </Show>
        )}
      </Show>
    </>
  );
}

export function ChangesTab() {
  return (
    <Show when={selectedChange()} fallback={<ChangeList />}>
      {(file) => <ChangeDetail file={file()} />}
    </Show>
  );
}
