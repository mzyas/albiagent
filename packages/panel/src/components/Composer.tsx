import { createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from "solid-js";
import { matchCommands, parseCommand } from "../lib/commands.ts";
import {
  activeTrigger,
  appendLost,
  applyCompletion,
  formatMention,
  insertMention,
  type Trigger,
} from "../lib/composer.ts";
import { formatTokens } from "../lib/format.ts";
import { keyAction, mainButton, otherMode, type SendMode } from "../lib/send.ts";
import { splitPath } from "../lib/workspace.ts";
import type { QueuedInput } from "../protocol.ts";
import {
  abortTurn,
  cancelQueuedMessage,
  followUpMessage,
  insertMessage,
  insertQueuedNow,
  sendMessage,
} from "../state/actions.ts";
import { runSlashCommand } from "../state/commands.ts";
import { recall, remember } from "../state/composerMemory.ts";
import { activeId } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { composerRequest, registerComposer, sendMode, setStickToBottom } from "../state/ui.ts";
import { fetchFiles } from "../state/workspace.ts";
import { Button, handleComboboxKeyDown, Listbox, popoverOpen } from "../ui/index.ts";
import { ModeChip } from "./ModeChip.tsx";
import { ModelSwitcher } from "./ModelSwitcher.tsx";
import { SEND_MODES, SendModeMenu } from "./SendModeMenu.tsx";

const MAX_HEIGHT = 220;
/** Narrower than this (its own padding is 16) the box has not been laid out. */
const MIN_MEASURABLE_WIDTH = 40;
const MENU_ITEMS = 8;

const QUEUE_META: Record<QueuedInput["kind"], { label: string; cls: string }> = {
  steer: { label: "steer", cls: "queued-tag queued-tag-steer" },
  insert: { label: "next step", cls: "queued-tag queued-tag-insert" },
  follow_up: { label: "queued", cls: "queued-tag" },
};

interface MenuItem {
  /** What replaces the typed token. */
  value: string;
  /** Name (or file name) and the dimmer rest. */
  main: string;
  detail: string;
}

export function Composer() {
  let input!: HTMLTextAreaElement;
  const [text, setText] = createSignal("");
  const [caret, setCaret] = createSignal(0);

  // ---- the `@file` and `/command` menu ----
  const [files, setFiles] = createSignal<string[]>([]);
  const [selected, setSelected] = createSignal(0);
  /** Esc closes the menu for the token it was open on; typing something else opens it again. */
  const [dismissed, setDismissed] = createSignal("");

  const trigger = createMemo<Trigger | null>(() => activeTrigger(text(), caret()));
  const triggerKey = () => {
    const t = trigger();
    return t ? `${t.kind}:${t.start}:${t.query}` : "";
  };
  const items = createMemo<MenuItem[]>(() => {
    const t = trigger();
    if (!t) return [];
    if (t.kind === "command") {
      return matchCommands(t.query).map((c) => ({ value: `/${c.name}`, main: `/${c.name}`, detail: c.summary }));
    }
    return files().map((path) => ({
      value: formatMention(path),
      main: splitPath(path).name,
      detail: splitPath(path).dir,
    }));
  });
  const menuOpen = () => items().length > 0 && triggerKey() !== dismissed();
  const queuedItems = createMemo(() => [...chat.queues.steer, ...chat.queues.insert, ...chat.queues.followUp]);

  // File suggestions follow what is typed after the `@`; quick typing makes one request, and an
  // answer to an older query never replaces the answer to the current one.
  createEffect(
    on(
      () => {
        const t = trigger();
        return t?.kind === "mention" && chat.cwd ? t.query : null;
      },
      (query) => {
        if (query === null) {
          setFiles([]);
          return;
        }
        let stale = false;
        const timer = setTimeout(() => {
          fetchFiles(query, MENU_ITEMS).then(
            (r) => {
              if (!stale) setFiles(r.files);
            },
            () => {
              if (!stale) setFiles([]);
            },
          );
        }, 100);
        onCleanup(() => {
          stale = true;
          clearTimeout(timer);
        });
      },
    ),
  );
  createEffect(on(triggerKey, () => setSelected(0)));

  onMount(() => {
    registerComposer(input);
    input.focus();
    // The text wraps differently when the box gets wider or narrower (the window, the sidebar or the
    // pane changed), so its height is worked out again then.
    let width = 0;
    const observer = new ResizeObserver(() => {
      if (input.clientWidth === width) return;
      width = input.clientWidth;
      resize();
    });
    observer.observe(input);
    onCleanup(() => {
      observer.disconnect();
      registerComposer(undefined);
    });
  });

  // "Edit" on the last message puts its text back here.
  createEffect(
    on(composerRequest, (request) => {
      if (request) write(request.text);
    }),
  );

  function resize() {
    // A box that has not been laid out yet (no width) wraps every letter onto its own line and would
    // measure itself far too tall: leave its height to the stylesheet until it has a width.
    if (input.clientWidth < MIN_MEASURABLE_WIDTH) {
      input.style.height = "";
      return;
    }
    input.style.height = "auto";
    input.style.height = `${Math.min(input.scrollHeight, MAX_HEIGHT)}px`;
  }

  /** Puts `next` in the box, with the caret at `at`, and the focus on it. */
  function write(next: string, at = next.length) {
    setText(next);
    input.value = next;
    input.setSelectionRange(at, at);
    setCaret(at);
    resize();
    input.focus();
  }

  function accept(index: number) {
    const t = trigger();
    const item = items()[index];
    if (!t || !item) return;
    const done = applyCompletion(text(), t, item.value);
    write(done.text, done.caret);
  }

  function clear() {
    setText("");
    setCaret(0);
    input.value = "";
    resize();
  }

  function submit(how: "message" | SendMode) {
    const value = text().trim();
    if (!value) return;
    clear();
    const command = parseCommand(value);
    if (command) {
      runSlashCommand(command);
      return;
    }
    setStickToBottom(true);
    if (how === "follow_up") followUpMessage(value);
    else if (how === "insert") insertMessage(value);
    else void sendMessage(value);
  }

  function mention() {
    const done = insertMention(text(), input.selectionStart);
    write(done.text, done.caret);
    setDismissed("");
  }

  /** Puts a message that could not be inserted back where it was queued: this box, or that session's draft. */
  function restore(from: string | null, lost: string) {
    if (from === activeId()) write(appendLost(text(), lost));
    else if (from) remember(from, { text: appendLost(recall(from).text, lost) });
  }

  function insertQueued(item: QueuedInput) {
    const from = activeId();
    insertQueuedNow(item, (lost) => restore(from, lost));
  }

  // Each session keeps its own half-written draft; active queues live in the kernel.
  createEffect(
    on(activeId, (id, previous) => {
      if (previous) remember(previous, { text: text() });
      const saved = recall(id);
      setText(saved.text);
      input.value = saved.text;
      setCaret(saved.text.length);
      // Not on the first run: the box may have no width yet, and would measure itself far too tall.
      if (previous !== undefined) resize();
    }),
  );

  const hasText = () => text().trim() !== "";
  const isRunning = () => chat.status === "running";
  const usage = () => chat.usage;
  const button = () => mainButton(isRunning(), hasText());

  const buttonLabel = () => {
    if (button() === "stop") return "Stop";
    return isRunning() ? SEND_MODES[sendMode()].label : "Send";
  };
  const buttonTitle = () => {
    if (button() === "stop") return "Stop (Esc)";
    if (!isRunning()) return "Send (Enter) · Shift+Enter for a new line · / for commands";
    const usual = SEND_MODES[sendMode()];
    return `${usual.label}: ${usual.desc} (Enter) · ${SEND_MODES[otherMode(sendMode())].label} (Ctrl/Cmd+Enter)`;
  };

  function onKeyDown(e: KeyboardEvent) {
    // Enter completes a half-typed file or command; one typed out in full is left alone, so Enter sends.
    const t = trigger();
    const typedInFull = t !== null && items()[selected()]?.value === text().slice(t.start, t.end);
    if (
      handleComboboxKeyDown(e, {
        open: menuOpen(),
        count: items().length,
        selected: selected(),
        typedInFull,
        onHighlight: setSelected,
        onAccept: accept,
        onDismiss: () => setDismissed(triggerKey()),
      })
    ) {
      return;
    }
    // keyCode 229 is a key press that belongs to an IME (Safari reports it after composition ends).
    if (e.isComposing || e.keyCode === 229) return;
    // An open popover (the model list, the preset menu) takes Escape for itself.
    if (e.key === "Escape" && popoverOpen()) return;
    const action = keyAction(e, isRunning(), hasText(), sendMode());
    if (action === null) return;
    e.preventDefault();
    if (action === "stop") abortTurn();
    else if (action !== "none") submit(action);
  }

  return (
    <div class="composer-wrap">
      <Show when={queuedItems().length > 0}>
        <ul class="queue" aria-label="Queued messages">
          <For each={queuedItems()}>
            {(q) => (
              <li>
                <span class={QUEUE_META[q.kind].cls}>{QUEUE_META[q.kind].label}</span>
                <span class="queued-text" title={q.text}>
                  {q.text}
                </span>
                <Show when={q.kind === "follow_up"}>
                  <Button
                    variant="ghost"
                    class="queue-now"
                    title="Goes in after the current step's tools finish"
                    onClick={() => insertQueued(q)}
                  >
                    Insert now
                  </Button>
                </Show>
                <Button variant="ghost" aria-label="Remove queued message" onClick={() => cancelQueuedMessage(q.id)}>
                  ×
                </Button>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <div class="composer-anchor">
        <Show when={menuOpen()}>
          <Listbox
            id="composer-menu"
            optionIdPrefix="composer-opt"
            placement="above"
            ariaLabel={trigger()?.kind === "command" ? "Commands" : "Files"}
            items={items()}
            selectedIndex={selected()}
            onSelect={accept}
            onHighlight={setSelected}
            renderItem={(item) => (
              <>
                <span class="menu-main">{item.main}</span>
                <span class="menu-detail">{item.detail}</span>
              </>
            )}
          />
        </Show>
        {/* Not a form: the model picker inside has one of its own, whose submit would reach this one. */}
        <div class="composer">
          <textarea
            ref={input}
            rows={1}
            role="combobox"
            aria-expanded={menuOpen()}
            aria-controls="composer-menu"
            aria-autocomplete="list"
            aria-activedescendant={menuOpen() ? `composer-opt-${selected()}` : undefined}
            // Short enough for one line on a narrow window: the keys are in the buttons' titles.
            placeholder={isRunning() ? SEND_MODES[sendMode()].placeholder : "Message Albiagent…"}
            aria-label="Message"
            value={text()}
            onInput={(e) => {
              setText(e.currentTarget.value);
              setCaret(e.currentTarget.selectionStart);
              resize();
            }}
            onKeyUp={(e) => setCaret(e.currentTarget.selectionStart)}
            onClick={(e) => setCaret(e.currentTarget.selectionStart)}
            onKeyDown={onKeyDown}
          />
          <div class="composer-bar">
            <Show when={chat.cwd}>
              <Button
                variant="ghost"
                class="composer-mention"
                aria-label="Mention a file"
                title="Mention a file (@)"
                onClick={mention}
              >
                +
              </Button>
            </Show>
            <ModeChip />
            <span class="spacer" />
            <Show when={usage().input + usage().output > 0}>
              <span
                class="composer-usage"
                title={`Tokens used in this conversation${usage().cacheRead > 0 ? ` · cached ${formatTokens(usage().cacheRead)}` : ""}`}
              >
                ↑ {formatTokens(usage().input)} ↓ {formatTokens(usage().output)}
              </span>
            </Show>
            <ModelSwitcher />
            <Show when={isRunning()}>
              <SendModeMenu onPick={() => input.focus()} />
            </Show>
            {/* One element in both states, so that the second click of a double-click is seen as one. */}
            <Button
              class="composer-main"
              variant={button() === "stop" ? "stop" : "primary"}
              disabled={button() === "send" && (!hasText() || !chat.connected)}
              aria-label={buttonLabel()}
              title={buttonTitle()}
              onClick={(e) => {
                // The first click of a double-click sent the message; the second must not stop the turn.
                if (button() === "stop" && e.detail < 2) {
                  abortTurn();
                  return;
                }
                // This button turns into Stop: with the focus left on it, the next Enter would stop the turn.
                input.focus();
                if (button() === "send") submit(isRunning() ? sendMode() : "message");
              }}
            >
              {button() === "stop" ? "■" : "↑"}
            </Button>
          </div>
        </div>
      </div>
    </div>
  );
}
