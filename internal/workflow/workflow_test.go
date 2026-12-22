package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp/syntax"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/httpclient"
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
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/translation"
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

type dedupMockMovieRepo struct {
	database.MovieRepositoryInterface
	upserted *models.Movie
}

func (m *dedupMockMovieRepo) UpsertWithTranslations(_ context.Context, movie *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	m.upserted = movie
	return movie, nil
}

func TestDedupHelpers_Coverage(t *testing.T) {
	ctx := context.Background()
	diffs := identifyDifferences(&models.Movie{Director: "Dir A", Runtime: 90}, &models.Movie{Director: "Dir B", Runtime: 120}, &models.Movie{Director: "Dir B", Runtime: 120})
	require.Len(t, diffs, 2)
	assert.True(t, diffs[0].Field == "director" && diffs[1].Field == "runtime")
	assert.Equal(t, 42, (&WorkflowFactory{fc: workflowFactoryConfig{MaxFilesPerScan: 42}}).MaxFilesPerScan())

	rl := &dbRevertLog{repo: &hookJournalRepo{onUpdateJournalInTx: func(context.Context, uint, database.JournalUpdateFn) error { return database.ErrNotFound }}}
	require.Error(t, rl.FinalizeDeleteIntentCopyDigest(ctx, "not-a-num", "", ""))
	require.Error(t, rl.RecordMoveIntent(ctx, "not-a-num", "", ""))
	require.NoError(t, rl.RecordDeleteIntent(ctx, "1", nil))
	rl.CaptureSnapshot(ctx, "", ApplyCmd{})
	rl.CaptureSnapshot(ctx, "", ApplyCmd{Movie: &models.Movie{ID: "ABC-1"}})
	rl.CaptureSnapshot(ctx, "not-a-num", ApplyCmd{Movie: &models.Movie{ID: "ABC-1"}})
	_, err := rl.mergeJournalInTx(ctx, 1, "1", "test", "", "")
	require.Error(t, err)

	sc := &mockScraperInterface{result: &scrape.ScrapeResult{
		Movie:             &models.Movie{ID: "TR-001", ContentID: "tr001", Title: "Title"},
		TranslationOutput: &translation.TranslationOutput{GenreTranslations: []models.GenreTranslationData{{}}, ActressTranslations: []models.ActressTranslationData{{}}},
	}}
	res, meta, err := newScrapeOrchestrator(sc, &dedupMockMovieRepo{}, "", nil, nfo.NFONameConfig{}, nil).Execute(ctx, scrape.ScrapeCmd{MovieID: "TR-001"})
	require.True(t, err == nil && res != nil && meta.Persisted)
}

func writeTestNFO(t *testing.T, fs afero.Fs, path string, movie *models.Movie) {
	t.Helper()
	wfWrite(t, fs, path, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <id>"+movie.ID+"</id>\n  <title>"+movie.Title+"</title>\n</movie>")
}

type mockScraperInterface struct {
	result *scrape.ScrapeResult
	err    error
}

func (m *mockScraperInterface) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	return m.result, m.err
}

