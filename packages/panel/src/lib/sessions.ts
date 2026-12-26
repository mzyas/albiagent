import type { ProjectInfo, SessionSummary, SessionsResponse } from "../protocol.ts";

export function sessionTitle(s: Pick<SessionSummary, "title">): string {
  return s.title || "New session";
}

/** How long ago, as a count of the largest unit that fits; null from two weeks on, where the date says more. */
function elapsed(ms: number, now: number): { count: number; unit: "m" | "h" | "d" } | "now" | null {
  const seconds = Math.max(0, Math.round((now - ms) / 1000));
  if (seconds < 60) return "now";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return { count: minutes, unit: "m" };
  const hours = Math.round(minutes / 60);
  if (hours < 24) return { count: hours, unit: "h" };
  const days = Math.round(hours / 24);
  return days < 14 ? { count: days, unit: "d" } : null;
}

const UNIT_WORDS = { m: "min", h: "h", d: "d" } as const;

// One formatter: building it costs far more than using it, and the sidebar asks once for every old session.
const SHORT_DATE = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
const shortDate = (ms: number) => (Number.isFinite(ms) ? SHORT_DATE.format(ms) : "");

/** How long ago, in the fewest words: "just now", "5 min ago", "3 h ago", "2 d ago", then the date. */
export function formatAgo(ms: number, now = Date.now()): string {
  const ago = elapsed(ms, now);
  if (ago === "now") return "just now";
  return ago ? `${ago.count} ${UNIT_WORDS[ago.unit]} ago` : shortDate(ms);
}

/** The same in the width a session row has: "now", "5m", "3h", "2d", then the date. */
export function formatAgoShort(ms: number, now = Date.now()): string {
  const ago = elapsed(ms, now);
  if (ago === "now") return ago;
  return ago ? `${ago.count}${ago.unit}` : shortDate(ms);
}

/** The same folder written two ways (slashes, a trailing one, the case of a Windows drive path) is one key. */
export function workspaceKey(cwd: string): string {
  const unified = cwd.replace(/\\/g, "/").replace(/\/+$/, "");
  return /^[a-z]:/i.test(unified) || unified.startsWith("//") ? unified.toLowerCase() : unified;
}

function segments(cwd: string): string[] {
  return cwd.split(/[\\/]+/).filter(Boolean);
}

export interface WorkspaceGroup {
  /** The same for the same folders, however they are written and in whatever order a session has them. */
  key: string;
  /** The folders, as the newest session has them. There are none without a workspace. */
  paths: string[];
  /** The folders' names, with their parents too when two groups would otherwise look the same. */
  name: string;
  /** Newest first. */
  sessions: SessionSummary[];
}

/** One heading of the sidebar and what is under it: a project, or folders that sessions in no project work in. */
export interface SidebarGroup extends WorkspaceGroup {
  project?: ProjectInfo;
}

/**
 * The projects, whether they have sessions or not, and then the other sessions by folder. The project with the most
 * recently used session is first; one without any counts from when it was made.
 */
export function groupSessions(
  sessions: readonly SessionSummary[],
  projects: readonly ProjectInfo[] = [],
): SidebarGroup[] {
  const inProject = new Map<string, SessionSummary[]>(projects.map((p) => [p.id, []]));
  const others: SessionSummary[] = [];
  for (const s of sessions) (inProject.get(s.projectId ?? "") ?? others).push(s);
  const used = (g: { project: ProjectInfo; sessions: SessionSummary[] }) =>
    g.sessions[0]?.updatedAt ?? g.project.createdAt;
  const named = projects
    .map((project) => ({
      key: `project:${project.id}`,
      paths: project.folders,
      name: project.name,
      sessions: newestFirst(inProject.get(project.id) ?? []),
      project,
    }))
    .sort((a, b) => used(b) - used(a));
  return [...named, ...groupByWorkspace(others)];
}

const newestFirst = (sessions: readonly SessionSummary[]) =>
  [...sessions].sort((a, b) => b.updatedAt - a.updatedAt || (a.id < b.id ? 1 : -1));

/** Sessions grouped by the folders they work in, the group with the most recently used session first. */
export function groupByWorkspace(sessions: readonly SessionSummary[]): WorkspaceGroup[] {
  const groups = new Map<string, WorkspaceGroup>();
  const named = (names: string[]) => names.sort().join(" + ");
  for (const s of newestFirst(sessions)) {
    const paths = s.roots.map((r) => r.path);
    const key = paths.map(workspaceKey).sort().join("\n");
    const group = groups.get(key);
    if (group) group.sessions.push(s);
    else groups.set(key, { key, paths, name: named(s.roots.map((r) => r.name)) || "No workspace", sessions: [s] });
  }
  const all = [...groups.values()];
  const count = new Map<string, number>();
  for (const g of all) {
    if (g.paths.length > 0) count.set(g.name, (count.get(g.name) ?? 0) + 1);
  }
  for (const g of all) {
    if (g.paths.length > 0 && (count.get(g.name) ?? 0) > 1) {
      g.name = named(g.paths.map((p) => segments(p).slice(-2).join("/")));
    }
  }
  return all;
}

/**
 * The session to show: the one already shown if it still exists, then the one the user looked at last,
 * then the server's default, then the newest. Null when there is none (a new one has to be started).
 */
export function chooseActive(list: SessionsResponse, current: string | null, preferred: string | null): string | null {
  const ids = new Set(list.sessions.map((s) => s.id));
  for (const id of [current, preferred, list.primary]) {
    if (id && ids.has(id)) return id;
  }
  return list.sessions[0]?.id ?? null;
}

/** How many sessions are waiting for the user to answer a tool call. */
export function waitingCount(sessions: readonly SessionSummary[]): number {
  return sessions.filter((s) => s.pending > 0).length;
}

export interface SidebarSessionNode {
  readonly session: SessionSummary;
  readonly depth: 0 | 1;
}

function resolveRootSessionId(start: SessionSummary, byId: ReadonlyMap<string, SessionSummary>): string {
  const seen = new Set<string>([start.id]);
  let cur = start;
  while (cur.forkedFrom?.sessionId) {
    const parent = byId.get(cur.forkedFrom.sessionId);
    if (!parent) break;
    if (seen.has(parent.id)) {
      // Cycle guard: keep rows at top level instead of looping or dropping entries.
      return start.id;
    }
    seen.add(parent.id);
    cur = parent;
  }
  return cur.id;
}

/**
 * Orders a workspace group's sessions (already sorted newest first) so forked children appear indented
 * directly beneath their in-workspace root ancestor, capped at one visual indent level (`depth: 1`).
 */
export function orderWorkspaceSessions(sessions: readonly SessionSummary[]): SidebarSessionNode[] {
  if (sessions.length === 0) return [];
  const byId = new Map<string, SessionSummary>();
  for (const s of sessions) byId.set(s.id, s);

  const roots: SessionSummary[] = [];
  const childrenByRoot = new Map<string, SessionSummary[]>();

  for (const s of sessions) {
    const rootId = resolveRootSessionId(s, byId);
    if (rootId === s.id) {
      roots.push(s);
    } else {
      const bucket = childrenByRoot.get(rootId);
      if (bucket) bucket.push(s);
      else childrenByRoot.set(rootId, [s]);
    }
  }

  const ordered: SidebarSessionNode[] = [];
  for (const root of roots) {
    ordered.push({ session: root, depth: 0 });
    const kids = childrenByRoot.get(root.id);
    if (kids) {
      for (const child of kids) ordered.push({ session: child, depth: 1 });
    }
  }
  return ordered;
}
