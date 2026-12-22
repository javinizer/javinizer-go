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

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	wfmocks "github.com/javinizer/javinizer-go/internal/mocks/workflow"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestReconcileWitnesses_ErrorAndSweepPaths(t *testing.T) {
	ctx := context.Background()
	n, err := (&TempDirCleaner{}).ReconcileRekeyWitnesses(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	cropURL := "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=777"
	oldSHA := poster.SHA256Hex([]byte("old"))
	oldFullSHA := poster.SHA256Hex([]byte("old-full"))
	pFull := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{"full": oldFullSHA}})
	pCrop := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{"crop": oldSHA}})
	pEmpty := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1", OldSHA: map[string]string{}})
	pNoSHA := g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x", ResultID: "res-1"})
	rWit := g2JSON(poster.RekeyWitness{OldID: "OLD", NewID: "NEW"})
	cWit := g2JSON(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-x", CroppedURL: cropURL})

	for _, tc := range []struct {
		name   string
		files  map[string]string
		mkDir  string
		row    *models.Job
		rowErr error
		wrap   func(afero.Fs) afero.Fs
		wantN  int
	}{
		{"corrupt rekey", map[string]string{".rekey-OLD.json": "{bad"}, "", nil, database.ErrNotFound, nil, 0},
		{"corrupt promote", map[string]string{".promote-PI-1.json": "{bad"}, "", nil, nil, nil, 0},
		{"promote lookup err", map[string]string{".promote-PI-1.json": pNoSHA}, "", nil, errors.New("db down"), nil, 0},
		{"promote orphaned", map[string]string{".promote-PI-1.json": pNoSHA}, "", nil, database.ErrNotFound, nil, 0},
		{"promote missing fields", map[string]string{".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1"})}, "", nil, nil, nil, 0},
		{"corrupt crop", map[string]string{".crop-stage-x.json": "{bad"}, "", nil, nil, nil, 0},
		{"crop lookup err", map[string]string{".crop-stage-x.json": cWit}, "", nil, errors.New("db down"), nil, 0},
		{"crop orphaned", map[string]string{".crop-stage-x.json": cWit}, "", nil, database.ErrNotFound, nil, 0},
		{"crop missing fields", map[string]string{".crop-stage-x.json": g2JSON(poster.CropWitness{PosterID: "CP-1"})}, "", nil, nil, nil, 0},
		{"rekey lookup err", map[string]string{".rekey-OLD.json": rWit}, "", nil, errors.New("db down"), nil, 0},
		{"rekey new stat err", map[string]string{"NEW-full.jpg": "n", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "NEW-full.jpg", os.ErrPermission) }, 0},
		{"rekey old bytes still there", map[string]string{"NEW-full.jpg": "n", "OLD-full.jpg": "o", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, nil, 0},
		{"rekey old stat err", map[string]string{"NEW-full.jpg": "n", ".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "OLD", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "OLD-full.jpg", os.ErrPermission) }, 0},
		{"rekey sweep err", map[string]string{".rekey-OLD.json": rWit}, "", witnessJobRowRev(t, "NEW", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote canon stat err", map[string]string{"PI-1-full.jpg": "x", "PI-1-full.jpg.bak": "old", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "PI-1-full.jpg", os.ErrPermission) }, 0},
		{"promote bak stat err", map[string]string{"PI-1-full.jpg": "n", "PI-1-full.jpg.bak": "old", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, ".bak", os.ErrPermission) }, 0},
		{"promote sweep err", map[string]string{"PI-1.jpg": "n", ".promote-PI-1.json": pNoSHA}, "", witnessJobRowPosterRev(t, "https://x", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote sweep err after bak", map[string]string{"PI-1.jpg": "n", "PI-1-full.jpg.bak": "o", ".promote-PI-1.json": pNoSHA}, "", witnessJobRowPosterRev(t, "https://x", 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, ".promote-PI-1.json", "rm") }, 0},
		{"promote canon read fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, "PI-1.jpg", "open") }, 0},
		{"promote canon rm fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote bak rename fail", map[string]string{"PI-1.jpg": "n", "PI-1.jpg.bak": "old", ".promote-PI-1.json": pCrop}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, 0},
		{"promote no-bak mismatch rm fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"promote no-bak canon read fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pFull}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, "PI-1-full.jpg", "open") }, 0},
		{"promote no-bak empty sha rm fail", map[string]string{"PI-1-full.jpg": "n", ".promote-PI-1.json": pEmpty}, "", witnessJobRowPosterRev(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"crop sweep err", map[string]string{".crop-stage-x.json": cWit}, "", cropWitnessJobRow(t, "https://old", 0), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 0},
		{"crop sweep err after promote", map[string]string{"stage-x.jpg": "n", "stage-x-full.jpg": "f", ".crop-stage-x.json": cWit}, "", cropWitnessJobRow(t, cropURL, 1), nil, func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, 1},
		{"rekey dir-as-witness", nil, ".rekey-OLD.json", nil, nil, nil, 0},
		{"rekey read fail", map[string]string{".rekey-OLD.json": "{}"}, "", nil, nil, func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".rekey-OLD.json", "open") }, 0},
		{"job dir read fail", map[string]string{".rekey-OLD.json": "{}"}, "", nil, nil, func(b afero.Fs) afero.Fs { return newOpenFailExactFS(b, "/tmp/posters/JOB-W1", errors.New("open")) }, 0},
		{"non-dir entry in posters root", map[string]string{"../stray.txt": "x"}, "", nil, nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			if tc.mkDir != "" {
				require.NoError(t, fs.MkdirAll(filepath.Join(dir, tc.mkDir), 0o755))
			}
			useFS := fs
			if tc.wrap != nil {
				useFS = tc.wrap(fs)
			}
			n, rerr := (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: g2RepoRow(tc.row, tc.rowErr)}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, rerr)
			assert.Equal(t, tc.wantN, n)
		})
	}

	t.Run("StartStaleTempCleanup reconcile error/success and NewJobStore bad posters dir", func(t *testing.T) {
		fsErr := afero.NewMemMapFs()
		mustWriteFile(t, fsErr, "/tmp/posters", "x")
		s1 := (&TempDirCleaner{fs: fsErr, tempDir: "/tmp", jobRepo: g2RepoRow(nil, errors.New("db down"))}).StartStaleTempCleanup()
		time.Sleep(60 * time.Millisecond)
		close(s1)
		require.NotNil(t, NewJobStore(g2RepoRow(nil, errors.New("db down")), nil, nil, "/tmp", nil, fsErr))

		fsOK := afero.NewMemMapFs()
		mkPosterDir(t, fsOK, "/tmp", "JOB-S", map[string]string{"NEW-full.jpg": "new", ".rekey-OLD.json": rWit})
		s2 := (&TempDirCleaner{fs: fsOK, tempDir: "/tmp", jobRepo: g2RepoRow(witnessJobRowRev(t, "OLD", 0), nil)}).StartStaleTempCleanup()
		require.Eventually(t, func() bool { _, e := fsOK.Stat("/tmp/posters/JOB-S/OLD-full.jpg"); return e == nil }, 2*time.Second, 10*time.Millisecond)
		close(s2)
	})
}

func TestRekeyAndPhaseWaitErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("rekey witnesses, stat/write/rename/sweep failures", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			extra     map[string]string
			mkDir     string
			wrap      func(afero.Fs) afero.Fs
			failTx    bool
			wantSub   string
			wantWKeep bool
		}{
			{"blocked by promote", map[string]string{".promote-SSNI-R1.json": "{}"}, "", nil, false, "promote", false},
			{"blocked by crop", map[string]string{".crop-SSNI-R1.crop-x.json": `{"poster_id":"SSNI-R1"}`}, "", nil, false, "crop", false},
			{"witness rename fail", nil, "", func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, false, "witness rename", false},
			{"rollback incomplete keeps witness", nil, "", func(b afero.Fs) afero.Fs { return newSeqRenameFailFS(b, map[int]bool{4: true}) }, true, "tx wedged", true},
			{"rollback complete removes witness", nil, "", nil, true, "tx wedged", false},
			{"rollback witness sweep fail", nil, "", func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, true, "tx wedged", true},
			{"rekey witness read fail", map[string]string{".rekey-SSNI-R1.json": `{"old_id":"U1","new_id":"U2"}`}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".rekey-SSNI-R1.json", "open") }, false, "witness check", false},
			{"promote witness read fail", map[string]string{".promote-SSNI-R1.json": "{}"}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".promote-SSNI-R1.json", "open") }, false, "witness check", false},
			{"dst stat fail", nil, "", func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "SSNI-N9-full.jpg", os.ErrPermission) }, false, "target stat", false},
			{"crop witness content read fail", map[string]string{".crop-SSNI-R1.crop-x.json": "bad"}, "", func(b afero.Fs) afero.Fs { return newOpenFailSuffixFS(b, ".crop-SSNI-R1.crop-x.json", "open") }, false, "crop witness scan", false},
			{"witness write fail", nil, "", func(b afero.Fs) afero.Fs { return newWriteOpenFailSuffixFS(b, ".rekey-SSNI-R1.json.tmp", "w") }, false, "witness write", false},
			{"forward rename fail + sweep fail", nil, "", func(b afero.Fs) afero.Fs {
				return newRemoveFailSuffixFS(newSeqRenameFailFS(b, map[int]bool{2: true}), ".rekey-SSNI-R1.json", "rm")
			}, false, "SSNI-R1", false},
			{"crop dir-entry skipped (ok)", nil, ".crop-SSNI-R1.crop-x.json", nil, false, "", false},
			{"success sweep fail (ok)", nil, "", func(b afero.Fs) afero.Fs { return newRemoveFailAllFS(b, "rm") }, false, "", true},
			{"success removes witness (ok)", nil, "", nil, false, "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st, base, dir := familyRelocationSetup(t)
				for k, v := range tc.extra {
					mustWriteFile(t, base, filepath.Join(dir, k), v)
				}
				if tc.mkDir != "" {
					require.NoError(t, base.MkdirAll(filepath.Join(dir, tc.mkDir), 0o755))
				}
				useFS := base
				if tc.wrap != nil {
					useFS = tc.wrap(base)
				}
				env := &posterEditEnv{fs: useFS, tempDir: "/tmp", jobID: "JOB-9"}
				if tc.failTx {
					env.committer = NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
					env.envelope = func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
						return &models.Job{}, nil
					}
				}
				pe := newEditorForStore(st)
				pe.attachEnv(env)
				err := (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"})
				if tc.wantSub != "" {
					require.ErrorContains(t, err, tc.wantSub)
				} else {
					require.NoError(t, err)
				}
				if tc.wantWKeep {
					mustStatOK(t, base, filepath.Join(dir, ".rekey-SSNI-R1.json"))
				}
			})
		}
	})

	t.Run("phase mid-wait gone/cancel/abort-persist and BeginPhase nil ctx", func(t *testing.T) {
		p, err := newAdmissionBarrier().BeginPhase(nil)
		require.NoError(t, err)
		p.Fail()

		j0 := newBatchJob([]string{"/f/a.mp4"})
		j0.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
		j0.lifecycle.cancelled = true
		require.NoError(t, j0.Controller().StartScrape(ctx, nil, ScrapePhaseConfig{}))
		assert.Equal(t, models.JobStatusPending, j0.lifecycle.GetJobStatus())

		for _, isApply := range []bool{false, true} {
			for _, mode := range []string{"gone", "cancel", "abortPersist"} {
				job := newBatchJob([]string{"/f/a.mp4"})
				job.Controller().SetWorkflow(wfmocks.NewMockWorkflowInterface(t))
				if isApply {
					job.lifecycle.Status = models.JobStatusCompleted
				}
				if mode == "abortPersist" {
					job.deps.PersistFn = func() error { return errors.New("disk wedged") }
				}
				rel, err := job.admission.AdmitShared()
				require.NoError(t, err)
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					if isApply {
						done <- job.Controller().StartApply(cctx, ApplyPhaseConfig{})
					} else {
						done <- job.Controller().StartScrape(cctx, nil, ScrapePhaseConfig{})
					}
				}()
				require.Eventually(t, func() bool {
					job.admission.mu.Lock()
					defer job.admission.mu.Unlock()
					return job.admission.pendingPhase == 1
				}, 2*time.Second, 5*time.Millisecond)
				if mode == "gone" {
					job.admission.MarkGone()
					require.ErrorIs(t, <-done, ErrJobGone)
				} else {
					cancel()
					require.NoError(t, <-done)
				}
				rel()
			}
		}
	})
}

