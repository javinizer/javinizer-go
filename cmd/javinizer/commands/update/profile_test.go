package update_test

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/update"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

func boolPtrUpd(v bool) *bool    { return &v }
func strPtrUpd(v string) *string { return &v }

func runUpdateViaRoot(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(update.NewCommand())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"update"}, args...))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func TestUpdateCommand_ProfileResolutionAndOverrides(t *testing.T) {
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_TEMP_DIR", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())

	srcDir := t.TempDir()
	videoPath := filepath.Join(srcDir, "GOOD-777.mp4")
	require.NoError(t, os.WriteFile(videoPath, []byte("fake video"), 0o644))

	configPath, _ := createOfflineUpdateConfig(t, false, func(c *config.Config) {
		c.Database.LogLevel = "silent"
		c.Matching.Extensions = []string{".mp4"}
		c.Matching.MinSizeMB = 0
		c.Output.Download.DownloadCover = false
		c.Output.Download.DownloadPoster = false
		c.Output.Download.DownloadExtrafanart = false
		c.Output.Download.DownloadTrailer = false
		c.Output.Download.DownloadActress = false
	})
	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	m, err := profile.EncodeModel(&profile.Profile{
		ID:        "upd-prof-id",
		Slug:      "upd-prof",
		Name:      "Update Profile",
		SourceDir: srcDir,
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					Enabled:          boolPtrUpd(true),
					FilenameTemplate: strPtrUpd("<ID>.custom.nfo"),
					DisplayTitle:     strPtrUpd("[UPD-PROF] <ID>"),
				},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	_, err = runUpdateViaRoot(t, testutil.UnreachableConfigPath(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "source path argument is required unless --profile is provided")

	out, err := runUpdateViaRoot(t, configPath, "--profile", "upd-prof")
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: Update Profile (upd-prof)")
	assert.Contains(t, out, "Update complete!")

	assert.FileExists(t, videoPath)
	nfoBytes, err := os.ReadFile(filepath.Join(srcDir, "GOOD-777.custom.nfo"))
	require.NoError(t, err)
	var parsed nfo.Movie
	require.NoError(t, xml.Unmarshal(nfoBytes, &parsed))
	assert.Equal(t, "[UPD-PROF] GOOD-777", parsed.Title)

	verifyDB, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = verifyDB.Close() }()
	jobs, err := verifyDB.Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, "upd-prof-id", jobs[0].ProfileID)
	assert.True(t, jobs[0].Update)

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", "configs/config.yaml", "config file")
		root.AddCommand(update.NewCommand())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{"update", "--profile", "upd-prof", "--dry-run"})
		require.NoError(t, root.ExecuteContext(context.Background()))
		assert.Contains(t, out.String(), "Profile: Update Profile (upd-prof)")
	})
}
