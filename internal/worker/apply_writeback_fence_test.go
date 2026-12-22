package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// codex P2: a transient Stat error on the witness probe must fence the
// write-back (return true), not admit it as "no witness".
func TestHasUnresolvedPromoteWitnessStatErrorFences(t *testing.T) {
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/tmp/posters/JOB-9", 0o755))
	pe := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
	// codex cloud P1 reseat: the folded content scan fails closed when the
	// witness DIRECTORY itself cannot be enumerated (no witness file needed).
	pe.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(mem, "/tmp/posters/JOB-9", "open wedged"), tempDir: "/tmp", jobID: "JOB-9"})
	assert.True(t, pe.family().isPromoteWitnessUnresolved("PI-1"), "probe error => conservatively fenced")
}

func TestInterpretApplyResultFailureSkipsWritebackWhenPromoteWitnessUnresolved(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-ff", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "OK-3", Title: "live"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-3"},
	})
	before, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	inputs := minimalApplyInputs(t, store, true)
	inputs.Family = &movieFamily{store: store, promoteWitness: func(posterID string) bool { return posterID == "OK-3" }}
	afc := &ApplyFileContext{FilePath: "/f/a.mp4", Match: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-3"}}
	outcome := interpretApplyResult("/f/a.mp4", &models.Movie{ID: "OK-3"}, time.Now(), time.Minute, inputs, ApplyPhaseConfig{}, context.Background(), afc, nil, errors.New("apply engine wedged"))
	assert.True(t, outcome.Failed)
	final, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	assert.Equal(t, before.Revision, final.Revision, "failure write-back skipped — revision untouched")
	assert.Equal(t, models.JobStatusRunning, final.Status, "failure status write-back skipped")
}

// codex P2: apply panics are intercepted by withFileRecovery, NOT the
// interpret failure branch — this recovery write-back must fence behind an
// unresolved promote witness too, or its revision bump flips arbitration.
func TestRecoveryPanicSkipsWritebackWhenPromoteWitnessUnresolved(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-rc", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "PAN-9", Title: "live"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PAN-9"},
	})
	before, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	outcome := &applyFileOutcome{}
	rc := recoveryContext{
		filePath: "/f/a.mp4",
		fmi:      models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PAN-9"},
		movie:    &models.Movie{ID: "PAN-9"},
		updater:  store,
		family:   &movieFamily{store: store, promoteWitness: func(id string) bool { return id == "PAN-9" }},
	}
	recoverFn := withFileRecovery(rc, outcome)
	func() {
		defer recoverFn()
		panic("boom")
	}()
	assert.True(t, outcome.Failed)
	final, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	assert.Equal(t, before.Revision, final.Revision, "panic recovery write-back fenced")
	assert.Equal(t, models.JobStatusRunning, final.Status)
}

// Fence identity falls back to the movie ID when the match carries none.
func TestRecoveryFenceFallsBackToMovieID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/b.mp4"})
	store.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID: "res-rf", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "PAN-10", Title: "live"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4"},
	})
	before, err := store.GetMovieResult("/f/b.mp4")
	require.NoError(t, err)
	outcome := &applyFileOutcome{}
	rc := recoveryContext{
		filePath: "/f/b.mp4",
		fmi:      models.FileMatchInfo{Path: "/f/b.mp4"},
		movie:    &models.Movie{ID: "PAN-10"},
		updater:  store,
		family:   &movieFamily{store: store, promoteWitness: func(id string) bool { return id == "PAN-10" }},
	}
	recoverFn := withFileRecovery(rc, outcome)
	func() {
		defer recoverFn()
		panic("boom")
	}()
	final, err := store.GetMovieResult("/f/b.mp4")
	require.NoError(t, err)
	assert.Equal(t, before.Revision, final.Revision, "fenced via fallback movie-ID probe")
}

// audit R2: crop and rekey witnesses fence the write-back too (a crop's
// arbitration degenerates to revision-only once the row carries the URL).
func TestHasUnresolvedPromoteWitnessAllKinds(t *testing.T) {
	newPE := func(base afero.Fs) *PosterEditor {
		pe := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
		pe.attachEnv(&posterEditEnv{fs: base, tempDir: "/tmp", jobID: "JOB-9"})
		return pe
	}

	crop1 := afero.NewMemMapFs()
	require.NoError(t, crop1.MkdirAll("/tmp/posters/JOB-9", 0o755))
	require.NoError(t, afero.WriteFile(crop1, "/tmp/posters/JOB-9/.crop-PI-1.crop-x.json", []byte("{\"poster_id\":\"PI-1\"}"), 0o644))
	assert.True(t, newPE(crop1).family().isPromoteWitnessUnresolved("PI-1"), "crop witness fences")

	rekey1 := afero.NewMemMapFs()
	require.NoError(t, rekey1.MkdirAll("/tmp/posters/JOB-9", 0o755))
	require.NoError(t, afero.WriteFile(rekey1, "/tmp/posters/JOB-9/.rekey-PI-1.json", []byte("{\"old_id\":\"PI-1\"}"), 0o644))
	assert.True(t, newPE(rekey1).family().isPromoteWitnessUnresolved("PI-1"), "rekey witness fences")
}

// audit R3: the fence probes alias AND canonical spellings — witnesses are
// named by the canonical movie ID.
func TestRecoveryFenceProbesCanonicalSpelling(t *testing.T) {
	store := resultstore.New(1, []string{"/f/c.mp4"})
	store.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{
		ResultID: "res-rc2", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "ABC-123", Title: "live"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "ABC123"},
	})
	before, err := store.GetMovieResult("/f/c.mp4")
	require.NoError(t, err)
	outcome := &applyFileOutcome{}
	rc := recoveryContext{
		// alias only on the match surface; canonical on the movie
		filePath: "/f/c.mp4",
		fmi:      models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "ABC123"},
		movie:    &models.Movie{ID: "ABC-123"},
		updater:  store,
		family: &movieFamily{
			store: store,
			promoteWitness: func(id string) bool {
				return id == "ABC-123"
			},
		},
	}
	recoverFn := withFileRecovery(rc, outcome)
	func() {
		defer recoverFn()
		panic("boom")
	}()
	final, err := store.GetMovieResult("/f/c.mp4")
	require.NoError(t, err)
	assert.Equal(t, before.Revision, final.Revision, "fenced via the canonical spelling despite alias-only match info")
}

