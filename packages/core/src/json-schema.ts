import { z } from "zod";
import { isPlainObject } from "./internal.js";

const MAX_DEFAULT_DEPTH = 16;

/**
 * Produces a clean JSON Schema object suitable for LLM tool specs from untrusted remote tool
 * metadata (always normalized to an object schema without `$schema`).
 */
export function sanitizeToolJsonSchema(raw: unknown): Record<string, unknown> {
  if (!isPlainObject(raw)) {
    return { type: "object", properties: {} };
  }
  const cloned = structuredClone(raw);
  delete cloned.$schema;
  if (cloned.type === undefined) cloned.type = "object";
  if (cloned.type === "object" && !isPlainObject(cloned.properties)) cloned.properties = {};
  return cloned;
}

/**
 * Compiles an external JSON Schema (such as an MCP tool's `inputSchema`) into a depth-bounded
 * Zod validator. Intentionally ignores remote `pattern` regexes to uphold the kernel's ReDoS
 * resistance invariant.
 */
export function jsonSchemaToZod(raw: unknown, maxDepth = MAX_DEFAULT_DEPTH): z.ZodType {
  if (maxDepth <= 0 || !isPlainObject(raw)) return z.unknown();

  if (Array.isArray(raw.anyOf) && raw.anyOf.length > 0) {
    return buildUnion(raw.anyOf.map((branch) => jsonSchemaToZod(branch, maxDepth - 1)));
  }
  if (Array.isArray(raw.oneOf) && raw.oneOf.length > 0) {
    return buildUnion(raw.oneOf.map((branch) => jsonSchemaToZod(branch, maxDepth - 1)));
  }
  if ("const" in raw && isLiteralValue(raw.const)) {
    return z.literal(raw.const);
  }
  if (Array.isArray(raw.enum) && raw.enum.length > 0) {
    const stringEnums = raw.enum.filter((v): v is string => typeof v === "string");
    if (stringEnums.length === raw.enum.length && stringEnums.length > 0) {
      return z.enum(stringEnums as [string, ...string[]]);
    }
    const literals = raw.enum.filter(isLiteralValue).map((v) => z.literal(v));
    if (literals.length > 0) return buildUnion(literals);
  }

  if (Array.isArray(raw.type)) {
    const types = raw.type.filter((t): t is string => typeof t === "string");
    if (types.length > 0) {
      return buildUnion(types.map((t) => jsonSchemaToZod({ ...raw, type: t }, maxDepth - 1)));
    }
  }

  const schemaType =
    typeof raw.type === "string"
      ? raw.type
      : isPlainObject(raw.properties)
        ? "object"
        : raw.items !== undefined
          ? "array"
          : undefined;

  switch (schemaType) {
    case "string": {
      let schema = z.string();
      if (typeof raw.minLength === "number" && Number.isFinite(raw.minLength) && raw.minLength >= 0) {
        schema = schema.min(raw.minLength);
      }
      if (typeof raw.maxLength === "number" && Number.isFinite(raw.maxLength) && raw.maxLength >= 0) {
        schema = schema.max(raw.maxLength);
      }
      return schema;
    }
    case "integer":
    case "number": {
      let schema = z.number();
      if (schemaType === "integer") schema = schema.int();
      if (typeof raw.minimum === "number" && Number.isFinite(raw.minimum)) {
        schema = schema.min(raw.minimum);
      }
      if (typeof raw.maximum === "number" && Number.isFinite(raw.maximum)) {
        schema = schema.max(raw.maximum);
      }
      if (typeof raw.exclusiveMinimum === "number" && Number.isFinite(raw.exclusiveMinimum)) {
        schema = schema.gt(raw.exclusiveMinimum);
      }
      if (typeof raw.exclusiveMaximum === "number" && Number.isFinite(raw.exclusiveMaximum)) {
        schema = schema.lt(raw.exclusiveMaximum);
      }
      return schema;
    }
    case "boolean":
      return z.boolean();
    case "null":
      return z.null();
    case "array": {
      const itemSchema = raw.items !== undefined ? jsonSchemaToZod(raw.items, maxDepth - 1) : z.unknown();
      let schema = z.array(itemSchema);
      if (typeof raw.minItems === "number" && Number.isFinite(raw.minItems) && raw.minItems >= 0) {
        schema = schema.min(raw.minItems);
      }
      if (typeof raw.maxItems === "number" && Number.isFinite(raw.maxItems) && raw.maxItems >= 0) {
        schema = schema.max(raw.maxItems);
      }
      return schema;
    }
    case "object":
      return compileObjectSchema(raw, maxDepth);
    default:
      return z.unknown();
  }
}

/** Compiles an MCP tool `inputSchema` guaranteeing an object-level Zod validator. */
export function compileToolInputSchema(raw: unknown): z.ZodType {
  if (!isPlainObject(raw)) return z.looseObject({});
  const schema = jsonSchemaToZod({ ...raw, type: raw.type ?? "object" });
  return schema;
}

function compileObjectSchema(raw: Record<string, unknown>, maxDepth: number): z.ZodType {
  const props = isPlainObject(raw.properties) ? raw.properties : {};
  const required = new Set<string>(
    Array.isArray(raw.required) ? raw.required.filter((r): r is string => typeof r === "string") : [],
  );
  const shape: Record<string, z.ZodType> = {};
  for (const [key, propSchema] of Object.entries(props)) {
    const compiled = jsonSchemaToZod(propSchema, maxDepth - 1);
    shape[key] = required.has(key) ? compiled : compiled.optional();
  }
  const obj = raw.additionalProperties === false ? z.strictObject(shape) : z.looseObject(shape);
  const missingRequired = [...required].filter((k) => !(k in props));
  if (missingRequired.length === 0) return obj;
  return obj.refine(
    (val) => missingRequired.every((k) => val[k] !== undefined),
    `Missing required field(s): ${missingRequired.join(", ")}`,
  );
}

function buildUnion(branches: z.ZodType[]): z.ZodType {
  if (branches.length === 0) return z.unknown();
  if (branches.length === 1) return branches[0] as z.ZodType;
  return z.union(branches as [z.ZodType, z.ZodType, ...z.ZodType[]]);
}

function isLiteralValue(v: unknown): v is string | number | boolean | null {
  return typeof v === "string" || typeof v === "number" || typeof v === "boolean" || v === null;
}
