package worker

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/spf13/afero"
)

var (
	deleteJobDrainTimeout       = 5 * time.Second
	deleteJobPendingDoneTimeout = 5 * time.Second
)

// JobStore manages batch jobs with database persistence.
// Temp dir cleanup is delegated to TempDirCleaner.
type JobStore struct {
	jobs             map[models.JobID]*BatchJob
	jobRepo          database.JobRepositoryInterface
	batchFileOpRepo  database.BatchFileOperationRepositoryInterface
	movieRepo        database.MovieRepositoryInterface
	actressRepo      database.ActressRepositoryInterface
	historyRepo      database.HistoryRepositoryInterface
	emitter          eventlog.EventEmitter
	collisionRepo    database.CreditCollisionRepositoryInterface
	persistence      JobPersistencer
	envLocks         *keyedMutexRegistry // per-job envelope persist lock
	persistFlightsMu sync.Mutex
	persistFlights   map[models.JobID]*jobPersistFlight
	movieLocks       *keyedMutexRegistry // process-wide family lock registry shared by all jobs
	// Disjoint from movieLocks so a movie ID like "actress:123" cannot
	// deadlock by re-locking the same registry during an actress rename.
	actressLocks      *keyedMutexRegistry
	tombstones        *tombstoneRegistry // deleted-job 410 registry
	editTx            EditTransactor     // composite tx seam; nil falls back to best-effort persists
	tempDir           string
	templateEngine    template.EngineInterface
	fs                afero.Fs
	mu                sync.RWMutex
	deserializeErrors atomic.Int64 // count of JSON deserialization failures in reconstructBatchJob
	tempCleaner       *TempDirCleaner
	tempCleanerOnce   sync.Once // guards lazy init against concurrent RLock callers

	// skipStartupRecovery skips rekey reconciliation, DB load, and orphan
	// recovery so one-shot CLI runs do not disturb a live server sharing the DB.
	skipStartupRecovery bool

	// initialPersistErrFn observes create-time persist failures while keeping
	// createJob's log-and-continue behavior (CLI runtimes treat it as fatal).
	initialPersistErrFn func(err error)

	// Reconstruction deps are installed after construction via
	// SetReconstructionDeps once the BatchJobFactory is built.
	reconMatcher   matcher.MatcherInterface
	reconPosterGen poster.PosterGenerator
	reconBatchCfg  BatchJobConfig
}

// JobStoreOption configures a JobStore during construction.
type JobStoreOption func(*JobStore)

// WithPersistence overrides the store's default JobPersistencer.
func WithPersistence(p JobPersistencer) JobStoreOption {
	return func(s *JobStore) {
		s.persistence = p
	}
}

// WithEditTransactor wires the composite transaction seam used so review-edit
// movie writes, actress renames, and job envelope upserts commit atomically.
func WithEditTransactor(tx EditTransactor) JobStoreOption {
	return func(s *JobStore) {
		s.editTx = tx
	}
}

// WithActressRepo sets the actress repository used to persist explicit actress
// name edits by primary key; when unset, fill-missing upsert discards them.
func WithActressRepo(r database.ActressRepositoryInterface) JobStoreOption {
	return func(s *JobStore) {
		s.actressRepo = r
	}
}

// WithHistoryRepo sets the history repository used to record operation
// history during scrape and organize. When unset, history writes are skipped.
func WithHistoryRepo(r database.HistoryRepositoryInterface) JobStoreOption {
	return func(s *JobStore) {
		s.historyRepo = r
	}
}

// WithEventEmitter sets the eventlog emitter for jobs whose JobConfig carries
// none, including jobs reconstructed from the database.
func WithEventEmitter(e eventlog.EventEmitter) JobStoreOption {
	return func(s *JobStore) {
		s.emitter = e
	}
}

// WithCollisionRepo sets the credit collision repository used by the organize
// collision gate. When unset (tests, scan-only), the gate is disabled.
func WithCollisionRepo(r database.CreditCollisionRepositoryInterface) JobStoreOption {
	return func(s *JobStore) {
		s.collisionRepo = r
	}
}

