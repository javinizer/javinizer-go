package worker

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
)

// BatchJobDeps groups infrastructure dependencies for phase orchestration and persistence.
// All fields are optional; StartScrape/StartApply require WF and BatchCfg.
type BatchJobDeps struct {
	WF               workflow.WorkflowInterface                     // Workflow seam for Scrape/Apply calls
	Matcher          matcher.MatcherInterface                       // JAV ID extraction from filenames
	PosterGen        poster.PosterGenerator                         // Poster generation for scraped movies
	BatchCfg         BatchJobConfig                                 // Narrow config fields (replaces *config.Config)
	BatchFileOpRepo  database.BatchFileOperationRepositoryInterface // Batch file operations repository
	MovieRepo        database.MovieRepositoryInterface              // Movie persistence for batch editing
	PublicationFence database.ApplyPublicationFencer
	ActressRepo      database.ActressRepositoryInterface         // Actress persistence for explicit review-page edits
	HistoryRepo      database.HistoryRepositoryInterface         // History repository
	CollisionRepo    database.CreditCollisionRepositoryInterface // Collision gate for organize
	Emitter          eventlog.EventEmitter                       // Event emission for audit trail
	PersistFn        func() error                                // Callback to persist job state to database; phases log-and-continue on error, phase starts fail closed on marker-persist error
	Logger           logging.Logger                              // Structured logger seam; defaults to GlobalLogger() when nil
}

// NewBatchJobDeps constructs BatchJobDeps with its core dependencies.
func NewBatchJobDeps(wf workflow.WorkflowInterface, m matcher.MatcherInterface, posterGen poster.PosterGenerator, batchCfg BatchJobConfig) BatchJobDeps {
	return BatchJobDeps{
		WF:        wf,
		Matcher:   m,
		PosterGen: posterGen,
		BatchCfg:  batchCfg,
	}
}

// JobConfig provides creation-time defaults and dependencies for a BatchJob.
// ApplyPhaseConfig overrides Destination, OperationModeOverride, and Update at apply time.
type JobConfig struct {
	ID                    string // Pre-generated job ID (if empty, UUID is auto-generated)
	ProfileID             string
	Destination           string                      // Target directory for organized files
	OperationModeOverride operationmode.OperationMode // Resolved operation mode
	Update                *bool                       // Update mode: nil = unchanged
	ApplyPlan             *applyplan.Plan             // Canonical proposed apply intent; nil for legacy jobs
	BatchJobDeps
}

type jobConfig struct {
	destination   string // Target directory for organized files
	tempDir       string // Temp directory for poster paths
	profileID     string
	operationMode operationmode.OperationMode // Resolved operation mode (set at API boundary)
	update        bool                        // Update mode (in-place, no file organization)
	applyPlan     *applyplan.Plan             // Canonical proposed apply intent; nil for legacy jobs
}

// BatchJob holds batch job state and delegates orchestration to sub-controllers.
type BatchJob struct {
	applyRetryFailures map[string]jobpersist.ApplyRetryFailure // protected by mu; never changes result revisions
	ID                 models.JobID                            `json:"id"`
	mu                 sync.RWMutex                            `json:"-"`
	lifecycle          *JobLifecycle                           `json:"-"` // Lifecycle state: status, timestamps, Done channel
	results            resultstore.Store                       `json:"-"` // Result state: Results map, progress counters, files (sole result-state seam)

	// Retained on BatchJob (not mutex-protected state groups)
	StartedAt          time.Time `json:"started_at"`
	pruneVersion       uint64
	envelopeGeneration uint64
	persistFlight      *jobPersistFlight `json:"-"`

	// Configuration — set from ApplyPhaseConfig at StartApply or from DB during reconstruction.
	// External callers cannot mutate these; configuration flows through StartApply(ctx, ApplyPhaseConfig).
	cfg                 jobConfig                // Job config: destination, tempDir, operationMode, update
	persistError        string                   // Output field written by persistToDatabase, read via GetPersistError()
	templateEngine      template.EngineInterface `json:"-"` // Shared template engine (safe for concurrent use)
	batchJobEventSource `json:"-"`               // Event streaming (embedded: Subscribe, SendJobEvent, CloseEventBroadcaster)
	fs                  afero.Fs                 `json:"-"` // Filesystem for poster cleanup (nil = OS fs)

	// Infrastructure dependencies (set via JobConfig, not persisted)
	deps BatchJobDeps `json:"-"`

	// Sub-orchestrators (delegated from jobController methods)
	rescrapePhase RescrapePhase  `json:"-"` // Rescrape phase sub-orchestrator
	scrapePhase   *ScrapePhase   `json:"-"` // Scrape phase sub-orchestrator
	applyPhase    ApplyPhase     `json:"-"` // Apply phase sub-orchestrator
	posterEditor  *PosterEditor  `json:"-"` // Poster mutation delegation (extracted from BatchJob)
	controller    *jobController `json:"-"` // Phase-launch orchestration (DEEP-1: owns StartScrape/StartApply/Rescrape)

	fsCaseCache *fscase.FSCaseCache `json:"-"` // Per-job filesystem case-sensitivity cache

	editLocks              *keyedMutexRegistry `json:"-"`
	admission              *admissionBarrier   `json:"-"`
	profileMu              sync.Mutex          `json:"-"`
	teardownMu             sync.Mutex          `json:"-"`
	pendingPosterTeardowns map[string][]func() `json:"-"`
}

