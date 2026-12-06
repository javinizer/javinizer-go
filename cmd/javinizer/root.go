package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/actress"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/api"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/app"
	configcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/config"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/dump"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/genre"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/history"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/info"
	initcmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/init"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/logs"
	profilecmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/profile"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/sort"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/tag"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/token"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/tui"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/update"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/upgrade"
	versioncmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/version"
	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/word"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	_ "github.com/javinizer/javinizer-go/internal/config/migrations"
	"github.com/javinizer/javinizer-go/internal/desktop"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/version"
)

var (
	cfgFile           string
	verboseFlag       bool
	originalLogOutput string
	currentCmd        *cobra.Command
	applyUmaskFn      = applyUmask
)

// rootCmd represents the base command
var rootCmd = &cobra.Command{
	Use:     "javinizer",
	Short:   "Javinizer - JAV metadata scraper and organizer",
	Long:    `A metadata scraper and file organizer for Japanese Adult Videos (JAV)`,
	Version: version.Short(),
}

// initDesktopDefault wires no-arg → GUI for desktop builds only. In CLI builds
// (BuildDesktop="0") rootCmd keeps no Run, so no-args prints help as before.
func initDesktopDefault() {
	if !desktop.IsDesktopBuild() {
		return
	}
	rootCmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		return desktop.Run(desktop.Options{ConfigFile: cfgFile})
	}
}

// disableMousetrapForDesktopBuild clears cobra's mousetrap help text for
// desktop builds so double-click launches open the GUI instead of showing
// cobra's "This is a command line tool..." dialog and exiting. Extracted from
// init() so it can be tested: init() runs before any test can toggle
// BuildDesktop, so the body would otherwise be unreachable in coverage.
func disableMousetrapForDesktopBuild() {
	if !desktop.IsDesktopBuild() {
		return
	}
	cobra.MousetrapHelpText = ""
}

// cleanupStaleWindowsOldExe removes a leftover <exe>.old from a prior
// interrupted desktop self-upgrade (Windows can't overwrite a running exe).
// The Windows implementation lives in cleanup_windows.go; on other platforms
// it is a no-op (cleanup_unix.go).

func init() {
	disableMousetrapForDesktopBuild()
	// Customize version template
	rootCmd.SetVersionTemplate(version.Info() + "\n")

	// Global flags
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "configs/config.yaml", "config file path")
	rootCmd.SilenceErrors = true
	rootCmd.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "enable debug logging")

	// Desktop builds (injected via -X internal/desktop.BuildDesktop=1) run with
	// a portable user-data dir so config/db/logs land in a writable,
	// CWD-independent location regardless of how the app was launched
	// (Finder/Explorer set CWD to "/" or the bundle dir). This must run before
	// config init so ApplyEnvironmentOverrides picks the portable paths up.
	rootCmd.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		if desktop.IsDesktopBuild() {
			cleanupStaleWindowsOldExe()
			configFlagChanged := cmd.Flags().Changed("config")
			envConfig := os.Getenv("JAVINIZER_CONFIG")
			if !configFlagChanged && envConfig != "" && (cfgFile == "" || cfgFile == "configs/config.yaml") {
				cfgFile = envConfig
			} else if !configFlagChanged && (cfgFile == "" || cfgFile == "configs/config.yaml") {
				if err := desktop.SetupPortableEnv(); err != nil {
					_, _ = fmt.Fprintf(os.Stderr, "desktop: %v\n", err)
				}
				cfgFile = desktop.DefaultConfigPath()
			}
			_ = cmd.Flags().Set("config", cfgFile)
		}
		if shouldSkipConfigInit(cmd) {
			return
		}
		currentCmd = cmd
		initConfig()
	}

	// Add all subcommands
	rootCmd.AddCommand(
		actress.NewCommand(),
		api.NewCommand(),
		app.NewCommand(),
		configcmd.NewCommand(),
		dump.NewCommand(),
		genre.NewCommand(),
		history.NewCommand(),
		info.NewCommand(),
		initcmd.NewCommand(),
		logs.NewCommand(),
		profilecmd.NewCommand(),
		scrape.NewCommand(),
		sort.NewCommand(),
		token.NewCommand(),
		tag.NewCommand(),
		tui.NewCommand(),
		update.NewCommand(),
		upgrade.NewCommand(),
		word.NewCommand(),
		versioncmd.NewCommand(),
	)

	initDesktopDefault()
}

