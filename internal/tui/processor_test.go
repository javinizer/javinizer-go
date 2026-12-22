package tui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func factoryJobBuilder(f worker.BatchJobFactoryInterface) BatchJobBuilder {
	return func(files []string, _ commandutil.BatchJobSpec) (worker.StandaloneJob, error) {
		return f.CreateStandaloneJob(files, worker.BatchJobOptions{}), nil
	}
}

func testJobBuilder(t *testing.T, cfg *config.Config, registry *scraperutil.ScraperRegistry, repos database.Repositories) BatchJobBuilder {
	t.Helper()
	fc, err := workflow.NewFactoryConfigFromRepos(cfg, registry, repos)
	require.NoError(t, err)
	factory, err := workflow.NewWorkflowFactory(fc)
	require.NoError(t, err)
	wf, err := factory.NewWorkflow("")
	require.NoError(t, err)
	return factoryJobBuilder(worker.NewBatchJobFactory(nil, wf, factory.Matcher(), factory.PosterGen(), worker.BatchJobConfig{}, nil))
}

type mockRunner struct {
	goCalled   int
	goErr      error
	waitCalled int
	waitErr    error
	stopCalled int
}

func (m *mockRunner) Go(func() error) error    { m.goCalled++; return m.goErr }
func (m *mockRunner) Wait() error              { m.waitCalled++; return m.waitErr }
func (m *mockRunner) Stop()                    { m.stopCalled++ }
func (m *mockRunner) Context() context.Context { return context.Background() }

func createMinimalCoordinator(t *testing.T, r backgroundRunner) *processingCoordinator {
	t.Helper()
	cfg := &config.Config{}
	cfg.Database.DSN = ":memory:"
	db, err := database.New(database.ConfigFromAppConfig(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	registry := scraperutil.NewScraperRegistry()
	pc, err := NewProcessingCoordinator(r, nil, testJobBuilder(t, cfg, registry, db.Repositories()), registry, TUIProcessorConfig{}, "/dest", true)
	require.NoError(t, err)
	return pc
}

func TestProcessingCoordinator_OptionsAndProcessFiles(t *testing.T) {
	t.Parallel()

	pc := createMinimalCoordinator(t, NewSimpleRunner(context.Background()))
	opts := pc.LoadOptions()
	opts.ScrapeEnabled, opts.DownloadEnabled, opts.OrganizeEnabled, opts.NFOEnabled, opts.DownloadExtrafanartOverride = true, true, true, false, false
	pc.SetOptions(opts)
	pc.SetConfig(TUIProcessorConfig{})
	assert.True(t, pc.loadOptions().ScrapeEnabled)
	assert.True(t, pc.loadOptions().DownloadEnabled)
	assert.True(t, pc.loadOptions().OrganizeEnabled)
	assert.False(t, pc.loadOptions().NFOEnabled)

	for _, tc := range []struct {
		name      string
		goErr     error
		files     []fileItem
		matches   map[string]models.FileMatchInfo
		scrapers  []string
		wantCalls int
		wantErr   string
	}{
		{"skips dirs", nil, []fileItem{{Path: "/d1", IsDir: true, Matched: true}}, map[string]models.FileMatchInfo{}, nil, 0, ""},
		{"skips missing matches", nil, []fileItem{{Path: "/v1.mp4", Matched: true}}, map[string]models.FileMatchInfo{}, nil, 0, ""},
		{"submit error", errors.New("runner go failed"), []fileItem{{Path: "/v1.mp4", Matched: true}}, map[string]models.FileMatchInfo{"/v1.mp4": {MovieID: "IPX-123"}}, nil, 1, "failed to start batch process"},
		{"custom scrapers", nil, []fileItem{{Path: "/v1.mp4", Matched: true}}, map[string]models.FileMatchInfo{"/v1.mp4": {MovieID: "IPX-123"}}, []string{"r18dev", "dmm"}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockR := &mockRunner{goErr: tc.goErr}
			c := createMinimalCoordinator(t, mockR)
			c.SetOptions(ProcessorOptions{DestPath: "/dest", MoveFiles: true, CustomScraperPriority: tc.scrapers})
			err := c.ProcessFiles(context.Background(), tc.files, tc.matches, c.loadOptions())
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tc.wantCalls, mockR.goCalled)
		})
	}
}

