package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp/syntax"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/scanner"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/template"
)

func g4Ok[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func g4NoErr(t *testing.T, errs ...error) {
	t.Helper()
	for _, e := range errs {
		require.NoError(t, e)
	}
}
func g4Stat(t *testing.T, fs afero.Fs, p string) os.FileInfo {
	t.Helper()
	return g4Ok(fs.Stat(p))
}
func g4OSStat(t *testing.T, p string) os.FileInfo { t.Helper(); return g4Ok(os.Stat(p)) }
func g4WriteAll(t *testing.T, fs afero.Fs, files map[string]string) {
	t.Helper()
	for p, b := range files {
		wfWrite(t, fs, p, b)
	}
}
func g4Revert(t *testing.T, fs afero.Fs, repo database.BatchFileOperationRepositoryInterface, job string) *history.RevertBatchResult {
	t.Helper()
	return g4Ok(history.NewReverter(fs, repo).RevertBatch(t.Context(), job))
}
func defaultMatch() models.FileMatchInfo {
	return models.FileMatchInfo{Path: "/source/input.mp4", MovieID: "TEST-001", Name: "input.mp4"}
}

type mockStrategyPlan struct {
	plan *organizer.OrganizePlan
	err  error
}

func (m *mockStrategyPlan) Plan(models.FileMatchInfo, *models.Movie, string, bool) (*organizer.OrganizePlan, error) {
	return m.plan, m.err
}
func (m *mockStrategyPlan) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	return nil, nil
}

type mockMatcherForPreview struct{ result *matcher.MatchResult }

func (m *mockMatcherForPreview) Match([]models.FileMatchInfo) []matcher.MatchResult {
	if m.result != nil {
		return []matcher.MatchResult{*m.result}
	}
	return nil
}
func (m *mockMatcherForPreview) MatchFile(models.FileMatchInfo) *matcher.MatchResult { return m.result }
func (m *mockMatcherForPreview) MatchString(string) string                           { return "" }

type g4MockScraper struct {
	name    string
	enabled bool
	result  *models.ScraperResult
	err     error
	before  func(context.Context) error
}

func (m *g4MockScraper) Name() string                                   { return m.name }
func (m *g4MockScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (m *g4MockScraper) IsEnabled() bool                                { return m.enabled }
func (m *g4MockScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: m.enabled}
}
func (m *g4MockScraper) Close() error { return nil }
func (m *g4MockScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	if m.before != nil {
		if err := m.before(ctx); err != nil {
			return nil, err
		}
	}
	return m.result, m.err
}

type g4MockScanner struct {
	res, filterRes, singleRes *scanner.ScanResult
	err                       error
}

func (m *g4MockScanner) Scan(string) (*scanner.ScanResult, error) { return m.res, m.err }
func (m *g4MockScanner) ScanWithFilter(context.Context, string, int, string) (*scanner.ScanResult, error) {
	if m.filterRes != nil {
		return m.filterRes, m.err
	}
	return m.res, m.err
}
func (m *g4MockScanner) ScanSingle(string) (*scanner.ScanResult, error) { return m.singleRes, m.err }
func (m *g4MockScanner) ScanSingleFromHandle(*os.File, string) (*scanner.ScanResult, error) {
	return m.singleRes, m.err
}

type g4MockMatcher struct{ results []matcher.MatchResult }

func (m *g4MockMatcher) Match([]models.FileMatchInfo) []matcher.MatchResult  { return m.results }
func (m *g4MockMatcher) MatchFile(models.FileMatchInfo) *matcher.MatchResult { return nil }
func (m *g4MockMatcher) MatchString(string) string                           { return "" }

type g4ErrRevertLog struct {
	noOpRevertLog
	err error
}

func (e g4ErrRevertLog) Complete(context.Context, OperationID, *ApplyResult) error { return e.err }
func (e g4ErrRevertLog) CompleteFailed(context.Context, OperationID, *ApplyResult) error {
	return e.err
}

func g4InMemoryDB(t *testing.T) *database.DB {
	t.Helper()
	db := g4Ok(database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}))
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func g4FactoryConfig(t *testing.T) workflowFactoryConfig {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	g4Ok(config.Prepare(cfg))
	return g4Ok(NewFactoryConfigFromRepos(cfg, scraperutil.NewScraperRegistry(), g4InMemoryDB(t).Repositories()))
}

