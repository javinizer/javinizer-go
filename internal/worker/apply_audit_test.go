package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	auditFile  = "/source/IPX-777.mp4"
	auditMovie = "IPX-777"
	auditDest  = "/output/IPX-777/IPX-777.mp4"
)

type recordedAuditEvent struct {
	ctx      context.Context
	source   string
	message  string
	severity models.EventSeverity
	eventCtx map[string]any
}

type recordingEmitter struct {
	mu     sync.Mutex
	events []recordedAuditEvent
	err    error
}

func (e *recordingEmitter) EmitOrganizeEvent(ctx context.Context, source, message string, severity models.EventSeverity, eventCtx map[string]any) error {
	if ctx.Err() != nil {
		return fmt.Errorf("event emitter: caller context cancelled: %w", ctx.Err())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, recordedAuditEvent{ctx: ctx, source: source, message: message, severity: severity, eventCtx: eventCtx})
	return e.err
}

func (e *recordingEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *recordingEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}

func (e *recordingEmitter) Stats() (int64, int64) { return 0, 0 }

func (e *recordingEmitter) recorded() []recordedAuditEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recordedAuditEvent(nil), e.events...)
}

func (e *recordingEmitter) messages() []string {
	var out []string
	for _, ev := range e.recorded() {
		out = append(out, ev.message)
	}
	return out
}

type ctxRecordingHistoryRepo struct {
	database.HistoryRepositoryInterface
	mu   sync.Mutex
	ctxs []context.Context
}

func (r *ctxRecordingHistoryRepo) Create(ctx context.Context, h *models.History) error {
	r.mu.Lock()
	r.ctxs = append(r.ctxs, ctx)
	r.mu.Unlock()
	return r.HistoryRepositoryInterface.Create(ctx, h)
}

type auditRun struct {
	emitter *recordingEmitter
	history *ctxRecordingHistoryRepo
	rows    []models.History
	inputs  applyPhaseInputs
}

func runAudit(t *testing.T, wf workflow.WorkflowInterface, cfg ApplyPhaseConfig, tweak func(*applyPhaseInputs)) *auditRun {
	t.Helper()
	db := newHistoryTestDB(t)
	run := &auditRun{
		emitter: &recordingEmitter{},
		history: &ctxRecordingHistoryRepo{HistoryRepositoryInterface: db.Repositories().HistoryRepo},
	}
	inputs := makeApplyInputs(wf)
	inputs.JobID = "audit-job"
	inputs.OperationMode = "organize"
	inputs.ApplyGeneration = 7
	inputs.Emitter = run.emitter
	inputs.HistoryRepo = run.history
	inputs.Results[auditFile] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: auditFile, MovieID: auditMovie},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: auditMovie},
	}
	if tweak != nil {
		tweak(&inputs)
	}
	inputs.Updater.(*stubUpdater).UpdateFileResult(auditFile, inputs.Results[auditFile])
	run.inputs = inputs
	NewApplyPhase().Run(context.Background(), inputs, cfg)

	rows, err := db.Repositories().HistoryRepo.FindByBatchJobID(context.Background(), "audit-job")
	require.NoError(t, err)
	run.rows = rows
	return run
}

func organizeCfg() ApplyPhaseConfig {
	return ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
		Destination:     "/output",
	}
}

func updateCfg() ApplyPhaseConfig {
	return ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{Skip: true},
		MergeOptions:    workflow.MergeOptions{ForceOverwrite: true},
	}
}

func organizedResult(warnings ...string) *workflow.ApplyResult {
	return &workflow.ApplyResult{
		Movie:          &models.Movie{ID: auditMovie},
		OrganizeResult: &organizer.OrganizeResult{NewPath: auditDest, Warnings: warnings},
	}
}

func updatedResult() *workflow.ApplyResult {
	return &workflow.ApplyResult{Movie: &models.Movie{ID: auditMovie}}
}