func TestCompareDifferencesAndHelpers(t *testing.T) {
	fields := func(diffs []FieldDifference) map[string]FieldDifference {
		m := make(map[string]FieldDifference, len(diffs))
		for _, d := range diffs {
			m[d.Field] = d
		}
		return m
	}
	n := &models.Movie{ID: "T-1", Title: "Old", Maker: "OM", Label: "OL", Series: "OS", Description: "ND", Poster: models.PosterState{CoverURL: "oc", PosterURL: "op"}, TrailerURL: "ot", Actresses: []models.Actress{{FirstName: "A1"}}, Genres: []models.Genre{{Name: "G1"}}}
	s := &models.Movie{ID: "T-1", Title: "New", Maker: "NM", Label: "NL", Series: "NS", Description: "SD", Poster: models.PosterState{CoverURL: "nc", PosterURL: "np"}, TrailerURL: "nt", Actresses: []models.Actress{{FirstName: "B1"}, {FirstName: "B2"}}, Genres: []models.Genre{{Name: "H1"}, {Name: "H2"}}}
	m := &models.Movie{ID: "T-1", Title: "Mrg", Maker: "MM", Label: "ML", Series: "MS", Description: "SD", Poster: models.PosterState{CoverURL: "mc", PosterURL: "mp"}, TrailerURL: "mt", Actresses: []models.Actress{{FirstName: "A1"}, {FirstName: "B1"}}, Genres: []models.Genre{{Name: "G1"}, {Name: "H1"}}}
	got := fields(identifyDifferences(n, s, m))
	for _, f := range []string{"title", "maker", "label", "series", "description", "cover_url", "poster_url", "trailer_url", "actresses", "genres"} {
		assert.Contains(t, got, f)
	}
	assert.True(t, got["title"].NFOValue == "Old" && got["title"].ScrapedValue == "New" && got["title"].MergedValue == "Mrg")

	d1, d2 := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 20, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		a, b *time.Time
		w    bool
	}{{nil, nil, false}, {&d1, &d1, false}, {&d1, &d2, true}, {nil, &d1, true}, {&d1, nil, true}} {
		_, ok := fields(identifyDifferences(&models.Movie{ReleaseDate: tc.a}, &models.Movie{ReleaseDate: tc.b}, &models.Movie{ReleaseDate: tc.a}))["release_date"]
		assert.Equal(t, tc.w, ok)
	}
	for _, tc := range []struct {
		a, b float64
		w    bool
	}{{0, 0, false}, {7.5, 7.5, false}, {7.5, 8.0, true}, {0, 8.0, true}} {
		_, ok := fields(identifyDifferences(&models.Movie{RatingScore: tc.a}, &models.Movie{RatingScore: tc.b}, &models.Movie{RatingScore: tc.b}))["rating"]
		assert.Equal(t, tc.w, ok)
	}
	a := []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Yui", LastName: "Hatano"}}
	assert.True(t, actressSlicesEqual(a, []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Yui", LastName: "Hatano"}}))
	assert.False(t, actressSlicesEqual(a, []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Sora", LastName: "Aoi"}}))
	assert.True(t, actressSlicesEqual([]models.Actress{{DMMID: 1}, {DMMID: 1}}, []models.Actress{{DMMID: 1}, {DMMID: 1}}))
	assert.False(t, genreSlicesEqual([]models.Genre{{Name: "X"}, {Name: "Y"}}, []models.Genre{{Name: "X"}, {Name: "X"}}))
	for _, tc := range []struct {
		in []models.Actress
		w  string
	}{
		{nil, "0 actresses"}, {[]models.Actress{{JapaneseName: "田中麻美"}}, "1 actresses: 田中麻美"},
		{[]models.Actress{{JapaneseName: "田中麻美"}, {JapaneseName: "佐藤花子"}}, "2 actresses: 田中麻美, 佐藤花子"},
		{[]models.Actress{{JapaneseName: "A"}, {JapaneseName: "B"}, {JapaneseName: "C"}, {JapaneseName: "D"}}, "4 actresses: A, B, C, ..."},
	} {
		assert.Equal(t, tc.w, formatActressList(tc.in))
	}
	for _, tc := range []struct {
		k models.ScraperErrorKind
		w error
	}{{models.ScraperErrorKindUnavailable, ErrScrapeUnavailable}, {models.ScraperErrorKindNotFound, ErrScrapeNoResult}} {
		_, err := newCompareOrchestrator(afero.NewMemMapFs(), &mockScraperInterface{result: &scrape.ScrapeResult{Status: scrape.StatusFailed, FailureKind: tc.k}}, nil).Execute(context.Background(), CompareCmd{MovieID: "T-1", NFOPath: "/s/missing.nfo"})
		require.ErrorIs(t, err, tc.w)
	}
}

type g4ReaddirFile struct {
	afero.File
	afterReadDir func()
}

func (f *g4ReaddirFile) Readdir(c int) ([]os.FileInfo, error) {
	e, err := f.File.Readdir(c)
	if f.afterReadDir != nil {
		f.afterReadDir()
	}
	return e, err
}

type g4PreviewCancelProbe struct {
	fs                      afero.Fs
	postCancel              []string
	beforeLstat, beforeOpen func(string) error
	afterReadDir            func()
}

func g4NewPreviewCancelProbe(base afero.Fs, ctx context.Context) *g4PreviewCancelProbe {
	p := &g4PreviewCancelProbe{}
	obs := func(op, path string) {
		if ctx.Err() != nil {
			p.postCancel = append(p.postCancel, op+":"+path)
		}
	}
	p.fs = &hookLstaterFS{
		hookFS: hookFS{
			Fs: base, onStat: func(path string) (os.FileInfo, error) { obs("stat", path); return base.Stat(path) },
			onOpen: func(path string) (afero.File, error) {
				obs("open", path)
				if p.beforeOpen != nil {
					if err := p.beforeOpen(path); err != nil {
						return nil, err
					}
				}
				f, err := base.Open(path)
				if err != nil {
					return nil, err
				}
				return &g4ReaddirFile{File: f, afterReadDir: p.afterReadDir}, nil
			},
		},
		onLstat: func(path string) (os.FileInfo, bool, error) {
			obs("lstat", path)
			if p.beforeLstat != nil {
				if err := p.beforeLstat(path); err != nil {
					return nil, true, err
				}
			}
			return base.(afero.Lstater).LstatIfPossible(path)
		},
	}
	return p
}

type g4PreviewCancelStrategy struct {
	organizer.OperationStrategy
	ctx                                         context.Context
	cancel                                      context.CancelFunc
	cancelAt, calls, postCancelCalls, execCalls int
	inPlan                                      bool
}

func (s *g4PreviewCancelStrategy) Plan(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
	s.calls++
	if s.ctx.Err() != nil {
		s.postCancelCalls++
	}
	s.inPlan = true
	plan, err := s.OperationStrategy.Plan(m, mv, d, f)
	s.inPlan = false
	if s.calls == s.cancelAt {
		s.cancel()
	}
	return plan, err
}
func (s *g4PreviewCancelStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.execCalls++
	return nil, errors.New("no exec")
}

type g4LoopCancelCtx struct {
	context.Context
	cancel context.CancelFunc
	obs    int
}

func (c *g4LoopCancelCtx) Done() <-chan struct{} {
	c.obs++
	if c.obs == 2 {
		c.cancel()
	}
	return c.Context.Done()
}

type g4CallbackStrategy struct {
	plan       func(models.FileMatchInfo, *models.Movie, string, bool) (*organizer.OrganizePlan, error)
	executions int
}

func (s *g4CallbackStrategy) Plan(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
	return s.plan(m, mv, d, f)
}
func (s *g4CallbackStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.executions++
	return nil, errors.New("no exec")
}

func TestPreviewCancellationBoundaries(t *testing.T) {
	phases := []string{"active", "nil-context", "before-preview", "resolver", "first-plan", "collision-plan", "before-collision-loop", "next-collision", "last-missing-source", "source-stat", "primary-inspection", "primary-inspection-error", "multipart-directory", "multipart-read-error", "multipart-read", "multipart-sibling"}
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, phase := range phases {
			t.Run(string(mode)+"/"+phase, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				base, root := afero.NewOsFs(), t.TempDir()
				probe := g4NewPreviewCancelProbe(base, ctx)
				files, originals := make([]models.FileMatchInfo, 3), map[string]string{}
				for i := range files {
					dir := filepath.Join(root, fmt.Sprintf("in-%d", i))
					for _, n := range []string{"RAW-001.mp4", "RAW-001-cd2.mp4"} {
						p := filepath.Join(dir, n)
						originals[p] = "vid " + n
						wfWrite(t, base, p, originals[p])
					}
					files[i] = models.FileMatchInfo{Path: filepath.Join(dir, "RAW-001.mp4"), Name: "RAW-001.mp4", Extension: ".mp4", MovieID: "TEST-001"}
				}
				strat := &g4PreviewCancelStrategy{OperationStrategy: organizer.ResolveStrategy(probe.fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil), ctx: ctx, cancel: cancel}
				tgtOf := func(n string) string {
					if mode == operationmode.OperationModeOrganize {
						return filepath.Join(root, "output", "TEST-001", n)
					}
					return filepath.Join(filepath.Dir(files[0].Path), n)
				}
				lstatHook := func(at int, match string, needHit int, retErr error) {
					seen := 0
					probe.beforeLstat = func(p string) error {
						if !strat.inPlan && strat.calls == at && p == match {
							seen++
							if seen == needHit {
								cancel()
								return retErr
							}
						}
						return nil
					}
				}
				wantCalls := 4
				switch phase {
				case "before-preview", "resolver":
					wantCalls = 0
					if phase == "before-preview" {
						cancel()
					}
				case "first-plan":
					strat.cancelAt, wantCalls = 1, 1
				case "collision-plan":
					strat.cancelAt = 4
				case "before-collision-loop":
					wantCalls = 3
				case "next-collision", "last-missing-source", "source-stat":
					wantCalls = map[string]int{"next-collision": 3, "source-stat": 3, "last-missing-source": 5}[phase]
					lstatHook(wantCalls, files[map[string]int{"last-missing-source": 2}[phase]].Path, 1, map[string]error{"next-collision": os.ErrNotExist, "last-missing-source": os.ErrNotExist}[phase])
				case "primary-inspection", "primary-inspection-error":
					lstatHook(4, tgtOf("TEST-001.mp4"), 1, map[string]error{"primary-inspection": os.ErrNotExist, "primary-inspection-error": os.ErrPermission}[phase])
				case "multipart-directory", "multipart-read-error":
					ret := map[string]error{"multipart-directory": os.ErrNotExist, "multipart-read-error": os.ErrPermission}[phase]
					probe.beforeOpen = func(p string) error {
						if !strat.inPlan && strat.calls == 4 && p == filepath.Dir(files[0].Path) {
							cancel()
							return ret
						}
						return nil
					}
				case "multipart-read":
					probe.afterReadDir = cancel
				case "multipart-sibling":
					lstatHook(4, tgtOf("TEST-001-cd2.mp4"), 2, os.ErrNotExist)
				case "active", "nil-context":
					wantCalls = 6
				}
				resCalls := 0
				wf := &Workflow{preview: newPreviewOrchestrator(probe.fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
					resCalls++
					if phase == "resolver" {
						cancel()
					}
					return strat
				}}, nfo.NFONameConfig{}, nil, nil)}
				var pCtx context.Context = ctx
				if phase == "before-collision-loop" {
					pCtx = &g4LoopCancelCtx{Context: ctx, cancel: cancel}
				} else if phase == "nil-context" {
					pCtx = nil
				}
				dest := filepath.Join(root, "output")
				res, err := wf.Preview(pCtx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files, Destination: dest, OperationMode: mode, SkipNFO: true, SkipDownload: true})
				switch phase {
				case "before-preview":
					require.True(t, errors.Is(err, context.Canceled) && res == nil && resCalls == 0)
				case "active", "nil-context":
					require.True(t, err == nil && len(res.VideoFiles) == 3 && len(res.VideoCollisions) == 3)
					for _, col := range res.VideoCollisions {
						require.Equal(t, "new", col.Kind)
					}
				default:
					require.True(t, errors.Is(ctx.Err(), context.Canceled) && err == nil && assert.Equal(t, &PreviewResult{OperationMode: mode}, res))
				}
				require.True(t, strat.calls == wantCalls && strat.postCancelCalls == 0 && strat.execCalls == 0 && len(probe.postCancel) == 0)
				for p, w := range originals {
					require.Equal(t, w, wfRead(t, base, p))
				}
				wfNoExist(t, base, dest)
			})
		}
	}

	for _, phase := range []string{"before-inspection", "directory-read", "between-siblings", "last-sibling"} {
		ctx, cancel := context.WithCancel(t.Context())
		base, root := afero.NewOsFs(), t.TempDir()
		src, tgt := filepath.Join(root, "RAW-001.mp4"), filepath.Join(root, "output", "TEST-001.mp4")
		g4WriteAll(t, base, map[string]string{src: "v", filepath.Join(root, "RAW-001-cd2.mp4"): "v", filepath.Join(root, "RAW-001-cd3.mp4"): "v"})
		probe := g4NewPreviewCancelProbe(base, ctx)
		switch phase {
		case "before-inspection":
			cancel()
		case "directory-read":
			probe.afterReadDir = cancel
		case "between-siblings", "last-sibling":
			n := "TEST-001-cd2.mp4"
			if phase == "last-sibling" {
				require.NoError(t, base.Remove(src))
				n = "TEST-001-cd3.mp4"
			}
			d, seen := filepath.Join(filepath.Dir(tgt), n), 0
			probe.beforeLstat = func(p string) error {
				if p == d {
					seen++
					if seen == 2 {
						cancel()
						return os.ErrNotExist
					}
				}
				return nil
			}
		}
		cols, err := inspectMultipartVideoCollisions(ctx, probe.fs, src, tgt, "cb", nil)
		cancel()
		require.True(t, errors.Is(err, context.Canceled) && cols == nil && len(probe.postCancel) == 0)
	}

	for _, cancelInsp := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		base, root := afero.NewOsFs(), t.TempDir()
		src, dest, ctr := filepath.Join(root, "RAW-001.mp4"), filepath.Join(root, "output"), filepath.Join(root, "output", "TEST-001")
		g4WriteAll(t, base, map[string]string{src: "src", ctr: "blk"})
		probe, mode := g4NewPreviewCancelProbe(base, ctx), operationmode.OperationModeOrganize
		strat := &g4PreviewCancelStrategy{OperationStrategy: organizer.ResolveStrategy(probe.fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil), ctx: ctx, cancel: cancel}
		probe.beforeLstat = func(p string) error {
			if cancelInsp && strat.calls == 2 && !strat.inPlan && p == ctr {
				cancel()
			}
			return nil
		}
		res, err := (&Workflow{preview: newPreviewOrchestrator(probe.fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat }}, nfo.NFONameConfig{}, nil, nil)}).Preview(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: []models.FileMatchInfo{{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: "TEST-001"}}, Destination: dest, OperationMode: mode, SkipNFO: true, SkipDownload: true})
		cancel()
		require.True(t, err == nil && strat.calls == 2 && strat.execCalls == 0 && len(probe.postCancel) == 0 && ((cancelInsp && assert.Equal(t, &PreviewResult{OperationMode: mode}, res)) || (!cancelInsp && len(res.VideoCollisions) == 1 && res.VideoCollisions[0].Kind == "directory" && res.VideoCollisions[0].Destination == ctr)))
	}

	for _, tc := range []struct {
		inRes        bool
		files, calls int
	}{{true, 1, 0}, {false, 2, 1}, {false, 1, 1}} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		strat := &g4CallbackStrategy{plan: func(m models.FileMatchInfo, _ *models.Movie, _ string, _ bool) (*organizer.OrganizePlan, error) {
			calls++
			cancel()
			return &organizer.OrganizePlan{SourcePath: m.Path, TargetPath: "/output/TEST-001.mp4", TargetDir: "/output", TargetFile: "TEST-001.mp4"}, nil
		}}
		fs := wfMemFS(t, map[string]string{"/synthetic/first.mp4": "fix"})
		orch := newPreviewOrchestrator(fs, nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
			if tc.inRes {
				cancel()
			}
			return strat
		}}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil)
		files := []models.FileMatchInfo{{Path: "/synthetic/first.mp4"}, {Path: "/synthetic/second.mp4"}}
		got := g4Ok(orch.Execute(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files[:tc.files], OperationMode: operationmode.OperationModeMetadataArtwork}))
		cancel()
		require.True(t, calls == tc.calls && strat.executions == 0 && assert.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeMetadataArtwork}, got) && wfRead(t, fs, "/synthetic/first.mp4") == "fix")
	}
}

