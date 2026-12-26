# Albiagent Go Runtime (`runtime/`)

> Albiagent 的内核：Go Agent Runtime。包含契约夹具、`vault`、`store`、`provider`、`core`、`tools`/`Skills`/`MCP`/子代理、`server`、自研全屏 `tui` 及 `keys` / `sessions` / `--prompt` / `--web` / `--tui` CLI。它是唯一的内核实现（早先的 TypeScript 内核已经移除，历史里能找到）。

## 模块划分

| 路径                | 职责                                                                                                                                                                                                                       | 状态                                                       |
| ------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| `cmd/albiagent`     | CLI 入口（`keys`、`sessions`、`--prompt`、`--web`/`--port`、`--tui` 与默认 TTY 交互）                                                                                                                                      | Phase 5 (`keys`, `sessions`, `--prompt`, `--web`, `--tui`) |
| `internal/types`    | 中立消息模型、Provider/Session 契约、树重建、Artifact 与 SecretResolver 接口                                                                                                                                               | Phase 2                                                    |
| `internal/fsutil`   | 配置/会话/Artifact 默认目录解析、私有目录与原子写入、内存清零辅助                                                                                                                                                          | Phase 1                                                    |
| `internal/vault`    | AES-256-GCM / HKDF / scrypt 加密库、`providers.json` 容错热重载、供应商预设（`presets.go`）、原生 OS 凭据库、SecretManager                                                                                                 | Phase 1                                                    |
| `internal/store`    | `<id>.jsonl`（树状只追加）录制/恢复、`FileArtifactStore`                                                                                                                                                                   | Phase 1                                                    |
| `internal/provider` | 桥接 `pkg/llm`（OpenAI Completions / Anthropic Messages / Google Gemini）与纯 `net/http` + SSE（`openai-responses`）、`ScriptedProvider` 与 `NormalizeHistory`                                                             | Phase 2                                                    |
| `pkg/llm`           | 窄 `Provider` 接口、统一 IR/流式事件、标准化错误、`WithRetry`（核心包零第三方依赖）及 `openai` / `anthropic` / `gemini` 官方 SDK Adapter                                                                                   | SDK 统一抽象层                                             |
| `internal/core`     | `Session` 双层循环、Schema 校验、策略/Hooks/脱敏、上下文与压缩（自动压缩、工具结果清理）、渐进披露 Skills、`TaskManager`/子代理、`Plugin`/`PluginHost`/`OrchestratorBridge`、非抢占式 `Insert` 队列与外部 Hook 配置 schema | Phase 3                                                    |
| `internal/tools`    | 编码工具、多核线性时间 RE2 `grep`、流式 `run_command`（Job Object/PGID）及 stdio/HTTP MCP 客户端                                                                                                                           | Phase 3                                                    |
| `internal/snapshot` | 会话外部工作区快照与原子回滚引擎（Git 隔离影子对象库 + 非 Git 写前镜像回退 + 内置 `builtin.snapshot` 编排插件）                                                                                                            | Phase 3                                                    |
| `internal/server`   | `127.0.0.1` + Host/Token 安全层、`SessionManager`、`ManagerPlugin`/`ManagerHost`、`Fork`/`Rollback` 编排 API、只读 git `Workspace`、`//go:embed` 单文件面板                                                                | Phase 4                                                    |
| `internal/tui`      | 自研全屏 TUI：备用屏幕、单元格画布、按行差分（`TerminalIO` 抽象）                                                                                                                                                          | Phase 5                                                    |
| `desktop/`          | Wails v2 桌面壳：进程内跑内核，窗口里显示 `packages/panel`；独立 Go 模块，细节见 [desktop/AGENTS.md](desktop/AGENTS.md)                                                                                                    | 独立模块（`go test ./...` 不含它）                         |
| `testdata/golden/`  | 黄金夹具：固定当前的磁盘格式（vault、`providers.json`、会话、Artifact）。冻结的文件，改格式才改它                                                                                                                          | Phase 0                                                    |

## 磁盘格式与数据安全不变量

项目目前没有用户，磁盘格式可以做破坏性变更：不写迁移代码，也不用让旧二进制读懂新数据。改了格式就同步改本节和 `testdata/golden/`。有了用户之后，这个前提要重新定。下面这些和兼容无关，改格式时照样要守：

1. **凭据只在 vault 里**：LLM 凭据只来自 vault，不读环境变量；`providers.json` 不允许出现 `apiKey` / `authToken`。
2. **`providers.json` 是用户会手改的文件**：保留插入顺序，`ProviderHeaders` 保留显式 `null` 抑制语义。
3. **会话只追加**：`<id>.jsonl` 一行一条记录，不改写已有内容；崩溃留下的残行在下次追加前补换行。解不开或不可用的行跳过并计数（`LoadedSession.Skipped`），不让整个会话打不开；父节点因此缺失时挂到当前 head。不认识的内容块类型只丢那一块，整行保留（`sanitizeMessage`）；磁盘上的原行不动。例外是目录列表 `roots`：它坏了就拒绝打开整个会话（头里的见 `ParseHeader`，`workspace` 记录的见 `damagedRoots`），因为只用 `cwd` 继续的话，历史里的 `web/x` 会指向别的文件。
4. **原始 JSON 按字节读回**：`native.payload` 和工具 `input` 直接解码进 `json.RawMessage`。别经 `map` 再编码，那样键会被重排，恢复会话后发给厂商的请求就和恢复前不一样。
5. **压缩保留的消息记来源**：克隆出的节点用 `originId` 指向原节点，按节点 ID 存的东西（工作区快照）要经它查找，见 `server` 的 `snapshotOrigin`。
6. **ID 即文件名**：会话和 Artifact 的 ID 要过 `IsValidID`（含 Windows 保留设备名过滤）。
7. **Vault**：AAD 按固定字段顺序编码（`canonicalAAD`），它是认证数据，加密和解密两端要逐字节一致。Windows 下用原生 `crypt32.dll` DPAPI，不 spawn PowerShell。
8. **JSON 编码不转义 HTML**（`SetEscapeHTML(false)`），走 `fsutil` 里的 `MarshalJSON*NoEscape`。

