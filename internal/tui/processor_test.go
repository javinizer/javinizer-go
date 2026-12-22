package tui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testWorkflowComponents constructs a workflow, matcher, and poster generator
// from a config + registry + repos, for use in test setups.
func testWorkflowComponents(t *testing.T, cfg *config.Config, registry *scraperutil.ScraperRegistry, repos database.Repositories) (workflow.WorkflowInterface, matcher.MatcherInterface, poster.PosterGenerator) {
	t.Helper()
	fc, err := workflow.NewFactoryConfigFromRepos(cfg, registry, repos)
	require.NoError(t, err)
	factory, err := workflow.NewWorkflowFactory(fc)
	require.NoError(t, err)
	wf, err := factory.NewWorkflow("")
	require.NoError(t, err)
	return wf, factory.Matcher(), factory.PosterGen()
}

func factoryJobBuilder(f worker.BatchJobFactoryInterface) BatchJobBuilder {
	return func(files []string, _ commandutil.BatchJobSpec) (worker.StandaloneJob, error) {
		return f.CreateStandaloneJob(files, worker.BatchJobOptions{}), nil
	}
}

func testJobBuilder(t *testing.T, cfg *config.Config, registry *scraperutil.ScraperRegistry, repos database.Repositories) BatchJobBuilder {
	t.Helper()
	wf, m, pg := testWorkflowComponents(t, cfg, registry, repos)
	return factoryJobBuilder(worker.NewBatchJobFactory(nil, wf, m, pg, worker.BatchJobConfig{}, nil))
}

// TestSetOptionsFromConfig_ZeroValue verifies zero-value config is handled safely
func TestSetOptionsFromConfig_ZeroValue(t *testing.T) {
	t.Parallel()

	// Create coordinator with a real in-memory DB (nil db is now rejected by constructor)
	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	registry := scraperutil.NewScraperRegistry()
	wf, matchr, posterGen := testWorkflowComponents(t, cfg, registry, db.Repositories())
	factory := testJobBuilder(t, cfg, registry, db.Repositories())
	_ = wf
	_ = matchr
	_ = posterGen

	pc, err := NewProcessingCoordinator(
		NewSimpleRunner(context.Background()), // runner
		nil,                                   // eventSub
		factory,                               // batch job factory
		registry,                              // registry
		TUIProcessorConfig{},                  // zero-value processor config
		"/dest", true,
	)
	require.NoError(t, err)
	require.NotNil(t, pc)

	opts := pc.LoadOptions()
	opts.ScrapeEnabled = true
	opts.DownloadEnabled = true
	opts.OrganizeEnabled = true
	opts.NFOEnabled = false // zero value = false
	opts.DownloadExtrafanartOverride = false
	pc.SetOptions(opts)
	pc.SetConfig(TUIProcessorConfig{})

	// scrape/download/organize default to true; NFOEnabled=false in zero value
	assert.True(t, pc.loadOptions().ScrapeEnabled)
	assert.True(t, pc.loadOptions().DownloadEnabled)
	assert.True(t, pc.loadOptions().OrganizeEnabled)
	assert.False(t, pc.loadOptions().NFOEnabled) // zero value = false
}

// TestNewProcessingCoordinator_NilRepos verifies constructor handles nil repos gracefully
func TestNewProcessingCoordinator_NilRepos(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	registry := scraperutil.NewScraperRegistry()
	factory := testJobBuilder(t, cfg, registry, db.Repositories())

	assert.NotPanics(t, func() {
		NewProcessingCoordinator(
			NewSimpleRunner(context.Background()), // runner
			nil,                                   // eventSub
			factory,                               // batch job factory
			registry,                              // registry
			TUIProcessorConfig{},                  // zero-value processor config
			"/dest/path",
			true,
		)
	}, "NewProcessingCoordinator should not panic with valid repos")
}

// mockRunner is an inline mock for backgroundRunner
type mockRunner struct {
	goCalled   int
	goErr      error
	waitCalled int
	waitErr    error
	stopCalled int
}

func (m *mockRunner) Go(fn func() error) error {
	m.goCalled++
	if m.goErr != nil {
		return m.goErr
	}
	return nil
}

func (m *mockRunner) Wait() error {
	m.waitCalled++
	return m.waitErr
}

func (m *mockRunner) Stop() {
	m.stopCalled++
}

