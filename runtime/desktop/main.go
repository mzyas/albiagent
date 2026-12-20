package main

import (
	"embed"
	"log"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend
var assets embed.FS

// version is "dev" for a plain build. package.ps1 sets it with -ldflags "-X main.version=<version>".
var version = "dev"

func main() {
	// Every request to a model provider names this build in its User-Agent, as the command line does.
	provider.SetAgentVersion(version)

	app := NewApp()

	err := wails.Run(&options.App{
		Title:     "Albiagent",
		Width:     1280,
		Height:    840,
		MinWidth:  900,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets:     assets,
			Middleware: app.panelMiddleware,
		},
		DragAndDrop: &options.DragAndDrop{
			DisableWebViewDrop: true,
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "com.mzyas.albiagent.desktop",
			OnSecondInstanceLaunch: func(_ options.SecondInstanceData) {
				app.focusWindow()
			},
		},
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		Bind:       []any{app},
	})
	if err != nil {
		log.Fatal(err)
	}
}