## 运行时不变量（改动时别破坏）

- **vault 锁着时，“选哪个 provider”没有答案**（`vault.FirstConfiguredProvider`）：锁着就看不出排在前面的 provider 有没有密钥，所以返回空，不跳到后面不需要密钥的那个，否则同一份配置会因为解没解锁而选出不同的 provider，把提示词发到用户没想到的地方。`--prompt` 先解锁再选；面板和 TUI 的会话先不设 provider，解锁后由 `RefreshIdleSessions` 接上，`--model` 指定的模型跟着等（`ManagedSession.pendingModel`）。单个 provider 的同一种“还不知道”是 `ProblemCauseLocked`，和确实没有密钥的 `ProblemCauseKey` 分开。判断“要不要口令”用 `VaultStore.NeedsUnlock`：打不开的 vault 也是锁定状态，但口令帮不上忙。
- **供应商预设是模板，不是 provider**（`internal/vault/presets.go`）：面板从 `GET /providers/presets` 取目录，`POST /providers` 带 `preset` 时，由 `PresetEntry` 展开成一条普通条目写进 `providers.json`，之后运行时、vault 和文件格式都当它是普通自定义 provider，磁盘上没有预设的痕迹。所以改预设（地址、模型清单）只影响以后新增的，已经存在的不会变；`POST /providers` 带预设时只认 `id`、`name`、`baseURL`、`defaultModel`，同名的已存在会被拒绝，不覆盖。不在目录里的厂商走原来的自定义路径（选线协议，自己填端点）。模型清单只是给选择器的建议，任何模型 ID 都能手填；厂商会改名和下线模型，所以自带的清单要短，优先写厂商的 `*-latest` 这类别名，跟着代码一起更新。内置的 anthropic 和 openai 的清单在 `builtinDefaults`；`providers.json` 里覆盖它们时没写 `models` 就保留这份清单，写了就整个替换。
- **模型清单以厂商自己的接口为准**：`GET /providers/<id>/models`（`internal/server/models.go`）用 vault 里的密钥调 `provider.ListModels`，去问厂商的模型列表接口，返回 `{provider, models}`；各线协议的路径、分页和字段名、请求的超时和大小上限都在 `internal/provider/models.go`。密钥只在服务端使用，不会出现在响应里，错误信息先经 `vault.RedactError`；没存密钥的 provider 直接 400，不会去问上游；密钥要经明文 HTTP 发往别的机器时也是 400，同样不发请求（见“凭据不经明文 HTTP 发往别的机器”）；厂商拒绝或没有列表接口返回 502，面板退回自带清单。请求用 `DefaultHTTPClient`（不跟随跨源重定向）。上下文窗口只在厂商报了才有，配置里写了的以配置为准。结果不落盘，也不写回 `providers.json`。

- **工具不能越出工作区**：涉及路径的工具用 `tools.ResolveWorkspacePath`。它按会话的目录找到路径属于哪一个，再交给 `ResolveInside`；后者跟着沿途的链接查到最终位置（`tools.ResolveLinks`）。别换成 `filepath.EvalSymlinks`：它不认 Windows 目录联接，目标不存在时直接报错。只按写法判断的 `ResolveInsideByName` 仅限不打开链接目标的场合。
- **一个会话可以有几个目录**（`types.WorkspaceRoot`，设计见 `docs/superpowers/specs/` 里的 multi-root-workspace）：
  - 目录列表是唯一的来源，`Cwd()` 只是其中第一个；挂载之后只能在末尾追加，不能移除、替换或换顺序。名字由 `types.NameRoots` 取一次，随会话保存，不重算。
  - 空闲时可以追加目录（`server.extendWorkspaces`、`Session.ConfigureWorkspace`）。历史里的路径不能因此指向别的文件：
    - 名字由 `types.AddRoots` 取，避开第一个目录顶层已有的条目名。加目录之前的路径没有目录名，`api/x` 可能指第一个目录里的 `api`，新目录就不能叫 `api`。只有一个目录时，它的名字还没出现在路径里，所以也重新取。
    - 提示词对所有多目录会话都说明：较早的、不以目录名开头的路径属于第一个目录。它不依赖“哪些目录是后加的”，所以压缩、回滚和 Fork 之后仍然成立；别改成往历史里插一条通知。
    - 工具包整个换掉（说明和 `run_command` 的 `cwd` 参数都取决于目录），指令文件和 Skills 重新加载，“本会话内允许”清空：用户当时同意的是那几个目录。
  - 只有一个目录时，提示词、工具 schema、工具结果和会话文件都不提它的名字，和没有多目录功能时一样；`roots` 有两个以上目录才写。改这几处时别让单目录会话跟着变。
  - 有几个目录时，路径的第一段是目录名（`api/src/main.go`）。先切出第一段，剩下的原样交给 `ResolveInside`：先 `Clean` 的话，`api/../web/x` 就从一个目录走进了另一个。名字不认识就报错并列出可用的，不猜，也不回退到第一个目录。
  - 新的目录列表只由 `server.CheckWorkspaces` 检查和取名；已保存的会话只用 `checkRoots` 或 `ResumeWorkspace` 确认目录还在，名字照旧。多目录会话只能用全部目录恢复和 Fork，少一个就拒绝并点名，因为历史里的路径以这些名字开头。
  - 得到多目录会话有三条路：面板（`POST /sessions` 和 `POST /sessions/:id/workspace` 的 `folders`）、重复的 `--cwd`、TUI 的 `/workspace add`（一次加一个）。`folders` 总是完整的列表：对已有目录的会话，少一个就拒绝，多出来的就追加。`/new` 沿用当前会话的全部目录。
  - 没指定目录的新会话用 `ManagerOptions.DefaultFolders` 和 `DefaultWorkspaceMode`。这由内核决定：面板要默认值就发空的 `POST /sessions`，`GET /sessions` 里的 `defaultFolders` 只用来填对话框。
  - 是不是同一组目录由 `types.SameFolders` 判断，不看顺序；`--continue` 用它找会话（`store.Latest`），所以不会接上还用着别的目录的会话。接上之后按保存的顺序，不按 `--cwd` 的顺序。`albiagent sessions` 则按单个目录筛选（`ListFilter.Folder`），多目录会话在它的每个目录下都列出来。
  - 给人看的目录列表都用 `types.ListRoots`（路径；名字和路径最后一段不同时附上名字）。TUI 的页脚例外，放不下时只写第一个的名字和 `+N`，和面板顶栏一样：全写出来会把按键提示挤出屏幕。
  - `/workspace/*` 路由和 TUI 的 `@` 补全都用 `server.Workspace`，收发的路径和工具写法一样。它只用 `tools.FindWorkspaceRoot` 找到目录，后面的检查在 `folderView.relative` 里，因为 diff 要能显示链接本身。文件列表按目录路径缓存（`Workspaces`），几个会话共用。问几个目录时，有一个出错不影响其余的，全部出错才算失败。
