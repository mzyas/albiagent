import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import test from "node:test";
import { detectColorEnabled, NodeTerminalIO } from "../dist/index.js";

test("detectColorEnabled follows NO_COLOR, then FORCE_COLOR, then the terminal", (t) => {
  const names = ["NO_COLOR", "FORCE_COLOR", "TERM"];
  const before = names.map((name) => process.env[name]);
  t.after(() => {
    names.forEach((name, i) => {
      if (before[i] === undefined) delete process.env[name];
      else process.env[name] = before[i];
    });
  });
  process.env.TERM = "dumb"; // so that FORCE_COLOR=0 means no, whatever stdout is
  for (const [noColor, forceColor, want] of [
    ["1", "1", false],
    ["", "1", true], // an empty NO_COLOR does not count
    ["", "0", false],
  ]) {
    process.env.NO_COLOR = noColor;
    process.env.FORCE_COLOR = forceColor;
    assert.equal(detectColorEnabled(), want, `NO_COLOR=${noColor} FORCE_COLOR=${forceColor}`);
  }
});

test("NodeTerminalIO passes resizes on until unsubscribed", () => {
  let calls = 0;
  const stop = new NodeTerminalIO().onResize(() => calls++);
  process.stdout.emit("resize");
  stop();
  process.stdout.emit("resize");
  assert.equal(calls, 1);
});

// A process of its own, so that stdin and stdout are pipes and nothing else reads them.
test("NodeTerminalIO works on pipes: default size, no raw mode, input and output", () => {
  const dist = new URL("../dist/index.js", import.meta.url).href;
  const script = `
    import { NodeTerminalIO } from ${JSON.stringify(dist)};
    const terminal = new NodeTerminalIO();
    const stop = terminal.onData((input) => {
      terminal.write(JSON.stringify({ input, tty: terminal.isTTY, columns: terminal.columns, rows: terminal.rows }));
      stop();
      terminal.pause();
    });
    terminal.setRawMode(true);
    terminal.resume();
  `;
  const out = execFileSync(process.execPath, ["--input-type=module", "--eval", script], {
    input: "typed 中",
    encoding: "utf8",
    timeout: 20_000,
  });
  assert.deepEqual(JSON.parse(out), { input: "typed 中", tty: false, columns: 80, rows: 24 });
});
