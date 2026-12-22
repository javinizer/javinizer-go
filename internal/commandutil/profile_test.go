package commandutil

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boolPtrTest(v bool) *bool           { return &v }
func strPtrTest(v string) *string        { return &v }
func strSliceTest(v ...string) *[]string { s := append([]string{}, v...); return &s }

func mkSrcDst(t *testing.T, videos ...string) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir, dstDir := filepath.Join(root, "src"), filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	for _, v := range videos {
		testutil.CreateTestVideoFile(t, srcDir, v)
	}
	return srcDir, dstDir
}

func badTranslationOverrides() profile.ProfileOverrides {
	return profile.ProfileOverrides{
		Metadata: &profile.MetadataOverride{
			Translation: &profile.TranslationOverride{Enabled: boolPtrTest(true), Provider: strPtrTest("openai")},
		},
	}
}

func setupProfileBatchEnv(t *testing.T, withMedia bool, customize func(*config.Config)) (string, *config.Config, *database.DB, []byte) {
	t.Helper()
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_TEMP_DIR", "")
	t.Setenv("JAVINIZER_R18DEV_DUMP_PATH", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())

	imageData := []byte{0xff, 0xd8, 0xff, 0xd9}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/movies/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/movies/")
			movie := map[string]any{
				"code": id, "base_code": id, "title": "Profile fixture " + id,
				"genres": []map[string]any{{"id": 1, "name": "Drama"}},
			}
			if withMedia {
				movie["sample_images"] = []string{server.URL + "/synthetic.jpg"}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"movie": movie})
		case r.URL.Path == "/synthetic.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(imageData)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	root := t.TempDir()
	configPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN = filepath.Join(root, "javinizer.db")
		c.Database.LogLevel = "silent"
		c.System.TempDir = filepath.Join(root, "temp")
		c.Metadata.R18DevDump.Enabled = false
		c.Metadata.Translation.Enabled = false
		c.Matching.MinSizeMB = 0
		c.Matching.Extensions = []string{".mp4"}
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

	db, err := OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return configPath, cfg, db, imageData
}

func seedCLIProfile(t *testing.T, db *database.DB, p *profile.Profile) *profile.Profile {
	t.Helper()
	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	decoded, err := profile.DecodeModel(m)
	require.NoError(t, err)
	return decoded
}

