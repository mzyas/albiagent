import type { HistoryNode, Message } from "./types.js";

export interface ContextTransformContext {
  provider: string;
  model: string;
  step: number;
  cwd?: string;
  lastContextTokens: number;
  signal: AbortSignal;
}

export type ContextTransform = (
  messages: readonly Message[],
  ctx: ContextTransformContext,
) => Message[] | Promise<Message[]>;

export type ConvertToLlm = (messages: readonly Message[]) => Message[] | Promise<Message[]>;

export type CompactionSummarizer = (input: {
  messages: readonly Message[];
  instructions?: string;
  signal: AbortSignal;
}) => string | Promise<string>;

export interface CompactOptions {
  keepRecent?: number;
  instructions?: string;
  summarizer?: CompactionSummarizer;
}

export interface CompactResult {
  compacted: boolean;
  summary: string;
  droppedCount: number;
  keptCount: number;
  nodeId?: string;
}

export interface AutoCompactOptions {
  maxContextTokens: number;
  keepRecent?: number;
  minDroppedMessages?: number;
  minDroppedTokens?: number;
  instructions?: string;
  summarizer?: CompactionSummarizer;
}

export interface AutoCompactCheck {
  trigger: boolean;
  cut: number;
  droppedMessages: number;
  droppedTokens: number;
}

/** Rough token estimate across messages (4 chars/token + message overhead + image budget). */
export function estimateTokens(messages: readonly Message[]): number {
  let total = 0;
  for (const m of messages) {
    total += 4;
    for (const p of m.content) {
      if (p.type === "text") {
        total += Math.ceil(p.text.length / 4);
      } else if (p.type === "image") {
        total += 1000;
      } else if (p.type === "tool_call") {
        total += Math.ceil((p.name.length + JSON.stringify(p.input ?? null).length) / 4) + 8;
      } else {
        total += Math.ceil(p.content.length / 4) + 6;
        for (const sub of p.parts ?? []) {
          if (sub.type === "text") total += Math.ceil(sub.text.length / 4);
          else if (sub.type === "image") total += 1000;
          else total += Math.ceil((sub.id.length + sub.summary.length) / 4) + 8;
        }
      }
    }
  }
  return total;
}

/**
 * Default bridge from internal `Message[]` to LLM-ready messages: strips UI-only `notice` entries
 * and normalizes `compaction` checkpoints into plain user context messages.
 */
export function defaultConvertToLlm(messages: readonly Message[]): Message[] {
  const out: Message[] = [];
  for (const m of messages) {
    if (m.kind === "notice") continue;
    if (m.kind === "compaction") {
      const text = m.content.flatMap((p) => (p.type === "text" ? [p.text] : [])).join("\n");
      if (text.trim()) out.push({ role: "user", content: [{ type: "text", text }] });
      continue;
    }
    out.push(m);
  }
  return out;
}

function hasToolCall(m: Message | undefined): boolean {
  return m?.role === "assistant" && m.content.some((p) => p.type === "tool_call");
}

function hasToolResult(m: Message | undefined): boolean {
  return m?.role === "user" && m.content.some((p) => p.type === "tool_result");
}

/**
 * Finds a safe split index `cut` so `messages.slice(0, cut)` can be compacted while keeping the
 * recent tail intact. Never splits an assistant `tool_call` message from its answering `tool_result`.
 */
export function findCompactionCut(messages: readonly Message[], keepRecent = 4): number {
  const keep = Math.max(0, Math.floor(keepRecent));
  if (messages.length < 2 || messages.length <= keep) return 0;
  let cut = messages.length - keep;
  while (cut > 0 && hasToolResult(messages[cut]) && hasToolCall(messages[cut - 1])) {
    cut--;
  }
  if (cut === 1 && messages[0]?.kind === "compaction") return 0;
  return cut;
}

/**
 * Decides whether automatic compaction should run before the next model turn, requiring both
 * context pressure and a minimum droppable prefix so compaction does not loop on a large tail.
 */
export function shouldAutoCompact(
  messages: readonly Message[],
  lastContextTokens: number,
  opts: AutoCompactOptions,
): AutoCompactCheck {
  const pressure = Math.max(estimateTokens(messages), lastContextTokens);
  if (pressure < opts.maxContextTokens) {
    return { trigger: false, cut: 0, droppedMessages: 0, droppedTokens: 0 };
  }
  const cut = findCompactionCut(messages, opts.keepRecent ?? 4);
  if (cut <= 0) {
    return { trigger: false, cut: 0, droppedMessages: 0, droppedTokens: 0 };
  }
  const dropped = messages.slice(0, cut);
  const freshDropped = dropped[0]?.kind === "compaction" ? dropped.slice(1) : dropped;
  const droppedMessages = freshDropped.length;
  const droppedTokens = estimateTokens(freshDropped);
  const minMsgs = Math.max(1, Math.floor(opts.minDroppedMessages ?? 2));
  const defaultMinTokens = Math.min(opts.maxContextTokens, Math.max(16, Math.floor(opts.maxContextTokens * 0.1)));
  const minTokens = Math.max(0, Math.floor(opts.minDroppedTokens ?? defaultMinTokens));
  return {
    trigger: droppedMessages >= minMsgs && droppedTokens >= minTokens,
    cut,
    droppedMessages,
    droppedTokens,
  };
}

export function formatCompactionSummary(summary: string): string {
  return `[Compacted conversation summary]\n${summary.trim()}`;
}

/** Deterministic fallback summary when a model summarizer returns empty text. */
export function buildExtractiveSummary(messages: readonly Message[]): string {
  const lines: string[] = [];
  let budget = 2_000;
  for (const m of messages) {
    if (budget <= 0) break;
    const parts: string[] = [];
    for (const p of m.content) {
      if (p.type === "text" && p.text.trim()) parts.push(p.text.trim().replace(/\s+/g, " ").slice(0, 200));
      else if (p.type === "image") parts.push(`[image: ${p.mimeType}]`);
      else if (p.type === "tool_call") parts.push(`called ${p.name}`);
      else if (p.type === "tool_result") parts.push(p.isError ? `tool error: ${p.content.slice(0, 120)}` : "tool ok");
    }
    if (parts.length === 0) continue;
    const line = `- ${m.role}: ${parts.join("; ")}`;
    lines.push(line);
    budget -= line.length;
  }
  return lines.join("\n") || "Earlier conversation compacted.";
}

/**
 * Rebuilds the active linear branch from `headId` up to the root or the nearest `resetBranch`
 * compaction node, guarding against accidental cycles.
 */
export function reconstructBranchHistory(
  nodes: ReadonlyMap<string, HistoryNode>,
  headId: string | null,
): { nodes: HistoryNode[]; messages: Message[] } {
  if (!headId) return { nodes: [], messages: [] };
  const branch: HistoryNode[] = [];
  const visited = new Set<string>();
  let curId: string | null = headId;
  while (curId !== null) {
    if (visited.has(curId)) break;
    visited.add(curId);
    const node = nodes.get(curId);
    if (!node) break;
    branch.push(node);
    if (node.resetBranch) break;
    curId = node.parentId;
  }
  branch.reverse();
  return {
    nodes: branch,
    messages: branch.map((n) => n.message),
  };
}
