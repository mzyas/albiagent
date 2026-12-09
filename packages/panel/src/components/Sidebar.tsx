import { createMemo, createSignal, For, Show } from "solid-js";
import { formatAgo, groupByWorkspace, orderWorkspaceSessions, sessionTitle, workspaceKey } from "../lib/sessions.ts";
import type { SessionSummary } from "../protocol.ts";
import { forkSessionById } from "../state/actions.ts";
import { vault, vaultAttention } from "../state/secrets.ts";
import { activeId, removeSession, renameSession, selectSession, sessionError, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { isNarrow, openSettings, setNewSessionOpen, setSidebarOpen } from "../state/ui.ts";
import { Badge, Button, Dot, Popover } from "../ui/index.ts";
import { SettingsIcon } from "./SettingsIcon.tsx";

function SessionRow(props: { session: SessionSummary; depth: 0 | 1 }) {
  const [confirming, setConfirming] = createSignal(false);
  const [menuOpen, setMenuOpen] = createSignal(false);
  const [editing, setEditing] = createSignal(false);
  const [titleDraft, setTitleDraft] = createSignal("");
  let renameInput: HTMLInputElement | undefined;
  let ignoreNextBlur = false;

  const active = () => props.session.id === activeId();
  const status = () => {
    if (props.session.pending > 0) return "Waiting for your approval";
    if (props.session.status === "running") return "Working";
    return formatAgo(props.session.updatedAt);
  };

  function beginRename() {
    setMenuOpen(false);
    setConfirming(false);
    setTitleDraft(props.session.title);
    ignoreNextBlur = false;
    setEditing(true);
    queueMicrotask(() => {
      renameInput?.focus();
      if (props.session.title) renameInput?.select();
    });
  }

  function submitRename(e: SubmitEvent) {
    e.preventDefault();
    ignoreNextBlur = true;
    const next = titleDraft().trim();
    setEditing(false);
    if (next && next !== props.session.title) {
      void renameSession(props.session.id, next);
    }
  }

  function cancelRename() {
    ignoreNextBlur = true;
    setEditing(false);
  }

  return (
    <li class="session" data-active={active()} data-depth={props.depth} data-menu-open={menuOpen()}>
      <Show
        when={!editing()}
        fallback={
          <form class="session-rename-form" onSubmit={submitRename}>
            <input
              ref={renameInput}
              class="session-rename-input"
              aria-label="Rename session"
              placeholder={sessionTitle(props.session)}
              value={titleDraft()}
              onInput={(e) => setTitleDraft(e.currentTarget.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  e.preventDefault();
                  e.stopPropagation();
                  cancelRename();
                }
              }}
              onBlur={() => {
                if (!ignoreNextBlur) setEditing(false);
                ignoreNextBlur = false;
              }}
            />
            <Button
              type="submit"
              variant="ghost"
              size="sm"
              aria-label="Save title"
              onMouseDown={(e: MouseEvent) => e.preventDefault()}
            >
              ✓
            </Button>
          </form>
        }
      >
        <Button
          variant="ghost"
          class="session-main"
          aria-current={active() ? "true" : undefined}
          onClick={() => {
            void selectSession(props.session.id);
            // On a narrow screen the sidebar covers the conversation, so it gets out of the way.
            if (isNarrow()) setSidebarOpen(false);
          }}
        >
          <span class="session-title">{sessionTitle(props.session)}</span>
          <span class="session-meta">
            <Show when={props.session.status === "running" && props.session.pending === 0}>
              <Dot tone="working" pulse />
            </Show>
            <Show when={props.session.pending > 0}>
              <Badge variant="solid" tone="attention" aria-hidden="true">
                !
              </Badge>
            </Show>
            <span data-waiting={props.session.pending > 0}>{status()}</span>
          </span>
        </Button>

        <Show
          when={confirming()}
          fallback={
            <Popover
              open={menuOpen()}
              onOpenChange={setMenuOpen}
              align="end"
              side="bottom"
              label={`Session actions for ${sessionTitle(props.session)}`}
              class="session-menu-panel"
              trigger={(triggerProps) => (
                <Button
                  {...triggerProps}
                  variant="ghost"
                  class="session-more"
                  aria-label={`More actions for “${sessionTitle(props.session)}”`}
                  title="Rename, fork, or delete"
                >
                  ⋮
                </Button>
              )}
            >
              <div class="session-menu" role="menu">
                <Button variant="ghost" class="session-menu-item" role="menuitem" onClick={beginRename}>
                  Rename
                </Button>
                <Show when={sessions()?.canCreate !== false}>
                  <Button
                    variant="ghost"
                    class="session-menu-item"
                    role="menuitem"
                    onClick={() => {
                      setMenuOpen(false);
                      void forkSessionById(props.session.id);
                    }}
                  >
                    Fork
                  </Button>
                </Show>
                <hr class="session-menu-sep" />
                <Button
                  variant="ghost"
                  class="session-menu-item danger"
                  role="menuitem"
                  onClick={() => {
                    setMenuOpen(false);
                    setConfirming(true);
                  }}
                >
                  Delete
                </Button>
              </div>
            </Popover>
          }
        >
          <span class="session-confirm">
            <Button
              variant="danger"
              size="sm"
              onClick={() => {
                setConfirming(false);
                void removeSession(props.session.id);
              }}
            >
              Delete
            </Button>
            <Button variant="ghost" size="sm" onClick={() => setConfirming(false)}>
              Keep
            </Button>
          </span>
        </Show>
      </Show>
    </li>
  );
}