func TestProfileHelpers_LoadAndResolve(t *testing.T) {
	ctx := context.Background()
	_, err := OpenProfileDB(ctx, nil)
	require.Error(t, err)
	_, err = LoadProfileFromRepo(ctx, nil, "any")
	require.Error(t, err)
	_, err = LoadProfileByKeyWithDB(ctx, nil, "any")
	require.Error(t, err)
	_, err = LoadProfileByKey(ctx, nil, "any")
	require.Error(t, err)
	_, _, err = ResolveEffectiveConfig(nil, nil, nil, "ctx")
	require.Error(t, err)

	configPath, cfg, db, _ := setupProfileBatchEnv(t, false, nil)
	repo := database.NewProfileRepository(db)

	_, err = LoadProfileFromRepo(ctx, repo, "  ")
	require.ErrorIs(t, err, ErrProfileNotFound)
	var nilCtx context.Context
	_, err = LoadProfileFromRepo(nilCtx, repo, "does-not-exist")
	require.ErrorIs(t, err, ErrProfileNotFound)

	badDBCfg := cfg.Clone()
	badDBCfg.Database.DSN = filepath.Join(testutil.UnreachableConfigPath(t), "nested.db")
	_, err = OpenProfileDB(nilCtx, badDBCfg)
	require.Error(t, err)

	require.NoError(t, db.DB.Exec("INSERT INTO profiles (id, slug, name, version, overrides) VALUES (?, ?, ?, ?, ?)",
		"corrupt-prof-id", "corrupt-prof", "Corrupt Prof", 1, "{not-json").Error)
	_, err = LoadProfileFromRepo(ctx, repo, "corrupt-prof")
	require.ErrorContains(t, err, "failed to decode profile")

	seeded := seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-1", Slug: "vr-4k", Name: "VR 4K", SourceDir: "/src/vr", DestinationDir: "/dst/vr",
		Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [VR]")}},
	})

	bySlug, err := LoadProfileByKey(ctx, cfg, "vr-4k")
	require.NoError(t, err)
	assert.Equal(t, seeded.ID, bySlug.ID)
	byName, err := LoadProfileByKeyWithDB(ctx, db, "VR 4K")
	require.NoError(t, err)
	assert.Equal(t, seeded.ID, byName.ID)
	byID, err := LoadProfileFromRepo(ctx, repo, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, "vr-4k", byID.Slug)

	plainCfg, plainProf, err := ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "", func(c *config.Config) {
		c.Output.Template.FolderFormat = "<ID> [CLI]"
	})
	require.NoError(t, err)
	assert.Nil(t, plainProf)
	assert.Equal(t, "<ID> [CLI]", plainCfg.Output.Template.FolderFormat)

	mergedCfg, loadedProf, err := ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "vr-4k", func(c *config.Config) {
		assert.Equal(t, "<ID> [VR]", c.Output.Template.FolderFormat)
		c.Output.Template.FileFormat = "<ID>-CLI"
	})
	require.NoError(t, err)
	require.NotNil(t, loadedProf)
	assert.Equal(t, "vr-4k", loadedProf.Slug)
	assert.Equal(t, "<ID> [VR]", mergedCfg.Output.Template.FolderFormat)
	assert.Equal(t, "<ID>-CLI", mergedCfg.Output.Template.FileFormat)

	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "missing-slug", nil)
	require.ErrorIs(t, err, ErrProfileNotFound)
	_, _, err = ResolveCLIConfigWithProfile(ctx, testutil.UnreachableConfigPath(t), "invalid cfg", "vr-4k", nil)
	require.Error(t, err)
	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "", func(c *config.Config) { c.Scrapers.Priority = []string{} })
	require.ErrorContains(t, err, "invalid cfg")
	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "vr-4k", func(c *config.Config) { c.Scrapers.Priority = []string{} })
	require.ErrorContains(t, err, "invalid cfg")

	badTypeCfg := cfg.Clone()
	badTypeCfg.Database.Type = "unsupported"
	_, err = OpenProfileDB(ctx, badTypeCfg)
	require.ErrorContains(t, err, "failed to initialize database")

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = OpenProfileDB(canceledCtx, cfg)
	require.ErrorContains(t, err, "failed to run migrations")

	_, _, err = ResolveEffectiveConfig(cfg, &profile.Profile{ID: "bad-op", Slug: "bad-op", Name: "Bad Op", Overrides: badTranslationOverrides()}, nil, "invalid cfg")
	require.ErrorContains(t, err, "invalid merged config")

	emptyPrio := &profile.Profile{ID: "ep", Slug: "ep", Name: "EP", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Priority: strSliceTest()}}}
	inherited, _, err := ResolveEffectiveConfig(cfg, emptyPrio, nil, "invalid cfg")
	require.NoError(t, err)
	assert.Equal(t, cfg.Scrapers.Priority, inherited.Scrapers.Priority)

	_, _, err = ResolveEffectiveConfig(cfg, seeded, func(c *config.Config) { c.Scrapers.Priority = []string{} }, "invalid cfg")
	require.ErrorContains(t, err, "invalid cfg")

	require.NoError(t, db.DB.Exec("DROP TABLE profiles").Error)
	_, err = LoadProfileFromRepo(ctx, repo, "vr-4k")
	require.ErrorContains(t, err, "failed to load profile")
}

func TestRunBatchCommand_ProfileDefaultsAndCLIOverrides(t *testing.T) {
	srcDir, dstDir := mkSrcDst(t, "GOOD-101.mp4")
	configPath, cfg, db, _ := setupProfileBatchEnv(t, false, nil)
	prof := seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-sort-id", Slug: "vr-sort", Name: "VR Sort", SourceDir: srcDir, DestinationDir: dstDir,
		SelectedScrapers: []string{"libredmm"},
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: boolPtrTest(true), FilenameTemplate: strPtrTest("<ID>.vr.nfo")}},
			Output:   &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [VR]"), MoveFiles: boolPtrTest(true), DownloadCover: boolPtrTest(false)},
		},
	})

	var buf bytes.Buffer
	err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
		ConfigFile: configPath, Profile: "vr-sort", Recursive: true, ForceUpdate: true,
		Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort",
		OperationLabel: "COPY", ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
	})
	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "Profile: VR Sort (vr-sort)")
	assert.Contains(t, out, "Operation: MOVE")
	assert.Contains(t, out, "Destination: "+dstDir)
	assert.NoFileExists(t, filepath.Join(srcDir, "GOOD-101.mp4"))
	assert.FileExists(t, filepath.Join(dstDir, "GOOD-101 [VR]", "GOOD-101.mp4"))
	assert.FileExists(t, filepath.Join(dstDir, "GOOD-101 [VR]", "GOOD-101.vr.nfo"))

	jobs, err := openAssertionDB(t, cfg.Database.DSN).Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, prof.ID, jobs[0].ProfileID)
}

