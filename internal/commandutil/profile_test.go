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
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.MkdirAll(dst, 0o755))
	for _, v := range videos {
		testutil.CreateTestVideoFile(t, src, v)
	}
	return src, dst
}

func badTranslationOverrides() profile.ProfileOverrides {
	return profile.ProfileOverrides{Metadata: &profile.MetadataOverride{Translation: &profile.TranslationOverride{Enabled: boolPtrTest(true), Provider: strPtrTest("openai")}}}
}

func runSortBatch(t *testing.T, opts BatchCommandOptions) string {
	t.Helper()
	if opts.Resolved == nil {
		opts.Resolved = &workflow.ResolvedSeamStrings{}
	}
	opts.CommandLabel, opts.ActionVerb, opts.CompletionMessage = "Javinizer Sort", "Processing files", "Sort complete!"
	var buf bytes.Buffer
	require.NoError(t, RunBatchCommand(context.Background(), &buf, opts))
	return buf.String()
}

func setupProfileBatchEnv(t *testing.T, withMedia bool, customize func(*config.Config)) (string, *config.Config, *database.DB, []byte) {
	t.Helper()
	for _, k := range []string{"JAVINIZER_DB", "JAVINIZER_TEMP_DIR", "JAVINIZER_R18DEV_DUMP_PATH"} {
		t.Setenv(k, "")
	}
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "false")
	t.Setenv("JAVINIZER_HOME", t.TempDir())
	imageData := []byte{0xff, 0xd8, 0xff, 0xd9}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/movies/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/movies/")
			movie := map[string]any{"code": id, "base_code": id, "title": "Profile fixture " + id, "genres": []map[string]any{{"id": 1, "name": "Drama"}}}
			if withMedia {
				movie["sample_images"] = []string{srv.URL + "/synthetic.jpg"}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"movie": movie})
			return
		}
		if r.URL.Path == "/synthetic.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(imageData)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	configPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		configureMinimalBatchConfig(c, filepath.Join(root, "javinizer.db"))
		c.System.TempDir = filepath.Join(root, "temp")
		c.Metadata.R18DevDump.Enabled, c.Metadata.Translation.Enabled = false, false
		reg := scraperutil.NewScraperRegistry()
		scraper.RegisterAll(reg)
		for name := range reg.GetAllDefaults() {
			s := c.Scrapers.Override(name)
			s.Enabled = name == "libredmm"
			s.SetEnabledPresence(true)
		}
		c.Scrapers.Priority, c.Scrapers.ScrapeActress = []string{"libredmm"}, false
		c.Scrapers.Override("libredmm").BaseURL = srv.URL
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
	for _, fn := range []func() error{
		func() error { _, e := OpenProfileDB(ctx, nil); return e },
		func() error { _, e := LoadProfileFromRepo(ctx, nil, "any"); return e },
		func() error { _, e := LoadProfileByKeyWithDB(ctx, nil, "any"); return e },
		func() error { _, e := LoadProfileByKey(ctx, nil, "any"); return e },
		func() error { _, _, e := ResolveEffectiveConfig(nil, nil, nil, "ctx"); return e },
	} {
		require.Error(t, fn())
	}
	configPath, cfg, db, _ := setupProfileBatchEnv(t, false, nil)
	repo := database.NewProfileRepository(db)
	var nilCtx context.Context
	_, err := LoadProfileFromRepo(ctx, repo, "  ")
	require.ErrorIs(t, err, ErrProfileNotFound)
	_, err = LoadProfileFromRepo(nilCtx, repo, "does-not-exist")
	require.ErrorIs(t, err, ErrProfileNotFound)

	badDBCfg := cfg.Clone()
	badDBCfg.Database.DSN = filepath.Join(testutil.UnreachableConfigPath(t), "nested.db")
	_, err = OpenProfileDB(nilCtx, badDBCfg)
	require.Error(t, err)
	require.NoError(t, db.DB.Exec("INSERT INTO profiles (id, slug, name, version, overrides) VALUES (?, ?, ?, ?, ?)", "corrupt-prof-id", "corrupt-prof", "Corrupt Prof", 1, "{not-json").Error)
	_, err = LoadProfileFromRepo(ctx, repo, "corrupt-prof")
	require.ErrorContains(t, err, "failed to decode profile")

	seeded := seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-1", Slug: "vr-4k", Name: "VR 4K", SourceDir: "/src/vr", DestinationDir: "/dst/vr",
		Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [VR]")}},
	})
	bySlug, err := LoadProfileByKey(ctx, cfg, "vr-4k")
	require.NoError(t, err)
	byName, err := LoadProfileByKeyWithDB(ctx, db, "VR 4K")
	require.NoError(t, err)
	byID, err := LoadProfileFromRepo(ctx, repo, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, [3]string{seeded.ID, seeded.ID, "vr-4k"}, [3]string{bySlug.ID, byName.ID, byID.Slug})

	plainCfg, plainProf, err := ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "", func(c *config.Config) { c.Output.Template.FolderFormat = "<ID> [CLI]" })
	require.NoError(t, err)
	assert.True(t, plainProf == nil && plainCfg.Output.Template.FolderFormat == "<ID> [CLI]")
	mergedCfg, loadedProf, err := ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "vr-4k", func(c *config.Config) {
		assert.Equal(t, "<ID> [VR]", c.Output.Template.FolderFormat)
		c.Output.Template.FileFormat = "<ID>-CLI"
	})
	require.NoError(t, err)
	require.True(t, loadedProf != nil)
	assert.Equal(t, [3]string{"vr-4k", "<ID> [VR]", "<ID>-CLI"}, [3]string{loadedProf.Slug, mergedCfg.Output.Template.FolderFormat, mergedCfg.Output.Template.FileFormat})

	clearPrio := func(c *config.Config) { c.Scrapers.Priority = []string{} }
	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "missing-slug", nil)
	require.ErrorIs(t, err, ErrProfileNotFound)
	_, _, err = ResolveCLIConfigWithProfile(ctx, testutil.UnreachableConfigPath(t), "invalid cfg", "vr-4k", nil)
	require.Error(t, err)
	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "", clearPrio)
	require.ErrorContains(t, err, "invalid cfg")
	_, _, err = ResolveCLIConfigWithProfile(ctx, configPath, "invalid cfg", "vr-4k", clearPrio)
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
	inherited, _, err := ResolveEffectiveConfig(cfg, &profile.Profile{ID: "ep", Slug: "ep", Name: "EP", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Priority: strSliceTest()}}}, nil, "invalid cfg")
	require.NoError(t, err)
	assert.Equal(t, cfg.Scrapers.Priority, inherited.Scrapers.Priority)
	_, _, err = ResolveEffectiveConfig(cfg, seeded, clearPrio, "invalid cfg")
	require.ErrorContains(t, err, "invalid cfg")
	require.NoError(t, db.DB.Exec("DROP TABLE profiles").Error)
	_, err = LoadProfileFromRepo(ctx, repo, "vr-4k")
	require.ErrorContains(t, err, "failed to load profile")
}

