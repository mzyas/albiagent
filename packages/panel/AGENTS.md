# @albiagent/panel

GUI 面板：Vite + SolidJS，构建成**单个** `dist/index.html`（脚本和样式都内联），由 Go 内核（`runtime/internal/server`）提供：`go:embed` 编进二进制，或在仓库里开发时读 `packages/panel/dist/index.html`。

- 命令：`pnpm --filter @albiagent/panel build`（根目录的 `pnpm build` 会先 `tsc` 类型检查再构建面板）；`pnpm --filter @albiagent/panel dev` 是 `vite build --watch`，改完刷新浏览器就能看到。没有 Vite dev server：每个请求都要带 token，而 `<script src>` 带不了请求头，所以才内联成一个文件。
- 类型检查是 `pnpm --filter @albiagent/panel typecheck`（`tsc -p tsconfig.json`，`noEmit`），和包的构建分开：`tsc` 管类型，Vite 管打包。
- 面板不导入任何内核代码。内核协议的类型声明（`KernelEvent`、`Snapshot`、`SecretsStatus`、工作区和会话路由的响应）都在 `src/wire.ts`，只有类型；`src/protocol.ts` 转出它们，再加上页面自己发的命令（`Command`）和请求体。**内核是 Go，类型是手写镜像的**：改了 `runtime/internal/types`、`internal/core/events.go`、`internal/vault` 的 `SecretsStatus` 或 `internal/server` 的路由响应，要同步改 `wire.ts`，编译器不会替你发现不一致。
- `solid-js` 停在 1.x：`vite-plugin-solid` 的稳定版还不支持 2.x。升级前先确认插件已支持。
- `index.html` 里的 CSP 把 `connect-src` 限制为同源：模型输出是不可信的，这是兜底。加外部资源（字体、CDN、图片）要先想清楚。Wails 桌面壳里页面和内核不同源，所以 `runtime/desktop` 提供页面时按次改写这条策略（只给 `connect-src` 加本次的 API 来源），见 [runtime/desktop/AGENTS.md](../../runtime/desktop/AGENTS.md)。改 CSP 的写法时，那边的测试会用构建出的面板检查它还能不能被改写。

## 结构

| 位置                      | 内容                                                                                                                                                                                                                                                                                                                                             |
| ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `src/ui/`                 | 自研零依赖 UI 内核：`tokens/`（TS Design Tokens，Vite 构建期转成 `virtual:albiagent-tokens.css` 注入 `@layer tokens`，并支持 DTCG 导出）与 `primitives/`（10 个原生优先原语：`Button`、`Badge`/`Dot`/`Kbd`、`Field`/`TextInput`/`Select`/`Checkbox`/`Switch`、`Dialog`、`Popover`、`Tabs`、`Listbox`、`Disclosure`、`SplitPane`、`VirtualList`） |
| `src/engine/`             | 高性能流式渲染底座：`batcher.ts`（SSE `rAF` 帧合批、`tool_update`/`task_update` 同 ID 合并与因果刷新）、`streamingMarkdown.ts`（块级冻结增量 Markdown 词法分析）                                                                                                                                                                                 |
| `src/state/chat.ts`       | **纯函数** `applyEvent(state, event)`：页面状态完全由事件驱动，先 `snapshot` 再逐条事件；`tool_update`/`task_start`/`task_update`/`task_end`/`queue_changed` 在不截断流式消息的前提下更新活跃工具、后台任务与队列，`history_reset` 以新快照整树重建视图。没有 Solid 依赖，测试直接跑它                                                           |
| `src/state/`              | `sessions.ts`（会话列表和当前会话）、`composerMemory.ts`（每个会话各自的输入草稿）、`store.ts`（Solid store + `dispatch` / `dispatchBatch`）、`connection.ts`（SSE）、`secrets.ts`、`drafts.ts`、`actions.ts`、`ui.ts`、`workspace.ts`（侧栏数据，读 `/workspace/*`）、`commands.ts`（斜杠命令的执行）                                           |
| `src/lib/`                | 无 DOM、无 Solid 的纯函数：保险库状态文案、自定义 provider 载荷、Markdown 实体与链接白名单、工具摘要、`diff.ts`（统一 diff 解析）、`composer.ts`（`@`/`/` 触发与补全）、`commands.ts`（命令表与解析）、`workspace.ts`                                                                                                                            |
| `src/components/`         | 业务组件。`Conversation`、`ToolRun`、`Markdown`、`TaskTray`、`ApprovalCard`、`Composer`、`TopBar`、`ModelSwitcher`、`KeysDialog`、`NewSessionDialog`、`WorkspaceDialog`、`Sidebar`；右侧栏是 `SidePane`（`ChangesTab`、`FilesTab`、`ContextTab`、`DiffView`）                                                                                    |
| `src/desktop.ts`          | 桌面外壳给页面的桥与链接判定：Wails 的 `window.go.main.App`（`PickDirectory` 包成同样的 `pickDirectory`、`classifyWailsLink` 供 `index.tsx` 拦截外部/同源链接；`GetBootstrap`、`OpenExternal` 由 `index.tsx` 用）。都没有就是 `undefined`                                                                                                        |
| `src/api.ts`              | token 和 API 基址、`api()`、`apiUrl()`、`postCommand()`。默认 token 来自页面 URL 的 `?token=`、路径是相对的；Wails 下页面和内核不同源，`index.tsx` 先取 `GetBootstrap()` 再调 `setApiConnection`（失败则直接渲染错误提示）。SSE 用查询参数带 token，其余请求用 `x-albiagent-token` 头。新写的请求都要走 `api()` / `apiUrl()`，别直接写相对路径   |
| `src/styles/features.css` | 业务局部样式（`@layer features`），消费 `src/ui/tokens/` 产出的 `--al-*` 令牌。蓝色是"在工作"（操作、链接、运行中），金色只表示"需要你介入"（审批、告警）；明暗随系统                                                                                                                                                                            |

