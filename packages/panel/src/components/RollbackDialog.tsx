import { createEffect, createSignal, For, Show } from "solid-js";
import { errorMessage } from "../lib/format.ts";
import type { RollbackPreview, RollbackScope } from "../protocol.ts";
import { activeId } from "../state/sessions.ts";
import { chat, pushLocalError, pushLocalNotice } from "../state/store.ts";
import { applyRollback, closeRollbackDialog, previewRollback, rollbackDialogTarget } from "../state/timeline.ts";
import { requestComposerText } from "../state/ui.ts";
import { dataOf, errorOf, type Remote } from "../state/workspace.ts";
import { Badge, Button, Checkbox, Dialog } from "../ui/index.ts";

function actionTone(action: "restore" | "recreate" | "delete"): "attention" | "working" | "danger" {
  switch (action) {
    case "delete":
      return "danger";
    case "recreate":
      return "working";
    default:
      return "attention";
  }
}

/** Confirms reverting conversation timeline and/or workspace files with live dry-run preview. */
export function RollbackDialog() {
  const target = rollbackDialogTarget;
  const [scope, setScope] = createSignal<RollbackScope>("both");
  const [putBackInComposer, setPutBackInComposer] = createSignal(false);
  const [preview, setPreview] = createSignal<Remote<RollbackPreview>>({ state: "idle" });
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal("");

  let previewSeq = 0;

  createEffect(() => {
    const t = target();
    if (!t) return;
    setError("");
    setBusy(false);
    setPutBackInComposer(false);
    setScope(chat.workspaceMode === "none" ? "conversation" : "both");
  });

  createEffect(() => {
    const t = target();
    const sid = activeId();
    const curScope = scope();
    if (!t || !sid) return;

    const seq = ++previewSeq;
    setPreview((prev) => ({ state: "loading", data: prev.state === "idle" ? undefined : prev.data }));
    void previewRollback(sid, {
      targetId: t.targetId,
      mode: t.defaultMode,
      scope: curScope,
    }).then(
      (data) => {
        if (seq !== previewSeq) return;
        setPreview({ state: "ready", data });
        if (!data.workspaceAvailable && scope() !== "conversation") {
          setScope("conversation");
        }
      },
      (err) => {
        if (seq !== previewSeq) return;
        setPreview({ state: "error", error: errorMessage(err) });
      },
    );
  });

  const previewData = () => dataOf(preview());
  const previewError = () => errorOf(preview());
  const workspaceReady = () => chat.workspaceMode !== "none" && previewData()?.workspaceAvailable !== false;
  const running = () => chat.status === "running";

  async function confirmRollback(e: SubmitEvent) {
    e.preventDefault();
    const t = target();
    const sid = activeId();
    if (!t || !sid || busy() || running()) return;
    setBusy(true);
    setError("");
    try {
      const res = await applyRollback(sid, {
        targetId: t.targetId,
        mode: t.defaultMode,
        scope: scope(),
      });
      const textToRestore = putBackInComposer() ? t.userTextToRestore : undefined;
      closeRollbackDialog();
      if (textToRestore) requestComposerText(textToRestore);
      if (res.warnings && res.warnings.length > 0 && scope() !== "conversation") {
        pushLocalNotice(res.warnings.join(" "));
      }
    } catch (err) {
      const msg = errorMessage(err);
      setError(msg);
      pushLocalError(msg);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={target() !== null}
      onClose={closeRollbackDialog}
      title="Roll back conversation & workspace"
      size="md"
      class="new-session"
    >
      <form class="stack" onSubmit={confirmRollback}>
        <Show when={target()?.previewText}>
          {(txt) => (
            <p class="muted">
              Target ({target()?.defaultMode === "before" ? "before turn" : "after turn"}): <strong>{txt()}</strong>
            </p>
          )}
        </Show>

        <div class="mode-field">
          <span class="field-label">Rollback scope</span>
          <fieldset class="mode-pills" aria-label="Rollback scope">
            <Button
              variant={scope() === "both" ? "primary" : "default"}
              aria-pressed={scope() === "both"}
              disabled={!workspaceReady()}
              onClick={() => setScope("both")}
            >
              Conversation + Files
            </Button>
            <Button
              variant={scope() === "conversation" ? "primary" : "default"}
              aria-pressed={scope() === "conversation"}
              onClick={() => setScope("conversation")}
            >
              Conversation only
            </Button>
            <Button
              variant={scope() === "workspace" ? "primary" : "default"}
              aria-pressed={scope() === "workspace"}
              disabled={!workspaceReady()}
              onClick={() => setScope("workspace")}
            >
              Files only
            </Button>
          </fieldset>
        </div>

        <Show when={previewError()}>
          {(err) => (
            <p class="form-error" role="alert">
              {err()}
            </p>
          )}
        </Show>

        <Show when={previewData()}>
          {(data) => (
            <div class="rollback-preview">
              <div class="rollback-summary-row">
                <Show when={scope() !== "workspace"}>
                  <span>
                    Rewinds <strong>{data().droppedMessages}</strong> message(s) from the active branch.
                  </span>
                </Show>
                <Show when={data().backend}>
                  <Badge tone={data().partial ? "attention" : "neutral"}>
                    {data().backend === "git" ? "Git shadow snapshot" : "File backup"}
                  </Badge>
                </Show>
              </div>

              <Show when={scope() !== "conversation"}>
                <Show
                  when={data().files.length > 0}
                  fallback={
                    <p class="muted">
                      {data().workspaceAvailable
                        ? "No workspace files need to change for this checkpoint."
                        : "No workspace snapshot is available for this checkpoint."}
                    </p>
                  }
                >
                  <p class="field-label">Affected files ({data().files.length})</p>
                  <ul class="rollback-files" aria-label="Affected files">
                    <For each={data().files}>
                      {(file) => (
                        <li>
                          <Badge tone={actionTone(file.action)}>{file.action}</Badge>
                          <span class="rollback-file-path" title={file.path}>
                            {file.path}
                          </span>
                        </li>
                      )}
                    </For>
                  </ul>
                </Show>
              </Show>

              <Show when={(data().warnings?.length ?? 0) > 0}>
                <ul class="plain">
                  <For each={data().warnings}>{(w) => <li class="warn">{w}</li>}</For>
                </ul>
              </Show>
            </div>
          )}
        </Show>

        <Show when={target()?.userTextToRestore && scope() !== "workspace"}>
          <Checkbox checked={putBackInComposer()} onChange={setPutBackInComposer}>
            Put this message back in the input box
          </Checkbox>
        </Show>

        <Show when={running()}>
          <p class="warn">Wait for the running turn to finish (or stop it) before rolling back.</p>
        </Show>
        <Show when={error()}>
          <p class="form-error" role="alert">
            {error()}
          </p>
        </Show>

        <div class="actions">
          <Button
            type="submit"
            variant="danger"
            disabled={busy() || running() || (scope() !== "conversation" && !workspaceReady())}
          >
            {busy() ? "Rolling back…" : "Confirm rollback"}
          </Button>
          <Button onClick={closeRollbackDialog}>Cancel</Button>
        </div>
      </form>
    </Dialog>
  );
}
