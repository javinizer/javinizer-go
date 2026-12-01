package worker

import (
	"context"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// ApplyFileContext provides per-file context to PreApply/PostApply hooks.
type ApplyFileContext struct {
	FilePath              string
	Movie                 *models.Movie
	MovieResult           *resultstore.MovieResult
	reviewBaseline        *models.Movie
	PublicationGeneration int64
	// PersistedMovie means apply observed the row before publication, not merely a ContentID.
	PersistedMovie bool
	Match          models.FileMatchInfo
	Destination    string
}

// ApplyFileResult captures the outcome of applying to a single file.
type ApplyFileResult struct {
	Result *workflow.ApplyResult
	Err    error
}

// BatchJobConfig holds the narrow configuration fields BatchJob actually consumes
// from *config.Config. Instead of passing the full config monolith (200+ fields),
// callers provide only the 4 fields BatchJob reads during scrape and apply phases.
type BatchJobConfig struct {
	MaxWorkers      int           // cfg.Performance.MaxWorkers → pool sizing
	WorkerTimeout   time.Duration // cfg.Performance.WorkerTimeout → per-task timeout
	RequestTimeout  time.Duration // cfg.Scrapers.RequestTimeoutSeconds → overall scrape operation timeout
	ScraperPriority []string      // cfg.Scrapers.Priority → selected scrapers
	NFOEnabled      bool          // cfg.Metadata.NFO.Feature.Enabled → NFO generation toggle
	PosterDisabled  bool          // derived from !cfg.Output.Download.DownloadPoster; marker gate skips blocking when set
}

// batchJobBase holds the 19 shared snapshot fields common to both BatchJobStatus
// Embedded in both types to eliminate field duplication while
// preserving the flat JSON serialization shape (Go promotes embedded struct fields).
type batchJobBase struct {
	ID                    models.JobID                    `json:"id"`
	Status                models.JobStatus                `json:"status"`
	TotalFiles            int                             `json:"total_files"`
	Completed             int                             `json:"completed"`
	Failed                int                             `json:"failed"`
	Excluded              map[string]bool                 `json:"excluded"`
	Files                 []string                        `json:"files"`
	FileMatchInfo         map[string]models.FileMatchInfo `json:"file_match_info,omitempty"`
	Progress              float64                         `json:"progress"`
	Destination           string                          `json:"destination"`
	TempDir               string                          `json:"temp_dir"`
	ProfileID             string                          `json:"profile_id,omitempty"`
	StartedAt             time.Time                       `json:"started_at"`
	CompletedAt           *time.Time                      `json:"completed_at,omitempty"`
	OrganizedAt           *time.Time                      `json:"organized_at,omitempty"`
	RevertedAt            *time.Time                      `json:"reverted_at,omitempty"`
	OperationModeOverride operationmode.OperationMode     `json:"operation_mode_override,omitempty"`
	Update                bool                            `json:"update"`
	ApplyPlan             *applyplan.Plan                 `json:"apply_plan,omitempty"`
	PersistError          string                          `json:"persist_error,omitempty"`
	CurrentPhase          string                          `json:"current_phase,omitempty"`
	ApplyGeneration       uint64                          `json:"apply_generation"`
	IsDeleted             bool                            `json:"is_deleted"`
}

// BatchJobStatus is a read-only snapshot of BatchJob state for API consumers.
// Unlike *BatchJob, this type has no mutation methods and no internal pointers
// back to the live job. API handlers should read from this snapshot, not from
// the live *BatchJob struct.
type BatchJobStatus struct {
	batchJobBase
	Results     map[string]*resultstore.MovieResult    `json:"results"`
	ResultIndex map[string]string                      `json:"result_index,omitempty"` // ResultID → FilePath lookup
	Provenance  map[string]*resultstore.ProvenanceData `json:"provenance,omitempty"`
}

// RescrapeCmd carries everything the rescrape seam needs.
// String-accepting: the seam resolves domain types internally.
// No imports from models, scrape, organizer, nfo, or types.
//
// Infrastructure fields (Fs, TempDir, WF, PosterGen, BatchCfg) are sourced
// from the BatchJob itself, not from the command — the job already holds
// these from its construction path (JobStore.createJob or reconstructBatchJob).
// Per DEEP-6: WF/BatchCfg/PosterGen overrides have been removed from phase
// configs. API handlers must set job.deps.WF (via SetWorkflow) before calling
// phase methods on reconstructed jobs where deps.WF is nil.
type RescrapeCmd struct {
	MovieID           string   // JAV ID to rescrape
	ManualSearchInput string   // Optional manual query or URL
	SelectedScrapers  []string // Optional scraper filter
	Force             bool     // Force refresh

	// FilePath is the pre-resolved file path for the movie being rescraped.
	// when set by the caller, BatchJob.Rescrape uses it directly
	// instead of calling FindFileForMovieID internally. When empty, falls back
	// to FindFileForMovieID for backward compatibility.
	FilePath string

	// Merge controls how the freshly scraped metadata is merged into the
	// existing MovieResult before commit. Preset/ScalarStrategy/
	// ArrayStrategy are resolved at the factory boundary (via
	// workflow.ResolveSeamStrings) before being placed here.
	//
	// MergeEnabled gates whether merging is applied at all. When false (the
	// default for callers that don't supply merge options), CompleteRescrape
	// preserves the historical wholesale-replace behavior so existing
	// rescrape callers are unchanged. When true, the new scraped Movie is
	// merged into the existing one via nfo.MergeMovieMetadataWithOptions
	// before CommitResult — honoring the caller's requested merge policy
	// instead of silently dropping it.
	Merge        workflow.MergeOptions
	MergeEnabled bool
}

// RescrapeResult is everything the caller gets back from the rescrape seam.
// Contains only data the API layer needs for response translation.
type RescrapeResult struct {
	OfflineEvidence *scrapeevidence.Report  // Read-only source evidence, separate from Movie.
	Movie           *models.Movie           // Data struct — acceptable per RESEARCH §Architecture Patterns — Pattern 1 note
	FieldSources    map[string]string       // Per-field scraper attribution
	ActressSources  map[string]string       // Per-actress scraper attribution
	ScraperResults  []*models.ScraperResult // Raw per-scraper results, retained in-memory for the review source viewer
	Status          models.RescrapeStatus   // success, failed, gone, conflict
	Error           string                  // Human-readable error for "failed" status
	// TranslationWarning is the human-readable description of a partial
	// translation failure during the rescrape (empty when clean).
	TranslationWarning string
	// TranslationWarningCode is the machine-readable classification of a
	// partial translation failure during the rescrape (empty when clean).
	TranslationWarningCode string
	OrphanedMovieIDs       []string // IDs that became orphaned during rescrape cleanup
	FilePath               string   // File path that was rescraped (for provenance propagation)
	// Revision is the post-commit landing revision of the saved result,
	// captured inside the commit's keyed section (audit F-R15-1): the CAS
	// echo never reads off-key, so a racer's commit cannot be mishealed.
	Revision *uint64
	// Revisions is the family revision snapshot captured by the same keyed
	// commit, preventing a release→lookup race in API responses.
	Revisions map[string]uint64
	// PosterRecovery is non-nil ONLY on a successful op that generated parked
	// poster bytes: the trinity (backup pair, in-flight sentinel, commit token)
	// is intentionally retained past return — the caller MUST invoke Finalize
	// after the durable envelope write lands; with no finalize (or on process
	// exit), startup reconciliation arbitrates the leftovers. (codex cloud P1:
	// the in-memory commit precedes PersistJobByID, so discarding here could
	// otherwise strand new image bytes under an old durable row.)
	PosterRecovery *RescrapeRecoveryHandle
}

// RescrapeRecoveryHandle defers a successful rescrape's parked-poster
// teardown to the durable-persist boundary; callers only ever .Finalize() it.
type RescrapeRecoveryHandle struct {
	finalize func()
}

// NewRescapeRecoveryHandle binds the deferred teardown (the phase's parked
// trinity discard internally; a flag in tests).
func NewRescapeRecoveryHandle(finalize func()) *RescrapeRecoveryHandle {
	return &RescrapeRecoveryHandle{finalize: finalize}
}

// Finalize runs the deferred teardown. Safe to call at most once (nil-tolerant).
func (h *RescrapeRecoveryHandle) Finalize() {
	if h == nil || h.finalize == nil {
		return
	}
	h.finalize()
	h.finalize = nil
}

// ---------------------------------------------------------------------------
// Atomic sub-interfaces
// ---------------------------------------------------------------------------

// JobReader provides read-only access to job state.
// Consumers that only need to observe job status and results should depend
// on this narrow interface rather than the full composite.
// Per the result-store extraction: GetMovieResult/GetResults return
// resultstore.* types (MovieLookup moved to the resultstore package).
type JobReader interface {
	GetID() string
	GetProfileID() string
	GetJobStatus() models.JobStatus
	// GetCurrentPhase reports which phase ("scrape"/"apply") owns a Running
	// job, "" when idle (POSTER-WRITE-HARDENING D16 admission gate).
	GetCurrentPhase() string
	GetStatus() *BatchJobStatus
	GetMovieResult(filePath string) (*resultstore.MovieResult, error)
	GetResults() []resultstore.MovieResult
	Subscribe() JobEventSubscriber
}

// JobEditor provides mutation operations on a job's results.
// Consumers that only need to modify job results should depend on this
// narrow interface rather than the full composite.
type JobEditor interface {
	// UpdateMovie saves a whole-movie edit for the file's movie family.
	// Serialized per family through the keyed edit lock (D1); DB legs commit
	// transactionally through the EditCommitter when the store wires one (D4).
	UpdateMovie(ctx context.Context, filePath string, movie *models.Movie) error

	// UpdateMovieFamily saves a whole-movie edit for every file of movieID
	// under a SINGLE family-key acquisition — dual-key-locked when the PATCH
	// rekeys the family to movie.ID (D1). When carryCropGeometry is true and
	// the payload's poster_crop_bounds is nil (key omitted), the stored
	// geometry from the named result is re-read INSIDE the key and carried
	// onto the payload — a crop committed concurrently can never be silently
	// reverted by a stale pre-lock read.
	UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error

	// UpdateMovieFamilyWithEcho is UpdateMovieFamily PLUS the post-commit
	// revision echo captured INSIDE the keyed section (audit F-R15-1): the
	// CAS echo never reflects a racer's commit landing in the
	// release→read gap.
	UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error)

	ExcludeFile(filePath string)

	// ExcludeMovieFamily excludes every file of the family as one admitted
	// editor operation (D16: callers perform the admission gate first).
	ExcludeMovieFamily(ctx context.Context, movieID string) error

	UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error
	UpdatePosterFromURL(ctx context.Context, movieID string, posterURL string, croppedURL string) error

	// WithMovieEditLock runs fn under the family key with the cores-only
	// view (callback sees only LockedMovieOps — two cores invoked inside one
	// callback share the single acquisition; TestWithMovieEditLock_*
	// callbacks contract, D1). Used when a handler must run its own
	// pre-commit work (e.g. poster crop measure) inside the same section.
	WithMovieEditLock(movieID string, fn func(m *LockedMovieOps) error) error

	// ApplyFieldOverride cherry-picks a single field's value from the named
	// scraper source's raw results and applies it to the movie, updating
	// provenance attribution. Mirrors the original Javinizer "Replace" button.
	// Serialized under the family key (the per-result overrideMu is retired).
	// Returns the updated MovieResult and ProvenanceData (both clones).
	ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)

	// ApplyFieldOverrideWithRevisions also returns the family revision snapshot
	// captured before the keyed operation releases its lock.
	ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error)
}

