package tui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeJobEventSub struct {
	ch   chan worker.JobEvent
	once sync.Once
}

func (s *fakeJobEventSub) Events() <-chan worker.JobEvent { return s.ch }
func (s *fakeJobEventSub) Close() {
	s.once.Do(func() { close(s.ch) })
}

type fakeStandaloneJob struct {
	worker.StandaloneJob
	sub       *fakeJobEventSub
	events    []worker.JobEvent
	runErr    error
	scrapeCfg worker.ScrapePhaseConfig
	applyCfg  worker.ApplyPhaseConfig
}

func (j *fakeStandaloneJob) Subscribe() worker.JobEventSubscriber { return j.sub }
func (j *fakeStandaloneJob) SetRunOptions(sc worker.ScrapePhaseConfig, ac worker.ApplyPhaseConfig) {
	j.scrapeCfg = sc
	j.applyCfg = ac
}
func (j *fakeStandaloneJob) Run(context.Context) error {
	for _, evt := range j.events {
		j.sub.ch <- evt
	}
	return j.runErr
}

type fakeBatchJobFactory struct {
	worker.BatchJobFactoryInterface
	job *fakeStandaloneJob
}

func (f *fakeBatchJobFactory) CreateStandaloneJob([]string, worker.BatchJobOptions) worker.StandaloneJob {
	return f.job
}

type fakeWorkflowScanner struct {
	workflow.WorkflowInterface
	res *workflow.ScanAndMatchResult
	err error
}

func (f *fakeWorkflowScanner) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return f.res, f.err
}

func TestNewSortService_ForwardsTranslatedEventsAndStopsIdempotently(t *testing.T) {
	t.Parallel()

	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())

	_, _, err := NewSortService(runner, nil, registry, TUIProcessorConfig{}, "/dest", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create processing coordinator")

	now := time.Now()
	job := &fakeStandaloneJob{
		sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 4)},
		events: []worker.JobEvent{
			{
				JobID:     "job-1",
				MovieID:   "IPX-123",
				Phase:     worker.JobEventPhaseScrape,
				Step:      worker.StepComplete,
				Progress:  0.5,
				Message:   "scraped",
				Timestamp: now,
			},
			{
				JobID:     "job-1",
				MovieID:   "IPX-123",
				Phase:     worker.JobEventPhase("apply"),
				Step:      worker.StepComplete,
				Progress:  1.0,
				Message:   "applied",
				Timestamp: now,
			},
			{
				JobID:     "job-1",
				MovieID:   "IPX-456",
				Phase:     worker.JobEventPhaseScrape,
				Step:      worker.StepFailed,
				Progress:  1.0,
				Message:   "boom",
				Timestamp: now,
			},
			{
				JobID:     "job-1",
				MovieID:   "IPX-789",
				Phase:     worker.JobEventPhase("other"),
				Step:      worker.StepComplete,
				Progress:  1.0,
				Message:   "other",
				Timestamp: now,
			},
		},
	}

	svc, ch, err := NewSortService(
		runner,
		factoryJobBuilder(&fakeBatchJobFactory{job: job}),
		registry,
		TUIProcessorConfig{},
		"/dest",
		true,
	)
	require.NoError(t, err)
	require.NotNil(t, svc)
	require.NotNil(t, ch)

	files := []fileItem{{Path: "/src/IPX-123.mp4", Matched: true}}
	matches := map[string]models.FileMatchInfo{"/src/IPX-123.mp4": {MovieID: "IPX-123"}}
	require.NoError(t, svc.ProcessFiles(context.Background(), files, matches, svc.LoadOptions()))
	require.NoError(t, svc.Wait())

	var got []SortEvent
	for i := 0; i < 4; i++ {
		select {
		case evt := <-ch:
			got = append(got, evt)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event %d", i)
		}
	}

	assert.Equal(t, "TUIScrapeSucceeded", got[0].Code)
	assert.Equal(t, map[string]any{"MovieID": "IPX-123"}, got[0].Args)
	assert.Equal(t, "TUIApplySucceeded", got[1].Code)
	assert.Equal(t, map[string]any{"MovieID": "IPX-123"}, got[1].Args)
	assert.Equal(t, "", got[2].Code)
	assert.Nil(t, got[2].Args)
	assert.Equal(t, "", got[3].Code)
	assert.Nil(t, got[3].Args)

	assert.NotPanics(t, func() {
		svc.Stop()
		svc.Stop()
	})
	_, open := <-ch
	assert.False(t, open)
}