- **文件工具不整个读大文件**：`read_file` / `edit_file` 用 `tools.readFileHead` 限量读，打开前先拒绝非普通文件（打开 FIFO 会一直等）。
- **工作区模式与单向升级**：`WorkspaceMode`（`none` / `general` / `coding`）定义在 `internal/types`：`none` 仅保留非工作区内置工具，`general` 挂载 `CreateWorkspacePack`（5 个沙盒路径工具）并加载目录 `AGENTS.md` 与 `Skills`，`coding` 再叠加 `CreateExecPack`（`run_command`）。空闲时 `Session.ConfigureWorkspace` 与 `POST /sessions/:id/workspace`（及 TUI `/workspace`）只允许单向挂载、升级（`none -> general|coding`、`general -> coding`）或追加目录，并发 `EventWorkspaceChanged`；`store` 在 `cwd` 为空时不调 `filepath.Abs("")` 避免回落到进程目录。CLI 支持 `--workspace-mode` / `--no-workspace`；`POST /workspace/open` 仅对工作区内通过 `tools.ResolveInside` 与符号链接目标双检的普通 HTML 文件放行，其余 `POST /workspace/*` 路由维持 404。
- **工作区跟着会话走**：恢复会话时用它保存的目录和模式，与程序在哪里启动无关。能改什么只由 `server.ResumeWorkspace` 决定：给 `none` 会话挂目录、在原目录已不存在时指向新位置、`general -> coding`；其余一律报错，不悄悄换目录。面板、TUI 和 `--web` 经 `SessionManager.Open` 用它，`--prompt` 直接调用；三种启动方式先经 `cmd/albiagent` 的 `chooseStart` 选会话和目录，别在各个入口里另写。改动由 `SessionStore.Resume` 追加进会话文件，没有变化就不写。
- **快照只能还原到拍它的目录**：`snapshot.Manager` 的预览和还原都先经 `backendsFor` 逐个比较 `SnapshotMeta.Folders` 的路径和后端，有一个对不上就整体拒绝，否则会覆盖和删除另一个目录里不相干的文件。目录搬家后，旧检查点因此只能回滚对话。会话后来追加的目录排在快照的目录之后，不算对不上：只还原快照里的那些，后加的不动，并给出警告、标记 `Partial`（`together`）。
- **文件回滚要么所有目录都成功，要么都不变**：
  - 一次快照包含会话当时的全部目录，有一个拍不成就不留记录。
  - `Restore` 先把 `pre_rollback` 快照存盘，再逐个目录还原。中途失败时 `putBack` 用它撤回；撤回不受原来的 `ctx` 取消影响，因为发起回滚的人可能已经断开。撤不回的目录要在错误里点名。
  - 文件后端先把要改的文件全部存好并写进 `ops.json`，再改第一个。改一个记一个的话，中途失败就不知道该撤回什么。
  - 存不下来的文件（太大、不是普通文件）标记 `Partial`，记成“原来就在，但没有内容”，回滚时不动它。记成“原来没有”的话，回滚会把它删掉。
  - 各目录的数据分开放在 `<会话>/<目录的位置>/` 下。用位置不用名字，因为名字可能和 `manifest.json` 或别的目录撞上；会话的目录只在末尾追加，位置不会变。
  - `run_command` 能写到任何目录，所以它执行之后，用文件备份的目录全部标记 `Partial`，不只是命令所在的那个。
  - 能不能完整还原由后端说（`Changes.Partial`），别从后端种类或有没有警告去猜：git 也会警告跳过的大文件，但那不算 `Partial`。