// PhaseController provides phase execution and dependency-wiring operations
// on a job. Rescrape is grouped with StartScrape/StartApply/Wait
// because rescraping is re-scraping — the same execution-lifecycle concern.
// Per DEEP-1: mutation methods (SetWorkflow, SetBatchCfg, SetJobStatus,
// SetOperationModeOverride, SetPersistError) are on the controller because
// BatchJob is a pure state container — dependency mutation and lifecycle
// transitions are controller concerns, not state-container concerns.
type PhaseController interface {
	// StartScrape begins the scrape phase for the given files.
	// Returns an error if the job cannot start (e.g., missing workflow dependency).
	StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error

	// StartApply begins the apply (organize) phase.
	// Returns an error if the job cannot start (e.g., missing workflow dependency).
	StartApply(ctx context.Context, cfg ApplyPhaseConfig) error

	// Wait blocks until the running phase has fully settled (goroutine
	// returned, including deferred persistence) and returns any error.
	Wait() error

	// Rescrape re-scrapes a single movie within the job.
	Rescrape(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error)

	// SetWorkflow sets the workflow seam on the job's deps.
	// Per DEEP-1: moved from *BatchJob — dependency mutation is a controller concern.
	SetWorkflow(wf workflow.WorkflowInterface)

	// SetBatchCfg sets the batch configuration on the job's deps.
	// Per DEEP-1: moved from *BatchJob — dependency mutation is a controller concern.
	SetBatchCfg(cfg BatchJobConfig)

	// SetJobStatus sets the job status directly.
	// Per DEEP-1: moved from *BatchJob — lifecycle transitions are a controller concern.
	SetJobStatus(status models.JobStatus)

	// SetOperationModeOverride sets the operation mode for the job.
	// Per DEEP-1: moved from *BatchJob — config mutation is a controller concern.
	SetOperationModeOverride(mode operationmode.OperationMode) error

	SetProfileID(profileID string) error

	// SetPersistError sets the persist error message on the job.
	// Per DEEP-1: moved from *BatchJob — mutation is a controller concern.
	SetPersistError(msg string)
}