func TestPreviewPlanningFallbackSyntheticAndForceRename(t *testing.T) {
	const src, dst, tgt = `\\source-server\share\original.mp4`, `\\target-server\library`, `\\target-server\library\FALLBACK-001\FALLBACK-001.mp4`
	calls := 0
	strat := &g4CallbackStrategy{plan: func(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
		calls++
		require.True(t, m.Path == "//source-server/share/original.mp4" && d == "//target-server/library" && mv.ID == "FALLBACK-001" && !f)
		if calls == 1 {
			return nil, errors.New("transient")
		}
		return &organizer.OrganizePlan{SourcePath: m.Path, TargetDir: d + "/FALLBACK-001", TargetPath: d + "/FALLBACK-001/FALLBACK-001.mp4", TargetFile: "FALLBACK-001.mp4", FolderName: "FALLBACK-001", BaseFileName: "FALLBACK-001"}, nil
	}}
	got := g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "FALLBACK-001"}, FileResults: []models.FileMatchInfo{{Path: src, Name: "original.mp4", Extension: ".mp4"}}, Destination: dst, OperationMode: operationmode.OperationModeOrganize, SkipDownload: true}))
	require.True(t, calls == 2 && strat.executions == 0 && got.FullPath == tgt && got.NFOPath == `\\target-server\library\FALLBACK-001\movie.nfo`)

	for _, fail := range []bool{false, true} {
		c := 0
		st := &g4CallbackStrategy{plan: func(_ models.FileMatchInfo, _ *models.Movie, d string, _ bool) (*organizer.OrganizePlan, error) {
			c++
			if fail {
				return nil, errors.New("cannot plan")
			}
			return &organizer.OrganizePlan{TargetDir: d, TargetPath: d + "/SYNTH-001.mp4", TargetFile: "SYNTH-001.mp4", BaseFileName: "SYNTH-001"}, nil
		}}
		g := g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return st }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "SYNTH-001"}, Destination: "/output", OperationMode: operationmode.OperationModeOrganize, SkipDownload: true}))
		require.True(t, c == 1 && st.executions == 0 && ((fail && assert.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeOrganize}, g)) || (!fail && g.FullPath == "/output/SYNTH-001.mp4" && g.NFOPath == filepath.Join("/output", "movie.nfo"))))
	}

	for _, forceRename := range []bool{false, true} {
		forced, normal := 0, 0
		st := &mockStrategyPlan{plan: &organizer.OrganizePlan{TargetDir: "/s/ABC-123", TargetPath: "/s/ABC-123/ABC-123.mp4", FolderName: "ABC-123", BaseFileName: "ABC-123"}}
		g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), &mockMatcherForPreview{}, PreviewConfig{
			PathCfg:                     PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: ".jpg", FanartFormat: ".jpg"}},
			ResolveStrategy:             func(operationmode.OperationMode) organizer.OperationStrategy { normal++; return st },
			ResolveForcedRenameStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { forced++; return st },
			OpMode:                      operationmode.OperationModeInPlace,
		}, nfo.NFONameConfig{}, template.NewEngine(), nil).Execute(context.Background(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123"}, FileResults: []models.FileMatchInfo{{Path: "/s/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}}, OperationMode: operationmode.OperationModeInPlace, ForceRenameFile: forceRename}))
		assert.True(t, (forced > 0) == forceRename && (normal > 0) == !forceRename)
	}

	var nilF *WorkflowFactory
	assert.Empty(t, nilF.RenderDisplayTitle(context.Background(), &models.Movie{ID: "T-1", Title: "Hello"}))
	assert.Equal(t, "[T-1] Hello", (&WorkflowFactory{fc: workflowFactoryConfig{ApplyCfg: ApplyConfig{DisplayTitle: "[<ID>] <TITLE>"}, TemplateEngine: template.NewEngine()}}).RenderDisplayTitle(context.Background(), &models.Movie{ID: "T-1", Title: "Hello"}))
}