- **流里的下标不可信**：按服务端给的下标存放内容时用 map，别拿它扩切片（负数会 panic，整个进程退出；过大的会撑爆内存）。`pkg/llm/openai` 另外用 `adapterutil.CheckStreamIndex` 拒绝离谱的值。
- **面板不能落在浏览器拒绝的端口上**：端口 0 经 `internal/server` 的 `listenLoopback` 监听，它跳过这些端口；按号指定的端口照用。端口列表是 Fetch 标准的 bad ports；`isBlockedPort` 二分查找它，所以要保持升序（测试检查）。
- **工作区的 Skills 根不经过链接**：`.albiagent`、`.agents` 和它们下面的 `skills` 有一级是链接，整个根就忽略（`core` 的 `isRootDir`）。
- **HTTP 请求不跟随跨源重定向**：适配器和 MCP HTTP 传输默认用 `provider.DefaultHTTPClient`。请求头里有密钥、正文里有对话，而 Go 自带的客户端只在换主机名时去掉 `Authorization` 和 `Cookie`。
- **请求带着 Agent 的名字**：`DefaultHTTPClient` 的 transport 给没写 User-Agent 的请求补上 `UserAgent()`（`albiagent/<版本>`），所以适配器、模型清单和 MCP HTTP 都带它；请求自己设了 User-Agent（设成空也算）就保持原样。版本由 `cmd/albiagent` 的 `main` 调 `provider.SetAgentVersion` 传入，没盖版本号的构建是 `dev`。别在各个适配器里各写一遍，也别绕开这个客户端发请求。
- **`Usage.InputTokens` 不含缓存命中**：会话用 `InputTokens + CacheReadTokens` 算上下文大小，自动压缩也看它。Anthropic 的 `input_tokens` 本来就不含缓存读；OpenAI 风格、Responses 和 Google 报的总数含缓存，所以这三条路径要先扣掉缓存部分再报（`pkg/llm` 适配器用 `adapterutil.UncachedInput`，`openai-responses` 用 `uncachedInput`），漏了就会把缓存的 token 算两遍。新加适配器，或让某家厂商的缓存字段被认出来，都照这个。OpenAI 风格里 `prompt_tokens_details.cached_tokens` 优先，没有再看 DeepSeek 用的 `prompt_cache_hit_tokens`。Anthropic 写进缓存的 token（`cache_creation_input_tokens`）是刚处理的，适配器把它加进 `InputTokens`，只有缓存读不算，所以对每个适配器，`InputTokens + CacheReadTokens` 都是整个提示的大小。自动压缩的触发值按当前模型的窗口算：窗口表在 `provider.Registry`（`SetContextWindows`，随 `RegisterVaultProviders` 在每次配置刷新时重写），会话经 `types.ContextWindowLookup` 取，没配窗口就用回退值；窗口只来自 `providers.json` 里配的 `contextWindow`，厂商模型列表报的窗口不回填。压力取“消息估算加 system 与 tools 的开销”和“上次回复的 `InputTokens + CacheReadTokens`”中较大的那个（恢复、压缩、`Clear`、`Branch` 之后上次的值为 0，不恢复）。
- **Anthropic 内容块原样回传**（`pkg/llm/anthropic`）：适配器不解释的块（如 `redacted_thinking`、`fallback`）以 `PartOpaque` 保存整段 JSON，回传时照发。回答中途发生服务端 fallback 时，最后一个 `fallback` 块之前被拒模型的 thinking 和工具调用既不执行也不回传（`declinedByFallback`），所以工具调用事件要等流结束才发。
- **工具参数原样回传**：SDK 可能把请求过一遍 `map`，大整数会被舍成 `float64`。Anthropic 适配器直接传 `json.RawMessage`，Gemini 适配器在 `ExtrasRequestProvider` 里把参数放回去。
- **不静默重试**：`CreateProviderFromConfig` 建的 provider 不开 `llm.WithRetry`，限流和过载直接报给用户。要开先让界面能显示“正在重试”。
- **适配器不读环境变量**：官方 SDK 的 `NewClient` 默认会读。OpenAI 适配器因此直接建 `ChatCompletionService`，别换回 `sdk.NewClient`。
- **凭据不经明文 HTTP 发往别的机器**（`internal/provider/plaintext_guard.go`）：provider 发的每个请求都经过 `plaintextCredentialGuard`。请求走 `http://`、目标不是 `localhost` 或 loopback IP、又带着凭据（`vault.IsCredentialHeader` 认作凭据的请求头，也就是挡住 `providers.json` 里鉴权头的同一条规则；或查询参数 `key`）时，它不发请求，直接返回 `llm.ErrInvalidReq` 类的错误；`errors.Is(err, provider.ErrPlaintextCredentials)` 经过 `vault.RedactError` 后仍然成立。它在桥接 client 的最里层（`bridgeHTTPClient`），也就是 `bridgeTransport` 加完 provider 和模型的请求头、换好单次调用的 URL 之后，所以桥接层后加的请求头和每一跳重定向都会被检查；`openai-responses`、Google 显式缓存和 `ListModels` 用的 client 也套着它。provider 的 client 一律从 `providerHTTPClient` 取（没传就用 `DefaultHTTPClient`，再套上守卫），新加发请求的地方也这样；别把守卫放进 `DefaultHTTPClient`，传了自定义 client 的调用会绕开它。放行开关是 provider 级的 `compat.allowPlaintextCredentials: true`：四种线协议都认，写在模型的 `compat` 里会被拒绝。“是不是本机”照 openai-go v4 的规则判定（`vault.PlaintextToAnotherMachine`），provider 和 vault 共用这一份，给用户的处理建议也共用（`vault.PlaintextCredentialsAdvice`）。配置层面先查一遍（`vault.PlaintextCredentialsProblem`）：需要密钥的 provider，base URL 是去别的机器的 `http://`、又没开放行开关时，有没有密钥都用不了，`vault.ProblemWith` 报 `ProblemCauseBaseURL`，于是 registry 把它注册成 `UnconfiguredProvider`，面板在发请求之前就能看到原因，`FirstConfiguredProvider` 也会跳过它；面板拿未保存的值试探的 `POST /providers/models` 也先过这一关。`ProblemWith` 里这项排在“vault 锁着”之后：vault 里可能存着替换 `providers.json` 的 base URL，锁着时看不到，只能答“锁着”，否则“选哪个 provider”就取决于什么时候问。守卫还要留着：桥接层后加的请求头、重定向、传进来的自定义 client，配置检查都看不到。`pkg/llm` 的适配器自己不查，由调用方传入的 client 负责。MCP HTTP 不归它管，用的是 `internal/tools/mcp_config.go` 自己的规则（配了 `secretHeaders` 时只允许本机明文）。
- **OpenAI 适配器不把凭据交给 SDK**（`pkg/llm/openai` 的 `authTransport`）：OpenAI SDK 不在明文 HTTP 上发凭据，它给本机留的例外（`option.WithUnsafeAllowHTTP`）会改用 SDK 自己的 transport，跳过传进去的 client；而桥接层的 provider 请求头和 User-Agent 都在那个 client 的 transport 里加（`bridgeTransport`），走例外就会悄悄丢掉。所以 SDK 看到的请求一律不带凭据，照常用传进去的 client，由 `authTransport` 只给同源的请求加 `Authorization`。别换回 `WithAPIKey` 加 `WithUnsafeAllowHTTP`，`TestOpenAIKeyedLoopbackKeepsTheClientTransport` 会失败。SDK 那条“凭据不走明文 HTTP”的规则不在适配器里，由 `internal/provider` 对所有 provider 统一执行，见上一条。
- **OpenAI 官方端点上，较新的模型带工具时走 Responses**（`internal/provider/openai.go` 的 `toolTurnNeedsResponses`）：OpenAI 的 Chat Completions 从某个 GPT 版本起，带工具时只接受 `reasoning_effort: none`，有的模型在那里根本不支持工具。所以 `openai-completions` provider 在 api.openai.com 上遇到这些模型又带工具时，把这一轮交给共用同一份设置的 Responses 适配器，用户选的 effort 不变；其他端点不一定有 `/responses`，照旧走 Chat Completions。适用的版本以 OpenAI 的迁移指南为准。
- **面板照写了一份 effort `none` 的规则**（`internal/provider/thinking.go`）：各模型选 `none` 的实际效果记在 `testdata/effort-none.json`，`effort_none_test.go` 和面板的测试都对照它。改规则或加型号时先改这张表，两边的测试都要通过。
- **Anthropic 请求带缓存断点**（`pkg/llm/anthropic/convert.go`）：适配器默认给 system 提示（它排在 tools 之后，所以连 tools 一起缓存）和最后两条 user 消息的最后一个块加 `cache_control`，不超过厂商允许的断点数。assistant 消息不加，它可能以不能带断点的 thinking 块结尾。消息断点在转换完之后另加（`markMessageBreakpoints`），桥接层经 `Request.Extra` 的 `cache_control` / `cache_ttl` 控制。端点不认这个字段时，在 `providers.json` 的 `compat` 里写 `supportsPromptCaching: false`（面板的自定义表单有对应的复选框），也可以按模型覆盖。提示短于厂商的下限时厂商静默不缓存，没有报错。OpenAI 风格和 Responses 的缓存是厂商自动做的前缀缓存，请求里没有要加的缓存字段，但可复用的指令必须放在最前面且逐字节稳定。Responses 的顶层 `instructions` 在较新的模型上按未缓存价计费，所以 system 提示放进 `input` 开头的 developer 消息（`BuildOpenAIResponsesParamsOptions.developerInstructions`：api.openai.com 自动开，其他端点由 `compat` 的 `developerInstructions` 三态开关决定，`ToOpenAIResponsesInput` 本身不动）。厂商另有显式缓存选项（缓存键、保留时长等），本项目暂不用，细节以厂商文档为准。Anthropic 的 system 断点可用 `compat` 的 `cacheTTL` 延长缓存时间，只加在 system 断点上（官方要求长 TTL 排在短 TTL 之前）。
- **Google / Vertex 端点路由**（`internal/provider/google.go`、`models.go`）：`google-generative-ai` 由 `parseGoogleBaseURL` 按 `baseURL` 路径自动区分标准 Vertex AI（`.../projects/{project}/locations/{location}[/publishers/{publisher}]`，缺省 `google`）与通用 Gemini 端点，流式与模型列表在 Vertex 下走 `publishers/{publisher}/models/...`；非 Vertex 若未带版本段则默认补 `/v1beta`。`BuildGoogleStreamURL` 仅对模型 ID 做单次路径转义，避免含 `/` 或空格的模型名被二次编码。`ListModels` 同时兼容 Google `models` 与混合网关 `data` 列表，并在默认补齐或 Vertex 路径遇 404/405 时回退 `{basePath}/models` / `{apiRoot}/models`。
- **Google 显式缓存按开关启用**（`internal/provider/google_cache.go`）：Google 默认走厂商自动的隐式缓存，不发 `cachedContents` 请求；在 `providers.json` 的 `compat` 里写 `explicitCaching: true`（面板的自定义表单有对应复选框，也可按模型覆盖）才会启用显式缓存。缓存以规范化模型名、system 提示、tools 和消息前缀的哈希索引，在同一 provider 的各会话间共享；请求带 `cachedContent` 时必须去掉 `systemInstruction`、`tools` 和 `toolConfig`（API 拒绝同传），服务端返回的缓存名先过 `isValidGoogleCacheName`（区分标准 `googleCacheName` 与 Vertex `vertexCacheName`）校验才写入与拼进续期 URL（Vertex 下建在 `{apiRoot}/projects/{project}/locations/{location}/cachedContents`，请求体带完整 Vertex 模型路径，续期带 `?updateMask=ttl`）。所有缓存调用都是尽力而为：创建或续期失败、或流式请求因缓存被拒时静默回退到完整请求，并按提示规模退避重试；TTL、最小规模与扩容门槛见 `google_cache.go`。Google 把 generateContent 标为旧接口（仍受支持），较新的模型不支持显式缓存，改接口前先查厂商文档。较新的 Gemini 要求每一步的第一个 functionCall 带 thoughtSignature，否则 400：别家写的历史没有签名可回放，由 `pkg/llm/gemini` 的 `AddPlaceholderThoughtSignatures` 补占位签名，直发的请求和写进显式缓存的前缀都要过它；哪些模型要补看 `google_signature.go`。
- **中止命令要杀掉整棵进程树**：Unix 上 `KillTree` 先给进程组发 SIGTERM，宽限期后组里还有进程就发 SIGKILL。
- **项目是会话之上的一层**（`internal/store/projects.go`、`internal/server/projects.go`）：一个项目是名字、一组目录（第一个是主目录）和其中的会话，存在配置目录的 `projects.json`（会话归属是“会话 ID 到项目 ID”的映射，所以一个会话最多在一个项目里）。会话文件里没有项目的痕迹：它只追加，而属于哪个项目不影响对话。没给 `ManagerOptions.Projects` 的管理器（TUI、`--prompt`）没有项目。
  - 项目的目录是给会话的，不是会话目录的来源：新会话按项目的顺序拿到全部目录；已有的会话只补上缺的（`giveFolders`），走的是同一条“只在末尾追加”的路，所以从项目里移除目录、换主目录只影响以后新建的会话。`none` 会话因此得到目录时用 `general`，不会悄悄能跑命令。
  - `giveFolders` 可以随时重复调用：移入、保存项目时，以及每个会话上线时（新建、打开、Fork 都经过 `SessionManager.add`，所以归属要在 `add` 之前写好）。运行中的会话加不了目录，由 `afterTurn` 在一轮结束后补上；同一份目录试过一次就不再每轮重试。加不上的目录（例如和会话自己的目录互相包含）跳过，其余照加，原因放在响应的 `warnings` 里。
  - `projects.json` 坏了时会话照常列出，改项目则报错，不覆盖那个文件。删除项目不动会话和磁盘上的目录；删除会话会把它从项目里去掉；Fork 跟着来源进同一个项目。