// WithSkipStartupRecovery disables boot-time rekey reconciliation, job loading,
// and orphan recovery for one-shot CLI stores sharing a DB with a live server.
func WithSkipStartupRecovery() JobStoreOption {
	return func(s *JobStore) {
		s.skipStartupRecovery = true
	}
}

// WithInitialPersistErrorReporter observes create-time jobs-row persist
// failures without changing createJob's log-and-continue behavior.
func WithInitialPersistErrorReporter(fn func(err error)) JobStoreOption {
	return func(s *JobStore) {
		s.initialPersistErrFn = fn
	}
}

// NewInMemoryJobStore creates a JobStore backed by noopJobPersistence.
func NewInMemoryJobStore(opts ...JobStoreOption) *JobStore {
	s := &JobStore{
		jobs:           make(map[models.JobID]*BatchJob),
		persistence:    noopJobPersistence{},
		envLocks:       newKeyedMutexRegistry(),
		persistFlights: make(map[models.JobID]*jobPersistFlight),
		movieLocks:     newKeyedMutexRegistry(),
		actressLocks:   newKeyedMutexRegistry(),
		tombstones:     newTombstoneRegistry(0),
		tempCleaner:    NewTempDirCleaner(nil, "", nil),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NewJobStore creates a persistent JobStore, defaulting to OS fs when fs is nil.
func NewJobStore(jobRepo database.JobRepositoryInterface, batchFileOpRepo database.BatchFileOperationRepositoryInterface, movieRepo database.MovieRepositoryInterface, tempDir string, engine template.EngineInterface, fs afero.Fs, opts ...JobStoreOption) *JobStore {
	if engine == nil {
		engine = template.NewEngine()
	}
	var filesystem afero.Fs
	if fs != nil {
		filesystem = fs
	} else {
		filesystem = afero.NewOsFs()
	}
	s := &JobStore{
		jobs:            make(map[models.JobID]*BatchJob),
		jobRepo:         jobRepo,
		batchFileOpRepo: batchFileOpRepo,
		movieRepo:       movieRepo,
		persistence: &dbJobPersistence{
			jobRepo: jobRepo,
		},
		envLocks:       newKeyedMutexRegistry(),
		persistFlights: make(map[models.JobID]*jobPersistFlight),
		movieLocks:     newKeyedMutexRegistry(),
		actressLocks:   newKeyedMutexRegistry(),
		tombstones:     newTombstoneRegistry(0),
		tempDir:        tempDir,
		templateEngine: engine,
		fs:             filesystem,
		tempCleaner:    nil, // built below with the admission probe attached
	}

	s.tempCleaner = NewTempDirCleaner(filesystem, tempDir, jobRepo, WithAdmissionProbe(s.admissionBusy))

	// Apply options, which may override the default persistence.
	for _, opt := range opts {
		opt(s)
	}

	// Reconcile rekey witnesses synchronously before job reconstruction so
	// ClearMissingTempPosters cannot drop a URL whose bytes moved to the new ID.
	if !s.skipStartupRecovery {
		if n, err := s.tempCleaner.ReconcileRekeyWitnesses(context.Background()); err != nil {
			logging.Warnf("rekey witness reconciliation failed at startup: %v", err)
		} else if n > 0 {
			logging.Infof("reversed %d orphaned poster rekey relocation(s) at startup", n)
		}

		s.loadFromDatabase()
	}

	return s
}

// SetReconstructionDeps installs infrastructure dependencies for DB-loaded jobs
// and re-hydrates any jobs already reconstructed before this call.
func (s *JobStore) SetReconstructionDeps(m matcher.MatcherInterface, pg poster.PosterGenerator, batchCfg BatchJobConfig) {
	s.mu.Lock()
	s.reconMatcher = m
	s.reconPosterGen = pg
	s.reconBatchCfg = batchCfg
	for _, job := range s.jobs {
		job.mu.Lock()
		if m != nil {
			job.deps.Matcher = m
		}
		if pg != nil {
			job.deps.PosterGen = pg
		}
		// BatchCfg is a value type; always overwrite to apply the latest snapshot.
		job.deps.BatchCfg = batchCfg
		if s.historyRepo != nil {
			job.deps.HistoryRepo = s.historyRepo
		}
		job.mu.Unlock()
	}
	s.mu.Unlock()
}

// loadFromDatabase loads existing jobs from the database on startup
func (s *JobStore) loadFromDatabase() {
	jobs, err := s.persistence.LoadJobs(context.Background())
	if err != nil {
		logging.Warnf("Failed to load jobs from database: %v", err)
		return
	}

	for i := range jobs {
		batchJob := s.reconstructBatchJob(&jobs[i])
		if batchJob != nil {
			s.tombstones.Unmark(batchJob.ID.String()) // live row wins
			s.bindPersistFlight(batchJob)
			s.jobs[batchJob.ID] = batchJob
		}
	}

	s.recoverOrphanedJobs()
}

// attachEditDeps wires edit-path dependencies onto a job's posterEditor (idempotent).
func (s *JobStore) attachEditDeps(job *BatchJob) {
	if job == nil || job.posterEditor == nil {
		return
	}
	var committer *EditCommitter
	if s.editTx != nil {
		committer = NewEditCommitter(s.editTx, s.envLocks, job.ID.String(), s.actressLocks)
	}
	job.posterEditor.setLockRegistry(s.movieLocks)
	job.posterEditor.attachEnv(&posterEditEnv{
		committer: committer,
		jobID:     job.ID.String(),
		tempDir:   job.GetTempDir(),
		fs:        job.fs,
		// Per-job ActressRepo override wins over the store-level repo.
		actressRepo: func() database.ActressRepositoryInterface {
			if job.deps.ActressRepo != nil {
				return job.deps.ActressRepo
			}
			return s.actressRepo
		}(),
		envelope: func(overrides map[string]*resultstore.MovieResult, provOverrides map[string]*resultstore.ProvenanceData, excluded map[string]bool) (*models.Job, error) {
			return s.candidateEnvelope(job, overrides, provOverrides, excluded)
		},
		generationCommitted: func(generation uint64) {
			job.mu.Lock()
			if generation > job.envelopeGeneration {
				job.envelopeGeneration = generation
			}
			job.mu.Unlock()
		},
		persistFn: func() error { return s.PersistJobByID(job.ID.String()) },
		lifecycle: job.lifecycle,
	})
}

// SyncEnvelopeGeneration advances an in-memory job's generation after an
// external durable mutation without ever lowering a higher in-memory value.
func (s *JobStore) SyncEnvelopeGeneration(id string, generation uint64) bool {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok || job == nil {
		return false
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if generation < job.envelopeGeneration {
		return false
	}
	job.envelopeGeneration = generation
	return true
}

// IsTombstoned reports whether the job was explicitly deleted recently.
func (s *JobStore) IsTombstoned(id string) bool { return s.tombstones.Contains(id) }

// JobGone distinguishes explicitly deleted jobs (410) from unknown IDs (404).
func (s *JobStore) JobGone(id string) bool {
	if s.tombstones.Contains(id) {
		return true
	}
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	return ok && job.admission.IsGone()
}

// acquireAdmission resolves the job (410 gone / 404 unknown), acquires a
// shared delete-drain lease, and applies gate. Callers must release the lease.
func (s *JobStore) acquireAdmission(id string, gate func(status models.JobStatus, phase string) error) (BatchJobInterface, func(), error) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		if s.tombstones.Contains(id) {
			return nil, nil, fmt.Errorf("%w: %s", ErrJobGone, id)
		}
		return nil, nil, fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	release, err := job.admission.AdmitShared()
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrJobGone, id)
	}
	// Lifecycle-deleted jobs are gone even when test fixtures bypass tombstones.
	if job.lifecycle.IsDeleted() {
		release()
		return nil, nil, fmt.Errorf("%w: %s", ErrJobGone, id)
	}
	if gate != nil {
		if err := gate(job.lifecycle.GetJobStatus(), job.lifecycle.CurrentPhase()); err != nil {
			release()
			return nil, nil, err
		}
	}
	return job, release, nil
}