// Fence-id dedupe: when the match alias and canonical movie ID are the same
// string, the witness probe runs exactly once.
func TestRecoveryFenceDedupesIdenticalSpellings(t *testing.T) {
	store := resultstore.New(1, []string{"/f/d.mp4"})
	store.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{
		ResultID: "res-dup", Status: models.JobStatusRunning,
		Movie:         &models.Movie{ID: "DUP-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "DUP-1"},
	})
	calls := 0
	outcome := &applyFileOutcome{}
	rc := recoveryContext{
		filePath: "/f/d.mp4",
		fmi:      models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "DUP-1"},
		movie:    &models.Movie{ID: "DUP-1"},
		updater:  store,
		family: &movieFamily{
			store: store,
			promoteWitness: func(id string) bool {
				calls++
				return false
			},
		},
	}
	recoverFn := withFileRecovery(rc, outcome)
	func() {
		defer recoverFn()
		panic("boom")
	}()
	assert.Equal(t, 1, calls, "alias==canonical probes once")
}

func TestHasUnresolvedPromoteWitness(t *testing.T) {
	pe := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
	assert.False(t, pe.family().isPromoteWitnessUnresolved("PI-1"), "nil env")

	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	assert.False(t, pe.family().isPromoteWitnessUnresolved("PI-1"), "no witness on disk")
	assert.False(t, pe.family().isPromoteWitnessUnresolved(""), "empty poster id")

	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), []byte("{}"), 0o644))
	assert.True(t, pe.family().isPromoteWitnessUnresolved("PI-1"))
}

// codex P2: the apply success write-back advances Revision — while a promote
// witness is unresolved that bump would flip startup arbitration of the
// pending promote to "committed". The write-back must be skipped.
func TestInterpretApplyResultSkipsWritebackWhenPromoteWitnessUnresolved(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-fwd", Status: models.JobStatusRunning, Revision: 5,
		Movie:         &models.Movie{ID: "OK-1", Title: "live"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-1"},
	})
	before, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	inputs := minimalApplyInputs(t, store, true)
	inputs.Family = &movieFamily{store: store, promoteWitness: func(posterID string) bool { return posterID == "OK-1" }}
	afc := &ApplyFileContext{FilePath: "/f/a.mp4", Match: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OK-1"}}
	applyMovie := &models.Movie{ID: "OK-1", Title: "scraped"}
	result := &workflow.ApplyResult{Movie: &models.Movie{ID: "OK-1", Title: "scraped"}}
	outcome := interpretApplyResult("/f/a.mp4", applyMovie, time.Now(), time.Minute, inputs, ApplyPhaseConfig{}, context.Background(), afc, result, nil)
	assert.True(t, outcome.Success)
	final, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	assert.Equal(t, before.Revision, final.Revision, "write-back skipped — revision untouched so arbitration stays truthful")
	assert.Equal(t, "live", final.Movie.Title)
}

type generationFenceApplyPhase func(context.Context, applyPhaseInputs, ApplyPhaseConfig)

func (f generationFenceApplyPhase) Run(ctx context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
	f(ctx, inputs, cfg)
}

func TestStartApplyGenerationFence_StaleDoesNotMutate(t *testing.T) {
	for _, status := range []models.JobStatus{models.JobStatusCompleted, models.JobStatusRunning} {
		for _, stale := range []uint64{0, 18, 20} {
			t.Run(string(status)+"/"+fmt.Sprint(stale), func(t *testing.T) {
				dir := t.TempDir()
				video, nfo := filepath.Join(dir, "source.mp4"), filepath.Join(dir, "source.nfo")
				for _, path := range []string{video, nfo} {
					require.NoError(t, os.WriteFile(path, []byte("untouched sentinel"), 0600))
				}
				job := newBatchJob([]string{video})
				job.Controller().SetWorkflow(&stubApplyWorkflow{})
				job.lifecycle.Status = status
				job.lifecycle.applyGeneration = 19
				job.cfg = jobConfig{destination: "original", tempDir: "original-temp", operationMode: operationmode.OperationModeInPlace}
				beforeLifecycle := job.lifecycle.StatusSnapshot()
				beforeConfig, beforeStarted := job.cfg, job.StartedAt
				beforeDone, beforePhaseDone := job.lifecycle.done, job.lifecycle.phaseDone
				var phaseCalls, persists atomic.Int32
				job.deps.PersistFn = func() error { persists.Add(1); return nil }
				job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
					phaseCalls.Add(1)
					_ = os.WriteFile(video, []byte("unwanted video write"), 0600)
					_ = os.WriteFile(nfo, []byte("unwanted NFO write"), 0600)
					inputs.Lifecycle.MarkCompleted()
				})
				expected, receipt, update := stale, uint64(0), true
				err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
					ExpectedApplyGeneration: &expected, ApplyGenerationRef: &receipt,
					Destination: "unwanted", TempDir: "unwanted-temp", Update: &update,
					OperationModeOverride: operationmode.OperationModeOrganize,
					GenerateNFO:           true, Download: true, RetryFilePaths: []string{video},
				})
				if err == nil {
					require.NoError(t, job.Controller().Wait())
				}
				require.ErrorIs(t, err, ErrApplyGenerationMismatch)
				assert.Equal(t, beforeLifecycle, job.lifecycle.StatusSnapshot())
				assert.Equal(t, beforeConfig, job.cfg)
				assert.Equal(t, beforeStarted, job.StartedAt)
				assert.Equal(t, beforeDone, job.lifecycle.done)
				assert.Equal(t, beforePhaseDone, job.lifecycle.phaseDone)
				assert.Nil(t, job.lifecycle.CancelFunc)
				assert.Zero(t, atomic.LoadUint64(&receipt))
				assert.Zero(t, phaseCalls.Load())
				assert.Zero(t, persists.Load())
				assert.Zero(t, job.admission.pendingPhase)
				for _, path := range []string{video, nfo} {
					contents, readErr := os.ReadFile(path)
					require.NoError(t, readErr)
					assert.Equal(t, "untouched sentinel", string(contents))
				}
			})
		}
	}
}

func TestStartApplyGenerationFence_MatchedAndLegacy(t *testing.T) {
	for _, tc := range []struct {
		name            string
		generation      uint64
		withExpectation bool
	}{
		{"matched retry", 17, true},
		{"explicit initial zero", 0, true},
		{"legacy omitted", 17, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := newBatchJob(nil)
			job.Controller().SetWorkflow(&stubApplyWorkflow{})
			job.lifecycle.Status = models.JobStatusCompleted
			job.lifecycle.applyGeneration = tc.generation
			var calls atomic.Int32
			job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
				calls.Add(1)
				inputs.Lifecycle.MarkCompleted()
			})
			var receipt uint64
			cfg := ApplyPhaseConfig{ApplyGenerationRef: &receipt, Destination: "admitted-destination"}
			if tc.withExpectation {
				cfg.ExpectedApplyGeneration = &tc.generation
			}
			require.NoError(t, job.Controller().StartApply(context.Background(), cfg))
			require.NoError(t, job.Controller().Wait())
			assert.Equal(t, tc.generation+1, atomic.LoadUint64(&receipt))
			assert.Equal(t, tc.generation+1, job.lifecycle.StatusSnapshot().ApplyGeneration)
			assert.Equal(t, int32(1), calls.Load())
			assert.Equal(t, "admitted-destination", job.cfg.destination)
		})
	}
}

