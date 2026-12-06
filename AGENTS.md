# AGENTS.md

Albiagent 是一个与厂商无关的编码 Agent：无头内核（Session）+ GUI 面板。内核是 Go（`runtime/`），面板是 TypeScript（`packages/panel`，Vite + SolidJS），pnpm workspace 里只有面板。

本文件只给全局地图和规则。**改某一部分之前，先读它目录下的 `AGENTS.md`**，那里有它的模块划分、不变量和测试方式。

## 地图

| 路径              | 职责                                                                                                                                                                                                | 细节                                                   |
| ----------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| `runtime`         | Go Agent 运行时：加密凭据库（`vault`）、会话持久化（`store`）、Provider 适配器、Agent 循环与工具（`core`、`tools`）、面板服务（`server`）、终端界面（`tui`）、`albiagent` 命令行（`cmd/albiagent`） | [runtime/AGENTS.md](runtime/AGENTS.md)                 |
| `runtime/desktop` | Wails v2 桌面壳：进程内跑内核，在窗口里显示面板，原生文件夹选择器；独立 Go 模块                                                                                                                     | [runtime/desktop/AGENTS.md](runtime/desktop/AGENTS.md) |
| `packages/panel`  | GUI 面板（Vite + SolidJS），构建成单个 `index.html`，由内核提供                                                                                                                                     | [packages/panel/AGENTS.md](packages/panel/AGENTS.md)   |

依赖方向：内核不知道面板的源码，只把构建好的 `packages/panel/dist/index.html` 当文件读（`//go:embed` 或开发时的回落路径，见 `runtime/internal/server/panel_embed.go`）。面板不导入任何内核代码：它和内核之间只有 HTTP/SSE 协议，面板一侧的类型声明在 `packages/panel/src/wire.ts`，内核一侧在 `runtime/internal/types`、`runtime/internal/core` 和 `runtime/internal/server`。改协议要两边一起改。

## 命令

```bash
pnpm install          # Node 版本见 package.json 的 engines，pnpm 版本见 packageManager
pnpm build            # 面板：tsc 类型检查，再 Vite 构建
pnpm test             # 面板的 node:test（直接跑源码）
pnpm lint             # Biome：lint + 格式 + import 排序（只管面板和仓库里的 JSON/MD/YAML）
pnpm lint:fix         # 自动修复能修的部分

cd runtime
go vet ./...          # Go 的静态检查和测试命令见 runtime/AGENTS.md
go test ./...
go run ./cmd/albiagent --help
```

完成任何改动前，这些必须通过：`pnpm lint && pnpm build && pnpm test`；改了 `runtime/` 还要在那里跑 `gofmt -l .`（应该没有输出）、`go vet ./...`、`golangci-lint run ./...`、`go test ./...`，改了 `runtime/desktop` 再在那里跑一遍 vet 和 test。CI（`.github/workflows/ci.yml`）跑这些，Go 的命令和平台见 [runtime/AGENTS.md](runtime/AGENTS.md)。

## 配置在哪

| 关心什么                        | 看哪个文件                                                                |
| ------------------------------- | ------------------------------------------------------------------------- |
| 面板的 TS 编译选项（strict 等） | `packages/panel/tsconfig.json`                                            |
| Lint / 格式规则                 | `biome.json`                                                              |
| CI                              | `.github/workflows/ci.yml`                                                |
| 发布                            | `.goreleaser.yaml`、`.github/workflows/release.yml`，见 runtime/AGENTS.md |
| API 凭据                        | 加密 vault，见 `runtime/internal/vault`；CLI 和面板服务不从环境变量读凭据 |
| Go 版本与依赖                   | `runtime/go.mod`（桌面壳是 `runtime/desktop/go.mod`）                     |
| 换行符                          | `.gitattributes` 强制 LF                                                  |

## 规则

- 面板的 TS 源码里相对导入要写 `.ts` / `.tsx` 后缀（`./types.ts`），只用可擦除语法（Node 的类型剥离要直接跑测试）。
- 不要提交密钥；不要让代码读取 `.env`；凭据只能来自 vault，不要加环境变量回退。
- 需要真实 API 的检查不进 `pnpm test`、`go test` 和 CI。
- 抑制 lint 规则时用 `// biome-ignore <rule>: <理由>`，理由必填。
- 文档写“去哪里看”，不抄具体的值（版本号、CLI 参数、模型名）：那些以源码为准，抄过来就会过时。