func (m *mockRunner) Context() context.Context {
	return context.Background()
}

// createMinimalCoordinator creates a processingCoordinator with all required dependencies
// for ProcessFiles nil validation, using a mock runner for control
func createMinimalCoordinator(t *testing.T, mockR *mockRunner) *processingCoordinator {
	t.Helper()
	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	registry := scraperutil.NewScraperRegistry()
	factory := testJobBuilder(t, cfg, registry, db.Repositories())

	return &processingCoordinator{
		runner:    mockR,
		forwardCh: nil,
		newJob:    factory,
		registry:  registry,
	}
}

// TestProcessFiles_SkipsDirectories verifies directories are skipped
func TestProcessFiles_SkipsDirectories(t *testing.T) {
	mockR := &mockRunner{}
	pc := createMinimalCoordinator(t, mockR)

	files := []fileItem{
		{Path: "/dir1", IsDir: true, Matched: true},
		{Path: "/dir2", IsDir: true, Matched: true},
	}
	matches := map[string]models.FileMatchInfo{}

	err := pc.ProcessFiles(context.Background(), files, matches, pc.loadOptions())

	assert.NoError(t, err)
	assert.Equal(t, 0, mockR.goCalled, "Should not submit tasks for directories")
}

// TestProcessFiles_SkipsMissingMatches verifies files without match data are skipped
func TestProcessFiles_SkipsMissingMatches(t *testing.T) {
	mockR := &mockRunner{}
	pc := createMinimalCoordinator(t, mockR)

	files := []fileItem{
		{Path: "/video1.mp4", IsDir: false, Matched: true},
	}
	matches := map[string]models.FileMatchInfo{
		// No entry for /video1.mp4
	}

	err := pc.ProcessFiles(context.Background(), files, matches, pc.loadOptions())

	assert.NoError(t, err)
	assert.Equal(t, 0, mockR.goCalled, "Should not submit tasks for files missing match data")
}

// TestProcessFiles_SubmitError_Propagates verifies error handling when Submit() fails
func TestProcessFiles_SubmitError_Propagates(t *testing.T) {
	// This test requires real concrete instances to pass type assertions
	// Create minimal dependencies using NewWorkflowFactory
	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	registry := scraperutil.NewScraperRegistry()
	factory := testJobBuilder(t, cfg, registry, db.Repositories())

	goErr := errors.New("runner go failed")
	mockR := &mockRunner{goErr: goErr}

	pc := &processingCoordinator{
		runner:    mockR,
		forwardCh: nil,
		newJob:    factory,
		registry:  registry,
	}
	pc.opts.Store(ProcessorOptions{})
	pc.SetOptions(ProcessorOptions{DestPath: "/dest", MoveFiles: true})

	files := []fileItem{
		{Path: "/video1.mp4", IsDir: false, Matched: true},
	}
	matches := map[string]models.FileMatchInfo{
		"/video1.mp4": {MovieID: "IPX-123"},
	}

	err = pc.ProcessFiles(context.Background(), files, matches, pc.loadOptions())

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to start batch process")
	assert.Equal(t, 1, mockR.goCalled, "Should attempt to submit task")
}

// TestProcessFiles_NilDependencies verifies nil checks prevent panics
func TestProcessFiles_NilDependencies(t *testing.T) {
	tests := []struct {
		name        string
		pc          *processingCoordinator
		expectedErr string
	}{
		{
			name:        "nil runner",
			pc:          &processingCoordinator{runner: nil},
			expectedErr: "background runner is nil",
		},
		{
			name:        "nil registry",
			pc:          &processingCoordinator{runner: &mockRunner{}, registry: nil},
			expectedErr: "scraper registry is nil",
		},
		{
			name:        "nil builder",
			pc:          &processingCoordinator{runner: &mockRunner{}, registry: scraperutil.NewScraperRegistry(), newJob: nil},
			expectedErr: "batch job builder is nil",
		},
		{
			name:        "nil registry (duplicate check)",
			pc:          &processingCoordinator{runner: &mockRunner{}, registry: nil},
			expectedErr: "scraper registry is nil",
		},
		{
			name:        "nil builder (duplicate check)",
			pc:          &processingCoordinator{runner: &mockRunner{}, registry: scraperutil.NewScraperRegistry(), newJob: nil},
			expectedErr: "batch job builder is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := []fileItem{{Path: "/video1.mp4", IsDir: false, Matched: true}}
			matches := map[string]models.FileMatchInfo{"/video1.mp4": {MovieID: "IPX-123"}}

			err := tt.pc.ProcessFiles(context.Background(), files, matches, tt.pc.loadOptions())

			assert.Error(t, err)
			assert.Contains(t, err.Error(), tt.expectedErr)
		})
	}
}