func TestStartApplyGenerationFence_ConcurrentRetryHasOneWinner(t *testing.T) {
	job := newBatchJob(nil)
	job.Controller().SetWorkflow(&stubApplyWorkflow{})
	job.lifecycle.Status = models.JobStatusCompleted
	job.lifecycle.applyGeneration = 23
	expected := uint64(23)
	var calls atomic.Int32
	phaseEntered := make(chan string, 2)
	releasePhase := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(releasePhase) }) })
	job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
		calls.Add(1)
		phaseEntered <- cfg.Destination
		<-releasePhase
		inputs.Lifecycle.MarkCompleted()
	})
	type launchResult struct {
		index int
		err   error
	}
	results := make(chan launchResult, 2)
	start := make(chan struct{})
	destinations := []string{"first-destination", "second-destination"}
	receipts := [2]uint64{}
	for i := range destinations {
		go func() {
			<-start
			err := job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
				ExpectedApplyGeneration: &expected, ApplyGenerationRef: &receipts[i], Destination: destinations[i],
			})
			results <- launchResult{i, err}
		}()
	}
	close(start)
	winner := -1
	for range destinations {
		select {
		case result := <-results:
			if result.err == nil {
				require.Equal(t, -1, winner, "only one launch may claim the expected generation")
				winner = result.index
			} else {
				require.ErrorIs(t, result.err, ErrApplyGenerationMismatch)
				assert.Zero(t, atomic.LoadUint64(&receipts[result.index]))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("a competing retry queued behind the admitted phase")
		}
	}
	require.NotEqual(t, -1, winner)
	assert.Equal(t, uint64(24), atomic.LoadUint64(&receipts[winner]))
	select {
	case destination := <-phaseEntered:
		assert.Equal(t, destinations[winner], destination)
	case <-time.After(3 * time.Second):
		t.Fatal("winning phase never started")
	}
	job.mu.RLock()
	assert.Equal(t, destinations[winner], job.cfg.destination, "loser cannot overwrite winner's config")
	job.mu.RUnlock()
	release.Do(func() { close(releasePhase) })
	require.NoError(t, job.Controller().Wait())
	// Even after the newer apply finishes, an old receipt cannot launch again.
	require.ErrorIs(t, job.Controller().StartApply(context.Background(), ApplyPhaseConfig{
		ExpectedApplyGeneration: &expected, Destination: "stale-after-completion",
	}), ErrApplyGenerationMismatch)
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, destinations[winner], job.cfg.destination)
	assert.Equal(t, uint64(24), job.lifecycle.StatusSnapshot().ApplyGeneration)
}

func TestStartApplyGenerationFence_ClaimChecksWhileHoldingLifecycleLock(t *testing.T) {
	job := newBatchJob(nil)
	job.lifecycle.Status = models.JobStatusCompleted
	job.lifecycle.applyGeneration = 30
	expected := uint64(30)
	job.lifecycle.mu.Lock()
	entered, result := make(chan struct{}), make(chan error, 1)
	go func() {
		close(entered)
		_, _, err := job.controller.markStarted(models.JobStatusCompleted, JobPhaseApply, func() {}, &expected)
		result <- err
	}()
	<-entered
	// A competing generation completes while this launch is waiting for the
	// claim lock. Checking only before acquiring this lock would miss it.
	job.lifecycle.applyGeneration = 31
	job.lifecycle.mu.Unlock()
	select {
	case err := <-result:
		require.ErrorIs(t, err, ErrApplyGenerationMismatch)
	case <-time.After(3 * time.Second):
		t.Fatal("claim did not finish after lifecycle lock release")
	}
	assert.Equal(t, models.JobStatusCompleted, job.lifecycle.GetJobStatus())
	assert.Equal(t, uint64(31), job.lifecycle.StatusSnapshot().ApplyGeneration)
	assert.Nil(t, job.lifecycle.phaseDone)
}

// The generation is returned from the claim itself, including legacy callers
// that have no expected value. A later snapshot must not replace that receipt.
func TestStartApplyGenerationFence_ClaimReturnsExactGeneration(t *testing.T) {
	job := newBatchJob(nil)
	job.lifecycle.Status = models.JobStatusCompleted
	job.lifecycle.applyGeneration = 30
	job.lifecycle.mu.Lock()
	type claimResult struct {
		generation uint64
		err        error
	}
	entered, result := make(chan struct{}), make(chan claimResult, 1)
	go func() {
		close(entered)
		_, generation, err := job.controller.markStarted(models.JobStatusCompleted, JobPhaseApply, func() {})
		result <- claimResult{generation, err}
	}()
	<-entered
	// Simulate a newer completed apply before this caller acquires the claim.
	job.lifecycle.applyGeneration = 38
	job.lifecycle.mu.Unlock()
	select {
	case got := <-result:
		require.NoError(t, got.err)
		assert.Equal(t, uint64(39), got.generation)
		assert.Equal(t, got.generation, job.lifecycle.StatusSnapshot().ApplyGeneration)
	case <-time.After(3 * time.Second):
		t.Fatal("claim did not finish after lifecycle lock release")
	}
}

