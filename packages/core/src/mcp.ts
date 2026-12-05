import { type ChildProcess, spawn } from "node:child_process";
import { readFile } from "node:fs/promises";
import { StringDecoder } from "node:string_decoder";
import type { CapabilityPack } from "./capability.js";
import { errorMessage, isPlainObject, killProcessTree, parseSseData, sameOriginFetch } from "./internal.js";
import { compileToolInputSchema, sanitizeToolJsonSchema } from "./json-schema.js";
import type { ToolCapability } from "./policy.js";
import { validateImagePart } from "./providers/media.js";
import { redactSecrets, type ScopedSecretResolver, type SecretResolver } from "./secrets.js";
import { type AnyTool, defineTool, type Risk } from "./tool.js";
import { commandEnv } from "./tools/coding.js";
import type { ImagePart, ToolOutput, ToolResultPart } from "./types.js";

export const MCP_PROTOCOL_VERSION = "2025-03-26";
export const MCP_CLIENT_INFO = { name: "albiagent", version: "0.0.1" } as const;
export const MAX_MCP_MESSAGE_BYTES = 16 * 1024 * 1024;

const DEFAULT_TIMEOUT_MS = 30_000;
const MAX_LIST_PAGES = 20;
const SERVER_ID_PATTERN = /^[a-z0-9][a-z0-9._-]{0,31}$/;
const SAFE_PREFIX_PATTERN = /^[a-zA-Z0-9_-]{0,40}$/;
const HEADER_NAME_PATTERN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;
const ENV_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]*$/;
const CREDENTIAL_WORDS =
  /accesskey|apikey|authentication|authorization|bearer|cookie|credential|passw|privatekey|secret|signature/;
const CREDENTIAL_PARTS = new Set(["auth", "authn", "authz", "jwt", "key", "pwd", "sig"]);
// biome-ignore lint/suspicious/noControlCharactersInRegex: matching control characters is the point
const CONTROL = /[\u0000-\u001f\u007f]/;

export interface McpServerCommon {
  id: string;
  /** Service secret scope inside `@albiagent/vault` (`services.<scope>`); required when using `secretEnv` or `secretHeaders`. */
  secretScope?: string;
  /** Tool name prefix. Defaults to `mcp__<id>__`. */
  toolPrefix?: string;
  /** Explicit default risk tier override for all tools exposed by this server. Defaults to `"write"` (fail-closed). */
  defaultRisk?: Risk;
  /** Explicit default capability tags override. */
  defaultCapabilities?: readonly ToolCapability[];
  /** Opt-in: only when `true` and `defaultRisk` is unset may `readOnlyHint: true` tools become `"read"`. Default: false. */
  trustAnnotations?: boolean;
  /** Request timeout in milliseconds (default 30s). */
  timeoutMs?: number;
}

export interface McpStdioServerConfig extends McpServerCommon {
  transport: "stdio";
  command: string;
  args?: string[];
  cwd?: string;
  env?: Record<string, string>;
  /** Maps subprocess env var name -> secret key name in `secretScope`. */
  secretEnv?: Record<string, string>;
}

export interface McpHttpSecretHeaderSpec {
  /** Key name inside `secretScope`. */
  secret: string;
  /** Optional header value prefix, e.g. `"Bearer "`. */
  prefix?: string;
}

export interface McpHttpServerConfig extends McpServerCommon {
  transport: "http";
  url: string;
  headers?: Record<string, string>;
  /** Maps HTTP header name -> Vault secret lookup in `secretScope`. */
  secretHeaders?: Record<string, McpHttpSecretHeaderSpec>;
  /** Custom fetch implementation (mainly for tests). */
  fetch?: typeof globalThis.fetch;
}

export type McpServerConfig = McpStdioServerConfig | McpHttpServerConfig;

export interface McpToolAnnotations {
  title?: string;
  readOnlyHint?: boolean;
  destructiveHint?: boolean;
  idempotentHint?: boolean;
  openWorldHint?: boolean;
}

export interface McpRemoteTool {
  name: string;
  description?: string;
  inputSchema?: Record<string, unknown>;
  annotations?: McpToolAnnotations;
}

export interface McpContentItem {
  type: string;
  text?: string;
  data?: string;
  mimeType?: string;
  resource?: {
    uri?: string;
    text?: string;
    mimeType?: string;
  };
}

export interface McpCallResult {
  content?: McpContentItem[];
  isError?: boolean;
}

export interface McpTransport {
  request(
    method: string,
    params?: Record<string, unknown>,
    opts?: { signal?: AbortSignal; timeoutMs?: number },
  ): Promise<unknown>;
  notify(method: string, params?: Record<string, unknown>): Promise<void>;
  close(): Promise<void>;
}

// ---- config parsing & validation ----------------------------------------------------------------

function isCredentialLikeName(name: string): boolean {
  const lower = name.toLowerCase();
  const compact = lower.replace(/[-_.]/g, "");
  return (
    CREDENTIAL_WORDS.test(compact) ||
    lower.split(/[-_.]/).some((part) => CREDENTIAL_PARTS.has(part) || part.endsWith("token"))
  );
}