// JobCanceller provides lifecycle termination operations on a job.
// Consumers that only need to revert or cancel a job should depend on this
// narrow interface rather than the full composite.
type JobCanceller interface {
	Cancel()
	MarkReverted()

	// Done returns a channel that is closed when the job reaches a terminal state
	// (completed, failed, cancelled, organized, or reverted). Callers can select on
	// this to wait for a job to finish after requesting cancellation.
	Done() <-chan struct{}
}

// ---------------------------------------------------------------------------
// Handler-oriented composites
// ---------------------------------------------------------------------------

// EditableJob is the composite interface for movie editing handlers.
// returned by JobStore.GetJobForEdit for movie_edit and exclude handlers.
// movie persistence is routed through UpdateMovie, which persists
// to DB before updating in-memory state — callers no longer call MovieRepo directly.
type EditableJob interface {
	JobReader
	resultstore.MovieLookup
	JobEditor
}

// ControlledJob is the composite interface for phase execution handlers.
// returned by JobStore.GetJobForControl for rescrape, organize,
// scrape, cancel, and revert handlers.
// Per DEEP-1: PhaseController now includes SetWorkflow/SetBatchCfg/SetJobStatus/
// SetOperationModeOverride/SetPersistError (controller mutation methods that
// were previously on BatchJob).
type ControlledJob interface {
	JobReader
	resultstore.MovieLookup
	PhaseController
	JobCanceller
}

