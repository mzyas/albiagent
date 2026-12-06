# Albiagent Go Runtime (`runtime/`)

> 并行中的 Go Agent Runtime 实现（路线 C），与现有 TypeScript 包共享同一套磁盘格式、加密保险库约定与 HTTP/SSE 协议。目前处于 **Phase 0–5**（契约夹具、`vault`、`store`、`provider`、`core`、`tools`/`Skills`/`MCP`/子代理、`server`、自研轻量化主屏幕 `tui` 及 `keys` / `sessions` / `--prompt` / `--web` / `--tui` CLI），TypeScript 工作区仍为主用。

## 模块划分

| 路径                            | 职责                                                                                                                    | 状态                                                       |
| ------------------------------- | ----------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| `cmd/albiagent`                 | CLI 入口（`keys`、`sessions`、`--prompt`、`--web`/`--port`、`--tui` 与默认 TTY 交互）                                   | Phase 5 (`keys`, `sessions`, `--prompt`, `--web`, `--tui`) |
| `internal/types`                | 与 `@albiagent/core` 对齐的中立消息模型、Provider/Session 契约、树重建、Artifact 与 SecretResolver 接口                 | Phase 2                                                    |
| `internal/fsutil`               | 配置/会话/Artifact 默认目录解析、私有目录与原子写入、内存清零辅助                                                       | Phase 1                                                    |
| `internal/vault`                | AES-256-GCM / HKDF / scrypt 加密库、`providers.json` 容错热重载、原生 OS 凭据库、SecretManager                          | Phase 1                                                    |
| `internal/store`                | `<id>.jsonl`（v1/v2 树状只追加）录制/恢复、`FileArtifactStore`                                                          | Phase 1                                                    |
| `internal/provider`             | 4 套纯 `net/http` + SSE 线协议适配器、`ScriptedProvider` 与 `normalizeHistory`                                          | Phase 2                                                    |
| `internal/core`                 | `Session` 双层循环、Schema 校验、策略/Hooks/脱敏、上下文/压缩、渐进披露 Skills 与 `TaskManager`/子代理                  | Phase 3                                                    |
| `internal/tools`                | 编码工具、多核线性时间 RE2 `grep`、流式 `run_command`（Job Object/PGID）及 stdio/HTTP MCP 客户端                        | Phase 3                                                    |
| `internal/server`               | `127.0.0.1` + Host/Token 安全层、`SessionManager`、只读 git `Workspace`、`//go:embed` 单文件面板                        | Phase 4                                                    |
| `internal/tui`                  | 自研轻量化主屏幕流式 + ANSI 行级差分渲染 TUI（`TerminalIO` 抽象）                                                       | Phase 5                                                    |
| `desktop/`                      | Wails v2 桌面壳：进程内跑内核，窗口里显示 `packages/panel`；独立 Go 模块，细节见 [desktop/AGENTS.md](desktop/AGENTS.md) | 独立模块（`go test ./...` 不含它）                         |
| `scripts/` & `testdata/golden/` | 跨语言黄金夹具生成与 Go → TS 双向互通校验脚本                                                                           | Phase 0                                                    |
| `scripts/bench/`                | Go 与 TS 两套运行时的性能对比：驱动脚本、模拟 OpenAI 接口、测试数据、`pmeasure` 进程测量工具                            | 工具（不进 CI）                                            |

## 跨语言兼容不变量

1. **Vault 字节级兼容**：保持 `VAULT_VERSION = 1`、`SCRYPT_PARAMS = (32768, 8, 1)`、`HKDF_INFO = "albiagent-vault-v1"`、`DPAPI_ENTROPY = "albiagent-vault-v1"`、`SERVICE = "com.albiagent.vault"` 与 AAD 固定字段顺序；Windows 下使用原生 `crypt32.dll` DPAPI，不再 spawn PowerShell。
2. **非敏感配置分离**：`providers.json` 不允许出现 `apiKey` / `authToken`，保留文件插入顺序，`ProviderHeaders` 保留显式 `null` 抑制语义。
3. **会话与 Artifact 兼容**：`<id>.jsonl` v1/v2 只追加格式、Windows 保留设备名过滤、崩溃残行自动补换行；`native.payload` 以 `json.RawMessage` 惰性透传。
4. **JSON 编码不转义 HTML**：序列化 JSONL、`providers.json` 与 `vault.enc.json` 时关闭 HTML 转义（`SetEscapeHTML(false)`），与 Node `JSON.stringify` 保持一致。
5. **不读环境变量取 LLM 凭据**：与 TS 内核一致，LLM 凭据只来自 vault。

