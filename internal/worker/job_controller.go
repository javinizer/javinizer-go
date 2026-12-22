package worker

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type jobController struct {
	job *BatchJob
}

func newJobController(job *BatchJob) *jobController {
	return &jobController{job: job}
}

type phaseStartSpec struct {
	expectedFrom            models.JobStatus
	phase                   JobPhase
	label                   string
	abortTag                string
	expectedApplyGeneration *uint64
	expectedProfileID       *string
	onClaimed               func(claim startClaim) (rollback func())
	afterDowngrade          func(claim startClaim, release func(), cancel context.CancelFunc, persistFn func() error) error
	beforeLaunch            func(claim startClaim)
	run                     func(ctx context.Context, claim startClaim, persistFn func() error)
}

func (c *jobController) startPhase(ctx context.Context, wf workflow.WorkflowInterface, spec phaseStartSpec) error {
	if wf == nil {
		return fmt.Errorf("job %s: cannot start %s — workflow not configured (provide JobConfig.WF at creation or call SetWorkflow)", c.job.ID.String(), spec.label)
	}
	c.job.mu.RLock()
	persistFn := c.job.deps.PersistFn
	c.job.mu.RUnlock()

	if c.job.admission.IsGone() {
		return ErrJobGone
	}
	ctx, cancel := context.WithCancel(ctx)
	var claim startClaim
	var err error
	if spec.expectedProfileID == nil {
		claim.phaseDone, claim.applyGeneration, err = c.markStarted(spec.expectedFrom, spec.phase, cancel, spec.expectedApplyGeneration)
	} else {
		claim, err = c.markStartedWithFences(spec.expectedFrom, spec.phase, cancel, spec.expectedApplyGeneration, spec.expectedProfileID)
	}
	if err != nil {
		cancel()
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	pd := claim.phaseDone
	var rollback func()
	if spec.onClaimed != nil {
		rollback = spec.onClaimed(claim)
	}
	entry, err := c.job.admission.BeginPhase(ctx)
	if err != nil {
		if rollback != nil {
			rollback()
		}
		cancel()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			c.job.lifecycle.Cancel()
			c.job.lifecycle.SetCurrentPhase("")
			close(pd)
			if persistFn != nil {
				if perr := persistFn(); perr != nil {
					logging.Warnf("job %s: aborted-%s cancel persist failed: %v", c.job.ID.String(), spec.label, perr)
				}
			}
			return nil
		}
		c.job.lifecycle.MarkFailed()
		close(pd)
		return err
	}
	release := entry.Downgrade()
	if spec.afterDowngrade != nil {
		if err := spec.afterDowngrade(claim, release, cancel, persistFn); err != nil {
			return err
		}
	}
	if persistFn != nil {
		if err := persistFn(); err != nil {
			release()
			cancel()
			if rollback != nil {
				rollback()
			}
			c.job.lifecycle.MarkFailed()
			close(pd)
			if err2 := persistFn(); err2 != nil {
				logging.Warnf("[%s] post-abort persist failed for job %s: %v", spec.abortTag, c.job.ID.String(), err2)
			}
			return fmt.Errorf("job %s: persist phase-entry marker: %w", c.job.ID.String(), err)
		}
	}
	if spec.beforeLaunch != nil {
		spec.beforeLaunch(claim)
	}
	go func() {
		defer close(pd)
		defer release()
		defer func() {
			c.job.lifecycle.SetCurrentPhase("")
			if persistFn != nil {
				if err := persistFn(); err != nil {
					logging.Warnf("[BatchJob] %s marker-clear persist on phase end failed: %v", c.job.ID.String(), err)
				}
			}
		}()
		defer cancel()
		spec.run(ctx, claim, persistFn)
	}()
	return nil
}

func (c *jobController) StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error {
	wf := c.resolveWF()
	batchCfg := c.resolveBatchCfg()
	if wf != nil && cfg.FileMatchInfo != nil {
		c.job.results.SetFileMatchInfoMap(cfg.FileMatchInfo)
	}
	return c.startPhase(ctx, wf, phaseStartSpec{
		expectedFrom: models.JobStatusPending,
		phase:        JobPhaseScrape,
		label:        "scrape",
		abortTag:     "Scrape",
		run: func(ctx context.Context, _ startClaim, persistFn func() error) {
			c.job.scrapePhase.Run(ctx, c.buildScrapeInputs(wf, batchCfg, persistFn), files, cfg)
		},
	})
}

