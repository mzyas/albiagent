import { Lexer } from "marked";

/** The parts of marked's tokens the renderer reads. */
export interface Tok {
  type: string;
  raw?: string;
  text?: string;
  tokens?: Tok[];
  depth?: number;
  lang?: string;
  ordered?: boolean;
  start?: number | "";
  items?: Tok[];
  task?: boolean;
  checked?: boolean;
  header?: Tok[];
  rows?: Tok[][];
  align?: string | null;
  href?: string;
}

export interface StreamingMarkdownState {
  lastText: string;
  lastLive: boolean;
  frozenOffset: number;
  frozen: readonly Tok[];
  tail: readonly Tok[];
}

export function createStreamingMarkdown(): StreamingMarkdownState {
  return {
    lastText: "",
    lastLive: true,
    frozenOffset: 0,
    frozen: [],
    tail: [],
  };
}

export function updateStreamingMarkdown(
  state: StreamingMarkdownState,
  text: string,
  live: boolean,
): { frozen: readonly Tok[]; tail: readonly Tok[] } {
  const normalized = text.includes("\r") ? text.replace(/\r\n|\r/g, "\n") : text;

  if (!live) {
    if (!state.lastLive && state.lastText === normalized) {
      return { frozen: state.frozen, tail: state.tail };
    }
    const all = Lexer.lex(normalized) as unknown as Tok[];
    state.lastText = normalized;
    state.lastLive = false;
    state.frozenOffset = normalized.length;
    state.frozen = all;
    state.tail = [];
    return { frozen: state.frozen, tail: state.tail };
  }

  if (state.lastLive && state.lastText === normalized) {
    return { frozen: state.frozen, tail: state.tail };
  }

  const monotonic = state.lastLive && normalized.startsWith(state.lastText) && state.frozenOffset <= normalized.length;

  if (!monotonic) {
    state.frozen = [];
    state.frozenOffset = 0;
  }

  const tailSrc = normalized.slice(state.frozenOffset);
  let tailTokens = Lexer.lex(tailSrc) as unknown as Tok[];

  // If a reference link definition (`def`) appears after blocks were already frozen, fall back
  // to lexing the full text from offset 0 so earlier links resolve cleanly.
  if (state.frozenOffset > 0 && tailTokens.some((t) => t.type === "def")) {
    state.frozen = [];
    state.frozenOffset = 0;
    tailTokens = Lexer.lex(normalized) as unknown as Tok[];
  }

  state.lastText = normalized;
  state.lastLive = true;

  if (tailTokens.length >= 3) {
    const last = tailTokens[tailTokens.length - 1];
    // Keep one extra token unfrozen if the tail ends on whitespace, so an adjacent list cannot merge later.
    const keepUnfrozen = last?.type === "space" ? 3 : 2;
    const freezeCount = tailTokens.length - keepUnfrozen;
    if (freezeCount > 0) {
      const candidates = tailTokens.slice(0, freezeCount);
      if (candidates.every((t) => typeof t.raw === "string")) {
        const prefix = candidates.map((t) => t.raw as string).join("");
        const currentSlice = normalized.slice(state.frozenOffset);
        if (currentSlice.startsWith(prefix)) {
          state.frozen = [...state.frozen, ...candidates];
          state.frozenOffset += prefix.length;
          state.tail = tailTokens.slice(freezeCount);
          return { frozen: state.frozen, tail: state.tail };
        }
      }
    }
  }

  state.tail = tailTokens;
  return { frozen: state.frozen, tail: state.tail };
}