func TestRunBatchCommand_ProfileErrorsAndPresenter(t *testing.T) {
	configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
	seedCLIProfile(t, db, &profile.Profile{ID: "prof-no-src", Slug: "no-src", Name: "No Source"})
	seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-move", Slug: "move-prof", Name: "Move Prof", SourceDir: t.TempDir(),
		Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{MoveFiles: boolPtrTest(true)}},
	})
	seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-nodl", Slug: "no-dl", Name: "No Download", SourceDir: t.TempDir(),
		Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{
			DownloadCover: boolPtrTest(false), DownloadPoster: boolPtrTest(false),
			DownloadExtrafanart: boolPtrTest(false), DownloadTrailer: boolPtrTest(false), DownloadActress: boolPtrTest(false),
		}},
	})
	seedCLIProfile(t, db, &profile.Profile{ID: "prof-bad-scrape", Slug: "bad-scrape", Name: "Bad Scrape", Overrides: badTranslationOverrides()})
	seedCLIProfile(t, db, &profile.Profile{ID: "prof-bad-org", Slug: "bad-org", Name: "Bad Org", Overrides: badTranslationOverrides()})
	seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-bad-regex", Slug: "bad-regex", Name: "Bad Regex",
		Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: boolPtrTest(true), RegexPattern: strPtrTest("[invalid")}},
	})

	hardLink, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{LinkMode: "hard"})
	require.NoError(t, err)
	regexSrc, _ := mkSrcDst(t, "GOOD-304.mp4")

	for _, tc := range []struct {
		name    string
		opts    BatchCommandOptions
		wantErr string
		wantIs  error
	}{
		{"missing source", BatchCommandOptions{ConfigFile: configPath, Profile: "no-src", Resolved: &workflow.ResolvedSeamStrings{}}, "source path is required", nil},
		{"missing profile", BatchCommandOptions{ConfigFile: configPath, Profile: "missing-profile", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, "", ErrProfileNotFound},
		{"missing org profile", BatchCommandOptions{ConfigFile: configPath, Profile: "no-src", OrganizeProfile: "missing-org", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, "", ErrProfileNotFound},
		{"move conflicts link-mode", BatchCommandOptions{ConfigFile: configPath, Profile: "move-prof", Resolved: hardLink}, "--link-mode can only be used when --move is disabled", nil},
		{"overwrite-existing-media needs download", BatchCommandOptions{ConfigFile: configPath, Profile: "no-dl", SkipOrganize: true, OverwriteExistingMedia: true, Resolved: &workflow.ResolvedSeamStrings{}}, "--overwrite-existing-media requires --download=true", nil},
		{"invalid scrape overrides", BatchCommandOptions{ConfigFile: configPath, Profile: "bad-scrape", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, "invalid merged config", nil},
		{"invalid org overrides", BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "bad-org", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, "invalid merged config", nil},
		{"invalid matcher regex", BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "bad-regex", SourcePath: regexSrc, Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!"}, "file_matching.regex_pattern is invalid", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := RunBatchCommand(context.Background(), io.Discard, tc.opts)
			require.Error(t, err)
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			}
			if tc.wantErr != "" {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
		})
	}

	t.Run("OpenProfileDB failure propagated", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", "")
		t.Setenv("JAVINIZER_HOME", t.TempDir())
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o600))
		badCfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) {
			c.Database.DSN = filepath.Join(blockingFile, "profiles.db")
		})
		err := RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{
			ConfigFile: badCfgPath, Profile: "any", Resolved: &workflow.ResolvedSeamStrings{},
		})
		require.ErrorContains(t, err, "failed to create database directory")
	})

	var hdrBuf bytes.Buffer
	(&defaultBatchCommandPresenter{}).OnHeader(&hdrBuf, BatchCommandOptions{CommandLabel: "Javinizer Sort", SourcePath: "/s", Destination: "/d"})
	assert.NotContains(t, hdrBuf.String(), "Profile:")
	assert.NotContains(t, hdrBuf.String(), "Organize Profile:")
}

