package sort_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/sort"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createSortFixture(t *testing.T, withMedia bool) (string, *config.Config, *testutil.LocalScraperFixture) {
	t.Helper()
	var fixture *testutil.LocalScraperFixture
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		fixture = testutil.ConfigureLocalScraper(t, c, withMedia)
		c.Output.Download.DownloadExtrafanart = false
	})
	return path, cfg, fixture
}

func runSortViaRoot(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(sort.NewCommand())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"sort"}, args...))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func TestRun_LinkModeFlags(t *testing.T) {
	for _, tc := range []struct {
		name, linkMode, wantErr, wantOut string
		move, useConfig                  bool
	}{
		{"move with hard link rejected", "hard", "--link-mode can only be used when --move is disabled", "", true, false},
		{"invalid link-mode rejected", "invalid", "invalid", "", false, false},
		{"soft link mode", "soft", "", "SOFTLINK", false, true},
		{"hard link mode", "hard", "", "HARDLINK", false, true},
		{"none link mode with move", "none", "", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			var configPath string
			if tc.useConfig {
				configPath, _, _ = createSortFixture(t, false)
			}
			cmd := sort.NewCommand()
			if tc.move {
				require.NoError(t, cmd.Flags().Set("move", "true"))
			}
			require.NoError(t, cmd.Flags().Set("link-mode", tc.linkMode))
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			err := sort.Run(cmd, []string{tmpDir}, configPath)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantOut != "" {
				assert.Contains(t, buf.String(), tc.wantOut)
			}
		})
	}
}

func TestRun_NoNfoNoDownload(t *testing.T) {
	tmpDir := t.TempDir()
	configPath, _, _ := createSortFixture(t, true)
	testutil.CreateTestVideoFile(t, tmpDir, "GOOD-444.mp4")
	cmd := sort.NewCommand()
	for k, v := range map[string]string{"nfo": "false", "download": "false", "extrafanart": "true"} {
		require.NoError(t, cmd.Flags().Set(k, v))
	}
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	require.NoError(t, sort.Run(cmd, []string{tmpDir}, configPath))
	out := buf.String()
	for _, s := range []string{"Metadata found: 1", "Files organized: 1", "Sort complete!"} {
		assert.Contains(t, out, s)
	}
	assert.FileExists(t, filepath.Join(tmpDir, "GOOD-444", "GOOD-444.mp4"))
	assert.NotContains(t, out, "NFOs generated:")
	assert.NoFileExists(t, filepath.Join(tmpDir, "GOOD-444", "GOOD-444.nfo"))
	assert.NoDirExists(t, filepath.Join(tmpDir, "GOOD-444", "extrafanart"))
}

func TestSortCommand_ProfileDefaultsAndCLIFlagPrecedence(t *testing.T) {
	rootDir := t.TempDir()
	srcDir, profDest, cliDest := filepath.Join(rootDir, "src"), filepath.Join(rootDir, "prof-dest"), filepath.Join(rootDir, "cli-dest")
	for _, d := range []string{srcDir, profDest, cliDest} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	configPath, cfg, fixture := createSortFixture(t, true)
	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	bTrue, sNFO, sFolder := true, "<ID>.prof.nfo", "<ID> [PROF]"
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "sort-prof-1", Slug: "vr", Name: "VR Profile", SourceDir: srcDir, DestinationDir: profDest,
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &bTrue, FilenameTemplate: &sNFO}},
			Output:   &profile.OutputOverride{FolderFormat: &sFolder, MoveFiles: &bTrue, DownloadExtrafanart: &bTrue},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	t.Run("missing positional path and profile rejected before bootstrap", func(t *testing.T) {
		_, err := runSortViaRoot(t, testutil.UnreachableConfigPath(t))
		require.ErrorContains(t, err, "source path argument is required unless --profile is provided")
	})
	t.Run("defaults source_dir and destination_dir and applies overrides", func(t *testing.T) {
		testutil.CreateTestVideoFile(t, srcDir, "GOOD-401.mp4")
		out, err := runSortViaRoot(t, configPath, "--profile", "vr", "--force-update")
		require.NoError(t, err)
		assert.Contains(t, out, "Profile: VR Profile (vr)")
		assert.Contains(t, out, "Operation: MOVE")
		assert.NoFileExists(t, filepath.Join(srcDir, "GOOD-401.mp4"))
		assert.FileExists(t, filepath.Join(profDest, "GOOD-401 [PROF]", "GOOD-401.mp4"))
		assert.FileExists(t, filepath.Join(profDest, "GOOD-401 [PROF]", "GOOD-401.prof.nfo"))
		gotImg, err := os.ReadFile(filepath.Join(profDest, "GOOD-401 [PROF]", "extrafanart", "fanart1.jpg"))
		require.True(t, err == nil && bytes.Equal(fixture.ImageData, gotImg))
		db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		jobs, err := db.Repositories().JobRepo.List(context.Background())
		require.True(t, err == nil && len(jobs) > 0 && jobs[0].ProfileID == "sort-prof-1")
	})
	t.Run("CLI flags override profile defaults", func(t *testing.T) {
		testutil.CreateTestVideoFile(t, srcDir, "GOOD-402.mp4")
		out, err := runSortViaRoot(t, configPath, "--profile", "vr", "--dest", cliDest, "--move=false", "--nfo=false", "--extrafanart=false", "--force-update")
		require.NoError(t, err)
		assert.Contains(t, out, "Operation: COPY")
		assert.FileExists(t, filepath.Join(srcDir, "GOOD-402.mp4"))
		assert.FileExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "GOOD-402.mp4"))
		assert.NoFileExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "GOOD-402.prof.nfo"))
		assert.NoDirExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "extrafanart"))
	})
	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		out, err := runSortViaRoot(t, "configs/config.yaml", "--profile", "vr", "--dry-run")
		require.NoError(t, err)
		assert.Contains(t, out, "Profile: VR Profile (vr)")
	})
}