// BatchJobInterface is the unified lifecycle interface for batch jobs.
// It composes all narrow sub-interfaces (JobReader, MovieLookup, PhaseController,
// JobCanceller, JobEditor) into a single seam that batch handlers can depend on.
//
// Per DEEP-1: API batch handlers depend on this interface instead of juggling
// separate ControlledJob and EditableJob composites or reaching through *BatchJob
// directly. The interface encapsulates the full batch job lifecycle: status queries,
// phase execution, movie editing, rescrape, and cancellation.
// PhaseController now includes the mutation methods that were previously on
// BatchJob (SetWorkflow, SetBatchCfg, SetJobStatus, etc.).
//
// JobStore.CreateJob returns this interface, and JobStore.GetBatchJob retrieves
// an existing job as this interface. Handlers that only need a narrow view (e.g.,
// read-only status, edit-only access) should use the appropriate sub-composite
// (ControlledJob, EditableJob) via GetJobForControl/GetJobForEdit instead.
type BatchJobInterface interface {
	JobReader
	resultstore.MovieLookup
	PhaseController
	JobCanceller
	JobEditor
}

// newStandaloneJobFromBatchJob creates a StandaloneJob from a *BatchJob.
// This is a package-internal helper for tests and the factory that need to
// construct a StandaloneJob from a concrete *BatchJob.
func newStandaloneJobFromBatchJob(job *BatchJob) StandaloneJob {
	a := buildAdapters(job)
	batchCfg := job.controller.resolveBatchCfg()

	controlledJob := &controlledJobAdapter{
		JobReader:       a.reader,
		MovieLookup:     a.movieLookup,
		PhaseController: a.phaseController,
		JobCanceller:    a.canceller,
	}
	runner := NewJobRunner(controlledJob, batchCfg)

	return &standaloneJobAdapter{
		ControlledJob:      controlledJob,
		runner:             runner,
		keepOpenFn:         job.SetKeepOpen,
		closeBroadcasterFn: job.CloseEventBroadcaster,
	}
}

// StandaloneJob is the composite interface for CLI/TUI usage where no
// JobStore persistence is needed. It extends ControlledJob with the
// CLI-specific methods SetRunOptions and Run.
// Per DEEP-2: callers of CreateStandaloneJob use this interface instead of
// *BatchJob directly, eliminating the need for passthrough methods on BatchJob.
// Per DEEP-1: Run/SetRunOptions are on JobRunner, not on BatchJob.
type StandaloneJob interface {
	ControlledJob

	// SetRunOptions configures the scrape and apply phase options for Run().
	SetRunOptions(scrapeCfg ScrapePhaseConfig, applyCfg ApplyPhaseConfig)

	SetApplyPhaseRuntime(wf workflow.WorkflowInterface, batchCfg BatchJobConfig)

	// Run executes the configured scrape and apply phases.
	Run(ctx context.Context) error
}

// ---------------------------------------------------------------------------
// Adapter structs
// ---------------------------------------------------------------------------

// jobReaderImpl satisfies JobReader by composing closures and extracted types.
// No single extracted type satisfies JobReader — GetID reads from BatchJob,
// GetStatus requires a 3-lock snapshot, and Subscribe reads from eventBroadcaster.
// this struct does NOT embed *BatchJob.
type jobReaderImpl struct {
	id          string
	profileIDFn func() string
	lifecycle   *JobLifecycle
	results     resultstore.Store
	snapshotFn  func() *BatchJobStatus           // closure from BatchJob
	subscribeFn func() JobEventSubscriber        // closure from BatchJob
	resultsFn   func() []resultstore.MovieResult // closure from ResultTracker.GetResults
}

func (jr *jobReaderImpl) GetID() string { return jr.id }
func (jr *jobReaderImpl) GetProfileID() string {
	if jr.profileIDFn != nil {
		return jr.profileIDFn()
	}
	return ""
}
func (jr *jobReaderImpl) GetJobStatus() models.JobStatus { return jr.lifecycle.GetJobStatus() }
func (jr *jobReaderImpl) GetCurrentPhase() string        { return jr.lifecycle.CurrentPhase() }
func (jr *jobReaderImpl) GetStatus() *BatchJobStatus     { return jr.snapshotFn() }
func (jr *jobReaderImpl) GetMovieResult(filePath string) (*resultstore.MovieResult, error) {
	return jr.results.GetMovieResult(filePath)
}
func (jr *jobReaderImpl) GetResults() []resultstore.MovieResult { return jr.resultsFn() }
func (jr *jobReaderImpl) Subscribe() JobEventSubscriber         { return jr.subscribeFn() }

