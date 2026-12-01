import type { ToolResultPart } from "../types.js";

/** Raster image MIME types safe to forward natively to model endpoints (excludes SVG). */
export const ALLOWED_IMAGE_MIME_TYPES = ["image/png", "image/jpeg", "image/webp", "image/gif"] as const;
export type AllowedImageMimeType = (typeof ALLOWED_IMAGE_MIME_TYPES)[number];

/** Maximum decoded image payload size (10 MiB). */
export const MAX_IMAGE_BYTES = 10 * 1024 * 1024;

export interface ValidatedImage {
  mimeType: AllowedImageMimeType;
  data: string;
}

const ALLOWED_SET = new Set<string>(ALLOWED_IMAGE_MIME_TYPES);
const BASE64_PATTERN = /^[A-Za-z0-9+/]+={0,2}$/;

/**
 * Validates that an image part uses an allowed raster MIME type, carries raw base64 (not a remote
 * URL or data URI), and stays within `MAX_IMAGE_BYTES`.
 */
export function validateImagePart(part: {
  mimeType: string;
  data: string;
}): { ok: true; image: ValidatedImage } | { ok: false; reason: string } {
  const mimeType = part.mimeType.trim().toLowerCase();
  if (!ALLOWED_SET.has(mimeType)) {
    return { ok: false, reason: `unsupported MIME type "${part.mimeType}"` };
  }
  const raw = part.data.trim();
  if (/^(https?:|data:)/i.test(raw)) {
    return { ok: false, reason: "remote URLs and data URIs are not allowed; provide raw base64" };
  }
  const cleaned = raw.replace(/\s+/g, "");
  if (!cleaned || cleaned.length % 4 !== 0 || !BASE64_PATTERN.test(cleaned)) {
    return { ok: false, reason: "invalid base64 payload" };
  }
  const padding = cleaned.endsWith("==") ? 2 : cleaned.endsWith("=") ? 1 : 0;
  const decodedBytes = (cleaned.length * 3) / 4 - padding;
  if (decodedBytes <= 0) {
    return { ok: false, reason: "empty image payload" };
  }
  if (decodedBytes > MAX_IMAGE_BYTES) {
    return { ok: false, reason: `image exceeds ${MAX_IMAGE_BYTES} bytes` };
  }
  return { ok: true, image: { mimeType: mimeType as AllowedImageMimeType, data: cleaned } };
}

/** Validates `{ type: "image" }` entries inside `tool_result.parts`. */
export function extractToolResultImages(parts?: readonly ToolResultPart[]): {
  images: ValidatedImage[];
  rejectedNotes: string[];
} {
  const images: ValidatedImage[] = [];
  const rejectedNotes: string[] = [];
  for (const part of parts ?? []) {
    if (part.type !== "image") continue;
    const check = validateImagePart(part);
    if (check.ok) images.push(check.image);
    else rejectedNotes.push(`[omitted image: ${check.reason}]`);
  }
  return { images, rejectedNotes };
}
