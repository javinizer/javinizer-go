package worker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/javinizer/javinizer-go/internal/poster"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type vanishOnOpenWitnessFS struct {
	afero.Fs
	vanishName string
}

func (f *vanishOnOpenWitnessFS) Open(name string) (afero.File, error) {
	if filepath.Base(name) == f.vanishName {
		return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
	}
	return f.Fs.Open(name)
}

func TestScanJSONWitnessDir_IgnoresConcurrentENOENT(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-TOCTOU"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-AAA-1.json"), []byte(`{"poster_id":"AAA-1"}`), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, ".promote-ZZZ-9.json"), []byte(`{"poster_id":"ZZZ-9"}`), 0o644))

	fs := &vanishOnOpenWitnessFS{Fs: base, vanishName: ".promote-AAA-1.json"}
	hit, err := poster.HasPendingPromoteWitness(fs, dir, "ZZZ-9")
	require.NoError(t, err)
	assert.True(t, hit)

	hitOther, err := poster.HasPendingPromoteWitness(fs, dir, "OTHER-1")
	require.NoError(t, err)
	assert.False(t, hitOther)
}

type failMkdirPosterFS struct {
	afero.Fs
	err error
}

func (f *failMkdirPosterFS) MkdirAll(path string, perm os.FileMode) error {
	if strings.Contains(path, "posters") {
		return f.err
	}
	return f.Fs.MkdirAll(path, perm)
}

func TestUpdateMovieFamily_RekeyCreatesMissingPosterDirOnOsFs(t *testing.T) {
	tempDir := t.TempDir()
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "OLD-OS-1", "")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{
		fs:      afero.NewOsFs(),
		tempDir: tempDir,
		jobID:   "JOB-OS-1",
	})
	m := &LockedMovieOps{pe: pe, movieID: "OLD-OS-1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "NEW-OS-1"}))

	res, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	assert.Equal(t, "NEW-OS-1", res.Movie.ID)
	_, statErr := os.Stat(filepath.Join(tempDir, "posters", "JOB-OS-1", ".rekey-OLD-OS-1.json"))
	assert.True(t, os.IsNotExist(statErr))
}

func TestUpdateMovieFamily_RekeyMkdirFailureReturnsError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "OLD-MK-1", "")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{
		fs:      &failMkdirPosterFS{Fs: afero.NewMemMapFs(), err: errors.New("mkdir denied")},
		tempDir: "/tmp",
		jobID:   "JOB-MK-1",
	})
	m := &LockedMovieOps{pe: pe, movieID: "OLD-MK-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "NEW-MK-1"})
	require.ErrorContains(t, err, "poster rekey witness dir")
	require.ErrorContains(t, err, "mkdir denied")
}

func TestUpdateMovieFamily_RollsBackRelocatedPostersWhenEvictWitnessFails(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-EVF")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "OLD-EV-1-full.jpg"), []byte("full-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "OLD-EV-1.jpg"), []byte("crop-bytes"), 0o644))

	fs := failWriteOpenFS{Fs: base, failSuffix: ".evict-NEW-EV-1.json.tmp"}
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-evf",
		Status:   models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "OLD-EV-1",
			Poster: models.PosterState{
				PosterURL:        "https://old.example/poster.jpg",
				CroppedPosterURL: "/api/v1/temp/posters/JOB-EVF/OLD-EV-1.jpg",
			},
		},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-EV-1"},
	})
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-EVF"})

	m := &LockedMovieOps{pe: pe, movieID: "OLD-EV-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{
		ID: "NEW-EV-1",
		Poster: models.PosterState{
			PosterURL: "https://new.example/poster.jpg",
		},
	})
	require.ErrorContains(t, err, "stale poster eviction witness")

	oldFull, rerr := afero.ReadFile(base, filepath.Join(dir, "OLD-EV-1-full.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, []byte("full-bytes"), oldFull)
	oldCrop, rerr := afero.ReadFile(base, filepath.Join(dir, "OLD-EV-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, []byte("crop-bytes"), oldCrop)

	_, newErr := base.Stat(filepath.Join(dir, "NEW-EV-1.jpg"))
	assert.True(t, os.IsNotExist(newErr))
	_, witnessErr := base.Stat(filepath.Join(dir, ".rekey-OLD-EV-1.json"))
	assert.True(t, os.IsNotExist(witnessErr))

	rollbackRelocatedPosterPair(nil, nil, "")
}

func TestPublishRecoveryFailure_LocksAliasAndCanonicalID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-rec-1",
		Status:        models.JobStatusRunning,
		Movie:         &models.Movie{ID: "CANON-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
	})
	var lockedIDs []string
	rc := recoveryContext{
		filePath: "/f/a.mp4",
		fmi:      models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
		movie:    &models.Movie{ID: "CANON-1"},
		updater:  store,
		family: newMovieFamily(store, lockerFunc(func(movieIDs []string) func() {
			lockedIDs = append([]string(nil), movieIDs...)
			return func() {}
		}), nil, "", ""),
	}
	publishRecoveryFailure(rc, "boom")
	assert.ElementsMatch(t, []string{"ALIAS-1", "CANON-1"}, lockedIDs)
}

func TestReconcileParkedPosterBackups_EvictWitnessAndCaseInsensitiveBelt(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-BELT"
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	evictPayload, err := json.Marshal(poster.EvictWitness{OldID: "MixedCase-1", NewSourceURL: "https://new/p.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-mixedcase-1.json"), evictPayload, 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MIXEDCASE-1.jpg.dlbak"), []byte("evicted-old"), 0o644))

	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-bad%ZZ.json"), []byte("{not-json"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "BAD%ZZ.jpg.dlbak"), []byte("bad-escape-old"), 0o644))

	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-case-2.json"), []byte(`{"poster_id":"Case-2"}`), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CASE-2.jpg.dlbak"), []byte("promote-old"), 0o644))

	cleaner := &TempDirCleaner{fs: fs}
	healed := cleaner.reconcileParkedPosterBackups(context.Background(), "JOB-BELT", dir)
	assert.Equal(t, 0, healed)

	_, err = fs.Stat(filepath.Join(dir, "MIXEDCASE-1.jpg"))
	assert.True(t, os.IsNotExist(err))
	_, err = fs.Stat(filepath.Join(dir, "MIXEDCASE-1.jpg.dlbak"))
	assert.NoError(t, err)

	_, err = fs.Stat(filepath.Join(dir, "BAD%ZZ.jpg"))
	assert.True(t, os.IsNotExist(err))
	_, err = fs.Stat(filepath.Join(dir, "CASE-2.jpg"))
	assert.True(t, os.IsNotExist(err))
}