- **`GET /folders` 只给人选目录用**（`internal/server/folders.go`）：普通浏览器里没有系统选择器，面板靠它一层层列目录。它和其他路由走同一套 Host 与 token 检查，不能新建会话的服务上是 404；只返回目录名和路径，不列文件、不改磁盘，条目数有上限，错误信息不回显路径。它不是 Agent 工具，别让工具复用它：工具受工作区约束，它不受。路径检查和 `checkWorkspace` 共用 `checkFolder`，两边对同一个目录给出同一种写法。不带 `path` 时的起点只来自系统表和会话记录，Windows 上的链接也只看目录项，都不逐个 `Stat`，否则断开的网络盘会让请求卡住；目录已经不在的，点开时才报错。
- **事件流不跳事件**：SSE 客户端跟不上时，`internal/server` 超过 `maxSSEBacklogBytes` 就断开连接，让它重连后从新快照开始；绝不能丢掉中间事件后继续发。
- **断流不算完成**：适配器没见到协议的结束标记就返回错误（请求已中止则返回中止错误），干净的 EOF 不代表回答完整。各协议认哪个标记：`pkg/llm` 各适配器里返回 `ErrStreamTrunc` 的地方；`openai-responses` 见 `truncatedStreamError` 的调用。Chat Completions 只发 `[DONE]` 不算完成；Google 只有 `promptFeedback.blockReason`、没有 candidate 的拦截响应除外。
- **改流式状态和挑监听者在同一把锁里**：快照报告的草稿和工具实时输出用 `emitApplying` 更新，再到锁外投递事件。分两步做，中途连上的客户端会从快照和事件里各收到一次同一段文字。
- **事件按状态变化的顺序送达**：改会话状态（运行状态、队列、审批、provider）和 `publishLocked` 在同一把锁里，解锁后 `deliver`；同一时刻只有一个协程投递，按 `Seq` 逐个调用监听者。别改成解锁后再 `emit`：下一回合的 `running` 会排到上一回合的 `idle` 前面。监听者可以回调会话，但不能自己跑一轮（`Send` / `Retry` / `Compact`）。
- **自动压缩在运行中的回合里分两阶段执行**（`internal/core` 的 `autocompact.go`、`clearing.go`、`compaction.go`）：每步调模型前，压力到触发值先清理旧工具结果，不够再摘要压缩。清理只是内存里的视图（`Session.clearedCalls`，受 `s.mu` 保护，`Clear` / `Branch` / `RollbackTimeline` 时重置）：发给模型的请求、压力估算和摘要请求看到占位文本，历史、节点 ID 和磁盘上的 JSONL 都不变，面板照样显示完整输出。占位文本只取决于原结果，所以跨步字节稳定；每次清理都会让缓存前缀失效，所以要批量清、一次清到触发值以下。清理的状态改变和它的通知在同一把锁里发布。摘要请求用会话自己的 system、tools 和（清理后的）历史再加一条最后的指令，这样请求前缀与主对话一致、历史里的 tool 块也合法；模型写不出摘要时降级成提取式摘要，并在 `CompactResult` 和通知里说明，不静默。提供方因提示过大拒绝请求（错误满足 `errors.Is(err, types.ErrContextOverflow)`：`pkg/llm` 报 `ErrContextLength`，`openai-responses` 走 `statusError`；`vault.RedactError` 保留这个判断）时，自动压缩开启的会话在 `runSteps` 里强力清理并压缩一次后重试这一步，第二次仍溢出照常报错。子代理不开自动压缩；入口默认开启，`cmd/albiagent` 有关闭它的开关（见 `autoCompactFor`），桌面壳没有。
- **工具结束后不再发它的进度**：`executeToolCall` 里“工具结束了没有”的判断和发布 `tool_update` 在同一次持有 `updateMu` 期间完成，结束时拿写锁。只在发布前查一下标志，迟到的更新会排到 `tool_result` 后面，内容还可能没经过收尾时的脱敏。
- **检查和占用不能分两次加锁**：`Send` / `Retry` 在同一次持锁里检查并开始回合；中途要解锁的（`SwitchProvider` / `RefreshProvider` 查 registry）回锁后重新检查。`Clear` / `Branch` / `RollbackTimeline` 通知历史监听者时是解锁的，期间 `s.rewrite` 挡住新回合，`Steer` / `Insert` / `FollowUp` 进来的输入之后再跑。历史监听者因此不能同步调用 `Send` / `Retry` / `Compact` / `Clear` / `Branch` / `RollbackTimeline`（会死锁）。宿主想知道是不是被回合挡住，直接调用后看 `errors.Is(err, core.ErrTurnRunning)`，别先查 `Status()`。
- **队列判空与释放会话在同一把锁里**：否则回合收尾时 `Steer` / `Insert` / `FollowUp` 排进来的输入会滞留在空闲会话里。`Insert` 不同于 `Steer`，在回合内只于所有已规划工具批次执行完成后的步边界消费，不跳过剩余工具批次。手动 `Compact` 期间排队的输入同理：压缩成功且没被中止时接着跑一轮。
- **独立 Fork 与工作区回滚隔离**：`SessionManager.Fork` 克隆目标检查点前缀到独立新 `SessionID` 并持久化 `ForkedFrom` 血缘，`store.CreateFork` 保持 JSONL v2 头兼容；`internal/snapshot` 只写 `<configDir>/snapshots/<sessionID>/`（git 后端使用独立 `--git-dir` + 临时 index，绝不改动用户 `.git/index` / `.git/HEAD` / `.git/objects`；非 Git 目录用文件备份，它存不下什么、文件怎么还原见上面“文件回滚要么所有目录都成功，要么都不变”）。`SessionManager.Rollback` 经 `BeforeRollback`/`AfterRollback` 钩子，在 `s.rewrite` 守卫下回退文件与分支指针；`Delete` 时清理对应快照目录。
- **增删会话先过 `SessionManager.admit`**：`Dispose` 一开始就拒绝新的 `Create` / `Open` / `Delete` 并等在途的做完；同一 id 的删除和打开排队，否则在途的打开会让删掉的会话复活。
- **每次调模型都经 `trackedRunTurn`**（`internal/core/request.go`）：Agent 循环的每一步和压缩摘要都由它发 `request_start` / `request_first_token` / `request_end`（用途、步号、耗时、首字时间、用量、结果，以及会话打开以来的合计）；新加的模型调用点也要走它，否则面板的 Activity 页看不到。`request_end` 先于该步的 `assistant_end`，所以消费事件的 reducer（`internal/tui/state.go`、面板的 `state/chat.ts`）遇到请求事件要直接返回，别当成“其他事件”去结束流式回答，否则回答会出现两遍。`request_end` 不带错误文本（可能含未脱敏的内容），错误照旧由原来的路径报告。请求事件存在自己的有上限的记录里（`Session.requestLog`，快照里是 `Requests`），不进对话日志：日志会在压缩、`Clear`、`Branch` 时按历史重建，也有条数上限。合计和当前步号（快照里是 `Step`）都在记这些事件时更新（`noteRequestLocked`），别在发事件的地方另算；步号在提交用户消息和回合结束时清空，因为排队的消息开始下一轮时没有 `status` 事件。判断是不是请求事件用 `IsRequestEvent`，不要再列一遍名字。
- **工具调用一开始就要报**：参数不流式显示，所以适配器在模型开始写一个工具调用时发 `EventToolCallStart`（`pkg/llm`）或 `StreamToolCallStart`（`internal/types`），`trackedRunTurn` 用它记首字时间，Agent 循环只取文本和推理两种增量。漏了它，只调工具的步骤会整段显示成“等待模型”。新加适配器也要发。
- **上下文分项和系统提示同源**：`GET /context` 返回 `Session.ContextBreakdown()`（`internal/core/breakdown.go`），按系统提示、工具说明、Skills、指令文件、工具定义和各类消息估算下一次请求的组成。系统提示的各部分取自 `systemPromptParts`，`buildSystemPrompt` 也用它拼，别在分项里另写一份拼法。分项是估算，和厂商报的用量并列，不替代它。
- **关停时先等回合收尾，再关记录**：回合在自己的 goroutine 上提交消息（`assistant_end` 发出时回复还没入历史），`internal/server` 关 `Recording` 前要先 `WaitForIdle`，否则回复会丢。

