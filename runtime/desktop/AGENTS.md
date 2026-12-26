# Albiagent Desktop (Wails, `runtime/desktop/`)

Go + 系统 WebView 的桌面壳：进程内跑 Go 内核（和 `--web` 同一套 `internal/server`），窗口里显示 `packages/panel` 的单文件面板。目的是比自带浏览器引擎的外壳省常驻内存。构建和运行步骤见 [README.md](README.md)，这里不重复。

它是**独立 Go 模块**（`go.mod` 用 `replace` 指回上级 `runtime`）：这样 `runtime/` 的 CLI 和 TUI 不会带上 WebView 依赖。副作用是 `runtime/` 下的 `go vet ./...` / `go test ./...` 不包含它，CI 为它单独开一个任务（只在 Windows 上，其他平台构建 Wails 要 CGO 和 WebKit）：vet、test，再真打一次包。

## 文件

| 文件          | 内容                                                                                                                                                                                |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `main.go`     | Wails 选项：窗口、单实例锁、禁用 WebView 外部拖放、把 `panelMiddleware` 挂到资源服务器上                                                                                            |
| `app.go`      | 内核启动与关闭、给页面的三个绑定（`GetBootstrap`、`PickDirectory`、`OpenExternal`）、启动时选工作区                                                                                 |
| `app_test.go` | 绑定 URL 校验、未就绪状态、工作区回退与 `startup`/`shutdown` 生命周期并发测试                                                                                                       |
| `csp.go`      | 提供页面时改写面板的 CSP（见下），以及“等内核就绪”                                                                                                                                  |
| `csp_test.go` | 改写、中间件和启动时序的测试；`TestWidenPanelCSPOnBuiltPanel` 用构建出的面板，没构建会跳过，CI 里不会跳过                                                                           |
| `package.ps1` | 打包脚本：发布工作流、CI 和本机用的是同一份（见「打包」）                                                                                                                           |
| `wails.json`  | 应用信息。`productVersion` 是占位，`package.ps1` 构建时临时写入版本，结束后还原                                                                                                     |
| `build/`      | 图标（`appicon.svg` 是源文件，`appicon.png` 由它渲染）、exe 的文件属性（`windows/info.json`）、安装脚本（`windows/installer/project.nsi`）。其余由 Wails 按自带模板生成，git 已忽略 |

服务端的 CORS 在 `runtime/internal/server`（`PanelServerOptions.AllowedOrigins`），测试在那里的 `cors_test.go`。

## 不变量（改动时别破坏）

- **页面和内核不同源**：页面来自 Wails（Windows 是 `http://wails.localhost`，macOS 和 Linux 是 `wails://wails`），API 在 `127.0.0.1:<每次不同的端口>`。`app.go` 的 `wailsAllowedOrigins` 就是这两个来源，精确匹配；它们取自 Wails 源码里各平台的 `startURL`，升级 Wails 时核对。Host 和 token 校验不因此放宽：CORS 只决定页面读不读得到响应。
- **面板的 CSP 在 `csp.go` 里按次改写，不在面板里放宽**：只给 `connect-src` 加本次启动的 API 来源，别的指令都不动。不要写成 `http://127.0.0.1:*`（页面就能连本机所有服务），也不要为了省事去改 `packages/panel/index.html`（浏览器和桌面壳用的是同一份）。面板的策略换了写法，`widenPanelCSP` 会报错而不是原样放行，页面也不会被提供。
- **`script-src` 不用动**：Wails 把 `/wails/runtime.js` 和 `/wails/ipc.js`（`window.go` 和所有绑定由它们创建）作为 `<script src>` 插在 `<head>` 的最前面，早于面板的 CSP `<meta>`，而 `<meta>` 策略只约束它后面的内容。如果升级 Wails 后这些脚本落到了 `<meta>` 之后，页面会悄悄变成没有绑定的普通网页，这时 `script-src` 才需要加 `'self'`。
- **要端口的地方先等内核**：Windows 上 Wails 在单独的 goroutine 里调 `OnStartup`，同时 WebView 已经在加载页面。所以 `panelMiddleware` 和 `GetBootstrap` 都先 `waitReady`，等 `startKernel` 返回（成功或失败）或 `shutdown` 取消；`ctx`、生命周期状态和内核句柄统一由 `a.mu` 保护。改成不等，页面会在没有端口时被提供，或拿到空的 bootstrap。
- **窗口与链接隔离**：`main.go` 通过 `DragAndDrop.DisableWebViewDrop` 禁用外部拖放导航；外部链接只放行带非空 host 的 `http`/`https` 与非空 `mailto`，由面板守卫（同时拦截 `click` 与中键 `auxclick`、屏蔽同源及不安全协议）与 Go `OpenExternal` 各检查一次。
- **和 CLI、TUI 共用数据**：vault、`providers.json` 和 `sessions/` 用 `fsutil` 的默认目录。启动时用最近一个还能用的会话的工作区（它有几个目录就用几个，缺一个就算不能用）；若该会话处于无工作区模式或没有可用会话，则以 `none` 模式（不挂载目录）启动，不回落到主目录。
- **`frontend/` 里只提交 `.gitkeep`**：`index.html` 是构建时从 `packages/panel/dist` 拷来的，`wails.json` 把 `wailsjsdir` 指到已被忽略的 `build/bin/wailsjs`，避免 `//go:embed all:frontend` 把面板不用的 `wailsjs/` 打进二进制。
- **exe 在所有包、所有版本里都叫 `albiagent-desktop.exe`**：没有设 `WebviewUserDataPath` 时，WebView2 的数据目录是 `%APPDATA%\<exe 文件名>`，面板的 `localStorage`（主题、侧栏等）就在里面。文件名带上版本，每次升级都会丢掉这些设置。版本只写在 zip 和安装包的文件名里。

