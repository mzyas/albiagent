import { createEffect, createMemo, createSignal, Match, on, Show, Switch } from "solid-js";
import { retryTurn } from "../state/actions.ts";
import type { Item } from "../state/chat.ts";
import { activeId } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { requestComposerText, setStickToBottom, stickToBottom } from "../state/ui.ts";
import { Button, Disclosure, VirtualList, type VirtualListHandle } from "../ui/index.ts";
import { Markdown } from "./Markdown.tsx";
import { ToolRun } from "./ToolRun.tsx";
import { Welcome } from "./Welcome.tsx";

type Of<K extends Item["kind"]> = Extract<Item, { kind: K }>;

function UserMessage(props: { item: Of<"user">; editable: boolean }) {
  return (
    <div class="msg-row user">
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
      <div class="msg user">{props.item.text}</div>
    </div>
  );
}

function AssistantMessage(props: { item: Of<"assistant"> }) {
  const [reasoningOpen, setReasoningOpen] = createSignal(props.item.live);
  createEffect(
    on(
      () => props.item.live,
      (live) => setReasoningOpen(live),
      { defer: true },
    ),
  );

  return (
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
  );
}

function ItemView(props: { item: Item; editable: boolean }) {
  return (
    <Switch>
      <Match when={props.item.kind === "user" && props.item}>
        {(i) => <UserMessage item={i() as Of<"user">} editable={props.editable} />}
      </Match>
      <Match when={props.item.kind === "assistant" && props.item}>
        {(i) => <AssistantMessage item={i() as Of<"assistant">} />}
      </Match>
      <Match when={props.item.kind === "tools" && props.item}>
        {(i) => <ToolRun calls={(i() as Of<"tools">).calls} />}
      </Match>
      <Match when={props.item.kind === "notice" && props.item}>
        {(i) => (
          <div class="notice" data-lines={(i() as Of<"notice">).text.includes("\n") ? "many" : "one"}>
            {(i() as Of<"notice">).text}
          </div>
        )}
      </Match>
      <Match when={props.item.kind === "error" && props.item}>
        {(i) => (
          <div class="msg error" role="alert">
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
