import assert from "node:assert/strict";
import test from "node:test";
import { Lexer } from "marked";
import { createStreamingMarkdown, type Tok, updateStreamingMarkdown } from "../src/engine/streamingMarkdown.ts";

function stripTokens(tokens: readonly Tok[]): unknown[] {
  return tokens.map((t) => ({
    type: t.type,
    raw: t.raw,
    text: t.text,
    depth: t.depth,
    lang: t.lang,
    ordered: t.ordered,
    items: Array.isArray(t.items) ? stripTokens(t.items) : undefined,
    header: Array.isArray(t.header) ? stripTokens(t.header) : t.header,
    rows: Array.isArray(t.rows) ? t.rows.map((r) => (Array.isArray(r) ? stripTokens(r) : r)) : undefined,
    tokens: Array.isArray(t.tokens) ? stripTokens(t.tokens) : undefined,
  }));
}

test("incremental streaming produces identical block tokens to one-shot Lexer.lex", () => {
  const doc = [
    "# Heading",
    "",
    "First paragraph with **bold** and `code`.",
    "",
    "- item 1",
    "- item 2",
    "",
    "- loose item 3",
    "",
    "```ts",
    "const x = 1;",
    "```",
    "",
    "| a | b |",
    "| - | - |",
    "| 1 | 2 |",
    "",
    "> quoted line",
    "",
    "Final paragraph.",
  ].join("\n");

  const state = createStreamingMarkdown();
  let acc = "";
  let frozenCountSeen = 0;

  for (let i = 0; i < doc.length; i += 5) {
    acc += doc.slice(i, i + 5);
    const res = updateStreamingMarkdown(state, acc, true);
    if (res.frozen.length > frozenCountSeen) frozenCountSeen = res.frozen.length;
    const expected = Lexer.lex(acc) as unknown as Tok[];
    assert.deepEqual(stripTokens([...res.frozen, ...res.tail]), stripTokens(expected));
  }

  assert.ok(frozenCountSeen > 0, "expected settled prefix blocks to freeze during streaming");

  const settled = updateStreamingMarkdown(state, doc, false);
  assert.equal(settled.tail.length, 0);
  assert.deepEqual(stripTokens(settled.frozen), stripTokens(Lexer.lex(doc) as unknown as Tok[]));
});

test("falls back cleanly when a late reference link definition appears", () => {
  const state = createStreamingMarkdown();
  const part1 = "Check [the docs][ref].\n\nSecond block.\n\nThird block.\n\n";
  updateStreamingMarkdown(state, part1, true);
  assert.ok(state.frozen.length > 0);

  const full = `${part1}[ref]: https://example.com`;
  const res = updateStreamingMarkdown(state, full, true);
  const combined = [...res.frozen, ...res.tail];
  const expected = Lexer.lex(full) as unknown as Tok[];
  assert.deepEqual(stripTokens(combined), stripTokens(expected));
});
