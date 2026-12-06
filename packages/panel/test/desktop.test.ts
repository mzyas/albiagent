import assert from "node:assert/strict";
import test from "node:test";
import { apiToken, apiUrl, setApiConnection } from "../src/api.ts";
import { classifyWailsLink, desktopBridge, wailsApp } from "../src/desktop.ts";

test("classifyWailsLink ignores hash fragments and empty hrefs", () => {
  for (const href of [null, "", "#section"]) {
    assert.deepEqual(classifyWailsLink(href, "http://wails.localhost/", "http://wails.localhost"), {
      action: "ignore",
    });
  }
});

test("classifyWailsLink opens external http, https, and mailto across Windows and custom-scheme origins", () => {
  const contexts = [
    { href: "http://wails.localhost/", origin: "http://wails.localhost" },
    { href: "wails://wails/", origin: "wails://wails" },
    { href: "wails://wails/", origin: "null" },
  ];
  for (const ctx of contexts) {
    assert.deepEqual(classifyWailsLink("https://example.com/docs?a=1", ctx.href, ctx.origin), {
      action: "open",
      url: "https://example.com/docs?a=1",
    });
    assert.deepEqual(classifyWailsLink("http://example.com/page", ctx.href, ctx.origin), {
      action: "open",
      url: "http://example.com/page",
    });
    assert.deepEqual(classifyWailsLink("mailto:user@example.com", ctx.href, ctx.origin), {
      action: "open",
      url: "mailto:user@example.com",
    });
  }
});

test("classifyWailsLink blocks same-origin navigation, relative paths, and unsafe schemes", () => {
  assert.deepEqual(classifyWailsLink("http://wails.localhost/", "http://wails.localhost/", "http://wails.localhost"), {
    action: "block",
  });
  assert.deepEqual(
    classifyWailsLink("http://wails.localhost/sessions", "http://wails.localhost/", "http://wails.localhost"),
    { action: "block" },
  );
  assert.deepEqual(classifyWailsLink("/sessions", "http://wails.localhost/", "http://wails.localhost"), {
    action: "block",
  });
  assert.deepEqual(classifyWailsLink("/sessions", "wails://wails/", "null"), {
    action: "block",
  });
  for (const unsafe of ["javascript:alert(1)", "file:///etc/passwd", "data:text/html,<p>x</p>", "http://[invalid"]) {
    assert.deepEqual(classifyWailsLink(unsafe, "http://wails.localhost/", "http://wails.localhost"), {
      action: "block",
    });
    assert.deepEqual(classifyWailsLink(unsafe, "wails://wails/", "null"), {
      action: "block",
    });
  }
});

test("desktopBridge and wailsApp support Electron precedence, Wails normalization, and plain browser", async () => {
  assert.equal(wailsApp({}), undefined);
  assert.equal(desktopBridge({}), undefined);

  const electronPick = async () => "/from-electron";
  const wailsCalls: string[] = [];
  const wailsObj = {
    PickDirectory: async (startIn: string) => {
      wailsCalls.push(startIn);
      return startIn ? `/picked/${startIn}` : "";
    },
  };

  // Electron takes precedence when both are present.
  const bothWin = {
    albiagent: { pickDirectory: electronPick },
    go: { main: { App: wailsObj } },
  };
  assert.equal(wailsApp(bothWin), wailsObj);
  assert.equal(await desktopBridge(bothWin)?.pickDirectory("/x"), "/from-electron");

  // Wails-only normalizes undefined startIn to "" and empty return string to null.
  const wailsWin = { go: { main: { App: wailsObj } } };
  const bridge = desktopBridge(wailsWin);
  assert.ok(bridge);
  assert.equal(await bridge.pickDirectory(), null);
  assert.equal(await bridge.pickDirectory("repo"), "/picked/repo");
  assert.deepEqual(wailsCalls, ["", "repo"]);
});

test("setApiConnection configures apiUrl and apiToken and trims trailing slashes", () => {
  try {
    assert.equal(apiUrl("/sessions"), "/sessions");
    assert.equal(apiToken(), "");

    setApiConnection("http://127.0.0.1:4321///", "tok-abc");
    assert.equal(apiUrl("/sessions"), "http://127.0.0.1:4321/sessions");
    assert.equal(apiToken(), "tok-abc");

    setApiConnection("", "");
    assert.equal(apiUrl("/events?session=s1"), "/events?session=s1");
    assert.equal(apiToken(), "");
  } finally {
    setApiConnection("", "");
  }
});
