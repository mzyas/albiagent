import { type HistoryTarget, normalizeHistory, replaysNatively } from "../history.js";
import { isPlainObject, parseSseData, sameOriginFetch, truncatedStreamError } from "../internal.js";
import type {
  ContentPart,
  Message,
  Provider,
  ProviderAuthMode,
  ProviderHeaders,
  StopReason,
  StreamEvent,
  TurnRequest,
  TurnResult,
} from "../types.js";
import { extractToolResultImages, validateImagePart } from "./media.js";

export const GOOGLE_GENERATIVE_AI_API = "google-generative-ai";
export const GOOGLE_DEFAULT_MODEL = "gemini-2.5-pro";
export const GOOGLE_DEFAULT_BASE_URL = "https://generativelanguage.googleapis.com/v1beta";
const MAX_TOOL_ID = 64;

/** Compatibility toggles for Google Generative AI (`streamGenerateContent`) endpoints. */
export interface GoogleCompat {
  /** Which field receives tool JSON Schemas. Default: `"parametersJsonSchema"`. */
  schemaField?: "parametersJsonSchema" | "parameters";
  /** Include thought summaries when the model thinks. Default: true. */
  includeThoughts?: boolean;
  /** Explicit thinking token budget (`0` disables thinking on supported Gemini models). */
  thinkingBudget?: number;
  /** Reasoning effort level for Gemini 3+ models. */
  thinkingLevel?: "minimal" | "low" | "medium" | "high";
}

export interface GoogleModelOverride {
  maxTokens?: number;
  headers?: ProviderHeaders;
  compat?: GoogleCompat;
}

export interface GoogleOptions {
  /** Provider ID used for registry identity and native payload matching. Default: "google". */
  id?: string;
  apiKey?: string;
  /** `"api-key"` sends `x-goog-api-key`; `"bearer"` sends `Authorization: Bearer`; `"none"` omits auth headers. */
  auth?: ProviderAuthMode;
  baseURL?: string;
  model?: string;
  /** Extra HTTP headers merged onto every request; `null` suppresses a default header. */
  headers?: ProviderHeaders;
  compat?: GoogleCompat;
  modelOverrides?: Record<string, GoogleModelOverride>;
  /** Custom fetch implementation (mainly for tests). */
  fetch?: typeof globalThis.fetch;
}

export interface BuildGoogleParamsOptions {
  provider?: string;
  compat?: GoogleCompat;
  maxTokens?: number;
}

export interface GoogleContent {
  role: "user" | "model";
  parts: GoogleWirePart[];
}

export type GoogleWirePart = Record<string, unknown>;

interface GoogleStreamChunk {
  error?: { message?: string; code?: number };
  candidates?: Array<{
    content?: { parts?: GoogleWirePart[]; role?: string };
    finishReason?: string;
  }>;
  promptFeedback?: { blockReason?: string };
  usageMetadata?: {
    promptTokenCount?: number;
    candidatesTokenCount?: number;
    thoughtsTokenCount?: number;
    cachedContentTokenCount?: number;
  };
}

/** Adapter for the Gemini REST streaming wire protocol (`models/<model>:streamGenerateContent?alt=sse`). */
export class GoogleProvider implements Provider {
  readonly id: string;
  readonly defaultModel: string;
  private readonly baseURL: string;
  private readonly apiKey: string | undefined;
  private readonly auth: ProviderAuthMode;
  private readonly headers: ProviderHeaders | undefined;
  private readonly compat: GoogleCompat;
  private readonly modelOverrides: Record<string, GoogleModelOverride>;
  private readonly fetchFn: typeof globalThis.fetch;

  constructor(opts: GoogleOptions = {}) {
    this.id = opts.id ?? "google";
    this.defaultModel = opts.model ?? GOOGLE_DEFAULT_MODEL;
    this.baseURL = opts.baseURL || GOOGLE_DEFAULT_BASE_URL;
    this.apiKey = opts.apiKey;
    this.auth = opts.auth ?? "api-key";
    this.headers = opts.headers;
    this.compat = opts.compat ? { ...opts.compat } : {};
    this.modelOverrides = opts.modelOverrides ? { ...opts.modelOverrides } : {};
    this.fetchFn = opts.fetch ?? sameOriginFetch;
  }

