package resultstore

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

func TestStoreLookupsAndCoverageEdges(t *testing.T) {
	rt := New(2, []string{"a.mp4", "b.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("a.mp4", &MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "a.mp4", MovieID: "MID-1", PartNumber: 1}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MID-1"}})
	_, prog := rt.SnapshotForStatus()
	assert.InDelta(t, 50.0, prog.Progress, 0.1)
	rt.ForceCompleteProgress()
	_, prog = rt.SnapshotForStatus()
	assert.InDelta(t, 100.0, prog.Progress, 0.001)

	rt.UpdateFileResult("b.mp4", &MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "b.mp4", MovieID: "MID-1", PartNumber: 2}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MID-1"}})
	mr, err := rt.FindMovieResultForMovieID("mid-1")
	require.NoError(t, err)
	assert.Equal(t, "MID-1", mr.Movie.ID)
	_, err = rt.FindMovieResultForMovieID("NOPE")
	assert.Error(t, err)
	assert.True(t, len(rt.GetMovieResultsForMovieID("MID-1")) == 2 && len(rt.GetMovieResultsForMovieID("none")) == 0 && len(rt.GetFileMatchInfosForMovieID("MID-1")) == 2 && rt.OtherResultUsesMovieID("a.mp4", "MID-1") && !rt.OtherResultUsesMovieID("a.mp4", "NOPE") && rt.RawResults()["a.mp4"] != nil)

	raw := New(0, nil).(*ResultTracker)
	raw.LoadResultsRaw(map[string]*MovieResult{"a.mp4": {ResultID: "rid-a", FileMatchInfo: models.FileMatchInfo{MovieID: "MID-1"}, Movie: &models.Movie{ID: "MID-1"}, Status: models.JobStatusCompleted}}, map[string]models.FileMatchInfo{"a.mp4": {MovieID: "MID-1"}})
	raw.RebuildIndexes()
	info, ok := raw.GetFileMatchInfo("a.mp4")
	assert.True(t, ok && info.MovieID == "MID-1" && len(raw.FindFilePathsForMovieID("MID-1")) == 1)
	raw.LoadResultsRaw(nil, nil)
	raw.ReplaceResultRaw("a.mp4", &MovieResult{ResultID: "test-id", Status: models.JobStatusCompleted})
	r, err := raw.GetMovieResult("a.mp4")
	require.NoError(t, err)
	assert.Equal(t, "test-id", r.ResultID)

	fromSnap := NewFromSnapshot(3, []string{"a.mp4", "b.mp4", "c.mp4"}, nil, nil, nil, nil, 1, 0, 33.3)
	fsSnap, fsProg := fromSnap.SnapshotForStatus()
	assert.True(t, fsProg == ProgressSnapshot{TotalFiles: 3, Completed: 1, Progress: 33.3} && fsSnap.Results != nil && fsSnap.Provenance != nil && fsSnap.FileMatchInfo != nil && fsSnap.Excluded != nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 500 {
			fromSnap.SetGoneChecker(func() bool { return i%2 == 0 })
		}
	}()
	for range 500 {
		_ = fromSnap.IsGone()
	}
	<-done

	require.NotNil(t, ScrapeReplacementProvenance(nil, &ProvenanceData{OfflineEvidence: &scrapeevidence.Report{Outcome: "admitted"}}).OfflineEvidence)
	rt2 := newPopulatedTracker(&ResultTracker{Results: map[string]*MovieResult{"/a.mp4": {FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-001"}, Revision: 2}, "/nil.mp4": nil}})
	rt2.rebuildIndexesLocked()
	lk, err := rt2.FindFileForMovieID("IPX-001")
	require.NoError(t, err)
	assert.True(t, lk.FilePath == "/a.mp4" && lk.OldMovieID == "IPX-001")
	assert.Error(t, rt2.AtomicUpdateFileResult("/missing.mp4", func(r *MovieResult) (*MovieResult, error) { return r, nil }))
	assert.Error(t, rt2.AtomicUpdateFileResult("/a.mp4", func(*MovieResult) (*MovieResult, error) { return nil, errors.New("boom") }))
	require.NoError(t, rt2.UpdateMovie("/a.mp4", &models.Movie{ID: "IPX-002", ContentID: "ipx00002"}))
	assert.Equal(t, "IPX-002", rt2.Results["/a.mp4"].Movie.ID)
	assert.Error(t, rt2.SetFileResultRevision("/missing.mp4", 5))
}

func TestStagedUpdatePublishesOnlyAfterTransactionSuccess(t *testing.T) {
	for _, mode := range []string{"success", "skipped", "transaction-error-before", "transaction-error-after", "update-error", "double-prepare", "panic-update", "panic-after"} {
		store := New(1, []string{"file"})
		store.UpdateFileResult("file", &MovieResult{ResultID: "id", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MOVIE-1"}})
		store.SetProvenance("file", &ProvenanceData{FieldSources: map[string]string{"title": "before"}})
		before, beforeCounts := store.SnapshotForStatus()
		failure := errors.New("tx failed")
		run := func() error {
			return store.AtomicUpdateFileResultWithProvenanceAfter("file", func(prepare func() error) error {
				_, err := store.GetMovieResult("file")
				require.NoError(t, err)
				if mode == "skipped" {
					return nil
				}
				if mode == "transaction-error-before" {
					return failure
				}
				if err := prepare(); err != nil {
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
			}, func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
				cur.Movie.Title, cur.Status, prov.FieldSources["title"] = "After", models.JobStatusFailed, "after"
				if mode == "update-error" {
					return cur, prov, failure
				}
				if mode == "panic-update" {
					panic("update panic")
				}
				return cur, prov, nil
			})
		}
		switch mode {
		case "panic-update", "panic-after":
			assert.Panics(t, func() { _ = run() })
		case "success", "skipped":
			assert.NoError(t, run())
		default:
			assert.Error(t, run())
		}
		after, afterCounts := store.SnapshotForStatus()
		if mode == "success" {
			assert.True(t, after.Results["file"].Revision == 2 && after.Results["file"].Movie.Title == "After" && after.Provenance["file"].FieldSources["title"] == "after" && afterCounts.Failed == 1)
		} else {
			assert.Equal(t, before, after)
			assert.Equal(t, beforeCounts, afterCounts)
		}
	}
}

func TestStagedUpdateMissingRowCannotPublish(t *testing.T) {
	store := New(0, nil)
	err := store.AtomicUpdateFileResultWithProvenanceAfter("missing", func(prepare func() error) error { _ = prepare(); return nil },
		func(c *MovieResult, p *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
			t.Fatal("unexpected")
			return c, p, nil
		})
	require.ErrorContains(t, err, "not found")
	assert.Empty(t, store.GetResults())
}

func TestStagedUpdateReadVisibilityFollowsTransactionOutcome(t *testing.T) {
	for _, commit := range []bool{false, true} {
		store := New(1, []string{"file"})
		store.UpdateFileResult("file", &MovieResult{ResultID: "stable-id", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "OLD"}, FileMatchInfo: models.FileMatchInfo{MovieID: "OLD"}})
		store.SetProvenance("file", &ProvenanceData{FieldSources: map[string]string{"title": "before"}})
		before, counts := store.SnapshotForStatus()
		prepared, finish, done, injected := make(chan struct{}), make(chan struct{}), make(chan error, 1), errors.New("rollback")
		var once sync.Once
		unblock := func() { once.Do(func() { close(finish) }) }
		defer unblock()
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
				r.Movie.ID, r.FileMatchInfo.MovieID, r.Status, p.FieldSources["title"] = "NEW", "NEW", models.JobStatusFailed, "after"
				return r, p, nil
			})
		}()
		<-prepared
		tr := store.(*ResultTracker)
		if tr.mu.TryRLock() {
			tr.mu.RUnlock()
			t.Fatal("released store lock early")
		}
		readDone := make(chan struct{})
		var res *MovieResult
		var prov *ProvenanceData
		go func() { res, _ = store.GetMovieResult("file"); prov = store.GetProvenance("file"); close(readDone) }()
		select {
		case <-readDone:
			t.Fatal("provisional state observable early")
		case <-time.After(20 * time.Millisecond):
		}
		unblock()
		err := <-done
		<-readDone
		after, afterCounts := store.SnapshotForStatus()
		if !commit {
			require.True(t, errors.Is(err, injected) && res.Movie.ID == "OLD" && prov.FieldSources["title"] == "before" && afterCounts == counts)
			require.Equal(t, before, after)
		} else {
			require.True(t, err == nil && res.Movie.ID == "NEW" && res.ResultID == "stable-id" && res.Revision == before.Results["file"].Revision+1 && prov.FieldSources["title"] == "after" && afterCounts.Failed == 1 && len(store.FindFilePathsForMovieID("OLD")) == 0)
			require.Equal(t, []string{"file"}, store.FindFilePathsForMovieID("NEW"))
		}
	}
}

func TestReadStoreRejectsDanglingIndexEntries(t *testing.T) {
	for _, missing := range []bool{false, true} {
		const path = "ABC-001.mp4"
		rt := New(1, []string{path}).(*ResultTracker)
		rt.UpdateFileResult(path, &MovieResult{ResultID: "stable-id", Movie: &models.Movie{ID: "ABC-001"}})
		rt.mu.Lock()
		if missing {
			delete(rt.Results, path)
		} else {
			rt.Results[path] = nil
		}
		rt.mu.Unlock()
		l, err := rt.FindFileForMovieID("abc-001")
		require.Nil(t, l)
		require.EqualError(t, err, `result not found for movie ID "abc-001" at path "ABC-001.mp4"`)
		m, err := rt.FindMovieResultForMovieID("abc-001")
		require.Nil(t, m)
		require.EqualError(t, err, `no result for movie ID "abc-001" at path "ABC-001.mp4"`)
		r, fp, ok := rt.GetFileResultByResultID("stable-id")
		require.True(t, r == nil && fp == "" && !ok)
	}
}