// jobEditorImpl satisfies JobEditor by composing a resultstore.Store,
// JobLifecycle, and PosterEditor. ExcludeFile crosses the results/lifecycle
// boundary — it cannot delegate to any single embedded type.
// Per the result-store extraction: the former updater/accessor/tracker fields
// are consolidated into a single resultstore.Store (Store covers ResultUpdater,
// ResultMapAccessor, and MovieLookup).
// poster DB persistence is handled by PosterEditor, not by this adapter.
type jobEditorImpl struct {
	store        resultstore.Store
	lifecycle    *JobLifecycle
	posterEditor *PosterEditor
	movieRepo    database.MovieRepositoryInterface
	actressRepo  database.ActressRepositoryInterface
	editorOnce   sync.Once // guards lazy default-editor construction (race-safe)
}

// UpdateMovie applies the whole-movie save to the TARGET file only, but
// serialized under the family's keyed edit lock so it can never interleave
// with a parallel family op on the same movie (D1). DB legs (movie upsert
// before actress renames) commit transactionally when the store wires the
// EditCommitter seam (D4); failures roll ALL back including the envelope.
//
// Prefer UpdateMovieFamily from handlers that hold a movieID: one
// acquisition across all parts.
func (je *jobEditorImpl) UpdateMovie(ctx context.Context, filePath string, movie *models.Movie) error {
	return je.editor().UpdateMovieSingle(ctx, filePath, movie)
}

// UpdateMovieFamily applies the save to EVERY file of the movie family under
// one acquisition of the family key (D1).
func (je *jobEditorImpl) UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error {
	return je.editor().UpdateMovieFamily(ctx, movieID, resultID, movie, opts)
}

// UpdateMovieFamilyWithEcho forwards the in-key echo variant (audit F-R15-1).
func (je *jobEditorImpl) UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error) {
	return je.editor().UpdateMovieFamilyWithEcho(ctx, movieID, resultID, movie, opts)
}

// ExcludeFile marks a file as excluded from the job and, if all files are excluded,
// cancels the job. Cancel() is safe to call even if the job has already transitioned
// to a terminal state (Completed, Cancelled, Failed), because cancelAndMarkCancelled
// has a cancelled bool guard that makes it a no-op on repeated or post-terminal calls.
func (je *jobEditorImpl) ExcludeFile(filePath string) {
	je.store.MarkExcluded(filePath)

	je.lifecycle.mu.RLock()
	status := je.lifecycle.Status
	je.lifecycle.mu.RUnlock()

	// Only cancel a job still in flight (Pending/Running). A job that already
	// reached a terminal success state (Completed/Organized) must not be
	// clobbered by Cancel when its last file is excluded. This mirrors the
	// explicit Pending/Running guard in BatchJob.ExcludeFile (batch_job.go) —
	// do NOT reuse isJobTransitioned here, whose gone-check semantics exclude
	// Organized and would let an Organized job be cancelled.
	if je.store.IsAllExcluded() &&
		(status == models.JobStatusPending || status == models.JobStatusRunning) {
		je.lifecycle.Cancel()
		return
	}
}

func (je *jobEditorImpl) UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error {
	return je.editor().UpdatePosterCrop(movieID, croppedURL, bounds, sourceFull)
}

func (je *jobEditorImpl) UpdatePosterFromURL(ctx context.Context, movieID string, posterURL string, croppedURL string) error {
	return je.editor().UpdatePosterFromURL(ctx, movieID, posterURL, croppedURL)
}

// editor returns a non-nil PosterEditor — tests constructing jobEditorImpl
// by hand (without the batch job wiring) must not segfault on a nil
// posterEditor. The zero-deps editor still serializes edits correctly.
func (je *jobEditorImpl) editor() *PosterEditor {
	je.editorOnce.Do(func() {
		if je.posterEditor == nil {
			pe := NewPosterEditor(je.store, je.store, je.movieRepo)
			pe.attachEnv(&posterEditEnv{lifecycle: je.lifecycle, actressRepo: je.actressRepo})
			je.posterEditor = pe
		}
	})
	return je.posterEditor
}

// ApplyFieldOverride applies one field cherry-pick under the family's
// keyed edit lock — the retired per-resultID mutex could not serialize
// against a concurrent PATCH on a sibling part sharing the movie row (D1).
// Semantics mirror the original Javinizer "Replace" button.
//
//	$cache:findData[$cache:index].Data.($prop.Name) = $prop.Value
//	$cache:findData[$cache:index].Selected.($prop.Name) = $source
func (je *jobEditorImpl) ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
	result, prov, _, err := je.ApplyFieldOverrideWithRevisions(ctx, resultID, fieldKey, source)
	return result, prov, err
}

func (je *jobEditorImpl) ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
	result, _, found := je.store.GetFileResultByResultID(resultID)
	movieID := resultID
	if found && result != nil && result.FileMatchInfo.MovieID != "" {
		movieID = result.FileMatchInfo.MovieID
	}
	return je.editor().ApplyFieldOverrideWithRevisions(ctx, resultID, movieID, fieldKey, source)
}

// ExcludeMovieFamily excludes every part of the movie family as ONE admitted
// editor operation: keyed lock, envelope flip committed alongside the
// exclusion state, then the legacy all-excluded auto-cancel.
func (je *jobEditorImpl) ExcludeMovieFamily(ctx context.Context, movieID string) error {
	return je.editor().ExcludeMovieFamily(ctx, movieID)
}

