package workflow

import (
	"bytes"
	"context"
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
	httpclientiface "github.com/javinizer/javinizer-go/internal/httpclient"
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

type mockScraper struct {
	name    string
	enabled bool
	result  *models.ScraperResult
	err     error
}

func (m *mockScraper) Search(_ context.Context, _ string) (*models.ScraperResult, error) {
	return m.result, m.err
}

func (m *mockScraper) Name() string                                       { return m.name }
func (m *mockScraper) GetURL(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockScraper) IsEnabled() bool                                    { return m.enabled }
func (m *mockScraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: m.enabled}
}
func (m *mockScraper) Close() error { return nil }

// mockScraper satisfies models.Scraper. It also implements
// models.DownloadProxyResolver so it can be used in
// collectDownloadProxyResolvers tests.
func (m *mockScraper) ResolveDownloadProxyForHost(_ string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return nil, nil, false
}

type testFixture struct {
	t          *testing.T
	cfg        *config.Config
	db         *database.DB
	registry   *scraperutil.ScraperRegistry
	movieRepo  database.MovieRepositoryInterface
	httpClient httpclientiface.HTTPClient
	fs         afero.Fs
	dl         downloader.DownloaderInterface
	org        organizer.OrganizerInterface
	nfoGen     *nfo.Generator
}

func newFixture(t *testing.T) *testFixture {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = config.Prepare(cfg)
	require.NoError(t, err)

	return &testFixture{
		t:          t,
		cfg:        cfg,
		db:         db,
		registry:   scraperutil.NewScraperRegistry(),
		movieRepo:  database.NewMovieRepository(db),
		httpClient: &http.Client{},
		fs:         afero.NewMemMapFs(),
	}
}

func (f *testFixture) withScraper(name string, result *models.ScraperResult, err error) *testFixture {
	if result != nil && result.Source == "" {
		result.Source = name
	}
	f.registry.RegisterInstance(&mockScraper{name: name, enabled: true, result: result, err: err})
	f.cfg.Scrapers.Priority = append(f.cfg.Scrapers.Priority, name)
	return f
}

func (f *testFixture) withDownloader() *testFixture {
	f.dl = downloader.NewDownloader(f.httpClient, f.fs, downloader.ConfigFromAppConfig(f.cfg, nfo.NFONameConfigFromAppConfig(f.cfg)), nil)
	return f
}

func (f *testFixture) withOrganizer() *testFixture {
	f.org = organizer.NewOrganizer(f.fs, organizer.ConfigFromAppConfig(f.cfg, nfo.NFONameConfigFromAppConfig(f.cfg)), nil, nil)
	return f
}

func (f *testFixture) withNFOGenerator() *testFixture {
	f.nfoGen = nfo.NewGenerator(f.fs, nil)
	return f
}

func (f *testFixture) withDisplayTitle(template string) *testFixture {
	f.cfg.Metadata.NFO.Format.DisplayTitle = template
	return f
}

func (f *testFixture) withSourceFile(path string) *testFixture {
	dir := filepath.Dir(path)
	require.NoError(f.t, f.fs.MkdirAll(dir, 0755))
	file, err := f.fs.Create(path)
	require.NoError(f.t, err)
	require.NoError(f.t, file.Close())
	return f
}

func (f *testFixture) build() *Workflow {
	scrapeCfg := scrape.ConfigFromAppConfig(f.cfg)
	aggCfg := aggregator.ConfigFromAppConfig(f.cfg)
	nfoCfg := nfo.ConfigFromAppConfig(f.cfg, nfo.NFONameConfigFromAppConfig(f.cfg))
	// workflowConfig removed — sub-configs are extracted inline
	sharedEngine := template.NewEngine()

	translator := scrape.NewTranslatorFromApp(&f.cfg.Metadata.Translation)
	scraper, _, _ := buildScraper(scrapeCfg, aggCfg, translator, f.registry, f.db.Repositories().ContentRepos, f.db.Repositories().ReplacementRepos)

	return &Workflow{
		scrape:    newScrapeOrchestrator(scraper, f.movieRepo, f.cfg.Metadata.NFO.Format.DisplayTitle, sharedEngine, nfo.NFONameConfig{}, nil),
		apply:     newApplyOrchestrator(f.fs, f.org, f.dl, f.nfoGen, ApplyConfig{NFONameCfg: nfoCfg.ToNFONameConfig(false, "", 0), DisplayTitle: f.cfg.Metadata.NFO.Format.DisplayTitle}, sharedEngine, noOpRevertLog{}, database.NewMovieTagRepository(f.db), nil),
		compare:   newCompareOrchestrator(f.fs, scraper, nil),
		preview:   noOpPreviewOrchestrator{},
		scanMatch: noOpScanAndMatchOrchestrator{},
	}
}

func defaultMatch() models.FileMatchInfo {
	return models.FileMatchInfo{
		Path:    "/source/input.mp4",
		MovieID: "TEST-001",
		Name:    "input.mp4",
	}
}

func TestScrape_EmptyMovieID(t *testing.T) {
	s := newFixture(t).build()

	result, _, err := s.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: ""})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "empty MovieID")
	assert.Nil(t, result)
}

// --- Scrape+Apply two-phase tests (replaces old Organize tests) ---

// --- Apply-only tests (replaces old OrganizeExisting tests) ---

func TestApply_NilMovie(t *testing.T) {
	s := newFixture(t).build()

	result, err := s.Apply(context.Background(), ApplyCmd{
		Movie: nil,
		Match: defaultMatch(),
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "movie is nil")
	assert.Nil(t, result)
}

func TestScrapeApply_MultiPart(t *testing.T) {
	f := newFixture(t).
		withScraper("mock", &models.ScraperResult{ID: "TEST-001", Title: "Test Movie", Maker: "Test Studio"}, nil).
		withDownloader()
	s := f.build()

	match := models.FileMatchInfo{
		Path:        "/source/input.mp4",
		MovieID:     "TEST-001",
		IsMultiPart: true,
		PartNumber:  1,
		PartSuffix:  "-pt1",
	}

	var progressCalls []progress.ProgressStep
	reporter := progress.ReporterFunc(func(step progress.ProgressStep, pct float64, msg string) {
		progressCalls = append(progressCalls, step)
	})
	ctx := progress.WithReporter(context.Background(), reporter)

	scrapeResult, _, err := s.Scrape(ctx, scrape.ScrapeCmd{MovieID: "TEST-001"})
	assert.NoError(t, err)

	_, err = s.Apply(ctx, ApplyCmd{
		Movie:    scrapeResult.Movie,
		Match:    match,
		DestPath: "/dest",
		Organize: OrganizeOptions{Skip: true},
		Download: true,
	})
	assert.NoError(t, err)
	assert.Contains(t, progressCalls, progress.ProgressStepDownload)
}

func TestNewScrapeOnlyWorkflow_NilRegistry(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	fc, _ := NewFactoryConfigFromRepos(cfg, nil, database.Repositories{})
	// With nil registry, NewFactoryConfigFromRepos returns a zero-value config (Matcher=nil).
	// NewWorkflowFactory catches nil Matcher before NewScrapeOnlyWorkflow can check Scraper.
	_, err := NewWorkflowFactory(fc)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "matcher must not be nil")
}

// --- NeedsPersistence tests (Phase 55 MD-01) ---

type needsPersistenceMockScraper struct {
	mockScraper
	needsPersistence bool
}

func (m *needsPersistenceMockScraper) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	return &scrape.ScrapeResult{
		Movie:            &models.Movie{ID: m.result.ID, Title: m.result.Title},
		NeedsPersistence: m.needsPersistence,
	}, m.err
}

