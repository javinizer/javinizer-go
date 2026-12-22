package info

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func init() { scraper.RegisterAll(scraperutil.NewScraperRegistry()) }

type failAfterNWriter struct {
	bytes.Buffer
	failAt, writes, failures int
	prefix                   string
	err                      error
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.failAt > 0 && w.writes >= w.failAt {
		return 0, errors.New("forced write failure")
	}
	if w.prefix != "" && strings.HasPrefix(string(p), w.prefix) {
		w.failures++
		return 0, w.err
	}
	return w.Buffer.Write(p)
}

func newInfoRoot(configPath string, out, errOut io.Writer, args ...string) *cobra.Command {
	root := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	cmd := NewCommand()
	if out != nil {
		cmd.SetOut(out)
		root.SetOut(out)
	}
	if errOut != nil {
		cmd.SetErr(errOut)
		root.SetErr(errOut)
	}
	root.AddCommand(cmd)
	root.SetArgs(append([]string{"info"}, args...))
	return root
}

func TestPrintUpdateStatus_Disabled(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.VersionCheckEnabled = false
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	require.NoError(t, printUpdateStatus(cmd, cfg))
	assert.Contains(t, out.String(), "Updates are disabled")
}

func TestRunInfo_WriteFailures_Exhaustive(t *testing.T) {
	t.Setenv("JAVINIZER_DATA_DIR", t.TempDir())
	configPath, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) { cfg.System.VersionCheckEnabled = true })
	counter := &failAfterNWriter{}
	require.NoError(t, newInfoRoot(configPath, counter, counter).Execute())
	require.Greater(t, counter.writes, 0)
	for failAt := 1; failAt <= counter.writes; failAt++ {
		t.Run(fmt.Sprintf("exhaustive_fail_at_write_%d", failAt), func(t *testing.T) {
			w := &failAfterNWriter{failAt: failAt}
			require.ErrorContains(t, newInfoRoot(configPath, w, w).Execute(), "forced write failure")
		})
	}
}

func TestInfoDependencyDirectoryFailurePreservesCause(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(parent, []byte("keep this file"), 0o600))
	t.Setenv("JAVINIZER_DB", "")
	configPath, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) { cfg.Database.DSN = filepath.Join(parent, "movies.db") })
	var out bytes.Buffer
	cmd := NewCommand()
	cmd.Flags().String("config", configPath, "config file")
	cmd.SetOut(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(nil)
	err := cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "failed to initialize dependencies: failed to create database directory:")
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	assert.True(t, pathErr.Path == parent && strings.Contains(out.String(), "Scrapers:") && !strings.Contains(out.String(), "Output:") && !strings.Contains(out.String(), "Update:"))
	contents, readErr := os.ReadFile(parent)
	require.True(t, readErr == nil && string(contents) == "keep this file")
}

func TestInfoCachedUpdateOutputPropagatesWriterFailure(t *testing.T) {
	orig := appversion.Version
	appversion.Version = "v1.0.0"
	t.Cleanup(func() { appversion.Version = orig })
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	lines := []string{"  - Last checked: ", "  - Latest version: ", "  - Update available: ", "  - Warning: Latest version is a prerelease"}
	for _, prefix := range append([]string{""}, lines...) {
		name := strings.TrimSpace(prefix)
		if name == "" {
			name = "successful cached status"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("JAVINIZER_DATA_DIR", dir)
			configPath, cfg := testutil.CreateTestConfig(t, func(cfg *config.Config) { cfg.System.VersionCheckEnabled = true })
			checkedAt, cachePath := time.Now().UTC().Format(time.RFC3339), filepath.Join(dir, "update_cache.json")
			data, err := json.Marshal(map[string]any{"version": "v2.0.0-rc1", "checked_at": checkedAt, "available": true, "prerelease": true, "source": string(update.UpdateSourceCached)})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(cachePath, data, 0o644))
			before, err := os.ReadFile(cachePath)
			require.NoError(t, err)
			writeErr := errors.New("update status output unavailable")
			w := &failAfterNWriter{prefix: prefix, err: writeErr}
			var stderr bytes.Buffer
			err = newInfoRoot(configPath, w, &stderr).ExecuteContext(t.Context())
			if prefix == "" {
				require.True(t, err == nil && w.failures == 0)
				for _, want := range []string{"Last checked: " + checkedAt, "Latest version: v2.0.0-rc1", "Update available: true", lines[3]} {
					assert.Contains(t, w.String(), want)
				}
			} else {
				require.True(t, errors.Is(err, writeErr) && w.failures == 1)
				failed := false
				for _, line := range lines {
					failed = failed || line == prefix
					assert.Equal(t, !failed, strings.Contains(w.String(), line))
				}
			}
			assert.True(t, stderr.String() == "" && strings.Contains(w.String(), "Output:") && strings.Contains(w.String(), "Current version: v1.0.0"))
			after, err := os.ReadFile(cachePath)
			require.True(t, err == nil && bytes.Equal(before, after))
			_, err = os.Stat(cfg.Database.DSN + "-wal")
			assert.True(t, os.IsNotExist(err))
		})
	}
}

func TestInfoCommand_WithProfile(t *testing.T) {
	t.Setenv("JAVINIZER_DB", "")
	configPath, cfg := testutil.CreateTestConfig(t, func(cfg *config.Config) {
		cfg.Scrapers.Priority, cfg.Output.Template.FolderFormat = []string{"r18dev", "dmm"}, "<ID>"
	})
	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	folder, prio := "<ID> [INFO-PROF]", []string{"dmm"}
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "info-prof-id", Slug: "info-prof", Name: "Info Profile",
		SourceDir: filepath.Join(t.TempDir(), "src"), DestinationDir: filepath.Join(t.TempDir(), "dst"),
		Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Priority: &prio}, Output: &profile.OutputOverride{FolderFormat: &folder}},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, newInfoRoot(configPath, nil, nil, "--profile", "info-prof").Execute()) })
	for _, want := range []string{"Profile: Info Profile (info-prof)", "Profile source dir:", "Profile destination dir:", "Priority: [dmm]", "<ID> [INFO-PROF]"} {
		assert.Contains(t, stdout, want)
	}
	require.ErrorIs(t, newInfoRoot(configPath, nil, nil, "--profile", "does-not-exist").Execute(), commandutil.ErrProfileNotFound)
	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		var out bytes.Buffer
		require.NoError(t, newInfoRoot("configs/config.yaml", &out, nil).Execute())
		assert.Contains(t, out.String(), "Config file: "+configPath)
	})
	t.Run("profile output propagates writer failures", func(t *testing.T) {
		writeErr := errors.New("profile line write failed")
		for _, prefix := range []string{"Profile: ", "Profile source dir: ", "Profile destination dir: "} {
			t.Run(prefix, func(t *testing.T) {
				require.ErrorIs(t, newInfoRoot(configPath, &failAfterNWriter{prefix: prefix, err: writeErr}, nil, "--profile", "info-prof").Execute(), writeErr)
			})
		}
	})
}