// newBatchJob creates a BatchJob without a JobStore (used by JobStore.createJob).
func newBatchJob(files []string, jobCfg ...*JobConfig) *BatchJob {
	job := &BatchJob{
		ID: models.NewJobID(),
		lifecycle: &JobLifecycle{
			Status: models.JobStatusPending,
			done:   make(chan struct{}),
		},
		results:             resultstore.New(len(files), files),
		StartedAt:           time.Now(),
		persistFlight:       newJobPersistFlight(),
		batchJobEventSource: newBatchJobEventSource(),
		rescrapePhase:       NewRescrapePhase(),
		scrapePhase:         NewScrapePhase(),
		applyPhase:          NewApplyPhase(),
		fsCaseCache:         fscase.NewFSCaseCache(nil),
	}

	wireJobDeps(job, nil, nil, nil, nil)

	if len(jobCfg) > 0 && jobCfg[0] != nil {
		cfg := jobCfg[0]
		if cfg.ID != "" {
			job.ID = models.MustJobID(cfg.ID)
		}
		if cfg.ProfileID != "" {
			job.cfg.profileID = cfg.ProfileID
		}
		if cfg.Destination != "" {
			job.cfg.destination = cfg.Destination
		}
		if cfg.OperationModeOverride != "" {
			job.cfg.operationMode = cfg.OperationModeOverride
		}
		if cfg.Update != nil {
			job.cfg.update = *cfg.Update
		}
		job.cfg.applyPlan = applyplan.Clone(cfg.ApplyPlan)
		job.controller.setDepsFromConfig(cfg)
	}

	return job
}

func isJobTransitioned(status models.JobStatus) bool {
	// Completed and Organized remain valid rescrape sources; Running and terminal
	// failure/cancel/revert states read as transitioned (gone) to CompleteRescrape.
	return status == models.JobStatusRunning ||
		status == models.JobStatusFailed ||
		status == models.JobStatusCancelled ||
		status == models.JobStatusReverted
}

func (job *BatchJob) attachLifecycleCallback() {
	job.lifecycle.markCompletedFn = func() {
		// ForceCompleteProgress recalculates progress and, if below 100%, sets it
		// to 100%. The cross-boundary recalculation that previously reached
		// directly into results.mu is now mediated by the Store interface.
		job.results.ForceCompleteProgress()
	}
	job.results.SetGoneChecker(func() bool {
		job.lifecycle.mu.RLock()
		defer job.lifecycle.mu.RUnlock()
		return job.lifecycle.deleted || isJobTransitioned(job.lifecycle.Status)
	})
}

// batchJobSnapshot is a consistent point-in-time view of all BatchJob state.
// the shared base eliminates the field-fan-out across GetStatus,
// snapshotForPersist — adding a new field changes
// batchJobBase + batchJobSnapshot, not three separate methods.
type batchJobSnapshot struct {
	applyRetryFailures map[string]jobpersist.ApplyRetryFailure
	batchJobBase

	pruneVersion       uint64
	envelopeGeneration uint64
	results            map[string]*resultstore.MovieResult
	provenance         map[string]*resultstore.ProvenanceData
	resultIndex        map[string]string // ResultID → FilePath
}

