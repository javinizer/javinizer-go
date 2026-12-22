package resultstore

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

// Direct unit tests for MovieLookup/FileFinder methods that previously had
// coverage only through BatchJob integration tests. These exercise the Store
// interface alone — no BatchJob, workflow, or worker package types required.

func TestStore_FindMovieResultForMovieID(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "a.mp4", MovieID: "MID-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})

	mr, err := rt.FindMovieResultForMovieID("MID-1")
	require.NoError(t, err)
	require.NotNil(t, mr.Movie)
	assert.Equal(t, "MID-1", mr.Movie.ID)

	// Case-insensitive lookup.
	mr2, err := rt.FindMovieResultForMovieID("mid-1")
	require.NoError(t, err)
	assert.Equal(t, "MID-1", mr2.Movie.ID)

	_, err = rt.FindMovieResultForMovieID("NOPE")
	assert.Error(t, err)
}

func TestStore_GetMovieResultsForMovieID(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "a.mp4", MovieID: "MID-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})
	rt.UpdateFileResult("b.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "b.mp4", MovieID: "MID-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})

	results := rt.GetMovieResultsForMovieID("MID-1")
	assert.Len(t, results, 2)
	assert.Empty(t, rt.GetMovieResultsForMovieID("none"))
}

func TestStore_GetFileMatchInfosForMovieID(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "a.mp4", MovieID: "MID-1", PartNumber: 1},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})
	rt.UpdateFileResult("b.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "b.mp4", MovieID: "MID-1", PartNumber: 2},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})

	infos := rt.GetFileMatchInfosForMovieID("MID-1")
	assert.Len(t, infos, 2)
}

func TestStore_OtherResultUsesMovieID(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "a.mp4", MovieID: "MID-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})
	rt.UpdateFileResult("b.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "b.mp4", MovieID: "MID-1"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "MID-1"},
	})

	assert.True(t, rt.OtherResultUsesMovieID("a.mp4", "MID-1"), "b.mp4 also uses MID-1")
	assert.False(t, rt.OtherResultUsesMovieID("a.mp4", "NOPE"))
}

func TestStore_LoadResultsRaw_AndRebuildIndexes(t *testing.T) {
	rt := New(0, nil).(*ResultTracker)
	results := map[string]*MovieResult{
		"a.mp4": {ResultID: "rid-a", FileMatchInfo: models.FileMatchInfo{MovieID: "MID-1"}, Movie: &models.Movie{ID: "MID-1"}, Status: models.JobStatusCompleted},
	}
	fmi := map[string]models.FileMatchInfo{"a.mp4": {MovieID: "MID-1"}}
	rt.LoadResultsRaw(results, fmi)
	rt.RebuildIndexes()

	paths := rt.FindFilePathsForMovieID("MID-1")
	assert.Contains(t, paths, "a.mp4")
	info, ok := rt.GetFileMatchInfo("a.mp4")
	require.True(t, ok)
	assert.Equal(t, "MID-1", info.MovieID)
}

func TestStore_ForceCompleteProgress(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{Status: models.JobStatusCompleted})
	// One of two completed → 50%.
	_, prog := rt.SnapshotForStatus()
	assert.InDelta(t, 50.0, prog.Progress, 0.1)

	rt.ForceCompleteProgress()
	_, prog = rt.SnapshotForStatus()
	assert.InDelta(t, 100.0, prog.Progress, 0.001)
}

func TestStore_RawResults_ReturnsMutablePointers(t *testing.T) {
	rt := New(1, []string{"a.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MID-1"}})
	raw := rt.RawResults()
	assert.Len(t, raw, 1)
	_, ok := raw["a.mp4"]
	assert.True(t, ok)
}

func TestStore_SetGoneChecker(t *testing.T) {
	rt := New(0, nil)
	assert.False(t, rt.IsGone())
	rt.SetGoneChecker(func() bool { return true })
	assert.True(t, rt.IsGone())
}

func TestStore_ConcurrentSetGoneCheckerAndIsGone(t *testing.T) {
	store := New(3, []string{"a.mp4", "b.mp4", "c.mp4"})
	done := make(chan struct{})

	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			store.SetGoneChecker(func() bool { return i%2 == 0 })
		}
	}()

	for i := 0; i < 1000; i++ {
		_ = store.IsGone()
	}

	<-done
}