## 性能约定

- **TUI 每帧画整个屏幕**：各视图（`view_*.go`、`overlay.go`）往 `canvas` 里画，超出给它的区域就截掉，所以一个面板的内容再长也不会挤坏别的面板；`ScreenRenderer` 只写变了的行。区域在 `arrange` 里分，窄屏或矮屏先舍掉侧栏和提示。颜色只从 `theme.go` 拿，和面板的 Smoked Acrylic 主题一致。
- **TUI 只有一个 goroutine 碰状态**：慢的事（git、会话列表、打开会话）用 `background` 或 `load` 放到后台，它们返回的函数回到主循环里执行；加载的内容属于某个会话时用 `whileActive` 包住，切走以后就不会写进别的会话。命令的结果和错误用 `tell`（在主循环里）或 `tellLater` / `tellError`（在别的 goroutine 里）交给发起它的会话，不要在后台任务完成后直接 `AddLocalMessage`：会话没打开时它们先留着，等用户回来再显示。
- **审批的按键只回答屏幕上看得到的那个请求**：审批卡片固定在对话底部，不跟着滚动；放不下时必须写明还有多少行没显示，`v` 能看到全部。看不到请求时（`requestInSight`）`Ctrl+Y` 先把它显示出来，不直接批准；请求换了，为上一个打开的 diff 和全文窗口要关掉（`followPending`）。算不出 diff 就显示模型发来的原始参数，别猜。
- **流式文本不要用 `+=` 累积**：Go 字符串不可变，每个 delta 都 `s += delta` 会把已收到的全文复制一遍，长回答下是 O(n²)。用 `strings.Builder`，参考 `internal/core` 的 `liveBuffer` 与 `internal/tui` 的 `appendStreamed`；两处各有分配量测试防回归。
- **流式回答只排新增部分**：TUI 对话里正在输出的回答用 `internal/tui` 的 `streamingMarkdown`，已经定下来的条目缓存自己的行（`ChatItem.settled`），每帧只画看得见的行。已定条目里还会变的东西都要写进 `settledLook`，否则会一直显示旧的行。给 `markdown.go` 加跨行语法时要一起带上它保存的状态，否则流式画面会和整段渲染不一致。
- **只要流的结尾时不要处理全文**：子代理进度、工具实时输出这类定长尾部用 `core.LastRunes`（只读末尾），不要 `[]rune(全文)`；逐块合并的文本同样用 `strings.Builder`。