type g4RenderPolicyEngine struct {
	template.EngineInterface
	contexts    []*template.Context
	execContext context.Context
	err         error
}

func (e *g4RenderPolicyEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.Execute(format, ctx)
}
func (e *g4RenderPolicyEngine) ExecuteWithContext(ec context.Context, format string, ctx *template.Context) (string, error) {
	e.execContext = ec
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.ExecuteWithContext(ec, format, ctx)
}

func TestTemplateRenderOptionsCallers(t *testing.T) {
	first := models.Actress{ID: 1, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}
	second := models.Actress{ID: 2, FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣", Verified: true}
	legacy := &models.Movie{ID: "POLICY-001", Title: "Scraped title", OriginalTitle: "Scraped original", Actresses: []models.Actress{first, second}}
	credited := legacy.Clone()
	credited.Credits = []models.MovieCredit{
		{ActressID: first.ID, Actress: &first, CreditedName: "Stage Name"},
		{ActressID: second.ID, Actress: &second, UserOverride: true, OverrideName: "Pinned Name"},
		{Actress: &models.Actress{FirstName: "Hidden", Verified: true}, CreditedName: "Hidden", Suppressed: true},
	}
	forced := credited.Clone()
	forced.Credits[0].DisplayForceCanonical = true
	suppressed := legacy.Clone()
	suppressed.Credits = []models.MovieCredit{{Actress: &first, Suppressed: true}}
	last, fOrd := []string{"Hatano Yui", "Uehara Ai"}, []string{"Yui Hatano", "Ai Uehara"}
	cases := []struct {
		movie        *models.Movie
		cfg          nfo.NFONameConfig
		want         string
		dList, mList []string
	}{
		{legacy, nfo.NFONameConfig{}, "Hatano Yui, Uehara Ai", last, last},
		{legacy, nfo.NFONameConfig{FirstNameOrder: true, ActressDelimiter: " + "}, "Yui Hatano + Ai Uehara", last, fOrd},
		{legacy, nfo.NFONameConfig{FirstNameOrder: true, ActressLanguageJA: true, ActressDelimiter: " + "}, "波多野結衣 + 上原亜衣", last, fOrd},
		{legacy, nfo.NFONameConfig{GroupActress: true}, "@Group", last, last},
		{legacy, nfo.NFONameConfig{GroupActress: true, GroupActressMin: 3, GroupActressName: "Cast"}, "Hatano Yui, Uehara Ai", last, last},
		{legacy, nfo.NFONameConfig{GroupActress: true, GroupActressMin: 2, GroupActressName: "Cast"}, "Cast", last, last},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing"}, "", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeSkip}, "", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, UnknownActressMode: models.UnknownActressModeFallback}, "@Unknown", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeFallback}, "Missing", nil, nil},
		{credited, nfo.NFONameConfig{FirstNameOrder: true}, "Yui Hatano, Pinned Name", []string{"Hatano Yui", "Pinned Name"}, []string{"Yui Hatano", "Pinned Name"}},
		{credited, nfo.NFONameConfig{ActressLanguageJA: true, UseCreditedName: true}, "Stage Name, Pinned Name", []string{"Stage Name", "Pinned Name"}, []string{"Stage Name", "Pinned Name"}},
		{forced, nfo.NFONameConfig{FirstNameOrder: true, UseCreditedName: true}, "Yui Hatano, Pinned Name", []string{"Hatano Yui", "Pinned Name"}, []string{"Yui Hatano", "Pinned Name"}},
		{suppressed, nfo.NFONameConfig{UseCreditedName: true}, "", nil, nil},
	}
	assertPol := func(cfg nfo.NFONameConfig, c *template.Context) {
		require.Equal(t, []any{cfg.FirstNameOrder, cfg.ActressLanguageJA, cfg.ActressDelimiter, cfg.GroupActress, cfg.GroupActressMin, cfg.GroupActressName, cfg.GroupUnknownActressName, cfg.UnknownActressMode},
			[]any{c.FirstNameOrder, c.ActressLanguageJa, c.ActressDelimiter, c.GroupActress, c.GroupActressMin, c.GroupActressName, c.GroupUnknownActressName, c.UnknownActressMode})
	}
	for _, tc := range cases {
		mv := tc.movie.Clone()
		eng := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		ec, cancel := context.WithCancel(context.Background())
		ApplyDisplayTitleFromSource(ec, mv, &models.Movie{ID: "IGN", Title: "Src", OriginalTitle: "Orig", Actresses: []models.Actress{{FirstName: "Ign"}}}, "<ID>--<TITLE>--<ORIGINALTITLE>--<ACTORS>", eng, tc.cfg)
		cancel()
		require.True(t, mv.DisplayTitle == mv.ID+"--Src--Orig--"+tc.want && eng.execContext == ec && len(eng.contexts) == 1 && assert.Equal(t, tc.dList, eng.contexts[0].Actresses))
		assertPol(tc.cfg, eng.contexts[0])

		mv2 := tc.movie.Clone()
		mv2.TrailerURL, mv2.Screenshots = "https://example.invalid/t.mp4", []string{"https://example.invalid/s.jpg"}
		eng2 := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		p := newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{
			PathCfg: PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{
				PosterFormat: "p-<ACTORS>-<PART:02><PARTSUFFIX>.jpg", FanartFormat: "f-<ACTORS>-<PART:02><PARTSUFFIX>.jpg", TrailerFormat: "t-<ACTORS>.mp4", ScreenshotFormat: "s-<ACTORS>-<INDEX:02>.jpg", ScreenshotFolder: "shots",
				GroupActress: tc.cfg.GroupActress, GroupActressMin: tc.cfg.GroupActressMin, GroupActressName: tc.cfg.GroupActressName, GroupUnknownActressName: tc.cfg.GroupUnknownActressName, UnknownActressMode: tc.cfg.UnknownActressMode, FirstNameOrder: tc.cfg.FirstNameOrder, ActressLanguageJA: tc.cfg.ActressLanguageJA, ActressDelimiter: tc.cfg.ActressDelimiter,
			}}, UseCreditedName: tc.cfg.UseCreditedName, Downloads: downloadToggles{Poster: true, Cover: true, Trailer: true, Extrafanart: true},
		}, nfo.NFONameConfig{FirstNameOrder: !tc.cfg.FirstNameOrder, ActressLanguageJA: !tc.cfg.ActressLanguageJA, UseCreditedName: !tc.cfg.UseCreditedName, GroupActress: !tc.cfg.GroupActress}, eng2, nil).(*previewOrchImpl)
		paths := p.resolveMediaPaths(mv2, []models.FileMatchInfo{{Path: "/s/part-B.mp4", IsMultiPart: true, PartNumber: 2, PartSuffix: "-B"}}, &organizer.OrganizePlan{}, organizer.EncodedPaths{TargetDir: "/lib"}, nil, operationmode.OperationModeOrganize, true, false)
		require.True(t, paths.PosterPath == filepath.Join("/lib", "p-"+tc.want+"-02-B.jpg") && paths.FanartPath == filepath.Join("/lib", "f-"+tc.want+"-02-B.jpg") && paths.TrailerPath == filepath.Join("/lib", "t-"+tc.want+".mp4") && paths.ExtrafanartPath == filepath.Join("/lib", "shots") && assert.Equal(t, []string{"s-" + tc.want + "-01.jpg"}, paths.Screenshots) && len(eng2.contexts) == 4)
		for _, c := range eng2.contexts {
			assertPol(tc.cfg, c)
			require.Equal(t, tc.mList, c.Actresses)
		}
		require.True(t, eng2.contexts[0].IsMultiPart && eng2.contexts[2].Index == 1 && !eng2.contexts[2].IsMultiPart && !eng2.contexts[3].IsMultiPart)
	}
	for _, tc := range []struct {
		fmt, want string
		fail      bool
		src       *models.Movie
		calls     int
	}{
		{"<TITLE>--<ORIGINALTITLE>", "Source--Original", false, &models.Movie{Title: "Source"}, 1},
		{"", "Scraped", false, &models.Movie{}, 0},
		{"<ID>", "Scraped", false, nil, 0},
		{"<ID>", "Scraped", true, &models.Movie{}, 1},
	} {
		eng := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		if tc.fail {
			eng.err = errors.New("render failed")
		}
		mv := &models.Movie{ID: "T-1", Title: "Scraped", OriginalTitle: "Original", DisplayTitle: "Stale"}
		ApplyDisplayTitleFromSource(context.Background(), mv, tc.src, tc.fmt, eng, nfo.NFONameConfig{})
		require.True(t, mv.DisplayTitle == tc.want && len(eng.contexts) == tc.calls)
	}
}

