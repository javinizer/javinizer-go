package worker

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type creditGateOfflineRegistry struct{}

func (creditGateOfflineRegistry) GetInstance(string) (models.Scraper, bool) { return nil, false }
func (creditGateOfflineRegistry) GetInstancesByPriorityForInput([]string, string) []models.Scraper {
	return nil
}
func (creditGateOfflineRegistry) GetAllInstances() []models.Scraper { return nil }
func (creditGateOfflineRegistry) Names() []string                   { return []string{"offline"} }
func (creditGateOfflineRegistry) CollectDownloadProxyResolvers([]string) []models.DownloadProxyResolver {
	return nil
}

type creditGateOfflineScraper struct{}

func (creditGateOfflineScraper) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	movie := &models.Movie{ID: cmd.MovieID, ContentID: cmd.MovieID, Title: "Synthetic", CreditPolicy: "block"}
	if cmd.MovieID == "SYNTH-001" {
		movie.Credits = []models.MovieCredit{{CreditedName: "Reported Different", Source: "offline", Scraped: models.Actress{DMMID: 910000, FirstName: "Different", LastName: "Reported"}}}
	}
	return &scrape.ScrapeResult{Movie: movie, Status: scrape.StatusCompleted}, nil
}

func TestCreditGateOnlyAttemptsRemainRetryable(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "all-blocked", true: "mixed-subset-reblocked"}[mixed], func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("JAVINIZER_HOME", filepath.Join(root, "appdata"))
			fs := afero.NewOsFs()
			db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "db.sqlite"), LogLevel: "silent"})
			require.NoError(t, err)
			defer db.Close()
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			repos := db.Repositories()
			require.NoError(t, repos.ActressRepo.Create(t.Context(), &models.Actress{DMMID: 910000, FirstName: "Canonical", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}))
			fc, _ := workflow.NewFactoryConfigFromRepos(config.DefaultConfig(nil, nil), creditGateOfflineRegistry{}, repos)
			fc.Fs = fs
			fc.TemplateEngine = template.NewEngine()
			fc.Scraper = creditGateOfflineScraper{}
			fc.Organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, fc.TemplateEngine, nil)
			fc.NFOGenerator = nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: fc.TemplateEngine})
			factory, err := workflow.NewWorkflowFactory(fc)
			require.NoError(t, err)
			wf, err := factory.NewWorkflow("credit-gate-retry")
			require.NoError(t, err)
			cfg := BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 10 * time.Second, NFOEnabled: true, PosterDisabled: true}
			store := NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, filepath.Join(root, "temp"), template.NewEngine(), fs, WithCollisionRepo(repos.CreditCollisionRepo))
			files := []string{filepath.Join(root, "SYNTH-001.mkv")}
			if mixed {
				files = append(files, filepath.Join(root, "SYNTH-002.mkv"))
			}
			matches := map[string]models.FileMatchInfo{}
			ids := map[string]string{}
			for i, path := range files {
				id := []string{"SYNTH-001", "SYNTH-002"}[i]
				ids[path] = id
				matches[path] = models.FileMatchInfo{Path: path, Name: filepath.Base(path), Extension: ".mkv", MovieID: id}
				require.NoError(t, afero.WriteFile(fs, path, []byte("synthetic payload"), 0600))
			}
			deps := NewBatchJobDeps(wf, nil, nil, cfg)
			deps.CollisionRepo = repos.CreditCollisionRepo
			deps.PublicationFence = database.NewMovieRepository(db)
			job := store.CreateJob(files, &JobConfig{ID: "credit-gate-retry", Destination: root, BatchJobDeps: deps})
			require.NoError(t, job.StartScrape(t.Context(), files, ScrapePhaseConfig{MovieIDOverride: ids, FileMatchInfo: matches}))
			require.NoError(t, job.Wait())
			apply := ApplyPhaseConfig{Destination: root, GenerateNFO: true, OrganizeOptions: workflow.OrganizeOptions{MoveFiles: false}}
			require.NoError(t, job.StartApply(t.Context(), apply))
			require.NoError(t, job.Wait())
			require.Equal(t, models.JobStatusCompleted, job.GetJobStatus())
			apply.RetryFilePaths = []string{files[0]}
			require.NoError(t, job.StartApply(t.Context(), apply))
			require.NoError(t, job.Wait())
			require.Equal(t, models.JobStatusCompleted, job.GetJobStatus())
			row := job.GetStatus().Results[files[0]]
			require.Equal(t, models.JobStatusFailed, row.Status)
			require.Equal(t, models.FileErrorCodeCreditConflict, row.ErrorCode)
			service := database.NewCollisionService(db)
			open, err := service.Collisions.ListOpenByMovie(t.Context(), "SYNTH-001")
			require.NoError(t, err)
			require.Len(t, open, 1)
			_, err = service.Resolve(t.Context(), open[0].ID, models.CollisionResolutionKeepIdentity, 0)
			require.NoError(t, err)
			require.NoError(t, job.StartApply(t.Context(), apply))
			require.NoError(t, job.Wait())
			require.Equal(t, models.JobStatusOrganized, job.GetJobStatus())
			require.Equal(t, models.JobStatusCompleted, job.GetStatus().Results[files[0]].Status)
		})
	}
}

