import { spawn } from "node:child_process";
import { mkdir, open, readdir, stat, writeFile } from "node:fs/promises";
import path from "node:path";
import { StringDecoder } from "node:string_decoder";
import { z } from "zod";
import type { CapabilityPack } from "../capability.js";
import { killProcessTree } from "../internal.js";
import { type AnyTool, defineTool } from "../tool.js";
import { applyEdit } from "./edit.js";
import { followLinks } from "./links.js";
import { formatSearchResult, runSearch } from "./search.js";

function isInside(root: string, target: string): boolean {
  const rel = path.relative(root, target);
  return rel !== ".." && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
}

/**
 * Model-supplied paths are untrusted: resolve and reject anything outside the workspace, whether the
 * path names it outright or reaches it through a link. Returns the path as named, not the link-free one.
 */
export function resolveInside(cwd: string, p: string): string {
  const root = path.resolve(cwd);
  const target = path.resolve(root, p);
  if (!isInside(root, target)) throw new Error(`path escapes the workspace: ${p}`);
  if (!isInside(followLinks(root), followLinks(target))) {
    throw new Error(`path escapes the workspace through a link: ${p}`);
  }
  return target;
}

const MAX_READ = 200_000;
/** Enough bytes for more than MAX_READ characters: UTF-8 needs at most three per UTF-16 unit. */
const READ_BYTES = MAX_READ * 3 + 1;
/** A NUL byte this early means the file is binary; `grep` skips by the same rule. */
const BINARY_PROBE = 8000;
const MAX_EDIT_BYTES = 2_000_000;
const MAX_MATCHES = 100;
const MAX_OUT = 30_000;

/** Credentials a parent shell may still export; commands run by the model never see them. */
const SECRET_ENV = new Set([
  "ANTHROPIC_API_KEY",
  "ANTHROPIC_AUTH_TOKEN",
  "GEMINI_API_KEY",
  "GOOGLE_API_KEY",
  "OPENAI_API_KEY",
  "OPENAI_ADMIN_KEY",
]);

/** Copy of `env` without known LLM credentials. Names compare case-insensitively (Windows). */
export function commandEnv(env: NodeJS.ProcessEnv = process.env): NodeJS.ProcessEnv {
  const out: NodeJS.ProcessEnv = {};
  for (const [name, value] of Object.entries(env)) {
    if (!SECRET_ENV.has(name.toUpperCase())) out[name] = value;
  }
  return out;
}

function clip(s: string): string {
  return s.length > MAX_OUT ? `${s.slice(0, MAX_OUT)}\n…[truncated]` : s;
}

/**
 * At most `limit` bytes from the start of a regular file; `name` is what errors call it. Anything else
 * is refused before it is opened: opening a FIFO waits for a writer.
 */
async function readFileHead(file: string, name: string, limit: number): Promise<Buffer> {
  if (!(await stat(file)).isFile()) throw new Error(`${name} is not a regular file.`);
  const handle = await open(file, "r");
  try {
    const buf = Buffer.alloc(limit);
    let length = 0;
    while (length < limit) {
      const { bytesRead } = await handle.read(buf, length, limit - length, length);
      if (bytesRead === 0) break;
      length += bytesRead;
    }
    return buf.subarray(0, length);
  } finally {
    await handle.close();
  }
}

function requireCwd(boundCwd: string | undefined, ctxCwd: string | undefined): string {
  if (boundCwd?.trim()) return boundCwd;
  if (ctxCwd?.trim()) return ctxCwd;
  throw new Error("This tool requires a workspace directory (cwd).");
}

