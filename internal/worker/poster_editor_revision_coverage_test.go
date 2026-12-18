package worker

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/require"
)

func TestMovieFamilySnapshotMatchesAliasAndCanonical(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-a",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "CANON-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
	})
	store.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID:      "res-b",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ALIAS-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "OTHER-1"},
	})
	fam := newMovieFamily(store, nil, nil, "", "")
	got := fam.Snapshot("alias-1")
	require.Equal(t, map[string]uint64{"res-a": 1, "res-b": 1}, got)
	require.Empty(t, fam.Snapshot("NOPE-1"))
}