func TestProcessFiles_NilDependenciesAndBuilderError(t *testing.T) {
	files := []fileItem{{Path: "/video1.mp4", Matched: true}}
	matches := map[string]models.FileMatchInfo{"/video1.mp4": {MovieID: "IPX-123"}}
	for _, tc := range []struct {
		name    string
		pc      *processingCoordinator
		wantErr string
	}{
		{"nil runner", &processingCoordinator{}, "background runner is nil"},
		{"nil registry", &processingCoordinator{runner: &mockRunner{}}, "scraper registry is nil"},
		{"nil builder", &processingCoordinator{runner: &mockRunner{}, registry: scraperutil.NewScraperRegistry()}, "batch job builder is nil"},
	} {
		assert.ErrorContains(t, tc.pc.ProcessFiles(context.Background(), files, matches, tc.pc.loadOptions()), tc.wantErr, tc.name)
	}

	buildErr := errors.New("persist jobs row failed")
	pc := &processingCoordinator{
		runner:   &mockRunner{},
		newJob:   func([]string, commandutil.BatchJobSpec) (worker.StandaloneJob, error) { return nil, buildErr },
		registry: scraperutil.NewScraperRegistry(),
	}
	pc.opts.Store(ProcessorOptions{DestPath: "/dest", OrganizeEnabled: true})
	require.ErrorIs(t, pc.runBatchJob(context.Background(), []string{"/in/IPX-123.mp4"}, nil, pc.loadOptions()), buildErr)
}

func TestFinalLanguagePresentationAndPreference(t *testing.T) {
	choices := supportedLanguages()
	require.True(t, len(choices) == 5 && choices[0] == autoSettingValue && choices[2] == "ja")
	view := newSettingsView()
	require.Equal(t, autoSettingValue, view.language)
	for _, tc := range []struct{ in, want string }{
		{"en", "English"}, {"ja", "日本語"}, {"zh-Hans", "简体中文"}, {"zh-Hant", "繁體中文"}, {"xx", "xx"},
	} {
		assert.Equal(t, tc.want, view.languageDisplayName(tc.in))
	}
	sm := newSettingsManager(settingsManagerDeps{}, false, false)
	sm.setLanguage(" ja ")
	assert.Equal(t, "ja", sm.languageValue())
	assert.Equal(t, []string{"ja"}, resolveLanguagePreferences(" ja "))
	sm.setLanguage(" AUTO ")
	assert.Equal(t, autoSettingValue, sm.languageValue())
	sm.setLanguage("   ")
	assert.Equal(t, autoSettingValue, sm.languageValue())
	assert.Equal(t, view.loc("TUISettingsLanguageAuto"), view.languageDisplayName(" auto "))
	assert.NotEmpty(t, resolveLanguagePreferences(autoSettingValue))
	model := New(TUIModelConfig{Language: autoSettingValue})
	require.NotNil(t, model.Localizer())
	assert.NotEmpty(t, resolveLanguagePreferences(model.settingsMgr.languageValue()))
}

func TestComponents_InitViewAndHelpers(t *testing.T) {
	assert.NotEmpty(t, renderProgressBar(50.0, 80))

	cs := NewChannelSortEventSubscriber(make(chan SortEvent, 10))
	require.NotNil(t, cs)
	assert.NotNil(t, cs.Events())
	cs.Close()

	assert.Nil(t, newBrowser().Init())
	assert.Nil(t, newSettingsView().Init())
	for _, c := range []interface {
		Init() tea.Cmd
		SetSize(int, int)
		View() string
	}{newDashboard(), newHelpView(), newConsole(), newTaskList(), newLogViewer()} {
		assert.Nil(t, c.Init())
		c.SetSize(80, 24)
		assert.NotEmpty(t, c.View())
	}
	newConsole().Clear()

	for _, dims := range [][2]int{{0, 0}, {10, 5}, {20, 10}, {32, 18}, {33, 19}} {
		fp := newFolderPickerModal(folderPickerDeps{
			Width:  func() int { return dims[0] },
			Height: func() int { return dims[1] },
			AddLog: func(string, string) {},
		})
		fp.showing = true
		fp.path = "/日本語のとても長いディレクトリパス/さらに深いフォルダ/映画コレクション"
		fp.items = []folderItem{{Name: "..", Path: "/", IsDir: true}, {Name: "日本語のとても長いフォルダ名テスト動画集", Path: "/日本語", IsDir: true}}
		var out string
		assert.NotPanics(t, func() { out = fp.ViewLocalized(nil) })
		assert.True(t, utf8.ValidString(out))
	}

	jp := "あいうえおかきくけこさしすせそ"
	for _, maxRunes := range []int{1, 3, 5, 10, 50} {
		s1, s2 := truncateStartRunes(jp, maxRunes), truncateEndRunes(jp, maxRunes)
		assert.True(t, utf8.ValidString(s1) && utf8.ValidString(s2))
		assert.LessOrEqual(t, len([]rune(s1)), maxRunes)
		assert.LessOrEqual(t, len([]rune(s2)), maxRunes)
	}
}

