package worker

import (
	"context"
	"errors"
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

type g1CreditOfflineReg struct{}

func (g1CreditOfflineReg) GetInstance(string) (models.Scraper, bool) { return nil, false }
func (g1CreditOfflineReg) GetInstancesByPriorityForInput([]string, string) []models.Scraper {
	return nil
}
func (g1CreditOfflineReg) GetAllInstances() []models.Scraper { return nil }
func (g1CreditOfflineReg) Names() []string                   { return []string{"offline"} }
func (g1CreditOfflineReg) CollectDownloadProxyResolvers([]string) []models.DownloadProxyResolver {
	return nil
}

type g1CreditOfflineScraper struct{}

func (g1CreditOfflineScraper) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	mv := &models.Movie{ID: cmd.MovieID, ContentID: cmd.MovieID, Title: "Synthetic", CreditPolicy: "block"}
	if cmd.MovieID == "SYNTH-001" {
		mv.Credits = []models.MovieCredit{{CreditedName: "Reported Different", Source: "offline", Scraped: models.Actress{DMMID: 910000, FirstName: "Different", LastName: "Reported"}}}
	}
	return &scrape.ScrapeResult{Movie: mv, Status: scrape.StatusCompleted}, nil
}

func TestCreditGateOnlyAttemptsRemainRetryable(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		root := t.TempDir()
		t.Setenv("JAVINIZER_HOME", filepath.Join(root, "appdata"))
		fs := afero.NewOsFs()
		db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "db.sqlite"), LogLevel: "silent"})
		require.NoError(t, err)
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		repos := db.Repositories()
		require.NoError(t, repos.ActressRepo.Create(t.Context(), &models.Actress{DMMID: 910000, FirstName: "Canonical", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}))
		fc, _ := workflow.NewFactoryConfigFromRepos(config.DefaultConfig(nil, nil), g1CreditOfflineReg{}, repos)
		fc.Fs, fc.TemplateEngine, fc.Scraper = fs, template.NewEngine(), g1CreditOfflineScraper{}
		fc.Organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, fc.TemplateEngine, nil)
		fc.NFOGenerator = nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: fc.TemplateEngine})
		factory, err := workflow.NewWorkflowFactory(fc)
		require.NoError(t, err)
		wf, err := factory.NewWorkflow("credit-gate-retry")
		require.NoError(t, err)
		store := NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, filepath.Join(root, "temp"), template.NewEngine(), fs, WithCollisionRepo(repos.CreditCollisionRepo))
		files := []string{filepath.Join(root, "SYNTH-001.mkv")}
		if mixed {
			files = append(files, filepath.Join(root, "SYNTH-002.mkv"))
		}
		matches, ids := map[string]models.FileMatchInfo{}, map[string]string{}
		for i, p := range files {
			id := []string{"SYNTH-001", "SYNTH-002"}[i]
			ids[p] = id
			matches[p] = models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: id}
			require.NoError(t, afero.WriteFile(fs, p, []byte("synthetic"), 0o600))
		}
		deps := NewBatchJobDeps(wf, nil, nil, BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 10 * time.Second, NFOEnabled: true, PosterDisabled: true})
		deps.CollisionRepo, deps.PublicationFence = repos.CreditCollisionRepo, database.NewMovieRepository(db)
		job := store.CreateJob(files, &JobConfig{ID: "credit-gate-retry", Destination: root, BatchJobDeps: deps})
		if err := job.StartScrape(t.Context(), files, ScrapePhaseConfig{MovieIDOverride: ids, FileMatchInfo: matches}); err != nil {
			t.Fatal(err)
		}
		require.NoError(t, job.Wait())
		apply := ApplyPhaseConfig{Destination: root, GenerateNFO: true}
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		apply.RetryFilePaths = []string{files[0]}
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		row := job.GetStatus().Results[files[0]]
		require.True(t, job.GetJobStatus() == models.JobStatusCompleted && row.Status == models.JobStatusFailed && row.ErrorCode == models.FileErrorCodeCreditConflict)
		svc := database.NewCollisionService(db)
		open, _ := svc.Collisions.ListOpenByMovie(t.Context(), "SYNTH-001")
		require.Len(t, open, 1)
		_, err = svc.Resolve(t.Context(), open[0].ID, models.CollisionResolutionKeepIdentity, 0)
		require.NoError(t, err)
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		require.True(t, job.GetJobStatus() == models.JobStatusOrganized && job.GetStatus().Results[files[0]].Status == models.JobStatusCompleted)
		_ = db.Close()
	}
}

type g1BlockedCleanupUpdater struct {
	resultstore.Store
	entered, release chan struct{}
}