// snapshotFull reads lifecycle, results, and job state under their own locks
// (intentionally not held simultaneously across Store.SnapshotForStatus).
func (job *BatchJob) snapshotFull() batchJobSnapshot {
	job.lifecycle.mu.RLock()
	lcSnap := job.lifecycle.statusSnapshotLocked()
	job.lifecycle.mu.RUnlock()

	resultSnap, progressSnap := job.results.SnapshotForStatus()

	job.mu.RLock()
	defer job.mu.RUnlock()

	return batchJobSnapshot{
		applyRetryFailures: maps.Clone(job.applyRetryFailures),
		pruneVersion:       job.pruneVersion,
		envelopeGeneration: job.envelopeGeneration,
		batchJobBase: batchJobBase{
			ID:                    job.ID,
			Status:                lcSnap.Status,
			TotalFiles:            progressSnap.TotalFiles,
			Completed:             progressSnap.Completed,
			Failed:                progressSnap.Failed,
			Excluded:              resultSnap.Excluded,
			Files:                 resultSnap.Files,
			FileMatchInfo:         resultSnap.FileMatchInfo,
			Progress:              progressSnap.Progress,
			Destination:           job.cfg.destination,
			TempDir:               job.cfg.tempDir,
			ProfileID:             job.cfg.profileID,
			StartedAt:             job.StartedAt,
			CompletedAt:           lcSnap.CompletedAt,
			OrganizedAt:           lcSnap.OrganizedAt,
			RevertedAt:            lcSnap.RevertedAt,
			OperationModeOverride: job.cfg.operationMode,
			Update:                job.cfg.update,
			ApplyPlan:             applyplan.Clone(job.cfg.applyPlan),
			PersistError:          job.persistError,
			IsDeleted:             lcSnap.IsDeleted,
			CurrentPhase:          lcSnap.CurrentPhase,
			ApplyGeneration:       lcSnap.ApplyGeneration,
		},
		results:     resultSnap.Results,
		provenance:  resultSnap.Provenance,
		resultIndex: resultSnap.ResultIDIndex,
	}
}

func cloneTimePtr(src *time.Time) *time.Time {
	if src == nil {
		return nil
	}
	t := *src
	return &t
}

// GetStatus returns a thread-safe snapshot of the job's current status and results.
func (job *BatchJob) GetStatus() *BatchJobStatus {
	snapshot := job.snapshotFull()
	projectApplyRetryFailures(&snapshot)
	return &BatchJobStatus{
		batchJobBase: snapshot.batchJobBase,
		Results:      snapshot.results,
		ResultIndex:  snapshot.resultIndex,
		Provenance:   snapshot.provenance,
	}
}

// GetProgressCounts returns lightweight job counters without cloning results.
func (job *BatchJob) GetProgressCounts() JobProgressCounts {
	job.mu.RLock()
	hasRetryFailures := len(job.applyRetryFailures) > 0
	job.mu.RUnlock()
	if hasRetryFailures {
		status := job.GetStatus()
		return JobProgressCounts{
			TotalFiles:      status.TotalFiles,
			Completed:       status.Completed,
			Failed:          status.Failed,
			ApplyGeneration: status.ApplyGeneration,
		}
	}
	job.lifecycle.mu.RLock()
	applyGen := job.lifecycle.applyGeneration
	job.lifecycle.mu.RUnlock()
	progressSnap := job.results.ProgressSnapshot()
	return JobProgressCounts{
		TotalFiles:      progressSnap.TotalFiles,
		Completed:       progressSnap.Completed,
		Failed:          progressSnap.Failed,
		ApplyGeneration: applyGen,
	}
}

// GetTempDir returns the job's temporary directory path.
func (job *BatchJob) GetTempDir() string {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.cfg.tempDir
}

// GetOperationModeOverride returns the operation mode override configured for the job.
func (job *BatchJob) GetOperationModeOverride() operationmode.OperationMode {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.cfg.operationMode
}

// GetDestination returns the configured destination directory for the job.
func (job *BatchJob) GetDestination() string {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.cfg.destination
}

// GetProfileID returns the profile ID associated with the job.
func (job *BatchJob) GetProfileID() string {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.cfg.profileID
}