func TestBrowser_UTF8TruncationAndRescanReset(t *testing.T) {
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
	assert.True(t, utf8.ValidString(b.View()))

	b.SetItems([]fileItem{items[0]})
	assert.Equal(t, 0, b.cursor)
	assert.True(t, b.selected["/a/1.mp4"])
	assert.False(t, b.selected["/a/3.mp4"])
	b.SetItems(nil)
	assert.Equal(t, 0, b.cursor)
	assert.Empty(t, b.selected)

	m := New(TUIModelConfig{})
	m.SetFiles([]fileItem{
		{Path: "/dir/a.mp4", Name: "a.mp4", Matched: true, ID: "IPX-001"},
		{Path: "/dir/b.mp4", Name: "b.mp4", Matched: true, ID: "IPX-002"},
		{Path: "/dir/c.mp4", Name: "c.mp4", Matched: true, ID: "IPX-003"},
	})
	m.browser.cursor, m.state.Cursor = 2, 2
	m.browser.ToggleSelection("/dir/b.mp4")
	m.browserState.selectedFiles["/dir/b.mp4"] = true
	m.SetScanService(&fakeScanSvc{res: &ScanResult{Files: []models.FileMatchInfo{{Path: "/dir/new.mp4", Name: "new.mp4", MovieID: "IPX-999"}}}}, false)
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

func TestManualSearch_PreservesPerRunOptionsAndFileMatchInfo(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())
	job := &fakeStandaloneJob{started: make(chan struct{}), release: make(chan struct{})}
	pc, err := NewProcessingCoordinator(runner, nil, factoryJobBuilder(&fakeBatchJobFactory{job: job}), registry, TUIProcessorConfig{
		BatchJobConfig: worker.BatchJobConfig{ScraperPriority: []string{"dmm", "r18dev"}, NFOEnabled: true},
	}, "/dest", true)
	require.NoError(t, err)
	defer pc.Stop()

	initOpts := pc.LoadOptions()
	initOpts.CustomScraperPriority = []string{"orig"}
	pc.SetOptions(initOpts)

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
	assert.Equal(t, []string{"orig"}, restored.CustomScraperPriority)

	<-job.started
	close(job.release)
	require.NoError(t, pc.Wait())

	job.mu.Lock()
	defer job.mu.Unlock()
	assert.Equal(t, []string{"r18dev", "javdb"}, job.scrapeCfg.SelectedScrapers)
	assert.True(t, job.applyCfg.OrganizeOptions.Skip)
	assert.False(t, job.applyCfg.GenerateNFO)
	require.Equal(t, "IPX-535", job.scrapeCfg.FileMatchInfo["manual-search"].MovieID)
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

func TestTaskTrackerLocalizerAndViews(t *testing.T) {
	m := New(TUIModelConfig{Language: "en"})
	m.SetSize(100, 30)
	m.startTime = time.Now().Add(-2 * time.Second)
	m.taskTracker.startProcessing(2)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			m.taskTracker.finishProcessing()
			_ = m.loc("TUIAllTasksCompletedSuccessfully")
			_ = m.plural("TUIFilesProcessed", 2)
		}
	}()
	go func() {
		defer wg.Done()
		langs := []string{"en", "ja"}
		for i := range 20 {
			m.applyLanguageChange(langs[i%2])
			_ = m.renderCompletionBanner()
		}
	}()
	wg.Wait()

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
	m.folderPicker.showing = false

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