func TestProcessingCoordinator_FullForwardChannelDropsWithoutBlocking(t *testing.T) {
	t.Parallel()

	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())
	forwardCh := make(chan SortEvent)

	job := &fakeStandaloneJob{
		sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 1)},
		events: []worker.JobEvent{
			{JobID: "j", MovieID: "IPX-100", Phase: worker.JobEventPhaseScrape, Step: worker.StepComplete},
		},
	}

	pc, err := NewProcessingCoordinator(runner, forwardCh, factoryJobBuilder(&fakeBatchJobFactory{job: job}), registry, TUIProcessorConfig{}, "/dest", false)
	require.NoError(t, err)
	defer pc.Stop()

	require.NoError(t, pc.runBatchJob(context.Background(), []string{"/src/IPX-100.mp4"}, nil, pc.loadOptions()))
}

func TestWorkflowScanServiceAndRescanController(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("disk error")
	errSvc := NewWorkflowScanService(&fakeWorkflowScanner{err: wantErr})
	_, err := errSvc.ScanAndMatch(context.Background(), "/src", true)
	require.ErrorIs(t, err, wantErr)

	okSvc := NewWorkflowScanService(&fakeWorkflowScanner{
		res: &workflow.ScanAndMatchResult{
			Files: []models.FileMatchInfo{
				{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"},
				{Path: "/src/other.mp4", MovieID: ""},
			},
			Skipped: 2,
		},
	})
	ctrl := newRescanController(okSvc, true)
	res := ctrl.Run("/src")
	require.NoError(t, res.Err)
	assert.Equal(t, 2, res.TotalFiles)
	assert.Equal(t, 1, res.MatchedCount)
	assert.Equal(t, 2, res.Skipped)
	assert.Len(t, res.Files, 2)
}

func TestModel_ConfigureAndModalRouting(t *testing.T) {
	t.Parallel()

	registry := scraperutil.NewScraperRegistry()
	runner := NewSimpleRunner(context.Background())
	job := &fakeStandaloneJob{sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 1)}}
	svc, ch, err := NewSortService(runner, factoryJobBuilder(&fakeBatchJobFactory{job: job}), registry, TUIProcessorConfig{}, "", false)
	require.NoError(t, err)
	defer svc.Stop()

	sub := NewChannelSortEventSubscriber(ch)
	defer sub.Close()

	scanSvc := NewWorkflowScanService(&fakeWorkflowScanner{
		res: &workflow.ScanAndMatchResult{
			Files:   []models.FileMatchInfo{{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"}},
			Skipped: 1,
		},
	})

	m := New(TUIModelConfig{MaxWorkers: 2})
	m.SetSize(120, 40)
	m.Configure(RuntimeOptions{
		ConfigPath: "/tmp/config.yaml",
		SourcePath: "/src",
		DestPath:   "/dest",
		InitialScan: &ScanResult{
			Files: []models.FileMatchInfo{
				{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"},
				{Path: "/src/unmatched.mp4", MovieID: ""},
			},
			Skipped: 1,
		},
		ScanService:     scanSvc,
		Recursive:       true,
		ActressRepo:     &database.ActressRepository{},
		SortService:     svc,
		EventSubscriber: sub,
		MoveFiles:       true,
		LinkMode:        organizer.LinkModeNone,
		DryRun:          true,
		UpdateMode:      true,
	})

	assert.Equal(t, "/tmp/config.yaml", m.configPath)
	assert.Equal(t, "/src", m.browserState.sourcePath)
	assert.Equal(t, "/dest", m.browserState.destPath)
	assert.True(t, m.recursive)
	assert.NotNil(t, m.scanSvc)
	assert.NotNil(t, m.actressRepo)
	assert.Equal(t, sub, m.taskTracker.eventSub)

	opts := svc.LoadOptions()
	assert.Equal(t, "/dest", opts.DestPath)
	assert.True(t, opts.MoveFiles)
	assert.True(t, opts.DryRun)
	assert.True(t, opts.UpdateMode)
	assert.False(t, opts.OrganizeEnabled)

	m.ToggleFileSelection("/src/IPX-123.mp4")
	require.NoError(t, m.StartProcessing(context.Background()))
	require.Eventually(t, func() bool {
		return !m.taskTracker.isProcessing.Load()
	}, 2*time.Second, 5*time.Millisecond)

	ls := newLogState()
	ls.maxLogs = 12
	for i := 0; i < 15; i++ {
		ls.add(logEntry{Level: "info", Message: "msg"})
	}
	ls.scrollToTop()
	ls.scrollDown()
	ls.scrollUp()
	ls.scrollToBottom()
	ls.toggleAutoScroll()
	ls.logs = ls.logs[:2]
	ls.scrollDown()
	ls.scrollToBottom()
	snap, _, auto := ls.snapshot()
	assert.Len(t, snap, 2)
	assert.False(t, auto)

	m.viewMgr.switchTo(viewLogs)
	assert.NotEmpty(t, m.View())
	m.viewMgr.switchTo(viewBrowser)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'M'}})
	m = updated.(*Model)
	assert.True(t, m.actressMerge.showing)
	assert.NotEmpty(t, m.View())
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(*Model)
	assert.False(t, m.actressMerge.showing)

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = updated.(*Model)
	assert.True(t, m.folderPicker.showing)
	assert.NotEmpty(t, m.View())
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(*Model)
	assert.False(t, m.folderPicker.showing)

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	m = updated.(*Model)
	assert.True(t, m.folderPicker.showing)
}