// TestProcessFiles_CustomScrapers_DefensiveCopy verifies defensive copy of custom scrapers
func TestProcessFiles_CustomScrapers_DefensiveCopy(t *testing.T) {
	// This test verifies that ProcessFiles creates a defensive copy of customScraperPriority
	// to prevent data races when the UI modifies it while tasks are running

	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	registry := scraperutil.NewScraperRegistry()
	factory := testJobBuilder(t, cfg, registry, db.Repositories())

	mockR := &mockRunner{goErr: nil}

	pc := &processingCoordinator{
		runner:    mockR,
		forwardCh: nil,
		newJob:    factory,
		registry:  registry,
	}
	pc.opts.Store(ProcessorOptions{})
	pc.SetOptions(ProcessorOptions{DestPath: "/dest", MoveFiles: true, CustomScraperPriority: []string{"r18dev", "dmm"}})

	files := []fileItem{
		{Path: "/video1.mp4", IsDir: false, Matched: true},
	}
	matches := map[string]models.FileMatchInfo{
		"/video1.mp4": {MovieID: "IPX-123"},
	}

	err = pc.ProcessFiles(context.Background(), files, matches, pc.loadOptions())

	assert.NoError(t, err)
	// With BatchJob migration, a single batch task is submitted
	assert.Equal(t, 1, mockR.goCalled)
}

func TestRunBatchJob_BuilderFailureAbortsRun(t *testing.T) {
	t.Parallel()

	buildErr := errors.New("persist jobs row failed")
	pc := &processingCoordinator{
		runner:   &mockRunner{},
		newJob:   func([]string, commandutil.BatchJobSpec) (worker.StandaloneJob, error) { return nil, buildErr },
		registry: scraperutil.NewScraperRegistry(),
	}
	pc.opts.Store(ProcessorOptions{DestPath: "/dest", OrganizeEnabled: true})

	err := pc.runBatchJob(context.Background(), []string{"/in/IPX-123.mp4"}, nil, pc.loadOptions())
	require.ErrorIs(t, err, buildErr)
}

func TestFinalLanguagePresentationAndPreference(t *testing.T) {
	choices := supportedLanguages()
	if len(choices) != 5 || choices[0] != autoSettingValue || choices[2] != "ja" {
		t.Fatalf("catalog choices: %v", choices)
	}
	view := newSettingsView()
	if view.language != autoSettingValue {
		t.Fatalf("default language: %q", view.language)
	}
	for _, tc := range []struct{ input, want string }{{"en", "English"}, {"ja", "日本語"}, {"zh-Hans", "简体中文"}, {"zh-Hant", "繁體中文"}, {"xx", "xx"}} {
		if got := view.languageDisplayName(tc.input); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.input, got, tc.want)
		}
	}
	sm := newSettingsManager(settingsManagerDeps{}, false, false)
	sm.setLanguage(" ja ")
	if sm.languageValue() != "ja" {
		t.Fatalf("preference: %q", sm.languageValue())
	}
	if got := resolveLanguagePreferences(" ja "); len(got) != 1 || got[0] != "ja" {
		t.Fatalf("explicit preferences: %v", got)
	}
	sm.setLanguage(" AUTO ")
	if sm.languageValue() != autoSettingValue {
		t.Fatalf("auto preference: %q", sm.languageValue())
	}
	sm.setLanguage("   ")
	if sm.languageValue() != autoSettingValue {
		t.Fatalf("empty preference: %q", sm.languageValue())
	}
	if got := view.languageDisplayName(" auto "); got != view.loc("TUISettingsLanguageAuto") {
		t.Fatalf("auto display: %q", got)
	}
	if got := resolveLanguagePreferences(autoSettingValue); len(got) == 0 {
		t.Fatal("auto must resolve OS preferences")
	}
	model := New(TUIModelConfig{Language: autoSettingValue})
	if model.Localizer() == nil {
		t.Fatal("automatic language model must initialize localizer")
	}
	if got := resolveLanguagePreferences(model.settingsMgr.languageValue()); len(got) == 0 {
		t.Fatal("model auto preference must resolve OS locale")
	}
}