要新增一种事件的显示：先在 `src/state/chat.ts` 的 `applyEvent` 里加分支（并补测试），再决定组件怎么画。

## 不变量

- **不用 `innerHTML`**。用户输入、模型输出都是文本节点。Markdown 由 `marked` 的 lexer 产出 token，再由 `Markdown.tsx` 直接渲染成元素；原始 HTML 当文本显示，链接只放行 `http(s)` 和 `mailto`（`safeHref`），图片不加载（远程 URL 可能外泄数据）。
- 审批卡固定在输入框上方，不随对话滚走。`Enter` 允许、`Esc` 拒绝；用户正在输入时不抢焦点，输入框、下拉框和对话框里的 `Esc` 不触发拒绝。
- 运行中输入的消息通过内核队列托管：`Enter` 发送 `steer`（中途转向）、`Alt+Enter` 发送 `follow_up`（当前结束后顺序执行），队列真理源在内核并通过 `queue_changed` 与 `snapshot.queues` 同步；未发出的草稿仍按会话各存各的（`composerMemory.ts`）。
- **页面一次只显示一个会话**：`state/sessions.ts` 的 `activeId` 变化时，`index.tsx` 里的 effect 关掉旧的事件流、清空聊天和工作区状态、为新会话开流（`connect(id)`）；命令和 `/workspace/*` 请求通过 `api.ts` 的 `setApiSession`/`forSession` 带上 `session`。收到 `sessions_changed`（或流被服务端拒绝重连）就重新 `GET /sessions`，并保证显示的会话存在：还在就保持，否则回到上次看的、服务端的默认、最新的，一个都没有就起一个。保存的会话先 `POST /sessions/:id/open` 再显示。
- **会话列表是 store，不是 signal**：每次变化都会重新拉取，用 `reconcile`（按 `id`）保持未变的会话是同一个对象，侧栏的分组按工作区 key（字符串）而不是对象来跟踪；否则每次刷新都会重建所有行，行内“确认删除”的状态、焦点都会丢。
- **新建会话与工作区模式**：对话框可选 `No workspace`（`none`）、`General`（`general`，仅文档/网页与文件读写）或 `Coding`（`coding`，含命令行执行）；选工作区时服务端校验路径，在桌面应用里多一个 `Browse…` 按钮调 `window.albiagent.pickDirectory`（普通浏览器不显示）。侧栏把没有目录的会话归入 `No workspace`，顶栏和 Context 页在空闲时可通过 `WorkspaceDialog` 调 `POST /sessions/:id/workspace` 单向挂载或升级（`none -> general|coding`、`general -> coding`）。有会话在等审批时标签页标题变成 `(n) … needs your answer`；窄屏（≤900px）上侧栏和右侧栏都盖在对话上，同时只开一个。
- `API Keys` 对话框管理加密 vault 与自定义 provider：provider 列表、模型建议和状态全部来自 `GET /secrets`（收到 `snapshot` 或 `secrets_changed` 时重新拉取）。页面上只有掩码提示。新增 provider 只有一个入口 “Add provider”（`AddProviderForm`）：选一个厂商预设（目录来自 `GET /providers/presets`，已经添加的不再出现；表单里是预设的地址和模型，可以改），或者选最后一项 “Custom API (compatible mode)”，那是原来的完整表单（`CustomProviderForm`，选线协议、填端点和兼容开关）。两条路都先 `POST /providers` 存配置（预设只发和预设不同的字段，见 `buildPresetProviderPayload`），再用 `POST /secrets/provider` 存可选的初始密钥（共用 `state/secrets.ts` 的 `addProvider`），密钥失败时 provider 照样留着，不回滚。删除走 `DELETE /providers/:id`。预设的类型在 `wire.ts`（`ProviderPreset`），改了内核的 `presets.go` 要同步。
  - **模型建议以厂商自己的列表为准**：`state/models.ts` 向 `GET /providers/<id>/models` 要厂商当前的模型（内核带密钥去问，面板拿不到密钥），结果缓存一段时间（`state/models.ts` 的 `FRESH_MS`），失败不缓存；缓存按 `liveModelsStamp`（密钥提示和地址）记账，密钥或地址变了就当作过期，不靠谁来通知。模型切换器打开时、Context 页上当前模型没配置窗口大小时才会自动去问；密钥对话框不自动问，不为每个 provider 发请求，只在用户点某个 provider 的 “Test connection” 时才问（`ProviderForm` 调 `loadLiveModels(…, true)`，忽略缓存重问）。这个按钮要已存的密钥，且没有未保存的密钥或地址编辑才能点（`testConnectionBlock`），因为服务端用的是存下的那份。结果在 Model 输入框下面显示（`connectionNote`），并用 `liveModelsAsked` 按 stamp 取：密钥或地址变了，旧结果当没问过。厂商没有模型列表接口时这个测试会失败，不代表对话不能用，按钮的提示里写了这一点。`lib/vault.ts` 的 `modelSuggestions` 在有列表时用它替换自带清单（覆盖值和默认值仍保留），`modelListNote` 给出输入框下的说明，当前模型不在列表里时警告，`activeModelContextWindow` 在配置没写窗口大小时用厂商报的。从 effect 里调 `loadLiveModels` 不会让 effect 依赖缓存（内部用了 `untrack`），否则一次失败会让它反复重试；组件里用 `createMemo` 算出 stamp 再去触发，所以只有“打开、换 provider、密钥或地址变了”才会重新问。
  - `needsUnlock` 为 true（口令 vault 锁定）时新增和删除都禁用；vault 打不开（`error`）时只禁用新增；服务端也会拒绝。
  - provider 带 `problem`（比如 baseURL 过不了检查）时徽标显示不可用，当前 provider 有问题时顶栏的 API Keys 按钮也提醒。
  - Base URL 和 Model 的未保存编辑记在 `drafts.ts`，只提交改过的字段：单独存 key、清除 key 或只改其中一个字段，都不会重发另一个（包括可能被掩码的 Base URL），也不会丢掉没保存的编辑；关掉对话框编辑还在。所有密钥输入框在保存或关闭对话框后清空。
