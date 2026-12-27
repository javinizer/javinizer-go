//go:build desktop

package desktop

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/updater"
	"github.com/javinizer/javinizer-go/internal/version"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Run starts the embedded API server (REST + Web UI) on a free localhost port and opens a native desktop window that loads it.
func Run(opts Options) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := StartServer(ctx, opts.ConfigFile)
	if err != nil {
		return err
	}
	logging.Infof("desktop: API server ready at %s", srv.BaseURL())

	defer func() { _ = srv.Shutdown() }()

	relauncher := &wailsRelauncher{}
	bundleUpdater := updater.NewEngine(
		newBundleSwapper(),
		version.Short(),
		updater.WithRelauncher(relauncher),
	)
	srv.Deps().CoreDeps.SetBundleUpdater(bundleUpdater)

	state, _ := LoadWindowState()
	width, height := 1280, 800
	startState := options.Normal
	if state.Width > 0 && state.Height > 0 {
		width, height = state.Width, state.Height
	}
	if state.Maximised {
		startState = options.Maximised
	}

	dialogs := &wailsFileDialogs{}

	runErr := wails.Run(&options.App{
		Title:                    "Javinizer",
		Width:                    width,
		Height:                   height,
		MinWidth:                 900,
		MinHeight:                600,
		BackgroundColour:         options.NewRGB(245, 245, 247),
		AssetServer:              &assetserver.Options{Handler: newReverseProxyHandler(srv.BaseURL(), dialogs.ChooseSavePath, dialogs.ChooseDumpPath)},
		LogLevel:                 logger.INFO,
		LogLevelProduction:       logger.WARNING,
		EnableDefaultContextMenu: true,
		WindowStartState:         startState,
		OnStartup: func(wctx context.Context) {
			relauncher.setContext(wctx)
			dialogs.setContext(wctx)
		},
		OnBeforeClose: func(wctx context.Context) bool {
			w, h := wailsruntime.WindowGetSize(wctx)
			if err := SaveWindowState(WindowState{
				Width:     w,
				Height:    h,
				Maximised: wailsruntime.WindowIsMaximised(wctx),
			}); err != nil {
				logging.Errorf("desktop: failed to save window state: %v", err)
			}
			return false
		},
		OnShutdown: func(_ context.Context) {
			_ = srv.Shutdown()
		},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarDefault(),
			About: &mac.AboutInfo{
				Title:   "Javinizer",
				Message: "JAV metadata scraper and organizer\nhttps://github.com/javinizer/javinizer-go",
			},
		},
		Windows: &windows.Options{
			Theme: windows.SystemDefault,
		},
		Linux: &linux.Options{
			ProgramName: "Javinizer",
		},
	})

	// Release the port and database before the new version starts and needs them.
	_ = srv.Shutdown()
	if err := bundleUpdater.StartInstalledUpdate(); err != nil {
		logging.Errorf("desktop: update installed but the new version did not start: %v", err)
	}
	return runErr
}