// Delays the actual store lock after the DB fence has admitted publication.
// The old Atomic method reproduces the original bug; the staged seam exercises
// the identical scheduling point without making candidate state observable.
type blockedCleanupUpdater struct {
	resultstore.Store
	entered chan struct{}
	release chan struct{}
}

func (u *blockedCleanupUpdater) AtomicUpdateFileResultWithProvenance(path string, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	close(u.entered)
	<-u.release
	return u.Store.AtomicUpdateFileResultWithProvenance(path, update)
}

func (u *blockedCleanupUpdater) AtomicUpdateFileResultWithProvenanceAfter(path string, transaction func(func() error) error, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return u.Store.AtomicUpdateFileResultWithProvenanceAfter(path, func(prepare func() error) error {
		return transaction(func() error {
			close(u.entered)
			<-u.release
			return prepare()
		})
	}, update)
}

func TestApplyFailureWritebackDiscardsExpiredTransaction(t *testing.T) {
	origTimeout := applyFailureWritebackTimeout
	applyFailureWritebackTimeout = 200 * time.Millisecond
	t.Cleanup(func() { applyFailureWritebackTimeout = origTimeout })

	for _, mode := range []string{"before-store-lock", "after-prepare"} {
		t.Run(mode, func(t *testing.T) {
			inputs, store, db, path := newFailureWritebackFixture(t)
			pool, err := db.DB.DB()
			require.NoError(t, err)
			// Context cancellation starts database/sql's asynchronous rollback;
			// it does not signal that SQLite has released its writer. Reusing a
			// single connection makes the generation update wait for completed
			// rollback instead of racing it on a second connection's busy timeout.
			pool.SetMaxOpenConns(1)
			before, beforeCounts := store.SnapshotForStatus()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			fenceCtx := make(chan context.Context, 1)
			repo := database.NewMovieRepository(db)
			inputs.MovieRepo = &cleanupFenceRepository{MovieRepositoryInterface: repo,
				fence: func(writeCtx context.Context, id string, gen int64, publish func(*models.Movie) error) error {
					fenceCtx <- writeCtx
					return repo.WithApplyPublicationFence(writeCtx, id, gen, func(movie *models.Movie) error {
						err := publish(movie)
						if mode == "after-prepare" {
							close(entered)
							<-release
						}
						return err
					})
				}}
			if mode == "before-store-lock" {
				inputs.Updater = &blockedCleanupUpdater{Store: store, entered: entered, release: release}
			}
			done := make(chan applyFileOutcome, 1)
			go func() { done <- interpretCleanupFailure(ctx, inputs, path) }()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("publication was not admitted")
			}
			// Synchronize on actual expiry rather than sleeping for an estimate.
			cleanupCtx := <-fenceCtx
			<-cleanupCtx.Done()
			require.ErrorIs(t, cleanupCtx.Err(), context.DeadlineExceeded)
			// Wait for rollback to release the sole connection before starting
			// the generation write's budget. Cancellation can precede release.
			released, err := pool.Conn(t.Context())
			require.NoError(t, err)
			require.NoError(t, released.Close())
			writeCtx, writeCancel := context.WithTimeout(context.Background(), time.Second)
			defer writeCancel()
			original := before.Results[path].Movie
			require.NoError(t, db.WithContext(writeCtx).Model(&models.Movie{}).Where("content_id = ?", original.ContentID).
				UpdateColumn("render_generation", original.RenderGeneration+1).Error, "generation advances after rollback releases the connection, before publisher release")
			unblock()
			select {
			case outcome := <-done:
				assert.True(t, outcome.Cancelled)
			case <-time.After(time.Second):
				t.Fatal("cleanup did not return after releasing the callback")
			}
			after, afterCounts := store.SnapshotForStatus()
			t.Logf("generation advanced after actual cleanup expiry; result revision %d -> %d, status %s -> %s", before.Results[path].Revision, after.Results[path].Revision, before.Results[path].Status, after.Results[path].Status)
			assert.Equal(t, before, after, "rolled-back transaction must never expose provisional result/provenance/revision")
			assert.Equal(t, beforeCounts, afterCounts)
		})
	}
}

