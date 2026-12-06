import type { DesktopBridge } from "./protocol.ts";

export interface WailsBootstrap {
  baseUrl: string;
  token: string;
}

export interface WailsApp {
  GetBootstrap?: () => Promise<WailsBootstrap>;
  PickDirectory?: (startIn: string) => Promise<string>;
  OpenExternal?: (url: string) => Promise<void>;
}

/** Returns the Wails Go binding object when running inside the Wails desktop WebView. */
export function wailsApp(): WailsApp | undefined {
  return (window as { go?: { main?: { App?: WailsApp } } }).go?.main?.App;
}

/**
 * What the desktop app's window gives the page (`window.albiagent` in Electron or Wails Go bindings),
 * or undefined in a plain browser. Checked by shape, not trusted by name.
 */
export function desktopBridge(): DesktopBridge | undefined {
  const bridge = (window as { albiagent?: Partial<DesktopBridge> }).albiagent;
  if (typeof bridge?.pickDirectory === "function") return bridge as DesktopBridge;

  const wails = wailsApp();
  if (typeof wails?.PickDirectory === "function") {
    const pick = wails.PickDirectory;
    return {
      pickDirectory: async (startIn) => (await pick(startIn ?? "")) || null,
    };
  }
  return undefined;
}