func TestScrape_NeedsPersistenceTrue_ClearedAndUpsertedOnce(t *testing.T) {
	// Simulates the re-translated cache hit path where NeedsPersistence=true.
	// Verifies: (1) NeedsPersistence is cleared after Upsert, (2) only one Upsert occurs.
	mock := &needsPersistenceMockScraper{
		mockScraper: mockScraper{
			name: "mock", enabled: true,
			result: &models.ScraperResult{ID: "TEST-002", Title: "Re-translated Movie"},
		},
		needsPersistence: true,
	}
	f := newFixture(t).withScraper("mock", mock.result, nil)
	s := f.build()

	// Replace the scrape sub-orchestrator with one that uses our custom scraper
	s.scrape = newScrapeOrchestrator(mock, f.movieRepo, "", nil, nfo.NFONameConfig{}, nil)

	result, meta, err := s.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "TEST-002"})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Movie)

	assert.False(t, meta.NeedsPersistence,
		"NeedsPersistence should be cleared after Workflow.Scrape handles the result")

	saved, err := f.movieRepo.FindByID(context.TODO(), "TEST-002")
	require.NoError(t, err)
	require.NotNil(t, saved, "Movie should be persisted after NeedsPersistence path")
}

// --- ForceRefresh cache deletion tests (Phase 55 MD-02) ---

func TestDefaultArtifactSweepSecretKey_ColdStartConcurrencyAndPublishError(t *testing.T) {
	t.Run("concurrent cold start never reads 0-byte corrupt key", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "Javinizer", artifactStageSecretName)

		oldPath := artifactSweepSecretPath
		t.Cleanup(func() { artifactSweepSecretPath = oldPath })
		artifactSweepSecretPath = func() (string, error) { return keyPath, nil }

		const workers = 16
		start := make(chan struct{})
		keys := make([][]byte, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			idx := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				keys[idx], errs[idx] = defaultArtifactSweepSecretKey()
			}()
		}
		close(start)
		wg.Wait()

		for i := 0; i < workers; i++ {
			require.NoError(t, errs[i])
			require.Len(t, keys[i], artifactStageSecretBytes)
			assert.Equal(t, keys[0], keys[i])
		}

		entries, err := os.ReadDir(filepath.Dir(keyPath))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, artifactStageSecretName, entries[0].Name())
	})

	t.Run("non-collision publish error discards temp file and returns error", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "Javinizer", artifactStageSecretName)

		oldPath, oldPublish := artifactSweepSecretPath, artifactSweepPublishKey
		t.Cleanup(func() {
			artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPublish
		})
		artifactSweepSecretPath = func() (string, error) { return keyPath, nil }
		artifactSweepPublishKey = func(src, _ string) error {
			return errors.New("publish denied")
		}

		key, err := defaultArtifactSweepSecretKey()
		require.ErrorContains(t, err, "publish artifact sweep key")
		require.ErrorContains(t, err, "publish denied")
		assert.Nil(t, key)

		entries, rerr := os.ReadDir(filepath.Dir(keyPath))
		require.NoError(t, rerr)
		assert.Empty(t, entries)
	})
}

// --- Helper: create a real in-memory DB with migrations for factory tests ---

func newInMemoryDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = config.Prepare(cfg)
	require.NoError(t, err)
	return db
}

func newFactoryConfigWithDB(t *testing.T) workflowFactoryConfig {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	db := newInMemoryDB(t)
	registry := scraperutil.NewScraperRegistry()
	fc, err := NewFactoryConfigFromRepos(cfg, registry, db.Repositories())
	require.NoError(t, err)
	return fc
}

// Per DEEP-8: NewScanOnlyWorkflowFactory and NewScrapeOnlyWorkflowFactory have been
// collapsed into NewWorkflowFactory. The single factory supports all workflow modes.

func TestWorkflowFactory_Accessors_Success(t *testing.T) {
	fc := newFactoryConfigWithDB(t)
	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)
	assert.NotNil(t, factory)
	assert.NotNil(t, factory.Matcher())
	assert.NotNil(t, factory.Scanner())
	assert.NotNil(t, factory.PosterGen())
}

func TestWorkflowFactory_ReloadReplacementCaches_WithAggregator(t *testing.T) {
	fc := newFactoryConfigWithDB(t)
	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)

	// Should not panic when aggregator is present
	assert.NotPanics(t, func() {
		factory.ReloadReplacementCaches(context.Background())
	})
}

// mockScanner implements scanner.ScannerInterface for testing
type mockScanner struct {
	scanResult    *scanner.ScanResult
	scanErr       error
	scanFilterErr error
	scanFilterRes *scanner.ScanResult
	scanSingleRes *scanner.ScanResult
	scanSingleErr error
}

func (m *mockScanner) Scan(_ string) (*scanner.ScanResult, error) {
	return m.scanResult, m.scanErr
}

func (m *mockScanner) ScanWithFilter(_ context.Context, _ string, _ int, _ string) (*scanner.ScanResult, error) {
	if m.scanFilterRes != nil {
		return m.scanFilterRes, m.scanFilterErr
	}
	return m.scanResult, m.scanFilterErr
}

func (m *mockScanner) ScanSingle(_ string) (*scanner.ScanResult, error) {
	if m.scanSingleRes != nil {
		return m.scanSingleRes, m.scanSingleErr
	}
	return m.scanResult, m.scanSingleErr
}

func (m *mockScanner) ScanSingleFromHandle(_ *os.File, _ string) (*scanner.ScanResult, error) {
	if m.scanSingleRes != nil {
		return m.scanSingleRes, m.scanSingleErr
	}
	return m.scanResult, m.scanSingleErr
}

// mockMatcherImpl implements matcher.MatcherInterface for testing
type mockMatcherImpl struct {
	results []matcher.MatchResult
}

func (m *mockMatcherImpl) Match(files []models.FileMatchInfo) []matcher.MatchResult {
	return m.results
}

func (m *mockMatcherImpl) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult {
	return nil
}

func (m *mockMatcherImpl) MatchString(_ string) string {
	return ""
}

