package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	tuicmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/tui"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/desktop"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/version"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func saveRootState(t *testing.T) {
	t.Helper()
	oldFile, oldVerbose, oldOutput, oldCmd := cfgFile, verboseFlag, originalLogOutput, currentCmd
	t.Cleanup(func() {
		cfgFile, verboseFlag, originalLogOutput, currentCmd = oldFile, oldVerbose, oldOutput, oldCmd
		logging.CloseLogger()
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})
}

func saveTestConfig(t *testing.T, name string, mutate func(*config.Config, string)) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		logging.CloseLogger()
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})
	path := filepath.Join(dir, name)
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN, cfg.Logging.Output = filepath.Join(dir, "test.db"), filepath.Join(dir, "logs")
	if mutate != nil {
		mutate(cfg, dir)
	}
	require.NoError(t, config.Save(cfg, path))
	return path, dir
}

func captureStdio(t *testing.T, fn func()) (string, string) {
	t.Helper()
	rOut, wOut, err := os.Pipe()
	require.NoError(t, err)
	rErr, wErr, err := os.Pipe()
	require.NoError(t, err)
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = wOut, wErr
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()
	fn()
	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = origOut, origErr
	outB, e1 := io.ReadAll(rOut)
	errB, e2 := io.ReadAll(rErr)
	_ = rOut.Close()
	_ = rErr.Close()
	require.NoError(t, e1)
	require.NoError(t, e2)
	return string(outB), string(errB)
}

