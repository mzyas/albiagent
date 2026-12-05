import OpenAI from "openai";
import { type HistoryTarget, normalizeHistory, replaysNatively } from "../history.js";
import { parseToolArgs, sameOriginFetch, truncatedStreamError } from "../internal.js";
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

export const OPENAI_RESPONSES_API = "openai-responses";
export const OPENAI_RESPONSES_DEFAULT_MODEL = "gpt-5";
export const OPENAI_RESPONSES_DEFAULT_BASE_URL = "https://api.openai.com/v1";
const MAX_TOOL_ID = 64;
const NO_AUTH_PLACEHOLDER_KEY = "albiagent-none";

/** Compatibility toggles for OpenAI Responses API endpoints. */
export interface OpenAIResponsesCompat {
  reasoningEffort?: "none" | "minimal" | "low" | "medium" | "high" | "xhigh";
  reasoningSummary?: "auto" | "concise" | "detailed";
  /** Whether the endpoint persists response state server-side. Default: false (ZDR-friendly). */
  store?: boolean;
  /** Request `reasoning.encrypted_content` in output items for stateless multi-turn replay. Default: false. */
  includeEncryptedReasoning?: boolean;
}

export interface OpenAIResponsesModelOverride {
  maxTokens?: number;
  headers?: ProviderHeaders;
  compat?: OpenAIResponsesCompat;
}

export interface OpenAIResponsesOptions {
  /** Provider ID used for registry identity and native payload matching. Default: "openai-responses". */
  id?: string;
  apiKey?: string;
  /** When `"none"`, suppresses Authorization and never reads OPENAI_API_KEY. */
  auth?: ProviderAuthMode;
  baseURL?: string;
  model?: string;
  /** Extra HTTP headers merged onto every request; `null` suppresses a default header. */
  headers?: ProviderHeaders;
  compat?: OpenAIResponsesCompat;
  modelOverrides?: Record<string, OpenAIResponsesModelOverride>;
  /** Custom fetch implementation (mainly for tests). */
  fetch?: typeof globalThis.fetch;
}

export interface BuildOpenAIResponsesParamsOptions {
  provider?: string;
  compat?: OpenAIResponsesCompat;
  maxTokens?: number;
}

interface RawResponseOutputItem {
  type?: string;
  id?: string;
  call_id?: string;
  name?: string;
  arguments?: string;
  role?: string;
  content?: Array<{ type?: string; text?: string; refusal?: string }>;
  [key: string]: unknown;
}

/** Adapter for the OpenAI Responses wire protocol (`POST /responses`). */
export class OpenAIResponsesProvider implements Provider {
  readonly id: string;
  readonly defaultModel: string;
  private client: OpenAI;
  private compat: OpenAIResponsesCompat;
  private modelOverrides: Record<string, OpenAIResponsesModelOverride>;

  constructor(opts: OpenAIResponsesOptions = {}) {
    this.id = opts.id ?? OPENAI_RESPONSES_API;
    const defaultHeaders: ProviderHeaders | undefined =
      opts.auth === "none" ? { authorization: null, ...opts.headers } : opts.headers;
    this.client = new OpenAI({
      apiKey: opts.auth === "none" ? NO_AUTH_PLACEHOLDER_KEY : opts.apiKey,
      baseURL: opts.baseURL,
      ...(defaultHeaders ? { defaultHeaders } : {}),
      fetch: opts.fetch ?? sameOriginFetch,
    });
    this.defaultModel = opts.model ?? OPENAI_RESPONSES_DEFAULT_MODEL;
    this.compat = opts.compat ? { ...opts.compat } : {};
    this.modelOverrides = opts.modelOverrides ? { ...opts.modelOverrides } : {};
  }