func (u *g1BlockedCleanupUpdater) AtomicUpdateFileResultWithProvenanceAfter(path string, tx func(func() error) error, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return u.Store.AtomicUpdateFileResultWithProvenanceAfter(path, func(prepare func() error) error {
		return tx(func() error { close(u.entered); <-u.release; return prepare() })
	}, update)
}

type g1CleanupFenceRepo struct {
	database.MovieRepositoryInterface
	fence func(context.Context, string, int64, func(*models.Movie) error) error
}

func (r *g1CleanupFenceRepo) WithApplyPublicationFence(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
	return r.fence(ctx, id, gen, pub)
}

func g1FailureWritebackFixture(t *testing.T) (applyPhaseInputs, resultstore.Store, *database.DB, string) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "wb.db") + "?_busy_timeout=25", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	mv := &models.Movie{ContentID: "cleanup-movie", ID: "CLEANUP-001", Title: "Original", RenderGeneration: 3}
	require.NoError(t, db.Create(mv).Error)
	fp := filepath.Join(t.TempDir(), "CLEANUP-001.mp4")
	st := resultstore.New(1, []string{fp})
	st.UpdateFileResult(fp, &resultstore.MovieResult{ResultID: "r", Status: models.JobStatusCompleted, Movie: mv, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: mv.ID}})
	st.SetProvenance(fp, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "original"}})
	in := makeApplyInputs(&stubApplyWorkflow{})
	in.Updater, in.MovieRepo, in.Results = st, database.NewMovieRepository(db), st.CloneResults()
	in.Provenance = map[string]*resultstore.ProvenanceData{fp: st.GetProvenance(fp)}
	return in, st, db, fp
}

func g1InterpretCleanupFailure(ctx context.Context, in applyPhaseInputs, fp string) applyFileOutcome {
	s := in.Results[fp]
	return interpretApplyResult(fp, s.Movie, time.Now(), 20*time.Millisecond, in, ApplyPhaseConfig{}, ctx, &ApplyFileContext{FilePath: fp, Movie: s.Movie, MovieResult: s, Match: s.FileMatchInfo, reviewBaseline: s.Movie.Clone(), PersistedMovie: true, PublicationGeneration: s.Movie.RenderGeneration}, nil, ctx.Err())
}