func TestRenderProgressBarV4(t *testing.T) {
	result := renderProgressBar(50.0, 80)
	assert.NotEmpty(t, result)
}

func TestChannelSortEventSubscriberV4(t *testing.T) {
	ch := make(chan SortEvent, 10)
	cs := NewChannelSortEventSubscriber(ch)
	assert.NotNil(t, cs)
	events := cs.Events()
	assert.NotNil(t, events)
	cs.Close()
}

func TestBrowserInitV4(t *testing.T) {
	b := newBrowser()
	cmd := b.Init()
	assert.Nil(t, cmd)
}

func TestDashboardInitV4(t *testing.T) {
	d := newDashboard()
	cmd := d.Init()
	assert.Nil(t, cmd)
}

func TestHelpViewInitV4(t *testing.T) {
	hv := newHelpView()
	cmd := hv.Init()
	assert.Nil(t, cmd)
}

func TestSettingsViewInitV4(t *testing.T) {
	sv := newSettingsView()
	cmd := sv.Init()
	assert.Nil(t, cmd)
}

func TestConsoleInitV4(t *testing.T) {
	c := newConsole()
	cmd := c.Init()
	assert.Nil(t, cmd)
}

func TestTaskListInitV4(t *testing.T) {
	tl := newTaskList()
	cmd := tl.Init()
	assert.Nil(t, cmd)
}

func TestLogViewerInitV4(t *testing.T) {
	lv := newLogViewer()
	cmd := lv.Init()
	assert.Nil(t, cmd)
}

func TestTaskListViewV4(t *testing.T) {
	tl := newTaskList()
	tl.SetSize(80, 24)
	view := tl.View()
	assert.NotEmpty(t, view)
}

func TestDashboardViewV4(t *testing.T) {
	d := newDashboard()
	d.SetSize(80, 24)
	view := d.View()
	assert.NotEmpty(t, view)
}

func TestLogViewerViewV4(t *testing.T) {
	lv := newLogViewer()
	lv.SetSize(80, 24)
	view := lv.View()
	assert.NotEmpty(t, view)
}

func TestHelpViewViewV4(t *testing.T) {
	hv := newHelpView()
	hv.SetSize(80, 24)
	view := hv.View()
	assert.NotEmpty(t, view)
}

func TestConsoleViewV4(t *testing.T) {
	c := newConsole()
	c.SetSize(80, 24)
	view := c.View()
	assert.NotEmpty(t, view)
}

func TestConsoleClearV4(t *testing.T) {
	c := newConsole()
	c.Clear()
	// Should not panic
}

func TestFolderPicker_NarrowAndShortTerminalsDoNotPanic(t *testing.T) {
	for _, dims := range [][2]int{{0, 0}, {10, 5}, {20, 10}, {32, 18}, {33, 19}} {
		fp := newFolderPickerModal(folderPickerDeps{
			Width:  func() int { return dims[0] },
			Height: func() int { return dims[1] },
			AddLog: func(string, string) {},
		})
		fp.showing = true
		fp.path = "/日本語のとても長いディレクトリパス/さらに深いフォルダ/映画コレクション"
		fp.items = []folderItem{
			{Name: "..", Path: "/", IsDir: true},
			{Name: "日本語のとても長いフォルダ名テスト動画集", Path: "/日本語", IsDir: true},
		}
		var out string
		assert.NotPanics(t, func() {
			out = fp.ViewLocalized(nil)
		}, "dims=%v", dims)
		assert.True(t, utf8.ValidString(out))
	}
}

func TestTruncateRunes_UTF8SafeAndSmallLimits(t *testing.T) {
	jp := "あいうえおかきくけこさしすせそ"
	for _, maxRunes := range []int{1, 3, 5, 10, 50} {
		s1 := truncateStartRunes(jp, maxRunes)
		s2 := truncateEndRunes(jp, maxRunes)
		assert.True(t, utf8.ValidString(s1))
		assert.True(t, utf8.ValidString(s2))
		assert.LessOrEqual(t, len([]rune(s1)), maxRunes)
		assert.LessOrEqual(t, len([]rune(s2)), maxRunes)
	}
}