/** Creates the workspace coding tools, optionally bound to a specific workspace directory. */
export function createCodingTools(opts: { cwd?: string } = {}): AnyTool[] {
  const boundCwd = opts.cwd;

  const readFileTool = defineTool({
    name: "read_file",
    description: "Read a UTF-8 text file inside the workspace.",
    risk: "read",
    capabilities: ["fs.read"],
    concurrency: "parallel",
    input: z.object({ path: z.string().describe("Path relative to the workspace root") }),
    async run({ path: p }, { cwd }) {
      const buf = await readFileHead(resolveInside(requireCwd(boundCwd, cwd), p), p, READ_BYTES);
      if (buf.subarray(0, BINARY_PROBE).includes(0))
        throw new Error(`${p} is not a text file (it contains NUL bytes).`);
      const text = buf.toString("utf8");
      return text.length > MAX_READ ? `${text.slice(0, MAX_READ)}\n…[truncated]` : text;
    },
  });

  const listDirTool = defineTool({
    name: "list_dir",
    description: "List entries of a directory inside the workspace. Directories end with '/'.",
    risk: "read",
    capabilities: ["fs.read"],
    concurrency: "parallel",
    input: z.object({ path: z.string().default(".").describe("Directory relative to the workspace root") }),
    async run({ path: p }, { cwd }) {
      const entries = await readdir(resolveInside(requireCwd(boundCwd, cwd), p), { withFileTypes: true });
      return entries.map((e) => (e.isDirectory() ? `${e.name}/` : e.name)).join("\n") || "(empty)";
    },
  });

  const grepTool = defineTool({
    name: "grep",
    description:
      "Search file contents in the workspace with a regular expression (JavaScript syntax, matched against " +
      "one line at a time). Returns one `path:line: text` line per match, with paths you can pass to read_file. " +
      "Skips .git and node_modules, binary files, files over 1 MB, and symbolic links.",
    risk: "read",
    capabilities: ["fs.read"],
    concurrency: "parallel",
    input: z.object({
      pattern: z.string().min(1).describe("Regular expression, e.g. `function\\s+\\w+`"),
      path: z.string().default(".").describe("File or directory to search, relative to the workspace root"),
      include: z
        .string()
        .optional()
        .describe("Glob over paths below `path`, e.g. `*.ts` (any depth) or `src/**/*.tsx`; supports * ** ? {a,b}"),
      ignore_case: z.boolean().default(false),
    }),
    async run({ pattern, path: p, include, ignore_case }, { cwd, signal }) {
      const root = requireCwd(boundCwd, cwd);
      const result = await runSearch(
        {
          target: resolveInside(root, p),
          root: path.resolve(root),
          pattern,
          ignoreCase: ignore_case,
          include,
          maxMatches: MAX_MATCHES,
        },
        { signal },
      );
      return formatSearchResult(result, MAX_MATCHES);
    },
  });

  const writeFileTool = defineTool({
    name: "write_file",
    description: "Create or overwrite a UTF-8 text file inside the workspace.",
    risk: "write",
    capabilities: ["fs.write"],
    concurrency: "sequential",
    input: z.object({
      path: z.string().describe("Path relative to the workspace root"),
      contents: z.string(),
    }),
    async run({ path: p, contents }, { cwd }) {
      const target = resolveInside(requireCwd(boundCwd, cwd), p);
      await mkdir(path.dirname(target), { recursive: true });
      await writeFile(target, contents, "utf8");
      return `wrote ${contents.length} chars to ${p}`;
    },
  });

  const editFileTool = defineTool({
    name: "edit_file",
    description:
      "Edit an existing UTF-8 text file in the workspace by replacing an exact string. old_string must match " +
      "the file exactly (whitespace and indentation included) and be unique: include enough surrounding lines " +
      "to make it so, or set replace_all to change every occurrence. Prefer this over write_file for changes " +
      "to existing files, and read the file first.",
    risk: "write",
    capabilities: ["fs.write"],
    concurrency: "sequential",
    input: z.object({
      path: z.string().describe("Path relative to the workspace root"),
      old_string: z.string().describe("The exact text to replace"),
      new_string: z.string().describe("The replacement text; may be empty to delete"),
      replace_all: z.boolean().default(false).describe("Replace every occurrence instead of requiring a unique match"),
    }),
    async run({ path: p, old_string, new_string, replace_all }, { cwd }) {
      const target = resolveInside(requireCwd(boundCwd, cwd), p);
      const buf = await readFileHead(target, p, MAX_EDIT_BYTES + 1);
      if (buf.length > MAX_EDIT_BYTES) throw new Error(`${p} is too large to edit (limit ${MAX_EDIT_BYTES} bytes).`);
      const text = buf.toString("utf8");
      // Writing back text that did not decode cleanly (binary, other encodings) would corrupt the file.
      if (buf.includes(0) || !Buffer.from(text, "utf8").equals(buf)) {
        throw new Error(`${p} is not a UTF-8 text file, so it cannot be edited safely.`);
      }
      const edit = applyEdit(text, old_string, new_string, replace_all);
      await writeFile(target, edit.text, "utf8");
      return edit.count === 1
        ? `Edited ${p}: replaced 1 occurrence at line ${edit.line}.`
        : `Edited ${p}: replaced ${edit.count} occurrences (the first at line ${edit.line}).`;
    },
  });

  const MAX_COMMAND_BUFFER = 1024 * 1024;
  const COMMAND_TIMEOUT_MS = 60_000;
  const KILL_GRACE_MS = 200;

  const runCommandTool = defineTool({
    name: "run_command",
    description: "Run a shell command in the workspace root (60s timeout). Returns stdout, stderr and the exit code.",
    risk: "exec",
    capabilities: ["exec"],
    concurrency: "sequential",
    input: z.object({ command: z.string() }),
    async run({ command }, { cwd, signal, onUpdate }) {
      const root = requireCwd(boundCwd, cwd);
      if (signal?.aborted) {
        throw signal.reason instanceof Error ? signal.reason : new DOMException("Aborted", "AbortError");
      }
      return new Promise<string>((resolve, reject) => {
        const child = spawn(command, {
          shell: true,
          cwd: root,
          env: commandEnv(),
          stdio: ["ignore", "pipe", "pipe"],
          detached: process.platform !== "win32",
          windowsHide: true,
        });
        const stdoutDec = new StringDecoder("utf8");
        const stderrDec = new StringDecoder("utf8");
        let stdout = "";
        let stderr = "";
        let totalBytes = 0;
        let overflow = false;
        let timedOut = false;
        let settled = false;
        let timer: ReturnType<typeof setTimeout> | undefined;
        let graceTimer: ReturnType<typeof setTimeout> | undefined;

        const cleanup = () => {
          if (timer) {
            clearTimeout(timer);
            timer = undefined;
          }
          if (graceTimer) {
            clearTimeout(graceTimer);
            graceTimer = undefined;
          }
          signal?.removeEventListener("abort", onAbort);
        };

        const finish = (code: number | null, fallback?: string) => {
          if (settled) return;
          settled = true;
          cleanup();
          const outTail = stdoutDec.end();
          if (outTail) {
            stdout += outTail;
            onUpdate?.({ text: outTail });
          }
          const errTail = stderrDec.end();
          if (errTail) {
            stderr += errTail;
            onUpdate?.({ text: errTail });
          }
          if (overflow) stderr = stderr ? `${stderr}\n[output exceeded 1 MiB limit]` : "[output exceeded 1 MiB limit]";
          if (timedOut) stderr = stderr ? `${stderr}\n[timed out after 60s]` : "[timed out after 60s]";
          if (code === 0 && !overflow && !timedOut) {
            resolve(clip(`exit 0\n${stdout}${stderr ? `\n[stderr]\n${stderr}` : ""}`));
            return;
          }
          resolve(clip(`exit ${code ?? "?"}\n${stdout}\n[stderr]\n${stderr || fallback || "command failed"}`));
        };

        const stopTree = (onKilled?: () => void) => {
          void killProcessTree(child).finally(() => {
            child.stdout?.destroy();
            child.stderr?.destroy();
            child.unref();
            onKilled?.();
          });
        };

        const onAbort = () => {
          if (settled) return;
          settled = true;
          cleanup();
          stopTree(() => {
            reject(signal?.reason instanceof Error ? signal.reason : new DOMException("Aborted", "AbortError"));
          });
        };
        signal?.addEventListener("abort", onAbort, { once: true });

        timer = setTimeout(() => {
          if (settled) return;
          timedOut = true;
          stopTree();
          graceTimer = setTimeout(() => finish(null, "timed out after 60s"), KILL_GRACE_MS);
          graceTimer.unref();
        }, COMMAND_TIMEOUT_MS);
        timer.unref();

        const onData = (chunk: Buffer, isErr: boolean) => {
          if (settled || overflow) return;
          totalBytes += chunk.length;
          if (totalBytes > MAX_COMMAND_BUFFER) {
            overflow = true;
            stopTree();
            graceTimer = setTimeout(() => finish(null, "output exceeded 1 MiB limit"), KILL_GRACE_MS);
            graceTimer.unref();
            return;
          }
          const text = isErr ? stderrDec.write(chunk) : stdoutDec.write(chunk);
          if (isErr) stderr += text;
          else stdout += text;
          if (text) onUpdate?.({ text });
        };

        child.stdout?.on("data", (c: Buffer) => onData(c, false));
        child.stderr?.on("data", (c: Buffer) => onData(c, true));
        child.on("error", (err) => finish(null, err.message));
        child.on("close", (code) => finish(code));
      });
    },
  });

  return [readFileTool, listDirTool, grepTool, writeFileTool, editFileTool, runCommandTool];
}

/** Packages the coding tools as a mountable capability pack bound to `cwd`. */
export function createCodingPack(opts: { cwd: string }): CapabilityPack {
  return {
    id: "coding",
    description: "Inspect, search, edit files and run commands inside a workspace directory.",
    tools: createCodingTools({ cwd: opts.cwd }),
    prompt: `Coding workspace: ${opts.cwd} (platform: ${process.platform}). Use the workspace tools to inspect and change files inside this directory.`,
    resources: { cwd: opts.cwd },
  };
}

export const builtinTools: AnyTool[] = createCodingTools();