func isIsolatedRootEnvKey(key string) bool {
	u := strings.ToUpper(key)
	for _, p := range []string{"JAVINIZER_", "TRANSLATION_", "METADATA_TRANSLATION_", "OPENAI_", "DEEPL_", "GOOGLE_", "ANTHROPIC_"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return u == "LOG_LEVEL" || u == "UMASK"
}

func TestRootCommandStructureAndFlags(t *testing.T) {
	assert.Equal(t, []string{"javinizer", "Javinizer - JAV metadata scraper and organizer", "A metadata scraper and file organizer for Japanese Adult Videos (JAV)", version.Short()}, []string{rootCmd.Use, rootCmd.Short, rootCmd.Long, rootCmd.Version})
	assert.True(t, rootCmd.SilenceErrors)
	assert.NotNil(t, Execute)
	names, custom := map[string]bool{}, 0
	for _, cmd := range rootCmd.Commands() {
		names[cmd.Name()] = true
		if cmd.Name() != "help" && cmd.Name() != "completion" {
			custom++
		}
		if cmd.Name() == "info" {
			assert.NotNil(t, cmd.InheritedFlags().Lookup("config"))
			assert.NotNil(t, cmd.InheritedFlags().Lookup("verbose"))
		}
	}
	assert.GreaterOrEqual(t, custom, 11)
	for _, w := range []string{"actress", "web", "app", "genre", "history", "info", "init", "logs", "profile", "scrape", "sort", "tag", "tui", "update", "upgrade", "version"} {
		assert.True(t, names[w], "missing %s", w)
	}
	assert.NotEmpty(t, version.Short())
	for _, w := range []string{"javinizer", "commit:", "built:", "go:"} {
		assert.Contains(t, version.Info(), w)
	}
	cf, vf := rootCmd.PersistentFlags().Lookup("config"), rootCmd.PersistentFlags().Lookup("verbose")
	require.NotNil(t, cf)
	require.NotNil(t, vf)
	assert.Equal(t, []string{"configs/config.yaml", "config file path", "false", "enable debug logging", "v"}, []string{cf.DefValue, cf.Usage, vf.DefValue, vf.Usage, vf.Shorthand})
}

func TestShouldSkipConfigInit(t *testing.T) {
	assert.False(t, shouldSkipConfigInit(nil))
	for _, name := range []string{"version", "help", "completion", "upgrade"} {
		assert.True(t, shouldSkipConfigInit(&cobra.Command{Use: name}))
	}
	for _, name := range []string{"sort", "scrape"} {
		assert.False(t, shouldSkipConfigInit(&cobra.Command{Use: name}))
	}
	for _, set := range []bool{false, true} {
		cmd := &cobra.Command{Use: "scrape"}
		cmd.Flags().Bool("version", false, "show version")
		if set {
			require.NoError(t, cmd.Flags().Set("version", "true"))
		}
		assert.Equal(t, set, shouldSkipConfigInit(cmd))
	}
	for _, d := range []bool{false, true} {
		withDesktopBuild(t, d)
		assert.Equal(t, !d, shouldSkipConfigInit(&cobra.Command{Use: "app"}))
	}
	for _, tc := range []struct {
		out  string
		want bool
	}{{"", false}, {"text", false}, {"json", true}} {
		cmd := scrape.NewCommand()
		if tc.out != "" {
			require.NoError(t, cmd.Flags().Set("output", tc.out))
		}
		assert.Equal(t, tc.want, shouldSkipConfigInit(cmd))
	}
}

func TestInitConfig_UmaskValid(t *testing.T) {
	saveRootState(t)
	cfgFile, _ = saveTestConfig(t, "umask-config.yaml", func(cfg *config.Config, _ string) { cfg.System.Umask = "0022" })
	initConfig()
}

func TestInitConfig_Scenarios(t *testing.T) {
	proxyCfg := func(profiles map[string]models.ProxyProfile, dl bool, dlProf string) func(*config.Config, string) {
		return func(cfg *config.Config, _ string) {
			cfg.Scrapers.Proxy.Enabled, cfg.Scrapers.Proxy.DefaultProfile, cfg.Scrapers.Proxy.Profiles = true, "main", profiles
			cfg.Output.Download.DownloadProxy.Enabled, cfg.Output.Download.DownloadProxy.Profile = dl, dlProf
		}
	}
	for _, tc := range []struct {
		name           string
		clear, verbose bool
		mutate         func(*config.Config, string)
		check          func(*testing.T, string)
	}{
		{"env_override", true, false, nil, func(t *testing.T, p string) { assert.Equal(t, p, cfgFile) }},
		{"verbose_debug", false, true, func(cfg *config.Config, _ string) { cfg.Logging.Level = "info" }, func(t *testing.T, _ string) { assert.True(t, verboseFlag) }},
		{"proxy_empty", false, false, proxyCfg(map[string]models.ProxyProfile{"main": {URL: ""}}, false, ""), nil},
		{"proxy_valid", false, false, proxyCfg(map[string]models.ProxyProfile{"main": {URL: "http://proxy.example.com:8080"}}, false, ""), nil},
		{"proxy_creds", false, false, proxyCfg(map[string]models.ProxyProfile{"main": {URL: "http://user:pass@proxy:8080"}}, false, ""), nil},
		{"dl_proxy_valid", false, false, proxyCfg(map[string]models.ProxyProfile{"main": {URL: "http://proxy.example.com:8080"}, "download": {URL: "socks5://localhost:1080"}}, true, "download"), nil},
		{"dl_proxy_empty", false, false, proxyCfg(map[string]models.ProxyProfile{"main": {URL: "http://proxy:8080"}, "download": {URL: ""}}, true, "download"), nil},
		{"umask_invalid", false, false, func(cfg *config.Config, _ string) { cfg.System.Umask = "invalid" }, nil},
		{"multi_env", true, false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveRootState(t)
			p, dir := saveTestConfig(t, tc.name+".yaml", tc.mutate)
			if tc.name == "multi_env" {
				t.Setenv("LOG_LEVEL", "debug")
				t.Setenv("JAVINIZER_DB", filepath.Join(dir, "custom.db"))
				t.Setenv("JAVINIZER_LOG_DIR", filepath.Join(dir, "logs"))
				t.Setenv("JAVINIZER_HOME", dir)
			}
			if tc.clear {
				t.Setenv("JAVINIZER_CONFIG", p)
				cfgFile = ""
			} else {
				cfgFile = p
			}
			verboseFlag = tc.verbose
			initConfig()
			if tc.check != nil {
				tc.check(t, p)
			}
		})
	}
}