func (c *jobController) StartApply(ctx context.Context, cfg ApplyPhaseConfig) error {
	wf := cfg.Workflow
	if wf == nil {
		wf = c.resolveWF()
	}
	batchCfg := c.resolveBatchCfg()
	if cfg.BatchCfg != nil {
		batchCfg = *cfg.BatchCfg
	}
	return c.startPhase(ctx, wf, phaseStartSpec{
		expectedFrom:            models.JobStatusCompleted,
		phase:                   JobPhaseApply,
		label:                   "apply",
		abortTag:                "Apply",
		expectedApplyGeneration: cfg.ExpectedApplyGeneration,
		expectedProfileID:       cfg.ExpectedProfileID,
		onClaimed: func(claim startClaim) func() {
			cfg.OrganizeOptions.VideoCollisionGeneration = claim.applyGeneration - 1
			return func() {
				c.job.lifecycle.mu.Lock()
				if c.job.lifecycle.phaseDone == claim.phaseDone && c.job.lifecycle.applyGeneration == claim.applyGeneration {
					c.job.lifecycle.applyGeneration = claim.applyGeneration - 1
				}
				c.job.lifecycle.mu.Unlock()
			}
		},
		afterDowngrade: func(claim startClaim, release func(), cancel context.CancelFunc, persistFn func() error) error {
			if cfg.ExpectedProfileID != nil {
				c.job.lifecycle.mu.Lock()
				c.job.mu.RLock()
				actualProfileID := c.job.cfg.profileID
				c.job.mu.RUnlock()
				if actualProfileID != *cfg.ExpectedProfileID {
					if c.job.lifecycle.applyGeneration == claim.applyGeneration {
						c.job.lifecycle.applyGeneration = claim.applyGeneration - 1
					}
					wasCancelled := c.job.lifecycle.cancelled || c.job.lifecycle.Status == models.JobStatusCancelled
					c.job.lifecycle.currentPhase = ""
					c.job.lifecycle.CancelFunc = nil
					if !wasCancelled {
						c.job.lifecycle.closeDoneIfOpen()
						c.job.lifecycle.Status = models.JobStatusCompleted
						c.job.lifecycle.CompletedAt = claim.prevCompletedAt
						c.job.lifecycle.done = claim.prevDone
						c.job.lifecycle.phaseDone = claim.prevPhaseDone
					}
					c.job.lifecycle.mu.Unlock()
					release()
					cancel()
					close(claim.phaseDone)
					if wasCancelled && persistFn != nil {
						if perr := persistFn(); perr != nil {
							logging.Warnf("job %s: aborted-apply cancel persist failed: %v", c.job.ID.String(), perr)
						}
					}
					return fmt.Errorf("%w: expected %q but got %q", ErrApplyProfileMismatch, *cfg.ExpectedProfileID, actualProfileID)
				}
				c.job.lifecycle.mu.Unlock()
			}
			c.job.mu.Lock()
			if cfg.Workflow != nil {
				c.job.deps.WF = cfg.Workflow
			}
			if cfg.BatchCfg != nil {
				c.job.deps.BatchCfg = *cfg.BatchCfg
			}
			if cfg.Destination != "" {
				c.job.cfg.destination = cfg.Destination
			}
			if cfg.OperationModeOverride != "" {
				c.job.cfg.operationMode = cfg.OperationModeOverride
			}
			if cfg.Update != nil {
				c.job.cfg.update = *cfg.Update
			}
			if cfg.TempDir != "" {
				c.job.cfg.tempDir = cfg.TempDir
			}
			c.job.mu.Unlock()
			return nil
		},
		beforeLaunch: func(claim startClaim) {
			if cfg.ApplyGenerationRef != nil {
				atomic.StoreUint64(cfg.ApplyGenerationRef, claim.applyGeneration)
			}
		},
		run: func(ctx context.Context, claim startClaim, persistFn func() error) {
			inputs := c.buildApplyInputs(wf, batchCfg, cfg, persistFn)
			inputs.ApplyGeneration = claim.applyGeneration
			c.job.applyPhase.Run(ctx, inputs, cfg)
		},
	})
}