  async runTurn(req: TurnRequest, onEvent: (e: StreamEvent) => void): Promise<TurnResult> {
    const override = this.modelOverrides[req.model];
    const compat: GoogleCompat = { ...this.compat, ...override?.compat };
    const body = buildGoogleParams(req, {
      provider: this.id,
      compat,
      maxTokens: req.maxTokens ?? override?.maxTokens,
    });
    const url = buildGoogleStreamURL(this.baseURL, req.model);
    const headers = buildRequestHeaders(this.auth, this.apiKey, this.headers, override?.headers);

    const response = await this.fetchFn(url, {
      method: "POST",
      headers,
      body: JSON.stringify(body),
      signal: req.signal,
    });
    if (!response.ok) {
      const detail = (await response.text().catch(() => "")).trim().slice(0, 600);
      throw new Error(
        detail ? `Google API error (${response.status}): ${detail}` : `Google API error (${response.status}).`,
      );
    }
    if (!response.body) throw new Error("Google API response did not include a stream body.");

    let text = "";
    let finishReason: string | undefined;
    let sawCandidate = false;
    let promptBlocked = false;
    let inputTokens = 0;
    let outputTokens = 0;
    let cacheReadTokens: number | undefined;
    let callSeq = 0;
    const calls: Extract<ContentPart, { type: "tool_call" }>[] = [];
    const nativeParts: GoogleWirePart[] = [];

    for await (const rawJson of parseSseData(response.body, req.signal)) {
      if (rawJson === "[DONE]") break;
      const chunk = JSON.parse(rawJson) as GoogleStreamChunk;
      if (chunk.error?.message) throw new Error(chunk.error.message);

      if (chunk.usageMetadata) {
        inputTokens = chunk.usageMetadata.promptTokenCount ?? inputTokens;
        const cand = chunk.usageMetadata.candidatesTokenCount ?? 0;
        const thoughts = chunk.usageMetadata.thoughtsTokenCount ?? 0;
        if (cand + thoughts > 0) outputTokens = cand + thoughts;
        if (chunk.usageMetadata.cachedContentTokenCount !== undefined) {
          cacheReadTokens = chunk.usageMetadata.cachedContentTokenCount;
        }
      }

      if (chunk.promptFeedback?.blockReason) promptBlocked = true;

      const candidate = chunk.candidates?.[0];
      if (!candidate) continue;
      sawCandidate = true;
      if (candidate.finishReason) finishReason = candidate.finishReason;

      for (const rawPart of candidate.content?.parts ?? []) {
        const cloned = structuredClone(rawPart);
        appendNativePart(nativeParts, cloned);

        if (typeof rawPart.text === "string" && rawPart.text.length > 0) {
          if (rawPart.thought === true) {
            onEvent({ type: "reasoning_delta", text: rawPart.text });
          } else {
            text += rawPart.text;
            onEvent({ type: "text_delta", text: rawPart.text });
          }
        }
        if (isPlainObject(rawPart.functionCall)) {
          const fc = rawPart.functionCall;
          if (typeof fc.name === "string") {
            const id = typeof fc.id === "string" && fc.id ? fc.id : `gemini_call_${++callSeq}`;
            calls.push({
              type: "tool_call",
              id,
              name: fc.name,
              input: fc.args ?? {},
            });
          }
        }
      }
    }
    // A blocked prompt is answered with the block reason alone: there is no candidate to finish.
    if (!finishReason && !(promptBlocked && !sawCandidate)) {
      throw truncatedStreamError("Google", "a finishReason", req.signal);
    }

    const content: ContentPart[] = [];
    if (text) content.push({ type: "text", text });
    content.push(...calls);

    return {
      message: {
        role: "assistant",
        content,
        ...(nativeParts.length > 0
          ? { native: { provider: this.id, model: req.model, api: GOOGLE_GENERATIVE_AI_API, payload: nativeParts } }
          : {}),
      },
      stopReason: mapFinishReason(finishReason, calls.length > 0),
      usage: {
        inputTokens,
        outputTokens,
        ...(cacheReadTokens !== undefined ? { cacheReadTokens } : {}),
      },
    };
  }
}