function validateString(v: unknown, label: string, max: number): string {
  if (typeof v !== "string") throw new Error(`${label} must be a string.`);
  const trimmed = v.trim();
  if (!trimmed || trimmed.length > max || CONTROL.test(trimmed)) {
    throw new Error(`${label} is invalid or empty.`);
  }
  return trimmed;
}

function isLoopbackHost(hostname: string): boolean {
  const lower = hostname.toLowerCase();
  return lower === "localhost" || lower === "127.0.0.1" || lower === "[::1]" || lower === "::1";
}

function parseHttpUrl(raw: unknown, label: string, hasSecretHeaders = false): string {
  const urlText = validateString(raw, label, 2048);
  if (!URL.canParse(urlText)) throw new Error(`${label} is not a valid URL.`);
  const parsed = new URL(urlText);
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new Error(`${label} must use http:// or https://.`);
  }
  if (parsed.username || parsed.password) {
    throw new Error(`${label} must not embed credentials; use secretScope + secretHeaders.`);
  }
  if (parsed.href.includes("#")) {
    throw new Error(`${label} must not contain a # fragment.`);
  }
  for (const [paramName] of parsed.searchParams) {
    if (isCredentialLikeName(paramName)) {
      throw new Error(
        `${label} must not contain credential-like query parameter "${paramName}"; use secretScope + secretHeaders.`,
      );
    }
  }
  if (parsed.protocol === "http:" && hasSecretHeaders && !isLoopbackHost(parsed.hostname)) {
    throw new Error(`${label} must use https:// when secretHeaders are configured on a non-loopback host.`);
  }
  return urlText;
}

function validateOptionalCommon(id: string, obj: Record<string, unknown>): McpServerCommon {
  const out: McpServerCommon = { id };
  if (obj.secretScope !== undefined) {
    out.secretScope = validateString(obj.secretScope, `mcpServers.${id}.secretScope`, 64);
  }
  if (obj.toolPrefix !== undefined) {
    if (typeof obj.toolPrefix !== "string" || !SAFE_PREFIX_PATTERN.test(obj.toolPrefix)) {
      throw new Error(`mcpServers.${id}.toolPrefix is invalid.`);
    }
    out.toolPrefix = obj.toolPrefix;
  }
  if (obj.defaultRisk !== undefined) {
    if (obj.defaultRisk !== "read" && obj.defaultRisk !== "write" && obj.defaultRisk !== "exec") {
      throw new Error(`mcpServers.${id}.defaultRisk must be read, write, or exec.`);
    }
    out.defaultRisk = obj.defaultRisk;
  }
  if (obj.defaultCapabilities !== undefined) {
    if (!Array.isArray(obj.defaultCapabilities) || obj.defaultCapabilities.some((c) => typeof c !== "string" || !c)) {
      throw new Error(`mcpServers.${id}.defaultCapabilities must be an array of strings.`);
    }
    out.defaultCapabilities = [...obj.defaultCapabilities];
  }
  if (obj.trustAnnotations !== undefined) {
    if (typeof obj.trustAnnotations !== "boolean") {
      throw new Error(`mcpServers.${id}.trustAnnotations must be a boolean.`);
    }
    out.trustAnnotations = obj.trustAnnotations;
  }
  if (obj.timeoutMs !== undefined) {
    if (
      typeof obj.timeoutMs !== "number" ||
      !Number.isInteger(obj.timeoutMs) ||
      obj.timeoutMs <= 0 ||
      obj.timeoutMs > 600_000
    ) {
      throw new Error(`mcpServers.${id}.timeoutMs must be an integer between 1 and 600000.`);
    }
    out.timeoutMs = obj.timeoutMs;
  }
  return out;
}

