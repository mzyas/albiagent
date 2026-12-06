import { createEffect, onCleanup } from "solid-js";
import { render } from "solid-js/web";
import { setApiConnection } from "./api.ts";
import { App } from "./App.tsx";
import { wailsApp } from "./desktop.ts";
import { connect } from "./state/connection.ts";
import { activeId, loadSessions } from "./state/sessions.ts";
import "./ui/styles/layers.css";
import "virtual:albiagent-tokens.css";
import "./ui/styles/reset.css";
import "./styles/features.css";

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

function installWailsExternalLinkGuard(openExternal: (url: string) => Promise<void>): void {
  document.addEventListener("click", (event) => {
    if (event.defaultPrevented || !(event.target instanceof Element)) return;
    const anchor = event.target.closest("a[href]");
    if (!anchor) return;
    const rawHref = anchor.getAttribute("href");
    if (!rawHref || rawHref.startsWith("#")) return;
    let parsed: URL;
    try {
      parsed = new URL(rawHref, location.href);
    } catch {
      event.preventDefault();
      return;
    }
    if (parsed.origin === location.origin) return;
    event.preventDefault();
    if (parsed.protocol === "http:" || parsed.protocol === "https:" || parsed.protocol === "mailto:") {
      void openExternal(parsed.toString());
    }
  });
}

async function boot(container: HTMLElement): Promise<void> {
  const wails = wailsApp();
  if (typeof wails?.GetBootstrap === "function") {
    const info = await wails.GetBootstrap();
    if (info?.baseUrl && info?.token) {
      setApiConnection(info.baseUrl, info.token);
    }
  }
  if (typeof wails?.OpenExternal === "function") {
    installWailsExternalLinkGuard(wails.OpenExternal);
  }

  render(() => {
    // One stream, for the session being shown: switching sessions closes it and opens the next.
    createEffect(() => {
      const id = activeId();
      if (id) onCleanup(connect(id));
    });
    void loadSessions();
    return <App />;
  }, container);
}

void boot(root);