func TestApplyFailureWritebackDoesNotInvertDatabaseStoreLocks(t *testing.T) {
	inputs, store, db, path := newFailureWritebackFixture(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	held, err := pool.Conn(context.Background())
	require.NoError(t, err)
	defer held.Close()
	entered := make(chan struct{})
	repo := database.NewMovieRepository(db)
	inputs.MovieRepo = &cleanupFenceRepository{MovieRepositoryInterface: repo,
		fence: func(ctx context.Context, id string, gen int64, publish func(*models.Movie) error) error {
			close(entered)
			return repo.WithApplyPublicationFence(ctx, id, gen, publish)
		}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan applyFileOutcome, 1)
	go func() { done <- interpretCleanupFailure(ctx, inputs, path) }()
	<-entered
	readDone := make(chan struct{})
	go func() { _ = store.SnapshotData(); close(readDone) }()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("DB wait must not hold the store lock needed by another transaction's envelope snapshot")
	}
	require.NoError(t, held.Close())
	select {
	case outcome := <-done:
		assert.True(t, outcome.Cancelled)
	case <-time.After(time.Second):
		t.Fatal("cleanup did not finish after the DB connection became available")
	}
}

func TestStagedApplyFailureFenceFallbacksAndStaleOutcome(t *testing.T) {
	for _, mode := range []string{"nil-movie", "blank-content-id", "unpersisted-missing", "persisted-missing", "stale-after-prepare"} {
		t.Run(mode, func(t *testing.T) {
			inputs, store, db, path := newFailureWritebackFixture(t)
			movie := inputs.Results[path].Movie.Clone()
			var afc *ApplyFileContext
			switch mode {
			case "nil-movie":
				movie = nil
			case "blank-content-id":
				movie.ContentID = " "
			case "unpersisted-missing", "persisted-missing":
				require.NoError(t, db.Where("content_id = ?", movie.ContentID).Delete(&models.Movie{}).Error)
				if mode == "persisted-missing" {
					afc = &ApplyFileContext{PersistedMovie: true, PublicationGeneration: movie.RenderGeneration}
				}
			case "stale-after-prepare":
				repo := database.NewMovieRepository(db)
				inputs.MovieRepo = &cleanupFenceRepository{MovieRepositoryInterface: repo,
					fence: func(ctx context.Context, id string, gen int64, publish func(*models.Movie) error) error {
						return repo.WithApplyPublicationFence(ctx, id, gen, func(live *models.Movie) error {
							if err := publish(live); err != nil {
								return err
							}
							return database.ErrApplyPublicationStale
						})
					}}
			}
			before, beforeCounts := store.SnapshotForStatus()
			err := updateApplyFailureWithPublicationFence(context.Background(), inputs, movie, afc, path,
				func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
					current.Status = models.JobStatusFailed
					return current, prov, nil
				})
			after, counts := store.SnapshotForStatus()
			if mode == "persisted-missing" {
				require.ErrorIs(t, err, errApplyPublicationFence)
			} else {
				require.NoError(t, err)
			}
			if mode == "persisted-missing" || mode == "stale-after-prepare" {
				assert.Equal(t, before, after)
				assert.Equal(t, beforeCounts, counts)
			} else {
				assert.Equal(t, models.JobStatusFailed, after.Results[path].Status)
				assert.Equal(t, before.Results[path].Revision+1, after.Results[path].Revision)
				assert.Equal(t, 1, counts.Failed)
			}
		})
	}
}

