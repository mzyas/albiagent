import assert from "node:assert/strict";
import { mkdir, mkdtemp, readdir, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { builtinTools, resolveInside } from "../dist/index.js";

const SECRET = "TOPSECRET needle\n";

/** Runs a built-in tool the way the session does: the input goes through the schema first. */
async function call(name, input, cwd) {
  const t = builtinTools.find((x) => x.name === name);
  return t.run(t.input.parse(input), { cwd });
}

/** A workspace and a directory next to it that holds a file no tool may touch. */
async function linkedWorkspace() {
  const base = await mkdtemp(path.join(tmpdir(), "albiagent-links-"));
  const cwd = path.join(base, "ws");
  const outside = path.join(base, "outside");
  await mkdir(path.join(cwd, "src"), { recursive: true });
  await mkdir(outside);
  await writeFile(path.join(cwd, "src", "a.txt"), "inside needle\n");
  await writeFile(path.join(outside, "secret.txt"), SECRET);
  return {
    base,
    cwd,
    outside,
    async untouched() {
      assert.equal(await readFile(path.join(outside, "secret.txt"), "utf8"), SECRET);
      assert.deepEqual(await readdir(outside), ["secret.txt"]);
    },
    done: () => rm(base, { recursive: true, force: true }),
  };
}

/** A junction on Windows, which needs no privilege; an ordinary symlink elsewhere. */
const linkDir = (target, link) => symlink(target, link, "junction");

const refused = (name, input, cwd) => assert.rejects(call(name, input, cwd), /escapes the workspace/, name);

test("tools do not follow a directory link out of the workspace", async () => {
  const w = await linkedWorkspace();
  try {
    await linkDir(w.outside, path.join(w.cwd, "out"));
    await refused("read_file", { path: "out/secret.txt" }, w.cwd);
    await refused("list_dir", { path: "out" }, w.cwd);
    await refused("grep", { pattern: "needle", path: "out" }, w.cwd);
    await refused("grep", { pattern: "needle", path: "out/secret.txt" }, w.cwd);
    await refused("write_file", { path: "out/new.txt", contents: "x" }, w.cwd);
    await refused("write_file", { path: "out/deeper/new.txt", contents: "x" }, w.cwd);
    await refused("edit_file", { path: "out/secret.txt", old_string: "TOPSECRET", new_string: "x" }, w.cwd);
    await w.untouched();
  } finally {
    await w.done();
  }
});

test("tools do not follow a file link out of the workspace", async (t) => {
  const w = await linkedWorkspace();
  try {
    const secret = path.join(w.outside, "secret.txt");
    try {
      await symlink(secret, path.join(w.cwd, "key.txt"), "file");
    } catch {
      t.skip("file symlinks are not available here");
      return;
    }
    await symlink(path.relative(w.cwd, secret), path.join(w.cwd, "relative.txt"), "file");
    // A link to a file that does not exist yet: writing through it would create the file outside.
    await symlink(path.join(w.outside, "not-yet.txt"), path.join(w.cwd, "dangling.txt"), "file");
    for (const name of ["key.txt", "relative.txt", "dangling.txt"]) {
      await refused("read_file", { path: name }, w.cwd);
      await refused("write_file", { path: name, contents: "x" }, w.cwd);
    }
    await refused("grep", { pattern: "needle", path: "key.txt" }, w.cwd);
    await refused("edit_file", { path: "key.txt", old_string: "TOPSECRET", new_string: "x" }, w.cwd);
    await w.untouched();
  } finally {
    await w.done();
  }
});

test("tools follow links that stay inside the workspace, also when the workspace is reached by a link", async () => {
  const w = await linkedWorkspace();
  try {
    await linkDir(path.join(w.cwd, "src"), path.join(w.cwd, "alias"));
    const viaLink = path.join(w.base, "ws-link");
    await linkDir(w.cwd, viaLink);
    for (const root of [w.cwd, viaLink]) {
      assert.equal(await call("read_file", { path: "alias/a.txt" }, root), "inside needle\n");
      assert.match(await call("grep", { pattern: "inside" }, root), /^src\/a\.txt:1: inside needle/);
      await call("write_file", { path: "alias/new/b.txt", contents: "b" }, root);
      // The path is returned as named, so messages and relative results keep the workspace's spelling.
      assert.equal(resolveInside(root, "alias/a.txt"), path.join(root, "alias", "a.txt"));
    }
  } finally {
    await w.done();
  }
});
