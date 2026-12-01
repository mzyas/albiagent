const REDACT_MASK = "••••";
const MIN_REDACT_LEN = 8;

/** Scoped secret view bound to a single capability/service namespace. */
export interface ScopedSecretResolver {
  readonly scope: string;
  get(name: string): Promise<string | undefined>;
  require(name: string): Promise<string>;
  keys(): Promise<string[]>;
}

/**
 * Host-provided secret store interface passed to `Session`. Tools never access `SecretResolver`
 * directly; the kernel binds each tool with `secretScope` to `forScope(tool.secretScope)`.
 */
export interface SecretResolver {
  forScope(scope: string): ScopedSecretResolver;
  get(scope: string, name: string): Promise<string | undefined>;
  keys(scope: string): Promise<string[]>;
}

/** Replaces any resolved secret value (length >= 8) occurring in `text` with a fixed mask. */
export function redactSecrets(text: string, secrets: Iterable<string>): string {
  if (!text) return text;
  const targets = [...new Set([...secrets].filter((s) => s.length >= MIN_REDACT_LEN))].sort(
    (a, b) => b.length - a.length,
  );
  let out = text;
  for (const secret of targets) {
    if (out.includes(secret)) out = out.split(secret).join(REDACT_MASK);
  }
  return out;
}

/** Wraps a scoped resolver so every read non-empty secret value is recorded for kernel redaction. */
export function trackScopedSecrets(inner: ScopedSecretResolver, accessed: Set<string>): ScopedSecretResolver {
  return {
    scope: inner.scope,
    async get(name: string): Promise<string | undefined> {
      const value = await inner.get(name);
      if (value) accessed.add(value);
      return value;
    },
    async require(name: string): Promise<string> {
      const value = await inner.require(name);
      if (value) accessed.add(value);
      return value;
    },
    keys: () => inner.keys(),
  };
}

/** Defensive-copied in-memory `SecretResolver` for tests and embedded hosts. */
export function createMemorySecretResolver(entries: Record<string, Record<string, string>>): SecretResolver {
  const store = new Map<string, Map<string, string>>();
  for (const [scope, secrets] of Object.entries(entries)) {
    const bag = new Map<string, string>();
    for (const [name, value] of Object.entries(secrets)) {
      if (typeof value === "string" && value.length > 0) bag.set(name, value);
    }
    if (bag.size > 0) store.set(scope, bag);
  }

  const get = async (scope: string, name: string): Promise<string | undefined> => store.get(scope)?.get(name);
  const keys = async (scope: string): Promise<string[]> => [...(store.get(scope)?.keys() ?? [])].sort();
  const forScope = (scope: string): ScopedSecretResolver =>
    Object.freeze({
      scope,
      get: (name: string) => get(scope, name),
      require: async (name: string) => {
        const value = await get(scope, name);
        if (value === undefined) throw new Error(`Missing secret "${name}" in scope "${scope}".`);
        return value;
      },
      keys: () => keys(scope),
    });

  return { forScope, get, keys };
}
