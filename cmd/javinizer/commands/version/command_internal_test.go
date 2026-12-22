package version

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/update"
	appversion "github.com/javinizer/javinizer-go/internal/version"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failAfterN struct{ n int }

func (w *failAfterN) Write(p []byte) (int, error) {
	if w.n <= 0 {
		return 0, errors.New("write failed")
	}
	w.n--
	return len(p), nil
}

type offlineVersionChecker struct {
	result *update.VersionInfo
	err    error
	calls  int
}

func (c *offlineVersionChecker) CheckLatestVersion(context.Context) (*update.VersionInfo, error) {
	c.calls++
	return c.result, c.err
}

func newOfflineVersionCheck(t *testing.T, checker update.Checker) (*cobra.Command, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("config_version: 3\nsystem:\n  version_check_enabled: true\n  version_check_interval_hours: 24\n"), 0o600))
	t.Setenv("JAVINIZER_CONFIG", configPath)
	prevChecker, prevPath, prevVersion := updateChecker, updateStatePath, appversion.Version
	t.Cleanup(func() { updateChecker, updateStatePath, appversion.Version = prevChecker, prevPath, prevVersion })
	updateChecker, updateStatePath, appversion.Version = checker, filepath.Join(dir, "update-state.json"), "v1.0.0"
	cmd := NewCommand()
	cmd.SetArgs([]string{"--check"})
	return cmd, updateStatePath
}

func TestVersionBasicFlagsAndDisabledCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := NewCommand()
	cmd.SetOut(&stdout)
	cmd.SetArgs(nil)
	require.NoError(t, cmd.Execute())

	cmd, stdout = NewCommand(), bytes.Buffer{}
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"-s"})
	require.NoError(t, cmd.Execute())
	assert.Equal(t, appversion.Short()+"\n", stdout.String())

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\nsystem:\n  version_check_enabled: false\n  version_check_interval_hours: 24\n"), 0o644))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd, stdout, stderr = NewCommand(), bytes.Buffer{}, bytes.Buffer{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--check"})
	require.NoError(t, cmd.Execute())
	assert.True(t, strings.Contains(stdout.String(), "Update checks are disabled in configuration") && strings.TrimSpace(stderr.String()) == "")
}

func TestNewCommand_CheckWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		name, version  string
		available      bool
		stdout, stderr io.Writer
	}{
		{"available stdout", "v9.9.9", true, &failAfterN{}, io.Discard},
		{"available stderr", "v9.9.9", true, io.Discard, &failAfterN{}},
		{"available run hint", "v9.9.9", true, io.Discard, &failAfterN{n: 1}},
		{"up to date stdout", "v1.0.0", false, &failAfterN{}, io.Discard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := SetRunVersionCheck(func(context.Context, string) (*checkOutcome, error) {
				return &checkOutcome{available: tc.available, version: tc.version}, nil
			})
			defer SetRunVersionCheck(restore)
			cmd := NewCommand()
			cmd.SetOut(tc.stdout)
			cmd.SetErr(tc.stderr)
			cmd.SetArgs([]string{"--check"})
			require.ErrorContains(t, cmd.Execute(), "write failed")
		})
	}
}

func TestRunVersionCheck_UnknownErrorAndBadConfig(t *testing.T) {
	newOfflineVersionCheck(t, &offlineVersionChecker{result: &update.VersionInfo{Version: ""}})
	outcome, err := runVersionCheck(context.Background(), os.Getenv("JAVINIZER_CONFIG"))
	require.True(t, err == nil && outcome != nil && strings.Contains(outcome.errMsg, "Unknown error occurred while checking for updates"))

	t.Setenv("JAVINIZER_CONFIG", testutil.UnreachableConfigPath(t))
	cmd := NewCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs([]string{"--check"})
	require.ErrorContains(t, cmd.Execute(), "failed to load config")
}

func TestNewCommand_CheckThroughService(t *testing.T) {
	t.Run("force check error", func(t *testing.T) {
		checker := &offlineVersionChecker{err: errors.New("synthetic update failure")}
		cmd, statePath := newOfflineVersionCheck(t, checker)
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		require.NoError(t, cmd.Execute())
		assert.True(t, checker.calls == 1 && stdout.String() == "" && stderr.String() == "Error checking for updates: synthetic update failure\n")
		assert.NoFileExists(t, statePath)
	})
	t.Run("update available", func(t *testing.T) {
		checker := &offlineVersionChecker{result: &update.VersionInfo{Version: "v2.0.0", TagName: "v2.0.0"}}
		cmd, statePath := newOfflineVersionCheck(t, checker)
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		require.NoError(t, cmd.Execute())
		assert.True(t, checker.calls == 1 && stdout.String() == "Update available: v2.0.0 (current: v1.0.0)\n" && stderr.String() == "Update available: v2.0.0 (current: v1.0.0)\nRun 'javinizer upgrade' to update.\n")
		data, err := os.ReadFile(statePath)
		require.NoError(t, err)
		var state struct {
			Version   string `json:"version"`
			Available bool   `json:"available"`
			Source    string `json:"source"`
		}
		require.NoError(t, json.Unmarshal(data, &state))
		assert.True(t, state.Version == "v2.0.0" && state.Available && state.Source == string(update.UpdateSourceFresh))
	})
	t.Run("returns stderr write error", func(t *testing.T) {
		checker := &offlineVersionChecker{err: errors.New("synthetic update failure")}
		cmd, _ := newOfflineVersionCheck(t, checker)
		cmd.SetOut(io.Discard)
		cmd.SetErr(&failAfterN{})
		require.True(t, cmd.Execute().Error() == "write failed" && checker.calls == 1)
	})
}