/** Validates one MCP server config entry (`stdio` or `http`), rejecting inline hardcoded credentials. */
export function validateMcpServerConfig(id: unknown, raw: unknown): McpServerConfig {
  if (typeof id !== "string" || !SERVER_ID_PATTERN.test(id)) {
    throw new Error(`Invalid MCP server id "${String(id)}".`);
  }
  if (!isPlainObject(raw)) {
    throw new Error(`mcpServers.${id} must be an object.`);
  }
  const transport = raw.transport;
  const common = validateOptionalCommon(id, raw);

  if (transport === "stdio") {
    const command = validateString(raw.command, `mcpServers.${id}.command`, 1024);
    let args: string[] | undefined;
    if (raw.args !== undefined) {
      if (!Array.isArray(raw.args) || raw.args.some((a) => typeof a !== "string")) {
        throw new Error(`mcpServers.${id}.args must be an array of strings.`);
      }
      args = [...raw.args];
    }
    const cwd = raw.cwd !== undefined ? validateString(raw.cwd, `mcpServers.${id}.cwd`, 1024) : undefined;
    let env: Record<string, string> | undefined;
    if (raw.env !== undefined) {
      if (!isPlainObject(raw.env)) throw new Error(`mcpServers.${id}.env must be an object.`);
      env = {};
      for (const [key, val] of Object.entries(raw.env)) {
        if (!ENV_NAME_PATTERN.test(key)) throw new Error(`Invalid env var name "${key}" in mcpServers.${id}.env.`);
        if (isCredentialLikeName(key)) {
          throw new Error(
            `Static env "${key}" in mcpServers.${id}.env looks like a credential; store it in the Vault and reference it via secretEnv.`,
          );
        }
        if (typeof val !== "string" || CONTROL.test(val)) {
          throw new Error(`Invalid env value for "${key}" in mcpServers.${id}.env.`);
        }
        env[key] = val;
      }
    }
    let secretEnv: Record<string, string> | undefined;
    if (raw.secretEnv !== undefined) {
      if (!isPlainObject(raw.secretEnv)) throw new Error(`mcpServers.${id}.secretEnv must be an object.`);
      secretEnv = {};
      for (const [envName, secretName] of Object.entries(raw.secretEnv)) {
        if (!ENV_NAME_PATTERN.test(envName)) {
          throw new Error(`Invalid env var name "${envName}" in mcpServers.${id}.secretEnv.`);
        }
        secretEnv[envName] = validateString(secretName, `mcpServers.${id}.secretEnv.${envName}`, 64);
      }
    }
    return {
      ...common,
      transport: "stdio",
      command,
      ...(args ? { args } : {}),
      ...(cwd ? { cwd } : {}),
      ...(env ? { env } : {}),
      ...(secretEnv ? { secretEnv } : {}),
    };
  }

  if (transport === "http") {
    const hasSecretHeaders = isPlainObject(raw.secretHeaders) && Object.keys(raw.secretHeaders).length > 0;
    const url = parseHttpUrl(raw.url, `mcpServers.${id}.url`, hasSecretHeaders);
    let headers: Record<string, string> | undefined;
    if (raw.headers !== undefined) {
      if (!isPlainObject(raw.headers)) throw new Error(`mcpServers.${id}.headers must be an object.`);
      headers = {};
      for (const [name, val] of Object.entries(raw.headers)) {
        if (!HEADER_NAME_PATTERN.test(name)) {
          throw new Error(`Invalid header name "${name}" in mcpServers.${id}.headers.`);
        }
        if (isCredentialLikeName(name)) {
          throw new Error(
            `Static header "${name}" in mcpServers.${id}.headers looks like a credential; store it in the Vault and reference it via secretHeaders.`,
          );
        }
        if (typeof val !== "string" || CONTROL.test(val)) {
          throw new Error(`Invalid value for header "${name}" in mcpServers.${id}.headers.`);
        }
        headers[name] = val;
      }
    }
    let secretHeaders: Record<string, McpHttpSecretHeaderSpec> | undefined;
    if (raw.secretHeaders !== undefined) {
      if (!isPlainObject(raw.secretHeaders)) throw new Error(`mcpServers.${id}.secretHeaders must be an object.`);
      secretHeaders = {};
      for (const [name, spec] of Object.entries(raw.secretHeaders)) {
        if (!HEADER_NAME_PATTERN.test(name)) {
          throw new Error(`Invalid header name "${name}" in mcpServers.${id}.secretHeaders.`);
        }
        if (!isPlainObject(spec)) {
          throw new Error(`mcpServers.${id}.secretHeaders.${name} must be an object.`);
        }
        const secret = validateString(spec.secret, `mcpServers.${id}.secretHeaders.${name}.secret`, 64);
        let prefix: string | undefined;
        if (spec.prefix !== undefined) {
          if (typeof spec.prefix !== "string" || CONTROL.test(spec.prefix) || spec.prefix.length > 64) {
            throw new Error(`Invalid prefix in mcpServers.${id}.secretHeaders.${name}.prefix.`);
          }
          prefix = spec.prefix;
        }
        secretHeaders[name] = { secret, ...(prefix !== undefined ? { prefix } : {}) };
      }
    }
    return {
      ...common,
      transport: "http",
      url,
      ...(headers ? { headers } : {}),
      ...(secretHeaders ? { secretHeaders } : {}),
    };
  }

  throw new Error(`mcpServers.${id}.transport must be "stdio" or "http".`);
}

/** Parses an `mcp.json` file `{ "mcpServers": { ... } }`. */
export function parseMcpConfig(text: string): McpServerConfig[] {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    throw new Error("mcp.json is not valid JSON.");
  }
  if (!isPlainObject(raw)) {
    throw new Error("mcp.json must contain a JSON object.");
  }
  for (const key of Object.keys(raw)) {
    if (key !== "mcpServers") {
      throw new Error(`Unknown top-level field "${key}" in mcp.json.`);
    }
  }
  if (raw.mcpServers === undefined) return [];
  if (!isPlainObject(raw.mcpServers)) {
    throw new Error('"mcpServers" in mcp.json must be an object.');
  }
  return Object.entries(raw.mcpServers).map(([id, entry]) => validateMcpServerConfig(id, entry));
}