func (c *jobController) prepareRescrape() (rescrapePhaseInputs, *RescrapeResult) {
	wf := c.resolveWF()
	if wf == nil {
		return rescrapePhaseInputs{}, &RescrapeResult{Status: models.RescrapeStatusFailed, Error: "workflow not configured"}
	}
	return c.buildRescrapeInputs(wf, c.resolveBatchCfg()), nil
}

func (c *jobController) Rescrape(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error) {
	inputs, fail := c.prepareRescrape()
	if fail != nil {
		return fail, nil
	}
	var teardown func()
	inputs.onPosterTeardown = func(fn func()) {
		teardown = fn
	}

	outcome, err := c.job.rescrapePhase.Rescrape(ctx, inputs, cmd)
	if err != nil {
		return outcome, err
	}
	if inputs.persister != nil {
		if perr := inputs.persister.Persist(); perr != nil {
			return nil, fmt.Errorf("rescrape envelope persist failed: %w", perr)
		}
	}
	if teardown != nil {
		teardown()
	}
	return outcome, nil
}

func (c *jobController) RescrapeDeferred(ctx context.Context, batchID string, cmd RescrapeCmd) (*RescrapeResult, error) {
	inputs, fail := c.prepareRescrape()
	if fail != nil {
		return fail, nil
	}
	inputs.onPosterTeardown = func(fn func()) {
		if fn == nil {
			return
		}
		c.job.teardownMu.Lock()
		if c.job.pendingPosterTeardowns == nil {
			c.job.pendingPosterTeardowns = make(map[string][]func())
		}
		c.job.pendingPosterTeardowns[batchID] = append(c.job.pendingPosterTeardowns[batchID], fn)
		c.job.teardownMu.Unlock()
	}
	return c.job.rescrapePhase.Rescrape(ctx, inputs, cmd)
}

func (c *jobController) FinalizeRescrapes(batchID string) {
	c.job.teardownMu.Lock()
	pending := c.job.pendingPosterTeardowns[batchID]
	delete(c.job.pendingPosterTeardowns, batchID)
	c.job.teardownMu.Unlock()
	for _, fn := range pending {
		fn()
	}
}

func (c *jobController) Wait() error {
	c.job.lifecycle.mu.RLock()
	pd := c.job.lifecycle.phaseDone
	done := c.job.lifecycle.done
	c.job.lifecycle.mu.RUnlock()
	if pd != nil {
		<-pd
	} else {
		<-done
	}
	c.job.lifecycle.mu.RLock()
	status := c.job.lifecycle.Status
	c.job.lifecycle.mu.RUnlock()

	switch status {
	case models.JobStatusFailed:
		return fmt.Errorf("job %s failed", c.job.ID.String())
	case models.JobStatusCancelled:
		return fmt.Errorf("job %s cancelled", c.job.ID.String())
	default:
		return nil
	}
}

type startClaim struct {
	phaseDone       chan struct{}
	applyGeneration uint64
	prevCompletedAt *time.Time
	prevDone        chan struct{}
	prevPhaseDone   chan struct{}
}

func (c *jobController) markStarted(expectedFrom models.JobStatus, phase JobPhase, cancelFunc context.CancelFunc, expectedApplyGeneration ...*uint64) (chan struct{}, uint64, error) {
	var gen *uint64
	if len(expectedApplyGeneration) > 0 {
		gen = expectedApplyGeneration[0]
	}
	claim, err := c.markStartedWithFences(expectedFrom, phase, cancelFunc, gen, nil)
	if err != nil {
		return nil, 0, err
	}
	return claim.phaseDone, claim.applyGeneration, nil
}