func TestRunBatchCommand_ProfileDefaultsErrorsAndPrecedence(t *testing.T) {
	srcDir, dstDir := mkSrcDst(t, "GOOD-101.mp4")
	configPath, cfg, db, _ := setupProfileBatchEnv(t, false, nil)
	prof := seedCLIProfile(t, db, &profile.Profile{
		ID: "prof-sort-id", Slug: "vr-sort", Name: "VR Sort", SourceDir: srcDir, DestinationDir: dstDir, SelectedScrapers: []string{"libredmm"},
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: boolPtrTest(true), FilenameTemplate: strPtrTest("<ID>.vr.nfo")}},
			Output:   &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [VR]"), MoveFiles: boolPtrTest(true), DownloadCover: boolPtrTest(false)},
		},
	})
	out := runSortBatch(t, BatchCommandOptions{ConfigFile: configPath, Profile: "vr-sort", Recursive: true, ForceUpdate: true, OperationLabel: "COPY"})
	assertSubstrings(t, out, []string{"Profile: VR Sort (vr-sort)", "Operation: MOVE", "Destination: " + dstDir}, nil)
	assert.NoFileExists(t, filepath.Join(srcDir, "GOOD-101.mp4"))
	assert.FileExists(t, filepath.Join(dstDir, "GOOD-101 [VR]", "GOOD-101.mp4"))
	assert.FileExists(t, filepath.Join(dstDir, "GOOD-101 [VR]", "GOOD-101.vr.nfo"))
	jobs, err := openAssertionDB(t, cfg.Database.DSN).Repositories().JobRepo.List(context.Background())
	require.NoError(t, err)
	require.True(t, len(jobs) == 1 && jobs[0].ProfileID == prof.ID)

	for _, p := range []*profile.Profile{
		{ID: "prof-no-src", Slug: "no-src", Name: "No Source"},
		{ID: "prof-move", Slug: "move-prof", Name: "Move Prof", SourceDir: t.TempDir(), Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{MoveFiles: boolPtrTest(true)}}},
		{ID: "prof-nodl", Slug: "no-dl", Name: "No Download", SourceDir: t.TempDir(), Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{DownloadCover: boolPtrTest(false), DownloadPoster: boolPtrTest(false), DownloadExtrafanart: boolPtrTest(false), DownloadTrailer: boolPtrTest(false), DownloadActress: boolPtrTest(false)}}},
		{ID: "prof-bad-scrape", Slug: "bad-scrape", Name: "Bad Scrape", Overrides: badTranslationOverrides()},
		{ID: "prof-bad-org", Slug: "bad-org", Name: "Bad Org", Overrides: badTranslationOverrides()},
		{ID: "prof-bad-regex", Slug: "bad-regex", Name: "Bad Regex", Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: boolPtrTest(true), RegexPattern: strPtrTest("[invalid")}}},
	} {
		seedCLIProfile(t, db, p)
	}
	hardLink, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{LinkMode: "hard"})
	require.NoError(t, err)
	regexSrc, _ := mkSrcDst(t, "GOOD-304.mp4")
	for _, tc := range []struct {
		name, wantErr string
		opts          BatchCommandOptions
		wantIs        error
	}{
		{"missing source", "source path is required", BatchCommandOptions{ConfigFile: configPath, Profile: "no-src", Resolved: &workflow.ResolvedSeamStrings{}}, nil},
		{"missing profile", "", BatchCommandOptions{ConfigFile: configPath, Profile: "missing-profile", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, ErrProfileNotFound},
		{"missing org profile", "", BatchCommandOptions{ConfigFile: configPath, Profile: "no-src", OrganizeProfile: "missing-org", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, ErrProfileNotFound},
		{"move conflicts link-mode", "--link-mode can only be used when --move is disabled", BatchCommandOptions{ConfigFile: configPath, Profile: "move-prof", Resolved: hardLink}, nil},
		{"overwrite-existing-media needs download", "--overwrite-existing-media requires --download=true", BatchCommandOptions{ConfigFile: configPath, Profile: "no-dl", SkipOrganize: true, OverwriteExistingMedia: true, Resolved: &workflow.ResolvedSeamStrings{}}, nil},
		{"invalid scrape overrides", "invalid merged config", BatchCommandOptions{ConfigFile: configPath, Profile: "bad-scrape", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, nil},
		{"invalid org overrides", "invalid merged config", BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "bad-org", SourcePath: t.TempDir(), Resolved: &workflow.ResolvedSeamStrings{}}, nil},
		{"invalid matcher regex", "file_matching.regex_pattern is invalid", BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "bad-regex", SourcePath: regexSrc, Resolved: &workflow.ResolvedSeamStrings{}, CommandLabel: "Javinizer Sort", ActionVerb: "Processing files", CompletionMessage: "Sort complete!"}, nil},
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
		block := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(block, []byte("x"), 0o600))
		badCfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = filepath.Join(block, "profiles.db") })
		require.ErrorContains(t, RunBatchCommand(context.Background(), io.Discard, BatchCommandOptions{ConfigFile: badCfgPath, Profile: "any", Resolved: &workflow.ResolvedSeamStrings{}}), "failed to create database directory")
	})

	var hdrBuf bytes.Buffer
	(&defaultBatchCommandPresenter{}).OnHeader(&hdrBuf, BatchCommandOptions{CommandLabel: "Javinizer Sort", SourcePath: "/s", Destination: "/d"})
	assertSubstrings(t, hdrBuf.String(), nil, []string{"Profile:", "Organize Profile:"})

	s1, d1 := mkSrcDst(t, "GOOD-301.mp4")
	seedCLIProfile(t, db, &profile.Profile{ID: "prof-same", Slug: "same-prof", Name: "Same Prof", SourceDir: s1, DestinationDir: d1})
	assertSubstrings(t, runSortBatch(t, BatchCommandOptions{ConfigFile: configPath, Profile: "same-prof", OrganizeProfile: "Same Prof", ForceUpdate: true}), []string{"Profile: Same Prof (same-prof)"}, []string{"Organize Profile:"})
	assert.FileExists(t, filepath.Join(d1, "GOOD-301", "GOOD-301.mp4"))

	s2, d2 := mkSrcDst(t, "GOOD-302.mp4")
	seedCLIProfile(t, db, &profile.Profile{ID: "prof-org-only", Slug: "org-only", Name: "Org Only", DestinationDir: d2, Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{FolderFormat: strPtrTest("<ID> [ORGONLY]")}}})
	assertSubstrings(t, runSortBatch(t, BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "org-only", SourcePath: s2, ForceUpdate: true}), []string{"Organize Profile: Org Only (org-only)"}, []string{"\nProfile:"})
	assert.FileExists(t, filepath.Join(d2, "GOOD-302 [ORGONLY]", "GOOD-302.mp4"))

	s3, _ := mkSrcDst(t)
	videoPath := testutil.CreateTestVideoFile(t, s3, "GOOD-303.mp4")
	cfgPath3, _, db3, _ := setupProfileBatchEnv(t, true, nil)
	seedCLIProfile(t, db3, &profile.Profile{ID: "prof-file-src", Slug: "file-src", Name: "File Src", SourceDir: videoPath, Overrides: profile.ProfileOverrides{
		Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{Enabled: boolPtrTest(false)}},
		Output:   &profile.OutputOverride{DownloadExtrafanart: boolPtrTest(true)},
	}})
	f, tr := false, true
	out = runSortBatch(t, BatchCommandOptions{ConfigFile: cfgPath3, Profile: "file-src", MoveFilesOverride: &f, GenerateNFOOverride: &tr, DownloadMediaOverride: &f, DownloadExtrafanartOverride: &f, ForceUpdate: true})
	assert.Contains(t, out, "Destination: "+s3)
	assert.FileExists(t, filepath.Join(s3, "GOOD-303", "GOOD-303.mp4"))
	assert.FileExists(t, filepath.Join(s3, "GOOD-303", "GOOD-303.nfo"))
	assert.NoDirExists(t, filepath.Join(s3, "GOOD-303", "extrafanart"))

	for _, tc := range []struct{ name, slug, profName, linkMode, wantLabel, wantOp string }{
		{"hardlink same slug", "vr-label", "vr-label", "hard", "Profile: vr-label\n", "Operation: HARDLINK"},
		{"softlink same slug", "vr-label", "vr-label", "soft", "Profile: vr-label\n", "Operation: SOFTLINK"},
		{"empty slug", "", "Legacy Name", "", "Profile: Legacy Name\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sl, dl := mkSrcDst(t)
			if tc.slug == "" {
				dl = ""
			}
			cp, _, dbl, _ := setupProfileBatchEnv(t, false, nil)
			seedCLIProfile(t, dbl, &profile.Profile{ID: "p-" + tc.name, Slug: tc.slug, Name: tc.profName, SourceDir: sl, DestinationDir: dl})
			resolved, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{LinkMode: tc.linkMode})
			require.NoError(t, err)
			out := runSortBatch(t, BatchCommandOptions{ConfigFile: cp, Profile: tc.profName, Resolved: resolved})
			assert.Contains(t, out, tc.wantLabel)
			if tc.wantOp != "" {
				assert.Contains(t, out, tc.wantOp)
			}
		})
	}
	t.Run("organize-profile with E2E scrapers enabled", func(t *testing.T) {
		se, de := mkSrcDst(t, "IPX-535.mp4")
		t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
		seedCLIProfile(t, db, &profile.Profile{ID: "prof-e2e-org", Slug: "e2e-org", Name: "E2E Org", DestinationDir: de})
		assert.Contains(t, runSortBatch(t, BatchCommandOptions{ConfigFile: configPath, OrganizeProfile: "e2e-org", SourcePath: se, DryRun: true}), "Organize Profile: E2E Org (e2e-org)")
	})
}