func TestStartApplyGenerationFence_ReceiptWaitsForPersistence(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			job := newBatchJob(nil)
			job.Controller().SetWorkflow(&stubApplyWorkflow{})
			job.lifecycle.Status = models.JobStatusCompleted
			job.lifecycle.applyGeneration = 62
			var receipt uint64
			var phaseCalls, persists atomic.Int32
			persistEntered, releasePersist := make(chan struct{}), make(chan struct{})
			var release sync.Once
			t.Cleanup(func() { release.Do(func() { close(releasePersist) }) })
			job.deps.PersistFn = func() error {
				if persists.Add(1) == 1 {
					close(persistEntered)
					<-releasePersist
					if fail {
						return errors.New("entry persist refused")
					}
				}
				return nil
			}
			job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, cfg ApplyPhaseConfig) {
				phaseCalls.Add(1)
				assert.Equal(t, uint64(63), atomic.LoadUint64(cfg.ApplyGenerationRef), "callbacks start with the exact request receipt")
				inputs.Lifecycle.MarkCompleted()
			})
			result := make(chan error, 1)
			go func() {
				result <- job.Controller().StartApply(context.Background(), ApplyPhaseConfig{ApplyGenerationRef: &receipt})
			}()
			select {
			case <-persistEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("entry persistence never started")
			}
			assert.Zero(t, atomic.LoadUint64(&receipt), "an uncommitted admission cannot prove ownership")
			assert.Zero(t, phaseCalls.Load())
			assert.Equal(t, uint64(63), job.lifecycle.StatusSnapshot().ApplyGeneration)
			release.Do(func() { close(releasePersist) })
			var err error
			select {
			case err = <-result:
			case <-time.After(3 * time.Second):
				t.Fatal("StartApply did not return after persistence")
			}
			if fail {
				require.ErrorContains(t, err, "entry persist refused")
				assert.Zero(t, atomic.LoadUint64(&receipt))
				assert.Zero(t, phaseCalls.Load())
				assert.Equal(t, uint64(62), job.lifecycle.StatusSnapshot().ApplyGeneration, "failed claim rolls back its exact predecessor")
				require.ErrorContains(t, job.Controller().Wait(), "failed")
			} else {
				require.NoError(t, err)
				require.NoError(t, job.Controller().Wait())
				assert.Equal(t, uint64(63), atomic.LoadUint64(&receipt))
				assert.Equal(t, int32(1), phaseCalls.Load())
			}
		})
	}
}

func TestStartApplyGenerationFence_CanceledAdmissionHasNoReceipt(t *testing.T) {
	for _, kind := range []string{"before claim", "canceled context", "expired context", "queued cancel", "queued delete"} {
		t.Run(kind, func(t *testing.T) {
			job := newBatchJob(nil)
			job.Controller().SetWorkflow(&stubApplyWorkflow{})
			job.lifecycle.Status = models.JobStatusCompleted
			job.lifecycle.applyGeneration = 7
			var receipt uint64
			var phaseCalls atomic.Int32
			job.applyPhase = generationFenceApplyPhase(func(_ context.Context, inputs applyPhaseInputs, _ ApplyPhaseConfig) {
				phaseCalls.Add(1)
				inputs.Lifecycle.MarkCompleted()
			})
			ctx := context.Background()
			if kind == "before claim" {
				job.lifecycle.cancelled = true
			} else if kind == "canceled context" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			} else if kind == "expired context" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Unix(0, 0))
				defer cancel()
			}
			queued := kind == "queued cancel" || kind == "queued delete"
			if queued {
				release, err := job.admission.AdmitShared()
				require.NoError(t, err)
				defer release()
			}
			result := make(chan error, 1)
			go func() { result <- job.Controller().StartApply(ctx, ApplyPhaseConfig{ApplyGenerationRef: &receipt}) }()
			if queued {
				require.Eventually(t, func() bool {
					job.admission.mu.Lock()
					defer job.admission.mu.Unlock()
					return job.admission.pendingPhase == 1
				}, 3*time.Second, time.Millisecond)
				if kind == "queued cancel" {
					job.lifecycle.Cancel()
				} else {
					job.admission.MarkGone()
				}
			}
			select {
			case err := <-result:
				if kind == "queued delete" {
					require.ErrorIs(t, err, ErrJobGone)
				} else {
					require.NoError(t, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("aborted admission did not return")
			}
			assert.Zero(t, atomic.LoadUint64(&receipt))
			assert.Zero(t, phaseCalls.Load())
			assert.Equal(t, uint64(7), job.lifecycle.StatusSnapshot().ApplyGeneration)
		})
	}
}

const skippedFencePath = "/source/IPX-777.mp4"

type skippedFenceFixture struct {
	store                      resultstore.Store
	movie                      *models.Movie
	afc                        *ApplyFileContext
	inputs                     applyPhaseInputs
	cfg                        ApplyPhaseConfig
	skipped, failed, organized int
	failureMessage             string
}

func newSkippedFenceFixture(t *testing.T) *skippedFenceFixture {
	t.Helper()
	movie := &models.Movie{ID: "IPX-777", Title: "Reviewed title", Poster: models.PosterState{PosterURL: "https://same.example/p.jpg"}}
	store := resultstore.New(1, []string{skippedFencePath})
	store.UpdateFileResult(skippedFencePath, &resultstore.MovieResult{
		ResultID:      "res-378",
		FileMatchInfo: models.FileMatchInfo{Path: skippedFencePath, MovieID: movie.ID},
		Movie:         movie, Status: models.JobStatusFailed,
		Error: "prior collision", ErrorCode: "VIDEO_COLLISION_STALE",
		VideoCollision: &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE"},
	})
	store.SetProvenance(skippedFencePath, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "user"}})
	before, err := store.GetMovieResult(skippedFencePath)
	require.NoError(t, err)
	f := &skippedFenceFixture{store: store, movie: movie, inputs: makeApplyInputs(nil)}
	f.inputs.Updater = store
	f.inputs.HistoryRepo = mocks.NewMockHistoryRepositoryInterface(t)
	f.afc = &ApplyFileContext{FilePath: skippedFencePath, Movie: movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: movie.Clone()}
	f.cfg = ApplyPhaseConfig{
		OnFileSkipped:   func(string) { f.skipped++ },
		OnFileOrganized: func(string) { f.organized++ },
		OnFileFailed:    func(_ string, message string) { f.failed++; f.failureMessage = message },
	}
	return f
}

func (f *skippedFenceFixture) run(t *testing.T) applyFileOutcome {
	t.Helper()
	return interpretApplyResult(skippedFencePath, f.movie, time.Now(), time.Minute, f.inputs, f.cfg, t.Context(), f.afc, &workflow.ApplyResult{Movie: f.movie, VideoOutcome: "skipped"}, nil)
}

func (f *skippedFenceFixture) assertFenced(t *testing.T, outcome applyFileOutcome, before map[string]*resultstore.MovieResult, provenance *resultstore.ProvenanceData) {
	t.Helper()
	require.True(t, outcome.Failed)
	require.False(t, outcome.Success)
	require.False(t, outcome.Cancelled)
	require.Contains(t, outcome.ErrorMsg, "persist skipped Apply receipt: ")
	if f.cfg.OnFileFailed != nil {
		require.Equal(t, 1, f.failed)
		require.Equal(t, outcome.ErrorMsg, f.failureMessage)
	} else {
		require.Zero(t, f.failed)
	}
	require.Zero(t, f.skipped)
	require.Zero(t, f.organized)
	require.Equal(t, before, f.store.CloneResults(), "fencing must preserve result identity, revision, and all receipt fields")
	require.Equal(t, provenance, f.store.GetProvenance(skippedFencePath))
	require.Empty(t, f.inputs.Broadcaster.(*stubBroadcaster).events)
}

