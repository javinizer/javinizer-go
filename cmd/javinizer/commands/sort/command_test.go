package sort_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/sort"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_LinkModeFlags(t *testing.T) {
	tests := []struct {
		name           string
		move           bool
		linkMode       string
		useConfig      bool
		wantErrContain string
		wantOutContain string
	}{
		{"move with hard link rejected", true, "hard", false, "--link-mode can only be used when --move is disabled", ""},
		{"invalid link-mode rejected", false, "invalid", false, "invalid", ""},
		{"soft link mode", false, "soft", true, "", "SOFTLINK"},
		{"hard link mode", false, "hard", true, "", "HARDLINK"},
		{"none link mode with move", true, "none", true, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			var configPath string
			if tc.useConfig {
				configPath, _ = createOfflineSortConfig(t, nil)
			}
			cmd := sort.NewCommand()
			if tc.move {
				require.NoError(t, cmd.Flags().Set("move", "true"))
			}
			require.NoError(t, cmd.Flags().Set("link-mode", tc.linkMode))
			buf := new(bytes.Buffer)
			cmd.SetOut(buf)

			err := sort.Run(cmd, []string{tmpDir}, configPath)
			if tc.wantErrContain != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrContain)
				return
			}
			require.NoError(t, err)
			if tc.wantOutContain != "" {
				assert.Contains(t, buf.String(), tc.wantOutContain)
			}
		})
	}
}

func TestRun_NoNfoNoDownload(t *testing.T) {
	tmpDir := t.TempDir()
	configPath, _ := createLocalMediaSortConfig(t)
	testutil.CreateTestVideoFile(t, tmpDir, "GOOD-444.mp4")

	cmd := sort.NewCommand()
	require.NoError(t, cmd.Flags().Set("nfo", "false"))
	require.NoError(t, cmd.Flags().Set("download", "false"))
	require.NoError(t, cmd.Flags().Set("extrafanart", "true"))
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	require.NoError(t, sort.Run(cmd, []string{tmpDir}, configPath))
	output := buf.String()
	assertSortCompleted(t, output, tmpDir, "GOOD-444")
	assert.NotContains(t, output, "NFOs generated:")
	assert.NoFileExists(t, filepath.Join(tmpDir, "GOOD-444", "GOOD-444.nfo"))
	assert.NoDirExists(t, filepath.Join(tmpDir, "GOOD-444", "extrafanart"))
}

func createOfflineSortConfig(t *testing.T, customize func(*config.Config)) (string, *config.Config) {
	t.Helper()
	path, cfg, _ := createSortFixture(t, false, customize)
	return path, cfg
}

func createLocalMediaSortConfig(t *testing.T) (string, []byte) {
	t.Helper()
	path, _, imageData := createSortFixture(t, true, nil)
	return path, imageData
}

// createSortFixture exercises the real CLI bootstrap, scan, scrape, organize,
// NFO and summary paths. Only LibreDMM is enabled and its JSON endpoint is a
// loopback server. Optional artwork uses an image generated in memory on that
// same server; video fixtures contain only dummy bytes. No real media is used.
//
// Do not use the e2emock scraper here: its reserved e2e.invalid artwork URLs
// still cause DNS lookups during scrape-phase poster generation, even when
// apply-phase downloads are disabled. These fixtures instead omit poster URLs.
func createSortFixture(t *testing.T, withMedia bool, customize func(*config.Config)) (string, *config.Config, []byte) {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_TEMP_DIR", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
	// Keep artifact staging's per-user sealing key in the fixture too.
	t.Setenv("JAVINIZER_HOME", t.TempDir())

	var encoded bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	require.NoError(t, jpeg.Encode(&encoded, img, nil))
	imageData := encoded.Bytes()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/movies/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/movies/")
			movie := map[string]any{
				"code":      id,
				"base_code": id,
				"title":     "Synthetic sort fixture " + id,
			}
			if withMedia {
				movie["sample_images"] = []string{server.URL + "/synthetic.jpg"}
			}
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"movie": movie}))
		case r.URL.Path == "/synthetic.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, err := w.Write(imageData)
			assert.NoError(t, err)
		default:
			t.Errorf("unexpected fixture request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	tempDir := t.TempDir()
	path, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.LogLevel = "silent"
		c.System.TempDir = tempDir
		c.Metadata.R18DevDump.Enabled = false
		c.Metadata.Translation.Enabled = false
		c.Matching.MinSizeMB = 0
		c.Output.Template.FolderFormat = "<ID>"
		c.Output.Template.SubfolderFormat = []string{}
		c.Output.Template.FileFormat = "<ID>"
		c.Output.Download.DownloadCover = false
		c.Output.Download.DownloadPoster = false
		c.Output.Download.DownloadExtrafanart = false
		c.Output.Download.DownloadTrailer = false
		c.Output.Download.DownloadActress = false
		reg := scraperutil.NewScraperRegistry()
		scraper.RegisterAll(reg)
		for name := range reg.GetAllDefaults() {
			settings := c.Scrapers.Override(name)
			settings.Enabled = name == "libredmm"
			settings.SetEnabledPresence(true)
		}
		c.Scrapers.Priority = []string{"libredmm"}
		c.Scrapers.Override("libredmm").BaseURL = server.URL
		c.Scrapers.ScrapeActress = false
		if customize != nil {
			customize(c)
		}
	})
	return path, cfg, imageData
}