func TestWorkflowCoreScrapeApplyAndFactory(t *testing.T) {
	t.Run("scrape apply multipart and edges", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		g4Ok(config.Prepare(cfg))
		db, reg, fs := g4InMemoryDB(t), scraperutil.NewScraperRegistry(), afero.NewMemMapFs()
		reg.RegisterInstance(&g4MockScraper{name: "mock", enabled: true, result: &models.ScraperResult{Source: "mock", ID: "TEST-001", Title: "Test Movie", Maker: "Studio"}})
		cfg.Scrapers.Priority = []string{"mock"}
		nc := nfo.NFONameConfigFromAppConfig(cfg)
		scraper, _, _ := buildScraper(scrape.ConfigFromAppConfig(cfg), aggregator.ConfigFromAppConfig(cfg), scrape.NewTranslatorFromApp(&cfg.Metadata.Translation), reg, db.Repositories().ContentRepos, db.Repositories().ReplacementRepos)
		eng := template.NewEngine()
		wf := &Workflow{
			scrape: newScrapeOrchestrator(scraper, database.NewMovieRepository(db), cfg.Metadata.NFO.Format.DisplayTitle, eng, nfo.NFONameConfig{}, nil),
			apply:  newApplyOrchestrator(fs, nil, downloader.NewDownloader(&http.Client{}, fs, downloader.ConfigFromAppConfig(cfg, nc), nil), nil, ApplyConfig{NFONameCfg: nc}, eng, noOpRevertLog{}, database.NewMovieTagRepository(db), nil),
		}
		_, _, err := wf.Scrape(context.Background(), scrape.ScrapeCmd{})
		assert.ErrorContains(t, err, "empty MovieID")
		_, err = wf.Apply(context.Background(), ApplyCmd{Match: defaultMatch()})
		assert.ErrorContains(t, err, "movie is nil")
		_, err = (&applyOrchImpl{}).Execute(context.Background(), ApplyCmd{Movie: &models.Movie{ID: "TEST-001"}, Match: defaultMatch()})
		assert.ErrorContains(t, err, "filesystem is nil")

		var steps []progress.ProgressStep
		ctx := progress.WithReporter(context.Background(), progress.ReporterFunc(func(step progress.ProgressStep, _ float64, _ string) { steps = append(steps, step) }))
		sr, _, err := wf.Scrape(ctx, scrape.ScrapeCmd{MovieID: "TEST-001"})
		require.NoError(t, err)
		g4Ok(wf.Apply(ctx, ApplyCmd{Movie: sr.Movie, Match: models.FileMatchInfo{Path: "/source/input.mp4", MovieID: "TEST-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-pt1"}, DestPath: "/dest", Organize: OrganizeOptions{Skip: true}, Download: true}))
		assert.Contains(t, steps, progress.ProgressStepDownload)

		repo := database.NewMovieRepository(db)
		_, meta, err := newScrapeOrchestrator(&mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "TEST-002", Title: "Re-translated"}, NeedsPersistence: true}}, repo, "", nil, nfo.NFONameConfig{}, nil).Execute(context.Background(), scrape.ScrapeCmd{MovieID: "TEST-002"})
		require.True(t, err == nil && !meta.NeedsPersistence && g4Ok(repo.FindByID(context.Background(), "TEST-002")) != nil)
		r, m, err := newScrapeOrchestrator(&mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "NILCTX-001"}, Status: scrape.StatusCompleted, TranslationWarning: "partial", TranslationWarningCode: "degraded"}}, nil, "", nil, nfo.NFONameConfig{}, nil).Execute(nil, scrape.ScrapeCmd{})
		require.True(t, err == nil && r != nil && m.TranslationWarning != nil && *m.TranslationWarning == "partial" && m.TranslationWarningCode == "degraded")
		_, _, err = newScrapeOrchestrator(nil, nil, "", nil, nfo.NFONameConfig{}, nil).Execute(context.Background(), scrape.ScrapeCmd{})
		require.ErrorContains(t, err, "scraper not configured")
		for _, def := range []bool{false, true} {
			r, m, err := newScrapeOrchestrator(&mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "F-1", ContentID: "f1", Title: "Fresh"}, Status: scrape.StatusCompleted}}, nil, "", nil, nfo.NFONameConfig{}, nil).Execute(context.Background(), scrape.ScrapeCmd{MovieID: "F-1", ForceRefresh: true, SkipPersist: def})
			require.True(t, err == nil && r.Movie.Title == "Fresh" && !m.Persisted)
		}
	})

	t.Run("factory lifecycles deps and errors", func(t *testing.T) {
		fc0, _ := NewFactoryConfigFromRepos(config.DefaultConfig(nil, nil), nil, database.Repositories{})
		_, err := NewWorkflowFactory(fc0)
		assert.ErrorContains(t, err, "matcher must not be nil")

		factory := g4Ok(NewWorkflowFactory(g4FactoryConfig(t)))
		assert.True(t, factory.Matcher() != nil && factory.Scanner() != nil && factory.PosterGen() != nil)
		factory.ReloadReplacementCaches(context.Background())
		var nilF *WorkflowFactory
		nilF.ReloadReplacementCaches(context.Background())
		wf1, wf2 := g4Ok(factory.NewWorkflow("j1")), g4Ok(factory.NewWorkflow("j2"))
		assert.NotEqual(t, fmt.Sprintf("%p", wf1), fmt.Sprintf("%p", wf2))
		_, err = g4Ok(factory.NewScrapeOnlyWorkflow()).ScanAndMatch(context.Background(), ScanAndMatchCmd{})
		assert.ErrorContains(t, err, "directory is required")
		_, _, err = factory.NewScanOnlyWorkflow().Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "TEST-001"})
		assert.ErrorContains(t, err, "scrape not configured")

		for _, tc := range []struct {
			n, want string
			clr     func(*workflowFactoryConfig)
		}{
			{"scraper", "scraper must not be nil", func(c *workflowFactoryConfig) { c.Scraper = nil }},
			{"organizer", "organizer must not be nil", func(c *workflowFactoryConfig) { c.Organizer = nil }},
			{"downloader", "downloader must not be nil", func(c *workflowFactoryConfig) { c.Downloader = nil }},
			{"movieRepo", "movieRepo must not be nil", func(c *workflowFactoryConfig) { c.MovieRepo = nil }},
			{"batchRepo", "batchFileOpRepo must not be nil", func(c *workflowFactoryConfig) { c.BatchFileOpRepo = nil }},
		} {
			c := g4FactoryConfig(t)
			tc.clr(&c)
			f := g4Ok(NewWorkflowFactory(c))
			_, err := f.NewWorkflow("j")
			assert.ErrorContains(t, err, tc.want, tc.n)
			if tc.n == "scraper" {
				_, err = f.NewScrapeOnlyWorkflow()
				assert.ErrorContains(t, err, tc.want)
				assert.NotNil(t, f.NewScanOnlyWorkflow())
			}
		}

		cfg, reg := config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry()
		partial, err := NewWorkflowFactoryFromRepos(cfg, reg, database.Repositories{})
		var sce *ScraperConstructionError
		require.True(t, partial != nil && errors.As(err, &sce) && partial.NewScanOnlyWorkflow() != nil)
		strict, err := NewStrictWorkflowFactoryFromRepos(cfg, reg, database.Repositories{})
		require.True(t, strict == nil && err.Error() == sce.Error())
		f, wf, err := NewScrapeOnlyWorkflowFromRepos(cfg, reg, database.Repositories{})
		require.True(t, f == nil && wf == nil && errors.As(err, &sce))

		cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, "[invalid"
		var synErr *syntax.Error
		strict, err = NewStrictWorkflowFactoryFromRepos(cfg, reg, database.Repositories{})
		require.True(t, strict == nil && errors.As(err, &synErr))
		f, wf, err = NewScrapeOnlyWorkflowFromRepos(cfg, reg, database.Repositories{})
		require.True(t, f == nil && wf == nil && errors.As(err, &synErr))

		g4Ok(g4Ok(NewStrictWorkflowFactoryFromRepos(config.DefaultConfig(nil, nil), reg, g4InMemoryDB(t).Repositories())).NewWorkflow("fixture"))
		inner := errors.New("inner")
		assert.Equal(t, inner, NewScraperConstructionError(inner).Unwrap())
	})
}