func TestApplyAudit_OrganizeSuccess(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult()}, organizeCfg(), nil)

	events := run.emitter.recorded()
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, "file_move", ev.source)
	assert.Equal(t, "Organized IPX-777", ev.message)
	assert.Equal(t, models.SeverityInfo, ev.severity)
	assert.Equal(t, map[string]any{
		"job_id":           "audit-job",
		"movie_id":         auditMovie,
		"file":             auditFile,
		"new_path":         auditDest,
		"apply_generation": uint64(7),
	}, ev.eventCtx)

	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusSuccess, run.rows[0].Status)
	assert.Equal(t, auditDest, run.rows[0].NewPath)
}

func TestApplyAudit_OrganizeSuccessWarnings(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("dup A skipped", "dup B skipped")}, organizeCfg(), nil)

	assert.Equal(t, []string{
		"Organized IPX-777",
		"Organize warning for IPX-777: dup A skipped",
		"Organize warning for IPX-777: dup B skipped",
	}, run.emitter.messages())
	for _, ev := range run.emitter.recorded()[1:] {
		assert.Equal(t, "file_move", ev.source)
		assert.Equal(t, models.SeverityWarn, ev.severity)
		assert.Equal(t, auditDest, ev.eventCtx["new_path"])
		assert.Equal(t, auditFile, ev.eventCtx["file"])
		assert.NotContains(t, ev.eventCtx, "error")
	}
	assert.Equal(t, "dup A skipped", run.emitter.recorded()[1].eventCtx["warning"])
}

func TestApplyAudit_OrganizeFailure(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult(), applyErr: errors.New("disk full")}, organizeCfg(), nil)

	events := run.emitter.recorded()
	require.Len(t, events, 1)
	assert.Equal(t, "file_move", events[0].source)
	assert.Equal(t, "Organize failed for IPX-777", events[0].message)
	assert.Equal(t, models.SeverityError, events[0].severity)
	assert.Equal(t, "disk full", events[0].eventCtx["error"])
	assert.Equal(t, auditDest, events[0].eventCtx["new_path"])
	assert.Equal(t, uint64(7), events[0].eventCtx["apply_generation"])

	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusFailed, run.rows[0].Status)
}

func TestApplyAudit_FailureWithoutWarningsIsASingleRow(t *testing.T) {
	for name, result := range map[string]*workflow.ApplyResult{
		"nil result":          nil,
		"nil organize result": {},
		"empty warnings":      {OrganizeResult: &organizer.OrganizeResult{NewPath: auditDest}},
	} {
		t.Run(name, func(t *testing.T) {
			run := runAudit(t, &stubApplyWorkflow{applyResult: result, applyErr: errors.New("disk full")}, organizeCfg(), nil)
			require.Len(t, run.emitter.recorded(), 1)
			assert.NotContains(t, run.emitter.recorded()[0].eventCtx, "warnings")
		})
	}
}

func TestApplyAudit_OrganizeSuccessWithoutResultHasEmptyNewPath(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{}, organizeCfg(), nil)
	require.Len(t, run.emitter.recorded(), 1)
	assert.Equal(t, "Organized IPX-777", run.emitter.recorded()[0].message)
	assert.Equal(t, "", run.emitter.recorded()[0].eventCtx["new_path"])
}

func TestApplyAudit_FailedLaneStillEmitsWarnings(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{
		applyResult: organizedResult("overwrote resident bytes"),
		applyErr:    errors.New("nfo failed"),
	}, organizeCfg(), nil)

	assert.Equal(t, []string{
		"Organize failed for IPX-777",
		"Organize warning for IPX-777: overwrote resident bytes",
	}, run.emitter.messages())
	events := run.emitter.recorded()
	assert.Equal(t, []string{"overwrote resident bytes"}, events[0].eventCtx["warnings"])
	assert.Equal(t, "nfo failed", events[1].eventCtx["error"])
	assert.Equal(t, "overwrote resident bytes", events[1].eventCtx["warning"])
}