type g4StubDMMProxyResolver struct{ p *models.ProxyConfig }

func (s g4StubDMMProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, "dmm.co.jp", "dmm.com") {
		return nil, s.p, true
	}
	return nil, nil, false
}

func TestBuildPosterGenerator_InvalidProxyPreservesSSRFOnDirectFallback(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))
	gp := models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"bad": {URL: "://bad"}}}
	res := []models.DownloadProxyResolver{g4StubDMMProxyResolver{&models.ProxyConfig{Enabled: true, Profile: "bad"}}}
	gen := buildPosterGenerator(afero.NewMemMapFs(), &scrape.Config{TempDir: "/tmp/javinizer-test"}, httpclient.NewAdaptiveMediaProxyHTTPClient(gp, models.ProxyConfig{}, res, 0, 5*time.Second), 5*time.Second, gp, models.ProxyConfig{}, res)
	mv := &models.Movie{ID: "FSVSS-004", Poster: models.PosterState{PosterURL: "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"}}
	require.ErrorContains(t, gen.GeneratePoster(context.Background(), "00000000-0000-0000-0000-000000000001", mv), "SSRF")
}

type pr260CountingArtifactFencer struct {
	*database.MovieRepository
	calls     int32
	callbacks int32
}

func (f *pr260CountingArtifactFencer) WithApplyArtifactPublicationFence(ctx context.Context, cid string, gen int64, fn func(*models.Movie) error) error {
	atomic.AddInt32(&f.calls, 1)
	return f.MovieRepository.WithApplyArtifactPublicationFence(ctx, cid, gen, func(m *models.Movie) error {
		atomic.AddInt32(&f.callbacks, 1)
		return fn(m)
	})
}

func pr260FencedCounter(t *testing.T, db *database.DB) *pr260CountingArtifactFencer {
	real, ok := db.Repositories().MovieRepo.(*database.MovieRepository)
	require.True(t, ok && real != nil)
	return &pr260CountingArtifactFencer{MovieRepository: real}
}

func pr260FencedMovie(t *testing.T, db *database.DB, slug, posterURL string) models.Movie {
	t.Helper()
	a := models.Actress{FirstName: "Luna", LastName: "Fenced", Verified: true, Origin: "user"}
	m := models.Movie{ContentID: "pr260-fenced-" + slug, ID: "PR260-FENCED-" + strings.ToUpper(slug), Title: "Fenced Matrix Movie", Poster: models.PosterState{PosterURL: posterURL}, RenderDirty: true}
	g4NoErr(t, db.Create(&a).Error, db.Create(&m).Error, db.Model(&m).Association("Actresses").Replace([]models.Actress{a}))
	m.Actresses = []models.Actress{a}
	return m
}

func pr260FencedFiles(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	fs, root := afero.NewOsFs(), t.TempDir()
	dir, base := filepath.Join(root, "incoming"), "PR260-"+strings.ToUpper(slug)
	src, sub, part, other := filepath.Join(dir, base+".mp4"), filepath.Join(dir, base+".srt"), filepath.Join(dir, base+"-cd2.mp4"), filepath.Join(dir, "do-not-touch.txt")
	g4WriteAll(t, fs, map[string]string{src: "video", sub: "subtitle", part: "part two", other: "unrelated"})
	return fs, root, src, sub, part, other, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4"}
}

func pr260FencedCommand(movie *models.Movie, match models.FileMatchInfo, dest string, fencer *pr260CountingArtifactFencer, mode operationmode.OperationMode, skip, move bool, link organizer.LinkMode, download, generateNFO bool) ApplyCmd {
	return ApplyCmd{Movie: movie, PublicationFence: fencer, Match: match, DestPath: dest, Organize: OrganizeOptions{Skip: skip, MoveFiles: move, LinkMode: link, ForceUpdate: true}, Download: download, GenerateNFO: generateNFO, OperationMode: mode}
}

func pr260AssertStageGone(t *testing.T, fs afero.Fs, parent string) {
	t.Helper()
	for _, e := range g4Ok(afero.ReadDir(fs, parent)) {
		assert.False(t, strings.HasPrefix(e.Name(), ".javinizer-apply-"))
	}
}

func pr260AssertNoFinals(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	if entries, err := afero.ReadDir(fs, dest); !os.IsNotExist(err) {
		require.True(t, err == nil && len(entries) == 0)
	}
}

func pr260AssertRetained(t *testing.T, fs afero.Fs, source, subtitle, multipart, unrelated string) {
	t.Helper()
	for _, p := range []string{source, subtitle, multipart, unrelated} {
		wfExist(t, fs, p)
	}
	assert.Equal(t, "unrelated", wfRead(t, fs, unrelated))
}

