import { truncate } from "./format.ts";
import { splitPath } from "./workspace.ts";

/** One-line description of a tool call's input: its path or command if it has one, else its JSON. */
export function toolSummary(input: unknown): string {
  if (typeof input === "object" && input !== null) {
    const o = input as Record<string, unknown>;
    if (typeof o.command === "string") return truncate(o.command.split("\n")[0] ?? "", 140);
    if (typeof o.path === "string") return o.path;
  }
  let json: string | undefined;
  try {
    json = JSON.stringify(input);
  } catch {
    // fall through to String()
  }
  return truncate(json ?? String(input), 120);
}

/** The text of a tool call's main string argument, shown in full on the approval card. */
export function approvalBody(name: string, input: unknown): { label: string; text: string } | null {
  if (typeof input !== "object" || input === null) return null;
  const o = input as Record<string, unknown>;
  if (name === "run_command" && typeof o.command === "string") {
    // `cwd` is there when the session has several folders: where the command would run.
    return { label: typeof o.cwd === "string" ? `Command in ${o.cwd}` : "Command", text: o.command };
  }
  if (name === "write_file" && typeof o.path === "string" && typeof o.contents === "string") {
    const max = 4000;
    const more = o.contents.length > max ? `\n…[${o.contents.length - max} more characters]` : "";
    return { label: o.path, text: o.contents.slice(0, max) + more };
  }
  return null;
}

/** Above this many line pairs the diff of an edit is not worked out for a count. */
const MAX_DIFF_CELLS = 1_000_000;

/** How many lines two texts share, in order (the length of their longest common subsequence). */
function sharedLines(before: string[], after: string[]): number {
  // What both ends share needs no table: an edit is mostly unchanged lines around a small change.
  let start = 0;
  let oldEnd = before.length;
  let newEnd = after.length;
  while (start < oldEnd && start < newEnd && before[start] === after[start]) start++;
  while (oldEnd > start && newEnd > start && before[oldEnd - 1] === after[newEnd - 1]) {
    oldEnd--;
    newEnd--;
  }
  const middle = after.slice(start, newEnd);
  let above: number[] = new Array(middle.length + 1).fill(0);
  for (const line of before.slice(start, oldEnd)) {
    const row: number[] = [0];
    for (let j = 0; j < middle.length; j++) {
      const best = line === middle[j] ? (above[j] as number) + 1 : Math.max(above[j + 1] as number, row[j] as number);
      row.push(best);
    }
    above = row;
  }
  return start + (after.length - newEnd) + (above[middle.length] as number);
}

/** The lines an edit_file call adds and removes; null when its input does not say. */
export function editCounts(name: string, input: unknown): { added: number; removed: number } | null {
  if (name !== "edit_file" || typeof input !== "object" || input === null) return null;
  const o = input as Record<string, unknown>;
  if (typeof o.old_string !== "string" || typeof o.new_string !== "string" || o.replace_all === true) return null;
  const before = o.old_string.split("\n");
  const after = o.new_string.split("\n");
  if (before.length * after.length > MAX_DIFF_CELLS) return null;
  const shared = sharedLines(before, after);
  return { added: after.length - shared, removed: before.length - shared };
}

/** What a folded block of read-only calls is called, and what it looked at. */
export function groupSummary(calls: readonly { name: string; input: unknown }[]): { title: string; detail: string } {
  const read: string[] = [];
  for (const call of calls) {
    const path = (call.input as { path?: unknown } | null)?.path;
    if (call.name === "read_file" && typeof path === "string") read.push(path);
  }
  if (read.length === calls.length) {
    const files = [...new Set(read)];
    return {
      title: `Read ${files.length} ${files.length === 1 ? "file" : "files"}`,
      detail: files.map((path) => splitPath(path).name).join(" · "),
    };
  }
  return { title: `${calls.length} read-only calls`, detail: [...new Set(calls.map((c) => c.name))].join(" · ") };
}