func TestApplyAudit_CanceledWritesNoFailureRowButKeepsWarnings(t *testing.T) {
	canceled := fmt.Errorf("interrupted: %w", context.Canceled)

	t.Run("no warnings: no eventlog rows", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: &workflow.ApplyResult{}, applyErr: canceled}, organizeCfg(), nil)
		assert.Empty(t, run.emitter.recorded())
		assert.Empty(t, run.rows, "a canceled apply with no organize result writes no history row either")
	})

	t.Run("warnings recorded before cancellation still land", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("clobbered resident"), applyErr: canceled}, organizeCfg(), nil)
		assert.Equal(t, []string{"Organize warning for IPX-777: clobbered resident"}, run.emitter.messages())
		assert.NotContains(t, run.emitter.messages(), "Organize failed for IPX-777")
		ev := run.emitter.recorded()[0]
		assert.Equal(t, models.SeverityWarn, ev.severity, "canceled applies never produce error rows")
		assert.Equal(t, canceled.Error(), ev.eventCtx["error"], "the warning row still records the cancellation cause")
	})
}

func TestApplyAudit_UpdateSuccess(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: updatedResult()}, updateCfg(), nil)

	events := run.emitter.recorded()
	require.Len(t, events, 1)
	assert.Equal(t, "nfo_gen", events[0].source)
	assert.Equal(t, "Updated IPX-777", events[0].message)
	assert.Equal(t, models.SeverityInfo, events[0].severity)
	assert.NotContains(t, events[0].eventCtx, "new_path", "an in-place update moves nothing")
	assert.Equal(t, auditFile, events[0].eventCtx["file"])
}

func TestApplyAudit_UpdateWarningsAndFailure(t *testing.T) {
	t.Run("success warnings use the update vocabulary", func(t *testing.T) {
		res := updatedResult()
		res.OrganizeResult = &organizer.OrganizeResult{NewPath: auditDest, Warnings: []string{"w1"}}
		run := runAudit(t, &stubApplyWorkflow{applyResult: res}, updateCfg(), nil)
		assert.Equal(t, []string{"Updated IPX-777", "Update warning for IPX-777: w1"}, run.emitter.messages())
		for _, ev := range run.emitter.recorded() {
			assert.Equal(t, "nfo_gen", ev.source)
			assert.NotContains(t, ev.eventCtx, "new_path")
		}
	})

	t.Run("failure writes a full row, not only the error", func(t *testing.T) {
		res := updatedResult()
		res.OrganizeResult = &organizer.OrganizeResult{Warnings: []string{"w2"}}
		run := runAudit(t, &stubApplyWorkflow{applyResult: res, applyErr: errors.New("nfo write failed")}, updateCfg(), nil)
		assert.Equal(t, []string{"Update failed for IPX-777", "Update warning for IPX-777: w2"}, run.emitter.messages())
		events := run.emitter.recorded()
		assert.Equal(t, models.SeverityError, events[0].severity)
		assert.Equal(t, "nfo write failed", events[0].eventCtx["error"])
		assert.Equal(t, "nfo_gen", events[1].source)
		assert.NotContains(t, events[1].eventCtx, "new_path")
	})

	t.Run("canceled update writes no failure row", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: updatedResult(), applyErr: context.Canceled}, updateCfg(), nil)
		assert.Empty(t, run.emitter.recorded())
	})
}

func TestApplyAudit_DryRunWritesNoEventlogRows(t *testing.T) {
	cfg := organizeCfg()
	cfg.DryRun = true

	t.Run("success", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("dup skipped")}, cfg, nil)
		assert.Empty(t, run.emitter.recorded())
		require.Len(t, run.rows, 1, "history keeps its dry_run-flagged row so previews stay visible")
		assert.True(t, run.rows[0].DryRun)
	})

	t.Run("failure", func(t *testing.T) {
		run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w"), applyErr: errors.New("boom")}, cfg, nil)
		assert.Empty(t, run.emitter.recorded())
		require.Len(t, run.rows, 1)
		assert.True(t, run.rows[0].DryRun)
	})
}