// Results returns the job's result Store.
func (job *BatchJob) Results() resultstore.Store {
	return job.results
}

// Lifecycle returns the job's JobLifecycle.
func (job *BatchJob) Lifecycle() *JobLifecycle {
	return job.lifecycle
}

// GetID returns the job's unique identifier as a string.
func (job *BatchJob) GetID() string {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.ID.String()
}

// GetPersistError returns the current persist error message in a thread-safe manner.
func (job *BatchJob) GetPersistError() string {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return job.persistError
}

// TemplateEngine returns the job's template engine, initializing it lazily on first use.
func (job *BatchJob) TemplateEngine() template.EngineInterface {
	job.mu.RLock()
	eng := job.templateEngine
	job.mu.RUnlock()
	if eng != nil {
		return eng
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.templateEngine == nil {
		job.templateEngine = template.NewEngine()
	}
	return job.templateEngine
}

// GetJobStatus returns the current lifecycle status of the job.
func (job *BatchJob) GetJobStatus() models.JobStatus { return job.lifecycle.GetJobStatus() }

// GetCurrentPhase returns the currently active execution phase.
func (job *BatchJob) GetCurrentPhase() string { return job.lifecycle.CurrentPhase() }

// GetMovieResult returns a clone of the MovieResult for filePath.
func (job *BatchJob) GetMovieResult(filePath string) (*resultstore.MovieResult, error) {
	return job.results.GetMovieResult(filePath)
}

// GetResults returns all results currently stored in the job.
func (job *BatchJob) GetResults() []resultstore.MovieResult { return job.results.GetResults() }

// FindFilePathsForMovieID returns all file paths associated with movieID.
func (job *BatchJob) FindFilePathsForMovieID(movieID string) []string {
	return job.results.FindFilePathsForMovieID(movieID)
}

// FindMovieResultForMovieID returns the primary MovieResult for movieID.
func (job *BatchJob) FindMovieResultForMovieID(movieID string) (*resultstore.MovieResult, error) {
	return job.results.FindMovieResultForMovieID(movieID)
}

// GetMovieResultsForMovieID returns all MovieResults matching movieID.
func (job *BatchJob) GetMovieResultsForMovieID(movieID string) []*resultstore.MovieResult {
	return job.results.GetMovieResultsForMovieID(movieID)
}

// GetFileMatchInfosForMovieID returns all FileMatchInfos matching movieID.
func (job *BatchJob) GetFileMatchInfosForMovieID(movieID string) []models.FileMatchInfo {
	return job.results.GetFileMatchInfosForMovieID(movieID)
}

// GetFileResultByResultID returns the MovieResult and file path for resultID.
func (job *BatchJob) GetFileResultByResultID(resultID string) (*resultstore.MovieResult, string, bool) {
	return job.results.GetFileResultByResultID(resultID)
}

// GetProvenance returns a clone of provenance metadata for filePath.
func (job *BatchJob) GetProvenance(filePath string) *resultstore.ProvenanceData {
	return job.results.GetProvenance(filePath)
}

// StartScrape begins the scrape phase for files.
func (job *BatchJob) StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error {
	return job.controller.StartScrape(ctx, files, cfg)
}

// StartApply begins the apply phase.
func (job *BatchJob) StartApply(ctx context.Context, cfg ApplyPhaseConfig) error {
	return job.controller.StartApply(ctx, cfg)
}

// Wait blocks until the running phase settles.
func (job *BatchJob) Wait() error { return job.controller.Wait() }

// Rescrape re-scrapes a single movie within the job.
func (job *BatchJob) Rescrape(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error) {
	return job.controller.Rescrape(ctx, cmd)
}

// RescrapeDeferred re-scrapes one movie and queues any parked-poster teardown under batchID until FinalizeRescrapes.
func (job *BatchJob) RescrapeDeferred(ctx context.Context, batchID string, cmd RescrapeCmd) (*RescrapeResult, error) {
	return job.controller.RescrapeDeferred(ctx, batchID, cmd)
}

// FinalizeRescrapes drains queued parked-poster teardowns for batchID after durable envelope persistence.
func (job *BatchJob) FinalizeRescrapes(batchID string) {
	job.controller.FinalizeRescrapes(batchID)
}

// SetWorkflow sets the workflow dependency on the job.
func (job *BatchJob) SetWorkflow(wf workflow.WorkflowInterface) { job.controller.SetWorkflow(wf) }

// SetBatchCfg sets the batch configuration on the job.
func (job *BatchJob) SetBatchCfg(cfg BatchJobConfig) { job.controller.SetBatchCfg(cfg) }

// SetJobStatus sets the job status directly.
func (job *BatchJob) SetJobStatus(status models.JobStatus) { job.controller.SetJobStatus(status) }

// SetOperationModeOverride sets the operation mode override for the job.
func (job *BatchJob) SetOperationModeOverride(mode operationmode.OperationMode) error {
	return job.controller.SetOperationModeOverride(mode)
}

// SetProfileID sets the profile ID for the job.
func (job *BatchJob) SetProfileID(profileID string) error {
	return job.controller.SetProfileID(profileID)
}

// SetPersistError sets the persist error message on the job.
func (job *BatchJob) SetPersistError(msg string) { job.controller.SetPersistError(msg) }

// Cancel cancels the job lifecycle.
func (job *BatchJob) Cancel() { job.lifecycle.Cancel() }

// MarkReverted marks the job as reverted.
func (job *BatchJob) MarkReverted() { job.lifecycle.MarkReverted() }

// Done returns a channel closed when the job reaches a terminal state.
func (job *BatchJob) Done() <-chan struct{} { return job.lifecycle.Done() }

// UpdateMovie saves a whole-movie edit for filePath.
func (job *BatchJob) UpdateMovie(ctx context.Context, filePath string, movie *models.Movie) error {
	return job.posterEditor.UpdateMovieSingle(ctx, filePath, movie)
}

// UpdateMovieFamily saves a whole-movie edit for every file in the movie family.
func (job *BatchJob) UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error {
	return job.posterEditor.UpdateMovieFamily(ctx, movieID, resultID, movie, opts)
}

// UpdateMovieFamilyWithEcho saves a movie family edit and returns the post-commit revision echo.
func (job *BatchJob) UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error) {
	return job.posterEditor.UpdateMovieFamilyWithEcho(ctx, movieID, resultID, movie, opts)
}

