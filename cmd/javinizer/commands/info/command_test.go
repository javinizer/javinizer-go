package info_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/info"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/update"
	appversion "github.com/javinizer/javinizer-go/internal/version"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	reg := scraperutil.NewScraperRegistry()
	scraper.RegisterAll(reg)
}

type failAfterNWriter struct {
	failAt int
	writes int
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes >= w.failAt {
		return 0, errors.New("forced write failure")
	}
	return len(p), nil
}

type countOnlyWriter struct {
	writes int
}

func (w *countOnlyWriter) Write(p []byte) (int, error) {
	w.writes++
	return len(p), nil
}

// Test helpers

type ConfigOption func(*config.Config)

func WithScraperPriority(priority []string) ConfigOption {
	return func(cfg *config.Config) {
		cfg.Scrapers.Priority = priority
	}
}

func WithOutputFolder(format string) ConfigOption {
	return func(cfg *config.Config) {
		cfg.Output.Template.FolderFormat = format
	}
}

func WithOutputFile(format string) ConfigOption {
	return func(cfg *config.Config) {
		cfg.Output.Template.FileFormat = format
	}
}

func WithDownloadCover(enabled bool) ConfigOption {
	return func(cfg *config.Config) {
		cfg.Output.Download.DownloadCover = enabled
	}
}

func WithDatabaseDSN(dsn string) ConfigOption {
	return func(cfg *config.Config) {
		cfg.Database.DSN = dsn
	}
}

func WithVersionCheckEnabled(enabled bool) ConfigOption {
	return func(cfg *config.Config) {
		cfg.System.VersionCheckEnabled = enabled
	}
}

func writeTestState(t *testing.T, path, ver, checkedAt string, available, prerelease bool, source update.UpdateSource) {
	t.Helper()
	state := map[string]any{
		"version":    ver,
		"checked_at": checkedAt,
		"available":  available,
		"prerelease": prerelease,
		"source":     string(source),
	}
	data, err := json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

func createTestConfig(t *testing.T, opts ...ConfigOption) (string, *config.Config) {
	t.Helper()
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(tmpDir, "test.db")

	for _, opt := range opts {
		opt(cfg)
	}

	err := config.Save(cfg, configPath)
	require.NoError(t, err, "Failed to save test config")

	return configPath, cfg
}

// Tests

func TestRunInfo_WriteFailures_Exhaustive(t *testing.T) {
	tempDataDir := t.TempDir()
	t.Setenv("JAVINIZER_DATA_DIR", tempDataDir)

	configPath, _ := createTestConfig(t, WithVersionCheckEnabled(true))

	// First run: count total writes for this command path.
	countWriter := &countOnlyWriter{}
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	cmd := info.NewCommand()
	rootCmd.AddCommand(cmd)
	rootCmd.SetArgs([]string{"info"})
	cmd.SetOut(countWriter)
	cmd.SetErr(countWriter)
	require.NoError(t, rootCmd.Execute())
	require.Greater(t, countWriter.writes, 0)

	// Then fail each write index to cover all write-error return branches.
	for failAt := 1; failAt <= countWriter.writes; failAt++ {
		t.Run(fmt.Sprintf("exhaustive_fail_at_write_%d", failAt), func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "root"}
			rootCmd.PersistentFlags().String("config", configPath, "config file")
			cmd := info.NewCommand()
			rootCmd.AddCommand(cmd)
			rootCmd.SetArgs([]string{"info"})

			w := &failAfterNWriter{failAt: failAt}
			cmd.SetOut(w)
			cmd.SetErr(w)

			err := rootCmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "forced write failure")
		})
	}
}

type updateLineFailWriter struct {
	bytes.Buffer
	prefix   string
	err      error
	failures int
}

func (w *updateLineFailWriter) Write(p []byte) (int, error) {
	if w.prefix != "" && strings.HasPrefix(string(p), w.prefix) {
		w.failures++
		return 0, w.err
	}
	return w.Buffer.Write(p)
}

func TestInfoDependencyDirectoryFailurePreservesCause(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "not-a-directory")
	require.NoError(t, os.WriteFile(parent, []byte("keep this file"), 0o600))
	t.Setenv("JAVINIZER_DB", "")
	configPath, _ := createTestConfig(t, WithDatabaseDSN(filepath.Join(parent, "movies.db")))
	var out bytes.Buffer
	cmd := info.NewCommand()
	cmd.Flags().String("config", configPath, "config file")
	cmd.SetOut(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(nil)

	err := cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "failed to initialize dependencies: failed to create database directory:")
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	assert.Equal(t, parent, pathErr.Path)
	assert.Contains(t, out.String(), "Scrapers:")
	assert.NotContains(t, out.String(), "Output:")
	assert.NotContains(t, out.String(), "Update:")
	contents, readErr := os.ReadFile(parent)
	require.NoError(t, readErr)
	assert.Equal(t, "keep this file", string(contents))
}