func shouldSkipConfigInit(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}

	// Built-in/help/version paths should not require config or logger setup.
	// `upgrade` also runs without config: it only talks to GitHub and replaces
	// the binary, and forcing config init would create a config file as a side
	// effect of a self-update.
	// `app` on a non-desktop build always errors (the desktop runner is a
	// build-tagged stub), so initConfig would create config/DB/log files before
	// the command fails — the same side-effect concern as `upgrade`.
	if cmd.Name() == "version" || cmd.Name() == "help" || cmd.Name() == "completion" || cmd.Name() == "upgrade" {
		return true
	}
	if cmd.Name() == "app" && !desktop.IsDesktopBuild() {
		return true
	}

	// `javinizer --version` should stay lightweight and side-effect free.
	versionFlag := cmd.Flags().Lookup("version")
	if versionFlag != nil && versionFlag.Changed {
		return true
	}
	// `javinizer scrape --output json` handles config init itself so it can
	// emit JSON error envelopes instead of os.Exit(1) on config failures.
	if cmd.Name() == "scrape" {
		if outputFlag := cmd.Flags().Lookup("output"); outputFlag != nil && outputFlag.Changed && outputFlag.Value.String() == "json" {
			return true
		}
	}
	return false
}

// isTUICommand reports whether cmd (or any ancestor) is the tui subcommand.
// Used to suppress stdout logging during initial setup so startup messages don't
// leak to the terminal before the TUI's AltScreen activates.
func isTUICommand(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Name() == "tui" {
			return true
		}
	}
	return false
}

func isConfigMigrateCommand(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Name() == "migrate" && cmd.Parent() != nil && cmd.Parent().Name() == "config"
}

// Execute runs the root command
func Execute() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return rootCmd.ExecuteContext(ctx)
}

// exitOnStartupError reports a failed CLI initialization stage before exiting.
func exitOnStartupError(stage string, err error) {
	if err != nil {
		writeCrashLog(fmt.Sprintf("Failed to %s: %v", stage, err))
		osExit(1)
	}
}