## 运行时不变量（改动时别破坏）

- **工具不能越出工作区**：涉及路径的工具用 `tools.ResolveInside`，它跟着沿途的链接查到最终位置（`tools.ResolveLinks`）。别换成 `filepath.EvalSymlinks`：它不认 Windows 目录联接，目标不存在时直接报错。只按写法判断的 `ResolveInsideByName` 仅限不打开链接目标的场合。
- **文件工具不整个读大文件**：`read_file` / `edit_file` 用 `tools.readFileHead` 限量读，打开前先拒绝非普通文件（打开 FIFO 会一直等）。二进制判据和上限与 `packages/core` 的同名工具一起改。
- **流里的下标不可信**：适配器按服务端给的下标扩切片之前先过 `provider.checkStreamIndex`，负数会 panic（整个进程退出），过大的会撑爆内存。上限和 TS 的 openai-completions 适配器一致。
- **面板不能落在浏览器拒绝的端口上**：端口 0 经 `internal/server` 的 `listenLoopback` 监听，它跳过这些端口；按号指定的端口照用。端口列表和 `packages/core/src/ports.ts` 一起改（测试会比对）。
- **工作区的 Skills 根不经过链接**：`.albiagent`、`.agents` 和它们下面的 `skills` 有一级是链接，整个根就忽略（`core` 的 `isRootDir`）。
- **HTTP 请求不跟随跨源重定向**：适配器和 MCP HTTP 传输默认用 `provider.DefaultHTTPClient`。请求头里有密钥、正文里有对话，而 Go 自带的客户端只在换主机名时去掉 `Authorization` 和 `Cookie`。
- **中止命令要杀掉整棵进程树**：Unix 上 `KillTree` 先给进程组发 SIGTERM，宽限期后组里还有进程就发 SIGKILL。
- **事件流不跳事件**：SSE 客户端跟不上时，`internal/server` 超过 `maxSSEBacklogBytes` 就断开连接，让它重连后从新快照开始；绝不能丢掉中间事件后继续发。
- **断流不算完成**：适配器没见到协议的结束标记就返回错误（请求已中止则返回中止错误），干净的 EOF 不代表回答完整。各协议认哪个标记见 `internal/provider` 里 `truncatedStreamError` 的各处调用，改规则时和 `packages/core` 的适配器一起改。Chat Completions 只发 `[DONE]` 不算完成（TS 用的 openai SDK 看不到它）；Google 只有 `promptFeedback.blockReason`、没有 candidate 的拦截响应除外。
- **改流式状态和挑监听者在同一把锁里**：快照报告的草稿和工具实时输出用 `emitApplying` 更新，再到锁外投递事件。分两步做，中途连上的客户端会从快照和事件里各收到一次同一段文字。
- **事件按状态变化的顺序送达**：改会话状态（运行状态、队列、审批、provider）和 `publishLocked` 在同一把锁里，解锁后 `deliver`；同一时刻只有一个协程投递，按 `Seq` 逐个调用监听者。别改成解锁后再 `emit`：下一回合的 `running` 会排到上一回合的 `idle` 前面。监听者可以回调会话，但不能自己跑一轮（`Send` / `Retry` / `Compact`）。
- **工具结束后不再发它的进度**：`executeToolCall` 里“工具结束了没有”的判断和发布 `tool_update` 在同一次持有 `updateMu` 期间完成，结束时拿写锁。只在发布前查一下标志，迟到的更新会排到 `tool_result` 后面，内容还可能没经过收尾时的脱敏。
- **检查和占用不能分两次加锁**：`Send` / `Retry` 在同一次持锁里检查并开始回合；中途要解锁的（`SwitchProvider` / `RefreshProvider` 查 registry）回锁后重新检查。`Clear` / `Branch` 通知历史监听者时是解锁的，期间 `s.rewrite` 挡住新回合，`Steer` / `FollowUp` 进来的输入之后再跑。历史监听者因此不能同步调用 `Send` / `Retry` / `Compact` / `Clear` / `Branch`（会死锁）。宿主想知道是不是被回合挡住，直接调用后看 `errors.Is(err, core.ErrTurnRunning)`，别先查 `Status()`。
- **队列判空与释放会话在同一把锁里**：否则回合收尾时 `Steer` / `FollowUp` 排进来的输入会滞留在空闲会话里。手动 `Compact` 期间排队的输入同理：压缩成功且没被中止时接着跑一轮。
- **增删会话先过 `SessionManager.admit`**：`Dispose` 一开始就拒绝新的 `Create` / `Open` / `Delete` 并等在途的做完；同一 id 的删除和打开排队，否则在途的打开会让删掉的会话复活。
- **关停时先等回合收尾，再关记录**：回合在自己的 goroutine 上提交消息（`assistant_end` 发出时回复还没入历史），`internal/server` 关 `Recording` 前要先 `WaitForIdle`，否则回复会丢。TS 版是单线程，所以可以直接关。

