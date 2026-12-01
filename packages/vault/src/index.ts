export { type KdfParams, type Protection, SCRYPT_PARAMS, VAULT_VERSION, type VaultEnvelope } from "./crypto.js";
export { VaultError, type VaultErrorCode } from "./errors.js";
export { defaultVaultDir } from "./fs.js";
export {
  type ProviderConfigUpsert,
  type ProviderSecretView,
  type ProviderUpdate,
  SecretManager,
  type SecretManagerOptions,
  type SecretsStatus,
  type ServiceSecretUpdate,
} from "./manager.js";
export {
  DpapiProtector,
  defaultProtector,
  type KeyProtector,
  MacKeychainProtector,
  MemoryKeyProtector,
  SecretServiceProtector,
} from "./protector.js";
export {
  CUSTOM_ANTHROPIC_COMPAT,
  DEFAULT_ANTHROPIC_COMPAT,
  DEFAULT_GOOGLE_COMPAT,
  DEFAULT_OPENAI_COMPAT,
  DEFAULT_OPENAI_RESPONSES_COMPAT,
  defaultProviderDefinitions,
  PROVIDERS_FILE,
  type ProviderCompat,
  type ProviderConfigEntry,
  ProviderConfigStore,
  type ProviderConfigStoreOptions,
  type ProviderConfigWatcher,
  type ProviderModelConfig,
  type ProvidersFile,
  parseProvidersFile,
  type ResolvedProviderDefinition,
  validateProviderEntry,
} from "./providers.js";
export {
  createVaultRegistry,
  hasProviderKey,
  maskApiKey,
  type ProviderFactory,
  type ProviderProblem,
  providerProblem,
  type ResolvedProviderConfig,
  redactError,
  registerVaultProviders,
  UnconfiguredProvider,
} from "./registry.js";
export { VaultSecretResolver, type VaultSecretResolverOptions } from "./resolver.js";
export {
  BUILTIN_PROVIDER_IDS,
  type BuiltinProviderId,
  isBuiltinProviderId,
  isProviderId,
  isValidProviderId,
  isValidServiceScope,
  isValidServiceSecretName,
  MIN_PASSPHRASE,
  PROVIDER_IDS,
  type ProviderId,
  type ProviderPatch,
  type ProviderSecret,
  type ServiceSecrets,
  VAULT_FILE,
  type VaultSecrets,
  type VaultState,
  VaultStore,
  type VaultStoreOptions,
} from "./store.js";