  async runTurn(req: TurnRequest, onEvent: (e: StreamEvent) => void): Promise<TurnResult> {
    const override = this.modelOverrides[req.model];
    const compat: OpenAIResponsesCompat = { ...this.compat, ...override?.compat };
    const params = buildOpenAIResponsesParams(req, {
      provider: this.id,
      compat,
      maxTokens: req.maxTokens ?? override?.maxTokens,
    });
    const stream = await this.client.responses.create(
      params as unknown as OpenAI.Responses.ResponseCreateParamsStreaming,
      {
        signal: req.signal,
        ...(override?.headers ? { headers: override.headers } : {}),
      },
    );

    let streamedText = "";
    const doneItems: RawResponseOutputItem[] = [];
    let finalResponse: OpenAI.Responses.Response | undefined;

    for await (const event of stream) {
      if (event.type === "response.output_text.delta") {
        streamedText += event.delta;
        onEvent({ type: "text_delta", text: event.delta });
      } else if (event.type === "response.reasoning_summary_text.delta") {
        onEvent({ type: "reasoning_delta", text: event.delta });
      } else if (event.type === "response.reasoning_text.delta") {
        onEvent({ type: "reasoning_delta", text: event.delta });
      } else if (event.type === "response.output_item.done") {
        doneItems.push(structuredClone(event.item) as unknown as RawResponseOutputItem);
      } else if (event.type === "response.completed" || event.type === "response.incomplete") {
        finalResponse = event.response;
      } else if (event.type === "response.failed") {
        const msg = event.response.error?.message ?? "OpenAI Responses request failed.";
        throw new Error(msg);
      } else if (event.type === "error") {
        throw new Error(event.message || "OpenAI Responses stream error.");
      }
    }
    if (!finalResponse) {
      throw truncatedStreamError("OpenAI Responses", "response.completed or response.incomplete", req.signal);
    }

    const outputItems: RawResponseOutputItem[] =
      finalResponse.output && finalResponse.output.length > 0
        ? (structuredClone(finalResponse.output) as unknown as RawResponseOutputItem[])
        : doneItems;

    const content: ContentPart[] = [];
    let hasRefusal = false;
    let sawText = false;
    for (const item of outputItems) {
      if (item.type === "message" && Array.isArray(item.content)) {
        for (const part of item.content) {
          if (part.type === "output_text" && typeof part.text === "string" && part.text.length > 0) {
            sawText = true;
            content.push({ type: "text", text: part.text });
          } else if (part.type === "refusal") {
            hasRefusal = true;
            if (typeof part.refusal === "string" && part.refusal.length > 0) {
              sawText = true;
              content.push({ type: "text", text: part.refusal });
            }
          }
        }
      } else if (item.type === "function_call" && typeof item.name === "string") {
        const callId = item.call_id || item.id || `call_${content.length + 1}`;
        content.push({
          type: "tool_call",
          id: callId,
          name: item.name,
          input: parseToolArgs(typeof item.arguments === "string" ? item.arguments : ""),
        });
      }
    }
    if (!sawText && streamedText) content.unshift({ type: "text", text: streamedText });

    const nativeItems = outputItems.filter(
      (item) => item.type === "message" || item.type === "function_call" || item.type === "reasoning",
    );
    const hasToolCall = content.some((p) => p.type === "tool_call");
    const stopReason = mapStopReason(finalResponse, hasToolCall, hasRefusal);
    const usage = finalResponse.usage;

    return {
      message: {
        role: "assistant",
        content,
        ...(nativeItems.length > 0
          ? { native: { provider: this.id, model: req.model, api: OPENAI_RESPONSES_API, payload: nativeItems } }
          : {}),
      },
      stopReason,
      usage: {
        inputTokens: usage?.input_tokens ?? 0,
        outputTokens: usage?.output_tokens ?? 0,
        cacheReadTokens: usage?.input_tokens_details?.cached_tokens ?? undefined,
      },
    };
  }
}