func (c *jobController) markStartedWithFences(
	expectedFrom models.JobStatus,
	phase JobPhase,
	cancelFunc context.CancelFunc,
	expectedApplyGeneration *uint64,
	expectedProfileID *string,
) (startClaim, error) {
	c.job.lifecycle.mu.Lock()
	if expectedApplyGeneration != nil && *expectedApplyGeneration != c.job.lifecycle.applyGeneration {
		actual := c.job.lifecycle.applyGeneration
		c.job.lifecycle.mu.Unlock()
		return startClaim{}, fmt.Errorf("%w: expected %d but got %d", ErrApplyGenerationMismatch, *expectedApplyGeneration, actual)
	}
	if expectedProfileID != nil {
		c.job.mu.RLock()
		actualProfileID := c.job.cfg.profileID
		c.job.mu.RUnlock()
		if *expectedProfileID != actualProfileID {
			c.job.lifecycle.mu.Unlock()
			return startClaim{}, fmt.Errorf("%w: expected %q but got %q", ErrApplyProfileMismatch, *expectedProfileID, actualProfileID)
		}
	}
	if c.job.lifecycle.Status != expectedFrom {
		actual := c.job.lifecycle.Status
		c.job.lifecycle.mu.Unlock()
		return startClaim{}, fmt.Errorf("job %s: cannot start — expected status %s but got %s", c.job.ID.String(), expectedFrom, actual)
	}
	if c.job.lifecycle.cancelled {
		c.job.lifecycle.mu.Unlock()
		return startClaim{}, context.Canceled
	}
	prevCompletedAt := c.job.lifecycle.CompletedAt
	prevDone := c.job.lifecycle.done
	prevPhaseDone := c.job.lifecycle.phaseDone
	c.job.lifecycle.CancelFunc = cancelFunc
	c.job.lifecycle.Status = models.JobStatusRunning
	c.job.lifecycle.currentPhase = string(phase)
	if phase == JobPhaseApply {
		c.job.lifecycle.applyGeneration++
	}
	c.job.lifecycle.CompletedAt = nil
	c.job.lifecycle.OrganizedAt = nil
	c.job.lifecycle.done = make(chan struct{})
	c.job.lifecycle.phaseDone = make(chan struct{})
	claim := startClaim{
		phaseDone:       c.job.lifecycle.phaseDone,
		applyGeneration: c.job.lifecycle.applyGeneration,
		prevCompletedAt: prevCompletedAt,
		prevDone:        prevDone,
		prevPhaseDone:   prevPhaseDone,
	}
	c.job.lifecycle.mu.Unlock()

	c.job.mu.Lock()
	c.job.StartedAt = time.Now()
	c.job.mu.Unlock()

	return claim, nil
}

func (c *jobController) setDepsFromConfig(cfg *JobConfig) {
	if cfg == nil {
		return
	}
	c.job.mu.Lock()
	defer c.job.mu.Unlock()

	if cfg.WF != nil {
		c.job.deps.WF = cfg.WF
	}
	if cfg.Matcher != nil {
		c.job.deps.Matcher = cfg.Matcher
	}
	if cfg.BatchCfg.MaxWorkers > 0 || cfg.BatchCfg.WorkerTimeout > 0 || len(cfg.BatchCfg.ScraperPriority) > 0 {
		c.job.deps.BatchCfg = cfg.BatchCfg
	}
	if cfg.BatchFileOpRepo != nil {
		c.job.deps.BatchFileOpRepo = cfg.BatchFileOpRepo
	}
	if cfg.MovieRepo != nil {
		c.job.deps.MovieRepo = cfg.MovieRepo
		c.job.posterEditor.setMovieRepo(cfg.MovieRepo)
	}
	if cfg.PublicationFence != nil {
		c.job.deps.PublicationFence = cfg.PublicationFence
	}
	if cfg.ActressRepo != nil {
		c.job.deps.ActressRepo = cfg.ActressRepo
	}
	if cfg.HistoryRepo != nil {
		c.job.deps.HistoryRepo = cfg.HistoryRepo
	}
	if cfg.Emitter != nil {
		c.job.deps.Emitter = cfg.Emitter
	}
	if cfg.PersistFn != nil {
		c.job.deps.PersistFn = cfg.PersistFn
	}
	if cfg.PosterGen != nil {
		c.job.deps.PosterGen = cfg.PosterGen
	}
	if cfg.Logger != nil {
		c.job.deps.Logger = cfg.Logger
	}
}