func TestInitConfig_FlagPrecedenceAndMigrateGuard(t *testing.T) {
	t.Run("explicit_flag_beats_env", func(t *testing.T) {
		saveRootState(t)
		envPath, _ := saveTestConfig(t, "env.yaml", func(cfg *config.Config, _ string) { cfg.Logging.Output = "stdout" })
		flagPath, _ := saveTestConfig(t, "flag.yaml", func(cfg *config.Config, _ string) { cfg.Logging.Output = "stdout" })
		t.Setenv("JAVINIZER_CONFIG", envPath)
		cmd := &cobra.Command{Use: "info"}
		cmd.Flags().String("config", "configs/config.yaml", "config")
		require.NoError(t, cmd.Flags().Set("config", flagPath))
		cfgFile, currentCmd = flagPath, cmd
		initConfig()
		assert.Equal(t, flagPath, cfgFile)
	})
	t.Run("config_migrate_guard", func(t *testing.T) {
		dir := t.TempDir()
		saveRootState(t)
		legacyPath, legacy := filepath.Join(dir, "legacy.yaml"), "config_version: 2\nserver:\n  port: 8765\nscrapers:\n  r18:\n    enabled: true\n"
		require.NoError(t, os.WriteFile(legacyPath, []byte(legacy), 0o600))
		parent, migrate := &cobra.Command{Use: "config"}, &cobra.Command{Use: "migrate"}
		parent.AddCommand(migrate)
		migrate.Flags().String("config", "configs/config.yaml", "config")
		require.NoError(t, migrate.Flags().Set("config", legacyPath))
		cfgFile, currentCmd = legacyPath, migrate
		initConfig()
		after, err := os.ReadFile(legacyPath)
		require.NoError(t, err)
		assert.Equal(t, legacy, string(after))
		backups, err := filepath.Glob(legacyPath + ".bak-*")
		require.NoError(t, err)
		assert.Empty(t, backups)

		missing := filepath.Join(dir, "missing.yaml")
		require.NoError(t, migrate.Flags().Set("config", missing))
		cfgFile, currentCmd = missing, migrate
		initConfig()
		_, err = os.Stat(missing)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestSanitizeProxyURLAndIsTUICommand(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"http://user:pass@proxy:8080", "http://%5BREDACTED%5D@proxy:8080"},
		{"http://proxy:8080", "http://proxy:8080"},
		{"://not-a-url", "://not-a-url"},
		{"", ""},
	} {
		assert.Equal(t, tc.want, sanitizeProxyURL(tc.in))
	}
	tuiCmd, child := tuicmd.NewCommand(), &cobra.Command{Use: "something"}
	tuiCmd.AddCommand(child)
	assert.True(t, isTUICommand(tuiCmd) && isTUICommand(child))
	assert.False(t, isTUICommand(&cobra.Command{Use: "scrape"}) || isTUICommand(nil))
	var realTUI *cobra.Command
	for _, c := range rootCmd.Commands() {
		if c.Name() == "tui" {
			realTUI = c
		}
	}
	require.NotNil(t, realTUI)
	assert.True(t, isTUICommand(realTUI))
}

func TestInitConfig_TUIOutputIsolation(t *testing.T) {
	for _, tc := range []struct {
		name, cmdUse, outSpec, wantText string
		useLogDir, verbose, wantStdout  bool
		logTarget                       func(logFile, logDir string) string
	}{
		{"strips_stdout", "tui [path]", "stdout,%s", "Log file", false, false, false, func(f, _ string) string { return f }},
		{"with_log_dir", "tui [path]", "stdout,data/logs/javinizer.log", "Log file", true, false, false, func(_, d string) string { return filepath.Join(d, "javinizer.log") }},
		{"pure_stdout_log_dir", "tui [path]", "stdout", "Log file", true, false, false, func(_, d string) string { return filepath.Join(d, "javinizer-tui.log") }},
		{"verbose_file_only", "tui [path]", "stdout,%s", "Loaded configuration from:", false, true, false, func(f, _ string) string { return f }},
		{"strips_stderr", "tui [path]", "stdout,stderr,%s", "Log file", false, false, false, func(f, _ string) string { return f }},
		{"non_tui_keeps_stdout", "scrape [pattern]", "stdout,%s", "", false, false, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			saveRootState(t)
			logFile, logDir := filepath.Join(dir, tc.name+".log"), filepath.Join(dir, "envlogs")
			out := tc.outSpec
			if strings.Contains(out, "%s") {
				out = fmt.Sprintf(out, logFile)
			}
			cfgPath := filepath.Join(dir, tc.name+".yaml")
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN, cfg.Logging.Output, cfg.Logging.Level = filepath.Join(dir, "test.db"), out, "info"
			require.NoError(t, config.Save(cfg, cfgPath))
			t.Setenv("JAVINIZER_CONFIG", cfgPath)
			if tc.useLogDir {
				t.Setenv("JAVINIZER_LOG_DIR", logDir)
			}
			if tc.name == "pure_stdout_log_dir" {
				t.Cleanup(func() { _ = os.RemoveAll("data/logs/javinizer-tui.log") })
			}
			cfgFile, verboseFlag, currentCmd = "", tc.verbose, &cobra.Command{Use: tc.cmdUse}
			stdout, stderr := captureStdio(t, initConfig)
			if tc.wantStdout {
				assert.Contains(t, stdout, "Log file")
				return
			}
			assert.NotContains(t, stdout, "Log file")
			assert.NotContains(t, stderr, "Log file")
			if tc.verbose {
				assert.NotContains(t, stdout, "Loaded configuration")
			}
			data, err := os.ReadFile(tc.logTarget(logFile, logDir))
			require.NoError(t, err)
			assert.Contains(t, string(data), tc.wantText)
		})
	}
}

