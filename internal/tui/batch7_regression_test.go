package tui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
)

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

func TestProcessFiles_PreservesMultipartFileMatchInfo(t *testing.T) {
	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())
	job := &captureBatchJob{}
	pc, err := NewProcessingCoordinator(runner, nil, factoryJobBuilder(&captureBatchFactory{job: job}), registry, TUIProcessorConfig{}, "/dest", false)
	require.NoError(t, err)
	defer pc.Stop()

	files := []fileItem{
		{Path: "/in/IPX-123-pt1.mp4", Name: "IPX-123-pt1.mp4", Matched: true, ID: "IPX-123"},
	}
	matches := map[string]models.FileMatchInfo{
		"/in/IPX-123-pt1.mp4": {
			Path:        "/in/IPX-123-pt1.mp4",
			Name:        "IPX-123-pt1.mp4",
			MovieID:     "IPX-123",
			IsMultiPart: true,
			PartNumber:  1,
			PartSuffix:  "-pt1",
		},
	}

	require.NoError(t, pc.ProcessFiles(context.Background(), files, matches, pc.loadOptions()))
	require.NoError(t, pc.Wait())

	job.mu.Lock()
	defer job.mu.Unlock()
	got, ok := job.scrapeCfg.FileMatchInfo["/in/IPX-123-pt1.mp4"]
	require.True(t, ok)
	assert.True(t, got.IsMultiPart)
	assert.Equal(t, 1, got.PartNumber)
	assert.Equal(t, "-pt1", got.PartSuffix)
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
