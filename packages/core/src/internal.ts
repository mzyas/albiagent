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

/** Terminates a spawned subprocess and its descendants without waiting for orphan children. */
export function killProcessTree(child: ChildProcess): Promise<void> {
  const pid = child.pid;
  if (pid === undefined || child.exitCode !== null || child.signalCode !== null) return Promise.resolve();
  if (process.platform === "win32") {
    return new Promise<void>((resolve) => {
      execFile("taskkill", ["/pid", String(pid), "/t", "/f"], { timeout: 2000, windowsHide: true }, () => resolve());
    });
  }
  try {
    process.kill(-pid, "SIGTERM");
  } catch {
    try {
      child.kill("SIGTERM");
    } catch {
      // Process may have exited already.
    }
  }
  return Promise.resolve();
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
