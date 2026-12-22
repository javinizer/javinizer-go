//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/stretchr/testify/require"
)

func TestInitConfigLogsFromRemovedWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, entry := range os.Environ() {
		if k, _, _ := strings.Cut(entry, "="); isIsolatedRootEnvKey(k) {
			t.Setenv(k, "")
		}
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.Umask, cfg.System.VersionCheckEnabled = "", false
	cfg.System.TempDir, cfg.Database.DSN = filepath.Join(dir, "temp"), filepath.Join(dir, "must-not-open.db")
	cfg.Logging.Output, cfg.Logging.Level, cfg.Logging.Format, cfg.Logging.MaxSizeMB = "../app.log", "info", "json", 0
	path := filepath.Join(dir, "config.yaml")
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	require.NoError(t, config.Save(cfg, path))
	loaded, err := config.LoadOrCreate(path)
	require.NoError(t, err)
	require.Empty(t, loaded.System.Umask)
	require.Equal(t, "../app.log", loaded.Logging.Output)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	saveRootState(t)
	working := filepath.Join(dir, "removed")
	require.NoError(t, os.Mkdir(working, 0o700))
	t.Chdir(working)
	require.NoError(t, os.Remove(working))
	_, err = os.Getwd()
	require.ErrorIs(t, err, os.ErrNotExist)
	probe, err := os.OpenFile("../app.log", os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	require.NoError(t, probe.Close())
	cfgFile, verboseFlag, currentCmd = path, false, nil
	umaskBefore := config.UmaskValue()
	initConfig()
	logging.CloseLogger()
	require.Equal(t, umaskBefore, config.UmaskValue())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	_, err = os.Stat(cfg.Database.DSN)
	require.ErrorIs(t, err, os.ErrNotExist)
	data, err := os.ReadFile(filepath.Join(dir, "app.log"))
	require.NoError(t, err)
	found := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ev struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &ev))
		if strings.HasPrefix(ev.Message, "Log file:") {
			require.Equal(t, "info", ev.Level)
			require.Equal(t, "Log file: ../app.log", ev.Message)
			found++
		}
	}
	require.Equal(t, 1, found)
}
