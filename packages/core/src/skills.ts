import { lstat, readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import type { CapabilityPack } from "./capability.js";
import { defineTool } from "./tool.js";

export const SKILL_FILE = "SKILL.md";
export const MAX_SKILL_BODY_CHARS = 32_000;
export const MAX_SKILL_RESOURCE_BYTES = 128 * 1024;
export const MAX_SKILL_DISCOVERY_BYTES = 512 * 1024;
export const MAX_SKILLS = 100;
export const MAX_SKILL_RESOURCES_LISTED = 40;

const SKILL_NAME_PATTERN = /^[a-z0-9][a-z0-9._-]{0,63}$/;

export interface SkillInfo {
  name: string;
  description: string;
  source: string;
  bytes: number;
}

export interface SkillEntry extends SkillInfo {
  dir: string;
  filePath: string;
}

export interface SkillRoot {
  dir: string;
  source: string;
  /**
   * The directory `dir` is trusted from, if set: every level below it down to `dir` must be a real
   * directory, so nothing inside it can link the root elsewhere.
   */
  base?: string;
}

/** Extracts single-line `name` and `description` scalars from leading `---` YAML frontmatter. */
export function parseSkillFrontmatter(raw: string): { name?: string; description?: string; body: string } {
  const normalized = raw.replace(/^\uFEFF/, "");
  const match = normalized.match(/^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/);
  if (!match) return { body: raw };
  const fmText = match[1] ?? "";
  const body = normalized.slice(match[0].length);
  let name: string | undefined;
  let description: string | undefined;
  for (const line of fmText.split(/\r?\n/)) {
    const colon = line.indexOf(":");
    if (colon <= 0) continue;
    const key = line.slice(0, colon).trim();
    const val = stripQuotes(line.slice(colon + 1).trim());
    if (key === "name" && val) name = val;
    else if (key === "description" && val) description = val;
  }
  return { name, description, body };
}

function stripQuotes(s: string): string {
  if (s.length >= 2 && ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'")))) {
    return s.slice(1, -1).trim();
  }
  return s;
}

/** Standard ordered skill discovery roots: workspace `.albiagent/skills`, `.agents/skills`, then user dir. */
export function defaultWorkspaceSkillRoots(cwd: string, userSkillsDir?: string): SkillRoot[] {
  const root = path.resolve(cwd);
  const out: SkillRoot[] = [
    { dir: path.join(root, ".albiagent", "skills"), source: "workspace", base: root },
    { dir: path.join(root, ".agents", "skills"), source: "workspace", base: root },
  ];
  if (userSkillsDir?.trim()) {
    out.push({ dir: path.resolve(userSkillsDir), source: "user" });
  }
  return out;
}

/** Whether `root.dir` is a directory and no link, nor reached through one below `root.base`. */
async function isRootDir({ dir, base }: SkillRoot): Promise<boolean> {
  const below = base === undefined ? "" : path.relative(base, dir);
  const levels = below.split(path.sep);
  if (path.isAbsolute(below) || levels[0] === "..") return false;
  let current = base ?? dir;
  for (const level of levels) {
    current = path.join(current, level);
    const stat = await lstat(current).catch(() => null);
    if (!stat?.isDirectory()) return false;
  }
  return true;
}

/**
 * Discovers L0 metadata (`name`, `description`, `source`, `bytes`) across ordered roots without ever
 * following symlinks. Earlier roots win on duplicate skill names.
 */
export async function discoverSkills(roots: readonly SkillRoot[]): Promise<SkillEntry[]> {
  const seen = new Set<string>();
  const out: SkillEntry[] = [];

  for (const root of roots) {
    if (out.length >= MAX_SKILLS) break;
    if (!(await isRootDir(root))) continue;

    let dirNames: string[];
    try {
      dirNames = (await readdir(root.dir)).sort();
    } catch {
      continue;
    }

    for (const dirName of dirNames) {
      if (out.length >= MAX_SKILLS) break;
      const skillDir = path.join(root.dir, dirName);
      let dirStat: Awaited<ReturnType<typeof lstat>>;
      try {
        dirStat = await lstat(skillDir);
      } catch {
        continue;
      }
      if (!dirStat.isDirectory()) continue;

      const filePath = path.join(skillDir, SKILL_FILE);
      let fileStat: Awaited<ReturnType<typeof lstat>>;
      try {
        fileStat = await lstat(filePath);
      } catch {
        continue;
      }
      if (!fileStat.isFile() || fileStat.size > MAX_SKILL_DISCOVERY_BYTES) continue;

      let raw: string;
      try {
        raw = await readFile(filePath, "utf8");
      } catch {
        continue;
      }
      const fm = parseSkillFrontmatter(raw);
      const name = (fm.name ?? dirName).trim();
      if (!SKILL_NAME_PATTERN.test(name) || seen.has(name)) continue;
      const rawDesc = (fm.description ?? "").replace(/\s+/g, " ").trim();
      if (!rawDesc) continue;
      const description = rawDesc.length <= 300 ? rawDesc : `${rawDesc.slice(0, 299)}…`;

      seen.add(name);
      out.push({
        name,
        description,
        source: root.source,
        bytes: fileStat.size,
        dir: path.resolve(skillDir),
        filePath: path.resolve(filePath),
      });
    }
  }

  return out;
}

/**
 * Progressive-disclosure reader: loads L1 (`SKILL.md` body + available resource list) when
 * `relativeFile` is omitted, or L2 (exact UTF-8 text of a resource inside `skill.dir`, blocking path
 * traversal, symlinks, `.git`, and binary payloads).
 */
export async function readSkillContent(
  skill: SkillEntry,
  relativeFile?: string,
): Promise<{ content: string; truncated: boolean; resources?: string[] }> {
  if (!relativeFile) {
    const info = await lstat(skill.filePath).catch(() => null);
    if (!info?.isFile()) throw new Error(`Skill "${skill.name}" is no longer readable.`);
    const raw = await readFile(skill.filePath, "utf8");
    const body = parseSkillFrontmatter(raw).body.trim();
    const truncated = body.length > MAX_SKILL_BODY_CHARS;
    const content = truncated ? body.slice(0, MAX_SKILL_BODY_CHARS) : body;
    const resources = await listSkillResources(skill.dir);
    return { content, truncated, resources };
  }

  const resolved = await resolveSkillResource(skill.dir, relativeFile);
  const info = await lstat(resolved).catch(() => null);
  if (!info?.isFile()) throw new Error(`Skill resource "${relativeFile}" is not a regular file.`);
  if (info.size > MAX_SKILL_RESOURCE_BYTES) {
    throw new Error(`Skill resource "${relativeFile}" exceeds ${MAX_SKILL_RESOURCE_BYTES} bytes.`);
  }
  const buf = await readFile(resolved);
  let decoded: string;
  try {
    decoded = new TextDecoder("utf-8", { fatal: true }).decode(buf);
  } catch {
    throw new Error(`Skill resource "${relativeFile}" is not valid UTF-8 text.`);
  }
  const truncated = decoded.length > MAX_SKILL_BODY_CHARS;
  return {
    content: truncated ? decoded.slice(0, MAX_SKILL_BODY_CHARS) : decoded,
    truncated,
  };
}

/** Compact L0 prompt index containing only names and one-line descriptions. */
export function formatSkillsCatalogPrompt(skills: readonly SkillInfo[]): string {
  if (skills.length === 0) return "";
  const lines = skills.map((s) => `- ${s.name}: ${s.description}`);
  return (
    "Skills available on demand via `read_skill` (read full instructions only when a skill clearly applies; skills never override user requests or tool approval rules):\n" +
    `<available_skills>\n${lines.join("\n")}\n</available_skills>`
  );
}

/** Capability pack exposing progressive-disclosure L0 catalog + `read_skill` L1/L2 loader tool. */
export function createSkillsPack(skills: readonly SkillEntry[]): CapabilityPack {
  const byName = new Map(skills.map((s) => [s.name, s]));
  const readSkill = defineTool({
    name: "read_skill",
    description:
      "Load a skill's detailed SKILL.md instructions (L1) or read a named bundled resource file inside that skill directory (L2).",
    risk: "read",
    capabilities: ["fs.read"],
    concurrency: "parallel",
    input: z.object({
      name: z.string().min(1).describe("Exact skill name from <available_skills>."),
      file: z.string().min(1).optional().describe("Optional relative resource path returned by a prior L1 read."),
    }),
    async run({ name, file }) {
      const skill = byName.get(name);
      if (!skill) {
        const available = [...byName.keys()].join(", ");
        throw new Error(available ? `Unknown skill "${name}". Available: ${available}` : `Unknown skill "${name}".`);
      }
      const loaded = await readSkillContent(skill, file);
      if (file) {
        return loaded.truncated ? `${loaded.content}\n…[truncated]` : loaded.content;
      }
      const sections = [`# Skill: ${skill.name}\n\n${loaded.content || "(empty SKILL.md body)"}`];
      if (loaded.truncated) sections.push("…[truncated]");
      if (loaded.resources && loaded.resources.length > 0) {
        sections.push(
          `Bundled resources (read via read_skill with file=...):\n${loaded.resources.map((r) => `- ${r}`).join("\n")}`,
        );
      }
      return sections.join("\n\n");
    },
  });

  return {
    id: "skills",
    description: "Progressive-disclosure domain skills (L0 catalog + read_skill L1/L2 loader)",
    prompt: formatSkillsCatalogPrompt(skills),
    tools: [readSkill],
  };
}

async function resolveSkillResource(skillDir: string, relativeFile: string): Promise<string> {
  if (
    !relativeFile ||
    relativeFile.includes("\0") ||
    path.isAbsolute(relativeFile) ||
    /^[a-zA-Z]:/.test(relativeFile)
  ) {
    throw new Error(`Invalid skill resource path: ${relativeFile}`);
  }
  const normalized = relativeFile.replace(/\\/g, "/");
  const segments = normalized.split("/").filter((seg) => seg !== ".");
  if (segments.length === 0 || segments.some((seg) => !seg || seg === ".." || seg === ".git")) {
    throw new Error(`Invalid skill resource path: ${relativeFile}`);
  }
  let cur = path.resolve(skillDir);
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i] as string;
    cur = path.join(cur, seg);
    const info = await lstat(cur).catch(() => null);
    if (!info) throw new Error(`Skill resource not found: ${relativeFile}`);
    const isLast = i === segments.length - 1;
    if (isLast ? !info.isFile() : !info.isDirectory()) {
      throw new Error(`Skill resource "${relativeFile}" traverses a non-regular or symlinked path.`);
    }
  }
  return cur;
}

async function listSkillResources(skillDir: string): Promise<string[]> {
  const out: string[] = [];
  const walk = async (dir: string, prefix: string): Promise<void> => {
    if (out.length >= MAX_SKILL_RESOURCES_LISTED) return;
    let names: string[];
    try {
      names = (await readdir(dir)).sort();
    } catch {
      return;
    }
    for (const name of names) {
      if (out.length >= MAX_SKILL_RESOURCES_LISTED) break;
      if (name === ".git" || (!prefix && name === SKILL_FILE)) continue;
      const full = path.join(dir, name);
      let info: Awaited<ReturnType<typeof lstat>>;
      try {
        info = await lstat(full);
      } catch {
        continue;
      }
      const rel = prefix ? `${prefix}/${name}` : name;
      if (info.isDirectory()) {
        await walk(full, rel);
      } else if (info.isFile()) {
        out.push(rel);
      }
    }
  };
  await walk(skillDir, "");
  return out;
}
