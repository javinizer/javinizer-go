package update

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runUpdateViaRoot(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"update"}, args...))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func assertUpdateVideoUnchanged(t *testing.T, source, video string) {
	t.Helper()
	data, err := os.ReadFile(video)
	require.True(t, err == nil && string(data) == "dummy video content")
	entries, err := os.ReadDir(source)
	require.True(t, err == nil && len(entries) == 1 && entries[0].Name() == filepath.Base(video))
}

func createOfflineUpdateConfig(t *testing.T, withMedia bool, customize ...func(*config.Config)) (string, *testutil.LocalScraperFixture) {
	t.Helper()
	var fixture *testutil.LocalScraperFixture
	path, _ := testutil.CreateTestConfig(t, func(cfg *config.Config) {
		fixture = testutil.ConfigureLocalScraper(t, cfg, withMedia)
		for _, apply := range customize {
			apply(cfg)
		}
	})
	return path, fixture
}

func TestUpdateValidationAndHelpers(t *testing.T) {
	result := nfo.ResolveNFOFilename(nil, &models.Movie{ID: "../../../etc/passwd"}, nfo.NFONameConfig{FilenameTemplate: "<ID>.nfo"})
	assert.True(t, !bytes.Contains([]byte(result), []byte("../")) && bytes.Contains([]byte(result), []byte(".nfo")))

	cmd := NewCommand()
	cmd.SetArgs([]string{"--force-overwrite", "--preserve-nfo", t.TempDir()})
	assert.ErrorContains(t, cmd.Execute(), "--force-overwrite and --preserve-nfo cannot be used together")

	cmd = NewCommand()
	require.NoError(t, cmd.Flags().Set("overwrite-existing-media", "true"))
	require.NoError(t, cmd.Flags().Set("download", "false"))
	assert.EqualError(t, Run(cmd, []string{t.TempDir()}, ""), "--overwrite-existing-media requires --download=true")
}

func TestRun_Integration_DownloadMediaEnabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	tmpDir := t.TempDir()
	configPath, fixture := createOfflineUpdateConfig(t, true)
	videoFile := testutil.CreateTestVideoFile(t, tmpDir, "IPX-123.mp4")
	cmd := NewCommand()
	for k, v := range map[string]string{"download": "true", "extrafanart": "true", "dry-run": "false"} {
		_ = cmd.Flags().Set(k, v)
	}
	require.NoError(t, Run(cmd, []string{tmpDir}, configPath))
	assert.Equal(t, []string{"IPX-123"}, fixture.SearchIDs())
	assert.Positive(t, fixture.ImageRequests())
	assert.FileExists(t, filepath.Join(tmpDir, "IPX-123.nfo"))
	imageData, err := os.ReadFile(filepath.Join(tmpDir, "extrafanart", "fanart1.jpg"))
	require.True(t, err == nil && bytes.Equal(fixture.ImageData, imageData))
	assert.FileExists(t, videoFile)
}

