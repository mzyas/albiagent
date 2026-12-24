import assert from "node:assert/strict";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { build } from "vite";

// The browser orders cascade layers by where each name first appears in the stylesheet, so the
// order depends on how the bundler concatenates and minifies the CSS. Only the built page tells.
const result = await build({
  root: fileURLToPath(new URL("..", import.meta.url)),
  logLevel: "silent",
  build: { write: false },
});
const page = [result]
  .flat()
  .flatMap((r) => ("output" in r ? r.output : []))
  .find((file) => file.fileName === "index.html");
assert.ok(page && "source" in page, "the build produced no index.html");
const css = [...String(page.source).matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)].map((style) => style[1]).join("");

test("the built page declares the cascade layers from weakest to strongest", () => {
  // Both `@layer a, b;` and `@layer a {` name layers, and a repeat does not move one.
  const names = [...css.matchAll(/@layer\s+([^;{]+)[;{]/g)].flatMap((m) => (m[1] ?? "").split(","));
  assert.deepEqual([...new Set(names.map((name) => name.trim()))], ["reset", "tokens", "primitives", "features"]);
});

test("reduced motion still stops the transitions the primitives declare", () => {
  const at = css.search(/@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{\s*\*[^{}]*\{\s*transition-duration:/);
  assert.ok(at >= 0, "no reduced-motion rule sets transition-duration on every element");
  // Every block opened before it is closed, so it is in no layer and beats all of them.
  const before = css.slice(0, at);
  assert.equal(before.split("{").length, before.split("}").length, "the rule sits inside another block");
});