func TestApplyFailureWritebackAndLockOrder(t *testing.T) {
	orig := applyFailureWritebackTimeout
	applyFailureWritebackTimeout = 200 * time.Millisecond
	t.Cleanup(func() { applyFailureWritebackTimeout = orig })

	for _, mode := range []string{"before-store-lock", "after-prepare", "real-store-mutex"} {
		in, st, db, path := g1FailureWritebackFixture(t)
		pool, _ := db.DB.DB()
		pool.SetMaxOpenConns(1)
		before, bCnt := st.SnapshotForStatus()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ent, rel := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(rel) }) }
		defer unblock()
		fenceCtx, holdDone := make(chan context.Context, 1), make(chan error, 1)
		repo := database.NewMovieRepository(db)
		in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(wCtx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
			return repo.WithApplyPublicationFence(wCtx, id, gen, func(mv *models.Movie) error {
				if mode == "real-store-mutex" {
					go func() {
						holdDone <- st.AtomicUpdateFileResultWithProvenance(path, func(c *resultstore.MovieResult, p *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
							close(ent)
							<-rel
							return c, p, nil
						})
					}()
					<-ent
					fenceCtx <- wCtx
					return pub(mv)
				}
				fenceCtx <- wCtx
				err := pub(mv)
				if mode == "after-prepare" {
					close(ent)
					<-rel
				}
				return err
			})
		}}
		if mode == "before-store-lock" {
			in.Updater = &g1BlockedCleanupUpdater{Store: st, entered: ent, release: rel}
		}
		done := make(chan applyFileOutcome, 1)
		go func() { done <- g1InterpretCleanupFailure(ctx, in, path) }()
		g1WaitCh(t, ent)
		cCtx := <-fenceCtx
		<-cCtx.Done()
		require.ErrorIs(t, cCtx.Err(), context.DeadlineExceeded)
		conn, err := pool.Conn(t.Context())
		require.NoError(t, err)
		require.NoError(t, conn.Close())
		wCtx, wCan := context.WithTimeout(t.Context(), time.Second)
		origMv := before.Results[path].Movie
		require.NoError(t, db.WithContext(wCtx).Model(&models.Movie{}).Where("content_id = ?", origMv.ContentID).UpdateColumn("render_generation", origMv.RenderGeneration+1).Error)
		wCan()
		unblock()
		if mode == "real-store-mutex" {
			require.NoError(t, <-holdDone)
		}
		assert.True(t, (<-done).Cancelled)
		after, aCnt := st.SnapshotForStatus()
		assert.Equal(t, before, after)
		assert.Equal(t, bCnt, aCnt)
	}

	in, st, db, path := g1FailureWritebackFixture(t)
	pool, _ := db.DB.DB()
	pool.SetMaxOpenConns(1)
	held, err := pool.Conn(context.Background())
	require.NoError(t, err)
	ent := make(chan struct{})
	repo := database.NewMovieRepository(db)
	in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
		close(ent)
		return repo.WithApplyPublicationFence(ctx, id, gen, pub)
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan applyFileOutcome, 1)
	go func() { done <- g1InterpretCleanupFailure(ctx, in, path) }()
	<-ent
	readDone := make(chan struct{})
	go func() { _ = st.SnapshotData(); close(readDone) }()
	g1WaitCh(t, readDone)
	require.NoError(t, held.Close())
	assert.True(t, (<-done).Cancelled)

	inS, stS, _, fpS := g1FailureWritebackFixture(t)
	beforeS, _ := stS.GetMovieResult(fpS)
	outM := beforeS.Movie.Clone()
	outM.Title = "Must not publish"
	interpretApplyResult(fpS, beforeS.Movie, time.Now(), time.Second, inS, ApplyPhaseConfig{}, ctx, &ApplyFileContext{FilePath: fpS, Match: beforeS.FileMatchInfo, MovieResult: beforeS, PersistedMovie: true, PublicationGeneration: beforeS.Movie.RenderGeneration}, &workflow.ApplyResult{Movie: outM}, nil)
	finS, _ := stS.GetMovieResult(fpS)
	assert.Equal(t, beforeS, finS)

	now := time.Now()
	mkG := func() *resultstore.MovieResult {
		return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/s/S.mkv", MovieID: "S"}, Movie: &models.Movie{ID: "S", ContentID: "s"}, Status: models.JobStatusFailed, ErrorCode: "blocked", Error: "apply blocked by an open credit collision", EndedAt: &now}
	}
	for _, s := range []models.JobStatus{models.JobStatusCompleted, models.JobStatusCancelled, models.JobStatusRunning} {
		b := mkG()
		c := b.Clone()
		c.Status = s
		clearPriorCreditGateError(c, b)
		require.Equal(t, "blocked", c.ErrorCode)
	}
	b := mkG()
	c := b.Clone()
	clearPriorCreditGateError(c, b)
	require.True(t, c.ErrorCode == "" && b.ErrorCode == "blocked")
}

func TestStagedApplyFailureFenceFallbacksAndStaleOutcome(t *testing.T) {
	for _, mode := range []string{"nil-movie", "blank-content-id", "unpersisted-missing", "persisted-missing", "stale-after-prepare"} {
		in, st, db, path := g1FailureWritebackFixture(t)
		mv := in.Results[path].Movie.Clone()
		var afc *ApplyFileContext
		switch mode {
		case "nil-movie":
			mv = nil
		case "blank-content-id":
			mv.ContentID = " "
		case "unpersisted-missing", "persisted-missing":
			require.NoError(t, db.Where("content_id = ?", mv.ContentID).Delete(&models.Movie{}).Error)
			if mode == "persisted-missing" {
				afc = &ApplyFileContext{PersistedMovie: true, PublicationGeneration: mv.RenderGeneration}
			}
		case "stale-after-prepare":
			repo := database.NewMovieRepository(db)
			in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
				return repo.WithApplyPublicationFence(ctx, id, gen, func(live *models.Movie) error {
					if err := pub(live); err != nil {
						return err
					}
					return database.ErrApplyPublicationStale
				})
			}}
		}
		before, bCnt := st.SnapshotForStatus()
		err := updateApplyFailureWithPublicationFence(context.Background(), in, mv, afc, path, func(c *resultstore.MovieResult, p *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			c.Status = models.JobStatusFailed
			return c, p, nil
		})
		after, aCnt := st.SnapshotForStatus()
		assert.Equal(t, mode == "persisted-missing", errors.Is(err, errApplyPublicationFence))
		if mode == "persisted-missing" || mode == "stale-after-prepare" {
			assert.Equal(t, before, after)
			assert.Equal(t, bCnt, aCnt)
		} else {
			assert.True(t, err == nil && after.Results[path].Status == models.JobStatusFailed && after.Results[path].Revision == before.Results[path].Revision+1 && aCnt.Failed == 1)
		}
	}
}
