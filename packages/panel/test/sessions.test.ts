import assert from "node:assert/strict";
import test from "node:test";
import {
  chooseActive,
  formatAgo,
  formatAgoShort,
  groupByWorkspace,
  groupSessions,
  orderWorkspaceSessions,
  sessionTitle,
  waitingCount,
  workspaceKey,
} from "../src/lib/sessions.ts";
import { folderName } from "../src/lib/workspace.ts";
import type { SessionSummary, SessionsResponse } from "../src/protocol.ts";
import { activeId, defaultFolders, loadSessions } from "../src/state/sessions.ts";

/** The folders at `paths`, each called by its last part. */
const roots = (...paths: string[]) => paths.map((path) => ({ name: folderName(path), path }));

let n = 0;
function summary(over: Partial<SessionSummary> = {}): SessionSummary {
  n++;
  const cwd = over.cwd ?? "/work/app";
  return {
    id: `s${n}`,
    title: "",
    cwd,
    roots: cwd ? roots(cwd) : [],
    provider: "p",
    model: "m",
    createdAt: 1000,
    updatedAt: 1000,
    messageCount: 0,
    live: false,
    status: "idle",
    pending: 0,
    ...over,
  };
}

function list(sessions: SessionSummary[], primary: string | null = null): SessionsResponse {
  return {
    sessions,
    workspaces: [],
    primary,
    canCreate: true,
    defaultFolders: ["/work/app"],
    defaultWorkspaceMode: "coding",
  };
}

test("sessionTitle names a session that has no message yet", () => {
  assert.equal(sessionTitle({ title: "fix the build" }), "fix the build");
  assert.equal(sessionTitle({ title: "" }), "New session");
});

test("formatAgo uses the fewest words and falls back to a date", () => {
  const now = Date.UTC(2026, 10, 22, 12, 0, 0);
  assert.equal(formatAgo(now - 5_000, now), "just now");
  assert.equal(formatAgo(now + 5_000, now), "just now", "a clock a little ahead is not an error");
  assert.equal(formatAgo(now - 5 * 60_000, now), "5 min ago");
  assert.equal(formatAgo(now - 3 * 3_600_000, now), "3 h ago");
  assert.equal(formatAgo(now - 2 * 86_400_000, now), "2 d ago");
  assert.doesNotMatch(formatAgo(now - 30 * 86_400_000, now), /ago/);
});

test("formatAgoShort fits a session row: a number and a unit, then the date", () => {
  const now = Date.UTC(2026, 10, 22, 12, 0, 0);
  assert.equal(formatAgoShort(now - 5_000, now), "now");
  assert.equal(formatAgoShort(now - 12 * 60_000, now), "12m");
  assert.equal(formatAgoShort(now - 3 * 3_600_000, now), "3h");
  assert.equal(formatAgoShort(now - 2 * 86_400_000, now), "2d");
  const old = now - 30 * 86_400_000;
  assert.equal(formatAgoShort(old, now), formatAgo(old, now));
});

test("workspaceKey treats one folder written two ways as one, and keeps Unix case", () => {
  assert.equal(workspaceKey("C:\\Work\\App\\"), workspaceKey("c:/work/app"));
  assert.notEqual(workspaceKey("/Work/app"), workspaceKey("/work/app"));
  assert.equal(workspaceKey("/work/app/"), "/work/app");
});

test("groupByWorkspace puts the workspace used last first and each group's newest session first", () => {
  const a1 = summary({ cwd: "/work/api", updatedAt: 100 });
  const a2 = summary({ cwd: "/work/api", updatedAt: 300 });
  const w1 = summary({ cwd: "/work/web", updatedAt: 200 });
  const groups = groupByWorkspace([a1, w1, a2]);
  assert.deepEqual(
    groups.map((g) => [g.name, g.sessions.map((s) => s.id)]),
    [
      ["api", [a2.id, a1.id]],
      ["web", [w1.id]],
    ],
  );
});