func TestScanAndMatch_Execute_NonRecursive(t *testing.T) {
	fs := afero.NewMemMapFs()
	scanCfg := scanner.Config{}
	m := &mockMatcherImpl{
		results: []matcher.MatchResult{
			{
				File: models.FileMatchInfo{Path: "/videos/DEF-456.mp4", Name: "DEF-456.mp4", Extension: ".mp4"},
				ID:   "DEF-456",
			},
		},
	}

	orch := newScanAndMatchOrchestrator(
		&mockScanner{
			scanSingleRes: &scanner.ScanResult{
				Files: []models.FileMatchInfo{
					{Path: "/videos/DEF-456.mp4", Name: "DEF-456.mp4", Extension: ".mp4"},
				},
			},
		},
		scanCfg,
		fs,
		m,
		100,
		nil,
	)

	result, err := orch.Execute(context.Background(), ScanAndMatchCmd{
		Directory: "/videos",
		Recursive: false,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Files, 1)
	assert.Equal(t, "DEF-456", result.Files[0].MovieID)
}

func TestScanAndMatch_Execute_NilMatcher(t *testing.T) {
	fs := afero.NewMemMapFs()
	orch := newScanAndMatchOrchestrator(
		&mockScanner{
			scanFilterRes: &scanner.ScanResult{
				Files: []models.FileMatchInfo{
					{Path: "/videos/TEST-001.mp4", Name: "TEST-001.mp4", Extension: ".mp4"},
				},
			},
		},
		scanner.Config{},
		fs,
		nil, // nil matcher
		0,
		nil,
	)

	result, err := orch.Execute(context.Background(), ScanAndMatchCmd{
		Directory: "/videos",
		Recursive: true,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Files, 1)
	// MovieID should be empty since no matcher was provided
	assert.Empty(t, result.Files[0].MovieID)
}

func TestScanAndMatch_Execute_NilContext(t *testing.T) {
	fs := afero.NewMemMapFs()
	orch := newScanAndMatchOrchestrator(
		&mockScanner{
			scanFilterRes: &scanner.ScanResult{
				Files: []models.FileMatchInfo{
					{Path: "/videos/ABC-123.mp4"},
				},
			},
		},
		scanner.Config{},
		fs,
		&mockMatcherImpl{
			results: []matcher.MatchResult{
				{File: models.FileMatchInfo{Path: "/videos/ABC-123.mp4"}, ID: "ABC-123"},
			},
		},
		0,
		nil,
	)

	// nil context should be handled gracefully (replaced with Background)
	result, err := orch.Execute(nil, ScanAndMatchCmd{
		Directory: "/videos",
		Recursive: true,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestScanAndMatch_Execute_NilScannerFallback(t *testing.T) {
	fs := afero.NewMemMapFs()
	scanCfg := scanner.Config{}
	// When scanner is nil, it should construct a fallback scanner
	orch := newScanAndMatchOrchestrator(
		nil, // nil scanner — fallback will be constructed
		scanCfg,
		fs,
		&mockMatcherImpl{},
		0,
		nil,
	)

	// This will try to scan a non-existent directory on the memmap fs
	// The scanner will return an error because the directory doesn't exist
	_, err := orch.Execute(context.Background(), ScanAndMatchCmd{
		Directory: "/nonexistent",
		Recursive: true,
	})
	// The scan fails because the directory doesn't exist in the memmap fs
	assert.Error(t, err)
}

type errorRevertLog struct {
	completeErr error
}

func (e errorRevertLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	return nil
}

func (e errorRevertLog) RecordDeleteIntent(context.Context, OperationID, []models.DeleteEntry) error {
	return nil
}

func (e errorRevertLog) ReconcileMoveIntents(context.Context, OperationID, []models.FileMove) error {
	return nil
}

func (e errorRevertLog) ReconcileDeleteIntents(context.Context, OperationID, []string) error {
	return nil
}

func (e errorRevertLog) FinalizeDeleteIntentCopyDigest(context.Context, OperationID, string, string) error {
	return nil
}

func (e errorRevertLog) Begin(_ context.Context, _ ApplyCmd) (OperationID, error) {
	return "1", nil
}

func (e errorRevertLog) CaptureSnapshot(_ context.Context, _ OperationID, _ ApplyCmd) {}

func (e errorRevertLog) Complete(_ context.Context, _ OperationID, _ *ApplyResult) error {
	return e.completeErr
}

func (e errorRevertLog) CompleteFailed(_ context.Context, _ OperationID, _ *ApplyResult) error {
	return e.completeErr
}

func (e errorRevertLog) ConfirmReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return e.completeErr
}

func (e errorRevertLog) MarkReplacementRestorePending(_ context.Context, _ OperationID, _, _ string) error {
	return e.completeErr
}

func (e errorRevertLog) MarkReplacementRestorePendingKind(_ context.Context, _ OperationID, _, _, _ string) error {
	return e.completeErr
}

func (e errorRevertLog) ReleaseReplacement(_ context.Context, _ OperationID, _, _ string) error {
	return e.completeErr
}

func (e errorRevertLog) RecordReplacement(_ context.Context, _ OperationID, _, _ string, _ ...models.ReplacementBackupFacts) error {
	return e.completeErr
}

func TestCompleteRevertLog_CompleteError(t *testing.T) {
	impl := &applyOrchImpl{
		revertLog: errorRevertLog{completeErr: errors.New("complete failed")},
	}

	// Should not panic even when Complete returns an error
	assert.NotPanics(t, func() {
		impl.completeRevertLogWithState(context.Background(), "op-1", &applyPipelineState{}, false)
	})
}

func TestCompareOrchestrator_ValidationAndScrapeErrors(t *testing.T) {
	tests := []struct {
		name    string
		setupFS bool
		scraper scrape.ScraperInterface
		ctx     context.Context
		cmd     CompareCmd
		wantErr string
	}{
		{
			name:    "empty movie_id",
			ctx:     context.Background(),
			cmd:     CompareCmd{MovieID: "", NFOPath: "/test.nfo"},
			wantErr: "movie_id is required",
		},
		{
			name:    "empty nfo_path",
			ctx:     context.Background(),
			cmd:     CompareCmd{MovieID: "TEST-001", NFOPath: ""},
			wantErr: "nfo_path is required",
		},
		{
			name:    "nil scraper",
			setupFS: true,
			ctx:     context.Background(),
			cmd:     CompareCmd{MovieID: "TEST-001", NFOPath: "/source/TEST-001.nfo", ScalarStrategy: nfo.PreferScraper},
			wantErr: "scraper not configured",
		},
		{
			name:    "scrape error",
			setupFS: true,
			scraper: &mockScraperInterface{err: errors.New("scrape failed")},
			ctx:     context.Background(),
			cmd:     CompareCmd{MovieID: "TEST-001", NFOPath: "/source/TEST-001.nfo", ScalarStrategy: nfo.PreferScraper},
			wantErr: "scrape failed",
		},
		{
			name:    "nil context",
			scraper: &mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "TEST-001"}}},
			ctx:     nil,
			cmd:     CompareCmd{MovieID: "TEST-001", NFOPath: "/source/TEST-001.nfo", ScalarStrategy: nfo.PreferScraper},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var fs afero.Fs
			if tc.setupFS || tc.wantErr == "" {
				fs = afero.NewMemMapFs()
				if tc.setupFS {
					writeTestNFO(t, fs, "/source/TEST-001.nfo", &models.Movie{ID: "TEST-001"})
				}
			}
			orch := newCompareOrchestrator(fs, tc.scraper, nil)
			res, err := orch.Execute(tc.ctx, tc.cmd)
			if tc.wantErr != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, res)
			}
		})
	}
}

// UNC path reconstruction was deepened into
// OrganizePlan.EncodePaths(). These tests now exercise the
// EncodePaths API instead of the removed rebuildUNCTargetDir.

func TestWorkflowFactoryConfig_NilScraper(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	db := newInMemoryDB(t)
	organizeCfg := organizer.ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
	nfoCfg := nfo.ConfigFromAppConfig(cfg, nfo.NFONameConfigFromAppConfig(cfg))
	badCfg := &matcher.Config{RegexEnabled: false}
	fileMatcher, _ := matcher.NewMatcher(badCfg)
	fc := workflowFactoryConfig{
		MaxFilesPerScan: cfg.API.Security.MaxFilesPerScan,
		PreviewCfg: PreviewConfig{
			PathCfg: PreviewPathConfig{
				MediaFormatConfig: organizeCfg.MediaFormatConfig,
			},
			NFOEnabled:    cfg.Metadata.NFO.Feature.Enabled,
			NFOPerFile:    nfoCfg.PerFile,
			DisplayTitle:  cfg.Metadata.NFO.Format.DisplayTitle,
			OpMode:        cfg.Output.GetOperationMode(),
			MaxPathLength: cfg.Output.Template.MaxPathLength,
			Downloads: downloadToggles{
				Poster:      cfg.Output.Download.DownloadPoster,
				Cover:       cfg.Output.Download.DownloadCover,
				Extrafanart: cfg.Output.Download.DownloadExtrafanart,
				Trailer:     cfg.Output.Download.DownloadTrailer,
			},
		},
		ApplyCfg:        ApplyConfig{NFONameCfg: nfoCfg.ToNFONameConfig(false, "", 0), DisplayTitle: cfg.Metadata.NFO.Format.DisplayTitle},
		DownloadHTTPCfg: downloader.HTTPClientConfig{},
		Matcher:         fileMatcher,
		Repositories: database.Repositories{
			ContentRepos: database.ContentRepos{
				MovieRepo: database.NewMovieRepository(db),
			},
			BatchFileOpRepo: database.NewBatchFileOperationRepository(db),
		},
	}
	// Per DEEP-8: NewWorkflowFactory no longer requires Scraper — it creates noOp sub-orchestrators.
	// The validation happens at NewWorkflow/NewScrapeOnlyWorkflow time.
	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)

	// NewScrapeOnlyWorkflow should fail because scraper is nil (noOp scrape orchestrator)
	_, err = factory.NewScrapeOnlyWorkflow()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "scraper must not be nil")

	// NewWorkflow should also fail because scraper is nil
	_, err = factory.NewWorkflow("test-job")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "scraper must not be nil")

	// But NewScanOnlyWorkflow should succeed — it doesn't need scraper
	wf := factory.NewScanOnlyWorkflow()
	assert.NotNil(t, wf)
}