func TestUpdateCommandRejectsInvalidMergeStrategiesBeforeBootstrap(t *testing.T) {
	for _, tc := range []struct{ name, flag, wantErr, wantOut string }{
		{"preset", "--preset=invalid", "invalid preset", "Using preset: invalid\n"},
		{"scalar", "--scalar-strategy=invalid", `invalid scalar strategy "invalid"`, ""},
		{"array", "--array-strategy=invalid", `invalid array strategy "invalid"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, stateDir := t.TempDir(), t.TempDir()
			video := testutil.CreateTestVideoFile(t, source, "FAIL-001.mp4")
			configPath := filepath.Join(stateDir, "config.yaml")
			t.Setenv("JAVINIZER_HOME", t.TempDir())
			t.Setenv("JAVINIZER_TEMP_DIR", t.TempDir())
			t.Setenv("JAVINIZER_DB", filepath.Join(stateDir, "javinizer.db"))
			t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
			out, err := runUpdateViaRoot(t, "", source, "--config", configPath, tc.flag)
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, tc.wantOut, out)
			entries, err := os.ReadDir(stateDir)
			require.True(t, err == nil && len(entries) == 0)
			assertUpdateVideoUnchanged(t, source, video)
		})
	}
}

func TestUpdateCommandReportsAllFailedBatchWithoutWritingMedia(t *testing.T) {
	for k, v := range map[string]string{"JAVINIZER_E2E_SCRAPERS": "true", "JAVINIZER_DB": "", "JAVINIZER_TEMP_DIR": "", "JAVINIZER_R18DEV_DUMP_PATH": "", "JAVINIZER_HOME": t.TempDir()} {
		t.Setenv(k, v)
	}
	source, tempDir := t.TempDir(), t.TempDir()
	video := testutil.CreateTestVideoFile(t, source, "FAIL-001.mp4")
	configPath, cfg := testutil.CreateTestConfig(t, func(cfg *config.Config) {
		cfg.Database.LogLevel, cfg.System.TempDir, cfg.Matching.Extensions, cfg.Matching.MinSizeMB = "silent", tempDir, []string{".mp4"}, 0
		cfg.Metadata.R18DevDump.Enabled, cfg.Metadata.Translation.Enabled, cfg.Scrapers.ScrapeActress = false, false, false
		cfg.Output.Download = config.OutputDownloadConfig{}
	})
	out, err := runUpdateViaRoot(t, "", source, "--config", configPath, "--download=false")
	require.NoError(t, err)
	for _, s := range []string{"e2emock: movie FAIL-001 not found", "Updated: 0, Failed: 1\n", "No metadata found\n"} {
		assert.Contains(t, out, s)
	}
	for _, s := range []string{"No files to process", "NFO Merge Summary", "Generated ", "Update complete!"} {
		assert.NotContains(t, out, s)
	}
	assertUpdateVideoUnchanged(t, source, video)
	require.FileExists(t, cfg.Database.DSN)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	jobs, err := db.Repositories().JobRepo.List(context.Background())
	require.True(t, err == nil && len(jobs) == 1 && jobs[0].Update && jobs[0].TotalFiles == 1 && jobs[0].Completed == 0 && jobs[0].Failed == 1)
	assert.Contains(t, out, "Batch Job: "+jobs[0].ID)
}

func TestUpdateCommand_ProfileResolutionAndOverrides(t *testing.T) {
	for k, v := range map[string]string{"JAVINIZER_DB": "", "JAVINIZER_TEMP_DIR": "", "JAVINIZER_R18DEV_DUMP_PATH": "", "JAVINIZER_HOME": t.TempDir()} {
		t.Setenv(k, v)
	}
	srcDir := t.TempDir()
	videoPath := testutil.CreateTestVideoFile(t, srcDir, "GOOD-777.mp4")
	configPath, _ := createOfflineUpdateConfig(t, false, func(c *config.Config) {
		c.Database.LogLevel, c.Matching.Extensions, c.Matching.MinSizeMB = "silent", []string{".mp4"}, 0
		c.Output.Download = config.OutputDownloadConfig{}
	})
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	bTrue, sTpl, sTitle := true, "<ID>.custom.nfo", "[UPD-PROF] <ID>"
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "upd-prof-id", Slug: "upd-prof", Name: "Update Profile", SourceDir: srcDir,
		Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: &bTrue, FilenameTemplate: &sTpl, DisplayTitle: &sTitle}}},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	_, err = runUpdateViaRoot(t, testutil.UnreachableConfigPath(t))
	require.ErrorContains(t, err, "source path argument is required unless --profile is provided")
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
	require.True(t, err == nil && len(jobs) == 1 && jobs[0].ProfileID == "upd-prof-id" && jobs[0].Update)

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		out, err := runUpdateViaRoot(t, "configs/config.yaml", "--profile", "upd-prof", "--dry-run")
		require.True(t, err == nil && bytes.Contains([]byte(out), []byte("Profile: Update Profile (upd-prof)")))
	})
}