type skippedFenceUpdater struct {
	resultstore.Store
	atomicCalls int
	beforeWrite func()
}

func (u *skippedFenceUpdater) AtomicUpdateFileResultWithProvenance(path string, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	u.atomicCalls++
	if u.beforeWrite != nil {
		u.beforeWrite()
	}
	return u.Store.AtomicUpdateFileResultWithProvenance(path, update)
}

func TestInterpretSkippedVideoPreservesUnresolvedPromoteWitnessRevision(t *testing.T) {
	for _, failureCallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-failure-callback", true: "failure-callback"}[failureCallback], func(t *testing.T) {
			f := newSkippedFenceFixture(t)
			before := f.store.CloneResults()
			provenance := f.store.GetProvenance(skippedFencePath)
			fs, dir := witnessFixture(t)
			witness := poster.PromoteWitness{PosterID: f.movie.ID, URL: f.movie.Poster.PosterURL, ResultID: before[skippedFencePath].ResultID, PrevRevision: before[skippedFencePath].Revision, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old-bytes"))}}
			payload, err := json.Marshal(witness)
			require.NoError(t, err)
			require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-"+f.movie.ID+".json"), payload, 0o644))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, f.movie.ID+".jpg"), []byte("uncommitted-refresh"), 0o644))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, f.movie.ID+".jpg.bak"), []byte("old-bytes"), 0o644))
			editor := newEditorForStore(f.store)
			editor.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-W1"})
			require.True(t, editor.family().isPromoteWitnessUnresolved(f.movie.ID))
			f.inputs.Family = editor.family()
			updater := &skippedFenceUpdater{Store: f.store}
			f.inputs.Updater = updater
			if !failureCallback {
				f.cfg.OnFileFailed = nil
			}
			outcome := f.run(t)
			f.assertFenced(t, outcome, before, provenance)
			require.Contains(t, outcome.ErrorMsg, "promote witness for IPX-777 unresolved")
			require.Zero(t, updater.atomicCalls)
			require.True(t, editor.family().isPromoteWitnessUnresolved(f.movie.ID))

			payload, err = json.Marshal(f.store.CloneResults())
			require.NoError(t, err)
			repo := mocks.NewMockJobRepositoryInterface(t)
			repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(payload)}, nil)
			cleaner := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
			n, err := cleaner.ReconcileRekeyWitnesses(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, n)
			content, err := afero.ReadFile(fs, filepath.Join(dir, f.movie.ID+".jpg"))
			require.NoError(t, err)
			require.Equal(t, "old-bytes", string(content), "skipped failure must not make startup discard the same-URL refresh backup")
			require.False(t, editor.family().isPromoteWitnessUnresolved(f.movie.ID))
		})
	}
}

func TestInterpretSkippedVideoFencesRekeyedIdentity(t *testing.T) {
	for _, callbackOnly := range []bool{false, true} {
		for _, missingMovie := range []bool{false, true} {
			name := "settled"
			if callbackOnly {
				name = "callback-only"
			}
			if missingMovie {
				name += "/match-fallback"
			} else {
				name += "/canonical"
			}
			t.Run(name, func(t *testing.T) {
				f := newSkippedFenceFixture(t)
				rekeyed := f.store.CloneResults()[skippedFencePath]
				rekeyed.Movie.ID = "NEW-378"
				if missingMovie {
					rekeyed.Movie = nil
					rekeyed.FileMatchInfo.MovieID = "NEW-378"
				}
				f.store.UpdateFileResult(skippedFencePath, rekeyed)
				before, provenance := f.store.CloneResults(), f.store.GetProvenance(skippedFencePath)
				updater := &skippedFenceUpdater{Store: f.store}
				invisible := &callbackOnlyUpdater{inner: f.store}
				f.inputs.Updater = updater
				if callbackOnly {
					f.inputs.Updater = invisible
				}
				outcome := f.run(t)
				f.assertFenced(t, outcome, before, provenance)
				require.Contains(t, outcome.ErrorMsg, "result identity changed during Apply")
				require.Zero(t, updater.atomicCalls)
				if callbackOnly {
					require.Equal(t, 1, invisible.calls)
				}
			})
		}
	}
}

func TestInterpretSkippedVideoCallbackFencesConcurrentRekey(t *testing.T) {
	f := newSkippedFenceFixture(t)
	entered, rekeyed := make(chan struct{}), make(chan struct{})
	var before map[string]*resultstore.MovieResult
	var provenance *resultstore.ProvenanceData
	go func() {
		<-entered
		current := f.store.CloneResults()[skippedFencePath]
		current.Movie.ID, current.Movie.Title = "NEW-378", "Concurrent review"
		f.store.UpdateFileResult(skippedFencePath, current)
		f.store.SetProvenance(skippedFencePath, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "concurrent-user"}})
		before, provenance = f.store.CloneResults(), f.store.GetProvenance(skippedFencePath)
		close(rekeyed)
	}()
	updater := &skippedFenceUpdater{Store: f.store, beforeWrite: func() {
		close(entered)
		select {
		case <-rekeyed:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent rekey did not finish")
		}
	}}
	f.inputs.Updater = updater
	outcome := f.run(t)
	f.assertFenced(t, outcome, before, provenance)
	require.Equal(t, 1, updater.atomicCalls)
	require.Contains(t, outcome.ErrorMsg, "result identity changed during Apply")
}

func TestInterpretSkippedVideoSerializesFamilyWitnessCheckAndWrite(t *testing.T) {
	for _, heldKey := range []string{"Z", "_"} {
		t.Run(heldKey, func(t *testing.T) {
			f := newSkippedFenceFixture(t)
			f.movie.ID = "_"
			current := f.store.CloneResults()[skippedFencePath]
			current.Movie.ID, current.FileMatchInfo.MovieID = "_", "z"
			f.store.UpdateFileResult(skippedFencePath, current)
			f.afc.MovieResult = current.Clone()
			f.afc.Match.MovieID = "_"
			before, provenance := f.store.CloneResults(), f.store.GetProvenance(skippedFencePath)
			reg := newKeyedMutexRegistry()
			releaseEdit := reg.Acquire(heldKey)
			defer func() {
				if releaseEdit != nil {
					releaseEdit()
				}
			}()
			requested := make(chan []string, 1)
			probed := make(chan struct{}, 1)
			witnessPending := false
			fam := &movieFamily{
				store: f.store,
				locker: lockerFunc(func(ids []string) func() {
					requested <- append([]string(nil), ids...)
					return reg.AcquireMany(ids)
				}),
				promoteWitness: func(string) bool { probed <- struct{}{}; return witnessPending },
			}
			f.inputs.Family = fam
			updater := &skippedFenceUpdater{Store: f.store}
			f.inputs.Updater = updater
			done := make(chan applyFileOutcome, 1)
			go func() { done <- f.run(t) }()
			select {
			case ids := <-requested:
				require.ElementsMatch(t, []string{"z", "_"}, ids)
			case <-time.After(2 * time.Second):
				t.Fatal("skip did not request the alias/canonical family acquisition")
			}
			select {
			case <-probed:
				t.Fatal("witness checked outside the family lock")
			case <-done:
				t.Fatal("skip wrote through a held family lock")
			case <-time.After(25 * time.Millisecond):
			}
			witnessPending = true
			releaseEdit()
			releaseEdit = nil
			select {
			case outcome := <-done:
				f.assertFenced(t, outcome, before, provenance)
			case <-time.After(2 * time.Second):
				t.Fatal("skip deadlocked after the review edit released its key")
			}
			require.Zero(t, updater.atomicCalls)
			unlocked := make(chan struct{})
			go func() { reg.AcquireMany([]string{"_", "z"})(); close(unlocked) }()
			select {
			case <-unlocked:
			case <-time.After(2 * time.Second):
				t.Fatal("skip leaked its family lock")
			}
		})
	}
}