// AcquireEditAccess admits review-edit operations via editAdmissionError.
func (s *JobStore) AcquireEditAccess(id string) (BatchJobInterface, func(), error) {
	return s.acquireAdmission(id, func(status models.JobStatus, phase string) error {
		return editAdmissionError(id, status, phase)
	})
}

// AcquireRescrapeAccess atomically acquires a shared lease and gates rescrape
// to Pending or Completed, mutually excluding phase starts via TryBeginPhase.
func (s *JobStore) AcquireRescrapeAccess(id string) (ControlledJob, func(), error) {
	job, release, err := s.acquireAdmission(id, func(status models.JobStatus, phase string) error {
		switch status {
		case models.JobStatusPending, models.JobStatusCompleted:
			return nil
		default:
			// Running rejects rescrape until apply-phase merged write-back exists.
			return &EditPhaseBusyError{JobID: id, Status: status, Phase: phase}
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return job, release, nil
}

// AcquireSharedLease takes a gone-checked shared lease without a lifecycle gate
// so DeleteJob cannot reclaim the job mid-operation. Callers must release it.
func (s *JobStore) AcquireSharedLease(id string) (func(), error) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		if s.tombstones.Contains(id) {
			return nil, fmt.Errorf("%w: %s", ErrJobGone, id)
		}
		return nil, fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	release, err := job.admission.AdmitShared()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrJobGone, id)
	}
	return release, nil
}

