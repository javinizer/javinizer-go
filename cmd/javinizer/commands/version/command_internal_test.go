package version

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/update"
	appversion "github.com/javinizer/javinizer-go/internal/version"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failWriter struct{}

func (failWriter) Write(_ []byte) (int, error) { return 0, errors.New("write failed") }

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
	t.Cleanup(func() {
		updateChecker, updateStatePath, appversion.Version = prevChecker, prevPath, prevVersion
	})
	updateChecker = checker
	updateStatePath = filepath.Join(dir, "update-state.json")
	appversion.Version = "v1.0.0"

	cmd := NewCommand()
	cmd.SetArgs([]string{"--check"})
	return cmd, updateStatePath
}

func TestNewCommand_NoArgs(t *testing.T) {
	cmd := NewCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetArgs(nil)
	require.NoError(t, cmd.Execute())
}

func TestNewCommand_CheckWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		available bool
		version   string
		stdout    io.Writer
		stderr    io.Writer
	}{
		{"available stdout", true, "v9.9.9", failWriter{}, io.Discard},
		{"available stderr", true, "v9.9.9", io.Discard, failWriter{}},
		{"available run hint", true, "v9.9.9", io.Discard, &failAfterN{n: 1}},
		{"up to date stdout", false, "v1.0.0", failWriter{}, io.Discard},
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

func TestRunVersionCheck_UnknownErrorFallthrough(t *testing.T) {
	checker := &offlineVersionChecker{result: &update.VersionInfo{Version: ""}}
	newOfflineVersionCheck(t, checker)
	outcome, err := runVersionCheck(context.Background(), os.Getenv("JAVINIZER_CONFIG"))
	require.NoError(t, err)
	require.NotNil(t, outcome)
	assert.Contains(t, outcome.errMsg, "Unknown error occurred while checking for updates")
}

func TestMiss_NewCommand_CheckBadConfig(t *testing.T) {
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
		assert.Equal(t, 1, checker.calls)
		assert.Empty(t, stdout.String())
		assert.Equal(t, "Error checking for updates: synthetic update failure\n", stderr.String())
		assert.NoFileExists(t, statePath)
	})

	t.Run("update available", func(t *testing.T) {
		checker := &offlineVersionChecker{result: &update.VersionInfo{Version: "v2.0.0", TagName: "v2.0.0"}}
		cmd, statePath := newOfflineVersionCheck(t, checker)
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		require.NoError(t, cmd.Execute())
		assert.Equal(t, 1, checker.calls)
		assert.Equal(t, "Update available: v2.0.0 (current: v1.0.0)\n", stdout.String())
		assert.Equal(t, "Update available: v2.0.0 (current: v1.0.0)\nRun 'javinizer upgrade' to update.\n", stderr.String())
		data, err := os.ReadFile(statePath)
		require.NoError(t, err)
		var state struct {
			Version   string `json:"version"`
			Available bool   `json:"available"`
			Source    string `json:"source"`
		}
		require.NoError(t, json.Unmarshal(data, &state))
		assert.Equal(t, "v2.0.0", state.Version)
		assert.True(t, state.Available)
		assert.Equal(t, string(update.UpdateSourceFresh), state.Source)
	})

	t.Run("returns stderr write error", func(t *testing.T) {
		checker := &offlineVersionChecker{err: errors.New("synthetic update failure")}
		cmd, _ := newOfflineVersionCheck(t, checker)
		cmd.SetOut(io.Discard)
		cmd.SetErr(failWriter{})
		require.EqualError(t, cmd.Execute(), "write failed")
		assert.Equal(t, 1, checker.calls)
	})
}