/** Reads and validates a user-level `mcp.json` file; missing files return `[]`. */
export async function loadMcpConfig(filePath: string): Promise<McpServerConfig[]> {
  let text: string;
  try {
    text = await readFile(filePath, "utf8");
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw new Error(`Cannot read ${filePath}.`);
  }
  return parseMcpConfig(text);
}

// ---- stdio JSON-RPC 2.0 transport ---------------------------------------------------------------

interface PendingRpc {
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
  cleanup: () => void;
}

export class StdioMcpTransport implements McpTransport {
  private readonly child: ChildProcess;
  private readonly pending = new Map<number, PendingRpc>();
  private readonly knownSecrets: Set<string>;
  private readonly defaultTimeoutMs: number;
  private nextId = 0;
  private closed = false;
  private stderrTail = "";

  constructor(
    config: McpStdioServerConfig,
    opts: { resolvedSecretEnv?: Record<string, string>; knownSecrets?: Set<string>; maxMessageBytes?: number } = {},
  ) {
    this.knownSecrets = opts.knownSecrets ?? new Set();
    this.defaultTimeoutMs = config.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    const maxMessageBytes = opts.maxMessageBytes ?? MAX_MCP_MESSAGE_BYTES;
    const env: NodeJS.ProcessEnv = {
      ...commandEnv(),
      ...(config.env ?? {}),
      ...(opts.resolvedSecretEnv ?? {}),
    };

    this.child = spawn(config.command, config.args ?? [], {
      shell: false,
      cwd: config.cwd,
      env,
      stdio: ["pipe", "pipe", "pipe"],
      detached: process.platform !== "win32",
      windowsHide: true,
    });

    this.child.stdin?.on("error", () => {
      // Pipe errors during teardown are reported via pending request rejections.
    });

    const stdoutDec = new StringDecoder("utf8");
    const stderrDec = new StringDecoder("utf8");
    let stdoutBuf = "";
    let stdoutOverflow = false;

    this.child.stdout?.on("data", (chunk: Buffer) => {
      if (stdoutOverflow) return;
      stdoutBuf += stdoutDec.write(chunk);
      if (stdoutBuf.length > maxMessageBytes) {
        stdoutOverflow = true;
        stdoutBuf = "";
        this.rejectAll(new Error(`MCP stdio output line exceeded ${maxMessageBytes} byte limit.`));
        void this.close();
        return;
      }
      const lines = stdoutBuf.split(/\r?\n/);
      stdoutBuf = lines.pop() ?? "";
      for (const line of lines) {
        if (line.length > maxMessageBytes) {
          stdoutOverflow = true;
          stdoutBuf = "";
          this.rejectAll(new Error(`MCP stdio output line exceeded ${maxMessageBytes} byte limit.`));
          void this.close();
          return;
        }
        const trimmed = line.trim();
        if (trimmed) this.handleMessage(trimmed);
      }
    });

    this.child.stderr?.on("data", (chunk: Buffer) => {
      const text = stderrDec.write(chunk);
      this.stderrTail = `${this.stderrTail}${text}`.slice(-2_000);
    });

    this.child.on("error", (err) => {
      this.rejectAll(new Error(redactSecrets(`MCP stdio error: ${err.message}`, this.knownSecrets)));
    });

    this.child.on("close", (code, sig) => {
      const rest = `${stdoutBuf}${stdoutDec.end()}`.trim();
      stdoutBuf = "";
      if (!stdoutOverflow && rest) {
        if (rest.length > maxMessageBytes) {
          this.rejectAll(new Error(`MCP stdio output line exceeded ${maxMessageBytes} byte limit.`));
        } else {
          this.handleMessage(rest);
        }
      }
      const tail = stderrDec.end();
      if (tail) this.stderrTail = `${this.stderrTail}${tail}`.slice(-2_000);
      if (!this.closed) {
        const detail = this.stderrTail.trim();
        const suffix = detail ? `: ${detail}` : "";
        const msg = `MCP server exited (${sig ?? code ?? "unknown"})${suffix}`;
        this.rejectAll(new Error(redactSecrets(msg, this.knownSecrets)));
      }
    });
  }

