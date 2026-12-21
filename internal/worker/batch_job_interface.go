package worker

import (
	"context"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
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

// Warnings lists the organizer warnings, plus the recovery warning when the
// apply succeeded. A failed apply supersedes its recovery warning. Entries are
// raw; callers redact them for persistence.
func (r *ApplyFileResult) Warnings() []string {
	if r.Result == nil {
		return nil
	}
	var out []string
	if r.Result.OrganizeResult != nil {
		out = append(out, r.Result.OrganizeResult.Warnings...)
	}
	if r.Err == nil && r.Result.RecoveryWarning != "" {
		out = append(out, r.Result.RecoveryWarning)
	}
	return out
}

// BatchJobConfig holds the narrow config fields BatchJob reads during scrape and apply.
type BatchJobConfig struct {
	MaxWorkers      int           // cfg.Performance.MaxWorkers → pool sizing
	WorkerTimeout   time.Duration // cfg.Performance.WorkerTimeout → per-task timeout
	ScraperPriority []string      // cfg.Scrapers.Priority → selected scrapers
	NFOEnabled      bool          // cfg.Metadata.NFO.Feature.Enabled → NFO generation toggle
	PosterDisabled  bool          // derived from !cfg.Output.Download.DownloadPoster; marker gate skips blocking when set
}

// batchJobBase holds shared snapshot fields embedded by BatchJobStatus to keep JSON flat.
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

// JobProgressCounts holds lightweight job progress counters without cloning results.
type JobProgressCounts struct {
	TotalFiles      int
	Completed       int
	Failed          int
	ApplyGeneration uint64
}

// BatchJobStatus is a read-only snapshot of BatchJob state for API consumers.
type BatchJobStatus struct {
	batchJobBase
	Results     map[string]*resultstore.MovieResult    `json:"results"`
	ResultIndex map[string]string                      `json:"result_index,omitempty"` // ResultID → FilePath lookup
	Provenance  map[string]*resultstore.ProvenanceData `json:"provenance,omitempty"`
}

// RescrapeCmd carries inputs for rescrape; infrastructure deps come from the BatchJob.
// Callers must set deps.WF on reconstructed jobs before invoking phase methods.
type RescrapeCmd struct {
	MovieID           string   // JAV ID to rescrape
	ManualSearchInput string   // Optional manual query or URL
	SelectedScrapers  []string // Optional scraper filter
	Force             bool     // Force refresh

	// FilePath overrides FindFileForMovieID when set.
	FilePath string

	// Merge applies only when MergeEnabled is true; false preserves wholesale replacement.
	Merge        workflow.MergeOptions
	MergeEnabled bool
}

// RescrapeResult holds the rescrape outcome returned to the API layer.
type RescrapeResult struct {
	OfflineEvidence        *scrapeevidence.Report // Read-only source evidence, separate from Movie.
	Movie                  *models.Movie
	FieldSources           map[string]string       // Per-field scraper attribution
	ActressSources         map[string]string       // Per-actress scraper attribution
	ScraperResults         []*models.ScraperResult // Raw per-scraper results for the review source viewer
	Status                 models.RescrapeStatus   // success, failed, gone, conflict
	Error                  string                  // Human-readable error for "failed" status
	TranslationWarning     string
	TranslationWarningCode string
	OrphanedMovieIDs       []string // IDs that became orphaned during rescrape cleanup
	FilePath               string   // File path that was rescraped (for provenance propagation)
	// Revision and Revisions are captured inside the commit's keyed section so
	// CAS echoes cannot observe a racing commit landing after unlock.
	Revision  *uint64
	Revisions map[string]uint64
}

// ---------------------------------------------------------------------------
// Atomic sub-interfaces
// ---------------------------------------------------------------------------

// JobReader provides read-only access to job state and movie lookups.
type JobReader interface {
	GetID() string
	GetProfileID() string
	GetJobStatus() models.JobStatus
	GetCurrentPhase() string
	GetStatus() *BatchJobStatus
	GetProgressCounts() JobProgressCounts
	GetTempDir() string
	GetMovieResult(filePath string) (*resultstore.MovieResult, error)
	GetResults() []resultstore.MovieResult
	FindFilePathsForMovieID(movieID string) []string
	FindMovieResultForMovieID(movieID string) (*resultstore.MovieResult, error)
	GetMovieResultsForMovieID(movieID string) []*resultstore.MovieResult
	GetFileMatchInfosForMovieID(movieID string) []models.FileMatchInfo
	GetFileResultByResultID(resultID string) (*resultstore.MovieResult, string, bool)
	GetProvenance(filePath string) *resultstore.ProvenanceData
	Subscribe() JobEventSubscriber
}

// JobEditor provides mutation operations on a job's results.
type JobEditor interface {
	// UpdateMovie saves a whole-movie edit under the keyed family edit lock.
	UpdateMovie(ctx context.Context, filePath string, movie *models.Movie) error

	// UpdateMovieFamily saves an edit for every file of movieID under one family
	// lock (dual-key locked on rekey), carrying crop geometry when omitted.
	UpdateMovieFamily(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) error

	// UpdateMovieFamilyWithEcho is UpdateMovieFamily plus the post-commit
	// revision echo captured before releasing the family lock.
	UpdateMovieFamilyWithEcho(ctx context.Context, movieID, resultID string, movie *models.Movie, opts FamilySaveOptions) (*uint64, map[string]uint64, error)

	ExcludeFile(filePath string)

	// ExcludeMovieFamily excludes every file of movieID; callers must run the admission gate first.
	ExcludeMovieFamily(ctx context.Context, movieID string) error

	UpdatePosterCrop(movieID string, croppedURL string, bounds *models.CropBounds, sourceFull bool) error
	UpdatePosterFromURL(ctx context.Context, movieID string, posterURL string, croppedURL string) error

	// WithMovieEditLock runs fn under the family lock with LockedMovieOps so
	// multiple operations share one lock acquisition.
	WithMovieEditLock(movieID string, fn func(m *LockedMovieOps) error) error

	// ApplyFieldOverride applies one field from source's raw results under the family lock.
	ApplyFieldOverride(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)

	// ApplyFieldOverrideWithRevisions also returns the family revisions captured before unlock.
	ApplyFieldOverrideWithRevisions(ctx context.Context, resultID, fieldKey, source string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error)

	MarkPersistedMovie(filePath, resultID string, revision uint64)
}

// PhaseController provides phase execution, lifecycle, and dependency wiring on a job.
type PhaseController interface {
	// StartScrape begins the scrape phase for files.
	StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error

	// StartApply begins the apply (organize) phase.
	StartApply(ctx context.Context, cfg ApplyPhaseConfig) error

	// Wait blocks until the running phase settles (including deferred persistence).
	Wait() error

	Rescrape(ctx context.Context, cmd RescrapeCmd) (*RescrapeResult, error)
	RescrapeDeferred(ctx context.Context, batchID string, cmd RescrapeCmd) (*RescrapeResult, error)
	FinalizeRescrapes(batchID string)

	SetWorkflow(wf workflow.WorkflowInterface)
	SetBatchCfg(cfg BatchJobConfig)
	SetJobStatus(status models.JobStatus)
	SetOperationModeOverride(mode operationmode.OperationMode) error
	SetProfileID(profileID string) error
	SetPersistError(msg string)
}

// JobCanceller provides lifecycle termination operations on a job.
type JobCanceller interface {
	Cancel()
	MarkReverted()

	// Done is closed when the job reaches a terminal state.
	Done() <-chan struct{}
}

// ---------------------------------------------------------------------------
// Handler-oriented composites
// ---------------------------------------------------------------------------

// ControlledJob is the composite interface for phase execution handlers.
type ControlledJob interface {
	JobReader
	PhaseController
	JobCanceller
}

// BatchJobInterface is the unified lifecycle interface for batch jobs.
type BatchJobInterface interface {
	JobReader
	PhaseController
	JobCanceller
	JobEditor
}

func newStandaloneJobFromBatchJob(job *BatchJob) StandaloneJob {
	batchCfg := job.controller.resolveBatchCfg()
	runner := NewJobRunner(job, batchCfg)

	return &standaloneJobAdapter{
		ControlledJob:      job,
		runner:             runner,
		keepOpenFn:         job.SetKeepOpen,
		closeBroadcasterFn: job.CloseEventBroadcaster,
	}
}

// StandaloneJob is the composite interface for CLI/TUI usage where no
// JobStore persistence is needed.
type StandaloneJob interface {
	ControlledJob

	SetRunOptions(scrapeCfg ScrapePhaseConfig, applyCfg ApplyPhaseConfig)

	SetApplyPhaseRuntime(wf workflow.WorkflowInterface, batchCfg BatchJobConfig)

	Run(ctx context.Context) error
}

type standaloneJobAdapter struct {
	ControlledJob
	runner             *JobRunner
	keepOpenFn         func(bool)
	closeBroadcasterFn func()
}

func (s *standaloneJobAdapter) SetRunOptions(scrapeCfg ScrapePhaseConfig, applyCfg ApplyPhaseConfig) {
	s.runner.SetRunOptions(scrapeCfg, applyCfg)
}

func (s *standaloneJobAdapter) SetApplyPhaseRuntime(wf workflow.WorkflowInterface, batchCfg BatchJobConfig) {
	s.runner.SetApplyPhaseRuntime(wf, batchCfg)
}

func (s *standaloneJobAdapter) Run(ctx context.Context) error {
	if s.keepOpenFn != nil {
		s.keepOpenFn(true)
	}
	err := s.runner.Run(ctx)
	if s.closeBroadcasterFn != nil {
		s.closeBroadcasterFn()
	}
	return err
}

var (
	_ JobReader         = (*BatchJob)(nil)
	_ JobEditor         = (*BatchJob)(nil)
	_ PhaseController   = (*BatchJob)(nil)
	_ PhaseController   = (*jobController)(nil)
	_ JobCanceller      = (*BatchJob)(nil)
	_ JobCanceller      = (*JobLifecycle)(nil)
	_ ControlledJob     = (*BatchJob)(nil)
	_ BatchJobInterface = (*BatchJob)(nil)
	_ StandaloneJob     = (*standaloneJobAdapter)(nil)
)

// ---------------------------------------------------------------------------
// Phase configuration types
// ---------------------------------------------------------------------------

// ScrapePhaseConfig configures a scrape phase run.
type ScrapePhaseConfig struct {
	SelectedScrapers []string          // Restrict scraping to these scrapers (empty = all)
	Strict           bool              // Strict mode: fail if no results from any scraper
	Force            bool              // Force refresh: bypass cache and re-scrape
	MovieIDOverride  map[string]string // Override movie ID per file path
	RawInputOverride map[string]string // Per-file manual input (ID or URL); overrides matcher and MovieIDOverride
	PriorityOverride []string          // Reorder scraper priority instead of restricting

	FileMatchInfo map[string]models.FileMatchInfo // Match metadata per file

	// Progress callbacks may be invoked concurrently from worker goroutines.
	OnFileScraped        func(filePath, movieID, message string)
	OnFileScrapeFailed   func(filePath, movieID, errMsg string)
	OnScrapeStepProgress func(filePath, step string, pct float64, msg string)
}

// ApplyPhaseConfig configures an apply phase run.
type ApplyPhaseConfig struct {
	OnFileSkipped          func(filePath string)
	OrganizeOptions        workflow.OrganizeOptions
	MergeOptions           workflow.MergeOptions
	Destination            string
	GenerateNFO            bool
	ForceNFO               bool
	Download               bool
	DownloadExtrafanart    *bool // nil uses config default
	OverwriteExistingMedia bool
	DryRun                 bool
	RetryFilePaths         []string
	ApplyGenerationRef     *uint64 // Set to the actual lifecycle generation before apply starts

	ExpectedApplyGeneration *uint64 // Optional retry fence checked atomically with launch claim
	ExpectedProfileID       *string // Optional profile fence checked atomically with launch claim
	Workflow                workflow.WorkflowInterface
	BatchCfg                *BatchJobConfig

	OperationModeOverride operationmode.OperationMode
	Update                *bool // nil leaves unchanged
	TempDir               string

	PreApplyFunc  func(ctx context.Context, afc *ApplyFileContext) error
	PostApplyFunc func(ctx context.Context, afc *ApplyFileContext, afr *ApplyFileResult)

	// Progress callbacks may be invoked concurrently from worker goroutines.
	OnPhaseComplete func(organized, failed int)
	OnFileProgress  func(processed, total int)
	// OnFileOrganizeStart fires before apply work begins; emitters must keep
	// Progress < 100 so the row stays non-terminal until OnFileOrganized/OnFileFailed.
	OnFileOrganizeStart func(filePath string)
	OnFileOrganized     func(filePath string)

	// OnFileRecoveryWarning replaces OnFileOrganized (never OnFileFailed) when
	// apply completed on disk with a recovery warning and must retain apply generation.
	OnFileRecoveryWarning func(filePath, warning string)
	OnFileFailed          func(filePath, errMsg string)
}