func (c *jobController) buildScrapeInputs(wf workflow.WorkflowInterface, batchCfg BatchJobConfig, persistFn func() error) scrapePhaseInputs {
	c.job.mu.RLock()
	m := c.job.deps.Matcher
	pg := c.job.deps.PosterGen
	movieRepo := c.job.deps.MovieRepo
	histRepo := c.job.deps.HistoryRepo
	c.job.mu.RUnlock()

	c.job.batchJobEventSource.mu.RLock()
	keepOpen := c.job.keepBroadcasterOpen
	broadcaster := c.job.eventBroadcaster
	c.job.batchJobEventSource.mu.RUnlock()

	fileMatchInfo := c.job.results.CloneFileMatchInfo()

	inputs := scrapePhaseInputs{
		JobID:               c.job.ID,
		Concurrency:         newConcurrencyConfig(batchCfg.MaxWorkers, batchCfg.WorkerTimeout, defaultMaxWorkers, defaultWorkerTimeout),
		WF:                  wf,
		PosterGen:           pg,
		KeepBroadcasterOpen: keepOpen,
		Broadcaster:         broadcaster,
		Updater:             c.job.results,
		Lifecycle:           c.job.lifecycle,
		persister:           persistFunc(persistFn),
		FileMatchInfo:       fileMatchInfo,
		MovieRepo:           movieRepo,
		HistoryRepo:         histRepo,
	}
	if m != nil {
		inputs.Matcher = m
	}
	return inputs
}

func (c *jobController) buildApplyInputs(wf workflow.WorkflowInterface, batchCfg BatchJobConfig, cfg ApplyPhaseConfig, persistFn func() error) applyPhaseInputs {
	c.job.batchJobEventSource.mu.RLock()
	broadcaster := c.job.eventBroadcaster
	c.job.batchJobEventSource.mu.RUnlock()

	snap := c.job.GetStatus()

	c.job.mu.RLock()
	upd := c.job.cfg.update
	opMode := string(c.job.cfg.operationMode)
	histRepo := c.job.deps.HistoryRepo
	emitter := c.job.deps.Emitter
	movieRepo := c.job.deps.MovieRepo
	publicationFence := c.job.deps.PublicationFence
	c.job.mu.RUnlock()
	if opMode == "" {
		opMode = "organize"
	}

	return applyPhaseInputs{
		RecordApplyRetryFailure:  c.job.recordApplyRetryFailure,
		ApplyRetryFailurePending: c.job.applyRetryFailurePending,
		JobID:                    c.job.ID,
		Family:                   c.job.posterEditor.family(),
		Concurrency:              newConcurrencyConfig(batchCfg.MaxWorkers, batchCfg.WorkerTimeout, 1, defaultWorkerTimeout),
		NFOEnabled:               batchCfg.NFOEnabled,
		PosterDisabled:           batchCfg.PosterDisabled,
		WF:                       wf,
		Results:                  snap.Results,
		Provenance:               snap.Provenance,
		Excluded:                 snap.Excluded,
		Destination:              cfg.Destination,
		Update:                   upd,
		HistoryRepo:              histRepo,
		Emitter:                  emitter,
		MovieRepo:                movieRepo,
		PublicationFence:         publicationFence,
		CollisionRepo:            c.job.deps.CollisionRepo,
		OperationMode:            opMode,
		OrganizeSkipped:          cfg.OrganizeOptions.Skip,
		Broadcaster:              broadcaster,
		Updater:                  c.job.results,
		Lifecycle:                c.job.lifecycle,
		persister:                persistFunc(persistFn),
	}
}

func (c *jobController) buildRescrapeInputs(wf workflow.WorkflowInterface, batchCfg BatchJobConfig) rescrapePhaseInputs {
	c.job.mu.RLock()
	pg := c.job.deps.PosterGen
	pfn := c.job.deps.PersistFn
	tempDir := c.job.cfg.tempDir
	movieRepo := c.job.deps.MovieRepo
	histRepo := c.job.deps.HistoryRepo
	c.job.mu.RUnlock()

	return rescrapePhaseInputs{
		JobID:       c.job.ID,
		Concurrency: newConcurrencyConfig(batchCfg.MaxWorkers, batchCfg.WorkerTimeout, defaultMaxWorkers, defaultWorkerTimeout),
		WF:          wf,
		PosterGen:   pg,
		MovieRepo:   movieRepo,
		HistoryRepo: histRepo,
		ResultMap:   c.job.results,
		Family:      c.job.posterEditor.family(),
		Lifecycle:   c.job.lifecycle,
		persister:   persistFunc(pfn),
		Fs:          c.job.fs,
		TempDir:     tempDir,
		FsCaseCache: c.job.fsCaseCache,
	}
}

