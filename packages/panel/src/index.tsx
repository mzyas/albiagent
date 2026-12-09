import { createEffect, onCleanup } from "solid-js";
import { render } from "solid-js/web";
import { App } from "./App.tsx";
import { setApiConnection } from "./api.ts";
import { classifyWailsLink, wailsApp } from "./desktop.ts";
import { errorMessage } from "./lib/format.ts";
import { connect } from "./state/connection.ts";
import { activeId, loadSessions } from "./state/sessions.ts";
import { applyTheme, themePreference } from "./state/ui.ts";
import "./ui/styles/layers.css";
import "virtual:albiagent-tokens.css";
import "./ui/styles/reset.css";
import "./styles/features.css";

applyTheme(themePreference());

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

function installWailsExternalLinkGuard(openExternal: (url: string) => Promise<void>): void {
  const handle = (event: MouseEvent) => {
    if (event.type === "auxclick" && event.button !== 1) return;
    if (event.defaultPrevented || !(event.target instanceof Element)) return;
    const anchor = event.target.closest("a[href]");
    if (!anchor) return;
    const decision = classifyWailsLink(anchor.getAttribute("href"), location.href, location.origin);
    if (decision.action === "ignore") return;
    event.preventDefault();
    if (decision.action === "open") {
      void openExternal(decision.url).catch(() => {});
    }
  };
  document.addEventListener("click", handle);
  document.addEventListener("auxclick", handle);
}

function renderBootstrapError(container: HTMLElement, detail: string): void {
  const box = document.createElement("div");
  box.setAttribute("role", "alert");
  box.style.padding = "24px";
  box.style.fontFamily = "system-ui, sans-serif";
  const title = document.createElement("p");
  title.textContent = "Failed to connect to the Albiagent kernel.";
  const body = document.createElement("p");
  body.textContent = detail;
  box.append(title, body);
  container.replaceChildren(box);
}

async function boot(container: HTMLElement): Promise<void> {
  const wails = wailsApp();
  if (typeof wails?.GetBootstrap === "function") {
    try {
      const info = await wails.GetBootstrap();
      if (!info?.baseUrl || !info?.token) {
        renderBootstrapError(container, "Desktop bootstrap returned an incomplete kernel configuration.");
        return;
      }
      setApiConnection(info.baseUrl, info.token);
    } catch (err) {
      renderBootstrapError(container, errorMessage(err));
      return;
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