func TestInitConfig_UnsupportedUmaskAndStartupExit(t *testing.T) {
	t.Run("unsupported_umask", func(t *testing.T) {
		saveRootState(t)
		p, dir := saveTestConfig(t, "umask-unsupported.yaml", func(cfg *config.Config, d string) {
			cfg.Logging.Level, cfg.Logging.Output, cfg.System.Umask = "debug", filepath.Join(d, "javinizer.log"), "0022"
		})
		orig := applyUmaskFn
		applyUmaskFn = func(int) (int, bool) { return 0, false }
		t.Cleanup(func() { applyUmaskFn = orig })
		cfgFile = p
		_, errOut := captureStdio(t, initConfig)
		assert.NotContains(t, errOut, "Umask not supported")
		data, err := os.ReadFile(filepath.Join(dir, "javinizer.log"))
		require.NoError(t, err)
		assert.Contains(t, string(data), "Umask not supported on this platform")
	})
	t.Run("exit_on_startup_error", func(t *testing.T) {
		code := withOSExit(t)
		_, errOut := captureStdio(t, func() { exitOnStartupError("load config", assert.AnError) })
		assert.Equal(t, 1, *code)
		assert.Contains(t, errOut, "Failed to load config:")
	})
}

func TestDesktopWiringAndPreRun(t *testing.T) {
	t.Run("init_default_and_mousetrap", func(t *testing.T) {
		origRunE, origM := rootCmd.RunE, cobra.MousetrapHelpText
		t.Cleanup(func() { rootCmd.RunE, cobra.MousetrapHelpText = origRunE, origM })
		withDesktopBuild(t, false)
		rootCmd.RunE, cobra.MousetrapHelpText = nil, "preset"
		initDesktopDefault()
		disableMousetrapForDesktopBuild()
		assert.Nil(t, rootCmd.RunE)
		assert.Equal(t, "preset", cobra.MousetrapHelpText)
		withDesktopBuild(t, true)
		rootCmd.RunE = nil
		initDesktopDefault()
		disableMousetrapForDesktopBuild()
		require.NotNil(t, rootCmd.RunE)
		assert.Error(t, rootCmd.RunE(rootCmd, nil))
		assert.Empty(t, cobra.MousetrapHelpText)
	})
	t.Run("prerun_portable_and_cli", func(t *testing.T) {
		withIsolatedUserDataDir(t)
		configDir, err := os.UserConfigDir()
		require.NoError(t, err)
		for _, k := range []string{"JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_TEMP_DIR", "JAVINIZER_DATA_DIR", "JAVINIZER_R18DEV_DUMP_PATH"} {
			t.Setenv(k, "")
		}
		origCfg := cfgFile
		t.Cleanup(func() { cfgFile = origCfg })
		cfgFile = "configs/config.yaml"
		withDesktopBuild(t, false)
		cliCmd := &cobra.Command{Use: "version"}
		cliCmd.Flags().String("config", "configs/config.yaml", "config")
		rootCmd.PersistentPreRun(cliCmd, nil)
		got, _ := cliCmd.Flags().GetString("config")
		assert.Equal(t, "configs/config.yaml", got)

		withDesktopBuild(t, true)
		cmd := &cobra.Command{Use: "version"}
		cmd.Flags().String("config", "configs/config.yaml", "config")
		rootCmd.PersistentPreRun(cmd, nil)
		got, _ = cmd.Flags().GetString("config")
		dataDir := filepath.Join(configDir, "Javinizer", "data")
		assert.Equal(t, filepath.Join(configDir, "Javinizer", "config.yaml"), got)
		for k, want := range map[string]string{
			"JAVINIZER_DB":               filepath.Join(dataDir, "javinizer.db"),
			"JAVINIZER_LOG_DIR":          filepath.Join(dataDir, "logs"),
			"JAVINIZER_TEMP_DIR":         filepath.Join(dataDir, "temp"),
			"JAVINIZER_DATA_DIR":         dataDir,
			"JAVINIZER_R18DEV_DUMP_PATH": filepath.Join(dataDir, "r18dev", "r18dev_dump.db"),
		} {
			assert.Equal(t, want, os.Getenv(k))
		}
		for _, k := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "USERPROFILE"} {
			t.Setenv(k, "")
		}
		cfgFile = "configs/config.yaml"
		errCmd := &cobra.Command{Use: "version"}
		errCmd.Flags().String("config", "configs/config.yaml", "config")
		assert.NotPanics(t, func() { rootCmd.PersistentPreRun(errCmd, nil) })
	})
	for _, tc := range []struct {
		name, env, flagVal string
		setFlag            bool
	}{
		{"custom_config", "", "/custom/path/config.yaml", false},
		{"env_honored", filepath.Join(t.TempDir(), "env-desktop.yaml"), "configs/config.yaml", false},
		{"explicit_default_flag", "", "configs/config.yaml", true},
	} {
		t.Run("prerun_skips_"+tc.name, func(t *testing.T) {
			origBuild, origCfg := desktop.BuildDesktop, cfgFile
			t.Cleanup(func() { desktop.BuildDesktop, cfgFile = origBuild, origCfg })
			desktop.BuildDesktop, cfgFile = "1", tc.flagVal
			t.Setenv("JAVINIZER_CONFIG", tc.env)
			t.Setenv("JAVINIZER_DB", "")
			t.Setenv("JAVINIZER_LOG_DIR", "")
			cmd := &cobra.Command{Use: "version"}
			cmd.Flags().String("config", tc.flagVal, "config")
			if tc.setFlag {
				require.NoError(t, cmd.Flags().Set("config", tc.flagVal))
			}
			rootCmd.PersistentPreRun(cmd, nil)
			got, _ := cmd.Flags().GetString("config")
			want := tc.flagVal
			if tc.env != "" {
				want = tc.env
			}
			assert.Equal(t, want, got)
			assert.Empty(t, os.Getenv("JAVINIZER_DB"))
			assert.Empty(t, os.Getenv("JAVINIZER_LOG_DIR"))
		})
	}
}

