import { readFile, unlink } from "node:fs/promises";
import path from "node:path";
import {
  type ArtifactMeta,
  type ArtifactPutInput,
  type ArtifactReadResult,
  type ArtifactStore,
  newArtifactId,
  sliceArtifactText,
} from "@albiagent/core";
import { ensurePrivateDir, isMissing, writeFileAtomic } from "./files.js";
import { assertValidId, isObject } from "./format.js";

function parseArtifactMeta(raw: string, expectedId: string): ArtifactMeta | undefined {
  try {
    const v: unknown = JSON.parse(raw);
    if (
      isObject(v) &&
      v.id === expectedId &&
      typeof v.mimeType === "string" &&
      typeof v.bytes === "number" &&
      typeof v.summary === "string" &&
      typeof v.createdAt === "number"
    ) {
      return {
        id: v.id,
        mimeType: v.mimeType,
        bytes: v.bytes,
        summary: v.summary,
        createdAt: v.createdAt,
      };
    }
  } catch {
    // Damaged metadata file.
  }
  return undefined;
}

/**
 * Disk-backed artifact store under the user config dir (`artifacts/`).
 * Lazily creates its directory on first `put()`, writes `<id>.blob` + `<id>.meta.json` atomically
 * with private permissions, and enforces `assertValidId` on every entry point.
 */
export class FileArtifactStore implements ArtifactStore {
  constructor(readonly dir: string) {}

  private file(id: string, ext: "blob" | "meta.json"): string {
    assertValidId(id);
    return path.join(this.dir, `${id}.${ext}`);
  }

  async put(input: ArtifactPutInput): Promise<ArtifactMeta> {
    const id = newArtifactId();
    assertValidId(id);
    const bytes = typeof input.data === "string" ? Buffer.from(input.data, "utf8") : Uint8Array.from(input.data);
    const meta: ArtifactMeta = {
      id,
      mimeType: input.mimeType,
      bytes: bytes.byteLength,
      summary: input.summary ?? `${input.mimeType} (${bytes.byteLength} bytes)`,
      createdAt: Date.now(),
    };
    await ensurePrivateDir(this.dir);
    await writeFileAtomic(this.file(id, "blob"), bytes);
    await writeFileAtomic(this.file(id, "meta.json"), `${JSON.stringify(meta)}\n`);
    return { ...meta };
  }

  async get(id: string): Promise<{ meta: ArtifactMeta; data: Uint8Array } | undefined> {
    assertValidId(id);
    try {
      const [metaRaw, data] = await Promise.all([
        readFile(this.file(id, "meta.json"), "utf8"),
        readFile(this.file(id, "blob")),
      ]);
      const meta = parseArtifactMeta(metaRaw, id);
      if (!meta) return undefined;
      return { meta, data: Uint8Array.from(data) };
    } catch (err) {
      if (isMissing(err)) return undefined;
      throw err;
    }
  }

  async readText(id: string, opts?: { offset?: number; limit?: number }): Promise<ArtifactReadResult | undefined> {
    assertValidId(id);
    const found = await this.get(id);
    if (!found) return undefined;
    const full = Buffer.from(found.data).toString("utf8");
    return sliceArtifactText(full, found.meta, opts);
  }

  async delete(id: string): Promise<void> {
    assertValidId(id);
    await Promise.all([
      unlink(this.file(id, "blob")).catch((err) => {
        if (!isMissing(err)) throw err;
      }),
      unlink(this.file(id, "meta.json")).catch((err) => {
        if (!isMissing(err)) throw err;
      }),
    ]);
  }
}
