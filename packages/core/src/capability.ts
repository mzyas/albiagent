import { type AnyTool, toSpec } from "./tool.js";
import type { ToolSpec } from "./types.js";

/** A domain-specific bundle of tools, prompt guidance, resources, and optional cleanup. */
export interface CapabilityPack {
  id: string;
  description?: string;
  tools: readonly AnyTool[];
  prompt?: string;
  resources?: Readonly<Record<string, unknown>>;
  dispose?(): Promise<void> | void;
}

interface ToolEntry {
  tool: AnyTool;
  owner: string | null;
}

/**
 * Atomic registry of standalone tools and mounted capability packs. Rejects duplicate tool names
 * or duplicate pack IDs before mutating state so failed updates never leave partial registrations.
 */
export class ToolRegistry {
  private readonly standalone = new Map<string, AnyTool>();
  private readonly packs = new Map<string, CapabilityPack>();
  private readonly toolIndex = new Map<string, ToolEntry>();

  constructor(tools: readonly AnyTool[] = [], packs: readonly CapabilityPack[] = []) {
    if (tools.length > 0) this.replaceStandalone(tools);
    for (const pack of packs) this.mount(pack);
  }

  addTool(tool: AnyTool): void {
    if (!tool.name) throw new Error("Tool name must not be empty.");
    const existing = this.toolIndex.get(tool.name);
    if (existing) {
      throw new Error(conflictMessage(tool.name, existing.owner));
    }
    this.standalone.set(tool.name, tool);
    this.toolIndex.set(tool.name, { tool, owner: null });
  }

  removeTool(name: string): boolean {
    const existing = this.toolIndex.get(name);
    if (!existing) return false;
    if (existing.owner !== null) {
      throw new Error(`Tool "${name}" belongs to capability pack "${existing.owner}" and cannot be removed alone.`);
    }
    this.standalone.delete(name);
    this.toolIndex.delete(name);
    return true;
  }

  replaceStandalone(tools: readonly AnyTool[]): void {
    const seen = new Set<string>();
    for (const tool of tools) {
      if (!tool.name) throw new Error("Tool name must not be empty.");
      if (seen.has(tool.name)) throw new Error(`Duplicate standalone tool "${tool.name}".`);
      seen.add(tool.name);
      const existing = this.toolIndex.get(tool.name);
      if (existing && existing.owner !== null) {
        throw new Error(`Tool "${tool.name}" conflicts with capability pack "${existing.owner}".`);
      }
    }
    for (const name of this.standalone.keys()) this.toolIndex.delete(name);
    this.standalone.clear();
    for (const tool of tools) {
      this.standalone.set(tool.name, tool);
      this.toolIndex.set(tool.name, { tool, owner: null });
    }
  }

  mount(pack: CapabilityPack): void {
    if (!pack.id) throw new Error("Capability pack id must not be empty.");
    if (this.packs.has(pack.id)) throw new Error(`Capability pack "${pack.id}" is already mounted.`);
    const seen = new Set<string>();
    for (const tool of pack.tools) {
      if (!tool.name) throw new Error(`Capability pack "${pack.id}" contains a tool with an empty name.`);
      if (seen.has(tool.name)) {
        throw new Error(`Capability pack "${pack.id}" defines duplicate tool "${tool.name}".`);
      }
      seen.add(tool.name);
      const existing = this.toolIndex.get(tool.name);
      if (existing) {
        throw new Error(`Tool "${tool.name}" from pack "${pack.id}" conflicts with ${ownerLabel(existing.owner)}.`);
      }
    }
    this.packs.set(pack.id, pack);
    for (const tool of pack.tools) {
      this.toolIndex.set(tool.name, { tool, owner: pack.id });
    }
  }

  async unmount(packId: string): Promise<boolean> {
    const pack = this.packs.get(packId);
    if (!pack) return false;
    this.packs.delete(packId);
    for (const tool of pack.tools) {
      const entry = this.toolIndex.get(tool.name);
      if (entry?.owner === packId) this.toolIndex.delete(tool.name);
    }
    await pack.dispose?.();
    return true;
  }

  get(name: string): AnyTool | undefined {
    return this.toolIndex.get(name)?.tool;
  }

  has(name: string): boolean {
    return this.toolIndex.has(name);
  }

  list(): AnyTool[] {
    return [...this.toolIndex.values()].map((e) => e.tool);
  }

  specs(): ToolSpec[] {
    return this.list().map(toSpec);
  }

  packIds(): string[] {
    return [...this.packs.keys()];
  }

  listPacks(): CapabilityPack[] {
    return [...this.packs.values()];
  }

  prompts(): string[] {
    const out: string[] = [];
    for (const pack of this.packs.values()) {
      const prompt = pack.prompt?.trim();
      if (prompt) out.push(prompt);
    }
    return out;
  }

  resources(base?: Readonly<Record<string, unknown>>): Readonly<Record<string, unknown>> {
    const merged: Record<string, unknown> = base ? { ...base } : {};
    for (const pack of this.packs.values()) {
      if (pack.resources) Object.assign(merged, pack.resources);
    }
    return merged;
  }
}

function ownerLabel(owner: string | null): string {
  return owner === null ? "existing standalone tool" : `tool from capability pack "${owner}"`;
}

function conflictMessage(name: string, owner: string | null): string {
  return `Tool "${name}" conflicts with ${ownerLabel(owner)}.`;
}
