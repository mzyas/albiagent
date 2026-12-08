import { For, onMount, Show } from "solid-js";
import type { CheckpointSummary } from "../protocol.ts";
import { branchSession, forkActiveSession } from "../state/actions.ts";
import { activeId, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { checkpoints, openRollbackDialog, refreshTimeline } from "../state/timeline.ts";
import { dataOf, errorOf } from "../state/workspace.ts";
import { Badge, Button } from "../ui/index.ts";

function resolveUserText(cp: CheckpointSummary): string | undefined {
  if (cp.role !== "user" || cp.kind === "compaction") return undefined;
  const match = chat.items.find((it) => it.kind === "user" && it.nodeId === cp.id);
  if (match?.kind === "user") return match.text;
  return cp.preview || undefined;
}

function snapshotLabel(cp: CheckpointSummary): string {
  if (cp.snapshotBackend === "git") return cp.snapshotPartial ? "Git (partial)" : "Git";
  return cp.snapshotPartial ? "Files (partial)" : "Files";
}

/** Shows the session's conversation tree checkpoints, branch tips, and workspace snapshot points. */
export function TimelineTab() {
  onMount(() => {
    if (checkpoints().state === "idle") void refreshTimeline();
  });

  const data = () => dataOf(checkpoints());
  const err = () => errorOf(checkpoints());
  const canFork = () => sessions()?.canCreate !== false && Boolean(activeId());
  const running = () => chat.status === "running";

  return (
    <div class="timeline-tab">
      <div class="timeline-head">
        <div class="timeline-head-title">
          <h3>Checkpoints</h3>
          <Show when={data()?.checkpoints.length}>{(count) => <span class="muted">{count()}</span>}</Show>
        </div>
        <div class="timeline-head-actions">
          <Show when={canFork()}>
            <Button size="sm" variant="ghost" onClick={() => void forkActiveSession()}>
              Fork current
            </Button>
          </Show>
          <Button size="sm" variant="ghost" onClick={() => void refreshTimeline()}>
            Refresh
          </Button>
        </div>
      </div>

      <Show when={err()}>
        {(msg) => (
          <p class="form-error" role="alert">
            {msg()}
          </p>
        )}
      </Show>

      <Show when={data()} fallback={<p class="muted">Loading timeline…</p>}>
        {(res) => (
          <Show when={res().checkpoints.length > 0} fallback={<p class="muted">No conversation checkpoints yet.</p>}>
            <ul class="timeline-list" aria-label="Conversation checkpoints">
              <For each={res().checkpoints}>
                {(cp) => (
                  <li
                    class="timeline-item"
                    data-active={cp.active ? "true" : "false"}
                    data-head={res().headId === cp.id ? "true" : "false"}
                  >
                    <div class="timeline-meta">
                      <span class="timeline-role">{cp.role === "user" ? "You" : "Assistant"}</span>
                      <Show when={cp.kind === "insert"}>
                        <Badge tone="working">inserted</Badge>
                      </Show>
                      <Show when={cp.kind === "compaction"}>
                        <Badge tone="neutral">compaction</Badge>
                      </Show>
                      <Show when={cp.isBranchTip && !cp.active}>
                        <Badge tone="neutral">branch tip</Badge>
                      </Show>
                      <Show when={cp.hasSnapshot}>
                        <Badge
                          tone={cp.snapshotPartial ? "attention" : "neutral"}
                          title={cp.snapshotWarnings?.join("\n") || "Workspace snapshot available"}
                        >
                          {snapshotLabel(cp)}
                        </Badge>
                      </Show>
                    </div>
                    <p class="timeline-preview">{cp.preview || "(no text)"}</p>
                    <div class="timeline-actions">
                      <Show when={!cp.active && cp.isBranchTip}>
                        <Button size="sm" variant="ghost" disabled={running()} onClick={() => branchSession(cp.id)}>
                          Switch
                        </Button>
                      </Show>
                      <Show when={canFork()}>
                        <Button size="sm" variant="ghost" onClick={() => void forkActiveSession(cp.id)}>
                          Fork
                        </Button>
                      </Show>
                      <Button
                        size="sm"
                        variant="ghost"
                        disabled={running()}
                        onClick={() =>
                          openRollbackDialog({
                            targetId: cp.id,
                            defaultMode: cp.role === "user" ? "before" : "after",
                            previewText: cp.preview,
                            userTextToRestore: resolveUserText(cp),
                          })
                        }
                      >
                        Rollback
                      </Button>
                    </div>
                  </li>
                )}
              </For>
            </ul>
            <div class="timeline-footer">
              <Button
                size="sm"
                variant="ghost"
                disabled={running()}
                onClick={() =>
                  openRollbackDialog({
                    targetId: null,
                    defaultMode: "before",
                    previewText: "Empty conversation start",
                  })
                }
              >
                Reset to empty start…
              </Button>
            </div>
          </Show>
        )}
      </Show>
    </div>
  );
}