func (c *jobController) resolveWF() workflow.WorkflowInterface {
	c.job.mu.RLock()
	wf := c.job.deps.WF
	c.job.mu.RUnlock()
	return wf
}

func (c *jobController) resolveBatchCfg() BatchJobConfig {
	c.job.mu.RLock()
	cfg := c.job.deps.BatchCfg
	c.job.mu.RUnlock()
	return cfg
}

func (c *jobController) SetWorkflow(wf workflow.WorkflowInterface) {
	c.job.mu.Lock()
	c.job.deps.WF = wf
	c.job.mu.Unlock()
}

func (c *jobController) SetBatchCfg(cfg BatchJobConfig) {
	c.job.mu.Lock()
	c.job.deps.BatchCfg = cfg
	c.job.mu.Unlock()
}

func (c *jobController) SetJobStatus(status models.JobStatus) {
	c.job.lifecycle.mu.Lock()
	c.job.lifecycle.Status = status
	switch status {
	case models.JobStatusRunning:
		c.job.lifecycle.OrganizedAt = nil
		c.job.lifecycle.RevertedAt = nil
	case models.JobStatusCompleted:
		c.job.lifecycle.CompletedAt = nowTimePtr()
	case models.JobStatusOrganized:
		c.job.lifecycle.OrganizedAt = nowTimePtr()
	case models.JobStatusReverted:
		c.job.lifecycle.RevertedAt = nowTimePtr()
	}
	c.job.lifecycle.mu.Unlock()

	if status == models.JobStatusRunning {
		c.job.mu.Lock()
		c.job.StartedAt = time.Now()
		c.job.mu.Unlock()
	}
}

func (c *jobController) SetOperationModeOverride(mode operationmode.OperationMode) error {
	if mode != "" && !mode.IsValid() {
		return fmt.Errorf("SetOperationModeOverride: invalid operation mode %q", mode)
	}
	if mode == "" {
		mode = operationmode.OperationModeOrganize
	}
	c.job.mu.Lock()
	c.job.cfg.operationMode = mode
	c.job.mu.Unlock()
	return nil
}

func (c *jobController) SetProfileID(profileID string) error {
	release, err := c.job.admission.AdmitShared()
	if err != nil {
		return err
	}
	defer release()

	c.job.profileMu.Lock()
	defer c.job.profileMu.Unlock()

	c.job.lifecycle.mu.Lock()
	switch c.job.lifecycle.Status {
	case models.JobStatusRunning, models.JobStatusOrganized, models.JobStatusReverted:
		status := c.job.lifecycle.Status
		c.job.lifecycle.mu.Unlock()
		return fmt.Errorf("%w: job %s is %s", ErrProfileUpdateNotAllowed, c.job.ID.String(), status)
	}
	if c.job.lifecycle.deleted {
		c.job.lifecycle.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrJobGone, c.job.ID.String())
	}
	c.job.mu.Lock()
	prevProfileID := c.job.cfg.profileID
	c.job.cfg.profileID = profileID
	persistFn := c.job.deps.PersistFn
	c.job.mu.Unlock()
	c.job.lifecycle.mu.Unlock()

	if persistFn != nil {
		if err := persistFn(); err != nil {
			c.job.mu.Lock()
			c.job.cfg.profileID = prevProfileID
			c.job.mu.Unlock()
			return fmt.Errorf("persist profile_id for job %s: %w", c.job.ID.String(), err)
		}
	}
	return nil
}

func (c *jobController) SetPersistError(msg string) {
	c.job.mu.Lock()
	defer c.job.mu.Unlock()
	c.job.persistError = msg
}

// Controller returns the PhaseController for this job.
func (job *BatchJob) Controller() PhaseController {
	return job.controller
}