test("groupByWorkspace merges spellings of one folder and tells same-named folders apart", () => {
  const merged = groupByWorkspace([summary({ cwd: "C:\\Work\\App" }), summary({ cwd: "c:/work/app/" })]);
  assert.equal(merged.length, 1);
  assert.equal(merged[0]?.sessions.length, 2);

  const apart = groupByWorkspace([
    summary({ cwd: "/home/me/app" }),
    summary({ cwd: "/srv/app" }),
    summary({ cwd: "/srv/other" }),
  ]);
  assert.deepEqual(apart.map((g) => g.name).sort(), ["me/app", "other", "srv/app"]);
  assert.deepEqual(groupByWorkspace([]), []);
});

test("groupByWorkspace puts sessions in the same folders together, in whatever order they have them", () => {
  const both = summary({ roots: roots("/work/web", "/work/api"), updatedAt: 300 });
  const turned = summary({ roots: roots("/work/api", "/work/web/"), updatedAt: 200 });
  const alone = summary({ cwd: "/work/api", updatedAt: 100 });
  const groups = groupByWorkspace([turned, both, alone]);
  assert.deepEqual(
    groups.map((g) => [g.name, g.paths, g.sessions.map((s) => s.id)]),
    [
      ["api + web", ["/work/web", "/work/api"], [both.id, turned.id]],
      ["api", ["/work/api"], [alone.id]],
    ],
  );
  assert.equal(new Set(groups.map((g) => g.key)).size, 2);
});

test("groupByWorkspace tells same-named sets of folders apart", () => {
  const groups = groupByWorkspace([
    summary({ roots: roots("/a/api", "/a/web") }),
    summary({ roots: roots("/b/api", "/b/web") }),
    summary({ roots: [{ name: "site", path: "/a/web" }, ...roots("/a/docs")] }),
  ]);
  assert.deepEqual(groups.map((g) => g.name).sort(), ["a/api + a/web", "b/api + b/web", "docs + site"]);
});

test("chooseActive keeps what is shown, then the last viewed, then the default, then the newest", () => {
  const a = summary({ updatedAt: 10 });
  const b = summary({ updatedAt: 20 });
  const c = summary({ updatedAt: 5 });
  const l = list([b, a, c], c.id);
  assert.equal(chooseActive(l, a.id, b.id), a.id, "the one in view stays");
  assert.equal(chooseActive(l, "gone", b.id), b.id, "else the one looked at last");
  assert.equal(chooseActive(l, null, "gone"), c.id, "else the server's default");
  assert.equal(chooseActive(list([b, a], null), null, null), b.id, "else the first, which is the newest");
  assert.equal(chooseActive(list([], null), "x", "y"), null);
  assert.equal(chooseActive(list([a], "stale"), null, null), a.id, "a default that is not listed is ignored");
});

test("waitingCount counts sessions with a tool call waiting", () => {
  assert.equal(waitingCount([summary(), summary({ pending: 2 }), summary({ pending: 1 })]), 2);
  assert.equal(waitingCount([]), 0);
});

test("groupByWorkspace groups sessions without a workspace under No workspace", () => {
  const groups = groupByWorkspace([summary({ cwd: "" }), summary({ cwd: "/srv/app" }), summary({ cwd: "" })]);
  const noWs = groups.find((g) => g.paths.length === 0);
  assert.ok(noWs);
  assert.equal(noWs.name, "No workspace");
  assert.equal(noWs.sessions.length, 2);
  assert.equal(groups.length, 2);
});

test("SessionSummary retains optional forkedFrom provenance across grouping", () => {
  const parent = summary({ id: "p1", cwd: "/work/app", updatedAt: 100 });
  const fork = summary({
    id: "f1",
    cwd: "/work/app",
    updatedAt: 200,
    forkedFrom: { sessionId: "p1", nodeId: "n_42", at: 200 },
  });
  const groups = groupByWorkspace([parent, fork]);
  assert.equal(groups[0]?.sessions[0]?.id, "f1");
  assert.deepEqual(groups[0]?.sessions[0]?.forkedFrom, { sessionId: "p1", nodeId: "n_42", at: 200 });
});