/** Pure request builder for `openai-responses`, exported for unit testing. */
export function buildOpenAIResponsesParams(
  req: Pick<TurnRequest, "model" | "system" | "messages" | "tools" | "maxTokens">,
  opts: BuildOpenAIResponsesParamsOptions = {},
): Record<string, unknown> {
  const compat = opts.compat ?? {};
  const maxTokens = opts.maxTokens ?? req.maxTokens;
  const reasoning =
    compat.reasoningEffort !== undefined || compat.reasoningSummary !== undefined
      ? {
          ...(compat.reasoningEffort !== undefined ? { effort: compat.reasoningEffort } : {}),
          ...(compat.reasoningSummary !== undefined ? { summary: compat.reasoningSummary } : {}),
        }
      : undefined;

  return {
    model: req.model,
    ...(req.system ? { instructions: req.system } : {}),
    input: toOpenAIResponsesInput(req.messages, req.model, { provider: opts.provider }),
    ...(req.tools.length > 0
      ? {
          tools: req.tools.map((t) => ({
            type: "function",
            name: t.name,
            description: t.description,
            parameters: t.inputSchema,
            strict: false,
          })),
        }
      : {}),
    stream: true,
    ...(compat.store !== undefined ? { store: compat.store } : {}),
    ...(maxTokens !== undefined ? { max_output_tokens: maxTokens } : {}),
    ...(reasoning ? { reasoning } : {}),
    ...(compat.includeEncryptedReasoning ? { include: ["reasoning.encrypted_content"] } : {}),
  };
}

/** Converts neutral `Message[]` into OpenAI Responses input items (`input`). */
export function toOpenAIResponsesInput(
  messages: Message[],
  model: string,
  opts: { provider?: string } = {},
): Record<string, unknown>[] {
  const target: HistoryTarget = {
    provider: opts.provider ?? OPENAI_RESPONSES_API,
    model,
    api: OPENAI_RESPONSES_API,
  };
  const history = normalizeHistory(messages, target, { maxIdLength: MAX_TOOL_ID });
  const items: Record<string, unknown>[] = [];

  for (const m of history) {
    if (m.role === "assistant") {
      if (m.native && replaysNatively(m, target) && Array.isArray(m.native.payload) && m.native.payload.length > 0) {
        for (const item of m.native.payload) {
          if (typeof item === "object" && item !== null) {
            items.push(structuredClone(item) as Record<string, unknown>);
          }
        }
        continue;
      }
      const text = m.content.flatMap((p) => (p.type === "text" && p.text ? [p.text] : [])).join("");
      if (text) {
        items.push({
          type: "message",
          role: "assistant",
          content: [{ type: "output_text", text }],
        });
      }
      for (const p of m.content) {
        if (p.type !== "tool_call") continue;
        items.push({
          type: "function_call",
          call_id: p.id,
          name: p.name,
          arguments: JSON.stringify(p.input ?? {}),
        });
      }
      continue;
    }

    const userContent: Record<string, unknown>[] = [];
    for (const p of m.content) {
      if (p.type === "tool_result") {
        const { images, rejectedNotes } = extractToolResultImages(p.parts);
        if (images.length === 0 && rejectedNotes.length === 0) {
          items.push({ type: "function_call_output", call_id: p.callId, output: p.content });
        } else {
          const outParts: Record<string, unknown>[] = [];
          const textBody = [p.content, ...rejectedNotes].filter(Boolean).join("\n");
          if (textBody) outParts.push({ type: "input_text", text: textBody });
          for (const img of images) {
            outParts.push({ type: "input_image", image_url: `data:${img.mimeType};base64,${img.data}` });
          }
          items.push({ type: "function_call_output", call_id: p.callId, output: outParts });
        }
      } else if (p.type === "text") {
        if (p.text) userContent.push({ type: "input_text", text: p.text });
      } else if (p.type === "image") {
        const checked = validateImagePart(p);
        if (checked.ok) {
          userContent.push({
            type: "input_image",
            image_url: `data:${checked.image.mimeType};base64,${checked.image.data}`,
          });
        } else {
          userContent.push({ type: "input_text", text: `[omitted image: ${checked.reason}]` });
        }
      }
    }
    if (userContent.length > 0) {
      items.push({ type: "message", role: "user", content: userContent });
    }
  }
  return items;
}

function mapStopReason(response: OpenAI.Responses.Response, hasToolCall: boolean, hasRefusal: boolean): StopReason {
  if (hasToolCall) return "tool_use";
  if (hasRefusal || response.incomplete_details?.reason === "content_filter") return "refusal";
  if (response.status === "incomplete") {
    return response.incomplete_details?.reason === "max_output_tokens" ? "max_tokens" : "other";
  }
  if (response.status === "completed") return "end_turn";
  return "other";
}