func TestApplyFailureWritebackWaitingOnRealStoreMutexNeverPublishesExpiredTransaction(t *testing.T) {
	origTimeout := applyFailureWritebackTimeout
	applyFailureWritebackTimeout = 200 * time.Millisecond
	t.Cleanup(func() { applyFailureWritebackTimeout = origTimeout })

	inputs, store, db, path := newFailureWritebackFixture(t)
	pool, err := db.DB.DB()
	require.NoError(t, err)
	// The generation update must wait for database/sql to finish rollback,
	// not race the canceled transaction's writer on another connection.
	pool.SetMaxOpenConns(1)
	before, counts := store.SnapshotForStatus()
	held, release, holderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	fenceContext := make(chan context.Context, 1)
	repo := database.NewMovieRepository(db)
	inputs.MovieRepo = &cleanupFenceRepository{MovieRepositoryInterface: repo, fence: func(ctx context.Context, id string, generation int64, publish func(*models.Movie) error) error {
		return repo.WithApplyPublicationFence(ctx, id, generation, func(m *models.Movie) error {
			go func() {
				holderDone <- store.AtomicUpdateFileResultWithProvenance(path, func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
					close(held)
					<-release
					return current, prov, nil
				})
			}()
			<-held
			fenceContext <- ctx
			return publish(m)
		})
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan applyFileOutcome, 1)
	go func() { done <- interpretCleanupFailure(ctx, inputs, path) }()
	var writeCtx context.Context
	select {
	case writeCtx = <-fenceContext:
	case <-time.After(2 * time.Second):
		t.Fatal("fence not entered")
	}
	select {
	case <-writeCtx.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("failure cleanup context did not expire")
	}
	require.ErrorIs(t, writeCtx.Err(), context.DeadlineExceeded)
	// Rollback may finish after cancellation. Give the generation write its
	// own budget only after the sole transaction connection is released.
	released, err := pool.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, released.Close())
	advanceCtx, advanceCancel := context.WithTimeout(t.Context(), time.Second)
	defer advanceCancel()
	require.NoError(t, db.WithContext(advanceCtx).Model(&models.Movie{}).Where("content_id = ?", before.Results[path].Movie.ContentID).UpdateColumn("render_generation", 4).Error)
	unblock()
	select {
	case err := <-holderDone:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("store mutex holder did not return")
	}
	select {
	case result := <-done:
		require.True(t, result.Cancelled)
	case <-time.After(time.Second):
		t.Fatal("late cleanup did not return")
	}
	after, afterCounts := store.SnapshotForStatus()
	require.Equal(t, before, after)
	require.Equal(t, counts, afterCounts)
}

func newFailureWritebackFixture(t *testing.T) (applyPhaseInputs, resultstore.Store, *database.DB, string) {
	t.Helper()
	db, err := database.New(&database.Config{
		Type: "sqlite", DSN: filepath.Join(t.TempDir(), "writeback.db") + "?_busy_timeout=25", LogLevel: "silent",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	movie := &models.Movie{ContentID: "cleanup-movie", ID: "CLEANUP-001", Title: "Original title", RenderGeneration: 3}
	require.NoError(t, db.Create(movie).Error)
	filePath := filepath.Join(t.TempDir(), "CLEANUP-001.mp4")
	store := resultstore.New(1, []string{filePath})
	store.UpdateFileResult(filePath, &resultstore.MovieResult{
		ResultID: "cleanup-result", Status: models.JobStatusCompleted, Movie: movie,
		PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movie.ID},
	})
	store.SetProvenance(filePath, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "original"}})
	inputs := makeApplyInputs(&stubApplyWorkflow{})
	inputs.Updater = store
	inputs.MovieRepo = database.NewMovieRepository(db)
	inputs.Results = store.CloneResults()
	inputs.Provenance = map[string]*resultstore.ProvenanceData{filePath: store.GetProvenance(filePath)}
	return inputs, store, db, filePath
}

