import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import { truncate } from "../lib/format.ts";
import type { BackgroundTaskState } from "../protocol.ts";
import { cancelTask } from "../state/actions.ts";
import { chat } from "../state/store.ts";
import { Badge, type BadgeTone, Button, Disclosure } from "../ui/index.ts";

const STATUS_TONE: Record<BackgroundTaskState["status"], BadgeTone> = {
  running: "working",
  completed: "success",
  failed: "danger",
  cancelled: "neutral",
};

/** Collapsible tray showing background subagents/tasks and allowing individual cancellation. */
export function TaskTray() {
  const [open, setOpen] = createSignal(false);
  let autoOpened = false;

  const runningCount = createMemo(() => chat.tasks.filter((t) => t.status === "running").length);
  const summaryLabel = () => {
    const running = runningCount();
    const total = chat.tasks.length;
    if (running > 0) return `Background tasks · ${running} running`;
    return `Background tasks (${total})`;
  };

  createEffect(() => {
    if (chat.tasks.length === 0) {
      autoOpened = false;
      return;
    }
    if (runningCount() > 0 && !autoOpened) {
      autoOpened = true;
      setOpen(true);
    }
  });

  return (
    <Show when={chat.tasks.length > 0}>
      <Disclosure
        variant="plain"
        class="task-tray"
        open={open()}
        onOpenChange={setOpen}
        summary={<span class="task-summary">{summaryLabel()}</span>}
      >
        <ul class="task-list" aria-label="Background tasks">
          <For each={chat.tasks}>
            {(task) => (
              <li class="task-row" data-status={task.status}>
                <div class="task-head">
                  <Badge variant="outline" tone={STATUS_TONE[task.status]}>
                    {task.status}
                  </Badge>
                  <span class="task-kind">{task.kind}</span>
                  <strong class="task-label">{task.label}</strong>
                  <Show when={task.model}>
                    <span class="task-model">{task.model}</span>
                  </Show>
                  <Show when={task.status === "running"}>
                    <Button variant="ghost" onClick={() => cancelTask(task.id)}>
                      Cancel
                    </Button>
                  </Show>
                </div>
                <Show when={task.status === "running" && task.progress}>
                  <p class="task-detail">{task.progress}</p>
                </Show>
                <Show when={task.status === "failed" && task.error}>
                  <p class="task-detail task-error">{task.error}</p>
                </Show>
                <Show when={task.status === "completed" && task.output}>
                  <pre class="task-output">{truncate(task.output ?? "", 400)}</pre>
                </Show>
              </li>
            )}
          </For>
        </ul>
      </Disclosure>
    </Show>
  );
}
