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

// TestNewCommand_NoArgs tests that version command accepts no args.
func TestNewCommand_NoArgs(t *testing.T) {
	cmd := NewCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)
}

// failWriter is a writer that always returns an error, for covering the
// write-error sub-branches in the --check output paths.
type failWriter struct{}

func (failWriter) Write(_ []byte) (int, error) { return 0, errors.New("write failed") }

// failAfterN fails on the (n+1)th write, succeeding the first n.
type failAfterN struct{ n int }

func (w *failAfterN) Write(p []byte) (int, error) {
	if w.n <= 0 {
		return 0, errors.New("write failed")
	}
	w.n--
	return len(p), nil
}

// TestNewCommand_CheckAvailable_StdoutWriteError covers the write-error branch
// after writing "Update available" to stdout.
func TestNewCommand_CheckAvailable_StdoutWriteError(t *testing.T) {
	restore := SetRunVersionCheck(func(_ context.Context, _ string) (*checkOutcome, error) {
		return &checkOutcome{available: true, version: "v9.9.9"}, nil
	})
	defer SetRunVersionCheck(restore)

	cmd := NewCommand()
	cmd.SetOut(failWriter{})
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write failed")
}

// TestNewCommand_CheckAvailable_StderrWriteError covers the write-error branch
// after writing "Update available" to stderr (stdout succeeds first).
func TestNewCommand_CheckAvailable_StderrWriteError(t *testing.T) {
	restore := SetRunVersionCheck(func(_ context.Context, _ string) (*checkOutcome, error) {
		return &checkOutcome{available: true, version: "v9.9.9"}, nil
	})
	defer SetRunVersionCheck(restore)

	cmd := NewCommand()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(failWriter{})
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write failed")
}

// TestNewCommand_CheckAvailable_RunHintWriteError covers the write-error branch
// after writing "Run 'javinizer upgrade'" to stderr (the second stderr write).
func TestNewCommand_CheckAvailable_RunHintWriteError(t *testing.T) {
	restore := SetRunVersionCheck(func(_ context.Context, _ string) (*checkOutcome, error) {
		return &checkOutcome{available: true, version: "v9.9.9"}, nil
	})
	defer SetRunVersionCheck(restore)

	cmd := NewCommand()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&failAfterN{n: 1}) // first stderr write ok, second fails
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write failed")
}

// TestNewCommand_CheckUpToDate_StdoutWriteError covers the write-error branch
// in the up-to-date path.
func TestNewCommand_CheckUpToDate_StdoutWriteError(t *testing.T) {
	restore := SetRunVersionCheck(func(_ context.Context, _ string) (*checkOutcome, error) {
		return &checkOutcome{available: false, version: "v1.0.0"}, nil
	})
	defer SetRunVersionCheck(restore)

	cmd := NewCommand()
	cmd.SetOut(failWriter{})
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write failed")
}

// emptyErrorChecker returns a VersionInfo whose processing yields an
// UpdateSourceError state with an empty Error string, covering the
// "Unknown error" fallthrough branch.
type emptyErrorChecker struct{}

func (c *emptyErrorChecker) CheckLatestVersion(_ context.Context) (*update.VersionInfo, error) {
	return &update.VersionInfo{Version: ""}, nil
}

// TestRunVersionCheck_UnknownErrorFallthrough covers the "Unknown error"
// branch: an error state with an empty Error string surfaces the generic
// message rather than an empty one.
func TestRunVersionCheck_UnknownErrorFallthrough(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	configText := `config_version: 3
system:
  version_check_enabled: true
  version_check_interval_hours: 24
scrapers:
  priority:
    - r18
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(configText), 0644))

	prev := updateChecker
	updateChecker = &emptyErrorChecker{}
	t.Cleanup(func() { updateChecker = prev })

	prevPath := updateStatePath
	updateStatePath = filepath.Join(t.TempDir(), "update-state.json")
	t.Cleanup(func() { updateStatePath = prevPath })

	outcome, err := runVersionCheck(context.Background(), cfgPath)
	require.NoError(t, err)
	require.NotNil(t, outcome)
	assert.Contains(t, outcome.errMsg, "Unknown error occurred while checking for updates")
}

// --- NewCommand: --short flag ---

// --- NewCommand: --check when update checks are disabled ---

// --- NewCommand: --check with bad config file ---

func TestMiss_NewCommand_CheckBadConfig(t *testing.T) {
	configPath := testutil.UnreachableConfigPath(t)
	t.Setenv("JAVINIZER_CONFIG", configPath)

	cmd := NewCommand()
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load config")
}

// --- NewCommand: --check with network error (context cancelled) ---

// TestMiss_NewCommand_CheckNetworkError removed: flaky because network may succeed before context cancellation

// --- NewCommand: --check with write error on stderr ---

type missFailingWriter struct{}

func (missFailingWriter) Write(_ []byte) (int, error) {
	return 0, errors.New("write failed")
}

// --- NewCommand: --check with stdout write error on disabled message ---

type offlineVersionChecker struct {
	result *update.VersionInfo
	err    error
	calls  int
}

func (c *offlineVersionChecker) CheckLatestVersion(context.Context) (*update.VersionInfo, error) {
	c.calls++
	return c.result, c.err
}

// newOfflineVersionCheck uses the existing checker seam while preserving real
// config loading, ForceCheck, version comparison, state persistence and output.
// Each test gets an empty cache; no existing release state can mask a failure.
func newOfflineVersionCheck(t *testing.T, checker update.Checker) (*cobra.Command, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`config_version: 3
system:
  version_check_enabled: true
  version_check_interval_hours: 24
`), 0o600))
	t.Setenv("JAVINIZER_CONFIG", configPath)

	previousChecker, previousPath := updateChecker, updateStatePath
	previousVersion := appversion.Version
	t.Cleanup(func() {
		updateChecker, updateStatePath = previousChecker, previousPath
		appversion.Version = previousVersion
	})
	updateChecker = checker
	updateStatePath = filepath.Join(dir, "update-state.json")
	appversion.Version = "v1.0.0"

	cmd := NewCommand()
	cmd.SetArgs([]string{"--check"})
	return cmd, updateStatePath
}

func TestNewCommand_CheckForceCheckError(t *testing.T) {
	checker := &offlineVersionChecker{err: errors.New("synthetic update failure")}
	cmd, statePath := newOfflineVersionCheck(t, checker)
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	require.NoError(t, cmd.Execute(), "the service translates checker errors into stderr output")
	assert.Equal(t, 1, checker.calls)
	assert.Empty(t, stdout.String())
	assert.Equal(t, "Error checking for updates: synthetic update failure\n", stderr.String())
	assert.NoFileExists(t, statePath, "a failed first check must not persist a successful release")
}

func TestNewCommand_CheckUpdateAvailable_ThroughService(t *testing.T) {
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
}

func TestVersionCommand_CheckReturnsStderrWriteError(t *testing.T) {
	checker := &offlineVersionChecker{err: errors.New("synthetic update failure")}
	cmd, _ := newOfflineVersionCheck(t, checker)
	cmd.SetOut(io.Discard)
	cmd.SetErr(missFailingWriter{})

	require.EqualError(t, cmd.Execute(), "write failed")
	assert.Equal(t, 1, checker.calls)
}
