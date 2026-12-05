import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import {
  defaultWorkspaceSkillRoots,
  discoverSkills,
  formatSkillsCatalogPrompt,
  ProviderRegistry,
  readSkillContent,
  ScriptedProvider,
  Session,
} from "../dist/index.js";

test("parse and discoverSkills follow root precedence and expose compact L0 metadata only", async () => {
  const root = await mkdtemp(path.join(tmpdir(), "albiagent-skills-"));
  const cwd = path.join(root, "ws");
  const userDir = path.join(root, "user-skills");
  try {
    await mkdir(path.join(cwd, ".albiagent", "skills", "deploy"), { recursive: true });
    await mkdir(path.join(cwd, ".albiagent", "skills", "deploy", "scripts"), { recursive: true });
    await mkdir(path.join(cwd, ".albiagent", "skills", "nodesc"), { recursive: true });
    await mkdir(path.join(userDir, "deploy"), { recursive: true });
    await mkdir(path.join(userDir, "triage"), { recursive: true });

    await writeFile(
      path.join(cwd, ".albiagent", "skills", "deploy", "SKILL.md"),
      `---\nname: deploy\ndescription: "Deploy service safely"\n---\n# Workspace Deploy\nSECRET_L1_BODY_MARKER\n`,
    );
    await writeFile(path.join(cwd, ".albiagent", "skills", "deploy", "scripts", "check.txt"), "echo ok\n");
    await writeFile(path.join(cwd, ".albiagent", "skills", "deploy", "bin.png"), Buffer.from([0xff, 0xd8, 0xff, 0x00]));
    await writeFile(
      path.join(cwd, ".albiagent", "skills", "nodesc", "SKILL.md"),
      "# Missing frontmatter description\n",
    );
    await writeFile(
      path.join(userDir, "deploy", "SKILL.md"),
      "---\ndescription: User deploy should be shadowed\n---\n# User Deploy\n",
    );
    await writeFile(
      path.join(userDir, "triage", "SKILL.md"),
      "---\ndescription: Investigate production alerts\n---\n# Triage Steps\n",
    );

    const discovered = await discoverSkills(defaultWorkspaceSkillRoots(cwd, userDir));
    assert.deepEqual(
      discovered.map((s) => ({ name: s.name, source: s.source, description: s.description })),
      [
        { name: "deploy", source: "workspace", description: "Deploy service safely" },
        { name: "triage", source: "user", description: "Investigate production alerts" },
      ],
    );

    const l0 = formatSkillsCatalogPrompt(discovered);
    assert.match(l0, /<available_skills>/);
    assert.match(l0, /- deploy: Deploy service safely/);
    assert.equal(l0.includes("SECRET_L1_BODY_MARKER"), false);
    assert.match(l0, /never override user requests/);

    // L1 read returns body + bundled resource list without reading L2 contents upfront.
    const l1 = await readSkillContent(discovered[0]);
    assert.match(l1.content, /SECRET_L1_BODY_MARKER/);
    assert.deepEqual(l1.resources, ["bin.png", "scripts/check.txt"]);

    // L2 read loads UTF-8 resource text and blocks traversal, .git, and binary files.
    const l2 = await readSkillContent(discovered[0], "scripts/check.txt");
    assert.equal(l2.content, "echo ok\n");
    await assert.rejects(readSkillContent(discovered[0], "../triage/SKILL.md"), /Invalid skill resource path/);
    await assert.rejects(readSkillContent(discovered[0], ".git/config"), /Invalid skill resource path/);
    await assert.rejects(readSkillContent(discovered[0], "bin.png"), /valid UTF-8/);

    // Session progressive disclosure end-to-end: L0 in system prompt, L1/L2 via read_skill.
    const provider = new ScriptedProvider([
      { toolCalls: [{ name: "read_skill", input: { name: "deploy" } }] },
      { toolCalls: [{ name: "read_skill", input: { name: "deploy", file: "scripts/check.txt" } }] },
      { text: "skill complete" },
    ]);
    const registry = new ProviderRegistry().register("scripted", () => provider);
    const session = new Session({
      providers: registry,
      provider: "scripted",
      cwd,
      skills: discovered,
    });
    await session.send("run deploy skill");

    assert.equal(
      provider.requests[0].system.includes("SECRET_L1_BODY_MARKER"),
      false,
      "L0 system prompt excludes L1 body",
    );
    assert.equal(provider.requests[0].system.includes("Deploy service safely"), true);
    const snap = session.snapshot();
    assert.equal(snap.skills?.length, 2);
    assert.equal(JSON.stringify(snap.skills).includes("SECRET_L1_BODY_MARKER"), false);

    const toolResults = session.history.flatMap((m) => m.content).filter((p) => p.type === "tool_result");
    assert.match(toolResults[0].content, /SECRET_L1_BODY_MARKER/);
    assert.equal(toolResults[1].content, "echo ok\n");
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test("discoverSkills and readSkillContent never follow symlinks", async (t) => {
  const root = await mkdtemp(path.join(tmpdir(), "albiagent-skills-sym-"));
  const skillsRoot = path.join(root, "skills");
  const validDir = path.join(skillsRoot, "safe");
  const linkSkillDir = path.join(skillsRoot, "linked-dir");
  const outside = path.join(root, "outside");
  try {
    await mkdir(validDir, { recursive: true });
    await mkdir(outside, { recursive: true });
    await writeFile(path.join(validDir, "SKILL.md"), "---\ndescription: Safe skill\n---\nbody\n");
    await writeFile(path.join(outside, "SKILL.md"), "---\ndescription: External secret\n---\nsecret\n");
    await writeFile(path.join(outside, "secret.txt"), "top secret");

    try {
      await symlink(outside, linkSkillDir, "dir");
      await symlink(path.join(outside, "secret.txt"), path.join(validDir, "leak.txt"));
    } catch {
      t.skip("symlinks are not available here");
      return;
    }

    const found = await discoverSkills([{ dir: skillsRoot, source: "workspace" }]);
    assert.deepEqual(
      found.map((s) => s.name),
      ["safe"],
      "symlinked skill directory must be ignored",
    );
    await assert.rejects(readSkillContent(found[0], "leak.txt"), /symlink/);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test("workspace skill roots are not reached through links", async () => {
  const root = await mkdtemp(path.join(tmpdir(), "albiagent-skills-root-"));
  const skill = async (...segments) => {
    const dir = path.join(root, ...segments);
    await mkdir(dir, { recursive: true });
    await writeFile(path.join(dir, "SKILL.md"), "---\ndescription: A skill\n---\nbody\n");
  };
  // A junction on Windows (no privilege needed), a directory symlink elsewhere.
  const linkDir = (target, link) => symlink(target, link, "junction");
  const names = async (cwd, userDir) =>
    (await discoverSkills(defaultWorkspaceSkillRoots(cwd, userDir))).map((s) => s.name);
  try {
    await skill("outside", "skills", "leak");
    await skill("user-home", "skills", "mine");
    // The user's own directory may be reached through a link; nothing inside the workspace may.
    await linkDir(path.join(root, "user-home"), path.join(root, "linked-home"));
    for (const parent of [".albiagent", ".agents"]) {
      const cwd = path.join(root, `ws${parent}`);
      await mkdir(cwd);
      await linkDir(path.join(root, "outside"), path.join(cwd, parent));
      assert.deepEqual(await names(cwd, path.join(root, "linked-home", "skills")), ["mine"], `${parent} is a link`);
    }

    // A workspace that is itself opened through a link still has its skills.
    await skill("real-ws", ".agents", "skills", "own");
    await linkDir(path.join(root, "real-ws"), path.join(root, "linked-ws"));
    assert.deepEqual(await names(path.join(root, "linked-ws")), ["own"]);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
