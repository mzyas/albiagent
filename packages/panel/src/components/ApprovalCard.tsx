import { createEffect, on, onCleanup, onMount, Show } from "solid-js";
import { toJson } from "../lib/format.ts";
import { approvalBody } from "../lib/tools.ts";
import { answerApproval } from "../state/actions.ts";
import { chat } from "../state/store.ts";
import { composerBusy } from "../state/ui.ts";
import { Badge, Button, popoverOpen } from "../ui/index.ts";

/** The pending approval, pinned above the message box so it can't scroll out of sight. */
export function ApprovalCard() {
  let allow: HTMLButtonElement | undefined;
  const req = () => chat.pending[0];

  // Bring the card to the keyboard when it appears, unless the user is in the middle of typing.
  createEffect(
    on(
      () => req()?.id,
      (id) => {
        if (id && !composerBusy()) queueMicrotask(() => allow?.focus());
      },
    ),
  );

  onMount(() => {
    const onKey = (e: KeyboardEvent) => {
      const current = req();
      if (e.key !== "Escape" || e.defaultPrevented || !current) return;
      const target = e.target instanceof Element ? e.target : null;
      // Escape belongs to dialogs, open popovers, and text fields first.
      if (target?.closest("dialog[open]") || popoverOpen() || target?.matches("input, textarea, select")) {
        return;
      }
      answerApproval(current.id, false);
    };
    window.addEventListener("keydown", onKey);
    onCleanup(() => window.removeEventListener("keydown", onKey));
  });

  return (
    <Show when={req()} keyed>
      {(r) => {
        const body = () => approvalBody(r.name, r.input);
        return (
          <section class="approval" aria-labelledby="approval-title">
            <header>
              <strong id="approval-title">
                Allow <code>{r.name}</code>?
              </strong>
              <Badge variant="outline" tone={r.risk === "exec" ? "danger" : "attention"} uppercase>
                {r.risk}
              </Badge>
              <Show when={chat.pending.length > 1}>
                <span class="more">+{chat.pending.length - 1} waiting</span>
              </Show>
              <Show when={r.reason}>
                <span class="approval-reason">{r.reason}</span>
              </Show>
            </header>
            <Show when={body()} fallback={<pre class="approval-code">{toJson(r.input)}</pre>}>
              {(b) => (
                <>
                  <div class="label">{b().label}</div>
                  <pre class="approval-code">{b().text}</pre>
                </>
              )}
            </Show>
            <Show when={chat.roots.length > 1}>
              <p class="approval-reason">
                “Allow for session” covers every folder of this session:{" "}
                {chat.roots.map((root) => root.name).join(", ")}.
              </p>
            </Show>
            <div class="approval-actions">
              <Button variant="surface" size="sm" shortcut="Esc" onClick={() => answerApproval(r.id, false)}>
                Deny
              </Button>
              <Button
                variant="surface"
                size="sm"
                title="Remember this approval for the rest of the current session"
                onClick={() => answerApproval(r.id, true, "session")}
              >
                Allow for session
              </Button>
              <Button
                variant="primary"
                size="sm"
                shortcut="Enter"
                ref={allow}
                onClick={() => answerApproval(r.id, true)}
              >
                Allow
              </Button>
            </div>
          </section>
        );
      }}
    </Show>
  );
}