func TestStore_NewFromSnapshot_NilMaps(t *testing.T) {
	store := NewFromSnapshot(3, []string{"a.mp4", "b.mp4", "c.mp4"}, nil, nil, nil, nil, 1, 0, 33.3)
	snap, prog := store.SnapshotForStatus()
	assert.Equal(t, 3, prog.TotalFiles)
	assert.Equal(t, 1, prog.Completed)
	assert.Equal(t, 33.3, prog.Progress)
	assert.NotNil(t, snap.Results)
	assert.NotNil(t, snap.Provenance)
	assert.NotNil(t, snap.FileMatchInfo)
	assert.NotNil(t, snap.Excluded)
}

func TestStore_LoadResultsRaw_NilMaps(t *testing.T) {
	store := New(2, []string{"a.mp4", "b.mp4"})
	store.LoadResultsRaw(nil, nil)
	snap := store.SnapshotData()
	assert.NotNil(t, snap.Results)
	assert.NotNil(t, snap.FileMatchInfo)
	// Verify maps are writable (don't panic)
	store.ReplaceResultRaw("a.mp4", &MovieResult{ResultID: "test-id", Status: models.JobStatusCompleted})
	result, err := store.GetMovieResult("a.mp4")
	require.NoError(t, err)
	assert.Equal(t, "test-id", result.ResultID)
}

func TestStagedUpdatePublishesOnlyAfterTransactionSuccess(t *testing.T) {
	for _, mode := range []string{"success", "skipped", "transaction-error-before", "transaction-error-after", "update-error", "double-prepare", "panic-update", "panic-after"} {
		t.Run(mode, func(t *testing.T) {
			store := New(1, []string{"file"})
			store.UpdateFileResult("file", &MovieResult{ResultID: "id", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MOVIE-1"}})
			store.SetProvenance("file", &ProvenanceData{FieldSources: map[string]string{"title": "before"}})
			before, beforeCounts := store.SnapshotForStatus()
			failure := errors.New("transaction did not commit")
			update := func(current *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
				current.Movie.Title = "After"
				current.Status = models.JobStatusFailed
				prov.FieldSources["title"] = "after"
				if mode == "update-error" {
					return current, prov, failure
				}
				if mode == "panic-update" {
					panic("update panic")
				}
				return current, prov, nil
			}
			run := func() error {
				return store.AtomicUpdateFileResultWithProvenanceAfter("file", func(prepare func() error) error {
					// Transaction entry must not hold the store lock: DB writers
					// can read an envelope before prepare acquires it.
					_, err := store.GetMovieResult("file")
					require.NoError(t, err)
					if mode == "skipped" {
						return nil
					}
					if mode == "transaction-error-before" {
						return failure
					}
					if err := prepare(); err != nil {
						// Even a transaction that ignores prepare failure cannot
						// commit its provisional state.
						return nil
					}
					switch mode {
					case "transaction-error-after":
						return failure
					case "double-prepare":
						_ = prepare()
					case "panic-after":
						panic("commit panic")
					}
					return nil
				}, update)
			}
			if mode == "panic-update" || mode == "panic-after" {
				assert.Panics(t, func() { _ = run() })
			} else if mode == "success" || mode == "skipped" {
				assert.NoError(t, run())
			} else {
				assert.Error(t, run())
			}
			// These reads also prove every error/panic path released the lock.
			after, afterCounts := store.SnapshotForStatus()
			if mode == "success" {
				assert.Equal(t, uint64(2), after.Results["file"].Revision)
				assert.Equal(t, "After", after.Results["file"].Movie.Title)
				assert.Equal(t, "after", after.Provenance["file"].FieldSources["title"])
				assert.Zero(t, afterCounts.Completed)
				assert.Equal(t, 1, afterCounts.Failed)
			} else {
				assert.Equal(t, before, after)
				assert.Equal(t, beforeCounts, afterCounts)
			}
		})
	}
}

func TestStagedUpdateMissingRowCannotPublish(t *testing.T) {
	store := New(0, nil)
	err := store.AtomicUpdateFileResultWithProvenanceAfter("missing", func(prepare func() error) error {
		_ = prepare()
		return nil
	}, func(current *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		t.Fatal("missing row must not invoke updater")
		return current, prov, nil
	})
	require.ErrorContains(t, err, "not found")
	assert.Empty(t, store.GetResults())
}

func TestStagedUpdateReadVisibilityFollowsTransactionOutcome(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "rollback", true: "commit"}[commit], func(t *testing.T) {
			store := New(1, []string{"file"})
			store.UpdateFileResult("file", &MovieResult{ResultID: "stable-id", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "OLD"}, FileMatchInfo: models.FileMatchInfo{MovieID: "OLD"}})
			store.SetProvenance("file", &ProvenanceData{FieldSources: map[string]string{"title": "before"}})
			before, counts := store.SnapshotForStatus()
			prepared, finish := make(chan struct{}), make(chan struct{})
			var finishOnce sync.Once
			unblock := func() { finishOnce.Do(func() { close(finish) }) }
			defer unblock()
			done := make(chan error, 1)
			injected := errors.New("transaction rollback")
			go func() {
				done <- store.AtomicUpdateFileResultWithProvenanceAfter("file", func(prepare func() error) error {
					if err := prepare(); err != nil {
						return err
					}
					close(prepared)
					<-finish
					if !commit {
						return injected
					}
					return nil
				}, func(r *MovieResult, p *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
					r.Movie.ID = "NEW"
					r.FileMatchInfo.MovieID = "NEW"
					r.Status = models.JobStatusFailed
					p.FieldSources["title"] = "after"
					return r, p, nil
				})
			}()
			select {
			case <-prepared:
			case <-time.After(time.Second):
				t.Fatal("staged update did not prepare")
			}
			// A prepared transaction must retain the real lock, independently of
			// whether the concurrent reader below has been scheduled yet.
			tracker := store.(*ResultTracker)
			if tracker.mu.TryRLock() {
				tracker.mu.RUnlock()
				t.Fatal("prepared transaction released the store lock before its outcome")
			}
			readDone := make(chan struct{})
			var result *MovieResult
			var prov *ProvenanceData
			go func() { result, _ = store.GetMovieResult("file"); prov = store.GetProvenance("file"); close(readDone) }()
			select {
			case <-readDone:
				t.Fatal("provisional state became observable before transaction outcome")
			case <-time.After(25 * time.Millisecond):
			}
			unblock()
			var err error
			select {
			case err = <-done:
			case <-time.After(time.Second):
				t.Fatal("staged update did not return")
			}
			if commit {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, injected)
			}
			select {
			case <-readDone:
			case <-time.After(time.Second):
				t.Fatal("store remained locked")
			}
			after, afterCounts := store.SnapshotForStatus()
			if !commit {
				require.Equal(t, before, after)
				require.Equal(t, counts, afterCounts)
				require.Equal(t, "OLD", result.Movie.ID)
				require.Equal(t, "before", prov.FieldSources["title"])
			} else {
				require.Equal(t, "NEW", result.Movie.ID)
				require.Equal(t, "stable-id", result.ResultID)
				require.Equal(t, before.Results["file"].Revision+1, result.Revision)
				require.Equal(t, "after", prov.FieldSources["title"])
				require.Empty(t, store.FindFilePathsForMovieID("OLD"))
				require.Equal(t, []string{"file"}, store.FindFilePathsForMovieID("NEW"))
				require.Zero(t, afterCounts.Completed)
				require.Equal(t, 1, afterCounts.Failed)
			}
		})
	}
}