// WithMovieEditLock exposes the keyed section for handler-composed ops (crop
// measure + commit under one key; D1 handler flow).
func (je *jobEditorImpl) WithMovieEditLock(movieID string, fn func(m *LockedMovieOps) error) error {
	return je.editor().WithMovieEditLock(movieID, fn)
}

// editableJobAdapter satisfies EditableJob by composing jobReaderImpl,
// resultstore.MovieLookup, and jobEditorImpl. genuinely decomposed —
// no *BatchJob embedding.
type editableJobAdapter struct {
	JobReader
	resultstore.MovieLookup
	JobEditor
}

// phaseControllerImpl satisfies PhaseController using closures from BatchJob.
// replaces *BatchJob embedding in controlledJobAdapter,
// eliminating the direct dependency on *BatchJob for the control path.
type phaseControllerImpl struct {
	startScrape      func(ctx context.Context, files []string, cfg ScrapePhaseConfig) error
	startApply       func(ctx context.Context, cfg ApplyPhaseConfig) error
	wait             func() error
	rescrape         func(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error)
	setWorkflow      func(wf workflow.WorkflowInterface)
	setBatchCfg      func(cfg BatchJobConfig)
	setJobStatus     func(status models.JobStatus)
	setOperationMode func(mode operationmode.OperationMode) error
	setProfileID     func(profileID string) error
	setPersistError  func(msg string)
}

func (pc *phaseControllerImpl) StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error {
	return pc.startScrape(ctx, files, cfg)
}
func (pc *phaseControllerImpl) StartApply(ctx context.Context, cfg ApplyPhaseConfig) error {
	return pc.startApply(ctx, cfg)
}
func (pc *phaseControllerImpl) Wait() error { return pc.wait() }
func (pc *phaseControllerImpl) Rescrape(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error) {
	return pc.rescrape(ctx, cmd)
}
func (pc *phaseControllerImpl) SetWorkflow(wf workflow.WorkflowInterface) { pc.setWorkflow(wf) }
func (pc *phaseControllerImpl) SetBatchCfg(cfg BatchJobConfig)            { pc.setBatchCfg(cfg) }
func (pc *phaseControllerImpl) SetJobStatus(status models.JobStatus)      { pc.setJobStatus(status) }
func (pc *phaseControllerImpl) SetOperationModeOverride(mode operationmode.OperationMode) error {
	return pc.setOperationMode(mode)
}
func (pc *phaseControllerImpl) SetProfileID(profileID string) error {
	return pc.setProfileID(profileID)
}
func (pc *phaseControllerImpl) SetPersistError(msg string) { pc.setPersistError(msg) }

// controlledJobAdapter satisfies ControlledJob by composing jobReaderImpl,
// resultstore.MovieLookup, phaseControllerImpl, and JobLifecycle.
// fully decomposed — no *BatchJob embedding.
// Per DEEP-1: PhaseController now includes SetWorkflow/SetBatchCfg/SetJobStatus/etc.
type controlledJobAdapter struct {
	JobReader
	resultstore.MovieLookup
	PhaseController
	JobCanceller
}

// batchJobAdapter satisfies BatchJobInterface by composing all five narrow
// sub-interfaces. Per DEEP-1: this is the unified adapter
// returned by JobStore.CreateJob and JobStore.GetBatchJob, giving API handlers a
// single seam for the full batch job lifecycle.
// Per DEEP-1: PhaseController now includes mutation methods (SetWorkflow,
// SetBatchCfg, SetJobStatus, etc.) that were previously on BatchJob.
type batchJobAdapter struct {
	results resultstore.Store
	JobReader
	resultstore.MovieLookup
	PhaseController
	JobCanceller
	JobEditor
}

// MarkPersistedMovie records a successful repository read on the unchanged live result.
func (a *batchJobAdapter) MarkPersistedMovie(filePath, resultID string, revision uint64) {
	if marker, ok := a.results.(interface{ MarkPersistedMovie(string, string, uint64) }); ok {
		marker.MarkPersistedMovie(filePath, resultID, revision)
	}
}

// standaloneJobAdapter satisfies StandaloneJob by composing ControlledJob
// with a *JobRunner for CLI-specific methods (SetRunOptions, Run).
// Per DEEP-1: holds a *JobRunner directly instead of closing over *BatchJob methods.
// Run/SetRunOptions orchestration belongs on JobRunner, not on the state container.
// The adapter also manages the event broadcaster lifecycle (SetKeepOpen before
// Run, CloseEventBroadcaster after).
// Per N-7: validateWFFn removed — jobController.StartScrape/StartApply already
// validate resolveWF(), making the pre-Run validation redundant on the happy path.
type standaloneJobAdapter struct {
	ControlledJob
	runner             *JobRunner
	keepOpenFn         func(bool) // SetKeepOpen on the underlying BatchJob's event source
	closeBroadcasterFn func()     // CloseEventBroadcaster on the underlying BatchJob's event source
}