/** Builds the SSE streaming endpoint URL while preserving any allowed version query params. */
export function buildGoogleStreamURL(baseURL: string, model: string): string {
  const url = new URL(baseURL);
  const cleanModel = model.startsWith("models/") ? model.slice("models/".length) : model;
  const basePath = url.pathname.replace(/\/+$/, "");
  url.pathname = `${basePath}/models/${encodeURIComponent(cleanModel)}:streamGenerateContent`;
  url.searchParams.set("alt", "sse");
  return url.toString();
}

/** Pure request builder for `google-generative-ai`, exported for unit testing. */
export function buildGoogleParams(
  req: Pick<TurnRequest, "model" | "system" | "messages" | "tools" | "maxTokens">,
  opts: BuildGoogleParamsOptions = {},
): Record<string, unknown> {
  const compat = opts.compat ?? {};
  const maxTokens = opts.maxTokens ?? req.maxTokens;
  const schemaField = compat.schemaField ?? "parametersJsonSchema";

  const thinkingConfig: Record<string, unknown> = {};
  if (compat.includeThoughts !== undefined) thinkingConfig.includeThoughts = compat.includeThoughts;
  if (compat.thinkingBudget !== undefined) thinkingConfig.thinkingBudget = compat.thinkingBudget;
  if (compat.thinkingLevel !== undefined) thinkingConfig.thinkingLevel = compat.thinkingLevel.toUpperCase();

  const generationConfig: Record<string, unknown> = {};
  if (maxTokens !== undefined) generationConfig.maxOutputTokens = maxTokens;
  if (Object.keys(thinkingConfig).length > 0) generationConfig.thinkingConfig = thinkingConfig;

  return {
    contents: toGoogleContents(req.messages, req.model, { provider: opts.provider }),
    ...(req.system ? { systemInstruction: { parts: [{ text: req.system }] } } : {}),
    ...(req.tools.length > 0
      ? {
          tools: [
            {
              functionDeclarations: req.tools.map((t) => ({
                name: t.name,
                description: t.description,
                [schemaField]: t.inputSchema,
              })),
            },
          ],
        }
      : {}),
    ...(Object.keys(generationConfig).length > 0 ? { generationConfig } : {}),
  };
}