func TestOpenDBOpenCLIDBAndScrapersFlag(t *testing.T) {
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
	cfgPath, envDB := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "env-override.sqlite")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+filepath.Join(dir, "disk.sqlite")+"\nscrapers:\n  r18dev:\n    base_url: ftp://invalid.example\n"), 0o600))
	t.Setenv("JAVINIZER_DB", envDB)
	cliCfg, cliDB, err := OpenCLIDB(context.Background(), cfgPath)
	require.NoError(t, err)
	defer func() { _ = cliDB.Close() }()
	assert.Equal(t, envDB, cliCfg.Database.DSN)
	assert.FileExists(t, envDB)

	badCfg, badParent, dbErrCfg := filepath.Join(dir, "bad.yaml"), filepath.Join(dir, "blocker"), filepath.Join(dir, "dberr.yaml")
	require.NoError(t, os.WriteFile(badCfg, []byte(":\tinvalid"), 0o600))
	_, _, err = OpenCLIDB(context.Background(), badCfg)
	require.ErrorContains(t, err, "failed to load config:")
	require.NoError(t, os.WriteFile(badParent, []byte("file"), 0o600))
	require.NoError(t, os.WriteFile(dbErrCfg, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+filepath.Join(badParent, "sub.db")+"\n"), 0o600))
	t.Setenv("JAVINIZER_DB", "")
	_, _, err = OpenCLIDB(context.Background(), dbErrCfg)
	require.ErrorContains(t, err, "failed to initialize dependencies:")

	p := &profile.Profile{SelectedScrapers: []string{"dmm"}}
	for _, tc := range []struct {
		name       string
		args, want []string
	}{{"inherit", nil, []string{"dmm"}}, {"clear", []string{"--scrapers="}, []string{}}, {"override", []string{"--scrapers=r18dev,dmm"}, []string{"r18dev", "dmm"}}} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().StringSlice("scrapers", nil, "")
			require.NoError(t, cmd.ParseFlags(tc.args))
			req := ScrapersFlag(cmd)
			got := p.ResolveSelectedScrapers(req)
			require.Equal(t, tc.want, got)
			if len(got) > 0 {
				got[0] = "changed"
			}
			require.Equal(t, tc.want, p.ResolveSelectedScrapers(req))
		})
	}
	require.Nil(t, (*profile.Profile)(nil).ResolveSelectedScrapers(nil))
}