## 命令

```bash
# 面板要先构建：内核从 packages/panel/dist/index.html 读它（桌面壳的 CSP 测试也用它）
pnpm install && pnpm build        # 在仓库根目录

# 在 runtime/ 下执行静态检查与测试。CI 的 go 任务在 Linux（带 -race，并交叉 vet macOS）和 Windows 上跑
# （见 .github/workflows/ci.yml）；本机有 CGO/gcc 时也可以加 -race
cd runtime
gofmt -l .                         # 应该没有输出
go vet ./...
golangci-lint run ./...            # 规则在 .golangci.yml；安装和版本见下
go test ./...
go test -race ./...                # 需要 CGO_ENABLED=1 与 gcc
go build -o bin/albiagent ./cmd/albiagent

# 把面板编进二进制：先拷贝，再构建（panel_dist/index.html 不进 git）
cp ../packages/panel/dist/index.html internal/server/panel_dist/index.html
go build -o bin/albiagent ./cmd/albiagent

# 桌面壳是独立模块，上面的命令不会碰它；它要 WebView，CI 有单独的 Windows 任务（见 desktop/AGENTS.md）
cd desktop
go vet ./...
go test ./...
```

**golangci-lint**：配置是 `runtime/.golangci.yml`，版本钉在 `.github/workflows/ci.yml`。用本机的 Go 从源码装（它拒绝检查比自己编译用的 Go 更新的模块）：`go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@<ci.yml 里的版本>`。它一次只检查一个 `GOOS`，所以 CI 在 Linux 上对 linux、windows、darwin 各跑一遍，本地想查平台专用文件时也这样：`GOOS=windows golangci-lint run ./...`。整棵树现在没有任何问题，新增一条就会让 CI 失败；它不修的几类（`errorlint`、`unconvert`、`unused` 等）要手改，`golangci-lint run --fix ./...` 能自动改 `modernize`、`intrange` 这类，但它不会补 import，改完一定要重新 `go build`。需要放过某一行时写 `//nolint:<规则> // <理由>`，理由必填（现在有 5 处，都是有意的：`exec.Command` 不带 context 是因为中止要杀整棵进程树，丢弃被杀进程的退出错误）。`runtime/desktop` 是独立模块（要 WebView），目前不在 CI 的 lint 里。改规则时按这个仓库的特点取舍：命令执行、按路径读写、`unsafe` 调 Win32 都是设计，所以 gosec 只留加密和 TLS 的规则；报错文字是原样给模型和用户看的，所以不查首字母大小写。