/** Converts neutral `Message[]` into Gemini `Content[]`, preserving native thought signatures and alternation. */
export function toGoogleContents(
  messages: Message[],
  model: string,
  opts: { provider?: string } = {},
): GoogleContent[] {
  const target: HistoryTarget = {
    provider: opts.provider ?? "google",
    model,
    api: GOOGLE_GENERATIVE_AI_API,
  };
  const history = normalizeHistory(messages, target, { maxIdLength: MAX_TOOL_ID });
  const callNames = new Map<string, string>();
  const callHasWireId = new Map<string, boolean>();
  const out: GoogleContent[] = [];

  for (const m of history) {
    if (m.role === "assistant") {
      const toolCalls = m.content.filter(
        (p): p is Extract<ContentPart, { type: "tool_call" }> => p.type === "tool_call",
      );
      if (m.native && replaysNatively(m, target) && Array.isArray(m.native.payload) && m.native.payload.length > 0) {
        const nativeParts = structuredClone(m.native.payload) as GoogleWirePart[];
        const nativeCalls = nativeParts.filter((part) => isPlainObject(part.functionCall));
        for (let i = 0; i < toolCalls.length; i++) {
          const call = toolCalls[i];
          if (!call) continue;
          const nativeFc = nativeCalls[i]?.functionCall as Record<string, unknown> | undefined;
          callNames.set(call.id, call.name);
          callHasWireId.set(call.id, typeof nativeFc?.id === "string" && nativeFc.id.length > 0);
        }
        out.push({ role: "model", parts: nativeParts });
        continue;
      }

      const parts: GoogleWirePart[] = [];
      for (const p of m.content) {
        if (p.type === "text") {
          if (p.text) parts.push({ text: p.text });
        } else if (p.type === "tool_call") {
          callNames.set(p.id, p.name);
          callHasWireId.set(p.id, true);
          parts.push({
            functionCall: {
              id: p.id,
              name: p.name,
              args: isPlainObject(p.input) ? p.input : { value: p.input ?? {} },
            },
          });
        }
      }
      if (parts.length > 0) out.push({ role: "model", parts });
      continue;
    }

    const parts: GoogleWirePart[] = [];
    for (const p of m.content) {
      if (p.type === "tool_result") {
        const { images, rejectedNotes } = extractToolResultImages(p.parts);
        const textBody = [p.content, ...rejectedNotes].filter(Boolean).join("\n");
        const fnName = callNames.get(p.callId) ?? "tool";
        const useId = callHasWireId.get(p.callId) === true;
        parts.push({
          functionResponse: {
            ...(useId ? { id: p.callId } : {}),
            name: fnName,
            response: p.isError ? { error: textBody } : { output: textBody },
          },
        });
        for (const img of images) {
          parts.push({ inlineData: { mimeType: img.mimeType, data: img.data } });
        }
      } else if (p.type === "text") {
        if (p.text) parts.push({ text: p.text });
      } else if (p.type === "image") {
        const checked = validateImagePart(p);
        if (checked.ok) {
          parts.push({ inlineData: { mimeType: checked.image.mimeType, data: checked.image.data } });
        } else {
          parts.push({ text: `[omitted image: ${checked.reason}]` });
        }
      }
    }
    if (parts.length === 0) continue;
    const prev = out[out.length - 1];
    if (prev && prev.role === "user") {
      prev.parts.push(...parts);
    } else {
      out.push({ role: "user", parts });
    }
  }

  return out;
}

function buildRequestHeaders(
  auth: ProviderAuthMode,
  apiKey: string | undefined,
  providerHeaders?: ProviderHeaders,
  modelHeaders?: ProviderHeaders,
): Headers {
  const headers = new Headers({
    "content-type": "application/json",
    accept: "text/event-stream",
  });
  if (auth === "bearer" && apiKey) {
    headers.set("authorization", `Bearer ${apiKey}`);
  } else if (auth === "api-key" && apiKey) {
    headers.set("x-goog-api-key", apiKey);
  }
  for (const source of [providerHeaders, modelHeaders]) {
    if (!source) continue;
    for (const [name, value] of Object.entries(source)) {
      if (value === null) headers.delete(name);
      else headers.set(name, value);
    }
  }
  return headers;
}

function isSimpleTextPart(part: GoogleWirePart): boolean {
  const keys = Object.keys(part);
  if (typeof part.text !== "string") return false;
  return keys.every((k) => k === "text" || (k === "thought" && typeof part.thought === "boolean"));
}

function appendNativePart(out: GoogleWirePart[], next: GoogleWirePart): void {
  const prev = out[out.length - 1];
  if (prev && isSimpleTextPart(prev) && isSimpleTextPart(next) && Boolean(prev.thought) === Boolean(next.thought)) {
    prev.text = `${String(prev.text)}${String(next.text)}`;
    return;
  }
  out.push(next);
}

function mapFinishReason(reason: string | undefined, hasToolCall: boolean): StopReason {
  if (hasToolCall) return "tool_use";
  switch (reason) {
    case "STOP":
      return "end_turn";
    case "MAX_TOKENS":
      return "max_tokens";
    case "SAFETY":
    case "RECITATION":
    case "BLOCKLIST":
    case "PROHIBITED_CONTENT":
    case "SPII":
      return "refusal";
    default:
      return "other";
  }
}
