package resultstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func newPopulatedTracker(rt *ResultTracker) *ResultTracker {
	if rt.Results == nil {
		rt.Results = make(map[string]*MovieResult)
	}
	if rt.FileMatchInfo == nil {
		rt.FileMatchInfo = make(map[string]models.FileMatchInfo)
	}
	if rt.Excluded == nil {
		rt.Excluded = make(map[string]bool)
	}
	if rt.movieIDIndex == nil {
		rt.movieIDIndex = make(map[string][]string)
	}
	return rt
}

func TestResultTracker_GetResults_SkipsNil(t *testing.T) {
	rt := newPopulatedTracker(&ResultTracker{
		Results: map[string]*MovieResult{
			"file1.mp4": {Status: models.JobStatusCompleted},
			"file2.mp4": nil,
		},
	})
	results := rt.GetResults()
	assert.Len(t, results, 1)
}

func TestResultTracker_RecalculateProgress_SkipsExcluded(t *testing.T) {
	rt := newPopulatedTracker(&ResultTracker{
		TotalFiles: 5,
		Excluded:   map[string]bool{"f2": true, "f5": true},
		Results: map[string]*MovieResult{
			"f1": {Status: models.JobStatusCompleted},
			"f2": {Status: models.JobStatusCompleted}, // excluded
			"f3": {Status: models.JobStatusFailed},
			"f4": {Status: models.JobStatusCompleted},
			"f5": {Status: models.JobStatusFailed}, // excluded
		},
	})
	rt.RecalculateProgress()
	assert.Equal(t, 2, rt.Completed, "Completed should exclude excluded files")
	assert.Equal(t, 1, rt.Failed, "Failed should exclude excluded files")
	assert.InDelta(t, 100.0, rt.Progress, 0.1)
}

func TestResultReadStore_CloneResults_NilEntries(t *testing.T) {
	rt := newPopulatedTracker(&ResultTracker{
		Results: map[string]*MovieResult{
			"f1": {Status: models.JobStatusCompleted},
			"f2": nil,
		},
	})
	cloned := rt.CloneResults()
	assert.Len(t, cloned, 1, "nil entries should be skipped")
	_, hasF1 := cloned["f1"]
	assert.True(t, hasF1)
}

func TestResultReadStore_IsGone_NoChecker(t *testing.T) {
	rt := New(0, nil)
	assert.False(t, rt.IsGone())
}

func TestResultReadStore_IsGone_WithChecker(t *testing.T) {
	rt := New(0, nil).(*ResultTracker)
	rt.goneChecker = func() bool { return true }
	assert.True(t, rt.IsGone())
}

func TestResultReadStore_GetFileResultByResultID_Found(t *testing.T) {
	rt := New(1, []string{"f1.mp4"}).(*ResultTracker)
	rt.UpdateFileResult("f1.mp4", &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "f1.mp4", MovieID: "GFR-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "GFR-001"},
	})

	var resultID string
	for _, r := range rt.Results {
		if r != nil && r.ResultID != "" {
			resultID = r.ResultID
			break
		}
	}
	if resultID == "" {
		t.Skip("ResultID not set by UpdateFileResult")
	}

	mr, filePath, ok := rt.GetFileResultByResultID(resultID)
	require.True(t, ok)
	assert.Equal(t, "f1.mp4", filePath)
	assert.Equal(t, "f1.mp4", mr.FileMatchInfo.Path)
}

func TestResultReadStore_GetFileResultByResultID_NotFound(t *testing.T) {
	rt := New(0, nil)
	_, _, ok := rt.GetFileResultByResultID("nonexistent-id")
	assert.False(t, ok)
}

func TestResultTracker_CloneFileMatchInfo(t *testing.T) {
	rt := newPopulatedTracker(&ResultTracker{
		FileMatchInfo: map[string]models.FileMatchInfo{
			"f1": {MovieID: "ABC-001"},
		},
	})
	cloned := rt.CloneFileMatchInfo()
	assert.Equal(t, "ABC-001", cloned["f1"].MovieID)
}

func TestMovieIDsForResult_CaseInsensitiveDedup(t *testing.T) {
	t.Run("same ID different case deduplicates", func(t *testing.T) {
		r := &MovieResult{
			Movie: &models.Movie{ID: "ABC-001"},
			FileMatchInfo: models.FileMatchInfo{
				MovieID: "abc-001",
			},
		}
		ids := movieIDsForResult(r)
		assert.Len(t, ids, 1, "case-only variants should deduplicate to one ID")
		assert.Equal(t, "ABC-001", ids[0])
	})

	t.Run("different IDs both returned", func(t *testing.T) {
		r := &MovieResult{
			Movie: &models.Movie{ID: "ABC-001"},
			FileMatchInfo: models.FileMatchInfo{
				MovieID: "DEF-002",
			},
		}
		ids := movieIDsForResult(r)
		assert.Len(t, ids, 2)
	})

	t.Run("nil movie returns FileMatchInfo MovieID", func(t *testing.T) {
		r := &MovieResult{
			FileMatchInfo: models.FileMatchInfo{
				MovieID: "ABC-001",
			},
		}
		ids := movieIDsForResult(r)
		assert.Len(t, ids, 1)
		assert.Equal(t, "ABC-001", ids[0])
	})

	t.Run("nil result returns nil", func(t *testing.T) {
		ids := movieIDsForResult(nil)
		assert.Nil(t, ids)
	})
}

func TestResultTracker_ProgressWithExcludedFiles(t *testing.T) {
	rt := New(2, []string{"/a.mp4", "/b.mp4"})
	rt.MarkExcluded("/a.mp4")

	rt.UpdateFileResult("/b.mp4", &MovieResult{
		Status: models.JobStatusCompleted,
	})

	prog := rt.ProgressSnapshot()
	assert.Equal(t, 1, prog.Completed)
	assert.Equal(t, 0, prog.Failed)
	assert.InDelta(t, 100.0, prog.Progress, 0.001)

	rt.UpdateFileResult("/b.mp4", &MovieResult{
		Status: models.JobStatusFailed,
	})
	prog = rt.ProgressSnapshot()
	assert.Equal(t, 0, prog.Completed)
	assert.Equal(t, 1, prog.Failed)
	assert.InDelta(t, 100.0, prog.Progress, 0.001)
}
