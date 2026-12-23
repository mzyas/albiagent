import assert from "node:assert/strict";
import test, { type TestContext } from "node:test";
import { createRoot } from "solid-js";
import { createFolderBrowser } from "../src/state/folders.ts";
import { dataOf, errorOf } from "../src/state/workspace.ts";
import type { FolderList } from "../src/wire.ts";

const folder = (path: string, ...names: string[]): FolderList => ({
  path,
  parent: "",
  folders: names.map((name) => ({ name, path: `${path}/${name}` })),
  truncated: false,
});
const starts = folder("", "Home");

/** Answers `GET /folders` from `folders` by path ("" for the starting places) and records what was asked. */
function serve(t: TestContext, folders: Record<string, FolderList | Promise<FolderList>>): string[] {
  const asked: string[] = [];
  t.mock.method(globalThis, "fetch", async (url: string) => {
    asked.push(url);
    const found = folders[new URL(url, "http://x").searchParams.get("path") ?? ""];
    return found
      ? Response.json(await found)
      : Response.json({ error: "That folder does not exist." }, { status: 400 });
  });
  return asked;
}

test("a folder is asked for by its path, and the starting places without one", async (t) => {
  const work = folder("D:\\a & b", "api");
  const asked = serve(t, { "": starts, "D:\\a & b": work });
  const browser = createFolderBrowser();
  assert.equal(dataOf(browser.folder()), undefined);
  assert.deepEqual(await browser.open(), starts);
  assert.deepEqual(await browser.open("D:\\a & b"), work);
  assert.deepEqual(dataOf(browser.folder()), work);
  assert.deepEqual(asked, ["/folders", "/folders?path=D%3A%5Ca%20%26%20b"]);
});

test("a folder that can't be opened leaves the list as it is and says why, until the next one opens", async (t) => {
  serve(t, { "/work": folder("/work", "api") });
  const browser = createFolderBrowser();
  await browser.open("/work");
  assert.equal(await browser.open("/work/gone"), null);
  assert.equal(dataOf(browser.folder())?.path, "/work");
  assert.equal(errorOf(browser.folder()), "That folder does not exist.");
  await browser.open("/work");
  assert.equal(browser.folder().state, "ready");
});

test("the folder opened last is the one shown, whichever answer comes last", async (t) => {
  let answer: (list: FolderList) => void = () => {};
  const slow = new Promise<FolderList>((resolve) => {
    answer = resolve;
  });
  serve(t, { "/slow": slow, "/fast": folder("/fast") });
  const browser = createFolderBrowser();
  const first = browser.open("/slow");
  assert.equal(browser.folder().state, "loading");
  await browser.open("/fast");
  answer(folder("/slow"));
  assert.equal(await first, null, "nobody is told that it opened");
  assert.equal(dataOf(browser.folder())?.path, "/fast");
});

test("a request nobody waits for any more is cancelled", async (t) => {
  const signals: (AbortSignal | null | undefined)[] = [];
  t.mock.method(globalThis, "fetch", (_url: string, init: RequestInit) => {
    signals.push(init.signal);
    return new Promise((_resolve, reject) => {
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
    });
  });
  const { browser, close } = createRoot((dispose) => ({ browser: createFolderBrowser(), close: dispose }));
  const first = browser.open("/slow");
  const second = browser.start("/other");
  assert.deepEqual(
    signals.map((s) => s?.aborted),
    [true, false],
    "opening another folder",
  );
  close();
  assert.equal(signals[1]?.aborted, true, "closing the browser");
  assert.equal(await first, null);
  await second;
  assert.equal(signals.length, 2, "a cancelled start does not go on to the starting places");
});

test("browsing starts at the folder in the field, or at the starting places if it can't be listed", async (t) => {
  const asked = serve(t, { "": starts, "/work": folder("/work", "api") });
  const browser = createFolderBrowser();
  await browser.start(" /work ");
  assert.equal(dataOf(browser.folder())?.path, "/work");
  await browser.start("half a pa");
  assert.equal(dataOf(browser.folder())?.path, "");
  assert.equal(browser.folder().state, "ready", "what is being typed is not a mistake yet");
  asked.length = 0;
  await browser.start("");
  assert.deepEqual(asked, ["/folders"]);
});