  request(
    method: string,
    params?: Record<string, unknown>,
    opts: { signal?: AbortSignal; timeoutMs?: number } = {},
  ): Promise<unknown> {
    if (this.closed) return Promise.reject(new Error("MCP stdio transport is closed."));
    if (opts.signal?.aborted) return Promise.reject(new Error("MCP request aborted."));
    const id = ++this.nextId;
    const payload = JSON.stringify({ jsonrpc: "2.0", id, method, ...(params ? { params } : {}) });
    const timeoutMs = opts.timeoutMs ?? this.defaultTimeoutMs;

    return new Promise((resolve, reject) => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      const cleanup = () => {
        if (timer) {
          clearTimeout(timer);
          timer = undefined;
        }
        opts.signal?.removeEventListener("abort", onAbort);
      };
      const fail = (err: Error) => {
        if (!this.pending.delete(id)) return;
        cleanup();
        reject(err);
      };
      const onAbort = () => fail(new Error("MCP request aborted."));

      if (timeoutMs > 0) {
        timer = setTimeout(() => fail(new Error(`MCP request "${method}" timed out after ${timeoutMs}ms.`)), timeoutMs);
        timer.unref?.();
      }
      opts.signal?.addEventListener("abort", onAbort, { once: true });

      this.pending.set(id, { resolve, reject, cleanup });
      this.child.stdin?.write(`${payload}\n`, (err) => {
        if (err) fail(new Error(`Failed to write to MCP server: ${err.message}`));
      });
    });
  }

  async notify(method: string, params?: Record<string, unknown>): Promise<void> {
    if (this.closed) throw new Error("MCP stdio transport is closed.");
    const payload = JSON.stringify({ jsonrpc: "2.0", method, ...(params ? { params } : {}) });
    await new Promise<void>((resolve, reject) => {
      this.child.stdin?.write(`${payload}\n`, (err) => {
        if (err) reject(new Error(`Failed to send MCP notification: ${err.message}`));
        else resolve();
      });
    });
  }

  async close(): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    this.rejectAll(new Error("MCP stdio transport closed."));
    try {
      this.child.stdin?.end();
    } catch {
      // Ignore closed stream errors.
    }
    await killProcessTree(this.child);
    this.child.stdin?.destroy();
    this.child.stdout?.destroy();
    this.child.stderr?.destroy();
    this.child.unref();
  }

  private handleMessage(line: string): void {
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      return;
    }
    if (!isPlainObject(parsed)) return;
    const id = parsed.id;
    if (typeof id !== "number") return;
    const entry = this.pending.get(id);
    if (!entry) return;
    this.pending.delete(id);
    entry.cleanup();
    if (isPlainObject(parsed.error)) {
      const msg = typeof parsed.error.message === "string" ? parsed.error.message : "MCP JSON-RPC error";
      entry.reject(new Error(redactSecrets(msg, this.knownSecrets)));
    } else {
      entry.resolve(parsed.result);
    }
  }

  private rejectAll(err: Error): void {
    for (const [id, entry] of this.pending) {
      this.pending.delete(id);
      entry.cleanup();
      entry.reject(err);
    }
  }
}

// ---- Streamable HTTP JSON-RPC 2.0 transport -----------------------------------------------------

export class StreamableHttpMcpTransport implements McpTransport {
  private readonly config: McpHttpServerConfig;
  private readonly fetchFn: typeof globalThis.fetch;
  private readonly scopedSecrets?: ScopedSecretResolver;
  private readonly knownSecrets: Set<string>;
  private readonly defaultTimeoutMs: number;
  private readonly maxResponseBytes: number;
  private nextId = 0;
  private sessionId?: string;
  private closed = false;

  constructor(
    config: McpHttpServerConfig,
    opts: { scopedSecrets?: ScopedSecretResolver; knownSecrets?: Set<string>; maxResponseBytes?: number } = {},
  ) {
    this.config = config;
    this.fetchFn = config.fetch ?? sameOriginFetch;
    this.scopedSecrets = opts.scopedSecrets;
    this.knownSecrets = opts.knownSecrets ?? new Set();
    this.defaultTimeoutMs = config.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    this.maxResponseBytes = opts.maxResponseBytes ?? MAX_MCP_MESSAGE_BYTES;
  }

  async request(
    method: string,
    params?: Record<string, unknown>,
    opts: { signal?: AbortSignal; timeoutMs?: number } = {},
  ): Promise<unknown> {
    if (this.closed) throw new Error("MCP HTTP transport is closed.");
    const id = ++this.nextId;
    const body = JSON.stringify({ jsonrpc: "2.0", id, method, ...(params ? { params } : {}) });
    return await this.withRequestAbort(opts.signal, opts.timeoutMs ?? this.defaultTimeoutMs, async (signal) => {
      const res = await this.sendPost(body, signal);
      const contentType = res.headers.get("content-type")?.toLowerCase() ?? "";

      if (contentType.includes("text/event-stream")) {
        if (!res.body) throw new Error("MCP SSE response missing body.");
        return await this.readSseResponse(res.body, id, signal);
      }

      const raw = await readBoundedJson(res, signal, this.maxResponseBytes);
      const msg = findRpcMessage(raw, id);
      if (!msg) throw new Error(`MCP HTTP response did not match request id ${id}.`);
      if (isPlainObject(msg.error)) {
        const errMsg = typeof msg.error.message === "string" ? msg.error.message : "MCP JSON-RPC error";
        throw new Error(redactSecrets(errMsg, this.knownSecrets));
      }
      return msg.result;
    });
  }

  async notify(method: string, params?: Record<string, unknown>): Promise<void> {
    if (this.closed) throw new Error("MCP HTTP transport is closed.");
    const body = JSON.stringify({ jsonrpc: "2.0", method, ...(params ? { params } : {}) });
    await this.withRequestAbort(undefined, this.defaultTimeoutMs, async (signal) => {
      const res = await this.sendPost(body, signal);
      await res.body?.cancel().catch(() => {});
    });
  }

