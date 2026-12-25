import { createMemo, createSignal, For, Match, Show, Switch } from "solid-js";
import {
  formatAgo,
  formatAgoShort,
  groupByWorkspace,
  orderWorkspaceSessions,
  sessionTitle,
  type WorkspaceGroup,
} from "../lib/sessions.ts";
import type { SessionSummary } from "../protocol.ts";
import { forkSessionById } from "../state/actions.ts";
import { vault, vaultAttention } from "../state/secrets.ts";
import { activeId, removeSession, renameSession, selectSession, sessionError, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { isNarrow, openSettings, setNewSessionOpen, setSidebarOpen } from "../state/ui.ts";
import { Badge, Button, Dot, Popover } from "../ui/index.ts";
import { PanelIcon } from "./Icons.tsx";
import { Logo } from "./Logo.tsx";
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
          title={`${sessionTitle(props.session)}\n${status()}`}
          onClick={() => {
            void selectSession(props.session.id);
            // On a narrow screen the sidebar covers the conversation, so it gets out of the way.
            if (isNarrow()) setSidebarOpen(false);
          }}
        >
          <span class="session-state" aria-hidden="true">
            <Switch fallback={<span class="session-idle" />}>
              <Match when={props.session.pending > 0}>
                <Badge variant="solid" tone="attention" class="session-waiting">
                  !
                </Badge>
              </Match>
              <Match when={props.session.status === "running"}>
                <Dot tone="working" pulse />
              </Match>
            </Switch>
          </span>
          <span class="session-title">{sessionTitle(props.session)}</span>
          <span class="session-time" data-waiting={props.session.pending > 0} aria-hidden="true">
            {formatAgoShort(props.session.updatedAt)}
          </span>
          <span class="visually-hidden">, {status()}</span>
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
  const keys = createMemo(() => groups().map((g) => g.key));
  const orderedGroups = createMemo(() => {
    const out = new Map<string, WorkspaceGroup & { depths: Map<string, 0 | 1> }>();
    for (const g of groups()) {
      const nodes = orderWorkspaceSessions(g.sessions);
      const depths = new Map<string, 0 | 1>();
      const list: SessionSummary[] = [];
      for (const n of nodes) {
        depths.set(n.session.id, n.depth);
        list.push(n.session);
      }
      out.set(g.key, { ...g, sessions: list, depths });
    }
    return out;
  });
  const vaultAlert = () => vaultAttention(chat.provider);
  const vaultSummary = () => {
    const s = vault();
    if (!s) return "";
    if (s.state === "locked") return "Locked";
    if (s.state === "uninitialized") return "Setup";
    return "encrypted";
  };

  return (
    <aside class="sidebar" aria-label="Sessions">
      <div class="sidebar-brand">
        <Logo size={22} />
        <span>Albiagent</span>
        <Button
          variant="ghost"
          iconOnly
          class="sidebar-toggle"
          aria-label="Hide the sessions"
          title="Hide the sessions"
          onClick={() => setSidebarOpen(false)}
        >
          <PanelIcon side="left" />
        </Button>
      </div>
      <Show when={sessions()?.canCreate}>
        <Button variant="ghost" class="sidebar-new" onClick={() => setNewSessionOpen(true)}>
          <span aria-hidden="true">+</span> New session
        </Button>
      </Show>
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
                    <h3 title={group()?.paths.join("\n")}>{group()?.name}</h3>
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
              <Show when={vaultSummary()}>
                {(label) => (
                  <span class="settings-footer-meta" data-ready={vault()?.state === "unlocked" ? "true" : undefined}>
                    {label()}
                  </span>
                )}
              </Show>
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