// AcquireExclusionAccess admits exclude operations while the job is not Running.
func (s *JobStore) AcquireExclusionAccess(id string) (BatchJobInterface, func(), error) {
	return s.acquireAdmission(id, func(status models.JobStatus, phase string) error {
		if status == models.JobStatusRunning {
			return &EditPhaseBusyError{JobID: id, Status: status, Phase: phase}
		}
		return nil
	})
}

func (s *JobStore) recoverOrphanedJobs() {
	recovered := 0
	for id, job := range s.jobs {
		job.lifecycle.mu.Lock()
		status := job.lifecycle.Status
		if status != models.JobStatusRunning && status != models.JobStatusPending {
			job.lifecycle.mu.Unlock()
			continue
		}
		job.lifecycle.mu.Unlock()

		job.lifecycle.MarkFailed()
		// Clear the dead phase marker before persisting or edits will 409 forever.
		job.lifecycle.SetCurrentPhase("")
		if err := s.persistence.PersistJob(job); err != nil {
			logging.Warnf("Failed to persist recovered job %s: %v", id, err)
		}
		recovered++
		logging.Warnf("Recovered orphaned job %s (was %s, marked failed)", id, status)
	}
	if recovered > 0 {
		logging.Warnf("Recovered %d orphaned job(s) on startup", recovered)
	}
}

// CreateJob creates a new batch job and returns it as a BatchJobInterface.
func (s *JobStore) CreateJob(files []string, jobCfg ...*JobConfig) BatchJobInterface {
	return s.createJob(files, jobCfg...)
}

// CreateJobBatch creates a batch job and returns the concrete *BatchJob.
func (s *JobStore) CreateJobBatch(files []string, jobCfg ...*JobConfig) *BatchJob {
	return s.createJob(files, jobCfg...)
}