func (s *standaloneJobAdapter) SetRunOptions(scrapeCfg ScrapePhaseConfig, applyCfg ApplyPhaseConfig) {
	s.runner.SetRunOptions(scrapeCfg, applyCfg)
}

func (s *standaloneJobAdapter) SetApplyPhaseRuntime(wf workflow.WorkflowInterface, batchCfg BatchJobConfig) {
	s.runner.SetApplyPhaseRuntime(wf, batchCfg)
}

func (s *standaloneJobAdapter) Run(ctx context.Context) error {
	// Per N-7: validateWFFn removed — jobController.StartScrape/StartApply already
	// validate resolveWF() and return an appropriate error. No need to duplicate
	// the check here on the happy path.
	if s.keepOpenFn != nil {
		s.keepOpenFn(true)
	}
	err := s.runner.Run(ctx)
	if s.closeBroadcasterFn != nil {
		s.closeBroadcasterFn()
	}
	return err
}

// Compile-time assertions for adapters and extracted types.
var (
	_ JobReader         = (*jobReaderImpl)(nil)
	_ JobEditor         = (*jobEditorImpl)(nil)
	_ EditableJob       = (*editableJobAdapter)(nil)
	_ ControlledJob     = (*controlledJobAdapter)(nil)
	_ BatchJobInterface = (*batchJobAdapter)(nil)
	_ StandaloneJob     = (*standaloneJobAdapter)(nil)
	_ JobCanceller      = (*JobLifecycle)(nil)
)

// ---------------------------------------------------------------------------
// Phase configuration types
// ---------------------------------------------------------------------------

// ScrapePhaseConfig carries only what the scrape phase needs.
// No apply fields — callers constructing a scrape cannot accidentally set apply options.
// Per DEEP-6: WF and BatchCfg overrides removed. These are resolved at the
// factory/job level instead of per-call phase config overrides.
type ScrapePhaseConfig struct {
	// Per-scrape configuration
	SelectedScrapers []string          // Restrict scraping to these scrapers (empty = all)
	Strict           bool              // Strict mode: fail if no results from any scraper
	Force            bool              // Force refresh: bypass cache and re-scrape
	MovieIDOverride  map[string]string // Override movie ID per file path (rescrape use case)
	RawInputOverride map[string]string // Per-file manual input (ID or URL) keyed by file path; takes precedence over the matcher and MovieIDOverride — resolveScrapeInput parses it into MovieID + PriorityOverride
	PriorityOverride []string          // Reorder scraper priority instead of restricting

	// Job-level config applied before scrape starts
	FileMatchInfo map[string]models.FileMatchInfo // Match metadata per file

	// OnFileScraped is invoked after each file is successfully scraped,
	// carrying the source file path, the resolved movie ID, and a short status
	// message. The API layer wires this to broadcast a per-file WebSocket
	// ProgressMessage with FilePath set so the frontend's messagesByFile
	// populates and ProgressModal shows live per-file scrape status. Mirrors
	// main's realtime.ProgressAdapter which forwarded per-task scrape updates
	// to the WS hub. Called concurrently from worker goroutines. Nil = no
	// per-file success reporting.
	OnFileScraped func(filePath, movieID, message string)

	// OnFileScrapeFailed is invoked after each file's scrape fails, carrying the
	// source file path, the resolved movie ID (may be empty when no ID was
	// matched), and the error message. The API layer wires this to broadcast a
	// per-file WebSocket ProgressMessage with FilePath + Error set. Mirrors
	// main's realtime.ProgressAdapter failure forwarding. Called concurrently
	// from worker goroutines. Nil = no per-file failure reporting.
	OnFileScrapeFailed func(filePath, movieID, errMsg string)

	// OnScrapeStepProgress is invoked for each in-flight scrape step update
	// (e.g. "Querying scrapers...", "Aggregating metadata..."), carrying the
	// source file path, step name, progress percentage, and message. The API
	// layer wires this to broadcast an incremental WebSocket ProgressMessage
	// with FilePath set so the frontend's messagesByFile updates live per step
	// and ProgressModal active rows show step text during scraping. Mirrors
	// main's realtime.ProgressAdapter which forwarded every step update to the
	// WS hub. Called concurrently from worker goroutines. Nil = no incremental
	// step-progress reporting (only terminal per-file success/error).
	OnScrapeStepProgress func(filePath, step string, pct float64, msg string)
}