func TestJobStore_CleanupLoadDeleteAndDepsCoverage(t *testing.T) {
	ctx := context.Background()
	oldT, recT := time.Now().Add(-48*time.Hour), time.Now().Add(-1*time.Hour)

	t.Run("CleanupStaleTempDirs matrix", func(t *testing.T) {
		c, err := (&JobStore{}).CleanupStaleTempDirs(ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, c)

		for _, tc := range []struct {
			name    string
			setup   func(afero.Fs)
			repo    database.JobRepositoryInterface
			wantCnt int
		}{
			{"missing posters dir", func(afero.Fs) {}, nil, 0},
			{"empty posters dir", func(f afero.Fs) { _ = f.MkdirAll("/tmp/posters", 0o755) }, nil, 0},
			{"skips file", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/f.txt", "d") }, nil, 0},
			{"orphaned removed", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/orph/p.jpg", "d") }, g2RepoRow(nil, nil), 1},
			{"old terminal removed", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/old/p.jpg", "d") }, g2RepoRow(&models.Job{ID: "old", Status: models.JobStatusOrganized, OrganizedAt: &oldT}, nil), 1},
			{"recent terminal kept", func(f afero.Fs) { mustWriteFile(t, f, "/tmp/posters/rec/p.jpg", "d") }, g2RepoRow(&models.Job{ID: "rec", Status: models.JobStatusOrganized, OrganizedAt: &recT}, nil), 0},
			{"running kept", func(f afero.Fs) { _ = f.MkdirAll("/tmp/posters/run", 0o755) }, g2RepoRow(&models.Job{ID: "run", Status: models.JobStatusRunning}, nil), 0},
			{"no repo old heuristic", func(f afero.Fs) {
				mustWriteFile(t, f, "/tmp/posters/old/p.jpg", "d")
				_ = f.Chtimes("/tmp/posters/old", oldT, oldT)
			}, nil, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				tc.setup(fs)
				got, err := (&JobStore{fs: fs, tempDir: "/tmp", jobRepo: tc.repo}).CleanupStaleTempDirs(ctx)
				require.NoError(t, err)
				assert.Equal(t, tc.wantCnt, got)
			})
		}
		NewTempDirCleaner(nil, "/tmp", nil).CleanJobTempDir("../../../etc/passwd")
	})

	t.Run("setDepsFromConfig, loadFromDatabase, DeleteJob errors, PersistJobByID, persistence", func(t *testing.T) {
		job := &BatchJob{}
		job.controller = newJobController(job)
		job.controller.setDepsFromConfig(nil)
		assert.Nil(t, job.deps.WF)
		wf, m, em := &stubWorkflow{}, &stubMatcher{result: "ABC-001"}, mocks.NewMockEventEmitter(t)
		job.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{WF: wf, Matcher: m, BatchCfg: BatchJobConfig{MaxWorkers: 3}, Emitter: em, PersistFn: func() error { return nil }}})
		assert.Equal(t, 3, job.deps.BatchCfg.MaxWorkers)
		job.controller.setDepsFromConfig(&JobConfig{BatchJobDeps: BatchJobDeps{BatchCfg: BatchJobConfig{WorkerTimeout: 10 * time.Second}}})
		assert.Equal(t, 10*time.Second, job.deps.BatchCfg.WorkerTimeout)

		jqLoaded := NewJobStore(&hookJobRepo{listFn: func(context.Context) ([]models.Job, error) {
			return []models.Job{{ID: "loaded-1", Status: models.JobStatusCompleted, TotalFiles: 2, Completed: 2, Progress: 100, StartedAt: time.Now()}}, nil
		}}, nil, nil, "", nil, nil)
		st, ok := jqLoaded.GetJob("loaded-1")
		require.True(t, ok && st.TotalFiles == 2)
		jqErr := NewJobStore(&hookJobRepo{listFn: func(context.Context) ([]models.Job, error) { return nil, fmt.Errorf("db error") }}, nil, nil, "", nil, nil)
		assert.Empty(t, jqErr.ListJobs())

		jq := freshStore(t)
		jq.PersistJobByID("missing")
		require.ErrorContains(t, jq.DeleteJob("nonexistent"), "not found")
		jDel := jq.CreateJobBatch([]string{"f.mp4"})
		jDel.lifecycle.deleted = true
		require.ErrorContains(t, jq.DeleteJob(jDel.ID.String()), "job was deleted")
		jRun := jq.CreateJobBatch([]string{"f.mp4"})
		jRun.lifecycle.Status = models.JobStatusRunning
		require.ErrorContains(t, jq.DeleteJob(jRun.ID.String()), "cannot delete running job")
		jPend := jq.CreateJobBatch([]string{"f.mp4"})
		require.NoError(t, jq.DeleteJob(jPend.ID.String()))

		fs, tmp := afero.NewMemMapFs(), t.TempDir()
		jqFS := NewJobStore(nil, nil, nil, tmp, nil, fs)
		jTmp := jqFS.CreateJobBatch([]string{"f.mp4"})
		pDir := filepath.Join(tmp, "posters", jTmp.ID.String())
		require.NoError(t, fs.MkdirAll(pDir, 0o755))
		require.NoError(t, jqFS.DeleteJob(jTmp.ID.String()))
		mustNotExist(t, fs, pDir)

		jqFailDel := NewJobStore(&hookJobRepo{deleteFn: func(context.Context, string) error { return fmt.Errorf("db err") }}, nil, nil, "", nil, nil)
		jFD := jqFailDel.CreateJobBatch([]string{"f.mp4"})
		require.ErrorContains(t, jqFailDel.DeleteJob(jFD.ID.String()), "database deletion failed")

		noopP := NewNoopJobPersistence()
		jobs, err := noopP.LoadJobs(ctx)
		require.NoError(t, err)
		assert.Nil(t, jobs)
		require.NoError(t, noopP.UpsertJob(&models.Job{ID: "t"}))
		require.NoError(t, (&dbJobPersistence{}).UpsertJob(&models.Job{ID: "t"}))
	})
}