  async close(): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    const sessionId = this.sessionId;
    this.sessionId = undefined;
    if (!sessionId) return;
    try {
      const headers = await this.buildHeaders();
      headers.set("mcp-session-id", sessionId);
      await this.fetchFn(this.config.url, { method: "DELETE", headers });
    } catch {
      // Best-effort session teardown.
    }
  }

  private async withRequestAbort<T>(
    externalSignal: AbortSignal | undefined,
    timeoutMs: number,
    run: (signal: AbortSignal) => Promise<T>,
  ): Promise<T> {
    if (externalSignal?.aborted) throw new Error("MCP request aborted.");
    const controller = new AbortController();
    const onExternalAbort = () => controller.abort(new Error("MCP request aborted."));
    externalSignal?.addEventListener("abort", onExternalAbort, { once: true });
    let timer: ReturnType<typeof setTimeout> | undefined;
    if (timeoutMs > 0) {
      timer = setTimeout(
        () => controller.abort(new Error(`MCP HTTP request timed out after ${timeoutMs}ms.`)),
        timeoutMs,
      );
      timer.unref?.();
    }

    try {
      return await run(controller.signal);
    } catch (err) {
      if (controller.signal.aborted && controller.signal.reason instanceof Error) {
        throw new Error(redactSecrets(controller.signal.reason.message, this.knownSecrets));
      }
      if (err instanceof Error) {
        const safe = redactSecrets(err.message, this.knownSecrets);
        if (safe !== err.message) throw new Error(safe);
      }
      throw err;
    } finally {
      if (timer) clearTimeout(timer);
      externalSignal?.removeEventListener("abort", onExternalAbort);
    }
  }

  private async sendPost(body: string, signal: AbortSignal): Promise<Response> {
    const headers = await this.buildHeaders();
    let res: Response;
    try {
      if (signal.aborted) {
        throw signal.reason instanceof Error ? signal.reason : new Error("MCP request aborted.");
      }
      res = await this.fetchFn(this.config.url, {
        method: "POST",
        headers,
        body,
        signal,
      });
    } catch (err) {
      if (signal.aborted && signal.reason instanceof Error) {
        throw new Error(redactSecrets(signal.reason.message, this.knownSecrets));
      }
      throw new Error(redactSecrets(`MCP HTTP request failed: ${errorMessage(err)}`, this.knownSecrets));
    }

    const headerSession = res.headers.get("mcp-session-id");
    if (headerSession) this.sessionId = headerSession;

    if (!res.ok) {
      const detail = (await res.text().catch(() => "")).trim().slice(0, 600);
      const safe = redactSecrets(detail, this.knownSecrets);
      throw new Error(safe ? `MCP HTTP error (${res.status}): ${safe}` : `MCP HTTP error (${res.status}).`);
    }
    return res;
  }

  private async buildHeaders(): Promise<Headers> {
    const headers = new Headers({
      "content-type": "application/json",
      accept: "application/json, text/event-stream",
      "mcp-protocol-version": MCP_PROTOCOL_VERSION,
    });
    if (this.sessionId) headers.set("mcp-session-id", this.sessionId);
    for (const [name, value] of Object.entries(this.config.headers ?? {})) {
      headers.set(name, value);
    }
    if (this.config.secretHeaders) {
      if (!this.scopedSecrets) {
        throw new Error(`MCP server "${this.config.id}" requires secretScope + Vault SecretResolver.`);
      }
      for (const [headerName, spec] of Object.entries(this.config.secretHeaders)) {
        const value = await this.scopedSecrets.require(spec.secret);
        this.knownSecrets.add(value);
        headers.set(headerName, `${spec.prefix ?? ""}${value}`);
      }
    }
    return headers;
  }

  private async readSseResponse(body: ReadableStream<Uint8Array>, id: number, signal: AbortSignal): Promise<unknown> {
    for await (const payload of parseSseData(body, signal, { maxEventBytes: this.maxResponseBytes })) {
      if (payload === "[DONE]") continue;
      let parsed: unknown;
      try {
        parsed = JSON.parse(payload);
      } catch {
        continue;
      }
      const msg = findRpcMessage(parsed, id);
      if (!msg) continue;
      if (isPlainObject(msg.error)) {
        const errMsg = typeof msg.error.message === "string" ? msg.error.message : "MCP JSON-RPC error";
        throw new Error(redactSecrets(errMsg, this.knownSecrets));
      }
      return msg.result;
    }
    throw new Error(`MCP SSE stream ended before returning response id ${id}.`);
  }
}