func TestInterpretSkippedVideoHoldsFamilyLockThroughReceiptPublication(t *testing.T) {
	f := newSkippedFenceFixture(t)
	reg := newKeyedMutexRegistry()
	f.inputs.Family = &movieFamily{
		store:          f.store,
		locker:         reg,
		promoteWitness: func(string) bool { return false },
	}
	entered, publish := make(chan struct{}), make(chan struct{})
	updater := &skippedFenceUpdater{Store: f.store, beforeWrite: func() { close(entered); <-publish }}
	f.inputs.Updater = updater
	history := mocks.NewMockHistoryRepositoryInterface(t)
	history.EXPECT().Create(mock.Anything, mock.MatchedBy(func(h *models.History) bool { return h.Status == models.HistoryStatusSkipped })).Return(nil).Once()
	f.inputs.HistoryRepo = history
	done := make(chan applyFileOutcome, 1)
	go func() { done <- f.run(t) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("skip did not reach receipt publication")
	}
	editRequested, editDone := make(chan struct{}), make(chan struct{})
	go func() {
		close(editRequested)
		reg.AcquireMany([]string{f.movie.ID})()
		close(editDone)
	}()
	<-editRequested
	select {
	case <-editDone:
		t.Fatal("review edit entered between witness check and receipt publication")
	case <-time.After(25 * time.Millisecond):
	}
	close(publish)
	select {
	case outcome := <-done:
		require.True(t, outcome.Success)
		require.False(t, outcome.Failed)
	case <-time.After(2 * time.Second):
		t.Fatal("receipt publication did not finish")
	}
	select {
	case <-editDone:
	case <-time.After(2 * time.Second):
		t.Fatal("review edit could not resume after receipt publication")
	}
	require.Equal(t, 1, f.skipped)
	require.Zero(t, f.failed)
	require.Equal(t, 1, updater.atomicCalls)
}

// D5 headline scenario: a review edit committed mid-apply survives EVERY
// write-back path (success, failure, panic-recovery). Editable-set coverage:
// crop geometry (Poster payload) AND title — live drift beats the phase's
// stale value; phase-computed state always stays phase-side.
func TestApplyPhase_PostApplyWriteBack_PreservesConcurrentReviewEdits(t *testing.T) {
	const path = "/f/wb.mp4"
	baselineMovie := func() *models.Movie {
		return &models.Movie{ID: "WB-1", Title: "phase-entry-title", Poster: models.PosterState{PosterURL: "https://s/poster.jpg"}}
	}
	seedLiveEdit := func(t *testing.T) resultstore.Store {
		// The user edited title + crop geometry mid-phase (drift vs baseline).
		store := resultstore.New(1, []string{path})
		store.UpdateFileResult(path, &resultstore.MovieResult{
			ResultID: "res-wb",
			Status:   models.JobStatusRunning,
			Movie: &models.Movie{ID: "WB-1", Title: "user-edit", Poster: models.PosterState{
				PosterURL: "https://s/poster.jpg", CroppedPosterURL: "wb-cropped.jpg",
				PosterCropBounds: &models.CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5},
			}},
			FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: "WB-1"},
		})
		return store
	}
	afcFor := func() *ApplyFileContext {
		return &ApplyFileContext{FilePath: path, Match: models.FileMatchInfo{Path: path, MovieID: "WB-1"}}
	}
	assertEditsPreserved := func(t *testing.T, store resultstore.Store) *resultstore.MovieResult {
		t.Helper()
		final, err := store.GetMovieResult(path)
		require.NoError(t, err)
		require.NotNil(t, final.Movie)
		assert.Equal(t, "user-edit", final.Movie.Title, "mid-apply review edit survives the write-back")
		require.NotNil(t, final.Movie.Poster.PosterCropBounds, "committed geometry survives")
		assert.Equal(t, 0.5, final.Movie.Poster.PosterCropBounds.Width)
		assert.Equal(t, "wb-cropped.jpg", final.Movie.Poster.CroppedPosterURL)
		return final
	}

	t.Run("success", func(t *testing.T) {
		store := seedLiveEdit(t)
		inputs := minimalApplyInputs(t, store, true)
		// Phase-side output: a stale-metadata movie computed from the baseline,
		// carrying phase-computed description edits the user never made.
		phaseOut := baselineMovie()
		result := &workflow.ApplyResult{Movie: phaseOut}
		interpretApplyResult(path, baselineMovie(), time.Now(), time.Minute, inputs, ApplyPhaseConfig{}, context.Background(), afcFor(), result, nil)
		final := assertEditsPreserved(t, store)
		assert.Equal(t, models.JobStatusRunning, final.Status)
	})

	t.Run("failure", func(t *testing.T) {
		store := seedLiveEdit(t)
		inputs := minimalApplyInputs(t, store, true)
		outcome := interpretApplyResult(path, baselineMovie(), time.Now(), time.Minute, inputs, ApplyPhaseConfig{}, context.Background(), afcFor(), nil, errors.New("engine wedged"))
		assert.True(t, outcome.Failed)
		final := assertEditsPreserved(t, store)
		assert.Equal(t, models.JobStatusFailed, final.Status, "failure status still writes")
	})

	t.Run("panic", func(t *testing.T) {
		store := seedLiveEdit(t)
		outcome := &applyFileOutcome{}
		rc := recoveryContext{
			filePath: path,
			fmi:      models.FileMatchInfo{Path: path, MovieID: "WB-1"},
			movie:    baselineMovie(),
			updater:  store,
		}
		recoverFn := withFileRecovery(rc, outcome)
		func() {
			defer recoverFn()
			panic("boom")
		}()
		assert.True(t, outcome.Failed)
		final := assertEditsPreserved(t, store)
		assert.Equal(t, models.JobStatusFailed, final.Status)
		assert.NotEmpty(t, final.Error)
	})
}