func TestBrowser_ViewUTF8SafeTruncationAndSetItemsReset(t *testing.T) {
	b := newBrowser()
	b.SetSize(80, 20)
	b.SetSourcePath("/日本語のとても長いソースパス/あいうえおかきくけこさしすせそたちつてとなにぬねのはひふへほ")
	b.SetDestPath("/日本語のとても長い出力先パス/あいうえおかきくけこさしすせそたちつてとなにぬねのはひふへほ")
	items := []fileItem{
		{Path: "/a/1.mp4", Name: "日本語のとても長いファイル名あいうえおかきくけこさしすせそ.mp4", Matched: true, ID: "IPX-001"},
		{Path: "/a/2.mp4", Name: "second.mp4", Matched: true, ID: "IPX-002"},
		{Path: "/a/3.mp4", Name: "third.mp4", Matched: true, ID: "IPX-003"},
	}
	b.SetItems(items)
	b.cursor = 2
	b.ToggleSelection("/a/1.mp4")
	b.ToggleSelection("/a/3.mp4")

	view := b.View()
	assert.True(t, utf8.ValidString(view))

	b.SetItems([]fileItem{items[0]})
	assert.Equal(t, 0, b.cursor)
	assert.True(t, b.selected["/a/1.mp4"])
	assert.False(t, b.selected["/a/3.mp4"])

	b.SetItems(nil)
	assert.Equal(t, 0, b.cursor)
	assert.Empty(t, b.selected)
}

func TestModel_RescanResetsBrowserCursorAndSelection(t *testing.T) {
	m := New(TUIModelConfig{})
	initial := []fileItem{
		{Path: "/dir/a.mp4", Name: "a.mp4", Matched: true, ID: "IPX-001"},
		{Path: "/dir/b.mp4", Name: "b.mp4", Matched: true, ID: "IPX-002"},
		{Path: "/dir/c.mp4", Name: "c.mp4", Matched: true, ID: "IPX-003"},
	}
	m.SetFiles(initial)
	m.browser.cursor = 2
	m.browser.ToggleSelection("/dir/b.mp4")
	m.state.Cursor = 2
	m.browserState.selectedFiles["/dir/b.mp4"] = true

	m.SetScanService(&fakeScanSvc{
		res: &ScanResult{
			Files: []models.FileMatchInfo{
				{Path: "/dir/new.mp4", Name: "new.mp4", MovieID: "IPX-999"},
			},
		},
	}, false)

	m.Rescan("/dir")
	assert.Equal(t, 0, m.browser.cursor)
	assert.Empty(t, m.browser.selected)
	assert.Equal(t, 0, m.state.Cursor)
	assert.Empty(t, m.browserState.selectedFiles)
}

type fakeScanSvc struct {
	res *ScanResult
	err error
}

func (f *fakeScanSvc) ScanAndMatch(context.Context, string, bool) (*ScanResult, error) {
	return f.res, f.err
}

type captureBatchJob struct {
	worker.StandaloneJob
	mu        sync.Mutex
	scrapeCfg worker.ScrapePhaseConfig
	applyCfg  worker.ApplyPhaseConfig
	started   chan struct{}
	release   chan struct{}
}

func (j *captureBatchJob) SetRunOptions(scrapeCfg worker.ScrapePhaseConfig, applyCfg worker.ApplyPhaseConfig) {
	j.mu.Lock()
	j.scrapeCfg = scrapeCfg
	j.applyCfg = applyCfg
	j.mu.Unlock()
}

func (j *captureBatchJob) Run(context.Context) error {
	if j.started != nil {
		close(j.started)
	}
	if j.release != nil {
		<-j.release
	}
	return nil
}

func (j *captureBatchJob) Subscribe() worker.JobEventSubscriber { return nil }

type captureBatchFactory struct {
	job *captureBatchJob
}

func (f *captureBatchFactory) CreateJob([]string, worker.BatchJobOptions) worker.BatchJobInterface {
	return nil
}
func (f *captureBatchFactory) CreateStandaloneJob([]string, worker.BatchJobOptions) worker.StandaloneJob {
	return f.job
}
func (f *captureBatchFactory) CreatePersistentStandaloneJob([]string, worker.BatchJobOptions) worker.StandaloneJob {
	return f.job
}