test("orderWorkspaceSessions places forked children under their parent and caps visual depth at 1", () => {
  const rootOld = summary({ id: "r_old", updatedAt: 100 });
  const child1 = summary({ id: "c1", updatedAt: 200, forkedFrom: { sessionId: "r_old", at: 200 } });
  const grandChild = summary({ id: "gc1", updatedAt: 300, forkedFrom: { sessionId: "c1", at: 300 } });
  const rootNew = summary({ id: "r_new", updatedAt: 250 });
  const orphan = summary({ id: "orp", updatedAt: 150, forkedFrom: { sessionId: "other-ws", at: 150 } });

  const grouped = groupByWorkspace([rootOld, child1, grandChild, rootNew, orphan])[0]?.sessions ?? [];
  const ordered = orderWorkspaceSessions(grouped);
  assert.deepEqual(
    ordered.map((n) => [n.session.id, n.depth]),
    [
      ["r_new", 0],
      ["orp", 0],
      ["r_old", 0],
      ["gc1", 1],
      ["c1", 1],
    ],
  );
  assert.deepEqual(orderWorkspaceSessions([]), []);
});

test("groupSessions puts projects first, whether they have sessions or not, and the other sessions by folder", () => {
  const project = (id: string, createdAt: number, ...folders: string[]) => ({ id, name: id, folders, createdAt });
  const inA1 = summary({ projectId: "a", cwd: "/work/x", updatedAt: 100 });
  const inA2 = summary({ projectId: "a", cwd: "/work/y", updatedAt: 300 });
  const loose = summary({ cwd: "/work/x", updatedAt: 900 });
  const gone = summary({ projectId: "deleted", cwd: "/work/x", updatedAt: 800 });
  const groups = groupSessions([inA1, loose, inA2, gone], [project("a", 50, "/work/x"), project("empty", 200)]);
  assert.deepEqual(
    groups.map((g) => [g.name, g.project?.id, g.sessions.map((s) => s.id)]),
    [
      ["a", "a", [inA2.id, inA1.id]],
      ["empty", "empty", []],
      ["x", undefined, [loose.id, gone.id]],
    ],
  );
  assert.equal(new Set(groups.map((g) => g.key)).size, 3);
  assert.deepEqual(groupSessions([]), []);
});

test("orderWorkspaceSessions safely handles self-cycles and mutual fork cycles without dropping sessions", () => {
  const selfRef = summary({ id: "self", updatedAt: 300, forkedFrom: { sessionId: "self", at: 300 } });
  const cycA = summary({ id: "cycA", updatedAt: 200, forkedFrom: { sessionId: "cycB", at: 200 } });
  const cycB = summary({ id: "cycB", updatedAt: 100, forkedFrom: { sessionId: "cycA", at: 100 } });
  const ordered = orderWorkspaceSessions([selfRef, cycA, cycB]);
  assert.deepEqual(
    ordered.map((n) => [n.session.id, n.depth]),
    [
      ["self", 0],
      ["cycA", 0],
      ["cycB", 0],
    ],
  );
});

test("with no session to show, one is started where the server says, and dialogs offer its default folders", async (t) => {
  const folders = ["/work/api", "/work/web"];
  const started: unknown[] = [];
  const created = summary({ live: true });
  assert.deepEqual(defaultFolders("/used/before"), ["/used/before"]);
  t.mock.method(globalThis, "fetch", async (_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") {
      return Response.json({ ...list(started.length > 0 ? [created] : []), defaultFolders: folders });
    }
    started.push(JSON.parse(String(init.body)));
    return Response.json({ session: created });
  });
  await loadSessions();
  // Which folders, how many and in what mode is for the server to say.
  assert.deepEqual(started, [{}]);
  assert.equal(activeId(), created.id);
  assert.deepEqual(defaultFolders("/used/before"), folders);
});