func TestApplyAudit_CollisionPreflightSkipWritesNoSuccessRow(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: auditMovie}, VideoOutcome: "skipped"}}, organizeCfg(), nil)

	assert.Empty(t, run.emitter.recorded(), "a skipped file organized nothing, so there is no 'Organized' row")
	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusSkipped, run.rows[0].Status)
}

func TestApplyAudit_RedactsErrorTextInEveryEventlogRow(t *testing.T) {
	const raw = "fetch https://alice:s3cret@example.com/poster.jpg?token=abc failed"
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("kept"), applyErr: errors.New(raw)}, organizeCfg(), nil)

	events := run.emitter.recorded()
	require.Len(t, events, 2)
	for _, ev := range events {
		errText, _ := ev.eventCtx["error"].(string)
		assert.NotContains(t, errText, "s3cret")
		assert.NotContains(t, errText, "token=abc")
		assert.Contains(t, errText, "example.com/poster.jpg")
	}
}

func TestApplyAudit_RecoveryWarningFoldsIntoWarningRows(t *testing.T) {
	res := organizedResult("dup skipped")
	res.RecoveryWarning = "backup cleanup pending at https://alice:s3cret@example.com/x?token=abc"
	run := runAudit(t, &stubApplyWorkflow{applyResult: res}, organizeCfg(), nil)

	messages := run.emitter.messages()
	require.Len(t, messages, 3)
	assert.Equal(t, "Organized IPX-777", messages[0])
	assert.Equal(t, "Organize warning for IPX-777: dup skipped", messages[1])
	assert.Contains(t, messages[2], "Organize warning for IPX-777: backup cleanup pending")
	assert.NotContains(t, messages[2], "s3cret", "recovery text is error text and is redacted too")
	for _, m := range messages {
		assert.NotContains(t, m, "with recovery warning", "no separate recovery-warning row")
	}
}

func TestApplyAudit_RecoveryWarningIsSupersededByFailure(t *testing.T) {
	res := organizedResult()
	res.RecoveryWarning = "stale recovery"
	run := runAudit(t, &stubApplyWorkflow{applyResult: res, applyErr: errors.New("later failure")}, organizeCfg(), nil)
	assert.Equal(t, []string{"Organize failed for IPX-777"}, run.emitter.messages())
}

func TestApplyAudit_EventRowsShareOneBoundedCtxAndHistoryHasItsOwn(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w1", "w2")}, organizeCfg(), nil)

	events := run.emitter.recorded()
	require.Len(t, events, 3)
	require.Len(t, run.history.ctxs, 1)
	shared := events[0].ctx
	deadline, ok := shared.Deadline()
	require.True(t, ok, "audit ctx must be bounded")
	assert.LessOrEqual(t, time.Until(deadline), 5*time.Second)
	for _, ev := range events {
		assert.Same(t, shared, ev.ctx, "every eventlog row of a file shares one ctx")
	}
	historyCtx := run.history.ctxs[0]
	assert.NotSame(t, shared, historyCtx, "the history row has its own budget")
	_, ok = historyCtx.Deadline()
	assert.True(t, ok, "the history ctx must be bounded")
}

type stallingEmitter struct{ recordingEmitter }

func (e *stallingEmitter) EmitOrganizeEvent(ctx context.Context, _, _ string, _ models.EventSeverity, _ map[string]any) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestApplyAudit_StalledEventlogDoesNotCostTheFailureHistoryRow(t *testing.T) {
	prev := applyAuditTimeout
	applyAuditTimeout = 50 * time.Millisecond
	t.Cleanup(func() { applyAuditTimeout = prev })

	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w1"), applyErr: errors.New("disk full")}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter = &stallingEmitter{}
	})

	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusFailed, run.rows[0].Status)
	assert.Equal(t, "disk full", run.rows[0].ErrorMessage)
}

type blockingApplyWorkflow struct{ stubApplyWorkflow }

func (b *blockingApplyWorkflow) Apply(ctx context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestApplyAudit_TimedOutApplyStillLandsItsFailureRow(t *testing.T) {
	run := runAudit(t, &blockingApplyWorkflow{}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Concurrency = concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 50 * time.Millisecond}
	})

	assert.Equal(t, []string{"Organize failed for IPX-777"}, run.emitter.messages(),
		"the emitter drops events on a dead ctx, so the audit must not reuse the task ctx")
}