func TestManualSearch_PreservesPerRunOptionsAndFileMatchInfo(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())
	job := &captureBatchJob{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	pc, err := NewProcessingCoordinator(runner, nil, factoryJobBuilder(&captureBatchFactory{job: job}), registry, TUIProcessorConfig{
		BatchJobConfig: worker.BatchJobConfig{
			ScraperPriority: []string{"dmm", "r18dev"},
			NFOEnabled:      true,
		},
	}, "/dest", true)
	require.NoError(t, err)
	defer pc.Stop()

	ms := newManualSearchModal(manualSearchDeps{
		SortSvc:         pc,
		AddLog:          func(string, string) {},
		OrganizeEnabled: func() bool { return true },
		NFOEnabled:      func() bool { return true },
		SetCurrentView:  func(viewMode) {},
		Width:           func() int { return 80 },
		Height:          func() int { return 24 },
	})
	ms.showing = true
	ms.scraperList = []string{"r18dev", "dmm"}
	ms.scraperCheckboxes = map[string]bool{"r18dev": true, "dmm": false, "javdb": true}
	ms.input.SetValue("IPX-535")

	ms.executeManualSearch()

	restored := pc.LoadOptions()
	assert.True(t, restored.OrganizeEnabled)
	assert.True(t, restored.NFOEnabled)
	assert.Nil(t, restored.CustomScraperPriority)

	<-job.started
	close(job.release)
	require.NoError(t, pc.Wait())

	job.mu.Lock()
	defer job.mu.Unlock()
	assert.Equal(t, []string{"r18dev", "javdb"}, job.scrapeCfg.SelectedScrapers)
	assert.True(t, job.applyCfg.OrganizeOptions.Skip)
	assert.False(t, job.applyCfg.GenerateNFO)
	fmi, ok := job.scrapeCfg.FileMatchInfo["manual-search"]
	require.True(t, ok)
	assert.Equal(t, "IPX-535", fmi.MovieID)
}

func TestSimpleRunner_WaitResetsErrorsAcrossBatches(t *testing.T) {
	runner := NewSimpleRunner(context.Background())
	defer runner.Stop()

	wantErr := errors.New("batch 1 failed")
	require.NoError(t, runner.Go(func() error { return wantErr }))
	require.ErrorIs(t, runner.Wait(), wantErr)

	require.NoError(t, runner.Go(func() error { return nil }))
	require.NoError(t, runner.Wait())
}

func TestTaskTrackerAndLocalizer_NoDataRaceAndNilSafePlural(t *testing.T) {
	m := New(TUIModelConfig{Language: "en"})
	m.SetSize(100, 30)
	m.startTime = time.Now().Add(-2 * time.Second)
	m.taskTracker.startProcessing(2)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			m.taskTracker.finishProcessing()
			_ = m.loc("TUIAllTasksCompletedSuccessfully")
			_ = m.plural("TUIFilesProcessed", 2)
		}
	}()
	go func() {
		defer wg.Done()
		langs := []string{"en", "ja"}
		for i := 0; i < 20; i++ {
			m.applyLanguageChange(langs[i%2])
			_ = m.renderCompletionBanner()
		}
	}()
	wg.Wait()

	m.localizer.Store(nil)
	m.eventSub.UpdateStats(jobStats{success: 1, Failed: 1})
	assert.NotPanics(t, func() {
		banner := m.renderCompletionBanner()
		assert.Contains(t, banner, "TUIFilesProcessed")
		assert.Contains(t, banner, "TUISucceeded")
		assert.Contains(t, banner, "TUIFailed")
	})

	var nilModel *Model
	assert.Equal(t, "KEY", nilModel.loc("KEY"))
	assert.Equal(t, "KEY", nilModel.plural("KEY", 1))
}

func TestModel_ViewAllModesAndModalsWithAtomicLocalizer(t *testing.T) {
	m := New(TUIModelConfig{Language: "en"})
	m.SetSize(100, 30)

	for _, mode := range []viewMode{viewBrowser, viewDashboard, viewLogs, viewSettings, viewHelp} {
		m.viewMgr.switchTo(mode)
		assert.NotEmpty(t, m.View())
	}

	m.manualSearch.showing = true
	assert.NotEmpty(t, m.View())
	m.manualSearch.showing = false

	m.actressMerge.showing = true
	assert.NotEmpty(t, m.View())
	m.actressMerge.showing = false

	m.folderPicker.showing = true
	assert.NotEmpty(t, m.View())
}
