import assert from "node:assert/strict";
import test from "node:test";
import { addFolders, makePrimary } from "../src/lib/projects.ts";
import type { SessionsResponse } from "../src/protocol.ts";
import { moveSession, projectById, projects, saveProject } from "../src/state/projects.ts";
import { loadSessions, sessionError } from "../src/state/sessions.ts";

test("addFolders adds a folder once, however it is written", () => {
  const had = ["C:\\Work\\Api"];
  assert.deepEqual(addFolders(had, ["c:/work/api/", "D:\\web", "d:/web"]), ["C:\\Work\\Api", "D:\\web"]);
  assert.deepEqual(had, ["C:\\Work\\Api"]);
});

test("makePrimary puts a folder first and keeps the order of the others", () => {
  assert.deepEqual(makePrimary(["a", "b", "c"], 2), ["c", "a", "b"]);
  assert.deepEqual(makePrimary(["a", "b"], 5), ["a", "b"]);
});

test("a change to a project is sent, and what did not work out for a session is shown", async (t) => {
  const list: SessionsResponse = {
    sessions: [],
    projects: [{ id: "p 1", name: "App", folders: ["/work/app"], createdAt: 1 }],
    workspaces: [],
    primary: null,
    canCreate: true,
    defaultFolders: [],
    defaultWorkspaceMode: "none",
  };
  const sent: [string, unknown][] = [];
  assert.equal(projects(), undefined);
  t.mock.method(globalThis, "fetch", async (url: string, init?: RequestInit) => {
    if (init?.method === "GET") return Response.json(list);
    const body = JSON.parse(String(init?.body));
    // The page starts a session of its own when there is none.
    if (url === "/sessions") return Response.json({ session: { id: "s1" } });
    sent.push([url, body]);
    if (body.name === "bad") return Response.json({ error: "Give the project a name." }, { status: 400 });
    return Response.json({ project: list.projects?.[0], warnings: body.projectId ? ["s1 kept its folder."] : [] });
  });
  await loadSessions();
  assert.equal(projectById("p 1")?.name, "App");
  assert.equal(projectById(undefined), undefined);

  assert.equal(await saveProject(undefined, { name: "New", folders: [], sessions: ["s1"] }), null);
  assert.equal(await saveProject("p 1", { name: "bad", folders: [] }), "Give the project a name.");
  await moveSession("s1", "p 1");
  assert.equal(sessionError(), "s1 kept its folder.");
  await moveSession("s1", null);
  assert.equal(sessionError(), "");
  assert.deepEqual(sent, [
    ["/projects", { name: "New", folders: [], sessions: ["s1"] }],
    ["/projects/p%201", { name: "bad", folders: [] }],
    ["/sessions/s1/project", { projectId: "p 1" }],
    ["/sessions/s1/project", { projectId: null }],
  ]);
});