func TestInfoCachedUpdateOutputPropagatesWriterFailure(t *testing.T) {
	// Stable build metadata makes the prerelease-warning contract independent
	// of the version injected by the test runner or a release build.
	originalVersion := appversion.Version
	appversion.Version = "v1.0.0"
	t.Cleanup(func() { appversion.Version = originalVersion })
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")

	lines := []string{
		"  - Last checked: ",
		"  - Latest version: ",
		"  - Update available: ",
		"  - Warning: Latest version is a prerelease",
	}
	for _, failurePrefix := range append([]string{""}, lines...) {
		name := strings.TrimSpace(failurePrefix)
		if name == "" {
			name = "successful cached status"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("JAVINIZER_DATA_DIR", dir)
			configPath, cfg := createTestConfig(t, WithVersionCheckEnabled(true))
			checkedAt := time.Now().UTC().Format(time.RFC3339)
			cachePath := filepath.Join(dir, "update_cache.json")
			// A fresh cache avoids GetStatus spawning a background HTTP refresh.
			writeTestState(t, cachePath, "v2.0.0-rc1", checkedAt, true, true, update.UpdateSourceCached)
			before, err := os.ReadFile(cachePath)
			require.NoError(t, err)
			writeErr := errors.New("update status output unavailable")
			writer := &updateLineFailWriter{prefix: failurePrefix, err: writeErr}
			var stderr bytes.Buffer
			root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
			root.PersistentFlags().String("config", configPath, "config file")
			root.SetOut(writer)
			root.SetErr(&stderr)
			root.AddCommand(info.NewCommand())
			root.SetArgs([]string{"info"})

			err = root.ExecuteContext(t.Context())
			if failurePrefix == "" {
				require.NoError(t, err)
				assert.Zero(t, writer.failures)
				assert.Contains(t, writer.String(), "Last checked: "+checkedAt)
				assert.Contains(t, writer.String(), "Latest version: v2.0.0-rc1")
				assert.Contains(t, writer.String(), "Update available: true")
				assert.Contains(t, writer.String(), lines[3])
			} else {
				require.ErrorIs(t, err, writeErr, "preserve the writer error through the public command")
				assert.Equal(t, 1, writer.failures)
				failed := false
				for _, line := range lines {
					failed = failed || line == failurePrefix
					if failed {
						assert.NotContains(t, writer.String(), line, "stop writing after the first failure")
					} else {
						assert.Contains(t, writer.String(), line)
					}
				}
			}
			assert.Empty(t, stderr.String())
			assert.Contains(t, writer.String(), "Output:")
			assert.Contains(t, writer.String(), "Current version: v1.0.0")
			after, err := os.ReadFile(cachePath)
			require.NoError(t, err)
			assert.Equal(t, before, after, "displaying status must not alter the fresh cache")
			_, err = os.Stat(cfg.Database.DSN + "-wal")
			assert.True(t, os.IsNotExist(err), "info must close its owned database even after output failure")
		})
	}
}

func strPtrInfo(v string) *string        { return &v }
func strSliceInfo(v ...string) *[]string { s := append([]string{}, v...); return &s }

func TestInfoCommand_WithProfile(t *testing.T) {
	t.Setenv("JAVINIZER_DB", "")
	configPath, cfg := createTestConfig(t,
		WithScraperPriority([]string{"r18dev", "dmm"}),
		WithOutputFolder("<ID>"),
	)

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	m, err := profile.EncodeModel(&profile.Profile{
		ID:             "info-prof-id",
		Slug:           "info-prof",
		Name:           "Info Profile",
		SourceDir:      filepath.Join(t.TempDir(), "src"),
		DestinationDir: filepath.Join(t.TempDir(), "dst"),
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Priority: strSliceInfo("dmm"),
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrInfo("<ID> [INFO-PROF]"),
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	rootCmd := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(info.NewCommand())
	rootCmd.SetArgs([]string{"info", "--profile", "info-prof"})

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout, "Profile: Info Profile (info-prof)")
	assert.Contains(t, stdout, "Profile source dir:")
	assert.Contains(t, stdout, "Profile destination dir:")
	assert.Contains(t, stdout, "Priority: [dmm]")
	assert.Contains(t, stdout, "<ID> [INFO-PROF]")

	rootMissing := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	rootMissing.PersistentFlags().String("config", configPath, "config file")
	rootMissing.AddCommand(info.NewCommand())
	rootMissing.SetArgs([]string{"info", "--profile", "does-not-exist"})
	err = rootMissing.Execute()
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		rootEnv := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
		rootEnv.PersistentFlags().String("config", "configs/config.yaml", "config file")
		rootEnv.AddCommand(info.NewCommand())
		var out bytes.Buffer
		rootEnv.SetOut(&out)
		rootEnv.SetArgs([]string{"info"})
		require.NoError(t, rootEnv.Execute())
		assert.Contains(t, out.String(), "Config file: "+configPath)
	})

	t.Run("profile output propagates writer failures", func(t *testing.T) {
		writeErr := errors.New("profile line write failed")
		for _, prefix := range []string{
			"Profile: ",
			"Profile source dir: ",
			"Profile destination dir: ",
		} {
			t.Run(prefix, func(t *testing.T) {
				w := &updateLineFailWriter{prefix: prefix, err: writeErr}
				rootFail := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
				rootFail.PersistentFlags().String("config", configPath, "config file")
				rootFail.SetOut(w)
				rootFail.AddCommand(info.NewCommand())
				rootFail.SetArgs([]string{"info", "--profile", "info-prof"})
				err := rootFail.Execute()
				require.ErrorIs(t, err, writeErr)
			})
		}
	})
}