func (s *JobStore) createJob(files []string, jobCfg ...*JobConfig) *BatchJob {
	job := newBatchJob(files, jobCfg...)

	if s.tempDir != "" {
		job.mu.Lock()
		job.cfg.tempDir = s.tempDir
		job.mu.Unlock()
	}
	if s.fs != nil {
		job.fs = s.fs
		job.fsCaseCache = fscase.NewFSCaseCache(s.fs)
	}
	if s.templateEngine != nil {
		job.templateEngine = s.templateEngine
	}

	// Swap the movie repo on the existing editor so its lock registry and env stay attached.
	if s.movieRepo != nil {
		job.posterEditor.setMovieRepo(s.movieRepo)
	}

	job.deps.PersistFn = func() error { return s.PersistJob(job) }

	// Fallback: if JobConfig didn't provide these repos, use JobStore's
	if job.deps.BatchFileOpRepo == nil {
		job.deps.BatchFileOpRepo = s.batchFileOpRepo
	}
	if job.deps.MovieRepo == nil {
		job.deps.MovieRepo = s.movieRepo
	}
	if job.deps.ActressRepo == nil {
		job.deps.ActressRepo = s.actressRepo
	}
	if job.deps.HistoryRepo == nil {
		job.deps.HistoryRepo = s.historyRepo
	}
	if job.deps.CollisionRepo == nil {
		job.deps.CollisionRepo = s.collisionRepo
	}
	if job.deps.Emitter == nil {
		job.deps.Emitter = s.emitter
	}

	s.tombstones.Unmark(job.ID.String())
	s.bindPersistFlight(job)
	s.attachEditDeps(job)

	s.mu.Lock()
	s.jobs[job.ID] = job
	s.mu.Unlock()

	if err := s.PersistJob(job); err != nil {
		logging.Warnf("Failed to persist new job %s: %v", job.ID.String(), err)
		if s.initialPersistErrFn != nil {
			s.initialPersistErrFn(err)
		}
	}

	return job
}

// GetJob returns a read-only status snapshot of a job by ID.
func (s *JobStore) GetJob(id string) (*BatchJobStatus, bool) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()

	if !ok {
		return nil, false
	}

	return job.GetStatus(), true
}

// GetJobForControl retrieves a ControlledJob for phase execution operations.
func (s *JobStore) GetJobForControl(id string) (ControlledJob, bool) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return job, true
}

// GetBatchJob retrieves a BatchJobInterface for full lifecycle operations.
func (s *JobStore) GetBatchJob(id string) (BatchJobInterface, bool) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return job, true
}

// deleteJobFromDB deletes a job row from the repository.
func deleteJobFromDB(jobRepo database.JobRepositoryInterface, id string) error {
	if jobRepo == nil {
		return nil
	}
	if err := jobRepo.Delete(context.Background(), id); err != nil {
		logging.Warnf("Failed to delete job %s from database: %v", id, err)
		return fmt.Errorf("database deletion failed: %w", err)
	}
	return nil
}

