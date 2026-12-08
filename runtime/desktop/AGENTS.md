# Albiagent Desktop (Wails, `runtime/desktop/`)

Go + 系统 WebView 的桌面壳：进程内跑 Go 内核（和 `--web` 同一套 `internal/server`），窗口里显示 `packages/panel` 的单文件面板。目的是比自带浏览器引擎的外壳省常驻内存。构建和运行步骤见 [README.md](README.md)，这里不重复。

它是**独立 Go 模块**（`go.mod` 用 `replace` 指回上级 `runtime`）：这样 `runtime/` 的 CLI 和 TUI 不会带上 WebView 依赖。副作用是 `runtime/` 下的 `go vet ./...` / `go test ./...` 不包含它，CI 为它单独跑一步（只在 Windows 上，其他平台构建 Wails 要 CGO 和 WebKit）。

## 文件

| 文件          | 内容                                                                                                      |
| ------------- | --------------------------------------------------------------------------------------------------------- |
| `main.go`     | Wails 选项：窗口、单实例锁、禁用 WebView 外部拖放、把 `panelMiddleware` 挂到资源服务器上                  |
| `app.go`      | 内核启动与关闭、给页面的三个绑定（`GetBootstrap`、`PickDirectory`、`OpenExternal`）、启动时选工作区       |
| `app_test.go` | 绑定 URL 校验、未就绪状态、工作区回退与 `startup`/`shutdown` 生命周期并发测试                             |
| `csp.go`      | 提供页面时改写面板的 CSP（见下），以及“等内核就绪”                                                        |
| `csp_test.go` | 改写、中间件和启动时序的测试；`TestWidenPanelCSPOnBuiltPanel` 用构建出的面板，没构建会跳过，CI 里不会跳过 |

服务端的 CORS 在 `runtime/internal/server`（`PanelServerOptions.AllowedOrigins`），测试在那里的 `cors_test.go`。

## 不变量（改动时别破坏）

- **页面和内核不同源**：页面来自 Wails（Windows 是 `http://wails.localhost`，macOS 和 Linux 是 `wails://wails`），API 在 `127.0.0.1:<每次不同的端口>`。`app.go` 的 `wailsAllowedOrigins` 就是这两个来源，精确匹配；它们取自 Wails 源码里各平台的 `startURL`，升级 Wails 时核对。Host 和 token 校验不因此放宽：CORS 只决定页面读不读得到响应。
- **面板的 CSP 在 `csp.go` 里按次改写，不在面板里放宽**：只给 `connect-src` 加本次启动的 API 来源，别的指令都不动。不要写成 `http://127.0.0.1:*`（页面就能连本机所有服务），也不要为了省事去改 `packages/panel/index.html`（浏览器和桌面壳用的是同一份）。面板的策略换了写法，`widenPanelCSP` 会报错而不是原样放行，页面也不会被提供。
- **`script-src` 不用动**：Wails 把 `/wails/runtime.js` 和 `/wails/ipc.js`（`window.go` 和所有绑定由它们创建）作为 `<script src>` 插在 `<head>` 的最前面，早于面板的 CSP `<meta>`，而 `<meta>` 策略只约束它后面的内容。如果升级 Wails 后这些脚本落到了 `<meta>` 之后，页面会悄悄变成没有绑定的普通网页，这时 `script-src` 才需要加 `'self'`。
- **要端口的地方先等内核**：Windows 上 Wails 在单独的 goroutine 里调 `OnStartup`，同时 WebView 已经在加载页面。所以 `panelMiddleware` 和 `GetBootstrap` 都先 `waitReady`，等 `startKernel` 返回（成功或失败）或 `shutdown` 取消；`ctx`、生命周期状态和内核句柄统一由 `a.mu` 保护。改成不等，页面会在没有端口时被提供，或拿到空的 bootstrap。
- **窗口与链接隔离**：`main.go` 通过 `DragAndDrop.DisableWebViewDrop` 禁用外部拖放导航；外部链接只放行带非空 host 的 `http`/`https` 与非空 `mailto`，由面板守卫（同时拦截 `click` 与中键 `auxclick`、屏蔽同源及不安全协议）与 Go `OpenExternal` 各检查一次。
- **和 CLI、TUI 共用数据**：vault、`providers.json` 和 `sessions/` 用 `fsutil` 的默认目录。启动时用最近一个还能用的会话的工作区；若该会话处于无工作区模式或没有可用会话，则以 `none` 模式（不挂载目录）启动，不回落到主目录。
- **`frontend/` 里只提交 `.gitkeep`**：`index.html` 是构建时从 `packages/panel/dist` 拷来的，Wails 生成的 `wailsjs/` 和 `build/bin/` 都被忽略。

## 测试

```bash
# 在 runtime/desktop 下；要先 pnpm build，否则用真面板的那个测试会跳过
go vet ./...
go test ./...
```
