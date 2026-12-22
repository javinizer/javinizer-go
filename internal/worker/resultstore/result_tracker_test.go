package resultstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func newPopulatedTracker(rt *ResultTracker) *ResultTracker {
	if rt.Results == nil {
		rt.Results = map[string]*MovieResult{}
	}
	if rt.FileMatchInfo == nil {
		rt.FileMatchInfo = map[string]models.FileMatchInfo{}
	}
	if rt.Excluded == nil {
		rt.Excluded = map[string]bool{}
	}
	if rt.movieIDIndex == nil {
		rt.movieIDIndex = map[string][]string{}
	}
	return rt
}

func TestResultTrackerUtilities(t *testing.T) {
	rt := newPopulatedTracker(&ResultTracker{
		Results:       map[string]*MovieResult{"f1": {Status: models.JobStatusCompleted}, "f2": nil},
		FileMatchInfo: map[string]models.FileMatchInfo{"f1": {MovieID: "ABC-001"}},
	})
	assert.True(t, len(rt.GetResults()) == 1 && len(rt.CloneResults()) == 1 && rt.CloneFileMatchInfo()["f1"].MovieID == "ABC-001")

	rtP := newPopulatedTracker(&ResultTracker{
		TotalFiles: 5, Excluded: map[string]bool{"f2": true, "f5": true},
		Results: map[string]*MovieResult{"f1": {Status: models.JobStatusCompleted}, "f2": {Status: models.JobStatusCompleted}, "f3": {Status: models.JobStatusFailed}, "f4": {Status: models.JobStatusCompleted}, "f5": {Status: models.JobStatusFailed}},
	})
	rtP.RecalculateProgress()
	assert.True(t, rtP.Completed == 2 && rtP.Failed == 1 && rtP.Progress == 100)

	s := New(2, []string{"/a.mp4", "/b.mp4"})
	s.MarkExcluded("/a.mp4")
	s.UpdateFileResult("/b.mp4", &MovieResult{Status: models.JobStatusCompleted})
	assert.Equal(t, ProgressSnapshot{TotalFiles: 2, Completed: 1, Progress: 100}, s.ProgressSnapshot())
	s.UpdateFileResult("/b.mp4", &MovieResult{Status: models.JobStatusFailed})
	assert.Equal(t, ProgressSnapshot{TotalFiles: 2, Failed: 1, Progress: 100}, s.ProgressSnapshot())

	rtG := New(1, []string{"f1.mp4"}).(*ResultTracker)
	assert.False(t, rtG.IsGone())
	rtG.goneChecker = func() bool { return true }
	assert.True(t, rtG.IsGone())
	_, _, ok := rtG.GetFileResultByResultID("missing")
	assert.False(t, ok)
	rtG.UpdateFileResult("f1.mp4", &MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: "f1.mp4", MovieID: "GFR-001"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "GFR-001"}})
	mr, fp, ok := rtG.GetFileResultByResultID("r1")
	require.True(t, ok && fp == "f1.mp4" && mr.FileMatchInfo.Path == "f1.mp4")

	for _, tc := range []struct {
		in   *MovieResult
		want []string
	}{
		{nil, nil},
		{&MovieResult{Movie: &models.Movie{ID: "ABC-001"}, FileMatchInfo: models.FileMatchInfo{MovieID: "abc-001"}}, []string{"ABC-001"}},
		{&MovieResult{Movie: &models.Movie{ID: "ABC-001"}, FileMatchInfo: models.FileMatchInfo{MovieID: "DEF-002"}}, []string{"ABC-001", "DEF-002"}},
		{&MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-001"}}, []string{"ABC-001"}},
	} {
		assert.Equal(t, tc.want, movieIDsForResult(tc.in))
	}
}
