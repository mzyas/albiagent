import { createComputed, createEffect, createMemo, createSignal, Match, on, onCleanup, Show, Switch } from "solid-js";
import { truncate } from "../lib/format.ts";
import { forkActiveSession, retryTurn } from "../state/actions.ts";
import type { Item } from "../state/chat.ts";
import { activeId, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { openRollbackDialog } from "../state/timeline.ts";
import { requestComposerText, setStickToBottom, stickToBottom } from "../state/ui.ts";
import { Badge, Button, Disclosure, VirtualList, type VirtualListHandle } from "../ui/index.ts";
import { Markdown } from "./Markdown.tsx";
import { ToolRun } from "./ToolRun.tsx";
import { Welcome } from "./Welcome.tsx";

type Of<K extends Item["kind"]> = Extract<Item, { kind: K }>;

// ---- entrances -----------------------------------------------------------------------------------
// A message slides in once, when it arrives. The list is virtual, so rows are created again whenever they
// scroll back into view; `seen` remembers what has been shown. Whatever a snapshot brings (the history, a
// reconnect, a compaction) is marked seen as a whole: the store replaces `items` then, and only then.
const seen = new WeakSet<object>();
function isNew(item: Item): boolean {
  if (seen.has(item)) return false;
  seen.add(item);
  return true;
}

function UserMessage(props: { item: Of<"user">; editable: boolean; enter: boolean }) {
  const canFork = () => Boolean(props.item.nodeId && sessions()?.canCreate !== false && activeId());
  const canRollback = () => Boolean(props.item.nodeId);
  return (
    <div class="msg-row user" data-enter={props.enter ? "true" : undefined}>
      <div class="msg user" data-insert={props.item.insertKind === "insert" ? "true" : undefined}>
        <Show when={props.item.insertKind === "insert"}>
          <div class="insert-tag-row">
            <Badge tone="working">inserted</Badge>
          </div>
        </Show>
        {props.item.text}
      </div>
      <Show when={props.editable || canFork() || canRollback()}>
        <div class="msg-actions">
          <Show when={props.editable}>
            <Button
              variant="ghost"
              class="edit"
              title="Put this message back in the box to change it. Sending it adds a new message; the earlier turn stays."
              onClick={() => requestComposerText(props.item.text)}
            >
              Edit
            </Button>
          </Show>
          <Show when={canFork()}>
            <Button
              variant="ghost"
              class="edit"
              title="Fork an independent new session up to this message."
              onClick={() => {
                if (props.item.nodeId) void forkActiveSession(props.item.nodeId);
              }}
            >
              Fork
            </Button>
          </Show>
          <Show when={canRollback()}>
            <Button
              variant="ghost"
              class="edit"
              disabled={chat.status === "running"}
              title="Roll back conversation and workspace files to before this message."
              onClick={() => {
                if (!props.item.nodeId) return;
                openRollbackDialog({
                  targetId: props.item.nodeId,
                  defaultMode: "before",
                  previewText: props.item.text,
                  userTextToRestore: props.item.text,
                });
              }}
            >
              Rollback
            </Button>
          </Show>
        </div>
      </Show>
    </div>
  );
}

function AssistantMessage(props: { item: Of<"assistant">; enter: boolean }) {
  const [reasoningOpen, setReasoningOpen] = createSignal(props.item.live);
  const [copied, setCopied] = createSignal(false);
  let copyTimer: number | undefined;
  onCleanup(() => {
    if (copyTimer !== undefined) clearTimeout(copyTimer);
  });

  createEffect(
    on(
      () => props.item.live,
      (live) => setReasoningOpen(live),
      { defer: true },
    ),
  );
  const canCopy = () => !props.item.live && Boolean(props.item.text);
  const canAct = () => !props.item.live && Boolean(props.item.nodeId);
  const canFork = () => canAct() && sessions()?.canCreate !== false && Boolean(activeId());

  function copyText() {
    if (!props.item.text) return;
    navigator.clipboard
      ?.writeText(props.item.text)
      .then(() => {
        setCopied(true);
        if (copyTimer !== undefined) clearTimeout(copyTimer);
        copyTimer = window.setTimeout(() => setCopied(false), 1600);
      })
      .catch(() => {});
  }

  return (
    <div class="msg-row assistant" data-enter={props.enter ? "true" : undefined}>
      <div class="msg assistant">
        <Show when={props.item.reasoning}>
          <Disclosure
            variant="subtle"
            class="reasoning"
            open={reasoningOpen()}
            onOpenChange={setReasoningOpen}
            unmountOnClose
            summary={props.item.live && !props.item.text ? "Thinking…" : "Thought process"}
          >
            <div class="reasoning-body">{props.item.reasoning}</div>
          </Disclosure>
        </Show>
        <Show when={props.item.text}>
          <Markdown text={props.item.text} live={props.item.live} />
        </Show>
        <Show when={props.item.live && !props.item.text && !props.item.reasoning}>
          <span class="typing" role="status" aria-label="Waiting for the model">
            <i />
            <i />
            <i />
          </span>
        </Show>
      </div>
      <Show when={canCopy() || canAct()}>
        <div class="msg-actions">
          <Show when={canCopy()}>
            <Button
              variant="ghost"
              class="edit"
              title="Copy response text"
              data-copied={copied() ? "true" : undefined}
              onClick={copyText}
            >
              {copied() ? "Copied" : "Copy"}
            </Button>
          </Show>
          <Show when={canFork()}>
            <Button
              variant="ghost"
              class="edit"
              title="Fork an independent new session after this reply."
              onClick={() => {
                if (props.item.nodeId) void forkActiveSession(props.item.nodeId);
              }}
            >
              Fork
            </Button>
          </Show>
          <Show when={canAct()}>
            <Button
              variant="ghost"
              class="edit"
              disabled={chat.status === "running"}
              title="Roll back conversation and workspace files to right after this reply."
              onClick={() => {
                if (!props.item.nodeId) return;
                openRollbackDialog({
                  targetId: props.item.nodeId,
                  defaultMode: "after",
                  previewText: truncate(props.item.text, 80) || "Assistant reply",
                });
              }}
            >
              Rollback
            </Button>
          </Show>
        </div>
      </Show>
    </div>
  );
}

function ItemView(props: { item: Item; editable: boolean }) {
  // Decided once, when the row is created.
  const enter = isNew(props.item);
  const enterAttr = enter ? "true" : undefined;
  return (
    <Switch>
      <Match when={props.item.kind === "user" && props.item}>
        {(i) => <UserMessage item={i() as Of<"user">} editable={props.editable} enter={enter} />}
      </Match>
      <Match when={props.item.kind === "assistant" && props.item}>
        {(i) => <AssistantMessage item={i() as Of<"assistant">} enter={enter} />}
      </Match>
      <Match when={props.item.kind === "tools" && props.item}>
        {(i) => <ToolRun calls={(i() as Of<"tools">).calls} enter={enter} />}
      </Match>
      <Match when={props.item.kind === "notice" && props.item}>
        {(i) => (
          <div
            class="notice"
            data-enter={enterAttr}
            data-lines={(i() as Of<"notice">).text.includes("\n") ? "many" : "one"}
          >
            {(i() as Of<"notice">).text}
          </div>
        )}
      </Match>
      <Match when={props.item.kind === "error" && props.item}>
        {(i) => (
          <div class="msg error" role="alert" data-enter={enterAttr}>
            {(i() as Of<"error">).text}
          </div>
        )}
      </Match>
    </Switch>
  );
}

export function Conversation() {
  let listHandle: VirtualListHandle | undefined;
  const [overflowing, setOverflowing] = createSignal(false);

  /** Only the last message can be edited: nothing before it can be taken back. */
  const lastUser = createMemo(() => chat.items.findLastIndex((i) => i.kind === "user"));

  // A new `items` array is a snapshot (or a reset): it is history, nothing in it slides in. Pushing to the array
  // does not run this, so what arrives afterwards does. Computed, so it runs before the rows are created.
  createComputed(
    on(
      () => chat.items,
      (items) => {
        for (const it of items) seen.add(it);
      },
    ),
  );

  return (
    <main class="conversation" aria-label="Conversation" aria-live="polite">
      <VirtualList
        items={chat.items}
        estimateSize={88}
        overscan={8}
        gap={12}
        resetKey={activeId()}
        stickToBottom={stickToBottom}
        onStickChange={setStickToBottom}
        onOverflowChange={setOverflowing}
        scrollRef={(h) => {
          listHandle = h;
        }}
        class="scroller"
        innerClass="thread"
        empty={<Welcome />}
        footer={
          <Show when={chat.status === "idle" && chat.canRetry}>
            <div class="retry-bar" role="status">
              <span>The last turn did not finish.</span>
              <Button variant="primary" onClick={() => void retryTurn()}>
                Retry
              </Button>
            </div>
          </Show>
        }
      >
        {(item, i) => <ItemView item={item} editable={i() === lastUser() && chat.status === "idle"} />}
      </VirtualList>
      <Show when={overflowing() && !stickToBottom()}>
        <Button
          class="jump"
          onClick={() => {
            setStickToBottom(true);
            listHandle?.scrollToBottom();
          }}
        >
          Jump to latest
        </Button>
      </Show>
    </main>
  );
}