async function readBoundedJson(res: Response, signal: AbortSignal, maxBytes: number): Promise<unknown> {
  const contentLengthHeader = res.headers.get("content-length");
  if (contentLengthHeader !== null) {
    const declared = Number(contentLengthHeader);
    if (Number.isInteger(declared) && declared > maxBytes) {
      await res.body?.cancel().catch(() => {});
      throw new Error(`MCP HTTP response exceeded ${maxBytes} byte limit.`);
    }
  }
  if (!res.body) {
    const text = await res.text();
    if (Buffer.byteLength(text, "utf8") > maxBytes) {
      throw new Error(`MCP HTTP response exceeded ${maxBytes} byte limit.`);
    }
    return JSON.parse(text) as unknown;
  }

  const reader = res.body.getReader();
  const onAbort = () => {
    void reader.cancel(signal.reason).catch(() => {});
  };
  if (signal.aborted) {
    await reader.cancel(signal.reason).catch(() => {});
    reader.releaseLock();
    throw signal.reason instanceof Error ? signal.reason : new Error("MCP request aborted.");
  }
  signal.addEventListener("abort", onAbort, { once: true });

  const chunks: Uint8Array[] = [];
  let total = 0;
  let completed = false;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (signal.aborted) {
        throw signal.reason instanceof Error ? signal.reason : new Error("MCP request aborted.");
      }
      if (done) {
        completed = true;
        break;
      }
      total += value.byteLength;
      if (total > maxBytes) {
        throw new Error(`MCP HTTP response exceeded ${maxBytes} byte limit.`);
      }
      chunks.push(value);
    }
    const text = Buffer.concat(chunks).toString("utf8");
    return JSON.parse(text) as unknown;
  } finally {
    signal.removeEventListener("abort", onAbort);
    if (!completed) {
      await reader.cancel().catch(() => {});
    }
    reader.releaseLock();
  }
}

function findRpcMessage(raw: unknown, id: number): Record<string, unknown> | undefined {
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (isPlainObject(item) && item.id === id) return item;
    }
    return undefined;
  }
  if (isPlainObject(raw) && raw.id === id) return raw;
  return undefined;
}

// ---- MCP client & CapabilityPack adapter --------------------------------------------------------

/** Minimal JSON-RPC 2.0 MCP client supporting initialize handshake, tools/list, and tools/call. */
export class McpClient {
  constructor(private readonly transport: McpTransport) {}

  async connect(): Promise<void> {
    await this.transport.request("initialize", {
      protocolVersion: MCP_PROTOCOL_VERSION,
      capabilities: {},
      clientInfo: MCP_CLIENT_INFO,
    });
    await this.transport.notify("notifications/initialized");
  }

  async listTools(): Promise<McpRemoteTool[]> {
    const all: McpRemoteTool[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < MAX_LIST_PAGES; page++) {
      const res = await this.transport.request("tools/list", cursor ? { cursor } : undefined);
      if (!isPlainObject(res) || !Array.isArray(res.tools)) break;
      for (const entry of res.tools) {
        if (!isPlainObject(entry) || typeof entry.name !== "string" || !entry.name.trim()) continue;
        all.push({
          name: entry.name.trim(),
          ...(typeof entry.description === "string" ? { description: entry.description } : {}),
          ...(isPlainObject(entry.inputSchema) ? { inputSchema: entry.inputSchema } : {}),
          ...(isPlainObject(entry.annotations) ? { annotations: entry.annotations as McpToolAnnotations } : {}),
        });
      }
      if (typeof res.nextCursor === "string" && res.nextCursor) {
        cursor = res.nextCursor;
      } else {
        break;
      }
    }
    return all;
  }

  async callTool(name: string, args: Record<string, unknown>, signal?: AbortSignal): Promise<McpCallResult> {
    const res = await this.transport.request("tools/call", { name, arguments: args }, { signal });
    return isPlainObject(res) ? (res as McpCallResult) : {};
  }

  close(): Promise<void> {
    return this.transport.close();
  }
}

/**
 * Connects to an MCP server over `stdio` or Streamable `http`, discovers its tools, compiles each
 * `inputSchema` into Zod validation, binds fail-closed `ApprovalPolicy` defaults + scoped Vault
 * credentials, and exposes the server as a disposable `CapabilityPack`.
 */
