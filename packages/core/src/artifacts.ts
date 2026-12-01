import { randomBytes } from "node:crypto";
import { z } from "zod";
import type { CapabilityPack } from "./capability.js";
import { type AnyTool, defineTool } from "./tool.js";

export interface ArtifactMeta {
  id: string;
  mimeType: string;
  bytes: number;
  summary: string;
  createdAt: number;
}

export interface ArtifactPutInput {
  data: string | Uint8Array;
  mimeType: string;
  summary?: string;
}

export interface ArtifactReadResult {
  meta: ArtifactMeta;
  text: string;
  totalChars: number;
  offset: number;
  truncated: boolean;
}

export interface ArtifactStore {
  put(input: ArtifactPutInput): Promise<ArtifactMeta>;
  get(id: string): Promise<{ meta: ArtifactMeta; data: Uint8Array } | undefined>;
  readText(id: string, opts?: { offset?: number; limit?: number }): Promise<ArtifactReadResult | undefined>;
  delete?(id: string): Promise<void>;
}

export function newArtifactId(now = new Date()): string {
  const stamp = now
    .toISOString()
    .replace(/[-:T.Z]/g, "")
    .slice(0, 14);
  return `art_${stamp}_${randomBytes(4).toString("hex")}`;
}

export function sliceArtifactText(
  full: string,
  meta: ArtifactMeta,
  opts: { offset?: number; limit?: number } = {},
): ArtifactReadResult {
  const offset = Math.max(0, Math.floor(opts.offset ?? 0));
  const limit = Math.max(1, Math.floor(opts.limit ?? 8_000));
  const text = full.slice(offset, offset + limit);
  const truncated = offset + text.length < full.length;
  return {
    meta: { ...meta },
    text,
    totalChars: full.length,
    offset,
    truncated,
  };
}

/** In-memory artifact store for tests and ephemeral sessions. */
export class MemoryArtifactStore implements ArtifactStore {
  private readonly items = new Map<string, { meta: ArtifactMeta; data: Uint8Array }>();

  async put(input: ArtifactPutInput): Promise<ArtifactMeta> {
    const id = newArtifactId();
    const bytes = typeof input.data === "string" ? Buffer.from(input.data, "utf8") : Uint8Array.from(input.data);
    const meta: ArtifactMeta = {
      id,
      mimeType: input.mimeType,
      bytes: bytes.byteLength,
      summary: input.summary ?? `${input.mimeType} (${bytes.byteLength} bytes)`,
      createdAt: Date.now(),
    };
    this.items.set(id, { meta, data: bytes });
    return { ...meta };
  }

  async get(id: string): Promise<{ meta: ArtifactMeta; data: Uint8Array } | undefined> {
    const found = this.items.get(id);
    if (!found) return undefined;
    return { meta: { ...found.meta }, data: Uint8Array.from(found.data) };
  }

  async readText(id: string, opts?: { offset?: number; limit?: number }): Promise<ArtifactReadResult | undefined> {
    const found = this.items.get(id);
    if (!found) return undefined;
    const full = Buffer.from(found.data).toString("utf8");
    return sliceArtifactText(full, found.meta, opts);
  }

  async delete(id: string): Promise<void> {
    this.items.delete(id);
  }
}

export function createArtifactTools(store: ArtifactStore): AnyTool[] {
  const readArtifactTool = defineTool({
    name: "read_artifact",
    description: "Read a text slice of a stored artifact by ID (use offset and limit to page through large outputs).",
    risk: "read",
    capabilities: ["fs.read"],
    concurrency: "parallel",
    input: z.object({
      id: z.string().min(1).describe("Artifact ID from an artifact reference"),
      offset: z.number().int().min(0).default(0).describe("Character offset to start reading from"),
      limit: z.number().int().min(1).max(30_000).default(8_000).describe("Maximum characters to return"),
    }),
    async run({ id, offset, limit }) {
      const res = await store.readText(id, { offset, limit });
      if (!res) throw new Error(`Artifact not found: ${id}`);
      const end = res.offset + res.text.length;
      const header = `[artifact ${res.meta.id} (${res.meta.mimeType}, ${res.meta.bytes} bytes) chars ${res.offset}-${end} of ${res.totalChars}]`;
      const footer = res.truncated ? `\n…[more available: call read_artifact with offset=${end}]` : "";
      return `${header}\n${res.text}${footer}`;
    },
  });

  return [readArtifactTool];
}

export function createArtifactPack(store: ArtifactStore): CapabilityPack {
  return {
    id: "artifacts",
    description: "Inspect stored oversized tool outputs and artifacts by reference ID.",
    tools: createArtifactTools(store),
    prompt:
      "Large tool outputs may be offloaded to artifacts; use `read_artifact` with `id` and `offset` to inspect them.",
    resources: { artifacts: store },
  };
}