// ExcludeFile excludes filePath and cancels the job if all files are excluded while active.
func (job *BatchJob) ExcludeFile(filePath string) { job.posterEditor.ExcludeFile(filePath) }

// ExcludeMovieFamily excludes every file of movieID.
func (job *BatchJob) ExcludeMovieFamily(ctx context.Context, movieID string) error {
	return job.posterEditor.ExcludeMovieFamily(ctx, movieID)
}

// UpdatePosterCrop updates the manual poster crop for movieID.
func (job *BatchJob) UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	return job.posterEditor.UpdatePosterCrop(movieID, croppedURL, bounds, sourceFull)
}

// UpdatePosterFromURL updates the poster from a URL for movieID.
func (job *BatchJob) UpdatePosterFromURL(ctx context.Context, movieID string, posterURL string, croppedURL string) error {
	return job.posterEditor.UpdatePosterFromURL(ctx, movieID, posterURL, croppedURL)
}

// WithMovieEditLock runs fn under the family edit lock for movieID.
func (job *BatchJob) WithMovieEditLock(movieID string, fn func(m *LockedMovieOps) error) error {
	return job.posterEditor.WithMovieEditLock(movieID, fn)
}

// ApplyFieldOverride applies a field override from source to resultID.
func (job *BatchJob) ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	result, prov, _, err := job.ApplyFieldOverrideWithRevisions(ctx, resultID, fieldKey, source)
	return result, prov, err
}

// ApplyFieldOverrideWithRevisions applies a field override and returns the family revision snapshot.
func (job *BatchJob) ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	result, _, found := job.results.GetFileResultByResultID(resultID)
	movieID := resultID
	if found && result != nil && result.FileMatchInfo.MovieID != "" {
		movieID = result.FileMatchInfo.MovieID
	}
	return job.posterEditor.ApplyFieldOverrideWithRevisions(ctx, resultID, movieID, fieldKey, source)
}

// MarkPersistedMovie records repository provenance on the live result if unchanged.
func (job *BatchJob) MarkPersistedMovie(filePath, resultID string, revision uint64) {
	job.results.MarkPersistedMovie(filePath, resultID, revision)
}