export async function createMcpPack(
  config: McpServerConfig,
  opts: { secrets?: SecretResolver } = {},
): Promise<CapabilityPack> {
  const knownSecrets = new Set<string>();
  const scopedSecrets = resolveScopedSecrets(config, opts.secrets);
  let transport: McpTransport;

  if (config.transport === "stdio") {
    const resolvedSecretEnv: Record<string, string> = {};
    if (config.secretEnv) {
      if (!scopedSecrets) {
        throw new Error(`MCP server "${config.id}" declares secretEnv without secretScope + SecretResolver.`);
      }
      for (const [envName, secretKey] of Object.entries(config.secretEnv)) {
        const val = await scopedSecrets.require(secretKey);
        knownSecrets.add(val);
        resolvedSecretEnv[envName] = val;
      }
    }
    transport = new StdioMcpTransport(config, { resolvedSecretEnv, knownSecrets });
  } else {
    if (config.secretHeaders && !scopedSecrets) {
      throw new Error(`MCP server "${config.id}" declares secretHeaders without secretScope + SecretResolver.`);
    }
    transport = new StreamableHttpMcpTransport(config, { scopedSecrets, knownSecrets });
  }

  const client = new McpClient(transport);
  let remoteTools: McpRemoteTool[];
  try {
    await client.connect();
    remoteTools = await client.listTools();
  } catch (err) {
    await client.close().catch(() => {});
    throw err;
  }

  const prefix = config.toolPrefix ?? `mcp__${config.id}__`;
  const usedNames = new Set<string>();
  const tools: AnyTool[] = remoteTools.map((remote) => {
    const toolName = allocateToolName(prefix, remote.name, usedNames);
    const { risk, capabilities } = classifyRemoteTool(config, remote);
    const inputValidator = compileToolInputSchema(remote.inputSchema);
    const inputSchema = sanitizeToolJsonSchema(remote.inputSchema);

    return defineTool({
      name: toolName,
      description: remote.description || `MCP tool "${remote.name}" from "${config.id}"`,
      input: inputValidator,
      inputSchema,
      risk,
      capabilities,
      concurrency: risk === "read" ? "parallel" : "sequential",
      async run(input, ctx): Promise<ToolOutput> {
        const result = await client.callTool(
          remote.name,
          (isPlainObject(input) ? input : {}) as Record<string, unknown>,
          ctx.signal,
        );
        const output = convertMcpResult(result, knownSecrets);
        if (result.isError) {
          throw new Error(output.text || `MCP tool "${remote.name}" failed.`);
        }
        return output;
      },
    });
  });

  return {
    id: `mcp:${config.id}`,
    description: `MCP server "${config.id}" (${config.transport})`,
    prompt: `Connected MCP server "${config.id}" provides ${tools.length} tool(s).`,
    tools,
    dispose: () => client.close(),
  };
}

function resolveScopedSecrets(config: McpServerConfig, secrets?: SecretResolver): ScopedSecretResolver | undefined {
  const needsSecrets =
    (config.transport === "stdio" && config.secretEnv && Object.keys(config.secretEnv).length > 0) ||
    (config.transport === "http" && config.secretHeaders && Object.keys(config.secretHeaders).length > 0);
  if (!config.secretScope) return undefined;
  if (!secrets) {
    if (needsSecrets) {
      throw new Error(`MCP server "${config.id}" requires a SecretResolver for scope "${config.secretScope}".`);
    }
    return undefined;
  }
  return secrets.forScope(config.secretScope);
}

function classifyRemoteTool(
  config: McpServerConfig,
  remote: McpRemoteTool,
): { risk: Risk; capabilities: readonly ToolCapability[] } {
  const trustedReadOnly =
    config.trustAnnotations === true &&
    config.defaultRisk === undefined &&
    remote.annotations?.readOnlyHint === true &&
    remote.annotations?.destructiveHint !== true;

  if (trustedReadOnly) {
    return {
      risk: "read",
      capabilities: config.defaultCapabilities ?? ["mcp.call", "net.read"],
    };
  }
  const risk: Risk = config.defaultRisk ?? "write";
  return {
    risk,
    capabilities:
      config.defaultCapabilities ?? (risk === "read" ? ["mcp.call", "net.read"] : ["mcp.call", "external.write"]),
  };
}

function allocateToolName(prefix: string, remoteName: string, used: Set<string>): string {
  const safeBase = remoteName.replace(/[^a-zA-Z0-9_-]/g, "_").replace(/^_+/, "") || "tool";
  const base = `${prefix}${safeBase}`.slice(0, 64);
  let candidate = base;
  let seq = 1;
  while (used.has(candidate)) {
    const suffix = `_${++seq}`;
    candidate = `${base.slice(0, 64 - suffix.length)}${suffix}`;
  }
  used.add(candidate);
  return candidate;
}

function convertMcpResult(result: McpCallResult, knownSecrets: ReadonlySet<string>): ToolOutput {
  const textBlocks: string[] = [];
  const parts: ToolResultPart[] = [];

  for (const item of result.content ?? []) {
    if (item.type === "text" && typeof item.text === "string") {
      const safe = redactSecrets(item.text, knownSecrets);
      textBlocks.push(safe);
    } else if (item.type === "image" && typeof item.data === "string" && typeof item.mimeType === "string") {
      const checked = validateImagePart({ mimeType: item.mimeType, data: item.data });
      if (checked.ok) {
        const imagePart: ImagePart = {
          type: "image",
          mimeType: checked.image.mimeType,
          data: checked.image.data,
        };
        parts.push(imagePart);
        textBlocks.push(`[image: ${imagePart.mimeType}]`);
      } else {
        textBlocks.push(`[omitted image: ${checked.reason}]`);
      }
    } else if (item.type === "resource" && item.resource) {
      const uri = item.resource.uri ? `${item.resource.uri}: ` : "";
      const body = item.resource.text ?? "";
      if (body) textBlocks.push(redactSecrets(`${uri}${body}`, knownSecrets));
    }
  }

  return {
    text: textBlocks.join("\n"),
    ...(parts.length > 0 ? { parts } : {}),
  };
}