// DeleteJob drains in-flight leases, deletes the DB row under the envelope lock
// before tombstoning, and then removes the job and cleans its temp dir.
// Any DB failure leaves the job unchanged.
func (s *JobStore) DeleteJob(id string) error {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		if s.tombstones.Contains(id) {
			return fmt.Errorf("%w: %s", ErrJobGone, id)
		}
		return fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}

	// Fast-fail Running before waiting on the exclusive lease; re-checked under the lease below.
	preSnap := job.lifecycle.StatusSnapshot()
	if preSnap.Status == models.JobStatusRunning {
		return fmt.Errorf("cannot delete running job")
	}

	// Register writer-preference delete intent before polling so new shared
	// admissions park during drain while Running transitions still fast-fail.
	job.admission.EnterExclusiveWait()
	var release func()
	deadline := time.Now().Add(deleteJobDrainTimeout)
	for {
		if rel, ok := job.admission.PollExclusiveWait(); ok {
			release = rel
			break
		}
		if job.lifecycle.GetJobStatus() == models.JobStatusRunning {
			job.admission.CancelExclusiveWait()
			return fmt.Errorf("cannot delete running job")
		}
		if job.lifecycle.IsDeleted() || job.admission.IsGone() {
			job.admission.CancelExclusiveWait()
			return fmt.Errorf("%w: %s", ErrJobGone, id)
		}
		if time.Now().After(deadline) {
			job.admission.CancelExclusiveWait()
			return fmt.Errorf("delete timed out waiting for an in-flight operation on job %s", id)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if job.admission.IsGone() || job.lifecycle.IsDeleted() {
		release()
		return fmt.Errorf("%w: %s", ErrJobGone, id)
	}
	defer release()

	// Fence the persistence flight before the envelope lock so in-flight
	// persists drain; failed deletes reopen it, successful ones seal it.
	persistFlight := s.persistFlightForJob(job)
	flightRelease, flightErr := persistFlight.acquireExclusive(context.Background())
	if flightErr != nil {
		return flightErr
	}
	keepFlightClosed := false
	defer func() {
		if !keepFlightClosed {
			flightRelease()
		}
	}()

	lcSnap := job.lifecycle.StatusSnapshot()
	if lcSnap.IsDeleted {
		return fmt.Errorf("%w: %s", ErrJobGone, id)
	}
	if lcSnap.Status == models.JobStatusRunning {
		return fmt.Errorf("cannot delete running job")
	}

	// Envelope-locked: [row delete + tombstone] serialize against persists.
	envRelease := s.envLocks.Acquire(id)
	if err := s.persistence.DeleteJobFromDB(id); err != nil {
		envRelease()
		return err
	}
	s.tombstones.Mark(id)
	persistFlight.sealExclusive(ErrJobGone)
	keepFlightClosed = true
	// Drop the ID-map entry once tombstoned so deleted jobs do not leak flights;
	// old BatchJob pointers keep their own sealed instance flight.
	s.resetPersistFlight(job.ID)
	envRelease()

	// Row is gone: fence the job, then remove + cancel + clean up.
	job.admission.MarkGone()
	s.mu.Lock()
	delete(s.jobs, models.JobID(id))
	s.mu.Unlock()

	if lcSnap.Status == models.JobStatusPending {
		job.lifecycle.Cancel()
	}
	job.lifecycle.markDeleted()

	// Only jobs cancelled from Pending have a worker goroutine closing done.
	if lcSnap.Status == models.JobStatusPending {
		select {
		case <-job.lifecycle.done:
		case <-time.After(deleteJobPendingDoneTimeout):
			logging.Warnf("DeleteJob: timed out waiting for job %s to finish, proceeding with cleanup", id)
		}
	}

	s.getTempCleaner().CleanJobTempDir(id)

	return nil
}

// persistFlightFor returns the per-job persistence coordinator, lazily
// initializing the map for test-constructed JobStores.
func (s *JobStore) persistFlightFor(id models.JobID) *jobPersistFlight {
	s.persistFlightsMu.Lock()
	defer s.persistFlightsMu.Unlock()
	if s.persistFlights == nil {
		s.persistFlights = make(map[models.JobID]*jobPersistFlight)
	}
	if flight := s.persistFlights[id]; flight != nil {
		return flight
	}
	flight := newJobPersistFlight()
	s.persistFlights[id] = flight
	return flight
}

// persistFlightForJob returns this BatchJob instance's coordinator so a deleted
// pointer cannot join a recreated job that reuses the same ID.
func (s *JobStore) persistFlightForJob(job *BatchJob) *jobPersistFlight {
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.persistFlight == nil {
		job.persistFlight = s.persistFlightFor(job.ID)
	}
	return job.persistFlight
}

// bindPersistFlight makes the compatibility ID map point at the instance
// flight. The BatchJob-owned pointer remains authoritative for persistence,
// so resetting this map cannot make an old pointer join a recreated job.
func (s *JobStore) bindPersistFlight(job *BatchJob) {
	flight := s.persistFlightForJob(job)
	s.persistFlightsMu.Lock()
	if s.persistFlights == nil {
		s.persistFlights = make(map[models.JobID]*jobPersistFlight)
	}
	s.persistFlights[job.ID] = flight
	s.persistFlightsMu.Unlock()
}

func (s *JobStore) resetPersistFlight(id models.JobID) {
	s.persistFlightsMu.Lock()
	delete(s.persistFlights, id)
	s.persistFlightsMu.Unlock()
}

// PersistJob saves a job under its per-job envelope lock, refusing tombstoned
// or deleted jobs so an in-flight persist cannot resurrect a deleted row.
func (s *JobStore) PersistJob(job *BatchJob) error {
	return s.persistFlightForJob(job).do(context.Background(), func() error {
		release := s.envLocks.Acquire(job.ID.String())
		defer release()
		if s.tombstones.Contains(job.ID.String()) || job.Lifecycle().IsDeleted() {
			return fmt.Errorf("%w: %s", ErrJobGone, job.ID.String())
		}
		// The callback snapshots only after acquiring the existing envelope lock;
		// a coalesced follow-up therefore sees the latest completed mutation.
		return s.persistence.PersistJob(job)
	})
}

// PersistJobByID persists a job by ID, returning ErrJobGone or ErrJobNotFound if absent.
func (s *JobStore) PersistJobByID(id string) error {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(id)]
	s.mu.RUnlock()
	if !ok {
		if s.tombstones.Contains(id) {
			return fmt.Errorf("%w: %s", ErrJobGone, id)
		}
		return fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	return s.PersistJob(job)
}

// ListJobs returns read-only status snapshots of all jobs.
func (s *JobStore) ListJobs() []*BatchJobStatus {
	s.mu.RLock()
	jobSnapshots := make([]*BatchJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		jobSnapshots = append(jobSnapshots, job)
	}
	s.mu.RUnlock()

	jobs := make([]*BatchJobStatus, 0, len(jobSnapshots))
	for _, job := range jobSnapshots {
		jobs = append(jobs, job.GetStatus())
	}
	return jobs
}

// CleanupStaleTempDirs removes stale terminal or orphaned temp poster directories.
func (s *JobStore) CleanupStaleTempDirs(ctx context.Context) (int, error) {
	return s.getTempCleaner().CleanupStaleTempDirs(ctx)
}

// getTempCleaner lazily initializes or finishes wiring the TempDirCleaner under sync.Once.
func (s *JobStore) getTempCleaner() *TempDirCleaner {
	s.tempCleanerOnce.Do(func() {
		if s.tempCleaner == nil {
			s.tempCleaner = NewTempDirCleaner(s.fs, s.tempDir, s.jobRepo, WithAdmissionProbe(s.admissionBusy))
		} else if s.tempCleaner.admissionProbe == nil {
			s.tempCleaner.admissionProbe = s.admissionBusy
		}
	})
	return s.tempCleaner
}

// isPastActiveStatus reports whether status is eligible for stale temp cleanup.
func isPastActiveStatus(status models.JobStatus) bool {
	switch status {
	case models.JobStatusOrganized, models.JobStatusFailed,
		models.JobStatusCancelled, models.JobStatusReverted,
		models.JobStatusCompleted:
		return true
	}
	return false
}

// latestInactiveTime returns the most recent past-active timestamp from a Job.
// Returns nil if no inactive timestamp is set.
func latestInactiveTime(job *models.Job) *time.Time {
	var latest *time.Time
	if job.OrganizedAt != nil {
		latest = job.OrganizedAt
	}
	if job.CompletedAt != nil {
		if latest == nil || job.CompletedAt.After(*latest) {
			latest = job.CompletedAt
		}
	}
	if job.RevertedAt != nil {
		if latest == nil || job.RevertedAt.After(*latest) {
			latest = job.RevertedAt
		}
	}
	return latest
}

// StartStaleTempCleanup starts periodic stale temp cleanup and returns its stop channel.
func (s *JobStore) StartStaleTempCleanup() chan struct{} {
	return s.getTempCleaner().StartStaleTempCleanup()
}