func TestWorkflowScanComparePreviewAndHelpers(t *testing.T) {
	fs, eng := afero.NewMemMapFs(), template.NewEngine()
	t.Run("scan compare noop and helpers", func(t *testing.T) {
		r := g4Ok(newScanAndMatchOrchestrator(&g4MockScanner{singleRes: &scanner.ScanResult{Files: []models.FileMatchInfo{{Path: "/v/DEF-456.mp4", Name: "DEF-456.mp4", Extension: ".mp4"}}}}, scanner.Config{}, fs, &g4MockMatcher{results: []matcher.MatchResult{{File: models.FileMatchInfo{Path: "/v/DEF-456.mp4"}, ID: "DEF-456"}}}, 100, nil).Execute(context.Background(), ScanAndMatchCmd{Directory: "/v"}))
		assert.Equal(t, "DEF-456", r.Files[0].MovieID)
		r = g4Ok(newScanAndMatchOrchestrator(&g4MockScanner{filterRes: &scanner.ScanResult{Files: []models.FileMatchInfo{{Path: "/v/T.mp4"}}}}, scanner.Config{}, fs, nil, 0, nil).Execute(context.Background(), ScanAndMatchCmd{Directory: "/v", Recursive: true, TimeoutSeconds: 5}))
		assert.Empty(t, r.Files[0].MovieID)
		assert.NotNil(t, g4Ok(newScanAndMatchOrchestrator(&g4MockScanner{filterRes: &scanner.ScanResult{Files: []models.FileMatchInfo{{Path: "/v/A.mp4"}}}}, scanner.Config{}, fs, &g4MockMatcher{results: []matcher.MatchResult{{File: models.FileMatchInfo{Path: "/v/A.mp4"}, ID: "A"}}}, 0, nil).Execute(nil, ScanAndMatchCmd{Directory: "/v", Recursive: true})))
		_, err := newScanAndMatchOrchestrator(nil, scanner.Config{}, fs, &g4MockMatcher{}, 0, nil).Execute(context.Background(), ScanAndMatchCmd{Directory: "/nope", Recursive: true})
		assert.Error(t, err)

		for _, tc := range []struct {
			want  string
			setup bool
			sc    scrape.ScraperInterface
			ctx   context.Context
			cmd   CompareCmd
		}{
			{"movie_id is required", false, nil, context.Background(), CompareCmd{NFOPath: "/t.nfo"}},
			{"nfo_path is required", false, nil, context.Background(), CompareCmd{MovieID: "T-1"}},
			{"scraper not configured", true, nil, context.Background(), CompareCmd{MovieID: "T-1", NFOPath: "/s/T-1.nfo", ScalarStrategy: nfo.PreferScraper}},
			{"scrape failed", true, &mockScraperInterface{err: errors.New("scrape failed")}, context.Background(), CompareCmd{MovieID: "T-1", NFOPath: "/s/T-1.nfo", ScalarStrategy: nfo.PreferScraper}},
			{"", false, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "T-1"}}}, nil, CompareCmd{MovieID: "T-1", NFOPath: "/s/T-1.nfo", ScalarStrategy: nfo.PreferScraper}},
		} {
			var cfs afero.Fs
			if tc.setup || tc.want == "" {
				cfs = afero.NewMemMapFs()
				if tc.setup {
					writeTestNFO(t, cfs, "/s/T-1.nfo", &models.Movie{ID: "T-1"})
				}
			}
			res, err := newCompareOrchestrator(cfs, tc.sc, nil).Execute(tc.ctx, tc.cmd)
			if tc.want != "" {
				assert.ErrorContains(t, err, tc.want)
			} else {
				require.True(t, err == nil && res != nil)
			}
		}
		_, err = newCompareOrchestrator(nil, nil, nil).Execute(context.Background(), CompareCmd{MovieID: "T-1", NFOPath: "/m.nfo"})
		require.EqualError(t, err, "filesystem not configured")
		_, err = newScanAndMatchOrchestrator(nil, scanner.Config{}, nil, nil, 100, nil).Execute(context.Background(), ScanAndMatchCmd{Directory: "/v"})
		require.EqualError(t, err, "filesystem not configured")

		for _, tc := range []struct {
			want string
			run  func() (any, error)
		}{
			{"apply not configured", func() (any, error) { return (noOpApplyOrchestrator{}).Execute(context.Background(), ApplyCmd{}) }},
			{"scan and match not configured", func() (any, error) {
				return (noOpScanAndMatchOrchestrator{}).Execute(context.Background(), ScanAndMatchCmd{})
			}},
			{"compare not configured", func() (any, error) {
				return (&Workflow{compare: noOpCompareOrchestrator{}}).Compare(context.Background(), CompareCmd{})
			}},
			{"preview not configured", func() (any, error) {
				return (&Workflow{preview: noOpPreviewOrchestrator{}}).Preview(context.Background(), PreviewCmd{})
			}},
		} {
			res, err := tc.run()
			assert.True(t, assert.Nil(t, res) && assert.ErrorContains(t, err, tc.want))
		}
		(&applyOrchImpl{revertLog: g4ErrRevertLog{err: errors.New("boom")}}).completeRevertLogWithState(context.Background(), "op-1", &applyPipelineState{}, false)
		snap := readNFOSnapshot(logging.GlobalLogger(), fs, "")
		assert.True(t, snap.Content == "" && snap.FoundPath == "" && actressKey(models.Actress{JapaneseName: "Test"}) != "")

		m := g4Ok(matcher.NewMatcher(&matcher.Config{}))
		assert.NotNil(t, newStrategyResolver(fs, &organizer.Config{OperationMode: operationmode.OperationModeOrganize}, m, eng)(operationmode.OperationModeOrganize))
		assert.NotNil(t, newStrategyResolver(fs, nil, m, eng)(operationmode.OperationModeOrganize))
		np, nps := generateNFOPaths(&models.Movie{ID: "ABC-123"}, []models.FileMatchInfo{
			{Path: "/s/ABC-123-cd1.mp4", Name: "ABC-123-cd1.mp4", MovieID: "ABC-123", IsMultiPart: true, PartSuffix: "-cd1"},
			{Path: "/s/ABC-123-cd2.mp4", Name: "ABC-123-cd2.mp4", MovieID: "ABC-123", IsMultiPart: true, PartSuffix: "-cd2"},
		}, nfo.NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true}, true, true, eng, "/out/ABC-123")
		assert.True(t, np != "" && len(nps) == 2)
		long := "/very/long/path/that/exceeds/the/maximum/allowed/length/for/a/file/path/"
		validatePathLengths(logging.GlobalLogger(), 50, eng, []string{long + "a.mp4"}, long+"t.nfo", []string{long + "t.nfo"}, long+"p.jpg", long+"f.jpg", "/short/ef", []string{"very_long_screenshot_name_that_exceeds.jpg"})
	})

	t.Run("preview basic and fast path", func(t *testing.T) {
		strat := &mockStrategyPlan{plan: &organizer.OrganizePlan{TargetDir: "/out/ABC-123", TargetPath: "/out/ABC-123/ABC-123.mp4", FolderName: "ABC-123", BaseFileName: "ABC-123"}}
		orch := newPreviewOrchestrator(fs, &mockMatcherForPreview{}, PreviewConfig{
			PathCfg:         PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: ".jpg", FanartFormat: ".jpg", TrailerFormat: ".mp4", ScreenshotFormat: ".jpg", ScreenshotFolder: "extrafanart"}},
			ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat },
			NFOEnabled:      true, Downloads: downloadToggles{Poster: true, Cover: true, Trailer: true}, OpMode: operationmode.OperationModeOrganize,
		}, nfo.NFONameConfig{}, eng, nil).(*previewOrchImpl)
		_, err := orch.Execute(context.Background(), PreviewCmd{})
		assert.ErrorContains(t, err, "movie is nil")
		res := g4Ok(orch.Execute(context.Background(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123", Title: "T"}, FileResults: []models.FileMatchInfo{{Path: ""}, {Path: "/s/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}}, Destination: "/out", OperationMode: operationmode.OperationModeOrganize}))
		assert.Equal(t, "ABC-123", res.FolderName)
		orch.previewCfg.NFOEnabled = false
		g4Ok(orch.Execute(context.Background(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123"}, FileResults: []models.FileMatchInfo{{Path: "/s/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}}, Destination: "/out", OperationMode: operationmode.OperationModeOrganize, ForceNFO: true}))
		res = g4Ok(newPreviewOrchestrator(fs, &mockMatcherForPreview{}, PreviewConfig{OpMode: operationmode.OperationModeInPlace}, nfo.NFONameConfig{}, eng, nil).Execute(context.Background(), PreviewCmd{Movie: &models.Movie{ID: "T-1"}, FileResults: []models.FileMatchInfo{{Name: "T-1.mp4", Extension: ".mp4", MovieID: "T-1"}}}))
		assert.Equal(t, operationmode.OperationModeInPlace, res.OperationMode)
	})
}