func TestApplyAudit_EmissionFailureDoesNotMaskOutcomeOrSkipLaterRows(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w1")}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter.(*recordingEmitter).err = errors.New("event store down")
	})

	assert.Len(t, run.emitter.recorded(), 2, "a failing emit is warn-logged and the next row is still attempted")
	require.Len(t, run.rows, 1)
	assert.Equal(t, models.HistoryStatusSuccess, run.rows[0].Status)
	lc := run.inputs.Lifecycle.(*stubLifecycle)
	assert.True(t, lc.organized)
}

func TestApplyAudit_NilEmitterWritesHistoryOnly(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult("w1")}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter = nil
	})
	assert.Empty(t, run.emitter.recorded())
	require.Len(t, run.rows, 1)
}

func TestApplyAudit_NilHistoryRepoStillWritesEventlogRows(t *testing.T) {
	run := runAudit(t, &stubApplyWorkflow{applyResult: organizedResult()}, organizeCfg(), func(in *applyPhaseInputs) {
		in.HistoryRepo = nil
	})
	assert.Equal(t, []string{"Organized IPX-777"}, run.emitter.messages())
}

func TestApplyAudit_EmissionFailureIsWarnLoggedNotDiscarded(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "audit.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "text", Output: logPath}))
	t.Cleanup(func() { _ = logging.InitLogger(nil) })

	runAudit(t, &stubApplyWorkflow{applyResult: organizedResult()}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter.(*recordingEmitter).err = errors.New("simulated eventlog outage")
	})

	content, err := os.ReadFile(logPath)
	require.NoError(t, err)
	logged := string(content)
	assert.Contains(t, logged, "eventlog emission failed")
	assert.Contains(t, logged, "audit-job")
	assert.Contains(t, logged, "Organized IPX-777")
	assert.Contains(t, logged, "simulated eventlog outage")
}

func TestApplyAudit_RealEmitterPersistsTimeoutFailure(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	emitter := eventlog.NewEmitter(repos.EventRepo)

	runAudit(t, &blockingApplyWorkflow{}, organizeCfg(), func(in *applyPhaseInputs) {
		in.Emitter = emitter
		in.Concurrency = concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 50 * time.Millisecond}
	})

	events, err := repos.EventRepo.FindFiltered(context.Background(), database.EventFilter{EventType: models.EventCategoryOrganize}, 50, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "file_move", events[0].Source)
	assert.Equal(t, models.SeverityError, events[0].Severity)
	assert.Equal(t, "Organize failed for IPX-777", events[0].Message)
	assert.Contains(t, events[0].Context, `"error":"context deadline exceeded"`)
	assert.Contains(t, events[0].Context, `"job_id":"audit-job"`)
	assert.Contains(t, events[0].Context, `"apply_generation":7`)
}

func TestApplyAudit_StartApplyStampsTheJobsRealApplyGeneration(t *testing.T) {
	emitter := &recordingEmitter{}
	job := newBatchJob([]string{auditFile}, &JobConfig{
		BatchJobDeps: BatchJobDeps{
			WF:       &stubApplyWorkflow{applyResult: organizedResult()},
			BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second},
			Emitter:  emitter,
		},
	})
	job.SetResultDirect(auditFile, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: auditFile, MovieID: auditMovie},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: auditMovie},
	})
	job.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	job.lifecycle.MarkCompleted()
	job.lifecycle.applyGeneration = 10

	require.NoError(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{Destination: "/output", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}}))
	require.NoError(t, job.Controller().Wait())

	events := emitter.recorded()
	require.Len(t, events, 1)
	assert.Equal(t, uint64(11), events[0].eventCtx["apply_generation"], "the audit row carries the generation this StartApply claimed")
	assert.Equal(t, uint64(11), job.lifecycle.StatusSnapshot().ApplyGeneration)
}