func TestModel_NFOEnabledPreservedAcrossSetSortService(t *testing.T) {
	nfoFalse := false
	m := New(TUIModelConfig{NFOEnabled: &nfoFalse})
	runner := NewSimpleRunner(context.Background())
	registry := scraperutil.NewScraperRegistry()
	svc, _, err := NewSortService(
		runner,
		factoryJobBuilder(&fakeBatchJobFactory{job: &fakeStandaloneJob{}}),
		registry,
		TUIProcessorConfig{BatchJobConfig: worker.BatchJobConfig{NFOEnabled: false}},
		"/dest",
		false,
	)
	require.NoError(t, err)
	defer svc.Stop()

	m.SetSortService(svc)
	assert.False(t, svc.LoadOptions().NFOEnabled)
	assert.False(t, m.settingsMgr.get().NFOEnabled)
}

func TestManualSearch_DoesNotMutateSortServiceOptions(t *testing.T) {
	job := &fakeStandaloneJob{sub: &fakeJobEventSub{ch: make(chan worker.JobEvent)}}
	runner := NewSimpleRunner(context.Background())
	registry := scraperutil.NewScraperRegistry()
	svc, _, err := NewSortService(
		runner,
		factoryJobBuilder(&fakeBatchJobFactory{job: job}),
		registry,
		TUIProcessorConfig{BatchJobConfig: worker.BatchJobConfig{NFOEnabled: true}},
		"/dest",
		false,
	)
	require.NoError(t, err)
	defer svc.Stop()

	initialOpts := svc.LoadOptions()
	initialOpts.OrganizeEnabled = true
	initialOpts.NFOEnabled = true
	initialOpts.CustomScraperPriority = []string{"orig"}
	svc.SetOptions(initialOpts)

	ms := newManualSearchModal(manualSearchDeps{
		AddLog:         func(string, string) {},
		SortSvc:        svc,
		SetCurrentView: func(viewMode) {},
	})
	ms.showing = true
	ms.input.SetValue("IPX-123")
	ms.scraperList = []string{"r18dev"}
	ms.scraperCheckboxes = map[string]bool{"r18dev": true}
	ms.executeManualSearch()
	require.NoError(t, svc.Wait())

	after := svc.LoadOptions()
	assert.True(t, after.OrganizeEnabled)
	assert.True(t, after.NFOEnabled)
	assert.Equal(t, []string{"orig"}, after.CustomScraperPriority)
	assert.False(t, job.applyCfg.GenerateNFO)
	assert.True(t, job.applyCfg.OrganizeOptions.Skip)
}
