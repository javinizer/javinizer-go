package worker

import (
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/timeout"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
)

const defaultMaxWorkers = 5

const defaultWorkerTimeout = 5 * time.Minute

type concurrencyConfig struct {
	MaxWorkers    int
	WorkerTimeout time.Duration
}

func newConcurrencyConfig(maxWorkers int, workerTimeout time.Duration, defaultMaxWorkers int, defaultWorkerTimeout time.Duration) concurrencyConfig {
	cc := concurrencyConfig{
		MaxWorkers:    maxWorkers,
		WorkerTimeout: workerTimeout,
	}
	if cc.MaxWorkers <= 0 {
		cc.MaxWorkers = defaultMaxWorkers
	}
	var resolved timeout.Timeout
	if cc.WorkerTimeout <= 0 {
		resolved = timeout.FromConfig("performance.worker_timeout", 0, defaultWorkerTimeout)
		cc.WorkerTimeout = resolved.Duration
	} else {
		resolved = timeout.FromDuration(cc.WorkerTimeout, "config:performance.worker_timeout")
	}
	logging.Debugf("Worker concurrency: maxWorkers=%d workerTimeout=%s", cc.MaxWorkers, resolved)
	return cc
}

type progressBroadcaster interface {
	Send(event JobEvent)
	Close()
}

// PhaseLifecycle handles phase lifecycle transitions.
type PhaseLifecycle interface {
	MarkCompleted()
	MarkFailed()
	MarkCancelled()
	MarkOrganized()
}

type persister interface {
	Persist() error
}

type persistFunc func() error

func (p persistFunc) Persist() error {
	if p != nil {
		return p()
	}
	return nil
}

type scrapePhaseInputs struct {
	JobID               models.JobID
	Concurrency         concurrencyConfig
	WF                  workflow.WorkflowInterface
	Matcher             matcher.MatcherInterface
	PosterGen           poster.PosterGenerator
	KeepBroadcasterOpen bool
	FileMatchInfo       map[string]models.FileMatchInfo

	MovieRepo database.MovieRepositoryInterface

	HistoryRepo database.HistoryRepositoryInterface

	Broadcaster progressBroadcaster
	Updater     resultstore.Store
	Lifecycle   PhaseLifecycle
	persister   persister
}

type applyPhaseInputs struct {
	RecordApplyRetryFailure  func(string, *resultstore.MovieResult, string)
	ApplyRetryFailurePending func(string, *resultstore.MovieResult) bool
	JobID                    models.JobID
	Family                   *movieFamily
	Concurrency              concurrencyConfig
	NFOEnabled               bool
	PosterDisabled           bool
	WF                       workflow.WorkflowInterface
	MovieRepo                database.MovieRepositoryInterface
	PublicationFence         database.ApplyPublicationFencer

	Results         map[string]*resultstore.MovieResult
	ReviewBaselines map[string]*models.Movie
	PersistedMovies map[string]bool
	Provenance      map[string]*resultstore.ProvenanceData
	Excluded        map[string]bool
	Destination     string
	Update          bool

	HistoryRepo database.HistoryRepositoryInterface

	Emitter         eventlog.EventEmitter
	ApplyGeneration uint64

	CollisionRepo database.CreditCollisionRepositoryInterface

	OperationMode   string
	OrganizeSkipped bool
	Dedup           *sync.Map

	Broadcaster progressBroadcaster
	Updater     resultstore.Store
	Lifecycle   PhaseLifecycle
	persister   persister
}

type rescrapePhaseInputs struct {
	JobID       models.JobID
	Concurrency concurrencyConfig
	WF          workflow.WorkflowInterface
	PosterGen   poster.PosterGenerator

	ResultMap        resultstore.Store
	Lifecycle        PhaseLifecycle
	persister        persister
	onPosterTeardown func(func())

	MovieRepo   database.MovieRepositoryInterface
	HistoryRepo database.HistoryRepositoryInterface

	Fs          afero.Fs
	TempDir     string
	FsCaseCache *fscase.FSCaseCache

	Family *movieFamily
}

func (i applyPhaseInputs) family() *movieFamily {
	if i.Family != nil {
		return i.Family
	}
	return newMovieFamily(i.Updater, nil, nil, "", "")
}

func (i rescrapePhaseInputs) family() *movieFamily {
	if i.Family != nil {
		return i.Family
	}
	return newMovieFamily(i.ResultMap, nil, i.Fs, i.TempDir, i.JobID.String())
}

var (
	_ progressBroadcaster = (*jobEventBroadcaster)(nil)
	_ PhaseLifecycle      = (*JobLifecycle)(nil)
	_ persister           = persistFunc(nil)
)
