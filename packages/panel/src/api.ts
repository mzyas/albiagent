import { errorMessage } from "./lib/format.ts";
import type { Command } from "./protocol.ts";

/** The server hands the page its token in the URL; desktop shells (Wails) may supply both via bootstrap. */
let baseUrl = "";
let authToken = typeof location === "undefined" ? "" : (new URLSearchParams(location.search).get("token") ?? "");

/** Configures the API origin and token (used by Wails desktop bootstrap before mounting). */
export function setApiConnection(nextBaseUrl: string, nextToken: string): void {
  baseUrl = nextBaseUrl.replace(/\/+$/, "");
  authToken = nextToken;
}

/** Returns the active auth token. */
export function apiToken(): string {
  return authToken;
}

/** Resolves a server route path against the configured base URL (relative in browser mode). */
export function apiUrl(path: string): string {
  return baseUrl ? `${baseUrl}${path}` : path;
}

let session: string | null = null;
/** The session the page is showing. Commands and workspace requests are for it. */
export function setApiSession(id: string | null): void {
  session = id;
}
/** `path` with the session it is about; the server falls back to its first session without one. */
export function forSession(path: string): string {
  return session ? `${path}${path.includes("?") ? "&" : "?"}session=${encodeURIComponent(session)}` : path;
}

export async function api<T>(
  path: string,
  body?: unknown,
  method?: "GET" | "POST" | "DELETE",
  signal?: AbortSignal,
): Promise<T> {
  const headers: Record<string, string> = { "x-albiagent-token": authToken };
  const resolved = method ?? (body === undefined ? "GET" : "POST");
  const init: RequestInit =
    body === undefined
      ? { method: resolved, headers }
      : { method: resolved, headers: { ...headers, "content-type": "application/json" }, body: JSON.stringify(body) };
  const res = await fetch(apiUrl(path), { ...init, signal });
  const data = (await res.json().catch(() => ({}))) as { error?: string };
  if (!res.ok) throw new Error(data.error ?? `request failed (${res.status})`);
  return data as T;
}

/** A sender of commands to the session showing now that stays with it, for commands that belong together. */
export function commandSender(): <T>(cmd: Command) => Promise<T> {
  const to = session;
  return <T>(cmd: Command) => api<T>("/command", to ? { ...cmd, session: to } : cmd);
}

/** Sends a command to the kernel. Resolves to an error message, or null on success. */
export async function postCommand(cmd: Command): Promise<string | null> {
  try {
    await commandSender()(cmd);
    return null;
  } catch (err) {
    return errorMessage(err);
  }
}
