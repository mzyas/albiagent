import assert from "node:assert/strict";
import test from "node:test";
import { exportDtcgTokens, flattenTokens, generateTokensCss } from "../src/ui/tokens/css.ts";
import { cssVar, darkTheme, lightTheme, tokenVarName } from "../src/ui/tokens/index.ts";

test("lightTheme and darkTheme define identical semantic token keys", () => {
  const lightKeys = flattenTokens(lightTheme).map(([k]) => k);
  const darkKeys = flattenTokens(darkTheme).map(([k]) => k);
  assert.deepEqual(lightKeys, darkKeys);
  assert.ok(lightKeys.length > 0);
});

test("generateTokensCss emits @layer tokens with light, dark media query, and data-theme override", () => {
  const css = generateTokensCss();
  assert.ok(css.startsWith("@layer tokens {"));
  assert.ok(css.includes("--al-accent-working: #2f6fdb;"));
  assert.ok(css.includes("--al-accent-attention: #e0a526;"));
  assert.ok(css.includes("@media (prefers-color-scheme: dark)"));
  assert.ok(css.includes(':root[data-theme="dark"]'));
  assert.ok(css.includes("--al-accent-working: #6ea2f0;"));
});

test("tokenVarName and cssVar produce canonical --al-* names", () => {
  assert.equal(tokenVarName("accent.working"), "--al-accent-working");
  assert.equal(tokenVarName("accent.workingSoft"), "--al-accent-working-soft");
  assert.equal(cssVar("accent.working"), "var(--al-accent-working)");
  assert.equal(cssVar("space.2"), "var(--al-space-2)");
});

test("exportDtcgTokens emits base, light, and dark groups with $value", () => {
  const dtcg = exportDtcgTokens();
  const baseSpace = dtcg.base.space as Record<string, { $value: string }>;
  const lightAccent = dtcg.light.accent as Record<string, { $value: string; $type: string }>;
  const darkBg = dtcg.dark.bg as Record<string, { $value: string }>;
  assert.equal(baseSpace["2"]?.$value, "8px");
  assert.equal(lightAccent.working?.$value, "#2f6fdb");
  assert.equal(lightAccent.working?.$type, "color");
  assert.equal(darkBg.canvas?.$value, "#121214");
});