/** The sessions the server has, grouped by workspace, with a tree for forks and sticky bottom-left Settings. */
export function Sidebar() {
  const groups = createMemo(() => groupByWorkspace(sessions()?.sessions ?? []));
  // The groups are rebuilt at every change, so they are followed by their key (a string, which `For`
  // compares by value) and not as objects: a group, and the rows in it, stay what they were.
  const keys = createMemo(() => groups().map((g) => workspaceKey(g.cwd)));
  const orderedGroups = createMemo(() => {
    const out = new Map<
      string,
      { cwd: string; name: string; sessions: SessionSummary[]; depths: Map<string, 0 | 1> }
    >();
    for (const g of groups()) {
      const nodes = orderWorkspaceSessions(g.sessions);
      const depths = new Map<string, 0 | 1>();
      const list: SessionSummary[] = [];
      for (const n of nodes) {
        depths.set(n.session.id, n.depth);
        list.push(n.session);
      }
      out.set(workspaceKey(g.cwd), { cwd: g.cwd, name: g.name, sessions: list, depths });
    }
    return out;
  });
  const vaultAlert = () => vaultAttention(chat.provider);
  const vaultSummary = () => {
    const s = vault();
    if (!s) return "";
    if (s.state === "locked") return "Locked";
    if (s.state === "uninitialized") return "Setup";
    return "Ready";
  };

  return (
    <aside class="sidebar" aria-label="Sessions">
      <div class="sidebar-head">
        <h2>Sessions</h2>
        <Show when={sessions()?.canCreate}>
          <Button variant="primary" size="sm" onClick={() => setNewSessionOpen(true)}>
            New
          </Button>
        </Show>
      </div>
      <div class="sidebar-body">
        <Show when={sessionError()}>
          {(message) => (
            <p class="form-error" role="alert">
              {message()}
            </p>
          )}
        </Show>
        <Show when={sessions()} fallback={<p class="muted">Loading…</p>}>
          <Show when={groups().length > 0} fallback={<p class="muted">No sessions yet.</p>}>
            <For each={keys()}>
              {(key) => {
                const group = () => orderedGroups().get(key);
                return (
                  <section class="ws-group">
                    <h3 title={group()?.cwd}>{group()?.name}</h3>
                    <ul class="plain">
                      <For each={group()?.sessions ?? []}>
                        {(s) => <SessionRow session={s} depth={group()?.depths.get(s.id) ?? 0} />}
                      </For>
                    </ul>
                  </section>
                );
              }}
            </For>
          </Show>
        </Show>
      </div>
      <div class="sidebar-foot">
        <Button
          variant="ghost"
          class="settings-footer-btn"
          title={vaultAlert().reason || "Settings (providers, appearance, vault, shortcuts)"}
          aria-label={vaultAlert().needed ? "Settings (needs attention)" : "Settings"}
          onClick={() => openSettings("providers")}
        >
          <SettingsIcon />
          <span>Settings</span>
          <Show
            when={vaultAlert().needed}
            fallback={
              <Show when={vaultSummary()}>{(label) => <span class="settings-footer-meta">{label()}</span>}</Show>
            }
          >
            <Badge variant="solid" tone="attention" class="settings-footer-meta" aria-hidden="true">
              !
            </Badge>
          </Show>
        </Button>
      </div>
    </aside>
  );
}
