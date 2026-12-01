package sort_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/sort"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

func boolPtrSort(v bool) *bool           { return &v }
func strPtrSort(v string) *string        { return &v }
func strSliceSort(v ...string) *[]string { s := append([]string{}, v...); return &s }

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

func TestSortCommand_SplitScrapeAndOrganizeProfile(t *testing.T) {
	rootDir := t.TempDir()
	srcDir := filepath.Join(rootDir, "src")
	scrapeDest := filepath.Join(rootDir, "scrape-dest")
	orgDest := filepath.Join(rootDir, "org-dest")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(scrapeDest, 0o755))
	require.NoError(t, os.MkdirAll(orgDest, 0o755))
	testutil.CreateTestVideoFile(t, srcDir, "GOOD-505.mp4")

	configPath, cfg, _ := createSortFixture(t, false, nil)
	seedSortProfile(t, cfg, &profile.Profile{
		ID:             "prof-scrape",
		Slug:           "scrape-prof",
		Name:           "Scrape Profile",
		SourceDir:      srcDir,
		DestinationDir: scrapeDest,
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Priority: strSliceSort("libredmm"),
			},
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					Enabled:          boolPtrSort(false),
					FilenameTemplate: strPtrSort("<ID>.from-scrape.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrSort("<ID> [FROM-SCRAPE]"),
				MoveFiles:    boolPtrSort(true),
			},
		},
	})
	seedSortProfile(t, cfg, &profile.Profile{
		ID:             "prof-org",
		Slug:           "org-prof",
		Name:           "Organize Profile",
		DestinationDir: orgDest,
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					Enabled:          boolPtrSort(true),
					FilenameTemplate: strPtrSort("<ID>.from-org.nfo"),
				},
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrSort("<ID> [FROM-ORG]"),
				MoveFiles:    boolPtrSort(false),
			},
		},
	})

	out, err := runSortViaRoot(t, configPath,
		"--profile", "scrape-prof",
		"--organize-profile", "org-prof",
		"--force-update",
	)
	require.NoError(t, err)
	assert.Contains(t, out, "Profile: Scrape Profile (scrape-prof)")
	assert.Contains(t, out, "Organize Profile: Organize Profile (org-prof)")
	assert.Contains(t, out, "Operation: COPY")
	assert.FileExists(t, filepath.Join(srcDir, "GOOD-505.mp4"))
	assert.FileExists(t, filepath.Join(orgDest, "GOOD-505 [FROM-ORG]", "GOOD-505.mp4"))
	assert.FileExists(t, filepath.Join(orgDest, "GOOD-505 [FROM-ORG]", "GOOD-505.from-org.nfo"))
	assert.NoDirExists(t, filepath.Join(scrapeDest, "GOOD-505 [FROM-SCRAPE]"))
}