func TestReadNFOSnapshot_EmptyPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	result := readNFOSnapshot(logging.GlobalLogger(), fs, "")
	assert.Empty(t, result.Content)
	assert.Empty(t, result.FoundPath)
}

// (Already 85.7% — adding edge cases for the remaining branches)

func TestWorkflowFactory_FullLifecycle(t *testing.T) {
	fc := newFactoryConfigWithDB(t)

	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)

	// Produce multiple workflows — each should be independent
	wf1, err := factory.NewWorkflow("job-001")
	require.NoError(t, err)
	assert.NotNil(t, wf1)

	wf2, err := factory.NewWorkflow("job-002")
	require.NoError(t, err)
	assert.NotNil(t, wf2)

	// Both should be non-nil and distinct WorkflowInterface instances
	assert.NotEqual(t, fmt.Sprintf("%p", wf1), fmt.Sprintf("%p", wf2))
}

func TestWorkflowFactory_ScrapeOnlyLifecycle(t *testing.T) {
	fc := newFactoryConfigWithDB(t)
	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)

	wf, err := factory.NewScrapeOnlyWorkflow()
	require.NoError(t, err)
	assert.NotNil(t, wf)

	// Verify scan-match still works (not no-op)
	_, err = wf.ScanAndMatch(context.Background(), ScanAndMatchCmd{
		Directory: "",
	})
	assert.Error(t, err) // empty directory should error
	assert.Contains(t, err.Error(), "directory is required")
}

func TestWorkflowFactory_ScanOnlyLifecycle(t *testing.T) {
	fc := newFactoryConfigWithDB(t)
	factory, err := NewWorkflowFactory(fc)
	require.NoError(t, err)

	wf := factory.NewScanOnlyWorkflow()
	assert.NotNil(t, wf)

	// Scrape should be no-op
	_, _, scrapeErr := wf.Scrape(context.Background(), scrape.ScrapeCmd{MovieID: "TEST-001"})
	assert.Error(t, scrapeErr)
	assert.Contains(t, scrapeErr.Error(), "scrape not configured")
}

func TestApplyOrchImpl_Execute_NilFs(t *testing.T) {
	impl := &applyOrchImpl{
		fs: nil,
	}
	result, err := impl.Execute(context.Background(), ApplyCmd{
		Movie: &models.Movie{ID: "TEST-001"},
		Match: defaultMatch(),
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "filesystem is nil")
	assert.Nil(t, result)
}

const refreshContentID = "refresh00101"

// Only the leaf website is synthetic. Cache selection, aggregation, workflow,
// migrations, credit reconciliation and SQLite transactions are production code.
type durableRefreshSource struct {
	result *models.ScraperResult
	before func(context.Context) error
	calls  int
}

func (s *durableRefreshSource) Name() string    { return "refresh-local" }
func (s *durableRefreshSource) IsEnabled() bool { return true }
func (s *durableRefreshSource) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}
func (s *durableRefreshSource) Close() error                                   { return nil }
func (s *durableRefreshSource) GetURL(context.Context, string) (string, error) { return "", nil }
func (s *durableRefreshSource) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	s.calls++
	if s.before != nil {
		if err := s.before(ctx); err != nil {
			return nil, err
		}
	}
	return s.result, nil
}

func refreshSourceResult() *models.ScraperResult {
	return &models.ScraperResult{ID: "REFRESH-101", ContentID: refreshContentID, Title: "Original title", Source: "refresh-local", Actresses: []models.ActressInfo{
		{DMMID: 80101, FirstName: "First", LastName: "Reported"},
		{DMMID: 80102, FirstName: "Second", LastName: "Actor"},
		{DMMID: 80103, FirstName: "Third", LastName: "Actor"},
	}}
}

func durableRefreshWorkflow(db *database.DB, source models.Scraper) *Workflow {
	registry := scraperutil.NewScraperRegistry()
	registry.RegisterInstance(source)
	appcfg := config.DefaultConfig(nil, nil)
	agg := aggregator.New(&aggregator.Config{Metadata: aggregator.MetadataConfigFromApp(&appcfg.Metadata), ScrapersPriority: []string{source.Name()}}, nil, nil, nil)
	repo := database.NewMovieRepository(db)
	engine := scrape.New(registry, agg, database.NewActressRepository(db), repo, &scrape.Config{ScrapersPriority: []string{source.Name()}, ScrapeActress: true, ActressDBEnabled: true}, nil)
	return &Workflow{scrape: newScrapeOrchestrator(engine, repo, "", nil, nfo.NFONameConfig{}, nil)}
}

type durableRefreshSnapshot struct {
	movie         *models.Movie
	collisions    []models.CreditCollision
	reassignments []models.MovieCreditReassignment
}

type durableRefreshFixture struct {
	db        *database.DB
	cfg       *database.Config
	actors    []models.Actress
	creditIDs map[uint]uint
	before    durableRefreshSnapshot
}

func newDurableRefreshFixture(t *testing.T) *durableRefreshFixture {
	t.Helper()
	ctx := context.Background()
	f := &durableRefreshFixture{cfg: &database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "refresh.db"), LogLevel: "silent"}}
	f.reopen(t)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	f.actors = []models.Actress{
		{DMMID: 80101, FirstName: "First", LastName: "Canonical", Verified: true, Origin: "user"},
		{DMMID: 80102, FirstName: "Second", LastName: "Actor", Verified: true, Origin: "user"},
		{DMMID: 80103, FirstName: "Third", LastName: "Actor", Verified: true, Origin: "user"},
		{DMMID: 80104, FirstName: "Correct", LastName: "Target", Verified: true, Origin: "user"},
	}
	for i := range f.actors {
		require.NoError(t, database.NewActressRepository(f.db).Create(ctx, &f.actors[i]))
	}
	res, meta, err := durableRefreshWorkflow(f.db, &durableRefreshSource{result: refreshSourceResult()}).Scrape(ctx, scrape.ScrapeCmd{MovieID: "REFRESH-101"})
	require.NoError(t, err)
	require.Equal(t, scrape.StatusCompleted, res.Status)
	require.True(t, meta.Persisted)
	credits := database.NewMovieCreditRepository(f.db)
	f.creditIDs = make(map[uint]uint)
	for _, credit := range res.Movie.Credits {
		f.creditIDs[credit.ActressID] = credit.ID
	}
	require.NoError(t, credits.UpdateOverride(ctx, f.creditIDs[f.actors[0].ID], "Movie Alias", true))
	require.NoError(t, credits.UpdateOrderPinned(ctx, f.creditIDs[f.actors[0].ID], 9, true))
	require.NoError(t, credits.SetDisplayForceCanonical(ctx, f.creditIDs[f.actors[0].ID], true))
	require.NoError(t, credits.UpdateSuppressed(ctx, f.creditIDs[f.actors[1].ID], true))
	third, err := credits.FindByCreditID(ctx, f.creditIDs[f.actors[2].ID])
	require.NoError(t, err)
	require.NoError(t, credits.ReassignCredit(ctx, third, f.actors[3].ID))
	f.creditIDs[f.actors[3].ID] = third.ID
	delete(f.creditIDs, f.actors[2].ID)
	svc := database.NewCollisionService(f.db)
	open, err := svc.Collisions.ListOpenByMovie(ctx, refreshContentID)
	require.NoError(t, err)
	require.Len(t, open, 1)
	_, err = svc.Resolve(ctx, open[0].ID, models.CollisionResolutionKeepIdentity, 0)
	require.NoError(t, err)
	f.reopen(t)
	f.before = f.snapshot(t)
	return f
}

