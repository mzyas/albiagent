import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { exportDtcgTokens, flattenTokens, generateTokensCss } from "../src/ui/tokens/css.ts";
import { acrylicTheme, candyTheme, cssVar, darkTheme, lightTheme, tokenVarName } from "../src/ui/tokens/index.ts";

const themes = { zen: lightTheme, smoked: darkTheme, acrylic: acrylicTheme, candy: candyTheme };

test("all 4 visual themes define identical semantic token keys", () => {
  const zenKeys = flattenTokens(lightTheme).map(([k]) => k);
  for (const theme of Object.values(themes)) {
    assert.deepEqual(
      flattenTokens(theme).map(([k]) => k),
      zenKeys,
    );
  }
  assert.ok(zenKeys.length > 0);
});

test("generateTokensCss emits @layer tokens with System default (Zen Light / Smoked Dark) and all 4 style overrides", () => {
  const css = generateTokensCss();
  assert.ok(css.startsWith("@layer tokens {"));
  assert.ok(css.includes("--al-accent-working: #147d64;"));
  assert.ok(css.includes("--al-accent-attention: #c66e35;"));
  assert.ok(css.includes("@media (prefers-color-scheme: dark)"));
  assert.ok(css.includes(':root:not([data-theme]), :root[data-theme="system"]'));
  assert.ok(css.includes(':root[data-theme="zen"], :root[data-theme="light"]'));
  assert.ok(css.includes(':root[data-theme="smoked"], :root[data-theme="dark"]'));
  assert.ok(css.includes(':root[data-theme="acrylic"]'));
  assert.ok(css.includes(':root[data-theme="candy"]'));
  assert.ok(css.includes("--al-accent-working: #60a5fa;"));
  assert.ok(css.includes("--al-accent-attention: #c4b5fd;"));
  assert.ok(css.includes("--al-accent-working: #2563eb;"));
  assert.ok(css.includes("--al-accent-attention: #e8764b;"));
  assert.ok(css.includes("--al-accent-working: #e13662;"));
  assert.ok(css.includes("--al-accent-attention: #8b5cf6;"));
});

/** The WCAG contrast ratio of two #rrggbb colours. */
function contrast(a: string, b: string): number {
  const luminance = (hex: string) => {
    const [r = 0, g = 0, blue = 0] = [1, 3, 5].map((at) => {
      const channel = Number.parseInt(hex.slice(at, at + 2), 16) / 255;
      return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * blue;
  };
  const [dim = 0, bright = 0] = [luminance(a), luminance(b)].sort((x, y) => x - y);
  return (bright + 0.05) / (dim + 0.05);
}

test("the primary button's label is readable on the CTA surface of every theme", () => {
  for (const [name, theme] of Object.entries(themes)) {
    // A gradient is checked at each of its colours.
    const surfaces = theme.surface.ctaBg.match(/#[0-9a-f]{6}/gi) ?? [];
    assert.ok(surfaces.length > 0, `${name}: no colour in the CTA surface`);
    for (const surface of surfaces) {
      const ratio = contrast(theme.fg.onCta, surface);
      assert.ok(ratio >= 4.5, `${name}: ${theme.fg.onCta} on ${surface} is ${ratio.toFixed(2)}:1`);
    }
  }
  // The guarantee holds only if the button takes its colour from this token.
  const button = readFileSync(new URL("../src/ui/primitives/Button.module.css", import.meta.url), "utf8");
  assert.match(button, /\.primary \{[^}]*\bcolor: var\(--al-fg-on-cta\);/);
});

test("tokenVarName and cssVar produce canonical --al-* names", () => {
  assert.equal(tokenVarName("accent.working"), "--al-accent-working");
  assert.equal(tokenVarName("accent.workingSoft"), "--al-accent-working-soft");
  assert.equal(tokenVarName("surface.ctaBg"), "--al-surface-cta-bg");
  assert.equal(cssVar("accent.working"), "var(--al-accent-working)");
  assert.equal(cssVar("space.2"), "var(--al-space-2)");
});

test("exportDtcgTokens emits base and all 4 visual style groups with $value", () => {
  const dtcg = exportDtcgTokens();
  const baseSpace = dtcg.base.space as Record<string, { $value: string }>;
  const lightAccent = dtcg.light.accent as Record<string, { $value: string; $type: string }>;
  const darkBg = dtcg.dark.bg as Record<string, { $value: string }>;
  const acrylicBg = dtcg.acrylic.bg as Record<string, { $value: string }>;
  const candyAccent = dtcg.candy.accent as Record<string, { $value: string }>;
  assert.equal(baseSpace["2"]?.$value, "8px");
  assert.equal(lightAccent.working?.$value, "#147d64");
  assert.equal(lightAccent.working?.$type, "color");
  assert.equal(darkBg.canvas?.$value, "#0d1017");
  assert.equal(acrylicBg.canvas?.$value, "#edf2fb");
  assert.equal(candyAccent.attention?.$value, "#8b5cf6");
  // The format wants the four numbers of a curve, not the CSS function.
  const easing = dtcg.base.easing as Record<string, { $value: number[]; $type: string }>;
  assert.deepEqual(easing.standard, { $type: "cubicBezier", $value: [0.2, 0, 0, 1] });
  assert.deepEqual(easing.emphasized?.$value, [0.34, 1.56, 0.64, 1]);
});
