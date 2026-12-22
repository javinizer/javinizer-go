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
func (s *fakeJobEventSub) Close()                         { s.once.Do(func() { close(s.ch) }) }

type fakeStandaloneJob struct {
	worker.StandaloneJob
	mu               sync.Mutex
	sub              *fakeJobEventSub
	events           []worker.JobEvent
	runErr           error
	scrapeCfg        worker.ScrapePhaseConfig
	applyCfg         worker.ApplyPhaseConfig
	started, release chan struct{}
}

func (j *fakeStandaloneJob) Subscribe() worker.JobEventSubscriber {
	if j.sub == nil {
		return nil
	}
	return j.sub
}
func (j *fakeStandaloneJob) SetRunOptions(sc worker.ScrapePhaseConfig, ac worker.ApplyPhaseConfig) {
	j.mu.Lock()
	j.scrapeCfg, j.applyCfg = sc, ac
	j.mu.Unlock()
}
func (j *fakeStandaloneJob) Run(context.Context) error {
	if j.started != nil {
		close(j.started)
	}
	if j.release != nil {
		<-j.release
	}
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
	reg, runner, now := scraperutil.NewScraperRegistry(), NewSimpleRunner(context.Background()), time.Now()
	_, _, err := NewSortService(runner, nil, reg, TUIProcessorConfig{}, "/dest", false)
	require.ErrorContains(t, err, "failed to create processing coordinator")

	job := &fakeStandaloneJob{
		sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 4)},
		events: []worker.JobEvent{
			{JobID: "job-1", MovieID: "IPX-123", Phase: worker.JobEventPhaseScrape, Step: worker.StepComplete, Progress: 0.5, Message: "scraped", Timestamp: now},
			{JobID: "job-1", MovieID: "IPX-123", Phase: worker.JobEventPhase("apply"), Step: worker.StepComplete, Progress: 1.0, Message: "applied", Timestamp: now},
			{JobID: "job-1", MovieID: "IPX-456", Phase: worker.JobEventPhaseScrape, Step: worker.StepFailed, Progress: 1.0, Message: "boom", Timestamp: now},
			{JobID: "job-1", MovieID: "IPX-789", Phase: worker.JobEventPhase("other"), Step: worker.StepComplete, Progress: 1.0, Message: "other", Timestamp: now},
		},
	}
	svc, ch, err := NewSortService(runner, factoryJobBuilder(&fakeBatchJobFactory{job: job}), reg, TUIProcessorConfig{}, "/dest", true)
	require.NoError(t, err)
	require.NoError(t, svc.ProcessFiles(context.Background(), []fileItem{{Path: "/src/IPX-123.mp4", Matched: true}}, map[string]models.FileMatchInfo{"/src/IPX-123.mp4": {MovieID: "IPX-123"}}, svc.LoadOptions()))
	require.NoError(t, svc.Wait())

	var got []SortEvent
	for i := range 4 {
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
	assert.True(t, got[2].Code == "" && got[2].Args == nil && got[3].Code == "" && got[3].Args == nil)
	assert.NotPanics(t, func() { svc.Stop(); svc.Stop() })
	_, open := <-ch
	assert.False(t, open)
}