func TestJobStore_CreateJobWiresDepsBeforePublishAndPersistsThroughFlight(t *testing.T) {
	_, jobRepo := setupWorkerProfileTestDB(t)
	store := NewJobStore(jobRepo, nil, nil, t.TempDir(), nil, nil, WithSkipStartupRecovery())
	store.tombstones.Mark("recreated-job")

	job := store.CreateJobBatch([]string{"/f/a.mp4"}, &JobConfig{ID: "recreated-job"})
	require.NotNil(t, job)
	assert.False(t, store.tombstones.Contains("recreated-job"))
	assert.NotNil(t, job.posterEditor.currentEnv())
	assert.NotNil(t, job.persistFlight)

	row, err := jobRepo.FindByID(context.Background(), "recreated-job")
	require.NoError(t, err)
	assert.Equal(t, "recreated-job", row.ID)
}

func TestJobLifecycle_DoneRaceWithStartApply(t *testing.T) {
	store := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery())
	job := store.CreateJobBatch([]string{"/f/a.mp4"})
	job.lifecycle.MarkCompleted()

	started := make(chan struct{})
	release := make(chan struct{})
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
		close(started)
		<-release
		inputs.Lifecycle.MarkOrganized()
	})

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					_ = job.lifecycle.Done()
				}
			}
		}()
	}

	require.NoError(t, job.controller.StartApply(context.Background(), ApplyPhaseConfig{
		Workflow: &stubForceRefreshWorkflow{},
	}))
	<-started
	close(release)
	require.NoError(t, job.controller.Wait())
	close(stopReaders)
	wg.Wait()
}

func TestStartApply_ProfileMismatchPreservesConcurrentCancel(t *testing.T) {
	for _, persistErr := range []error{nil, errors.New("cancel persist failed")} {
		name := "persist_ok"
		if persistErr != nil {
			name = "persist_err"
		}
		t.Run(name, func(t *testing.T) {
			store := NewJobStore(nil, nil, nil, "", nil, nil, WithSkipStartupRecovery())
			job := store.CreateJobBatch([]string{"/video/A.mp4"}, &JobConfig{ProfileID: "prof-a"})
			job.lifecycle.MarkCompleted()

			persistStarted := make(chan struct{})
			releasePersist := make(chan struct{})
			var persistCalls int
			var persistMu sync.Mutex
			job.mu.Lock()
			job.deps.PersistFn = func() error {
				persistMu.Lock()
				persistCalls++
				call := persistCalls
				persistMu.Unlock()
				if call == 1 {
					close(persistStarted)
					<-releasePersist
					return errors.New("set profile failed")
				}
				return persistErr
			}
			job.mu.Unlock()

			swapErrCh := make(chan error, 1)
			go func() {
				swapErrCh <- job.controller.SetProfileID("prof-b")
			}()
			<-persistStarted

			expected := "prof-b"
			applyErrCh := make(chan error, 1)
			go func() {
				applyErrCh <- job.controller.StartApply(context.Background(), ApplyPhaseConfig{
					ExpectedProfileID: &expected,
					Workflow:          &stubForceRefreshWorkflow{},
				})
			}()

			require.Eventually(t, func() bool {
				job.admission.mu.Lock()
				waiting := job.admission.pendingPhase > 0
				job.admission.mu.Unlock()
				return waiting
			}, 2*time.Second, 5*time.Millisecond)

			job.lifecycle.mu.Lock()
			job.lifecycle.cancelled = true
			job.lifecycle.Status = models.JobStatusCancelled
			job.lifecycle.CompletedAt = nowTimePtr()
			job.lifecycle.closeDoneIfOpen()
			job.lifecycle.mu.Unlock()

			close(releasePersist)

			require.Error(t, <-swapErrCh)
			require.ErrorIs(t, <-applyErrCh, ErrApplyProfileMismatch)
			require.ErrorContains(t, job.controller.Wait(), "cancelled")

			snap := job.lifecycle.StatusSnapshot()
			assert.Equal(t, models.JobStatusCancelled, snap.Status)
			assert.Empty(t, snap.CurrentPhase)
			assert.Equal(t, uint64(0), snap.ApplyGeneration)
		})
	}
}

