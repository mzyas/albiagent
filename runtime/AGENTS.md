# Albiagent Go Runtime (`runtime/`)

> 并行中的 Go Agent Runtime 实现（路线 C），与现有 TypeScript 包共享同一套磁盘格式、加密保险库约定与 HTTP/SSE 协议。目前处于 **Phase 0–5**（契约夹具、`vault`、`store`、`provider`、`core`、`tools`/`Skills`/`MCP`/子代理、`server`、自研轻量化主屏幕 `tui` 及 `keys` / `sessions` / `--prompt` / `--web` / `--tui` CLI），TypeScript 工作区仍为主用。

## 模块划分

| 路径                            | 职责                                                                                                    | 状态                                                       |
| ------------------------------- | ------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| `cmd/albiagent`                 | CLI 入口（`keys`、`sessions`、`--prompt`、`--web`/`--port`、`--tui` 与默认 TTY 交互）                   | Phase 5 (`keys`, `sessions`, `--prompt`, `--web`, `--tui`) |
| `internal/types`                | 与 `@albiagent/core` 对齐的中立消息模型、Provider/Session 契约、树重建、Artifact 与 SecretResolver 接口 | Phase 2                                                    |
| `internal/fsutil`               | 配置/会话/Artifact 默认目录解析、私有目录与原子写入、内存清零辅助                                       | Phase 1                                                    |
| `internal/vault`                | AES-256-GCM / HKDF / scrypt 加密库、`providers.json` 容错热重载、原生 OS 凭据库、SecretManager          | Phase 1                                                    |
| `internal/store`                | `<id>.jsonl`（v1/v2 树状只追加）录制/恢复、`FileArtifactStore`                                          | Phase 1                                                    |
| `internal/provider`             | 4 套纯 `net/http` + SSE 线协议适配器、`ScriptedProvider` 与 `normalizeHistory`                          | Phase 2                                                    |
| `internal/core`                 | `Session` 双层循环、Schema 校验、策略/Hooks/脱敏、上下文/压缩、渐进披露 Skills 与 `TaskManager`/子代理  | Phase 3                                                    |
| `internal/tools`                | 编码工具、多核线性时间 RE2 `grep`、流式 `run_command`（Job Object/PGID）及 stdio/HTTP MCP 客户端        | Phase 3                                                    |
| `internal/server`               | `127.0.0.1` + Host/Token 安全层、`SessionManager`、只读 git `Workspace`、`//go:embed` 单文件面板        | Phase 4                                                    |
| `internal/tui`                  | 自研轻量化主屏幕流式 + ANSI 行级差分渲染 TUI（`TerminalIO` 抽象）                                       | Phase 5                                                    |
| `scripts/` & `testdata/golden/` | 跨语言黄金夹具生成与 Go → TS 双向互通校验脚本                                                           | Phase 0                                                    |

## 跨语言兼容不变量

1. **Vault 字节级兼容**：保持 `VAULT_VERSION = 1`、`SCRYPT_PARAMS = (32768, 8, 1)`、`HKDF_INFO = "albiagent-vault-v1"`、`DPAPI_ENTROPY = "albiagent-vault-v1"`、`SERVICE = "com.albiagent.vault"` 与 AAD 固定字段顺序；Windows 下使用原生 `crypt32.dll` DPAPI，不再 spawn PowerShell。
2. **非敏感配置分离**：`providers.json` 不允许出现 `apiKey` / `authToken`，保留文件插入顺序，`ProviderHeaders` 保留显式 `null` 抑制语义。
3. **会话与 Artifact 兼容**：`<id>.jsonl` v1/v2 只追加格式、Windows 保留设备名过滤、崩溃残行自动补换行；`native.payload` 以 `json.RawMessage` 惰性透传。
4. **JSON 编码不转义 HTML**：序列化 JSONL、`providers.json` 与 `vault.enc.json` 时关闭 HTML 转义（`SetEscapeHTML(false)`），与 Node `JSON.stringify` 保持一致。
5. **不读环境变量取 LLM 凭据**：与 TS 内核一致，LLM 凭据只来自 vault。

## 命令

```bash
# 先在仓库根目录确保 TS dist 已构建
pnpm build

# 重新生成跨语言黄金夹具
node runtime/scripts/generate-golden.mjs

# 在 runtime/ 下执行静态检查与测试（CGO/gcc 可用时可加 -race）
cd runtime
mise exec go@latest -- go vet ./...
mise exec go@latest -- go test -v ./...
mise exec go@latest -- go test -race -v ./...  # 需要 CGO_ENABLED=1 与 gcc
mise exec go@latest -- go build -o bin/albiagent ./cmd/albiagent
```