func interpretCleanupFailure(ctx context.Context, inputs applyPhaseInputs, filePath string) applyFileOutcome {
	snapshot := inputs.Results[filePath]
	afc := &ApplyFileContext{
		FilePath: filePath, Movie: snapshot.Movie, MovieResult: snapshot,
		Match: snapshot.FileMatchInfo, reviewBaseline: snapshot.Movie.Clone(),
		PersistedMovie: true, PublicationGeneration: snapshot.Movie.RenderGeneration,
	}
	return interpretApplyResult(filePath, snapshot.Movie, time.Now(), 20*time.Millisecond,
		inputs, ApplyPhaseConfig{}, ctx, afc, nil, ctx.Err())
}

type cleanupFenceRepository struct {
	database.MovieRepositoryInterface
	fence func(context.Context, string, int64, func(*models.Movie) error) error
}

func (r *cleanupFenceRepository) WithApplyPublicationFence(ctx context.Context, id string, generation int64, publish func(*models.Movie) error) error {
	return r.fence(ctx, id, generation, publish)
}

func TestApplySuccessWritebackRetainsCancelledContextFence(t *testing.T) {
	inputs, store, _, filePath := newFailureWritebackFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before, err := store.GetMovieResult(filePath)
	require.NoError(t, err)
	phaseOut := before.Movie.Clone()
	phaseOut.Title = "Must not publish"
	afc := &ApplyFileContext{FilePath: filePath, Match: before.FileMatchInfo, MovieResult: before,
		PersistedMovie: true, PublicationGeneration: before.Movie.RenderGeneration}
	interpretApplyResult(filePath, before.Movie, time.Now(), time.Second, inputs, ApplyPhaseConfig{}, ctx, afc,
		&workflow.ApplyResult{Movie: phaseOut}, nil)
	final, err := store.GetMovieResult(filePath)
	require.NoError(t, err)
	assert.Equal(t, before, final)
}

func legacyGateFailureResult() *resultstore.MovieResult {
	now := time.Now()
	return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/synthetic/SYNTH-001.mkv", MovieID: "SYNTH-001"}, Movie: &models.Movie{ID: "SYNTH-001", ContentID: "synthetic-001"}, Status: models.JobStatusFailed, ErrorCode: "blocked", Error: "apply blocked by an open credit collision", EndedAt: &now}
}

func TestLegacyCreditGateDischargeRequiresUnchangedLiveDiagnostic(t *testing.T) {
	for _, status := range []models.JobStatus{models.JobStatusCompleted, models.JobStatusCancelled, models.JobStatusRunning} {
		t.Run(string(status), func(t *testing.T) {
			baseline := legacyGateFailureResult()
			current := baseline.Clone()
			current.Status = status
			clearPriorCreditGateError(current, baseline)
			require.Equal(t, "blocked", current.ErrorCode)
			require.Equal(t, baseline.Error, current.Error)
			require.Equal(t, status, current.Status)
		})
	}
	baseline := legacyGateFailureResult()
	current := baseline.Clone()
	clearPriorCreditGateError(current, baseline)
	require.Empty(t, current.ErrorCode)
	require.Equal(t, baseline.Error, current.Error)
	require.Equal(t, baseline.Status, current.Status)
	require.Equal(t, "blocked", baseline.ErrorCode)
}

type recordingAtomicStore struct {
	resultstore.Store
	calls []string
}

func (s *recordingAtomicStore) CommitResultAndProvenance(path string, result *resultstore.MovieResult, revision uint64, prov *resultstore.ProvenanceData) error {
	s.calls = append(s.calls, "commit_atomic")
	return s.Store.CommitResultAndProvenance(path, result, revision, prov)
}

var _ resultstore.Store = (*recordingAtomicStore)(nil)