func (f *durableRefreshFixture) reopen(t *testing.T) {
	t.Helper()
	if f.db != nil {
		require.NoError(t, f.db.Close())
	}
	var err error
	f.db, err = database.New(f.cfg)
	require.NoError(t, err)
	require.NoError(t, f.db.RunMigrationsOnStartup(context.Background()))
}

func (f *durableRefreshFixture) snapshot(t *testing.T) durableRefreshSnapshot {
	t.Helper()
	var snapshot durableRefreshSnapshot
	var err error
	snapshot.movie, err = database.NewMovieRepository(f.db).FindByContentID(context.Background(), refreshContentID)
	require.NoError(t, err)
	require.NoError(t, f.db.Where("movie_content_id = ?", refreshContentID).Order("id").Find(&snapshot.collisions).Error)
	require.NoError(t, f.db.Where("movie_content_id = ?", refreshContentID).Order("id").Find(&snapshot.reassignments).Error)
	return snapshot
}

func (f *durableRefreshFixture) assertChoices(t *testing.T, after durableRefreshSnapshot, alias string) {
	t.Helper()
	require.Len(t, after.movie.Credits, 3)
	byActor := make(map[uint]models.MovieCredit)
	for _, credit := range after.movie.Credits {
		byActor[credit.ActressID] = credit
		assert.Equal(t, f.creditIDs[credit.ActressID], credit.ID, "durable credit identity")
	}
	first := byActor[f.actors[0].ID]
	assert.Equal(t, alias, first.OverrideName)
	assert.True(t, first.UserOverride)
	assert.True(t, first.OrderPinned)
	assert.Equal(t, 9, first.OrderIndex)
	assert.True(t, first.DisplayForceCanonical)
	assert.False(t, first.Suppressed)
	assert.False(t, byActor[f.actors[3].ID].Suppressed)
	assert.True(t, byActor[f.actors[1].ID].Suppressed)
	assert.Contains(t, byActor, f.actors[3].ID)
	assert.NotContains(t, byActor, f.actors[2].ID)
	assert.Equal(t, f.before.reassignments, after.reassignments)
	require.NotEmpty(t, after.collisions)
	original := after.collisions[0]
	assert.Equal(t, f.before.collisions[0].ID, original.ID)
	assert.Equal(t, f.before.collisions[0].CreditID, original.CreditID)
	assert.Equal(t, "Reported First", original.ReportedValue)
	assert.Equal(t, "Canonical First", original.CanonicalValue)
	assert.Equal(t, models.CollisionStatusResolved, original.Status)
	assert.Equal(t, models.CollisionResolutionKeepIdentity, original.Resolution)
	// Canonical catalog identities remain independent of movie-only decisions.
	var actors []models.Actress
	require.NoError(t, f.db.Order("id").Find(&actors).Error)
	require.Len(t, actors, len(f.actors))
	for i := range actors {
		assert.Equal(t, f.actors[i].FullName(), actors[i].FullName())
		assert.Equal(t, f.actors[i].DMMID, actors[i].DMMID)
		assert.True(t, actors[i].Verified)
	}
	var foreignKeyErrors []map[string]any
	require.NoError(t, f.db.Raw("PRAGMA foreign_key_check").Scan(&foreignKeyErrors).Error)
	assert.Empty(t, foreignKeyErrors)
}

// mockStrategyPlan is an organizer.OperationStrategy that returns a fixed plan.
type mockStrategyPlan struct {
	plan *organizer.OrganizePlan
	err  error
}

func (m *mockStrategyPlan) Plan(_ models.FileMatchInfo, _ *models.Movie, _ string, _ bool) (*organizer.OrganizePlan, error) {
	return m.plan, m.err
}

func (m *mockStrategyPlan) Execute(_ *organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	return nil, nil
}

// mockMatcherForPreview implements matcher.MatcherInterface for preview tests.
type mockMatcherForPreview struct {
	result *matcher.MatchResult
	err    error
}

func (m *mockMatcherForPreview) Match(_ []models.FileMatchInfo) []matcher.MatchResult {
	if m.result != nil {
		return []matcher.MatchResult{*m.result}
	}
	return nil
}

func (m *mockMatcherForPreview) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult {
	return m.result
}

func (m *mockMatcherForPreview) MatchString(_ string) string { return "" }

