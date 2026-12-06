package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
)

func TestInitConfig_UnsupportedUmaskDoesNotWriteToStderr(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "umask-unsupported.yaml")
	logFile := filepath.Join(tmpDir, "javinizer.log")

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = filepath.Join(tmpDir, "test.db")
	testCfg.Logging.Level = "debug"
	testCfg.Logging.Output = logFile
	testCfg.System.Umask = "0022"
	require.NoError(t, config.Save(testCfg, configPath))

	origCfgFile := cfgFile
	origApplyUmask := applyUmaskFn
	cfgFile = configPath
	applyUmaskFn = func(int) (int, bool) { return 0, false }
	t.Cleanup(func() {
		cfgFile = origCfgFile
		applyUmaskFn = origApplyUmask
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})

	r, w, err := os.Pipe()
	require.NoError(t, err)
	origStderr := os.Stderr
	os.Stderr = w

	initConfig()

	_ = w.Close()
	os.Stderr = origStderr
	stderrBytes, readErr := io.ReadAll(r)
	_ = r.Close()
	require.NoError(t, readErr)

	assert.NotContains(t, string(stderrBytes), "Umask not supported")

	logBytes, logErr := os.ReadFile(logFile)
	require.NoError(t, logErr)
	assert.Contains(t, string(logBytes), "Umask not supported on this platform")
}

func TestExitOnStartupError_CallsWriteCrashLogAndOsExit(t *testing.T) {
	origExit := osExit
	exitCode := 0
	osExit = func(code int) { exitCode = code }
	t.Cleanup(func() { osExit = origExit })

	r, w, err := os.Pipe()
	require.NoError(t, err)
	origStderr := os.Stderr
	os.Stderr = w

	exitOnStartupError("load config", assert.AnError)

	_ = w.Close()
	os.Stderr = origStderr
	stderrBytes, readErr := io.ReadAll(r)
	_ = r.Close()
	require.NoError(t, readErr)

	assert.Equal(t, 1, exitCode)
	assert.Contains(t, string(stderrBytes), "Failed to load config:")
}
