import { palette } from "./palette.ts";
import { acrylicTheme, candyTheme, darkTheme, lightTheme } from "./themes.ts";

export type TokenEntry = readonly [name: string, value: string];

export interface DtcgLeaf {
  readonly $type: string;
  /** A cubic bézier is the list of its four numbers; everything else is the CSS value. */
  readonly $value: string | readonly number[];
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
  const zenEntries = flattenTokens(lightTheme);
  const smokedEntries = flattenTokens(darkTheme);
  const acrylicEntries = flattenTokens(acrylicTheme);
  const candyEntries = flattenTokens(candyTheme);

  return [
    "@layer tokens {",
    "  :root {",
    "    color-scheme: light;",
    renderDeclarations(baseEntries, "    "),
    renderDeclarations(zenEntries, "    "),
    "  }",
    "  @media (prefers-color-scheme: dark) {",
    '    :root:not([data-theme]), :root[data-theme="system"] {',
    "      color-scheme: dark;",
    renderDeclarations(smokedEntries, "      "),
    "    }",
    "  }",
    '  :root[data-theme="zen"], :root[data-theme="light"] {',
    "    color-scheme: light;",
    renderDeclarations(zenEntries, "    "),
    "  }",
    '  :root[data-theme="smoked"], :root[data-theme="dark"] {',
    "    color-scheme: dark;",
    renderDeclarations(smokedEntries, "    "),
    "  }",
    '  :root[data-theme="acrylic"] {',
    "    color-scheme: light;",
    renderDeclarations(acrylicEntries, "    "),
    "  }",
    '  :root[data-theme="candy"] {',
    "    color-scheme: light;",
    renderDeclarations(candyEntries, "    "),
    "  }",
    "}",
    "",
  ].join("\n");
}

function inferDtcgType(groupKey: string, value: string): string {
  if (groupKey === "font") return "fontFamily";
  if (groupKey === "motion") return "duration";
  if (groupKey === "easing") return "cubicBezier";
  if (groupKey === "leading" || groupKey === "z") return "number";
  if (groupKey === "shadow") return value.startsWith("rgb") ? "color" : "shadow";
  if (value.startsWith("#") || value.startsWith("rgb")) return "color";
  if (value.endsWith("px")) return "dimension";
  return "string";
}

/** The numbers of a CSS `cubic-bezier(…)`. */
function bezierPoints(css: string): number[] {
  const points = (/^cubic-bezier\((.+)\)$/.exec(css)?.[1] ?? "").split(",").map(Number);
  if (points.length !== 4 || points.some(Number.isNaN)) throw new Error(`Not a cubic-bezier() easing: ${css}`);
  return points;
}

function toDtcgLeaf(groupKey: string, value: string): DtcgLeaf {
  const $type = inferDtcgType(groupKey, value);
  return { $type, $value: $type === "cubicBezier" ? bezierPoints(value) : value };
}

function toDtcgGroup(obj: Record<string, unknown>, rootKey?: string): DtcgGroup {
  const out: Record<string, DtcgLeaf | DtcgGroup> = {};
  for (const [key, value] of Object.entries(obj)) {
    const topKey = rootKey ?? key;
    if (typeof value === "string") {
      out[key] = toDtcgLeaf(topKey, value);
    } else if (typeof value === "object" && value !== null) {
      out[key] = toDtcgGroup(value as Record<string, unknown>, topKey);
    }
  }
  return out;
}

export function exportDtcgTokens(): {
  base: DtcgGroup;
  light: DtcgGroup;
  dark: DtcgGroup;
  acrylic: DtcgGroup;
  candy: DtcgGroup;
} {
  return {
    base: toDtcgGroup(palette),
    light: toDtcgGroup(lightTheme),
    dark: toDtcgGroup(darkTheme),
    acrylic: toDtcgGroup(acrylicTheme),
    candy: toDtcgGroup(candyTheme),
  };
}
