import { type ChildProcess, execFile } from "node:child_process";

/** Runtime check for non-array, non-null objects. */
export function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

/** Extracts a printable error message from an unknown thrown value. */
export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/** Parses serialized model tool arguments; invalid JSON becomes a marker rejected by schema validation downstream. */
export function parseToolArgs(raw: string): unknown {
  if (!raw.trim()) return {};
  try {
    return JSON.parse(raw);
  } catch {
    return { __invalid_json: raw };
  }
}

const KILL_GRACE_MS = 200;

/**
 * Terminates a spawned subprocess and its descendants without waiting for orphan children. On Unix
 * its process group gets SIGTERM, then SIGKILL for whatever is still in it after a grace period: the
 * group can outlive the subprocess, and its members can ignore SIGTERM. Spawn the child `detached`.
 */
export function killProcessTree(child: ChildProcess): Promise<void> {
  const pid = child.pid;
  if (pid === undefined) return Promise.resolve();
  const exited = child.exitCode !== null || child.signalCode !== null;
  if (process.platform === "win32") {
    // taskkill walks the tree from its root, so there is nothing for it to do once that is gone.
    if (exited) return Promise.resolve();
    return new Promise<void>((resolve) => {
      execFile("taskkill", ["/pid", String(pid), "/t", "/f"], { timeout: 2000, windowsHide: true }, () => resolve());
    });
  }
  if (!signalGroup(pid, "SIGTERM")) {
    if (!exited) child.kill("SIGTERM");
    return Promise.resolve();
  }
  return new Promise<void>((resolve) => {
    const deadline = Date.now() + KILL_GRACE_MS;
    const check = () => {
      if (signalGroup(pid, 0) && Date.now() < deadline) {
        setTimeout(check, 10);
        return;
      }
      signalGroup(pid, "SIGKILL");
      resolve();
    };
    setTimeout(check, 10);
  });
}

/** Signals the process group that `pid` leads; false if there is none to signal. */
function signalGroup(pid: number, signal: NodeJS.Signals | 0): boolean {
  try {
    process.kill(-pid, signal);
    return true;
  } catch {
    return false;
  }
}

const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);
const MAX_REDIRECTS = 10;
const BODY_HEADERS = ["content-encoding", "content-language", "content-length", "content-location", "content-type"];

/**
 * `fetch` that follows redirects only within the origin of the request: model and MCP requests carry
 * keys in headers, and conversations in bodies, that another host was never meant to see (`fetch`
 * itself drops only `authorization` and a few others across origins). A refused redirect comes back
 * as the 3xx response with the reason as its body, so a caller reports it like any HTTP error.
 */
export async function sameOriginFetch(input: Parameters<typeof fetch>[0], init: RequestInit = {}): Promise<Response> {
  let url: URL;
  let request = init;
  if (input instanceof Request) {
    url = new URL(input.url);
    const body = input.body ? await input.arrayBuffer() : null;
    request = { method: input.method, headers: input.headers, body, signal: input.signal, ...init };
  } else {
    url = new URL(input);
  }
  for (let followed = 0; ; followed++) {
    const response = await fetch(url, { ...request, redirect: "manual" });
    const location = response.headers.get("location");
    if (location === null || !REDIRECT_STATUSES.has(response.status)) return response;
    await response.body?.cancel().catch(() => {});
    const next = new URL(location, url);
    const refusal =
      next.origin !== url.origin
        ? "refused a redirect to another origin"
        : followed === MAX_REDIRECTS
          ? "stopped after too many redirects"
          : undefined;
    if (refusal) return new Response(`${refusal}; set the URL to the final address`, { status: response.status });
    // As `fetch` does: after a 303, and after a 301 or 302 to a POST, what follows is a GET without a body.
    const method = request.method?.toUpperCase() ?? "GET";
    const { status } = response;
    if (status === 303 ? method !== "HEAD" : (status === 301 || status === 302) && method === "POST") {
      const headers = new Headers(request.headers);
      for (const name of BODY_HEADERS) headers.delete(name);
      request = { ...request, method: "GET", body: null, headers };
    }
    url = next;
  }
}

function abortError(signal: AbortSignal): Error {
  return signal.reason instanceof Error ? signal.reason : new DOMException("Aborted", "AbortError");
}

/**
 * The error for a response stream that ended before its protocol said the turn was over. Some streams
 * (the openai SDK's) also end quietly on abort, so an aborted request is still reported as an abort.
 */
export function truncatedStreamError(stream: string, marker: string, signal?: AbortSignal): Error {
  if (signal?.aborted) return abortError(signal);
  return new Error(`${stream} stream ended without ${marker}; the response is incomplete.`);
}

const DEFAULT_MAX_SSE_EVENT_BYTES = 16 * 1024 * 1024;

/** Yields decoded SSE `data:` event payloads and ensures stream cancellation on abort or early exit. */
export async function* parseSseData(
  body: ReadableStream<Uint8Array>,
  signal?: AbortSignal,
  opts: { maxEventBytes?: number } = {},
): AsyncGenerator<string> {
  const maxEventBytes = opts.maxEventBytes ?? DEFAULT_MAX_SSE_EVENT_BYTES;
  const reader = body.getReader();
  const onAbort = () => {
    void reader.cancel(signal?.reason).catch(() => {});
  };
  let completed = false;
  const decoder = new TextDecoder("utf-8");
  let buffer = "";
  let dataLines: string[] = [];
  let dataBytes = 0;

  const flushEvent = (): string | null => {
    if (dataLines.length === 0) return null;
    const payload = dataLines.join("\n").trim();
    dataLines = [];
    dataBytes = 0;
    return payload || null;
  };

  if (signal?.aborted) {
    await reader.cancel(signal.reason).catch(() => {});
    reader.releaseLock();
    throw abortError(signal);
  }
  signal?.addEventListener("abort", onAbort, { once: true });

  try {
    while (true) {
      const { done, value } = await reader.read();
      if (signal?.aborted) throw abortError(signal);
      buffer += done ? decoder.decode() : decoder.decode(value, { stream: true });
      if (buffer.length > maxEventBytes) {
        throw new Error(`SSE event exceeded ${maxEventBytes} byte limit.`);
      }
      const lines = buffer.split(/\r?\n/);
      buffer = done ? "" : (lines.pop() ?? "");

      for (const line of lines) {
        if (line === "") {
          const event = flushEvent();
          if (event) yield event;
          continue;
        }
        if (line.startsWith(":")) continue;
        if (line.startsWith("data:")) {
          const piece = line.slice(5).trimStart();
          dataBytes += Buffer.byteLength(piece, "utf8") + (dataLines.length > 0 ? 1 : 0);
          if (dataBytes > maxEventBytes) {
            throw new Error(`SSE event exceeded ${maxEventBytes} byte limit.`);
          }
          dataLines.push(piece);
        }
      }
      if (done) {
        completed = true;
        const tail = flushEvent();
        if (tail) yield tail;
        break;
      }
    }
  } finally {
    signal?.removeEventListener("abort", onAbort);
    if (!completed) {
      await reader.cancel().catch(() => {});
    }
    reader.releaseLock();
  }
}