func TestDefaultArtifactSweepSecretKey_ColdStartConcurrencyAndPublishError(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "Javinizer", artifactStageSecretName)
	oldPath, oldPub := artifactSweepSecretPath, artifactSweepPublishKey
	t.Cleanup(func() { artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPub })
	artifactSweepSecretPath = func() (string, error) { return keyPath, nil }

	const workers = 16
	start := make(chan struct{})
	keys, errs := make([][]byte, workers), make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) { defer wg.Done(); <-start; keys[idx], errs[idx] = defaultArtifactSweepSecretKey() }(i)
	}
	close(start)
	wg.Wait()
	for i := range workers {
		require.True(t, errs[i] == nil && len(keys[i]) == artifactStageSecretBytes && bytes.Equal(keys[0], keys[i]))
	}
	require.Len(t, g4Ok(os.ReadDir(filepath.Dir(keyPath))), 1)

	keyPath2 := filepath.Join(t.TempDir(), "Javinizer", artifactStageSecretName)
	artifactSweepSecretPath = func() (string, error) { return keyPath2, nil }
	artifactSweepPublishKey = func(string, string) error { return errors.New("publish denied") }
	key, err := defaultArtifactSweepSecretKey()
	require.True(t, key == nil && assert.ErrorContains(t, err, "publish denied"))
	assert.Empty(t, g4Ok(os.ReadDir(filepath.Dir(keyPath2))))
}

