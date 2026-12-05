import type { Style } from "./terminal.js";
import { sanitizeTerminalText, wrapStyledLine } from "./text.js";

const WORD_OR_PATH_RE = /[\p{L}\p{N}_/\\]/u;

function isWordOrPathChar(ch: string | undefined): boolean {
  return ch !== undefined && WORD_OR_PATH_RE.test(ch);
}

function styleInline(text: string, style: Style): string {
  // Process inline `code`, **bold**, and *italic* without corrupting path globs or math.
  let out = "";
  let i = 0;
  while (i < text.length) {
    if (text[i] === "`") {
      const end = text.indexOf("`", i + 1);
      if (end > i + 1) {
        out += style.cyan(text.slice(i + 1, end));
        i = end + 1;
        continue;
      }
    }
    if (text.startsWith("**", i)) {
      const end = text.indexOf("**", i + 2);
      if (end > i + 2) {
        out += style.bold(text.slice(i + 2, end));
        i = end + 2;
        continue;
      }
    }
    if (text[i] === "*" && text[i + 1] !== "*" && text[i + 1] !== " " && !isWordOrPathChar(text[i - 1])) {
      const end = text.indexOf("*", i + 1);
      if (end > i + 1 && text[end - 1] !== " " && text[end + 1] !== "*" && !isWordOrPathChar(text[end + 1])) {
        out += style.italic(text.slice(i + 1, end));
        i = end + 1;
        continue;
      }
    }
    out += text[i];
    i++;
  }
  return out;
}

/**
 * Lightweight zero-dependency block Markdown formatter for terminal rendering.
 * Sanitizes all input before styling and wraps every physical line to `width`.
 */
export function renderMarkdown(raw: string, width: number, style: Style): string[] {
  const clean = sanitizeTerminalText(raw);
  if (!clean) return [];
  const maxW = Math.max(4, width);
  const lines = clean.split("\n");
  const out: string[] = [];
  let fenceLen = 0;

  for (const line of lines) {
    const trimmed = line.trim();
    if (fenceLen === 0) {
      const open = /^(`{3,})(.*)$/.exec(trimmed);
      if (open) {
        fenceLen = open[1]?.length ?? 3;
        const lang = (open[2] ?? "").trim();
        const label = lang ? `┌─ ${lang}` : "┌─ code";
        out.push(...wrapStyledLine(style.dim(label), maxW));
        continue;
      }
    } else {
      if (/^`+$/.test(trimmed) && trimmed.length >= fenceLen) {
        out.push(...wrapStyledLine(style.dim("└─"), maxW));
        fenceLen = 0;
      } else {
        out.push(...wrapStyledLine(`${style.dim("│ ")}${line}`, maxW));
      }
      continue;
    }

    if (trimmed === "") {
      out.push("");
      continue;
    }

    if (/^([-*_])\1{2,}$/.test(trimmed)) {
      out.push(style.dim("─".repeat(Math.min(40, maxW))));
      continue;
    }

    const heading = /^(#{1,6})\s+(.+)$/.exec(trimmed);
    if (heading) {
      const content = heading[2] ?? "";
      out.push(...wrapStyledLine(style.bold(styleInline(content, style)), maxW));
      continue;
    }

    const quote = /^>\s?(.*)$/.exec(line);
    if (quote) {
      out.push(...wrapStyledLine(`${style.dim("│ ")}${style.italic(styleInline(quote[1] ?? "", style))}`, maxW));
      continue;
    }

    const ul = /^(\s*)[-*]\s+(.+)$/.exec(line);
    if (ul) {
      const indent = ul[1] ?? "";
      const body = styleInline(ul[2] ?? "", style);
      out.push(...wrapStyledLine(`${indent}${style.blue("•")} ${body}`, maxW));
      continue;
    }

    const ol = /^(\s*)(\d+\.)\s+(.+)$/.exec(line);
    if (ol) {
      const indent = ol[1] ?? "";
      const marker = style.blue(ol[2] ?? "1.");
      const body = styleInline(ol[3] ?? "", style);
      out.push(...wrapStyledLine(`${indent}${marker} ${body}`, maxW));
      continue;
    }

    out.push(...wrapStyledLine(styleInline(line, style), maxW));
  }

  return out;
}