// ApplyPhaseConfig carries only what the apply phase needs.
// Directly maps to workflow.ApplyCmd fields — no drift risk.
// Per DEEP-6: WF and BatchCfg overrides removed. These are resolved at the
// factory/job level instead of per-call phase config overrides.
type ApplyPhaseConfig struct {
	OnFileSkipped func(filePath string)
	// Per-apply configuration (maps directly to ApplyCmd fields)
	OrganizeOptions        workflow.OrganizeOptions // File organization settings
	MergeOptions           workflow.MergeOptions    // NFO merge strategy settings
	Destination            string                   // Target directory for organized files
	GenerateNFO            bool                     // Generate NFO file for each movie
	ForceNFO               bool
	Download               bool  // Download media (poster, fanart, etc.)
	DownloadExtrafanart    *bool // Optional override for extrafanart downloads; nil = use config default
	OverwriteExistingMedia bool
	DryRun                 bool     // Dry-run mode: preview without making changes
	RetryFilePaths         []string // Apply only these previously failed result paths on retry
	ApplyGenerationRef     *uint64  // Set to the actual lifecycle generation before apply starts

	ExpectedApplyGeneration *uint64 // Optional retry fence checked atomically with the lifecycle launch claim
	ExpectedProfileID       *string // Optional profile fence checked atomically with the lifecycle launch claim
	Workflow                workflow.WorkflowInterface
	BatchCfg                *BatchJobConfig

	// Job-level config applied before apply starts
	OperationModeOverride operationmode.OperationMode // resolved at factory boundary
	Update                *bool                       // Update mode (in-place, no file organization); nil = don't change, true/false = set explicitly
	TempDir               string                      // Temp directory for poster paths (from job infrastructure)

	// Hooks (apply-phase only)
	PreApplyFunc  func(ctx context.Context, afc *ApplyFileContext) error
	PostApplyFunc func(ctx context.Context, afc *ApplyFileContext, afr *ApplyFileResult)

	// OnPhaseComplete is invoked once at the end of the apply phase with the
	// total organized / failed file counts, before MarkOrganized / MarkCompleted.
	// The API layer wires this to broadcast the {status:"organization_completed"|
	// "update_completed", progress:100} WebSocket progress message so frontend
	// clients (e.g. organize-controller's handleWebSocketMessage) can finalize
	// the organize/update flow in real time, mirroring main's process_organize.go
	// which called broadcastProgress inline at the end of organize.
	OnPhaseComplete func(organized, failed int)

	// OnFileProgress is invoked after each file's apply completes (success or
	// failure) with the running count of processed files and the total file
	// count. The API layer wires this to broadcast an incremental WebSocket
	// ProgressMessage (0-100) so the frontend progress bar advances per file
	// instead of jumping straight from 0 to 100 on the terminal
	// organization_completed message. Without it, the only WS progress message
	// the frontend receives during organize is the final 100% broadcast, so the
	// bar sits at 0% for the entire run and snaps to 100% at the end. Called
	// concurrently from worker goroutines; the broadcaster must be goroutine-
	// safe (the WS hub's Broadcast is). Nil = no per-file progress reporting.
	OnFileProgress func(processed, total int)

	// OnFileOrganizeStart is invoked at the TOP of applyFile, BEFORE any work
	// begins on the file, carrying the source file path. The API layer wires this
	// to broadcast a per-file WebSocket ProgressMessage with Status "pending",
	// Progress 0, and an "Organizing <basename>" message, so the Home "Current
	// Activity" card and OrganizeStatusCard show which file is currently being
	// organized (verbose organize progress) instead of only the aggregate
	// "Organized N of M files" count.
	//
	// Double-count safety (the certified pattern scrape already uses): the
	// non-terminal pending message (Progress 0) enters the frontend's
	// messagesByFile and counts in computeJobProgress's activeProgress
	// (contributing 0), keeping the bar = finished/total (monotonic). When the
	// file completes, the terminal OnFileOrganized/OnFileFailed message
	// (Progress:100, status organized/updated/failed) OVERWRITES it in
	// messagesByFile (dedup-latest by file_path). Emitters MUST keep Progress <
	// 100 (never 100) so the in-flight row stays non-terminal. Called
	// concurrently from worker goroutines; the broadcaster must be goroutine-
	// safe. Nil = no per-file start reporting.
	OnFileOrganizeStart func(filePath string)

	// OnFileOrganized is invoked after each file is successfully organized/updated,
	// carrying the source file path. The API layer wires this to broadcast a
	// per-file WebSocket ProgressMessage with Status "organized"/"updated" and
	// FilePath set, so the frontend's fileStatuses map populates per file and
	// OrganizeStatusCard can render live per-file rows. Mirrors main's
	// process_organize.go which sent per-file success over WS. Called concurrently
	// from worker goroutines. Nil = no per-file success reporting.
	OnFileOrganized func(filePath string)

	// OnFileRecoveryWarning reports filesystem completion needing recovery
	// maintenance even when the warning could not be persisted. It replaces
	// OnFileOrganized, never OnFileFailed, and must retain the apply generation.
	OnFileRecoveryWarning func(filePath, warning string)

	// OnFileFailed is invoked after each file's apply fails, carrying the source
	// file path and the error message. The API layer wires this to broadcast a
	// per-file WebSocket ProgressMessage with Status "failed", FilePath set, and
	// Error populated, so the frontend's fileStatuses map records the failure and
	// OrganizeStatusCard can offer a "Retry Failed" path. Mirrors main's
	// process_organize.go which sent per-file failure over WS. Called concurrently
	// from worker goroutines. Nil = no per-file failure reporting.
	OnFileFailed func(filePath, errMsg string)
}
