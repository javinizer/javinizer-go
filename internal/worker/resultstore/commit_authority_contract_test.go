package resultstore_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestCommitAuthorityAndAliasIsolation(t *testing.T) {
	const path, sibling = "/owned/first.mp4", "/owned/second.mp4"
	store := resultstore.New(2, []string{path, sibling})
	auth := models.FileMatchInfo{Path: path, MovieID: "SCAN-1", IsMultiPart: true, PartNumber: 2, PartSuffix: "-part2", Name: "first", Extension: ".mp4", Size: 1234}
	store.SetFileMatchInfoMap(map[string]models.FileMatchInfo{path: auth})
	store.UpdateFileResult(path, &resultstore.MovieResult{ResultID: "stable-first", FileMatchInfo: auth, Status: models.JobStatusRunning, Movie: &models.Movie{ID: "OLD-1", Title: "Before"}})
	store.UpdateFileResult(sibling, &resultstore.MovieResult{ResultID: "stable-second", Status: models.JobStatusFailed, FileMatchInfo: models.FileMatchInfo{Path: sibling, MovieID: "SIBLING-1"}})
	store.SetProvenance(path, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "orig"}})
	before, progBefore := store.SnapshotForStatus()
	rev := store.GetRevision(path)
	require.True(t, rev == 1 && progBefore == resultstore.ProgressSnapshot{TotalFiles: 2, Failed: 1, Progress: 50})

	cand := &resultstore.MovieResult{ResultID: "rep", Revision: 99, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/w.mp4", MovieID: "WRONG-1"}, Movie: &models.Movie{ID: "NEW-1", Title: "After"}}
	callerBefore := cand.Clone()
	require.EqualError(t, store.CommitResult(path, cand, rev-1), "conflict: expected revision 0, got 1")
	require.Equal(t, callerBefore, cand)
	afterC, progC := store.SnapshotForStatus()
	require.True(t, progC == progBefore && len(store.FindFilePathsForMovieID("NEW-1")) == 0)
	require.Equal(t, before, afterC)

	require.NoError(t, store.CommitResult(path, cand, rev))
	want := callerBefore.Clone()
	want.FileMatchInfo, want.ResultID, want.Revision = auth, "stable-first", rev+1
	require.Equal(t, want, cand)
	expected := before
	expected.Results[path] = want
	after, progAfter := store.SnapshotForStatus()
	require.Equal(t, expected, after)
	require.Equal(t, resultstore.ProgressSnapshot{TotalFiles: 2, Completed: 1, Failed: 1, Progress: 100}, progAfter)
	require.True(t, len(store.FindFilePathsForMovieID("OLD-1")) == 0 && len(store.FindFilePathsForMovieID("WRONG-1")) == 0)
	require.Equal(t, []string{path}, store.FindFilePathsForMovieID("new-1"))
	found, fp, ok := store.GetFileResultByResultID("stable-first")
	require.True(t, ok && fp == path)
	require.Equal(t, want, found)
	_, _, ok = store.GetFileResultByResultID("rep")
	require.False(t, ok)

	s := resultstore.New(2, []string{"first.mp4", "sibling.mp4"})
	s.UpdateFileResult("first.mp4", &resultstore.MovieResult{ResultID: "first-id", FileMatchInfo: models.FileMatchInfo{MovieID: "OLD-001"}, Status: models.JobStatusFailed})
	s.UpdateFileResult("sibling.mp4", &resultstore.MovieResult{ResultID: "sibling-id", FileMatchInfo: models.FileMatchInfo{MovieID: "OTHER-002"}, Status: models.JobStatusRunning})
	s.SetProvenance("first.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "kept"}})
	s.MarkExcluded("first.mp4")
	sibBefore, _, _ := s.GetFileResultByResultID("sibling-id")
	s.UpdateFileResult("first.mp4", &resultstore.MovieResult{ResultID: "sibling-id", FileMatchInfo: models.FileMatchInfo{MovieID: "NEW-003"}, Status: models.JobStatusCompleted})
	cur, p, ok := s.GetFileResultByResultID("first-id")
	require.True(t, ok && p == "first.mp4" && cur.ResultID == "first-id" && cur.Revision == 2)
	sibAfter, sp, ok := s.GetFileResultByResultID("sibling-id")
	require.True(t, ok && sp == "sibling.mp4")
	require.Equal(t, sibBefore, sibAfter)
	state, prog := s.SnapshotForStatus()
	require.True(t, state.Excluded["first.mp4"] && prog.Completed == 0 && prog.Failed == 0 && s.GetProvenance("first.mp4").FieldSources["title"] == "kept")
}
