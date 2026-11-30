import { palette } from "./palette.ts";
import { darkTheme, lightTheme } from "./themes.ts";

export type TokenEntry = readonly [name: string, value: string];

export interface DtcgLeaf {
  readonly $type: string;
  readonly $value: string;
}

export interface DtcgGroup {
  readonly [key: string]: DtcgLeaf | DtcgGroup;
}

export function toKebabCase(segment: string): string {
  return segment.replace(/([a-z0-9])([A-Z])/g, "$1-$2").toLowerCase();
}

export function flattenTokens(obj: Record<string, unknown>, prefix = "--al"): TokenEntry[] {
  const entries: TokenEntry[] = [];
  for (const [key, value] of Object.entries(obj)) {
    const name = `${prefix}-${toKebabCase(key)}`;
    if (typeof value === "string") {
      entries.push([name, value]);
    } else if (typeof value === "object" && value !== null) {
      entries.push(...flattenTokens(value as Record<string, unknown>, name));
    }
  }
  return entries;
}

function renderDeclarations(entries: readonly TokenEntry[], indent: string): string {
  return entries.map(([name, value]) => `${indent}${name}: ${value};`).join("\n");
}

export function generateTokensCss(): string {
  const baseEntries = flattenTokens(palette);
  const lightEntries = flattenTokens(lightTheme);
  const darkEntries = flattenTokens(darkTheme);

  return [
    "@layer tokens {",
    "  :root {",
    "    color-scheme: light dark;",
    renderDeclarations(baseEntries, "    "),
    renderDeclarations(lightEntries, "    "),
    "  }",
    "  @media (prefers-color-scheme: dark) {",
    '    :root:not([data-theme="light"]) {',
    renderDeclarations(darkEntries, "      "),
    "    }",
    "  }",
    '  :root[data-theme="dark"] {',
    renderDeclarations(darkEntries, "    "),
    "  }",
    "}",
    "",
  ].join("\n");
}

function inferDtcgType(groupKey: string, value: string): string {
  if (groupKey === "font") return "fontFamily";
  if (groupKey === "motion") return "duration";
  if (groupKey === "leading" || groupKey === "z") return "number";
  if (groupKey === "shadow") return value.startsWith("rgb") ? "color" : "shadow";
  if (value.startsWith("#") || value.startsWith("rgb")) return "color";
  if (value.endsWith("px")) return "dimension";
  return "string";
}

function toDtcgGroup(obj: Record<string, unknown>, rootKey?: string): DtcgGroup {
  const out: Record<string, DtcgLeaf | DtcgGroup> = {};
  for (const [key, value] of Object.entries(obj)) {
    const topKey = rootKey ?? key;
    if (typeof value === "string") {
      out[key] = { $type: inferDtcgType(topKey, value), $value: value };
    } else if (typeof value === "object" && value !== null) {
      out[key] = toDtcgGroup(value as Record<string, unknown>, topKey);
    }
  }
  return out;
}

export function exportDtcgTokens(): { base: DtcgGroup; light: DtcgGroup; dark: DtcgGroup } {
  return {
    base: toDtcgGroup(palette),
    light: toDtcgGroup(lightTheme),
    dark: toDtcgGroup(darkTheme),
  };
}
