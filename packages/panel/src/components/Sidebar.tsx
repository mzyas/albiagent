import { createMemo, createSignal, For, type JSX, Match, Show, Switch } from "solid-js";
import {
  formatAgo,
  formatAgoShort,
  groupSessions,
  orderWorkspaceSessions,
  type SidebarGroup,
  sessionTitle,
} from "../lib/sessions.ts";
import type { SessionSummary } from "../protocol.ts";
import { forkSessionById } from "../state/actions.ts";
import { moveSession, projects } from "../state/projects.ts";
import { vault, vaultAttention } from "../state/secrets.ts";
import { activeId, removeSession, renameSession, selectSession, sessionError, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import {
  isNarrow,
  openSettings,
  setNewSession,
  setProjectDraft,
  setSidebarOpen,
  setWorkspaceTask,
} from "../state/ui.ts";
import { Badge, Button, type ButtonProps, Dot, Popover } from "../ui/index.ts";
import { CheckIcon, FolderIcon, PanelIcon } from "./Icons.tsx";
import { Logo } from "./Logo.tsx";
import { SettingsIcon } from "./SettingsIcon.tsx";

/** A menu that opens at its button, or at the pointer with the right button on what it is the menu of. */
function createMenu() {
  const [isOpen, setOpen] = createSignal(false);
  const [at, setAt] = createSignal<{ x: number; y: number }>();
  function show(open: boolean, where?: { x: number; y: number }) {
    setAt(where);
    setOpen(open);
  }
  function onContextMenu(e: MouseEvent) {
    e.preventDefault();
    const open = () => show(true, { x: e.clientX, y: e.clientY });
    // Some systems send this when the button goes down. Letting go of it outside the menu would then close it again.
    if (e.buttons === 0) open();
    else window.addEventListener("pointerup", () => setTimeout(open), { once: true });
  }
  return { isOpen, at, show, onContextMenu };
}

/** The ⋮ button and what opens at it, or at the pointer. The children are made anew each time it opens. */
function MoreMenu(props: {
  menu: ReturnType<typeof createMenu>;
  label: string;
  buttonLabel: string;
  title: string;
  children: JSX.Element;
}) {
  return (
    <Popover
      open={props.menu.isOpen()}
      onOpenChange={(open) => props.menu.show(open)}
      at={props.menu.at()}
      label={props.label}
      class="session-menu-panel"
      trigger={(triggerProps) => (
        <Button
          {...triggerProps}
          variant="ghost"
          class="session-more"
          aria-label={props.buttonLabel}
          title={props.title}
        >
          ⋮
        </Button>
      )}
    >
      {props.children}
    </Popover>
  );
}

function MenuItem(props: ButtonProps) {
  return (
    <Button
      variant="ghost"
      role="menuitem"
      {...props}
      class={["session-menu-item", props.class].filter(Boolean).join(" ")}
    />
  );
}

/** What can be done with a session. Choosing its project takes the place of the rest. */
function SessionMenu(props: {
  session: SessionSummary;
  close: () => void;
  onRename: () => void;
  onDelete: () => void;
}) {
  const [choosingProject, setChoosingProject] = createSignal(false);
  const running = () => props.session.status === "running";

  function move(projectId: string | null) {
    props.close();
    void moveSession(props.session.id, projectId);
  }

  function moveToNewProject() {
    props.close();
    setProjectDraft({ name: "", folders: props.session.roots.map((r) => r.path), sessions: [props.session.id] });
  }

  /** The dialog is about the session on screen, so this one is shown first. */
  async function changeFolders() {
    const { id, roots } = props.session;
    props.close();
    await selectSession(id);
    if (id !== activeId()) return; // it could not be opened, which the sidebar says
    if (isNarrow()) setSidebarOpen(false);
    setWorkspaceTask(roots.length > 0 ? "add" : "attach");
  }

  const Projects = () => (
    <div class="session-menu" role="menu" aria-label="Move to project">
      <div class="session-menu-list">
        <For each={projects()}>
          {(p) => (
            <MenuItem
              role="menuitemradio"
              aria-checked={p.id === props.session.projectId}
              title={[p.name, ...p.folders].join("\n")}
              onClick={() => (p.id === props.session.projectId ? props.close() : move(p.id))}
            >
              <FolderIcon />
              <span class="session-title">{p.name}</span>
              <Show when={p.id === props.session.projectId}>
                <CheckIcon />
              </Show>
            </MenuItem>
          )}
        </For>
      </div>
      <Show when={projects()?.length}>
        <hr class="session-menu-sep" />
      </Show>
      <MenuItem onClick={moveToNewProject}>New project…</MenuItem>
      <Show when={props.session.projectId}>
        <MenuItem onClick={() => move(null)}>Take out of the project</MenuItem>
      </Show>
    </div>
  );

  return (
    <Show when={!choosingProject()} fallback={<Projects />}>
      <div class="session-menu" role="menu">
        <MenuItem onClick={props.onRename}>Rename</MenuItem>
        <Show when={projects()}>
          <MenuItem onClick={() => setChoosingProject(true)}>Move to project…</MenuItem>
        </Show>
        <MenuItem
          disabled={running()}
          title={running() ? "Wait for the current turn to finish" : undefined}
          onClick={() => void changeFolders()}
        >
          {props.session.roots.length > 0 ? "Add folder…" : "Add workspace…"}
        </MenuItem>
        <Show when={sessions()?.canCreate !== false}>
          <MenuItem
            onClick={() => {
              const { id } = props.session;
              props.close();
              void forkSessionById(id);
            }}
          >
            Fork
          </MenuItem>
        </Show>
        <hr class="session-menu-sep" />
        <MenuItem class="danger" onClick={props.onDelete}>
          Delete
        </MenuItem>
      </div>
    </Show>
  );
}

function SessionRow(props: { session: SessionSummary; depth: 0 | 1 }) {
  const [confirming, setConfirming] = createSignal(false);
  const menu = createMenu();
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
    menu.show(false);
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
    <li
      class="session"
      data-active={active()}
      data-depth={props.depth}
      data-menu-open={menu.isOpen()}
      onContextMenu={(e) => {
        // While the row is a text field or a question, it has no menu of its own.
        if (!editing() && !confirming()) menu.onContextMenu(e);
      }}
    >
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
            <MoreMenu
              menu={menu}
              label={`Session actions for ${sessionTitle(props.session)}`}
              buttonLabel={`More actions for “${sessionTitle(props.session)}”`}
              title="Rename, move to a project, add a folder, fork, or delete"
            >
              <SessionMenu
                session={props.session}
                close={() => menu.show(false)}
                onRename={beginRename}
                onDelete={() => {
                  menu.show(false);
                  setConfirming(true);
                }}
              />
            </MoreMenu>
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

/** The heading of a group. A project can be changed from its menu, and other folders with sessions made into one. */
function GroupHead(props: { group: SidebarGroup }) {
  const menu = createMenu();
  const hasMenu = () => projects() && (props.group.project !== undefined || props.group.paths.length > 0);

  function edit() {
    menu.show(false);
    const { project, name, paths, sessions } = props.group;
    // The sessions of a project are in it already.
    setProjectDraft({
      id: project?.id,
      name,
      folders: paths,
      sessions: project ? undefined : sessions.map((s) => s.id),
    });
  }

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the right button is a shortcut to the menu, which has a button of its own
    <div
      class="ws-head"
      data-menu-open={menu.isOpen()}
      onContextMenu={(e) => {
        if (hasMenu()) menu.onContextMenu(e);
      }}
    >
      <h3 title={props.group.paths.join("\n")} data-project={props.group.project !== undefined}>
        <Show when={props.group.project}>
          <FolderIcon />
        </Show>
        <span class="ws-name">{props.group.name}</span>
      </h3>
      <Show when={hasMenu()}>
        <MoreMenu
          menu={menu}
          label={`Actions for ${props.group.name}`}
          buttonLabel={`More actions for ${props.group.name}`}
          title={props.group.project ? "New session or project settings" : "Make a project of these folders"}
        >
          <div class="session-menu" role="menu">
            <Show when={props.group.project} fallback={<MenuItem onClick={edit}>Make a project…</MenuItem>}>
              {(project) => (
                <>
                  <MenuItem
                    onClick={() => {
                      const projectId = project().id;
                      menu.show(false);
                      setNewSession({ projectId });
                    }}
                  >
                    New session…
                  </MenuItem>
                  <MenuItem onClick={edit}>Project settings…</MenuItem>
                </>
              )}
            </Show>
          </div>
        </MoreMenu>
      </Show>
    </div>
  );
}

/** The sessions the server has, grouped by project and workspace, with a tree for forks and sticky bottom-left Settings. */
export function Sidebar() {
  const groups = createMemo(() => groupSessions(sessions()?.sessions ?? [], projects()));
  // The groups are rebuilt at every change, so they are followed by their key (a string, which `For`
  // compares by value) and not as objects: a group, and the rows in it, stay what they were.
  const keys = createMemo(() => groups().map((g) => g.key));
  const orderedGroups = createMemo(() => {
    const out = new Map<string, SidebarGroup & { depths: Map<string, 0 | 1> }>();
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
        <Button variant="ghost" class="sidebar-new" onClick={() => setNewSession({})}>
          <span aria-hidden="true">+</span> New session
        </Button>
      </Show>
      <Show when={projects()}>
        <Button variant="ghost" class="sidebar-new" onClick={() => setProjectDraft({ name: "", folders: [] })}>
          <span aria-hidden="true">+</span> New project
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
                    <Show when={group()}>{(g) => <GroupHead group={g()} />}</Show>
                    <ul class="plain">
                      <For each={group()?.sessions ?? []}>
                        {(s) => <SessionRow session={s} depth={group()?.depths.get(s.id) ?? 0} />}
                      </For>
                    </ul>
                    <Show when={group()?.sessions.length === 0}>
                      <p class="muted ws-empty">No sessions yet.</p>
                    </Show>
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
