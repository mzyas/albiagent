// The context bar's arithmetic: what each slice of the next request is called and how wide it is drawn.
// No DOM, no Solid.
import type { ContextBreakdown, ContextPartKey } from "../protocol.ts";

export const CONTEXT_PART_LABEL: Record<ContextPartKey, string> = {
  system: "System prompt",
  toolPrompts: "Tool guidance",
  skills: "Skills catalog",
  instructions: "Instructions",
  tools: "Tool definitions",
  summary: "Compaction summary",
  user: "Your messages",
  assistant: "Replies",
  toolCalls: "Tool calls",
  toolResults: "Tool results",
  cleared: "Cleared results",
};

/** Sent with every request whatever the conversation: the system prompt and the tool definitions. */
export function isFixedPart(key: ContextPartKey): boolean {
  return key === "system" || key === "toolPrompts" || key === "skills" || key === "instructions" || key === "tools";
}

export interface ContextBar {
  /** What the full width stands for, in tokens: the window when it is known. */
  scale: number;
  /** Whether `scale` is the model's window (otherwise the bar is only relative). */
  ofWindow: boolean;
  segments: { key: ContextPartKey; tokens: number; count?: number; percent: number }[];
  /** Where automatic compaction starts, as a percentage of the width; undefined when it does not. */
  triggerPercent?: number;
  /** The estimate as a share of the window, 0..100+; undefined without a window. */
  usedPercent?: number;
}

const pct = (n: number, of: number) => (of > 0 ? (n / of) * 100 : 0);

/** Lays out the bar for a breakdown. Without a window it spans the larger of the estimate and the trigger. */
export function contextBar(b: ContextBreakdown): ContextBar {
  const ofWindow = b.window > 0;
  const scale = ofWindow ? b.window : Math.max(b.estimated, b.trigger, 1);
  const segments = b.parts.map((p) => ({
    key: p.key,
    tokens: p.tokens,
    ...(p.count !== undefined ? { count: p.count } : {}),
    // A slice never draws past the end, and a non-empty one stays visible.
    percent: Math.min(100, Math.max(pct(p.tokens, scale), 0.4)),
  }));
  return {
    scale,
    ofWindow,
    segments,
    ...(b.trigger > 0 && b.trigger <= scale ? { triggerPercent: pct(b.trigger, scale) } : {}),
    ...(ofWindow ? { usedPercent: pct(b.estimated, b.window) } : {}),
  };
}