## 打包

```bash
# 在仓库根目录，Windows，PowerShell 7；产物在 desktop-dist/（git 已忽略）
pnpm build
pwsh runtime/desktop/package.ps1 -Version 1.2.0    # 要装 NSIS；没有就加 -SkipInstaller，只出 zip
```

只发布 Windows（amd64 和 arm64，都在一台机器上编，不用 CGO）。没有签名，SmartScreen 会拦。

- **Wails 命令行的版本取自 `go.mod`**：脚本用 `go run …/cmd/wails@<go.mod 里的版本>`，不用本机装的 `wails`，所以升级只改一处。
- **版本号有两份**：exe 的文件属性和安装包只能放数字（`1.2.0`），程序自己带完整的（`1.2.0-rc.1`，`-X main.version=…`，写进请求的 User-Agent）。
- **`info.json` 里的 `FileVersion` 与 `fixed.product_version` 不能删**：Wails 的模板缺这两项——少了 `FileVersion`，.NET 和 PowerShell 会把产品名、公司这些文字全读成空的；少了 `fixed.product_version`，固定版本信息里的产品版本会一直是 `0.0.0.0`。
- **安装包按用户装，不要管理员权限**：装到 `%LOCALAPPDATA%\Programs`，注册在 HKCU。升级时装到上次的位置（`InstallLocation`）；安装和卸载都会同时检查 Wails 单实例互斥量（与 `main.go` 的 `UniqueId` 对应）和目标 exe 文件锁，任一路径有 Albiagent 运行都先要求关掉。卸载信息与 `EstimatedSize` 直接在 `project.nsi` 里按装入的文件单独计算，不用 `wails.writeUninstaller` 对整个 `$INSTDIR` 做递归统计。
- **装完要让资源管理器刷新图标**：它按路径缓存图标，升级又装回同一个路径，不通知就一直显示旧版的图标。`project.nsi` 在安装的最后发 `SHCNE_ASSOCCHANGED`；只对装入的文件发 `SHCNE_UPDATEITEM` 不起作用（试过）。
- **卸载只删自己装的文件**：不用 Wails 模板里的 `RMDir /r $INSTDIR`，目录是用户选的，里面可能有别的东西。只有 `$INSTDIR` 与注册表 `InstallLocation` 一致（或无记录）时才清理快捷方式、注册表项与 WebView2 目录（对 WebView2 子进程退出延迟做短暂重试）；升级换过目录遗留的旧卸载器只清自身目录。`%APPDATA%\albiagent`（vault、会话）和命令行共用，卸载时保留。
- **找不到 `makensis` 时 Wails 只警告，退出码仍是 0**：所以脚本一开始就检查它。GitHub 的 `windows-latest` 镜像没有 NSIS，工作流因此用 `windows-2022`。
- **升级 Wails 时**：除了上面不变量里的来源和脚本注入位置，还要核对 `single_instance.go` 的互斥量命名规则，并把 `project.nsi` 和 `info.json` 同新版模板比一遍（Wails 模块的 `pkg/buildassets/build/windows/`），再打开打出来的程序看一眼。

## 测试

```bash
# 在 runtime/desktop 下；要先 pnpm build，否则用真面板的那个测试会跳过
go vet ./...
go test ./...
```
