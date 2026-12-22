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

func createSortFixture(t *testing.T, withMedia bool) (string, *config.Config, []byte) {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_TEMP_DIR", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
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
			movie := map[string]any{"code": id, "base_code": id, "title": "Synthetic sort fixture " + id}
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
			s := c.Scrapers.Override(name)
			s.Enabled = name == "libredmm"
			s.SetEnabledPresence(true)
		}
		c.Scrapers.Priority = []string{"libredmm"}
		c.Scrapers.Override("libredmm").BaseURL = server.URL
		c.Scrapers.ScrapeActress = false
	})
	return path, cfg, imageData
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

	configPath, cfg, imageData := createSortFixture(t, true)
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