## 性能约定

- **流式文本不要用 `+=` 累积**：Go 字符串不可变，每个 delta 都 `s += delta` 会把已收到的全文复制一遍，长回答下是 O(n²)。TS 里同样的写法因为 V8 的 rope 字符串而很便宜，移植时容易照搬。用 `strings.Builder`，参考 `internal/core` 的 `liveBuffer` 与 `internal/tui` 的 `appendStreamed`；两处各有分配量测试防回归。
- **流式回答只排新增部分**：TUI 动态区里的回答用 `internal/tui` 的 `streamingMarkdown`，渲染器只测量会显示出来的行。给 `markdown.go` 加跨行语法时要一起带上它保存的状态，否则流式画面会和整段渲染不一致（与 TS 版 `packages/tui` 同一约定）。
- **只要流的结尾时不要处理全文**：子代理进度、工具实时输出这类定长尾部用 `core.LastRunes`（只读末尾），不要 `[]rune(全文)`；逐块合并的文本同样用 `strings.Builder`。
- 改动启动路径、流式路径、工具或会话读写后，用下面的性能基准和 TS 运行时对比一次。

## 命令

```bash
# 先在仓库根目录确保 TS dist 已构建
pnpm build

# 重新生成跨语言黄金夹具
node runtime/scripts/generate-golden.mjs

# 在 runtime/ 下执行静态检查与测试。CI 的 go 任务在 Linux（带 -race，并交叉 vet macOS）和 Windows 上跑
# （见 .github/workflows/ci.yml）；本机有 CGO/gcc 时也可以加 -race
cd runtime
mise exec go@latest -- go vet ./...
mise exec go@latest -- go test -v ./...
mise exec go@latest -- go test -race -v ./...  # 需要 CGO_ENABLED=1 与 gcc
mise exec go@latest -- go build -o bin/albiagent ./cmd/albiagent

# 桌面壳是独立模块，上面的命令不会碰它；它要 WebView，CI 只在 Windows 上跑（见 desktop/AGENTS.md）
cd desktop
mise exec go@latest -- go vet ./...
mise exec go@latest -- go test ./...
```

## 性能基准（`scripts/bench/`）

在同一台机器上用相同步骤对比 Go 与 TS 两套 CLI。不进 `pnpm test` 和 CI：结果取决于机器，跑完整一遍要几分钟。

```bash
pnpm build                                          # TS 侧跑的是 packages/cli/dist，先构建，否则测的是旧代码
node runtime/scripts/bench/bench.mjs                # 全部场景
node runtime/scripts/bench/bench.mjs stream-100k tools-30 --quick   # 指定场景、少跑几次
node runtime/scripts/bench/bench.mjs --runtime go   # 只跑一边
```

- **隔离**：工作目录默认在系统临时目录下的 `albiagent-bench/`（`--work` 可改）。脚本把两边的用户配置目录（`APPDATA` / `XDG_CONFIG_HOME` / macOS 的 `HOME`）指到那里，模型换成本机的 `mock-openai.mjs`（`auth: none`）。不碰真实 vault、会话，也不调用真实 API。
- **构建**：Go CLI 和 `pmeasure` 每次都从当前源码构建到工作目录（`--skip-build` 跳过）。
- **场景**：场景列表在 `bench.mjs` 的 `SCENARIOS`，模拟接口按模型 id 决定行为（工具轮数、流式 token 数），规则见 `mock-openai.mjs` 开头。`grep-corpus` 的语料从 `node_modules/.pnpm` 复制，所以不同机器上不完全相同。
- **测量**：`pmeasure` 记录墙钟时间、CPU 时间和内存峰值。Windows 上用 job object 统计整棵进程树（能看到 TS 启动时拉起的 PowerShell），其他平台用 `wait4` 的 rusage。工具场景还会用模拟接口的请求日志，算出每一轮在运行时内部花的时间。
- **结果**：终端打印 Markdown 表格，完整数据（含环境信息与 commit）写到工作目录的 `results-*.json`。比较时看同一台机器上两边的差，不要拿绝对值跨机器比。