- **右侧栏只读与双模式预览**：`SidePane` 随 `workspaceMode` 切换可见页签（`none` 仅显示 Context，`general` 显示 Files + Context 并在检测到 git 时显示 Changes，`coding` 显示 Changes / Files / Context），不直接修改工作区。`ContextTab` 展示工作区模式与路径、指令文件、已加载的 L0 `Skills` 目录与 token 占用；`FilesTab` 对 Markdown 走 `Markdown.tsx` 渲染、对 HTML 用 `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer" srcdoc=...>` 安全预览并支持 `Preview`/`Source` 切换与 `POST /workspace/open` 在系统浏览器打开，全程依然不碰 `innerHTML`。数据来自 `GET /workspace/*`（`state/workspace.ts`）和快照/`workspace_changed` 事件，晚到的旧响应会被丢弃；一轮结束、写/执行类工具出结果或收到 `snapshot`/`workspace_changed` 时刷新列表，不监听文件系统。侧栏的开合记在 `localStorage`（读写都包了 try/catch），没有记录时按窗口宽度决定；窄屏上它盖在对话上。
- **`@` 和 `/` 只在输入框里处理**：`@文件` 补全后留在消息里原样发出，模型自己用 `read_file` 去读（不附带内容、不改协议）；带空格的路径补全时加引号。`/命令` 在面板里执行，不发给模型；**只有表里的命令才算命令**，`/usr/bin/x 找不到` 这类消息照常发送。菜单打开时 `Enter` 补全，已经完整输入的 `@文件` 或命令则直接发送/执行。`/compact` 与 `/clear` 在空闲时向内核发命令并通过 `history_reset` 同步视图（运行中给出提示）。
- **重试和编辑**：“重试”按钮只在内核说 `canRetry` 时出现（`status: idle` 事件和快照都带这个字段），原样重跑上一轮，不产生新的用户消息。“编辑”只出现在最后一条用户消息上，把文字放回输入框；发送会追加一条**新**消息，之前那一轮留在历史里（内核不回退历史）。
- Biome 也检查 TSX、CSS 和 HTML（含 a11y 规则）。抑制规则要写理由。

## 测试

`test/*.test.ts`：`node --test`，直接运行 TypeScript（Node 的类型剥离，需要 22.18 或更新；所以只能用可擦除语法，相对导入写 `.ts` 后缀）。只测 `state/chat.ts`、`lib/` 与 `desktop.ts`/`api.ts` 里的纯函数，不依赖 DOM，也不需要先 build。组件靠在浏览器里手动验证：`pnpm build` 后在 `runtime/` 下 `go run ./cmd/albiagent --web`，或用 Go 测试里的 `ScriptedProvider` 起一个服务看界面。

## 计划

设置页还没做；布局按这些预留（左侧会话栏、顶栏、主列、底部 dock、右侧栏）。桌面外壳是 `runtime/desktop`（Wails）：它绑定 `PickDirectory`，页面经 `desktop.ts` 包成 `DesktopBridge`，目前只有原生文件夹选择器。Context 页在 `ProviderModelConfig` 配了 `contextWindow` 时显示窗口上限与上下文占用百分比，未配置时只显示已用 token 数。