func TestProcessingCoordinator_FullForwardChannelAndScanServices(t *testing.T) {
	t.Parallel()
	job := &fakeStandaloneJob{sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 1)}, events: []worker.JobEvent{{JobID: "j", MovieID: "IPX-100", Phase: worker.JobEventPhaseScrape, Step: worker.StepComplete}}}
	pc, err := NewProcessingCoordinator(NewSimpleRunner(context.Background()), make(chan SortEvent), factoryJobBuilder(&fakeBatchJobFactory{job: job}), scraperutil.NewScraperRegistry(), TUIProcessorConfig{}, "/dest", false)
	require.NoError(t, err)
	defer pc.Stop()
	require.NoError(t, pc.runBatchJob(context.Background(), []string{"/src/IPX-100.mp4"}, nil, pc.loadOptions()))

	wantErr := errors.New("disk error")
	_, err = NewWorkflowScanService(&fakeWorkflowScanner{err: wantErr}).ScanAndMatch(context.Background(), "/src", true)
	require.ErrorIs(t, err, wantErr)
	res := newRescanController(NewWorkflowScanService(&fakeWorkflowScanner{res: &workflow.ScanAndMatchResult{Files: []models.FileMatchInfo{{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"}, {Path: "/src/other.mp4"}}, Skipped: 2}}), true).Run("/src")
	require.NoError(t, res.Err)
	assert.Equal(t, [4]int{2, 1, 2, len(res.Files)}, [4]int{res.TotalFiles, res.MatchedCount, res.Skipped, 2})
}

func TestModel_ConfigureModalRoutingAndNFOPreservation(t *testing.T) {
	t.Parallel()
	reg, runner := scraperutil.NewScraperRegistry(), NewSimpleRunner(context.Background())
	job := &fakeStandaloneJob{sub: &fakeJobEventSub{ch: make(chan worker.JobEvent, 1)}}
	svc, ch, err := NewSortService(runner, factoryJobBuilder(&fakeBatchJobFactory{job: job}), reg, TUIProcessorConfig{}, "", false)
	require.NoError(t, err)
	defer svc.Stop()
	sub := NewChannelSortEventSubscriber(ch)
	defer sub.Close()

	m := New(TUIModelConfig{MaxWorkers: 2})
	m.SetSize(120, 40)
	m.Configure(RuntimeOptions{
		ConfigPath: "/tmp/config.yaml", SourcePath: "/src", DestPath: "/dest",
		InitialScan: &ScanResult{Files: []models.FileMatchInfo{{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"}, {Path: "/src/unmatched.mp4"}}, Skipped: 1},
		ScanService: NewWorkflowScanService(&fakeWorkflowScanner{res: &workflow.ScanAndMatchResult{Files: []models.FileMatchInfo{{Path: "/src/IPX-123.mp4", MovieID: "IPX-123"}}, Skipped: 1}}),
		Recursive:   true, ActressRepo: &database.ActressRepository{}, SortService: svc, EventSubscriber: sub,
		MoveFiles: true, LinkMode: organizer.LinkModeNone, DryRun: true, UpdateMode: true,
	})
	assert.Equal(t, [3]string{"/tmp/config.yaml", "/src", "/dest"}, [3]string{m.configPath, m.browserState.sourcePath, m.browserState.destPath})
	assert.True(t, m.recursive && m.scanSvc != nil && m.actressRepo != nil && m.taskTracker.eventSub == sub)
	opts := svc.LoadOptions()
	assert.True(t, opts.DestPath == "/dest" && opts.MoveFiles && opts.DryRun && opts.UpdateMode && !opts.OrganizeEnabled)

	m.ToggleFileSelection("/src/IPX-123.mp4")
	require.NoError(t, m.StartProcessing(context.Background()))
	require.Eventually(t, func() bool { return !m.taskTracker.isProcessing.Load() }, 2*time.Second, 5*time.Millisecond)

	ls := newLogState()
	ls.maxLogs = 12
	for range 15 {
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
	assert.True(t, len(snap) == 2 && !auto)

	m.viewMgr.switchTo(viewLogs)
	assert.NotEmpty(t, m.View())
	m.viewMgr.switchTo(viewBrowser)
	for _, tc := range []struct {
		key  rune
		flag func(*Model) bool
	}{{'M', func(x *Model) bool { return x.actressMerge.showing }}, {'f', func(x *Model) bool { return x.folderPicker.showing }}} {
		u, _ := m.Update(keyRune(tc.key))
		m = u.(*Model)
		assert.True(t, tc.flag(m) && m.View() != "")
		u, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		m = u.(*Model)
		assert.False(t, tc.flag(m))
	}
	u, _ := m.Update(keyRune('o'))
	assert.True(t, u.(*Model).folderPicker.showing)

	nfoFalse := false
	m2 := New(TUIModelConfig{NFOEnabled: &nfoFalse})
	svc2, _, err := NewSortService(NewSimpleRunner(context.Background()), factoryJobBuilder(&fakeBatchJobFactory{job: &fakeStandaloneJob{}}), reg, TUIProcessorConfig{}, "/dest", false)
	require.NoError(t, err)
	defer svc2.Stop()
	m2.SetSortService(svc2)
	assert.True(t, !svc2.LoadOptions().NFOEnabled && !m2.settingsMgr.get().NFOEnabled)
}
