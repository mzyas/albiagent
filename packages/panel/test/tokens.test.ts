import assert from "node:assert/strict";
import test from "node:test";
import { exportDtcgTokens, flattenTokens, generateTokensCss } from "../src/ui/tokens/css.ts";
import { acrylicTheme, candyTheme, cssVar, darkTheme, lightTheme, tokenVarName } from "../src/ui/tokens/index.ts";

test("all 4 visual themes define identical semantic token keys", () => {
  const zenKeys = flattenTokens(lightTheme).map(([k]) => k);
  const smokedKeys = flattenTokens(darkTheme).map(([k]) => k);
  const acrylicKeys = flattenTokens(acrylicTheme).map(([k]) => k);
  const candyKeys = flattenTokens(candyTheme).map(([k]) => k);
  assert.deepEqual(smokedKeys, zenKeys);
  assert.deepEqual(acrylicKeys, zenKeys);
  assert.deepEqual(candyKeys, zenKeys);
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