func TestInitConfigDownloadProxyInheritanceDiagnostic(t *testing.T) {
	root, err := filepath.Abs(t.TempDir())
	require.NoError(t, err)
	for _, entry := range os.Environ() {
		if k, _, _ := strings.Cut(entry, "="); isIsolatedRootEnvKey(k) {
			t.Setenv(k, "")
		}
	}
	for k, v := range map[string]string{"HOME": "home", "XDG_CONFIG_HOME": "config-home", "USERPROFILE": "userprofile", "APPDATA": "appdata"} {
		t.Setenv(k, filepath.Join(root, v))
	}
	saveRootState(t)
	verboseFlag, currentCmd = false, nil
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			dir, err := filepath.Abs(t.TempDir())
			require.NoError(t, err)
			path, logPath := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "root.log")
			cfg := config.DefaultConfig(nil, nil)
			cfg.ConfigVersion, cfg.System.VersionCheckEnabled, cfg.System.Umask = config.CurrentConfigVersion, false, ""
			cfg.Database.DSN = filepath.Join(dir, "must-not-open.db")
			cfg.Logging.Level, cfg.Logging.Format, cfg.Logging.Output = "info", "json", logPath
			cfg.Scrapers.Proxy.Enabled, cfg.Output.Download.DownloadProxy.Enabled, cfg.Output.Download.DownloadProxy.Profile = false, enabled, ""
			_, err = config.Prepare(cfg)
			require.NoError(t, err)
			require.NoError(t, config.Save(cfg, path))
			loaded, err := config.LoadOrCreate(path)
			require.NoError(t, err)
			_, err = config.Prepare(loaded)
			require.NoError(t, err)
			require.True(t, loaded.System.Umask == "" && !loaded.Scrapers.Proxy.Enabled && loaded.Output.Download.DownloadProxy.Enabled == enabled && loaded.Output.Download.DownloadProxy.Profile == "")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			beforeUmask := config.UmaskValue()
			cfgFile = path
			initConfig()
			logging.CloseLogger()
			require.Equal(t, beforeUmask, config.UmaskValue())
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			_, err = os.Stat(cfg.Database.DSN)
			require.ErrorIs(t, err, os.ErrNotExist)
			data, err := os.ReadFile(logPath)
			require.NoError(t, err)
			warnings := 0
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				var ev struct {
					Level   string `json:"level"`
					Message string `json:"msg"`
				}
				require.NoError(t, json.Unmarshal([]byte(line), &ev))
				require.NotContains(t, ev.Message, "Download proxy enabled:")
				if ev.Message == "Download proxy is enabled but resolved profile URL is empty, disabling proxy" {
					require.Equal(t, "warning", ev.Level)
					warnings++
				}
			}
			want := 0
			if enabled {
				want = 1
			}
			require.Equal(t, want, warnings)
		})
	}
}