func TestBatchJobLifecycleEventsAndInterfacesCoverage(t *testing.T) {
	t.Run("deleted, TemplateEngine, partial config, broadcaster, Wait, Mark guards, Lifecycle", func(t *testing.T) {
		upd := true
		job := newBatchJob([]string{"file1.mp4"}, &JobConfig{Destination: "/output", OperationModeOverride: "organize", Update: &upd})
		assert.Equal(t, "/output", job.cfg.destination)
		assert.True(t, job.cfg.update)
		assert.Same(t, job.lifecycle, job.Lifecycle())
		assert.False(t, job.lifecycle.IsDeleted())
		job.lifecycle.SetDeleted(true)
		assert.True(t, job.lifecycle.IsDeleted())
		job.lifecycle.SetDeleted(false)
		assert.NotNil(t, job.TemplateEngine())
		job.templateEngine = nil
		assert.NotNil(t, job.TemplateEngine())

		sub := job.Subscribe()
		job.SendJobEvent(JobEvent{JobID: job.ID, Step: StepScrape, Message: "hi"})
		assert.Equal(t, StepScrape, (<-sub.Events()).Step)
		job.CloseEventBroadcaster()
		_, ok := <-sub.Events()
		assert.False(t, ok)

		job.batchJobEventSource.eventBroadcaster = nil
		_, ok = <-job.Subscribe().Events()
		assert.False(t, ok)
		assert.NotPanics(t, func() { job.SendJobEvent(JobEvent{}); job.CloseEventBroadcaster() })

		b := newJobEventBroadcaster()
		ch := make(chan JobEvent, 2)
		b.mu.Lock()
		b.subscribers = append(b.subscribers, ch)
		b.mu.Unlock()
		for i := range 5 {
			b.Send(JobEvent{JobID: models.MustJobID(fmt.Sprintf("j%d", i))})
		}
		assert.NotEmpty(t, ch)
		b.Close()
		_, ok = <-b.Subscribe().Events()
		assert.False(t, ok)

		for _, tc := range []struct {
			fn      func(*JobLifecycle)
			wantErr string
		}{
			{(*JobLifecycle).MarkCompleted, ""},
			{(*JobLifecycle).MarkFailed, "failed"},
			{(*JobLifecycle).MarkCancelled, "cancelled"},
		} {
			j := newBatchJob([]string{"f.mp4"})
			go func() { time.Sleep(5 * time.Millisecond); tc.fn(j.lifecycle) }()
			err := j.Controller().Wait()
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		}

		for _, tc := range []struct {
			start models.JobStatus
			op    func(*JobLifecycle)
			want  models.JobStatus
		}{
			{models.JobStatusOrganized, (*JobLifecycle).MarkCompleted, models.JobStatusOrganized},
			{models.JobStatusReverted, (*JobLifecycle).MarkCompleted, models.JobStatusReverted},
			{models.JobStatusCompleted, (*JobLifecycle).MarkFailed, models.JobStatusCompleted},
			{models.JobStatusOrganized, (*JobLifecycle).MarkCancelled, models.JobStatusOrganized},
			{models.JobStatusOrganized, (*JobLifecycle).MarkOrganized, models.JobStatusOrganized},
			{models.JobStatusReverted, (*JobLifecycle).MarkOrganized, models.JobStatusReverted},
			{models.JobStatusReverted, (*JobLifecycle).MarkReverted, models.JobStatusReverted},
			{models.JobStatusCompleted, (*JobLifecycle).Cancel, models.JobStatusCompleted},
		} {
			j := newBatchJob([]string{"f.mp4"})
			j.controller.SetJobStatus(tc.start)
			tc.op(j.lifecycle)
			assert.Equal(t, tc.want, j.lifecycle.GetJobStatus())
		}

		jOrg := newBatchJob([]string{"f.mp4"})
		jOrg.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
		jOrg.lifecycle.MarkCompleted()
		jOrg.lifecycle.MarkOrganized()
		assert.Equal(t, models.JobStatusOrganized, jOrg.lifecycle.GetJobStatus())
		require.NotNil(t, jOrg.lifecycle.OrganizedAt)

		jGone := newBatchJob([]string{"f.mp4"})
		assert.False(t, jGone.results.IsGone())
		jGone.lifecycle.Status = models.JobStatusRunning
		assert.True(t, jGone.results.IsGone())
		jGone.lifecycle.Status = models.JobStatusPending
		jGone.lifecycle.deleted = true
		assert.True(t, jGone.results.IsGone())

		for _, fn := range []func(*JobLifecycle){(*JobLifecycle).MarkCompleted, (*JobLifecycle).MarkFailed, (*JobLifecycle).MarkCancelled} {
			lc := &JobLifecycle{Status: models.JobStatusPending, done: make(chan struct{})}
			fn(lc)
			<-lc.Done()
		}
		lcSnap := &JobLifecycle{Status: models.JobStatusOrganized, done: make(chan struct{}), CompletedAt: nowTimePtr(), OrganizedAt: nowTimePtr(), deleted: true}
		snap := lcSnap.StatusSnapshot()
		assert.True(t, snap.IsDeleted && snap.CompletedAt != nil && snap.OrganizedAt != nil)
		origOrg := *lcSnap.OrganizedAt
		later := origOrg.Add(time.Hour)
		snap.OrganizedAt = &later
		assert.Equal(t, origOrg, *lcSnap.OrganizedAt)

		called := 0
		for _, st := range []models.JobStatus{models.JobStatusPending, models.JobStatusCompleted} {
			lc := &JobLifecycle{Status: st, done: make(chan struct{}), CancelFunc: func() { called++ }}
			lc.cancelAndMarkCancelled()
			lc.markDeleted()
			lc.closeDoneIfOpen()
			lc.closeDoneIfOpen()
			assert.True(t, lc.deleted)
		}
		assert.Equal(t, 2, called)
	})

	t.Run("concurrent MarkExcluded, BackupCoverOriginal, MarkPersistedMovie, interface setters, WF override", func(t *testing.T) {
		jq := freshStore(t)
		files := make([]string, 50)
		for i := range files {
			files[i] = fmt.Sprintf("file%d.mp4", i)
		}
		jEx := jq.CreateJobBatch(files)
		for _, f := range files {
			jEx.results.UpdateFileResult(f, &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: f}, Status: models.JobStatusCompleted})
		}
		var wg sync.WaitGroup
		for _, f := range files {
			wg.Add(1)
			go func(fp string) { defer wg.Done(); jEx.results.MarkExcluded(fp) }(f)
		}
		wg.Wait()
		for _, f := range files {
			assert.True(t, jEx.snap().Excluded[f])
		}

		for _, tc := range []struct {
			name      string
			initCover string
			initOrig  string
			edits     []*models.Movie
			wantCover string
			wantOrig  string
		}{
			{"snapshots on change", "orig.jpg", "", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "new.jpg"}}}, "new.jpg", "orig.jpg"},
			{"unchanged cover no snapshot", "c.jpg", "", []*models.Movie{{ID: "A", Title: "r", Poster: models.PosterState{CoverURL: "c.jpg"}}}, "c.jpg", ""},
			{"carries across edits", "orig.jpg", "", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "c1.jpg"}}, {ID: "A", Poster: models.PosterState{CoverURL: "c2.jpg"}}}, "c2.jpg", "orig.jpg"},
			{"preserves pre-restart orig", "cur.jpg", "scraped.jpg", []*models.Movie{{ID: "A", Poster: models.PosterState{CoverURL: "new.jpg"}}}, "new.jpg", "scraped.jpg"},
		} {
			j := jq.CreateJobBatch([]string{"f.mp4"})
			j.results.UpdateFileResult("f.mp4", &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "f.mp4", MovieID: "A"}, Status: models.JobStatusCompleted,
				Movie: &models.Movie{ID: "A", Poster: models.PosterState{CoverURL: tc.initCover, OriginalCoverURL: tc.initOrig}},
			})
			ej, _ := jq.GetBatchJob(j.ID.String())
			for _, ed := range tc.edits {
				require.NoError(t, ej.UpdateMovie(context.Background(), "f.mp4", ed))
			}
			r, _ := j.results.GetMovieResult("f.mp4")
			assert.Equal(t, tc.wantCover, r.Movie.Poster.CoverURL, tc.name)
			assert.Equal(t, tc.wantOrig, r.Movie.Poster.OriginalCoverURL, tc.name)
		}

		store := NewInMemoryJobStore()
		created := store.CreateJob([]string{"/path/IPX-001.mp4"})
		store.jobs[models.JobID(created.GetID())].Results().UpdateFileResult("/path/IPX-001.mp4", &resultstore.MovieResult{ResultID: "res-1", Status: models.JobStatusCompleted})
		created.(interface{ MarkPersistedMovie(string, string, uint64) }).MarkPersistedMovie("/path/IPX-001.mp4", "res-1", 1)
		got, err := created.GetMovieResult("/path/IPX-001.mp4")
		require.NoError(t, err)
		assert.True(t, got.PersistedMovie)

		factory := NewBatchJobFactory(store, &funcWorkflow{}, &stubMatcher{}, funcPosterGen{}, BatchJobConfig{MaxWorkers: 4}, nil)
		require.NotNil(t, factory.CreateJob([]string{"f.mp4"}, BatchJobOptions{WF: &funcWorkflow{}}))

		jUI := jq.CreateJobBatch([]string{"file1.mp4"})
		jUI.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
			Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "UPC-001", Poster: models.PosterState{PosterURL: "https://example.com/old.jpg", ShouldCropPoster: true}},
			FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: "UPC-001"},
		})
		bj, _ := jq.GetBatchJob(jUI.ID.String())
		require.NoError(t, bj.UpdatePosterCrop("UPC-001", "https://example.com/cropped.jpg", nil, false))
		require.NoError(t, bj.UpdatePosterFromURL(context.TODO(), "UPC-001", "https://example.com/new.jpg", "https://example.com/new-c.jpg"))
		require.NoError(t, bj.SetOperationModeOverride("organize"))
		bj.SetPersistError("test error")
		rUI, _ := jUI.results.GetMovieResult("file1.mp4")
		assert.Equal(t, "https://example.com/new.jpg", rUI.Movie.Poster.PosterURL)
		assert.Equal(t, "organize", string(jUI.GetOperationModeOverride()))
		assert.Equal(t, "test error", jUI.GetPersistError())

		mj := mocks.NewMockJobRepositoryInterface(t)
		mj.EXPECT().Delete(context.Background(), "del-1").Return(nil)
		require.NoError(t, mj.Delete(context.Background(), "del-1"))
	})
}
