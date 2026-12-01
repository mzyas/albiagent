import type { Risk } from "./tool.js";

/** Coarse capability tags used by the kernel policy engine to gate tool execution. */
export type KnownCapability =
  | "fs.read"
  | "fs.write"
  | "exec"
  | "net.read"
  | "net.write"
  | "secret.use"
  | "external.write"
  | "agent.spawn"
  | "mcp.call";

export type ToolCapability = KnownCapability | (string & {});

export interface PolicyRequest {
  tool: string;
  input: unknown;
  risk: Risk;
  capabilities: readonly ToolCapability[];
  cwd?: string;
}

export type PolicyDecision =
  | { action: "allow" }
  | { action: "deny"; reason?: string }
  | { action: "ask"; reason?: string; scopeKey?: string };

export interface ApprovalPolicy {
  evaluate(req: PolicyRequest): PolicyDecision | Promise<PolicyDecision>;
}

export type ApprovalResponse = boolean | { allow: boolean; remember?: "once" | "session"; reason?: string };

const RISK_CAPABILITIES: Record<Risk, readonly KnownCapability[]> = {
  read: ["fs.read"],
  write: ["fs.write"],
  exec: ["exec"],
};

/** Maps a tool's legacy risk tier to default capabilities when none are declared explicitly. */
export function defaultCapabilitiesForRisk(risk: Risk): readonly KnownCapability[] {
  return RISK_CAPABILITIES[risk];
}

/** Policy backed by the traditional risk allowlist (`read` auto-approved by default). */
export function createRiskPolicy(autoApprove: readonly Risk[] = ["read"]): ApprovalPolicy {
  const allowed = new Set<Risk>(autoApprove);
  return {
    evaluate(req: PolicyRequest): PolicyDecision {
      if (allowed.has(req.risk)) return { action: "allow" };
      return { action: "ask", scopeKey: `tool:${req.tool}` };
    },
  };
}

export interface CapabilityPolicyOptions {
  allow?: readonly ToolCapability[];
  deny?: readonly ToolCapability[];
  scopeKey?: (req: PolicyRequest) => string;
}

/**
 * Capability-based policy: explicit denials win, non-empty capabilities fully covered by `allow`
 * pass without prompting, and everything else fails closed to `"ask"`.
 */
export function createCapabilityPolicy(opts: CapabilityPolicyOptions = {}): ApprovalPolicy {
  const allow = new Set<string>(opts.allow ?? []);
  const deny = new Set<string>(opts.deny ?? []);
  const scopeKey = opts.scopeKey ?? ((req: PolicyRequest) => `tool:${req.tool}`);
  return {
    evaluate(req: PolicyRequest): PolicyDecision {
      const denied = req.capabilities.filter((c) => deny.has(c));
      if (denied.length > 0) {
        return { action: "deny", reason: `Capability denied by policy: ${denied.join(", ")}` };
      }
      if (req.capabilities.length > 0 && req.capabilities.every((c) => allow.has(c))) {
        return { action: "allow" };
      }
      return { action: "ask", scopeKey: scopeKey(req) };
    },
  };
}

/**
 * Composes multiple policies in strict fail-closed order: empty list asks, any `"deny"` wins
 * immediately, otherwise the first `"ask"` wins, and `"allow"` requires unanimous agreement.
 */
export function composePolicies(...policies: ApprovalPolicy[]): ApprovalPolicy {
  return {
    async evaluate(req: PolicyRequest): Promise<PolicyDecision> {
      if (policies.length === 0) {
        return { action: "ask", scopeKey: `tool:${req.tool}` };
      }
      let firstAsk: Extract<PolicyDecision, { action: "ask" }> | undefined;
      for (const policy of policies) {
        const decision = await policy.evaluate(req);
        if (decision.action === "deny") return decision;
        if (decision.action === "ask" && !firstAsk) firstAsk = decision;
      }
      return firstAsk ?? { action: "allow" };
    },
  };
}