func TestApplyPosterRecropAndForceRefreshOwnership(t *testing.T) {
	var src bytes.Buffer
	require.NoError(t, jpeg.Encode(&src, image.NewRGBA(image.Rect(0, 0, 100, 60)), nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(src.Bytes())
	}))
	defer srv.Close()
	matchFP := assetidentity.FromBytes(src.Bytes()).Fingerprint
	for _, fp := range []string{"", assetidentity.FromBytes([]byte("different")).Fingerprint, matchFP} {
		root, fs := t.TempDir(), afero.NewMemMapFs()
		bounds := &models.CropBounds{Width: .4, Height: 1, SourceFingerprint: fp}
		movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterURL: "https://review.test/a.jpg", PosterCropBounds: bounds, PosterCropSourceFull: true}}
		merged := &models.Movie{ID: movie.ID, Poster: models.PosterState{PosterURL: srv.URL + "/merged.jpg", ShouldCropPoster: true}}
		d := downloader.NewDownloader(srv.Client(), fs, &downloader.Config{DownloadPoster: true, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil)
		res, err := (&applyOrchImpl{fs: fs, downloader: d, nfoGen: &stubNFOGen{mergeResult: nfo.MergeWithExistingResult{Movie: merged, Merged: true}}, revertLog: noOpRevertLog{}}).Execute(context.Background(), ApplyCmd{Movie: movie, Match: models.FileMatchInfo{Path: filepath.Join(root, "movie.mp4"), MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{Skip: true}, Download: true})
		if fp == matchFP {
			require.True(t, err == nil && res.Steps.Downloaded)
		} else {
			require.True(t, errors.Is(err, downloader.ErrPosterRecropRequired) && len(res.DownloadPaths) == 0)
			wfNoExist(t, fs, filepath.Join(root, "CROP-1-poster.jpg"))
		}
		require.Equal(t, bounds, res.Movie.Poster.PosterCropBounds)
	}

	const cid = "refresh00101"
	makeRes := func(contentID, title string) *models.ScraperResult {
		return &models.ScraperResult{ID: "REFRESH-101", ContentID: contentID, Title: title, Source: "refresh-local", Actresses: []models.ActressInfo{
			{DMMID: 80101, FirstName: "First", LastName: "Reported"}, {DMMID: 80102, FirstName: "Second", LastName: "Actor"}, {DMMID: 80103, FirstName: "Third", LastName: "Actor"},
		}}
	}
	makeWF := func(db *database.DB, s models.Scraper) *Workflow {
		reg := scraperutil.NewScraperRegistry()
		reg.RegisterInstance(s)
		agg := aggregator.New(&aggregator.Config{Metadata: aggregator.MetadataConfigFromApp(&config.DefaultConfig(nil, nil).Metadata), ScrapersPriority: []string{s.Name()}}, nil, nil, nil)
		repo := database.NewMovieRepository(db)
		return &Workflow{scrape: newScrapeOrchestrator(scrape.New(reg, agg, database.NewActressRepository(db), repo, &scrape.Config{ScrapersPriority: []string{s.Name()}, ScrapeActress: true, ActressDBEnabled: true}, nil), repo, "", nil, nfo.NFONameConfig{}, nil)}
	}
	type snap struct {
		movie         *models.Movie
		collisions    []models.CreditCollision
		reassignments []models.MovieCreditReassignment
	}
	takeSnap := func(t *testing.T, db *database.DB) snap {
		var s snap
		s.movie = g4Ok(database.NewMovieRepository(db).FindByContentID(context.Background(), cid))
		g4NoErr(t, db.Where("movie_content_id = ?", cid).Order("id").Find(&s.collisions).Error, db.Where("movie_content_id = ?", cid).Order("id").Find(&s.reassignments).Error)
		return s
	}
	for _, deferred := range []bool{false, true} {
		ctx, dsn := context.Background(), filepath.Join(t.TempDir(), "refresh.db")
		db := g4OpenSQLite(t, dsn)
		actors := []models.Actress{{DMMID: 80101, FirstName: "First", LastName: "Canonical", Verified: true, Origin: "user"}, {DMMID: 80102, FirstName: "Second", LastName: "Actor", Verified: true, Origin: "user"}, {DMMID: 80103, FirstName: "Third", LastName: "Actor", Verified: true, Origin: "user"}, {DMMID: 80104, FirstName: "Correct", LastName: "Target", Verified: true, Origin: "user"}}
		for i := range actors {
			require.NoError(t, database.NewActressRepository(db).Create(ctx, &actors[i]))
		}
		res, _, err := makeWF(db, &g4MockScraper{name: "refresh-local", enabled: true, result: makeRes(cid, "Original")}).Scrape(ctx, scrape.ScrapeCmd{MovieID: "REFRESH-101"})
		require.NoError(t, err)
		credits, cids := database.NewMovieCreditRepository(db), map[uint]uint{}
		for _, c := range res.Movie.Credits {
			cids[c.ActressID] = c.ID
		}
		g4NoErr(t, credits.UpdateOverride(ctx, cids[actors[0].ID], "Movie Alias", true), credits.UpdateSuppressed(ctx, cids[actors[1].ID], true), credits.ReassignCredit(ctx, g4Ok(credits.FindByCreditID(ctx, cids[actors[2].ID])), actors[3].ID))
		repo := database.NewMovieRepository(db)
		g4Ok(repo.Upsert(ctx, &models.Movie{ID: "OTHER-101", ContentID: "other00101", Title: "Other", Credits: []models.MovieCredit{{Scraped: actors[0], CreditedName: "Other choice", OverrideName: "Other alias", UserOverride: true, Origin: "user"}}}))
		var before snap
		var other *models.Movie
		changeOwner := func(context.Context) error {
			g4NoErr(t, db.Model(&models.Movie{}).Where("content_id = ?", cid).Update("id", "FORMER-101").Error, db.Model(&models.Movie{}).Where("content_id = ?", "other00101").Update("id", "REFRESH-101").Error)
			before, other = takeSnap(t, db), g4Ok(repo.FindByContentID(ctx, "other00101"))
			return nil
		}
		srcM := &g4MockScraper{name: "refresh-local", enabled: true, result: makeRes("", "Wrong-owner")}
		if !deferred {
			srcM.before = changeOwner
		}
		r, meta, err := makeWF(db, srcM).Scrape(ctx, scrape.ScrapeCmd{MovieID: "REFRESH-101", ForceRefresh: true, SkipPersist: deferred})
		if deferred {
			require.True(t, err == nil && r.Movie.RefreshExpectedContentID == cid)
			require.NoError(t, changeOwner(ctx))
			_, err = database.UpsertWithDisplayTitle(ctx, repo, r.Movie.Clone(), nil, nil, meta.RenderDisplayTitle)
		}
		require.True(t, errors.Is(err, database.ErrMovieContentIDConflict) && db.Close() == nil)
		db = g4OpenSQLite(t, dsn)
		assert.True(t, assert.Equal(t, before, takeSnap(t, db)) && assert.Equal(t, other, g4Ok(database.NewMovieRepository(db).FindByContentID(ctx, other.ContentID))) && db.Close() == nil)
	}
}