// initConfig reads in config file and ENV variables
func initConfig() {
	cfgFile = commandutil.ResolveConfigFile(currentCmd, cfgFile)

	if isConfigMigrateCommand(currentCmd) {
		if _, err := os.Stat(cfgFile); os.IsNotExist(err) {
			return
		}
		preCfg, err := config.Load(cfgFile)
		if err != nil {
			exitOnStartupError("load config", err)
			return
		}
		if preCfg.ConfigVersion < config.CurrentConfigVersion {
			return
		}
	}

	cfg, err := config.LoadOrCreate(cfgFile)
	exitOnStartupError("load config", err)
	originalLogOutput = cfg.Logging.Output

	// Apply environment variable overrides FIRST (UMASK, JAVINIZER_LOG_DIR, etc.)
	config.ApplyEnvironmentOverrides(cfg)
	_, err = config.Prepare(cfg)
	exitOnStartupError("apply environment overrides", err)

	// Apply umask AFTER env overrides, BEFORE creating log files
	umaskUnsupported := false
	if cfg.System.Umask != "" {
		umaskValue, err := strconv.ParseUint(cfg.System.Umask, 8, 32)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Invalid umask value '%s': %v\n", cfg.System.Umask, err)
		} else if _, applied := applyUmaskFn(int(umaskValue)); applied {
			config.StoreUmask(int(umaskValue))
		} else {
			umaskUnsupported = true
		}
	}

	// Initialize logger
	logCfg := &logging.Config{
		Level:      cfg.Logging.Level,
		Format:     cfg.Logging.Format,
		Output:     cfg.Logging.Output,
		MaxSizeMB:  cfg.Logging.MaxSizeMB,
		MaxBackups: cfg.Logging.MaxBackups,
		MaxAgeDays: cfg.Logging.MaxAgeDays,
		Compress:   cfg.Logging.Compress,
	}

	// Override level to debug if --verbose flag is set
	if verboseFlag {
		logCfg.Level = "debug"
	}

	// For the TUI subcommand, strip stdout/stderr from the FIRST logger so startup
	// messages (e.g. "Log file: ...") don't leak to the terminal before AltScreen
	// activates. Only logCfg.Output is modified; cfg.Logging.Output is left intact
	// so the JAVINIZER_LOG_DIR relocation check below still compares correctly.
	// When the config has no file target at all (e.g. pure "stdout"), the fallback
	// path honors JAVINIZER_LOG_DIR so logs still land in the env-configured dir.
	// The TUI's run() reinitializes the logger via configureTUILogging afterwards.
	if isTUICommand(currentCmd) {
		defaultTUILog := "data/logs/javinizer-tui.log"
		if len(logging.GetFileOutputs(logCfg.Output)) == 0 {
			if envLogDir := os.Getenv("JAVINIZER_LOG_DIR"); envLogDir != "" {
				defaultTUILog = filepath.Join(envLogDir, "javinizer-tui.log")
			}
		}
		logCfg.Output = logging.FileOnlyOutput(logCfg.Output, defaultTUILog)
	}
	actualLogOutput := logCfg.Output

	exitOnStartupError("initialize logger", logging.InitLogger(logCfg))
	log.SetOutput(logging.ErrorOutputWriter())

	// Log file output location (INFO level for visibility). Use the actual logger
	// output (which for the TUI is the stripped/relocated file-only path) rather than
	// the original cfg.Logging.Output, so the reported path matches what is written.
	if logPaths := logging.GetFileOutputs(actualLogOutput); len(logPaths) > 0 {
		for _, path := range logPaths {
			absPath, err := filepath.Abs(path)
			if err != nil {
				absPath = path
			}
			logging.Infof("Log file: %s", absPath)
		}
	}

	logging.Debugf("Loaded configuration from: %s", cfgFile)
	if umaskUnsupported {
		logging.Debug("Umask not supported on this platform")
	}

	// Log environment variable overrides
	if os.Getenv("LOG_LEVEL") != "" {
		logging.Debugf("Log level overridden by LOG_LEVEL: %s", cfg.Logging.Level)
	}
	if os.Getenv("JAVINIZER_DB") != "" {
		logging.Debugf("Database DSN overridden by JAVINIZER_DB: %s", cfg.Database.DSN)
	}
	if envLogDir := os.Getenv("JAVINIZER_LOG_DIR"); envLogDir != "" {
		if cfg.Logging.Output != originalLogOutput {
			logging.Debugf("Log file outputs relocated by JAVINIZER_LOG_DIR=%s: %s", envLogDir, cfg.Logging.Output)
		} else {
			logging.Debugf("JAVINIZER_LOG_DIR=%s set, but logging.output has no file target; output remains: %s", envLogDir, cfg.Logging.Output)
		}
	}
	if os.Getenv("JAVINIZER_HOME") != "" {
		logging.Debugf("JAVINIZER_HOME is set to: %s (reserved for future use)", os.Getenv("JAVINIZER_HOME"))
	}

	// Validate proxy configuration
	if cfg.Scrapers.Proxy.Enabled {
		resolvedScraperProxy := models.ResolveGlobalProxy(cfg.Scrapers.Proxy)
		if resolvedScraperProxy.URL == "" {
			logging.Warn("Scraper proxy is enabled but resolved profile URL is empty, disabling proxy")
			cfg.Scrapers.Proxy.Enabled = false
		} else {
			logging.Infof("Scraper proxy enabled: %s", sanitizeProxyURL(resolvedScraperProxy.URL))
		}
	}

	if cfg.Output.Download.DownloadProxy.Enabled {
		resolvedDownloadProxy := models.ResolveScraperProxy(cfg.Scrapers.Proxy, &cfg.Output.Download.DownloadProxy)
		if resolvedDownloadProxy.URL == "" {
			logging.Warn("Download proxy is enabled but resolved profile URL is empty, disabling proxy")
			cfg.Output.Download.DownloadProxy.Enabled = false
		} else {
			logging.Infof("Download proxy enabled: %s", sanitizeProxyURL(resolvedDownloadProxy.URL))
		}
	}
}

func sanitizeProxyURL(raw string) string {
	sanitized := raw
	if u, err := url.Parse(sanitized); err == nil && u.User != nil {
		u.User = url.User("[REDACTED]")
		sanitized = u.String()
	}
	return sanitized
}