func pr260AssertRemoved(t *testing.T, fs afero.Fs, paths ...string) {
	t.Helper()
	for _, p := range paths {
		wfNoExist(t, fs, p)
	}
}

func pr260LinkSupported(t *testing.T, mode organizer.LinkMode, source string) bool {
	t.Helper()
	probe := source + ".pr260-link-probe"
	var err error
	if mode == organizer.LinkModeHard {
		err = os.Link(source, probe)
	} else {
		err = os.Symlink(source, probe)
	}
	if err != nil {
		t.Skipf("%s unsupported: %v", mode, err)
		return false
	}
	require.NoError(t, os.Remove(probe))
	return true
}

func pr260ArtifactDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "pr260-artifact.sqlite")
	db := g4OpenSQLite(t, dsn)
	t.Cleanup(func() { _ = db.Close() })
	return db, dsn
}

func pr260RealApply(fs afero.Fs, movie *models.Movie, media organizer.MediaFormatConfig, posterClient *http.Client, generateNFO bool) *applyOrchImpl {
	eng := template.NewEngine()
	org := organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, eng, nil)
	nc := nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}
	gen := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: nc.FilenameTemplate, FirstNameOrder: true, TemplateEngine: eng})
	var dl downloader.DownloaderInterface
	if posterClient != nil {
		dl = downloader.NewDownloader(posterClient, fs, &downloader.Config{DownloadPoster: true, MediaFormatConfig: media}, eng)
	}
	return newApplyOrchestrator(fs, org, dl, gen, ApplyConfig{NFONameCfg: nc}, eng, noOpRevertLog{}, nil, nil)
}

func pr260PosterBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 20, G: 40, B: 60, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func g4PR260Seed(t *testing.T, db *database.DB) (models.Movie, models.CreditCollision, models.Actress, models.Actress) {
	t.Helper()
	src, tgt := models.Actress{FirstName: "Source", LastName: "Identity", Verified: true, Origin: "scrape"}, models.Actress{FirstName: "Canonical", LastName: "Identity", Verified: true, Origin: "user"}
	mv := models.Movie{ContentID: "pr260-artifact", ID: "PR260-ARTIFACT", Title: "Artifact movie", Poster: models.PosterState{PosterURL: "http://poster.invalid/poster.jpg"}}
	g4NoErr(t, db.Create(&src).Error, db.Create(&tgt).Error, db.Create(&mv).Error)
	cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: src.ID, CreditedName: "Source Identity", Origin: "scrape"}
	g4NoErr(t, db.Create(&cr).Error, db.Model(&mv).Association("Actresses").Replace([]models.Actress{src}))
	col := models.CreditCollision{CreditID: cr.ID, MovieContentID: mv.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Source Identity", CanonicalValue: "Canonical Identity", Status: models.CollisionStatusOpen, Occurrences: 1}
	require.NoError(t, db.Create(&col).Error)
	mv.Actresses, mv.Credits = []models.Actress{src}, []models.MovieCredit{{MovieContentID: mv.ContentID, ActressID: src.ID, CreditedName: "Source Identity", Actress: &src}}
	return mv, col, src, tgt
}