func TestResolveSeamStrings(t *testing.T) {
	assert.Equal(t, ResolvedSeamStrings{OperationMode: operationmode.OperationModeOrganize, LinkMode: organizer.LinkModeNone, ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, *g4Ok(ResolveSeamStrings(SeamStringsInput{})))
	assert.Equal(t, ResolvedSeamStrings{OperationMode: operationmode.OperationModeInPlace, LinkMode: organizer.LinkModeHard, ScalarStrategy: nfo.PreferScraper}, *g4Ok(ResolveSeamStrings(SeamStringsInput{OperationMode: "in-place", LinkMode: "hard", ScalarStrategy: "prefer-scraper", ArrayStrategy: "replace"})))
	r := g4Ok(ResolveSeamStrings(SeamStringsInput{ScalarStrategy: "prefer-nfo", ArrayStrategy: "merge", Preset: "aggressive"}))
	assert.True(t, r.ScalarStrategy == nfo.PreferScraper && !r.ArrayStrategy)
	assert.Equal(t, organizer.LinkModeSoft, g4Ok(ResolveSeamStrings(SeamStringsInput{LinkMode: "soft"})).LinkMode)

	_, err := ResolveSeamStrings(SeamStringsInput{OperationMode: "bad", LinkMode: "bad", ScalarStrategy: "bad", ArrayStrategy: "bad", Preset: "bad"})
	for _, msg := range []string{"invalid operation mode", "invalid link mode", "unknown scalar strategy", "unknown array strategy", "invalid preset"} {
		assert.ErrorContains(t, err, msg)
	}
	for _, preset := range []string{" conservative ", "\tGAP-FILL\n", " aggressive\t"} {
		norm := g4Ok(ResolvePreset(preset))
		_, _, appErr := nfo.ApplyPresetTyped(preset, nfo.PreferNFO, true)
		got, err := ResolveSeamStrings(SeamStringsInput{Preset: preset})
		require.True(t, appErr != nil && got == nil && err.Error() == appErr.Error() && !errors.Is(err, ErrInvalidPreset))
		got = g4Ok(ResolveSeamStrings(SeamStringsInput{Preset: norm}))
		scalar, array, err := nfo.ApplyPresetTyped(norm, nfo.PreferNFO, true)
		require.True(t, err == nil && got.ScalarStrategy == scalar && got.ArrayStrategy == array)
	}
}

func TestCrossPackageCoverageEdges(t *testing.T) {
	ctx := context.Background()
	var nilReg *scraperutil.ScraperRegistry
	assert.Nil(t, nilReg.CollectDownloadProxyResolvers(nil))
	db := g4InMemoryDB(t)
	assert.Error(t, database.NewActressRepository(db).RenameIdentityFields(ctx, 0, "A", "B", "C", ""))
	cm := g4Ok(database.NewMovieRepository(db).Upsert(ctx, &models.Movie{ID: "COV-1", ContentID: "cov00001", Title: "T", Actresses: []models.Actress{{FirstName: "A", LastName: "B"}}}))
	if len(cm.Credits) > 0 {
		cr := database.NewMovieCreditRepository(db)
		g4NoErr(t, cr.UpdateOrderPinned(ctx, cm.Credits[0].ID, 1, true), cr.SetDisplayForceCanonical(ctx, cm.Credits[0].ID, true))
	}
	logging.CloseLogger()
	logging.CloseLogger()
	assert.Equal(t, "Solo", (&models.Actress{LastName: "Solo"}).FullName())
	assert.Equal(t, "reverted", models.RevertOutcomeReverted.String())
	assert.Equal(t, "anchor_missing", models.RevertReasonAnchorMissing.String())
	fmi := models.FileMatchInfo{Path: "/src/IPX-001.mp4", Name: "IPX-001.mp4", Extension: ".mp4", MovieID: "IPX-001"}
	_, orgErr := organizer.NewOrganizer(afero.NewMemMapFs(), &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", MaxPathLength: 5, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil).PlanOrganize(ctx, organizer.OrganizeCmd{Match: fmi, Movie: &models.Movie{ID: "IPX-001"}, DestDir: "/long/dest/path"})
	assert.Error(t, orgErr)
	subOrg := organizer.NewOrganizer(afero.NewMemMapFs(), &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", MoveSubtitles: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	subPlan, subErr := subOrg.PlanOrganize(ctx, organizer.OrganizeCmd{Match: fmi, Movie: &models.Movie{ID: "IPX-001"}, DestDir: "/dest"})
	assert.NoError(t, subErr)
	assert.Empty(t, subOrg.PlanSubtitleMoves(subPlan))
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&g4MockScraper{name: "real", enabled: true})
	_, _ = scrape.New(reg, nil, nil, nil, nil, nil).Scrape(ctx, scrape.ScrapeCmd{MovieID: "IPX-001", SelectedScrapers: []string{"nonexistent", "real"}})
	assert.Equal(t, "https://example.com/fallback.jpg", g4Ok(nfo.ParseNFO(wfMemFS(t, map[string]string{"/test.nfo": "<movie><title>T</title><thumb>https://example.com/fallback.jpg</thumb></movie>"}), "/test.nfo")).Movie.Poster.CoverURL)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	dl := downloader.NewDownloader(srv.Client(), afero.NewMemMapFs(), &downloader.Config{DownloadTrailer: true, DownloadActress: true, ActressFolder: ".actors"}, nil)
	movie := &models.Movie{ID: "IPX-001", TrailerURL: srv.URL + "/t.mp4", Actresses: []models.Actress{{FirstName: "Jane", LastName: "Doe", ThumbURL: srv.URL + "/a.jpg"}}}
	_, _ = dl.Download(ctx, downloader.DownloadCmd{Movie: movie, DestDir: "/out"})
	cCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, _ = dl.Download(cCtx, downloader.DownloadCmd{Movie: movie, DestDir: "/out2"})
	opRepo, fs, dir, disabled := database.NewBatchFileOperationRepository(db), afero.NewOsFs(), t.TempDir(), false
	destPath, backupPath := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.bak")
	g4WriteAll(t, fs, map[string]string{destPath: "foreign-bytes", backupPath: "backup-bytes"})
	for _, tc := range []struct {
		job, id, orig, dest string
		ledger              models.GeneratedFilesJSON
	}{
		{"job-disabled", "IPX-001", "orig.mp4", "new.mp4", models.GeneratedFilesJSON{UndoRetention: &disabled, ApplyTerminal: &models.ApplyTerminal{Outcome: "success"}}},
		{"job-foreign", "IPX-002", "orig2.mp4", "new2.mp4", models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: destPath, Backup: backupPath, DestSeq: 1, Installed: true, InstalledSHA256: "0000000000000000000000000000000000000000000000000000000000000000"}}}},
	} {
		require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{BatchJobID: tc.job, MovieID: tc.id, OriginalPath: filepath.Join(dir, tc.orig), NewPath: filepath.Join(dir, tc.dest), OperationType: models.OperationTypeMove, GeneratedFiles: string(g4Ok(json.Marshal(tc.ledger))), RevertStatus: models.RevertStatusApplied}))
		assert.Equal(t, 1, g4Revert(t, fs, opRepo, tc.job).Failed)
	}
}