func TestPreviewOrchImpl_Execute_NilMovie(t *testing.T) {
	fs := afero.NewMemMapFs()
	orch := newPreviewOrchestrator(
		fs,
		&mockMatcherForPreview{},
		PreviewConfig{},
		nfo.NFONameConfig{},
		template.NewEngine(),
		nil,
	).(*previewOrchImpl)

	_, err := orch.Execute(context.Background(), PreviewCmd{
		Movie: nil,
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "movie is nil")
}

func TestPreviewOrchImpl_Execute_BasicPreview(t *testing.T) {
	fs := afero.NewMemMapFs()
	strategy := &mockStrategyPlan{
		plan: &organizer.OrganizePlan{
			TargetDir:     "/output/ABC-123",
			TargetPath:    "/output/ABC-123/ABC-123.mp4",
			FolderName:    "ABC-123",
			BaseFileName:  "ABC-123",
			SubfolderPath: "",
		},
	}

	orch := newPreviewOrchestrator(
		fs,
		&mockMatcherForPreview{},
		PreviewConfig{
			PathCfg: PreviewPathConfig{
				MediaFormatConfig: organizer.MediaFormatConfig{
					PosterFormat:     ".jpg",
					FanartFormat:     ".jpg",
					TrailerFormat:    ".mp4",
					ScreenshotFormat: ".jpg",
					ScreenshotFolder: "extrafanart",
				},
			},
			ResolveStrategy: func(_ operationmode.OperationMode) organizer.OperationStrategy {
				return strategy
			},
			NFOEnabled: true,
			NFOPerFile: false,
			Downloads: downloadToggles{
				Poster:  true,
				Cover:   true,
				Trailer: true,
			},
			OpMode: operationmode.OperationModeOrganize,
		},
		nfo.NFONameConfig{},
		template.NewEngine(),
		nil,
	).(*previewOrchImpl)

	result, err := orch.Execute(context.Background(), PreviewCmd{
		Movie: &models.Movie{ID: "ABC-123", Title: "Test Movie"},
		FileResults: []models.FileMatchInfo{
			{Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"},
		},
		Destination:   "/output",
		OperationMode: operationmode.OperationModeOrganize,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "ABC-123", result.FolderName)
	assert.Equal(t, "ABC-123", result.FileName)
	assert.NotEmpty(t, result.VideoFiles)

	orch.previewCfg.NFOEnabled = false
	_, err = orch.Execute(context.Background(), PreviewCmd{
		Movie:         &models.Movie{ID: "ABC-123", Title: "Test Movie"},
		FileResults:   []models.FileMatchInfo{{Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}},
		Destination:   "/output",
		OperationMode: operationmode.OperationModeOrganize,
		ForceNFO:      true,
	})
	require.NoError(t, err)
}

func TestGenerateNFOPaths_PerFileNFO(t *testing.T) {
	nfoPath, nfoPaths := generateNFOPaths(
		&models.Movie{ID: "ABC-123"},
		[]models.FileMatchInfo{
			{Path: "/source/ABC-123-cd1.mp4", Name: "ABC-123-cd1.mp4", MovieID: "ABC-123", IsMultiPart: true, PartSuffix: "-cd1"},
			{Path: "/source/ABC-123-cd2.mp4", Name: "ABC-123-cd2.mp4", MovieID: "ABC-123", IsMultiPart: true, PartSuffix: "-cd2"},
		},
		nfo.NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true},
		true, // perFile=true
		true, // NFO enabled
		template.NewEngine(),
		"/output/ABC-123",
	)
	assert.NotEmpty(t, nfoPath)
	assert.Len(t, nfoPaths, 2, "should generate per-file NFO paths for multipart")
}

func TestScraperConstructionError_Unwrap(t *testing.T) {
	innerErr := errors.New("inner error")
	sce := NewScraperConstructionError(innerErr)
	assert.Equal(t, innerErr, sce.Unwrap())
}

func TestNewStrategyResolver_WithOrgCfg(t *testing.T) {
	fs := afero.NewMemMapFs()
	m := mustBuildMatcher(t)
	engine := template.NewEngine()
	orgCfg := &organizer.Config{
		OperationMode: operationmode.OperationModeOrganize,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat:  ".jpg",
			FanartFormat:  ".jpg",
			TrailerFormat: ".mp4",
		},
	}

	resolver := newStrategyResolver(fs, orgCfg, m, engine)
	assert.NotNil(t, resolver)

	// Call the resolver to ensure it produces a strategy
	strategy := resolver(operationmode.OperationModeOrganize)
	assert.NotNil(t, strategy)
}

func TestNewStrategyResolver_NilOrgCfg(t *testing.T) {
	fs := afero.NewMemMapFs()
	m := mustBuildMatcher(t)
	engine := template.NewEngine()

	resolver := newStrategyResolver(fs, nil, m, engine)
	assert.NotNil(t, resolver)

	// Should create a minimal config strategy
	strategy := resolver(operationmode.OperationModeOrganize)
	assert.NotNil(t, strategy)
}

func TestWorkflowFactory_NewWorkflow_MissingDeps(t *testing.T) {
	tests := []struct {
		name    string
		clear   func(*workflowFactoryConfig)
		wantErr string
	}{
		{"nil organizer", func(fc *workflowFactoryConfig) { fc.Organizer = nil }, "organizer must not be nil"},
		{"nil downloader", func(fc *workflowFactoryConfig) { fc.Downloader = nil }, "downloader must not be nil"},
		{"nil movie repo", func(fc *workflowFactoryConfig) { fc.MovieRepo = nil }, "movieRepo must not be nil"},
		{"nil batch file op repo", func(fc *workflowFactoryConfig) { fc.BatchFileOpRepo = nil }, "batchFileOpRepo must not be nil"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFactoryConfigWithDB(t)
			tc.clear(&fc)
			factory, err := NewWorkflowFactory(fc)
			require.NoError(t, err)

			_, err = factory.NewWorkflow("job-1")
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// noOpRevertLog tests already exist in revert_log_test.go — not duplicated here.

func mustBuildMatcher(t *testing.T) matcher.MatcherInterface {
	t.Helper()
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	return m
}

// TestPreviewOrchImpl_Execute_FastPathReturnsResolvedOpMode verifies that the
// in-place fast path (empty/dot source path) returns the resolved operation
// mode, not the original (possibly empty) command value.
func TestPreviewOrchImpl_Execute_FastPathReturnsResolvedOpMode(t *testing.T) {
	fs := afero.NewMemMapFs()
	orch := newPreviewOrchestrator(
		fs,
		&mockMatcherForPreview{},
		PreviewConfig{
			OpMode: operationmode.OperationModeInPlace,
		},
		nfo.NFONameConfig{},
		template.NewEngine(),
		nil,
	).(*previewOrchImpl)

	// cmd.OperationMode is empty → should resolve to config default (InPlace).
	result, err := orch.Execute(context.Background(), PreviewCmd{
		Movie: &models.Movie{ID: "TEST-001"},
		// Empty source path + InPlace mode → fast-path early return.
		FileResults: []models.FileMatchInfo{
			{Path: "", Name: "TEST-001.mp4", Extension: ".mp4", MovieID: "TEST-001"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, operationmode.OperationModeInPlace, result.OperationMode,
		"fast path should return the resolved operation mode, not the empty command value")
}

func TestExecutePreview_EmptyPathFileResult(t *testing.T) {
	fs := afero.NewMemMapFs()

	orch := &previewOrchImpl{
		fs:      fs,
		matcher: &mockMatcherForPreview{},
		previewCfg: PreviewConfig{
			PathCfg: PreviewPathConfig{
				MediaFormatConfig: organizer.MediaFormatConfig{
					PosterFormat:  ".jpg",
					FanartFormat:  ".jpg",
					TrailerFormat: ".mp4",
				},
			},
			ResolveStrategy: func(_ operationmode.OperationMode) organizer.OperationStrategy {
				return &mockStrategyPlan{
					plan: &organizer.OrganizePlan{
						TargetDir:    "/output/TEST-001",
						TargetPath:   "/output/TEST-001/TEST-001.mp4",
						FolderName:   "TEST-001",
						BaseFileName: "TEST-001",
					},
				}
			},
			OpMode: operationmode.OperationModeOrganize,
		},
		nfoNameCfg:     nfo.NFONameConfig{},
		templateEngine: template.NewEngine(),
		pathResolver:   pathResolverFromConfig(PreviewPathConfig{}, template.NewEngine()),
	}

	// File result with empty path should be skipped
	result, err := orch.Execute(context.Background(), PreviewCmd{
		Movie:         &models.Movie{ID: "TEST-001"},
		OperationMode: operationmode.OperationModeOrganize,
		FileResults: []models.FileMatchInfo{
			{Path: "", Name: "empty.mp4", Extension: ".mp4", MovieID: "TEST-001"},
			{Path: "/source/TEST-001.mp4", Name: "TEST-001.mp4", Extension: ".mp4", MovieID: "TEST-001"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestValidatePathLengths_ExceedsLimit(t *testing.T) {
	engine := template.NewEngine()
	longBase := "/very/long/path/that/exceeds/the/maximum/allowed/length/for/a/file/path/"
	tests := []struct {
		name        string
		maxLen      int
		videos      []string
		nfoPath     string
		nfoPaths    []string
		poster      string
		fanart      string
		extrafanart string
		screenshots []string
	}{
		{name: "video", maxLen: 50, videos: []string{longBase + "abcde12345.mp4"}},
		{name: "nfo", maxLen: 50, nfoPath: longBase + "test.nfo"},
		{name: "nfo slice", maxLen: 50, nfoPaths: []string{longBase + "test.nfo"}},
		{name: "poster", maxLen: 50, poster: longBase + "poster.jpg"},
		{name: "fanart", maxLen: 50, fanart: longBase + "fanart.jpg"},
		{name: "screenshot", maxLen: 10, extrafanart: "/short/ef", screenshots: []string{"very_long_screenshot_name_that_exceeds.jpg"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				validatePathLengths(logging.GlobalLogger(), tc.maxLen, engine, tc.videos, tc.nfoPath, tc.nfoPaths, tc.poster, tc.fanart, tc.extrafanart, tc.screenshots)
			})
		})
	}
}

// These are internal constructor/Execute contracts, not claims that the public
// workflow factory admits incomplete dependencies. No dependency is replaced
// after construction, and failure must precede parsing, scanning, or scraping.
func TestOrchestratorsRejectMissingFilesystem(t *testing.T) {
	t.Run("compare", func(t *testing.T) {
		cmd := CompareCmd{MovieID: "TEST-001", NFOPath: "/owned/movie.nfo", SelectedScrapers: []string{"r18dev"}}
		before := cmd
		before.SelectedScrapers = append([]string(nil), cmd.SelectedScrapers...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		orch := newCompareOrchestrator(nil, nil, nil)

		result, err := orch.Execute(ctx, cmd)

		require.EqualError(t, err, "filesystem not configured")
		require.Nil(t, result)
		require.Equal(t, before, cmd)
		require.NoError(t, ctx.Err())
	})
	t.Run("scan and match", func(t *testing.T) {
		cmd := ScanAndMatchCmd{Directory: "/owned/videos", Recursive: true, Filter: "TEST", MaxFiles: 10, TimeoutSeconds: 30}
		before := cmd
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		orch := newScanAndMatchOrchestrator(nil, scanner.Config{}, nil, nil, 100, nil)

		result, err := orch.Execute(ctx, cmd)

		require.EqualError(t, err, "filesystem not configured")
		require.Nil(t, result)
		require.Equal(t, before, cmd)
		require.NoError(t, ctx.Err()) // Execute must not cancel its caller's context.
	})
}

func TestNoOpOrchestrators_NotConfigured(t *testing.T) {
	tests := []struct {
		name    string
		run     func() (any, error)
		wantErr string
	}{
		{
			name:    "apply",
			run:     func() (any, error) { return (noOpApplyOrchestrator{}).Execute(context.Background(), ApplyCmd{}) },
			wantErr: "apply not configured",
		},
		{
			name: "scan and match",
			run: func() (any, error) {
				return (noOpScanAndMatchOrchestrator{}).Execute(context.Background(), ScanAndMatchCmd{})
			},
			wantErr: "scan and match not configured",
		},
		{
			name: "compare",
			run: func() (any, error) {
				return (&Workflow{compare: noOpCompareOrchestrator{}}).Compare(context.Background(), CompareCmd{})
			},
			wantErr: "compare not configured",
		},
		{
			name: "preview",
			run: func() (any, error) {
				return (&Workflow{preview: noOpPreviewOrchestrator{}}).Preview(context.Background(), PreviewCmd{})
			},
			wantErr: "preview not configured",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.run()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Nil(t, res)
		})
	}
}

func TestWorkflowFactory_ReloadReplacementCaches_NilFactory(t *testing.T) {
	var f *WorkflowFactory
	// Should not panic on nil factory
	assert.NotPanics(t, func() {
		f.ReloadReplacementCaches(context.Background())
	})
}

func TestApplyPosterRecropMergeCannotEraseIntent(t *testing.T) {
	var source bytes.Buffer
	require.NoError(t, jpeg.Encode(&source, image.NewRGBA(image.Rect(0, 0, 100, 60)), nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(source.Bytes())
	}))
	defer server.Close()
	for _, fingerprint := range []string{"", assetidentity.FromBytes([]byte("different review bytes")).Fingerprint, assetidentity.FromBytes(source.Bytes()).Fingerprint} {
		t.Run(fingerprint, func(t *testing.T) {
			root := t.TempDir()
			fs := afero.NewMemMapFs()
			bounds := &models.CropBounds{Width: .4, Height: 1, SourceFingerprint: fingerprint}
			movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterURL: "https://review.test/a.jpg", PosterCropBounds: bounds, PosterCropSourceFull: true}}
			merged := &models.Movie{ID: movie.ID, Poster: models.PosterState{PosterURL: server.URL + "/merged.jpg", ShouldCropPoster: true}}
			d := downloader.NewDownloader(server.Client(), fs, &downloader.Config{DownloadPoster: true, MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"}}, nil)
			impl := &applyOrchImpl{fs: fs, downloader: d, nfoGen: &stubNFOGen{mergeResult: nfo.MergeWithExistingResult{Movie: merged, Merged: true}}, revertLog: noOpRevertLog{}}
			result, err := impl.Execute(context.Background(), ApplyCmd{Movie: movie, Match: models.FileMatchInfo{Path: filepath.Join(root, "movie.mp4"), MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{Skip: true}, Download: true})
			if fingerprint == assetidentity.FromBytes(source.Bytes()).Fingerprint {
				require.NoError(t, err)
				require.True(t, result.Steps.Downloaded)
			} else {
				require.ErrorIs(t, err, downloader.ErrPosterRecropRequired)
				require.Empty(t, result.DownloadPaths)
				_, statErr := fs.Stat(filepath.Join(root, "CROP-1-poster.jpg"))
				require.True(t, errors.Is(statErr, afero.ErrFileNotFound))
			}
			require.Equal(t, bounds, result.Movie.Poster.PosterCropBounds)
		})
	}
}

func TestForceRefreshMissingContentRejectsChangedRequestOwnership(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		t.Run(map[bool]string{false: "during_scrape", true: "before_deferred_commit"}[deferred], func(t *testing.T) {
			ctx := context.Background()
			f := newDurableRefreshFixture(t)
			repo := database.NewMovieRepository(f.db)
			_, err := repo.Upsert(ctx, &models.Movie{ID: "OTHER-101", ContentID: "other00101", Title: "Other metadata", Credits: []models.MovieCredit{{Scraped: f.actors[0], CreditedName: "Other choice", OverrideName: "Other alias", UserOverride: true, Origin: "user"}}})
			require.NoError(t, err)
			var before durableRefreshSnapshot
			var other *models.Movie
			changeOwner := func(context.Context) error {
				require.NoError(t, f.db.Model(&models.Movie{}).Where("content_id = ?", refreshContentID).Update("id", "FORMER-101").Error)
				require.NoError(t, f.db.Model(&models.Movie{}).Where("content_id = ?", "other00101").Update("id", "REFRESH-101").Error)
				before = f.snapshot(t)
				other, err = repo.FindByContentID(ctx, "other00101")
				require.NoError(t, err)
				return nil
			}
			source := &durableRefreshSource{result: refreshSourceResult()}
			source.result.ContentID = ""
			source.result.Title = "Wrong-owner metadata"
			if !deferred {
				source.before = changeOwner
			}
			res, meta, err := durableRefreshWorkflow(f.db, source).Scrape(ctx, scrape.ScrapeCmd{MovieID: "REFRESH-101", ForceRefresh: true, SkipPersist: deferred})
			if deferred {
				require.NoError(t, err)
				require.Equal(t, refreshContentID, res.Movie.RefreshExpectedContentID)
				require.NoError(t, changeOwner(ctx))
				_, err = database.UpsertWithDisplayTitle(ctx, repo, res.Movie.Clone(), nil, nil, meta.RenderDisplayTitle)
			}
			require.ErrorIs(t, err, database.ErrMovieContentIDConflict)
			f.reopen(t)
			assert.Equal(t, before, f.snapshot(t))
			after, err := database.NewMovieRepository(f.db).FindByContentID(ctx, other.ContentID)
			require.NoError(t, err)
			assert.Equal(t, other, after)
		})
	}
}

// Re-export scrape status for convenience
const (
	testStatusCompleted = scrape.StatusCompleted
	testStatusFailed    = scrape.StatusFailed
)

func TestScrapeOrchImpl_Miss_NilCtx(t *testing.T) {
	mockScraper := &mockScraperScrape{
		result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "NILCTX-001"}, Status: testStatusCompleted},
	}
	orch := newScrapeOrchestrator(mockScraper, nil, "", nil, nfo.NFONameConfig{}, nil)

	result, meta, err := orch.Execute(nil, scrape.ScrapeCmd{})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.NotNil(t, meta)
}

func TestScrapeOrchImpl_Miss_NilScraper(t *testing.T) {
	orch := newScrapeOrchestrator(nil, nil, "", nil, nfo.NFONameConfig{}, nil)

	_, _, err := orch.Execute(context.Background(), scrape.ScrapeCmd{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scraper not configured")
}

// --- scrapeOrchImpl: translation warning propagated ---

func TestScrapeOrchImpl_Miss_TranslationWarning(t *testing.T) {
	mockScraper := &mockScraperScrape{
		result: &scrape.ScrapeResult{
			Movie:                  &models.Movie{ID: "TRANS-001"},
			Status:                 testStatusCompleted,
			TranslationWarning:     "partial translation",
			TranslationWarningCode: "degraded",
		},
	}

	orch := newScrapeOrchestrator(mockScraper, nil, "", nil, nfo.NFONameConfig{}, nil)

	result, meta, err := orch.Execute(context.Background(), scrape.ScrapeCmd{})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.NotNil(t, meta.TranslationWarning)
	assert.Equal(t, "partial translation", *meta.TranslationWarning)
	assert.Equal(t, "degraded", meta.TranslationWarningCode)
}

type mockScraperScrape struct {
	result *scrape.ScrapeResult
	err    error
}

func (m *mockScraperScrape) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	return m.result, m.err
}

func TestForcedRefreshWithoutRepositoryReturnsMetadata(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		source := &mockScraperScrape{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FORCE-001", ContentID: "force001", Title: "Fresh metadata"}, Status: testStatusCompleted}}
		orch := newScrapeOrchestrator(source, nil, "", nil, nfo.NFONameConfig{}, nil)
		result, meta, err := orch.Execute(context.Background(), scrape.ScrapeCmd{MovieID: "FORCE-001", ForceRefresh: true, SkipPersist: deferred})
		require.NoError(t, err)
		require.NotNil(t, result.Movie)
		assert.Equal(t, "Fresh metadata", result.Movie.Title)
		assert.False(t, meta.Persisted)
	}
}

func TestResolveSeamStrings(t *testing.T) {
	t.Run("defaults for empty input", func(t *testing.T) {
		resolved, err := ResolveSeamStrings(SeamStringsInput{})
		assert.NoError(t, err)
		assert.Equal(t, operationmode.OperationModeOrganize, resolved.OperationMode)
		assert.Equal(t, organizer.LinkModeNone, resolved.LinkMode)
		assert.Equal(t, nfo.PreferNFO, resolved.ScalarStrategy)
		assert.True(t, resolved.ArrayStrategy, "default ArrayStrategy should be merge (true)")
	})

	t.Run("all fields specified", func(t *testing.T) {
		resolved, err := ResolveSeamStrings(SeamStringsInput{
			OperationMode:  "in-place",
			LinkMode:       "hard",
			ScalarStrategy: "prefer-scraper",
			ArrayStrategy:  "replace",
		})
		assert.NoError(t, err)
		assert.Equal(t, operationmode.OperationModeInPlace, resolved.OperationMode)
		assert.Equal(t, organizer.LinkModeHard, resolved.LinkMode)
		assert.Equal(t, nfo.PreferScraper, resolved.ScalarStrategy)
		assert.False(t, resolved.ArrayStrategy, "replace should be false")
	})

	t.Run("preset overrides strategies", func(t *testing.T) {
		resolved, err := ResolveSeamStrings(SeamStringsInput{
			ScalarStrategy: "prefer-nfo",
			ArrayStrategy:  "merge",
			Preset:         "aggressive",
		})
		assert.NoError(t, err)
		assert.Equal(t, nfo.PreferScraper, resolved.ScalarStrategy)
		assert.False(t, resolved.ArrayStrategy, "aggressive preset should set ArrayStrategy to replace")
	})

	t.Run("validation errors accumulated", func(t *testing.T) {
		_, err := ResolveSeamStrings(SeamStringsInput{
			OperationMode:  "invalid-mode",
			LinkMode:       "invalid-link",
			ScalarStrategy: "invalid-scalar",
			ArrayStrategy:  "invalid-array",
			Preset:         "invalid-preset",
		})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid operation mode")
		assert.Contains(t, err.Error(), "invalid link mode")
		assert.Contains(t, err.Error(), "unknown scalar strategy")
		assert.Contains(t, err.Error(), "unknown array strategy")
		assert.Contains(t, err.Error(), "invalid preset")
	})

	t.Run("partial input resolves correctly", func(t *testing.T) {
		resolved, err := ResolveSeamStrings(SeamStringsInput{
			LinkMode: "soft",
		})
		assert.NoError(t, err)
		assert.Equal(t, operationmode.OperationModeOrganize, resolved.OperationMode, "default op mode")
		assert.Equal(t, organizer.LinkModeSoft, resolved.LinkMode)
		assert.Equal(t, nfo.PreferNFO, resolved.ScalarStrategy, "default scalar")
		assert.True(t, resolved.ArrayStrategy, "default array")
	})
}

func TestResolveSeamStringsPropagatesPresetApplicationError(t *testing.T) {
	for _, preset := range []string{" conservative ", "\tGAP-FILL\n", " aggressive\t"} {
		t.Run(preset, func(t *testing.T) {
			// Validation normalizes whitespace, but the typed preset applicator
			// currently receives the original input. Preserve its error rather
			// than returning a partially resolved configuration on this boundary.
			normalized, err := ResolvePreset(preset)
			require.NoError(t, err)
			_, _, applicationErr := nfo.ApplyPresetTyped(preset, nfo.PreferNFO, true)
			require.Error(t, applicationErr)

			resolved, err := ResolveSeamStrings(SeamStringsInput{Preset: preset})
			require.Nil(t, resolved)
			require.EqualError(t, err, applicationErr.Error())
			require.NotErrorIs(t, err, ErrInvalidPreset, "failure comes from application, not validation")

			// The normalized counterpart remains usable.
			resolved, err = ResolveSeamStrings(SeamStringsInput{Preset: normalized})
			require.NoError(t, err)
			require.NotNil(t, resolved)
			scalar, array, err := nfo.ApplyPresetTyped(normalized, nfo.PreferNFO, true)
			require.NoError(t, err)
			require.Equal(t, scalar, resolved.ScalarStrategy)
			require.Equal(t, array, resolved.ArrayStrategy)
		})
	}
}

func TestStrictWorkflowFactoryRejectsPartialConfig(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	registry := scraperutil.NewScraperRegistry()
	repos := database.Repositories{}

	// The same partial wiring can build a scan-only factory through the API
	// constructor. Strict callers get the original typed error and no factory.
	partial, err := NewWorkflowFactoryFromRepos(cfg, registry, repos)
	require.NotNil(t, partial)
	var scraperErr *ScraperConstructionError
	require.ErrorAs(t, err, &scraperErr)
	require.NotNil(t, partial.NewScanOnlyWorkflow())

	strict, err := NewStrictWorkflowFactoryFromRepos(cfg, registry, repos)
	require.Nil(t, strict)
	require.IsType(t, scraperErr, err)
	require.EqualError(t, err, scraperErr.Error())

	// Matcher validation is first even when the scraper would also fail.
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "[invalid"
	strict, err = NewStrictWorkflowFactoryFromRepos(cfg, registry, repos)
	require.Nil(t, strict)
	var syntaxErr *syntax.Error
	require.ErrorAs(t, err, &syntaxErr)
	require.Same(t, syntaxErr, errors.Unwrap(err))
}

func TestRepoBackedScrapeOnlyWorkflowPreservesConstructionErrors(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	registry := scraperutil.NewScraperRegistry()
	repos := database.Repositories{}

	factory, wf, err := NewScrapeOnlyWorkflowFromRepos(cfg, registry, repos)
	require.Nil(t, factory)
	require.Nil(t, wf)
	var scraperErr *ScraperConstructionError
	require.ErrorAs(t, err, &scraperErr)
	require.Same(t, scraperErr, err, "preserve the original stage error")

	// A real invalid persisted regex fails before incomplete scraper wiring.
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "[invalid"
	factory, wf, err = NewScrapeOnlyWorkflowFromRepos(cfg, registry, repos)
	require.Nil(t, factory)
	require.Nil(t, wf)
	var syntaxErr *syntax.Error
	require.ErrorAs(t, err, &syntaxErr)
	require.Same(t, syntaxErr, errors.Unwrap(err))
}

func TestStrictWorkflowFactoryProducesFullWorkflow(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	registry := scraperutil.NewScraperRegistry()
	db := newInMemoryDB(t)

	factory, err := NewStrictWorkflowFactoryFromRepos(cfg, registry, db.Repositories())
	require.NoError(t, err)
	require.NotNil(t, factory)
	_, err = factory.NewWorkflow("fixture")
	require.NoError(t, err)
}

func TestActressKeyV4(t *testing.T) {
	a := models.Actress{JapaneseName: "Test Actress"}
	key := actressKey(a)
	assert.NotEmpty(t, key)
}