func assertSortCompleted(t *testing.T, output, dest, id string) {
	t.Helper()
	assert.Contains(t, output, "Metadata found: 1")
	assert.Contains(t, output, "Files organized: 1")
	assert.Contains(t, output, "Sort complete!")
	assert.FileExists(t, filepath.Join(dest, id, id+".mp4"))
}

func boolPtrSort(v bool) *bool    { return &v }
func strPtrSort(v string) *string { return &v }

func seedSortProfile(t *testing.T, cfg *config.Config, p *profile.Profile) *profile.Profile {
	t.Helper()
	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	decoded, err := profile.DecodeModel(m)
	require.NoError(t, err)
	return decoded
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

func TestSortCommand_ProfileDefaultsAndCLIFlagPrecedence(t *testing.T) {
	rootDir := t.TempDir()
	srcDir := filepath.Join(rootDir, "src")
	profDest := filepath.Join(rootDir, "prof-dest")
	cliDest := filepath.Join(rootDir, "cli-dest")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(profDest, 0o755))
	require.NoError(t, os.MkdirAll(cliDest, 0o755))

	configPath, cfg, imageData := createSortFixture(t, true, nil)
	seedSortProfile(t, cfg, &profile.Profile{
		ID:             "sort-prof-1",
		Slug:           "vr",
		Name:           "VR Profile",
		SourceDir:      srcDir,
		DestinationDir: profDest,
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					Enabled:          boolPtrSort(true),
					FilenameTemplate: strPtrSort("<ID>.prof.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat:        strPtrSort("<ID> [PROF]"),
				MoveFiles:           boolPtrSort(true),
				DownloadExtrafanart: boolPtrSort(true),
			},
		},
	})

	t.Run("missing positional path and profile rejected before bootstrap", func(t *testing.T) {
		_, err := runSortViaRoot(t, testutil.UnreachableConfigPath(t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "source path argument is required unless --profile is provided")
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
		require.NoError(t, err)
		assert.Equal(t, imageData, gotImg)

		db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		jobs, err := db.Repositories().JobRepo.List(context.Background())
		require.NoError(t, err)
		require.NotEmpty(t, jobs)
		assert.Equal(t, "sort-prof-1", jobs[0].ProfileID)
	})

	t.Run("CLI flags override profile defaults", func(t *testing.T) {
		testutil.CreateTestVideoFile(t, srcDir, "GOOD-402.mp4")

		out, err := runSortViaRoot(t, configPath,
			"--profile", "vr",
			"--dest", cliDest,
			"--move=false",
			"--nfo=false",
			"--extrafanart=false",
			"--force-update",
		)
		require.NoError(t, err)
		assert.Contains(t, out, "Operation: COPY")
		assert.FileExists(t, filepath.Join(srcDir, "GOOD-402.mp4"))
		assert.FileExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "GOOD-402.mp4"))
		assert.NoFileExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "GOOD-402.prof.nfo"))
		assert.NoDirExists(t, filepath.Join(cliDest, "GOOD-402 [PROF]", "extrafanart"))
	})

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", "configs/config.yaml", "config file")
		root.AddCommand(sort.NewCommand())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{"sort", "--profile", "vr", "--dry-run"})
		require.NoError(t, root.ExecuteContext(context.Background()))
		assert.Contains(t, out.String(), "Profile: VR Profile (vr)")
	})
}