没有拷进 `panel_dist/` 的二进制，在仓库里运行时会回落到 `packages/panel/dist/index.html`（`internal/server/panel_embed.go`）；离开仓库运行就找不到面板。

## 发布

推一个 `v*` 标签就发布：`.github/workflows/release.yml` 构建面板、拷进 `panel_dist/`，再由 GoReleaser（配置在仓库根的 `.goreleaser.yaml`）给它列出的平台各交叉编译一份 `albiagent`（现在是 linux 和 windows 的 amd64、arm64；macOS 暂不发布，CI 仍会交叉 vet darwin，所以以后在 `goos` 里加回去即可），打成压缩包，附上校验和，建一个 GitHub Release，说明用 GitHub 自动生成的那种。运行时是纯 Go，所以全部在一台 Linux 上编，`CGO_ENABLED=0`；以后加了需要 CGO 的依赖，这条路就走不通，要改成按平台分开编。

- **版本号**来自标签，编译时用 `-X main.version=…` 写进 `cmd/albiagent` 的 `version`；普通 `go build` 出来的是 `dev`。
- **试跑不发布**：在 Actions 里手动运行 Release 工作流（`workflow_dispatch`），它会以 `--snapshot` 构建全部目标，压缩包留在这次运行的 artifact 里，不建 Release、不打标签。改了 `.goreleaser.yaml` 或这个工作流之后先这样试一次。
- **本机试跑**：先按上面的命令把面板拷进 `panel_dist/`，再在仓库根目录跑 `goreleaser release --snapshot --clean`，产物在 `dist/`（git 已忽略）。
- **没有签名**：Windows 的 SmartScreen 会拦下载来的二进制，用户要手动放行；以后发布 macOS 版，Gatekeeper 也一样。
- **桌面壳先单独打包**：`release.yml` 的 `desktop` 任务在 Windows 上用 `runtime/desktop/package.ps1` 打出安装包和 zip，GoReleaser 等它完成，再从 `desktop-dist/` 把它们一起放进 `checksums.txt` 和 Release（`.goreleaser.yaml` 的两处 `extra_files`）。桌面壳打包失败，整个发布就不会发生。打包本身见 [desktop/AGENTS.md](desktop/AGENTS.md)。

## 升级 Go

Go 的版本只写在两个 `go.mod` 的 `go` 行里；CI 和发布工作流都用 `go-version-file: runtime/go.mod` 读它（`.github/workflows/ci.yml`、`release.yml`），所以改了 `go.mod`，CI 和发布用的 Go 就跟着换。其余要手动核对：

- **两个 `go.mod` 一起改**：`runtime/go.mod` 和 `runtime/desktop/go.mod` 是两个独立模块，桌面壳经 `replace` 引用 `runtime`，它的版本不能低于 `runtime` 的。各自跑 `go mod tidy`。只改一个，本机和 CI 的 `go` 任务都不会报错，要到桌面壳那个任务才暴露。
- **本机重装工具**：本机 `GOTOOLCHAIN=auto` 时 `go` 命令会自己下载新工具链，但 golangci-lint、IDE 和 Wails CLI 不会。golangci-lint 不检查比自己编译用的 Go 更新的模块，所以用新 Go 按 `ci.yml` 里钉的版本重新 `go install`。
- **完整验证一遍**：跑上面「命令」里 `runtime/` 和 `runtime/desktop` 的全套（`gofmt`、`go vet`、三个 `GOOS` 的 golangci-lint、`go test -race`）。新版本可能让 `gofmt`、`vet`、`modernize` 这类检查报出新问题；仓库要求零告警，要么修，要么连 `ci.yml` 里钉的 golangci-lint 版本一起升。
- **读发布说明里改变行为的部分**：`go` 行同时决定语言语义和 `GODEBUG` 默认值，升级可能改变 `net/http`、`crypto/tls` 等的行为。vault 的加密、`provider.DefaultHTTPClient`（见「运行时不变量」）和 MCP HTTP 传输都碰这些，测试不一定能发现。
- **手动试跑发布工作流**：在 Actions 里手动运行 Release（`--snapshot`，不建 Release，见「发布」）。新 Go 可能提高某个目标平台的最低版本，或去掉对它的支持；`.goreleaser.yaml` 里列的每个目标都要能编过。
- **看桌面壳还能不能打包**：Wails 命令行自带的 `golang.org/x/tools` 太旧时读不了新 Go 的编译产物，`wails build` 会报 `package "context" without types was imported`，而 vet 和 test 照样通过。CI 的 `desktop` 任务会真打一次包；本机跑 `runtime/desktop/package.ps1 -SkipInstaller`。出错就升级 `runtime/desktop/go.mod` 里的 Wails，要核对的见 [desktop/AGENTS.md](desktop/AGENTS.md)。
- **文档不用跟着改**：文档里不抄 Go 和工具的版本号，以 `go.mod` 和 `ci.yml` 为准。升级后如果发现哪里写死了版本号，把它改成指向文件。