type stubForceRefreshWorkflow struct {
	workflow.WorkflowInterface
	scrapeFn func(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
}

func (s *stubForceRefreshWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return s.scrapeFn(ctx, cmd)
}

func TestScrapePhase_CancelledForceRefreshMarksCancelledWithoutSuccessHistory(t *testing.T) {
	t.Run("cancelled before persist pool", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		movieRepo := mocks.NewMockMovieRepositoryInterface(t)
		historyRepo := mocks.NewMockHistoryRepositoryInterface(t)

		wf := &stubForceRefreshWorkflow{
			scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				if cmd.MovieID == "FRC-1" {
					cancel()
					return &scrape.ScrapeResult{
						Movie:  &models.Movie{ID: "FRC-1", ContentID: "frc001"},
						Status: scrape.StatusCompleted,
					}, &workflow.OrchestrationMeta{}, nil
				}
				return nil, nil, context.Canceled
			},
		}

		inputs := scrapePhaseInputs{
			JobID:       "job-frc-1",
			WF:          wf,
			Updater:     store,
			Lifecycle:   lc,
			Broadcaster: &stubBroadcaster{},
			MovieRepo:   movieRepo,
			HistoryRepo: historyRepo,
			Concurrency: concurrencyConfig{MaxWorkers: 1},
			FileMatchInfo: map[string]models.FileMatchInfo{
				"/f/a.mp4": {Path: "/f/a.mp4", MovieID: "FRC-1"},
				"/f/b.mp4": {Path: "/f/b.mp4", MovieID: "FRC-2"},
			},
		}

		NewScrapePhase().Run(ctx, inputs, []string{"/f/a.mp4", "/f/b.mp4"}, ScrapePhaseConfig{Force: true})

		assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
		res, err := store.GetMovieResult("/f/a.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, res.Status)
		assert.Nil(t, res.Movie)
		historyRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})

	t.Run("cancelled before and during persistScrapeOutcome", func(t *testing.T) {
		store := resultstore.New(2, []string{"/f/c.mp4", "/f/d.mp4"})
		store.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "FRC-3"},
		})
		store.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "FRC-4"},
		})

		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		movieRepo := mocks.NewMockMovieRepositoryInterface(t)
		historyRepo := mocks.NewMockHistoryRepositoryInterface(t)
		inputs := scrapePhaseInputs{
			JobID:       "job-frc-2",
			Updater:     store,
			Broadcaster: &stubBroadcaster{},
			MovieRepo:   movieRepo,
			HistoryRepo: historyRepo,
		}

		oPre := scrapeFileOutcome{
			FilePath:      "/f/c.mp4",
			MovieID:       "FRC-3",
			Success:       true,
			WithheldMovie: true,
			Result: &scrape.ScrapeResult{
				Movie:  &models.Movie{ID: "FRC-3", ContentID: "frc003"},
				Status: scrape.StatusCompleted,
			},
		}
		handled := persistScrapeOutcome(cancelledCtx, oPre, inputs, nil)
		assert.True(t, handled)
		resC, err := store.GetMovieResult("/f/c.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, resC.Status)

		movieRepo.EXPECT().UpsertWithTranslations(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil, context.Canceled).Once()
		oMid := scrapeFileOutcome{
			FilePath:      "/f/d.mp4",
			MovieID:       "FRC-4",
			Success:       true,
			WithheldMovie: true,
			Result: &scrape.ScrapeResult{
				Movie:  &models.Movie{ID: "FRC-4", ContentID: "frc004"},
				Status: scrape.StatusCompleted,
			},
		}
		handledMid := persistScrapeOutcome(context.Background(), oMid, inputs, nil)
		assert.True(t, handledMid)
		resD, err := store.GetMovieResult("/f/d.mp4")
		require.NoError(t, err)
		assert.Equal(t, models.JobStatusCancelled, resD.Status)
		historyRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})
}