func TestRunBatchCommand_ProfileOverridePrecedenceAndEdgeCases(t *testing.T) {
	t.Run("same profile collapses cleanly", func(t *testing.T) {
		srcDir, dstDir := mkSrcDst(t, "GOOD-301.mp4")
		configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
		seedCLIProfile(t, db, &profile.Profile{ID: "prof-same", Slug: "same-prof", Name: "Same Prof", SourceDir: srcDir, DestinationDir: dstDir})

		var buf bytes.Buffer
		err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
			ConfigFile: configPath, Profile: "same-prof", OrganizeProfile: "Same Prof", ForceUpdate: true,
			Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort",
			ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		})
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "Profile: Same Prof (same-prof)")
		assert.NotContains(t, buf.String(), "Organize Profile:")
		assert.FileExists(t, filepath.Join(dstDir, "GOOD-301", "GOOD-301.mp4"))
	})

	t.Run("organize-profile only without scrape profile", func(t *testing.T) {
		srcDir, dstDir := mkSrcDst(t, "GOOD-302.mp4")
		configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
		seedCLIProfile(t, db, &profile.Profile{
			ID: "prof-org-only", Slug: "org-only", Name: "Org Only", DestinationDir: dstDir,
			Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [ORGONLY]")}},
		})

		var buf bytes.Buffer
		err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
			ConfigFile: configPath, OrganizeProfile: "org-only", SourcePath: srcDir, ForceUpdate: true,
			Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort",
			ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		})
		require.NoError(t, err)
		assert.NotContains(t, buf.String(), "\nProfile:")
		assert.Contains(t, buf.String(), "Organize Profile: Org Only (org-only)")
		assert.FileExists(t, filepath.Join(dstDir, "GOOD-302 [ORGONLY]", "GOOD-302.mp4"))
	})

	t.Run("file source falls back to parent dir and CLI overrides apply", func(t *testing.T) {
		srcDir, _ := mkSrcDst(t)
		videoPath := testutil.CreateTestVideoFile(t, srcDir, "GOOD-303.mp4")
		configPath, _, db, _ := setupProfileBatchEnv(t, true, nil)
		seedCLIProfile(t, db, &profile.Profile{
			ID: "prof-file-src", Slug: "file-src", Name: "File Src", SourceDir: videoPath,
			Overrides: profile.ProfileOverrides{
				Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: boolPtrTest(false)}},
				Output:   &profile.OutputOverride{DownloadExtrafanart: boolPtrTest(true)},
			},
		})

		f, tr := false, true
		var buf bytes.Buffer
		err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
			ConfigFile: configPath, Profile: "file-src",
			MoveFilesOverride: &f, GenerateNFOOverride: &tr, DownloadMediaOverride: &f, DownloadExtrafanartOverride: &f,
			ForceUpdate: true, Resolved: &workflow.ResolvedSeamStrings{},
			CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		})
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "Destination: "+srcDir)
		assert.FileExists(t, filepath.Join(srcDir, "GOOD-303", "GOOD-303.mp4"))
		assert.FileExists(t, filepath.Join(srcDir, "GOOD-303", "GOOD-303.nfo"))
		assert.NoDirExists(t, filepath.Join(srcDir, "GOOD-303", "extrafanart"))
	})

	t.Run("label formatting and link modes", func(t *testing.T) {
		for _, tc := range []struct {
			name, slug, profName, linkMode, wantLabel, wantOp string
		}{
			{"hardlink same slug", "vr-label", "vr-label", "hard", "Profile: vr-label\n", "Operation: HARDLINK"},
			{"softlink same slug", "vr-label", "vr-label", "soft", "Profile: vr-label\n", "Operation: SOFTLINK"},
			{"empty slug", "", "Legacy Name", "", "Profile: Legacy Name\n", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srcDir, dstDir := mkSrcDst(t)
				if tc.slug == "" {
					dstDir = ""
				}
				configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
				seedCLIProfile(t, db, &profile.Profile{ID: "p-" + tc.name, Slug: tc.slug, Name: tc.profName, SourceDir: srcDir, DestinationDir: dstDir})
				resolved, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{LinkMode: tc.linkMode})
				require.NoError(t, err)

				var buf bytes.Buffer
				err = RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
					ConfigFile: configPath, Profile: tc.profName, Resolved: resolved,
					CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
				})
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantLabel)
				if tc.wantOp != "" {
					assert.Contains(t, buf.String(), tc.wantOp)
				}
			})
		}
	})

	t.Run("organize-profile with E2E scrapers enabled", func(t *testing.T) {
		srcDir, dstDir := mkSrcDst(t, "IPX-535.mp4")
		configPath, _, db, _ := setupProfileBatchEnv(t, false, nil)
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		seedCLIProfile(t, db, &profile.Profile{ID: "prof-e2e-org", Slug: "e2e-org", Name: "E2E Org", DestinationDir: dstDir})

		var buf bytes.Buffer
		err := RunBatchCommand(context.Background(), &buf, BatchCommandOptions{
			ConfigFile: configPath, OrganizeProfile: "e2e-org", SourcePath: srcDir, DryRun: true,
			Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort",
			ActionVerb: "Processing files", CompletionMessage: "Sort complete!",
		})
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "Organize Profile: E2E Org (e2e-org)")
	})
}

