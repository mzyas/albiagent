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

3. Build or run with Wails v2 from `runtime/desktop/`:

```bash
cd runtime/desktop
wails build
```

## Notes

- Uses an isolated Go module (`runtime/desktop/go.mod`) so `runtime/` CLI/TUI builds stay free of WebView/GUI dependencies.
- Shares the same vault, `providers.json`, and `sessions/` directory as the Go CLI/TUI.
- The panel loads from Wails' fixed origin (preserving `localStorage` without persisting ports) and connects to the in-process loopback server over exact-origin CORS + `X-Albiagent-Token`.