func TestPR260RealArtifactFencedModes(t *testing.T) {
	poster := pr260PosterBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(poster)
	}))
	defer srv.Close()
	media := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}
	assertComplete := func(t *testing.T, fs afero.Fs, res *ApplyResult, finalRoot, title string) {
		require.True(t, res != nil && res.NFOPath != "" && len(res.DownloadPaths) > 0)
		for _, p := range append([]string{res.NFOPath}, res.DownloadPaths...) {
			rel := g4Ok(filepath.Rel(finalRoot, p))
			assert.True(t, !strings.Contains(p, ".javinizer-apply-") && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
			wfExist(t, fs, p)
		}
		assert.True(t, strings.Contains(wfRead(t, fs, res.NFOPath), title) && wfRead(t, fs, res.DownloadPaths[0]) == string(poster))
	}

	for _, tt := range []struct {
		name, kind string
		mode       operationmode.OperationMode
		skip, move bool
		link       organizer.LinkMode
	}{
		{"clean_organize_sidecars", "organize", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"metadata_artwork_in_place", "metadata", operationmode.OperationModeMetadataArtwork, true, true, organizer.LinkModeNone},
		{"copy_retains_source", "copy", operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone},
		{"hardlink_retains_source", "link", operationmode.OperationModeOrganize, false, false, organizer.LinkModeHard},
		{"symlink_retains_source", "link", operationmode.OperationModeOrganize, false, false, organizer.LinkModeSoft},
		{"failure_cleans_stage", "failure", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"cancel_cleans_stage", "cancel", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"stale_generation_open_collision", "stale", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			fs, root, src, sub, part, other, match := pr260FencedFiles(t, tt.name)
			counter := pr260FencedCounter(t, db)
			if tt.kind == "stale" {
				mv, _, _, _ := g4PR260Seed(t, db)
				require.NoError(t, db.Model(&mv).Updates(map[string]any{"render_generation": 1, "render_dirty": true}).Error)
				mv.RenderGeneration, mv.RenderDirty = 0, true
				_, _ = pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, false).Execute(context.Background(), pr260FencedCommand(&mv, match, filepath.Join(root, "library"), counter, operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
				require.True(t, atomic.LoadInt32(&counter.calls) > 0 && g4Ok(db.Repositories().MovieRepo.FindByID(context.Background(), mv.ID)).RenderDirty)
				pr260AssertRetained(t, fs, src, sub, part, other)
				pr260AssertNoFinals(t, fs, filepath.Join(root, "library"))
				pr260AssertStageGone(t, fs, root)
				return
			}
			mv := pr260FencedMovie(t, db, tt.name, srv.URL+"/poster.jpg")
			finalRoot := filepath.Join(root, "library")
			if tt.kind == "metadata" {
				finalRoot = filepath.Dir(src)
			}
			if tt.kind == "link" && !pr260LinkSupported(t, tt.link, src) {
				return
			}
			if tt.kind == "failure" {
				mv.Poster.PosterURL = ""
				fail := true
				failOnce := func() error { fail = false; return errors.New("injected") }
				failing := &hookFS{
					Fs: fs,
					onCreate: func(n string) (afero.File, error) {
						if fail {
							return nil, failOnce()
						}
						return fs.Create(n)
					},
					onOpenFile: func(n string, fl int, m os.FileMode) (afero.File, error) {
						if fail && fl&os.O_CREATE != 0 && strings.Contains(filepath.Base(n), ".nfo") {
							return nil, failOnce()
						}
						return fs.OpenFile(n, fl, m)
					},
				}
				_, err := pr260RealApply(failing, &mv, media, nil, true).Execute(context.Background(), pr260FencedCommand(&mv, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, false, true))
				require.True(t, err != nil && atomic.LoadInt32(&counter.calls) > 0)
				pr260AssertRetained(t, failing, src, sub, part, other)
				pr260AssertStageGone(t, failing, root)
				return
			}
			orch := pr260RealApply(fs, &mv, media, srv.Client(), true)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
			cmd := pr260FencedCommand(&mv, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, true, true)
			if tt.kind == "cancel" {
				ctx, cancel := context.WithCancel(context.Background())
				orch.artifactPrepared = cancel
				_, err := orch.Execute(ctx, cmd)
				cancel()
				require.Error(t, err)
				pr260AssertRetained(t, fs, src, sub, part, other)
				pr260AssertNoFinals(t, fs, finalRoot)
				pr260AssertStageGone(t, fs, root)
				return
			}
			res := g4Ok(orch.Execute(context.Background(), cmd))
			require.True(t, atomic.LoadInt32(&counter.calls) > 0 && atomic.LoadInt32(&counter.callbacks) > 0)
			if tt.kind == "metadata" {
				assert.True(t, !res.Steps.Organized && res.OrganizeResult == nil)
				pr260AssertRetained(t, fs, src, sub, part, other)
				assertComplete(t, fs, res, filepath.Dir(src), mv.Title)
			} else {
				video := res.OrganizeResult.NewPath
				require.True(t, res.Steps.Organized && !strings.Contains(video, ".javinizer-apply-") && filepath.Base(video) == mv.ID+".mp4")
				wfExist(t, fs, video)
				assertComplete(t, fs, res, filepath.Dir(video), mv.Title)
				if tt.kind == "organize" {
					pr260AssertRemoved(t, fs, src, sub, part)
				} else {
					pr260AssertRetained(t, fs, src, sub, part, other)
				}
				if tt.kind == "organize" || tt.kind == "copy" {
					stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
					assert.True(t, wfRead(t, fs, filepath.Join(filepath.Dir(video), stem+".srt")) == "subtitle" && wfRead(t, fs, filepath.Join(filepath.Dir(video), stem+"-cd2.mp4")) == "part two")
				}
				if tt.kind == "link" {
					if tt.link == organizer.LinkModeHard {
						require.True(t, os.SameFile(g4OSStat(t, src), g4OSStat(t, video)))
					} else {
						require.NotZero(t, g4Ok(os.Lstat(video)).Mode()&os.ModeSymlink)
						target := g4Ok(os.Readlink(video))
						if !filepath.IsAbs(target) {
							target = filepath.Join(filepath.Dir(video), target)
						}
						require.Equal(t, filepath.Clean(src), filepath.Clean(target))
					}
				}
			}
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestPR260InterleavingDeletionAndStagingEdges(t *testing.T) {
	t.Run("interleaving and deleted persisted movie", func(t *testing.T) {
		db, dsn := pr260ArtifactDB(t)
		mutDB := g4OpenSQLite(t, dsn)
		t.Cleanup(func() { _ = mutDB.Close() })
		mv, col, _, tgt := g4PR260Seed(t, db)
		base := afero.NewMemMapFs()
		var pubOrd, mutOrd int32
		entered, resume := make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		fs := &hookFS{Fs: base, onRename: func(o, n string) error {
			if !strings.Contains(n, string(filepath.Separator)+".javinizer-apply-") {
				once.Do(func() { close(entered) })
				<-resume
			}
			err := base.Rename(o, n)
			if err == nil {
				atomic.AddInt32(&pubOrd, 1)
			}
			return err
		}}
		src := "/incoming/PR260-ARTIFACT.mp4"
		wfWrite(t, fs, src, "video")
		match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}
		media, poster := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}, pr260PosterBytes(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(poster)
		}))
		defer srv.Close()
		mv.Poster.PosterURL = srv.URL + "/poster.jpg"
		eng := template.NewEngine()
		oldDir := g4Ok(organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, eng, nil).PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: "/library", MoveFiles: true})).TargetDir
		oldNFO, oldPoster := filepath.Join(oldDir, nfo.ResolveNFOFilename(eng, &mv, nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true})), filepath.Join(oldDir, "Source Identity-poster.jpg")
		orch := pr260RealApply(fs, &mv, media, srv.Client(), true)
		orch.artifactPrepared = func() { once.Do(func() { close(entered) }); <-resume }
		done := make(chan error, 1)
		go func() {
			_, e := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: match, DestPath: "/library", Organize: OrganizeOptions{MoveFiles: true}, Download: true, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
			done <- e
		}()
		<-entered
		resolved := make(chan error, 1)
		go func() {
			_, e := database.NewCollisionService(mutDB).Resolve(context.Background(), col.ID, models.CollisionResolutionReassign, tgt.ID)
			if e == nil {
				atomic.AddInt32(&mutOrd, 1)
			}
			resolved <- e
		}()
		release := func() { relOnce.Do(func() { close(resume) }) }
		select {
		case e := <-resolved:
			require.NoError(t, e)
		case <-time.After(3 * time.Second):
			release()
			require.NoError(t, <-resolved)
		}
		release()
		applyErr := <-done
		require.True(t, g4Ok(db.Repositories().MovieRepo.FindByID(context.Background(), mv.ID)).RenderDirty && atomic.LoadInt32(&mutOrd) > 0)
		if errors.Is(applyErr, database.ErrApplyPublicationStale) {
			pr260AssertRemoved(t, fs, oldNFO, oldPoster, oldDir)
		} else {
			require.True(t, applyErr == nil && atomic.LoadInt32(&pubOrd) < atomic.LoadInt32(&mutOrd))
		}

		db2, dsn2 := pr260ArtifactDB(t)
		mut2 := g4OpenSQLite(t, dsn2)
		t.Cleanup(func() { _ = mut2.Close() })
		mv2 := models.Movie{ContentID: "pr260-fca01-deleted", ID: "PR260-FCA01", Title: "Deleted", RenderGeneration: 3}
		require.NoError(t, db2.Create(&mv2).Error)
		fs2 := wfMemFS(t, map[string]string{"/incoming/PR260-FCA01.mp4": "source"})
		orch2 := pr260RealApply(fs2, &mv2, organizer.MediaFormatConfig{}, nil, true)
		ent2, res2 := make(chan struct{}), make(chan struct{})
		orch2.artifactPrepared = func() { close(ent2); <-res2 }
		done2 := make(chan error, 1)
		go func() {
			_, e := orch2.Execute(context.Background(), ApplyCmd{Movie: &mv2, PersistedMovie: true, PublicationFence: db2.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: "/incoming/PR260-FCA01.mp4", Name: "PR260-FCA01.mp4", Extension: ".mp4", MovieID: mv2.ID}, DestPath: "/library/FCA01", Organize: OrganizeOptions{MoveFiles: true}})
			done2 <- e
		}()
		<-ent2
		require.NoError(t, mut2.Where("content_id = ?", mv2.ContentID).Delete(&models.Movie{}).Error)
		close(res2)
		require.ErrorIs(t, <-done2, database.ErrNotFound)
		wfExist(t, fs2, "/incoming/PR260-FCA01.mp4")
		_, err := db2.Repositories().MovieRepo.FindByID(context.Background(), mv2.ID)
		require.ErrorIs(t, err, database.ErrNotFound)
	})

	t.Run("staging helpers move fault preflight and merge escape", func(t *testing.T) {
		for _, tc := range []struct {
			a, b string
			w    bool
		}{{"movie.mp4", "movie.srt", false}, {"movie.mp4", "movie.en.srt", false}, {"movie.mp4", "moviex.srt", false}, {"movie.mp4", "movie-cd2.mp4", true}, {"movie-cd1.mp4", "movie-cd2.mp4", false}, {"movie.mp4", "movie.txt", false}} {
			assert.Equal(t, tc.w, isStagedArtifactVideoSibling(tc.a, tc.b))
		}
		for _, ext := range []string{".mp4", ".mkv", ".avi", ".wmv", ".flv", ".mov", ".m4v", ".webm", ".mpg", ".mpeg", ".m2ts", ".ts"} {
			assert.True(t, isStagedArtifactVideoExtension(ext))
		}
		assert.False(t, isStagedArtifactVideoExtension(".txt"))
		for _, tc := range []struct{ s, w string }{{"movie-cd1", "movie"}, {"movie.cd2", "movie"}, {"movie_disc3", "movie"}, {"movie-part4", "movie"}, {"movie_pt5", "movie"}, {"movie-cd", ""}, {"movie-cdx", ""}, {"movie", ""}} {
			assert.Equal(t, tc.w, stagedArtifactMultipartRoot(tc.s))
		}
		assert.True(t, stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.srt") == "target.srt" && stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.en.srt") == "target.en.srt" && stagedArtifactSiblingName("movie.mp4", "target.mp4", "other.txt") == "other.txt")

		stageRoot, finalRoot, inRoot := filepath.Clean("/stage"), filepath.Clean("/final"), filepath.Clean("/incoming")
		assert.True(t, containsPath([]string{filepath.Join(stageRoot, "a"), filepath.Join(stageRoot, "b")}, filepath.Join(stageRoot, "..", "stage", "a")) && !containsPath([]string{filepath.Join(stageRoot, "a")}, filepath.Join(stageRoot, "b")))
		srcP, stgP := filepath.Join(filepath.Clean("/source"), "movie.mp4"), filepath.Join(stageRoot, "movie.mp4")
		fs := wfMemFS(t, map[string]string{srcP: "video"})
		require.NoError(t, copyArtifactFile(fs, srcP, stgP, 0o640))
		require.Error(t, copyArtifactFile(fs, filepath.Join(filepath.Clean("/source"), "missing.mp4"), filepath.Join(stageRoot, "missing.mp4"), 0o644))
		writeArtifactStageManifest(fs, stageRoot)
		stage := &artifactStage{fs: fs, root: stageRoot, finalRoot: finalRoot}
		assert.True(t, wfRead(t, fs, stgP) == "video" && g4Ok(stage.finalPath(stageRoot)) == finalRoot && g4Ok(stage.finalPath(filepath.Join(stageRoot, "sub", "movie.mp4"))) == filepath.Join(finalRoot, "sub", "movie.mp4") && g4Ok((&artifactStage{fs: fs, root: stageRoot, finalRoot: filepath.Join(inRoot, "final"), inPlace: true}).finalPath(filepath.Join(inRoot, "other", "movie.srt"))) == filepath.Join(inRoot, "other", "movie.srt"))
		_, err := stage.finalPath(filepath.Join(filepath.Clean("/outside"), "movie.mp4"))
		require.Error(t, err)
		stage.cleanup()
		wfNoExist(t, fs, stageRoot)

		for _, withLedger := range []bool{false, true} {
			base, root, src, sub, part, other, match := pr260FencedFiles(t, "move-fault")
			dest := filepath.Join(root, "published")
			mfs := &hookFS{Fs: base, onRename: func(o, n string) error {
				if filepath.Clean(o) == filepath.Clean(src) {
					return errors.New("pr260: source move denied")
				}
				return base.Rename(o, n)
			}}
			mv := &models.Movie{ContentID: "move-fault"}
			cmd := pr260ArtifactFailureCommand(mv, match, dest)
			cmd.Organize.Skip, cmd.Organize.MoveFiles = false, true
			orch := &applyOrchImpl{fs: mfs, organizer: organizer.NewOrganizer(mfs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)}
			var ledger *dupGateCapturingRevertLog
			if withLedger {
				ledger = &dupGateCapturingRevertLog{}
				orch.revertLog = ledger
			}
			res, err := orch.Execute(context.Background(), cmd)
			require.True(t, err != nil && res.FailedStep == "artifact_publication" && res.PrePublication && res.Movie == mv)
			if withLedger {
				require.True(t, len(ledger.failed) == 1 && ledger.failed[0].PrePublication && res.OperationID == "dup-gate-op")
			}
			pr260AssertNoFinals(t, base, dest)
			pr260AssertRetained(t, base, src, sub, part, other)
			pr260AssertStageGone(t, base, root)
		}

		probeFS := func(base afero.Fs, faults map[string]error) (*hookFS, *[]string) {
			var muts []string
			return &hookFS{
				Fs: base, onMkdirAll: func(p string, m os.FileMode) error { muts = append(muts, p); return base.MkdirAll(p, m) },
				onRemove: func(p string) error { muts = append(muts, p); return base.Remove(p) },
				onRename: func(a, b string) error { muts = append(muts, a); return base.Rename(a, b) },
				onStat: func(n string) (os.FileInfo, error) {
					if e, ok := faults[filepath.Clean(n)]; ok {
						return nil, e
					}
					return base.Stat(n)
				},
			}, &muts
		}
		srcNFO, blk, denied := filepath.Join("stage", "owned", "movie.nfo"), filepath.Join("library", "blocked"), filepath.Join("library", "denied")
		nonRegFS := afero.NewMemMapFs()
		require.NoError(t, nonRegFS.MkdirAll(filepath.Join("stage", "owned", "dir.nfo"), 0o755))
		for _, tc := range []struct {
			base    afero.Fs
			faults  map[string]error
			src, fn string
			wantErr string
		}{
			{afero.NewMemMapFs(), nil, filepath.Join("stage", "owned", "missing.nfo"), filepath.Join("library", "movie"), "inspect staged artifact"},
			{nonRegFS, nil, filepath.Join("stage", "owned", "dir.nfo"), filepath.Join("library", "movie"), "not a regular file"},
			{wfMemFS(t, map[string]string{srcNFO: "s", blk: "f"}), map[string]error{filepath.Clean(filepath.Join(blk, "movie", "movie.nfo")): os.ErrNotExist}, srcNFO, filepath.Join(blk, "movie"), "destination parent is not a directory"},
			{wfMemFS(t, map[string]string{srcNFO: "s"}), map[string]error{filepath.Clean(denied): os.ErrPermission}, srcNFO, denied, "inspect artifact destination parent"},
			{wfMemFS(t, map[string]string{srcNFO: "s"}), map[string]error{string(filepath.Separator): os.ErrNotExist}, srcNFO, filepath.Join(string(filepath.Separator), "missing", "movie"), ""},
		} {
			pfs, muts := probeFS(tc.base, tc.faults)
			_, err := (&artifactStage{fs: pfs, root: filepath.Join("stage", "owned"), finalRoot: tc.fn}).installPaths([]string{tc.src}, nil, "", "", nil)
			if tc.wantErr != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), tc.wantErr) && len(*muts) == 0)
			} else {
				require.NoError(t, err)
			}
		}

		mvE := &models.Movie{ID: "MERGE-1", Title: "original"}
		st := &applyPipelineState{movie: mvE, artifact: &artifactStage{fs: afero.NewMemMapFs(), root: "/stage", finalRoot: "/final"}, organizeResult: &organizer.OrganizeResult{NewPath: "/elsewhere/movie.mp4"}}
		steps := &stepCompletion{}
		err = (&applyOrchImpl{nfoGen: nfo.NewGenerator(st.artifact.fs, &nfo.Config{TemplateEngine: template.NewEngine()})}).stepMerge(ApplyCmd{Movie: mvE, Match: models.FileMatchInfo{Path: "/in/m.mp4", Name: "m.mp4"}}, st, steps)
		require.True(t, err != nil && strings.Contains(err.Error(), "escapes staging area") && st.movie == mvE && !steps.Merged)
	})
}
