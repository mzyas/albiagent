import assert from "node:assert/strict";
import test from "node:test";
import { resolveCliMode, vaultNeededAtStart } from "../dist/mode.js";

test("resolveCliMode defaults to TUI in TTY and web panel outside TTY", () => {
  assert.deepEqual(resolveCliMode({ tui: false, web: false, noPanel: false }, true), {
    ok: true,
    mode: "tui",
  });
  assert.deepEqual(resolveCliMode({ tui: false, web: false, noPanel: false }, false), {
    ok: true,
    mode: "web",
  });
});

test("resolveCliMode handles explicit --web, --tui, and --prompt flags", () => {
  assert.deepEqual(resolveCliMode({ tui: false, web: true, noPanel: false, port: "3000" }, true), {
    ok: true,
    mode: "web",
  });
  assert.deepEqual(resolveCliMode({ tui: true, web: false, noPanel: false }, true), {
    ok: true,
    mode: "tui",
  });
  assert.deepEqual(resolveCliMode({ prompt: "hi", tui: false, web: false, noPanel: true }, false), {
    ok: true,
    mode: "prompt",
  });
  assert.deepEqual(resolveCliMode({ prompt: "hi", tui: false, web: false, noPanel: false, port: "0" }, true), {
    ok: true,
    mode: "prompt",
  });
});

test("resolveCliMode rejects conflicting flags, non-TTY --tui, and --port in TUI mode", () => {
  assert.equal(resolveCliMode({ tui: true, web: true, noPanel: false }, true).ok, false);
  assert.equal(resolveCliMode({ prompt: "hi", tui: true, web: false, noPanel: false }, true).ok, false);
  assert.equal(resolveCliMode({ prompt: "hi", tui: false, web: true, noPanel: false }, true).ok, false);
  assert.equal(resolveCliMode({ prompt: "hi", tui: false, web: true, noPanel: true }, true).ok, false);
  assert.equal(resolveCliMode({ tui: false, web: false, noPanel: true }, false).ok, false);
  assert.equal(resolveCliMode({ tui: true, web: false, noPanel: false }, false).ok, false);
  const portInTui = resolveCliMode({ tui: false, web: false, noPanel: false, port: "3000" }, true);
  assert.equal(portInTui.ok, false);
  if (!portInTui.ok) assert.match(portInTui.message, /--web/);
});

test("vaultNeededAtStart asks the OS credential store only about a vault that exists", () => {
  // A missing vault holds nothing: there is nothing to unlock.
  assert.equal(vaultNeededAtStart({ keychainPending: true, state: "uninitialized" }), false);
  // An os-keychain vault may override a provider's model or base URL, also one that needs no key.
  assert.equal(vaultNeededAtStart({ keychainPending: true, state: "locked" }), true);
  // Nothing left to do.
  assert.equal(vaultNeededAtStart({ keychainPending: false, state: "unlocked" }), false);
});
