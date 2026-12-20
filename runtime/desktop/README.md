# Albiagent Desktop (Wails)

Lightweight Go + system WebView desktop shell for Albiagent that runs the Go runtime in-process and reuses the existing SolidJS panel (`packages/panel`).

## Build & Run

1. Build the Web panel bundle from the repository root:

```bash
pnpm build
```

2. Copy the built single-file panel into `runtime/desktop/frontend/`:

```bash
cp packages/panel/dist/index.html runtime/desktop/frontend/index.html
```

3. Build with Wails v2 from `runtime/desktop/`, with the version named in `go.mod` (an older command line may not work
   with the Go version used here):

```bash
cd runtime/desktop
go run github.com/wailsapp/wails/v2/cmd/wails@$(go list -m -f '{{.Version}}' github.com/wailsapp/wails/v2) build
```

## Packages

`package.ps1` does all of the above on Windows and puts an installer and a zip for amd64 and arm64 into `desktop-dist/`
in the repository root. It needs PowerShell 7 and, for the installers, [NSIS](https://nsis.sourceforge.io):

```powershell
pnpm build
./runtime/desktop/package.ps1 -Version 1.2.0   # -SkipInstaller builds only the zips
```

The release workflow runs the same script for every `v*` tag.

## Notes

- Uses an isolated Go module (`runtime/desktop/go.mod`) so `runtime/` CLI/TUI builds stay free of WebView/GUI dependencies.
- Shares the same vault, `providers.json`, and `sessions/` directory as the Go CLI/TUI.
- The panel loads from Wails' fixed origin (preserving `localStorage` without persisting ports) and connects to the in-process loopback server over exact-origin CORS + `X-Albiagent-Token`.