func TestApplyWritebackCollisionRace_DoesNotPublishStaleResultPR260(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	ctx := context.Background()
	const filePath = "/source/PR260-race.mp4"
	const contentID = "pr260-race"
	const movieID = "PR260-RACE"

	source := models.Actress{FirstName: "Source", LastName: "Identity", Verified: true, Origin: "scrape"}
	target := models.Actress{FirstName: "Canonical", LastName: "Identity", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&target).Error)
	movie := models.Movie{ContentID: contentID, ID: movieID, Title: "Persisted title"}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: contentID, ActressID: source.ID, CreditedName: "Source Identity", Origin: "scrape"}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{source}))
	collision := models.CreditCollision{
		CreditID:       credit.ID,
		MovieContentID: contentID,
		Field:          models.CreditFieldCreditedName,
		ReportedValue:  "Source Identity",
		CanonicalValue: "Canonical Identity",
		Status:         models.CollisionStatusOpen,
		Occurrences:    1,
	}
	require.NoError(t, db.Create(&collision).Error)

	old := &models.Movie{
		ID:               movieID,
		ContentID:        contentID,
		Title:            "Stale apply title",
		OriginalFileName: "stale-file.mkv",
		Actresses:        []models.Actress{source},
		Credits: []models.MovieCredit{{
			MovieContentID: contentID,
			ActressID:      source.ID,
			CreditedName:   "Source Identity",
			Actress:        &source,
		}},
	}
	store := resultstore.New(1, []string{filePath})
	store.UpdateFileResult(filePath, &resultstore.MovieResult{
		ResultID: "pr260-race-result",
		Revision: 1,
		Status:   models.JobStatusCompleted,
		Movie:    old.Clone(),
		FileMatchInfo: models.FileMatchInfo{
			Path:    filePath,
			MovieID: movieID,
		},
	})
	initial, err := repos.MovieRepo.FindByID(ctx, movieID)
	require.NoError(t, err)
	require.Len(t, initial.Actresses, 1)
	assert.Equal(t, source.ID, initial.Actresses[0].ID)
	assert.Zero(t, initial.RenderGeneration)

	entered := make(chan struct{})
	resume := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(resume)
		}
	}()
	wf := &pausedApplyWorkflow{
		stubApplyWorkflow: stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: old.Clone()}},
		entered:           entered,
		resume:            resume,
	}
	inputs := makeApplyInputs(wf)
	inputs.Updater = store
	inputs.MovieRepo = repos.MovieRepo
	inputs.Results = map[string]*resultstore.MovieResult{
		filePath: {
			ResultID: "pr260-race-result",
			Revision: 1,
			Status:   models.JobStatusCompleted,
			Movie:    old.Clone(),
			FileMatchInfo: models.FileMatchInfo{
				Path:    filePath,
				MovieID: movieID,
			},
		},
	}
	done := make(chan struct{})
	go func() {
		NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{Destination: "/output"})
		close(done)
	}()
	<-entered
	paused := wf.getLastCmd()
	require.NotNil(t, paused.Movie)
	require.Len(t, paused.Movie.Actresses, 1)
	assert.Equal(t, source.ID, paused.Movie.Actresses[0].ID)

	_, err = database.NewCollisionService(db).Resolve(ctx, collision.ID, models.CollisionResolutionReassign, target.ID)
	require.NoError(t, err)
	committed, err := repos.MovieRepo.FindByID(ctx, movieID)
	require.NoError(t, err)
	require.Len(t, committed.Actresses, 1)
	require.Len(t, committed.Credits, 1)
	assert.Equal(t, target.ID, committed.Actresses[0].ID)
	assert.Equal(t, target.ID, committed.Credits[0].ActressID)
	assert.True(t, committed.RenderDirty)
	assert.EqualValues(t, 1, committed.RenderGeneration)

	close(resume)
	released = true
	<-done

	final, err := store.GetMovieResult(filePath)
	require.NoError(t, err)
	require.NotNil(t, final.Movie)
	require.Len(t, final.Movie.Actresses, 1)
	require.Len(t, final.Movie.Credits, 1)
	assert.Equal(t, uint64(1), final.Revision)
	assert.Equal(t, source.ID, final.Movie.Actresses[0].ID)
	assert.Equal(t, source.ID, final.Movie.Credits[0].ActressID)
	persisted, err := repos.MovieRepo.FindByID(ctx, movieID)
	require.NoError(t, err)
	assert.True(t, persisted.RenderDirty)
	assert.EqualValues(t, 1, persisted.RenderGeneration)
}

func TestApplyPublicationFence_CleanupOnFailureAndCancellationPR260(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	ctx := context.Background()
	const contentID = "pr260-fence-cleanup"
	movie := models.Movie{ContentID: contentID, ID: "PR260-FENCE-CLEANUP", Title: "Fence cleanup"}
	require.NoError(t, db.Create(&movie).Error)

	fencer, ok := repos.MovieRepo.(database.ApplyPublicationFencer)
	require.True(t, ok)
	callbackErr := errors.New("publication callback failed")
	err := fencer.WithApplyPublicationFence(ctx, contentID, 0, func(*models.Movie) error {
		return callbackErr
	})
	require.ErrorIs(t, err, callbackErr)
	require.NoError(t, db.Model(&models.Movie{}).Where("content_id = ?", contentID).Update("render_dirty", true).Error)

	cancelled, cancel := context.WithCancel(ctx)
	err = fencer.WithApplyPublicationFence(cancelled, contentID, 0, func(*models.Movie) error {
		cancel()
		return context.Canceled
	})
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, db.Model(&models.Movie{}).Where("content_id = ?", contentID).Update("render_dirty", false).Error)

	persisted, err := repos.MovieRepo.FindByID(ctx, movie.ID)
	require.NoError(t, err)
	assert.False(t, persisted.RenderDirty)
	assert.Zero(t, persisted.RenderGeneration)
}

type pausedApplyWorkflow struct {
	stubApplyWorkflow
	entered chan struct{}
	resume  <-chan struct{}
}

func (s *pausedApplyWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCalled++
	s.lastCmd = cmd
	result := s.applyResult
	err := s.applyErr
	s.mu.Unlock()
	close(s.entered)
	<-s.resume
	return result, err
}

