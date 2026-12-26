import { errorMessage } from "./lib/format.ts";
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

export type WailsLinkDecision = { action: "ignore" } | { action: "block" } | { action: "open"; url: string };

/** Returns the Wails Go binding object when running inside the Wails desktop WebView. */
export function wailsApp(win?: unknown): WailsApp | undefined {
  const target = win ?? (typeof window === "undefined" ? undefined : window);
  return (target as { go?: { main?: { App?: WailsApp } } } | undefined)?.go?.main?.App;
}

/**
 * Classifies an anchor click inside Wails so untrusted content can neither navigate in-app nor spawn
 * same-origin/unsafe-scheme popups, while avoiding the opaque `"null" === "null"` custom-scheme pitfall.
 */
export function classifyWailsLink(
  rawHref: string | null,
  currentHref: string,
  currentOrigin: string,
): WailsLinkDecision {
  if (!rawHref || rawHref.startsWith("#")) return { action: "ignore" };
  let parsed: URL;
  try {
    parsed = new URL(rawHref, currentHref);
  } catch {
    return { action: "block" };
  }
  const sameOrigin = currentOrigin !== "null" && parsed.origin !== "null" && parsed.origin === currentOrigin;
  if (parsed.protocol === "mailto:") {
    return { action: "open", url: parsed.toString() };
  }
  if (parsed.protocol === "http:" || parsed.protocol === "https:") {
    if (sameOrigin) return { action: "block" };
    return { action: "open", url: parsed.toString() };
  }
  return { action: "block" };
}

/**
 * What the desktop app's window gives the page: the Wails Go bindings, wrapped as a `DesktopBridge`.
 * Undefined in a plain browser. Checked by shape, not trusted by name.
 */
export function desktopBridge(win?: unknown): DesktopBridge | undefined {
  const target = win ?? (typeof window === "undefined" ? undefined : window);
  const wails = wailsApp(target);
  if (typeof wails?.PickDirectory === "function") {
    const pick = wails.PickDirectory;
    return {
      pickDirectory: async (startIn) => (await pick(startIn ?? "")) || null,
    };
  }
  return undefined;
}

/** Asks for a folder with the system's picker. Resolves to null without one, after telling `onError` if that is a failure. */
export async function pickFolder(
  bridge: DesktopBridge,
  startIn: string | undefined,
  onError: (message: string) => void,
): Promise<string | null> {
  try {
    return (await bridge.pickDirectory(startIn)) || null;
  } catch (err) {
    onError(`The folder picker could not be opened (${errorMessage(err)}).`);
    return null;
  }
}