func TestRootConfigurationProcessContract(t *testing.T) {
	if os.Getenv("JAVINIZER_ROOT_EXIT_HELPER") == "1" {
		rootCmd.SetArgs([]string{"--config", os.Getenv("JAVINIZER_CONFIG"), "config", "migrate", "--dry-run"})
		if err := Execute(); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	for _, tc := range []struct {
		name, want string
		wantCode   int
	}{
		{"malformed config", "Failed to load config:", 1},
		{"invalid environment", "Failed to load config:", 1},
		{"blocked log parent", "Failed to initialize logger:", 1},
		{"valid initialization", "Config is already at current version", 0},
		{"relocated log", "", 0},
		{"normalized default log relocated", "Log file outputs relocated by JAVINIZER_LOG_DIR=", 0},
		{"stdout log directory", "set, but logging.output has no file target; output remains: stdout", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			cfg := config.DefaultConfig(nil, nil)
			cfg.ConfigVersion, cfg.Database.DSN, cfg.System.VersionCheckEnabled = config.CurrentConfigVersion, filepath.Join(dir, "unused.db"), false
			cfg.Logging.Level, cfg.Logging.Format, cfg.Logging.Output = "info", "text", "stdout"
			cfg.Metadata.Translation.Enabled, cfg.Metadata.Translation.Provider, cfg.Metadata.Translation.Google.Mode = true, "google", "free"
			var blocker, relocated, originalLogPath string
			var overrides []string
			switch tc.name {
			case "invalid environment":
				overrides = []string{"TRANSLATION_PROVIDER=unsupported-fixture-provider"}
			case "blocked log parent":
				blocker = filepath.Join(dir, "not-a-directory")
				require.NoError(t, os.WriteFile(blocker, []byte("keep this file"), 0o600))
				cfg.Logging.Output = filepath.Join(blocker, "app.log")
			case "stdout log directory":
				overrides = []string{"LOG_LEVEL=debug", "JAVINIZER_LOG_DIR=" + filepath.Join(dir, "unused-logs")}
			case "relocated log":
				originalLogPath = filepath.Join(dir, "original", "app.log")
				cfg.Logging.Output = originalLogPath
				logDir := filepath.Join(dir, "relocated")
				relocated = filepath.Join(logDir, "app.log")
				overrides = []string{"JAVINIZER_LOG_DIR=" + logDir}
			case "normalized default log relocated":
				logDir := filepath.Join(dir, "relocated")
				relocated, originalLogPath = filepath.Join(logDir, "javinizer.log"), filepath.Join(dir, "data", "logs", "javinizer.log")
				overrides = []string{"LOG_LEVEL=debug", "JAVINIZER_LOG_DIR=" + logDir}
			}
			_, err := config.Prepare(cfg)
			require.NoError(t, err)
			if tc.name == "normalized default log relocated" {
				cfg.Logging.Output = ""
			}
			require.NoError(t, config.Save(cfg, path))
			if tc.name == "malformed config" {
				require.NoError(t, os.WriteFile(path, []byte("[malformed yaml"), 0o600))
			}
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			exe, err := os.Executable()
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			args := []string{"-test.run=^TestRootConfigurationProcessContract$"}
			if cd := flag.Lookup("test.gocoverdir"); cd != nil && cd.Value.String() != "" {
				args = append(args, "-test.gocoverdir="+cd.Value.String())
			}
			child := exec.CommandContext(ctx, exe, args...)
			child.Dir = dir
			for _, entry := range os.Environ() {
				if k, _, _ := strings.Cut(entry, "="); !isIsolatedRootEnvKey(k) {
					child.Env = append(child.Env, entry)
				}
			}
			child.Env = append(append(child.Env, "JAVINIZER_ROOT_EXIT_HELPER=1", "JAVINIZER_CONFIG="+path), overrides...)
			output, err := child.CombinedOutput()
			require.NoError(t, ctx.Err(), "timeout: %s", output)
			if tc.wantCode == 0 {
				require.NoError(t, err, "%s", output)
			} else {
				var ee *exec.ExitError
				require.ErrorAs(t, err, &ee, "%s", output)
				require.Equal(t, tc.wantCode, ee.ExitCode(), "%s", output)
			}
			if tc.want != "" {
				require.Contains(t, string(output), tc.want)
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			if tc.name == "normalized default log relocated" {
				onDisk, err := config.Load(path)
				require.NoError(t, err)
				require.Equal(t, config.DefaultConfig(nil, nil).Logging.Output, onDisk.Logging.Output)
				require.NotContains(t, string(after), filepath.Dir(relocated))
			} else {
				require.Equal(t, before, after)
			}
			if blocker != "" {
				kept, err := os.ReadFile(blocker)
				require.NoError(t, err)
				require.Equal(t, "keep this file", string(kept))
			}
			if tc.name == "stdout log directory" {
				_, err := os.Stat(filepath.Join(dir, "unused-logs"))
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			if relocated != "" {
				logData, err := os.ReadFile(relocated)
				require.NoError(t, err)
				require.Contains(t, string(logData), "Config is already at current version")
				_, err = os.Stat(originalLogPath)
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			_, err = os.Stat(cfg.Database.DSN)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}