// codex cloud P2: every PATCH-editable field participates in the apply
// closeout merge — a concurrent review edit on any of these overrides the
// phase's frozen value, never the reverse.
func TestMergeLiveReviewEditsNewFields(t *testing.T) {
	frozen := &models.Movie{ID: "A-1", Title: "phase"}
	live := frozen.Clone()
	live.OriginalFileName = "renamed.mkv"
	live.RatingWarning = "R18"
	live.SourceName = "dmm"
	live.SourceURL = "https://dmm/x"
	live.Translations = []models.MovieTranslation{{Language: "en", Title: "English name"}}
	out := mergeLiveReviewEdits(frozen, frozen, live)
	assert.Equal(t, "renamed.mkv", out.OriginalFileName)
	assert.Equal(t, "R18", out.RatingWarning)
	assert.Equal(t, "dmm", out.SourceName)
	assert.Equal(t, "https://dmm/x", out.SourceURL)
	assert.Len(t, out.Translations, 1)
	assert.Equal(t, "English name", out.Translations[0].Title)

	// no-drift control: untouched fields keep the phase value.
	frozen2 := &models.Movie{ID: "A-2", SourceName: "freeze"}
	live2 := frozen2.Clone()
	live2.Title = "user edit"
	out2 := mergeLiveReviewEdits(frozen2, frozen2, live2)
	assert.Equal(t, "user edit", out2.Title)
	assert.Equal(t, "freeze", out2.SourceName, "unchanged field follows the phase")
}

func TestApplyWriteBack_MergesEditableSet_AdditionalFields(t *testing.T) {
	t.Run("original_title_and_director", func(t *testing.T) {
		baseline := &models.Movie{ID: "X-1", OriginalTitle: "orig", Director: "dir-a"}
		phaseOut := &models.Movie{ID: "X-1", OriginalTitle: "orig", Director: "dir-stale"}
		live := &models.Movie{ID: "X-1", OriginalTitle: "orig-user", Director: "dir-a"} // user edited original_title mid-phase
		merged := mergeLiveReviewEdits(baseline, phaseOut, live)
		assert.Equal(t, "orig-user", merged.OriginalTitle, "live drift wins")
		assert.Equal(t, "dir-stale", merged.Director, "unedited field: live==baseline ⇒ phase-side value wins")
	})

	t.Run("provenance_per_key_live_wins", func(t *testing.T) {
		frozen := &resultstore.ProvenanceData{
			FieldSources:   map[string]string{"title": "scraper-a", "director": "scraper-b"},
			ActressSources: map[string]string{"A-ONE": "scraper"},
		}
		live := &resultstore.ProvenanceData{
			FieldSources:   map[string]string{"title": "user"},
			ActressSources: map[string]string{"A-ONE": "user"},
		}
		got := mergeWriteBackProvenance(frozen, live)
		require.NotNil(t, got)
		assert.Equal(t, map[string]string{"title": "user", "director": "scraper-b"}, got.FieldSources,
			"live wins its edited keys; frozen keeps the rest")
		assert.Equal(t, map[string]string{"A-ONE": "user"}, got.ActressSources)
	})

	t.Run("scraper_results_resolve_as_one_global_set", func(t *testing.T) {
		frozen := &resultstore.ProvenanceData{
			FieldSources:   map[string]string{"director": "scraper"},
			ScraperResults: []*models.ScraperResult{{Source: "dmm", Title: "old"}},
		}
		liveSame := &resultstore.ProvenanceData{
			FieldSources:   map[string]string{"title": "user"},
			ScraperResults: []*models.ScraperResult{{Source: "dmm", Title: "old"}},
		}
		kept := mergeWriteBackProvenance(frozen, liveSame)
		require.Len(t, kept.ScraperResults, 1)
		assert.Equal(t, "old", kept.ScraperResults[0].Title, "unchanged raw set falls back to frozen")
		assert.Equal(t, map[string]string{"director": "scraper", "title": "user"}, kept.FieldSources)

		liveRescrape := &resultstore.ProvenanceData{
			FieldSources:   map[string]string{"title": "rescrape"},
			ScraperResults: []*models.ScraperResult{{Source: "r18dev", Title: "new"}},
		}
		updated := mergeWriteBackProvenance(frozen, liveRescrape)
		require.Len(t, updated.ScraperResults, 1)
		assert.Equal(t, "r18dev", updated.ScraperResults[0].Source, "changed live raw set wins globally")
	})

	t.Run("provenance_empty_maps_collapse_to_nil", func(t *testing.T) {
		got := mergeWriteBackProvenance(&resultstore.ProvenanceData{}, &resultstore.ProvenanceData{})
		require.NotNil(t, got)
		assert.Nil(t, got.FieldSources)
		assert.Nil(t, got.ActressSources)
	})

	t.Run("provenance_nil_sides", func(t *testing.T) {
		frozen := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "scraper"}}
		live := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "user"}}
		assert.Nil(t, mergeWriteBackProvenance(nil, nil))
		gotFrozen := mergeWriteBackProvenance(frozen, nil)
		require.NotNil(t, gotFrozen)
		assert.Equal(t, map[string]string{"title": "scraper"}, gotFrozen.FieldSources, "nil live ⇒ frozen")
		gotLive := mergeWriteBackProvenance(nil, live)
		require.NotNil(t, gotLive)
		assert.Equal(t, map[string]string{"title": "user"}, gotLive.FieldSources, "nil frozen ⇒ live")
	})
}

func TestApplyPhasePassesRepositoryPublicationFenceToWorkflowPR260(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	fencer, ok := repos.MovieRepo.(database.ApplyPublicationFencer)
	require.True(t, ok)

	movie := &models.Movie{ID: "PR260-WIRING", ContentID: "pr260-wiring", Title: "Wiring"}
	require.NoError(t, db.Create(movie).Error)
	path := "/source/PR260-WIRING.mp4"
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: movie}}
	inputs := makeApplyInputs(wf)
	inputs.MovieRepo = repos.MovieRepo
	inputs.Results[path] = &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID},
		Status:        models.JobStatusCompleted,
		Movie:         movie,
	}

	NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
		Destination:     "/output",
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true},
	})

	require.Equal(t, 1, wf.getApplyCalled())
	require.Same(t, fencer, wf.getLastCmd().PublicationFence)
}

func TestBatchJobFactoryCarriesPublicationFenceToJobConfigPR260(t *testing.T) {
	db := newActressEditTestDB(t)
	repos := db.Repositories()
	fencer, ok := repos.MovieRepo.(database.ApplyPublicationFencer)
	require.True(t, ok)

	factory := NewBatchJobFactory(nil, nil, nil, nil, BatchJobConfig{}, nil, fencer)
	cfg := factory.(*batchJobFactory).buildJobConfig(BatchJobOptions{})
	require.Same(t, fencer, cfg.PublicationFence)
}