// Pin the readers' defensive behavior for an inconsistent internal index:
// a dangling entry must never be returned as a successful nil result.
func TestReadStoreRejectsDanglingIndexEntries(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "nil result"
		if missing {
			name = "missing result"
		}
		t.Run(name, func(t *testing.T) {
			const path = "ABC-001.mp4"
			rt := New(1, []string{path}).(*ResultTracker)
			rt.UpdateFileResult(path, &MovieResult{ResultID: "stable-id", Movie: &models.Movie{ID: "ABC-001"}})
			// Inject only the damaged result slot, retaining the real indexes built
			// by UpdateFileResult. No public mutation is claimed to create this state.
			rt.mu.Lock()
			if missing {
				delete(rt.Results, path)
			} else {
				rt.Results[path] = nil
			}
			rt.mu.Unlock()
			lookup, err := rt.FindFileForMovieID("abc-001")
			require.Nil(t, lookup)
			require.EqualError(t, err, `result not found for movie ID "abc-001" at path "ABC-001.mp4"`)
			movie, err := rt.FindMovieResultForMovieID("abc-001")
			require.Nil(t, movie)
			require.EqualError(t, err, `no result for movie ID "abc-001" at path "ABC-001.mp4"`)
			result, foundPath, found := rt.GetFileResultByResultID("stable-id")
			require.Nil(t, result)
			require.Empty(t, foundPath)
			require.False(t, found)
		})
	}
}