func TestOpenDBAndOpenCLIDB(t *testing.T) {
	var nilCtx context.Context
	_, err := OpenDB(nilCtx, nil)
	require.Error(t, err)

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = filepath.Join(t.TempDir(), "seeded.db")
	db, err := OpenDB(nilCtx, cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	words, err := database.NewWordReplacementRepository(db).List(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, words)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	envDB := filepath.Join(dir, "env-override.sqlite")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+filepath.Join(dir, "disk.sqlite")+"\nscrapers:\n  r18dev:\n    base_url: ftp://invalid.example\n"), 0o600))
	t.Setenv("JAVINIZER_DB", envDB)
	cliCfg, cliDB, err := OpenCLIDB(context.Background(), cfgPath)
	require.NoError(t, err)
	defer func() { _ = cliDB.Close() }()
	assert.Equal(t, envDB, cliCfg.Database.DSN)
	_, err = os.Stat(envDB)
	require.NoError(t, err)

	badCfg := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badCfg, []byte(":\tinvalid"), 0o600))
	_, _, err = OpenCLIDB(context.Background(), badCfg)
	require.ErrorContains(t, err, "failed to load config:")

	badDBParent := filepath.Join(dir, "blocker")
	require.NoError(t, os.WriteFile(badDBParent, []byte("file"), 0o600))
	dbErrCfg := filepath.Join(dir, "dberr.yaml")
	require.NoError(t, os.WriteFile(dbErrCfg, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+filepath.Join(badDBParent, "sub.db")+"\n"), 0o600))
	t.Setenv("JAVINIZER_DB", "")
	_, _, err = OpenCLIDB(context.Background(), dbErrCfg)
	require.ErrorContains(t, err, "failed to initialize dependencies:")
}

func TestProfileScrapersFlag(t *testing.T) {
	p := &profile.Profile{SelectedScrapers: []string{"dmm"}}
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"inherit", nil, []string{"dmm"}},
		{"clear", []string{"--scrapers="}, []string{}},
		{"override", []string{"--scrapers=r18dev,dmm"}, []string{"r18dev", "dmm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().StringSlice("scrapers", nil, "")
			require.NoError(t, cmd.ParseFlags(tc.args))
			requested := ScrapersFlag(cmd)
			got := p.ResolveSelectedScrapers(requested)
			require.Equal(t, tc.want, got)
			if len(got) > 0 {
				got[0] = "changed"
			}
			require.Equal(t, tc.want, p.ResolveSelectedScrapers(requested))
		})
	}
	require.Nil(t, (*profile.Profile)(nil).ResolveSelectedScrapers(nil))
}
