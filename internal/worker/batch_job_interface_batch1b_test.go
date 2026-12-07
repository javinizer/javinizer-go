package worker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestBatchJobInterface_DirectReaderAndLifecycleMethods(t *testing.T) {
	tempDir := t.TempDir()
	store := NewJobStore(nil, nil, nil, tempDir, nil, nil)
	raw := store.CreateJobBatch([]string{"/tmp/TEST-001.mp4"})
	var job BatchJobInterface = raw

	assert.Equal(t, tempDir, job.GetTempDir())

	raw.Results().SetFileMatchInfo("/tmp/TEST-001.mp4", models.FileMatchInfo{Path: "/tmp/TEST-001.mp4", MovieID: "TEST-001"})
	raw.Results().UpdateFileResult("/tmp/TEST-001.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", ContentID: "test001", Title: "Sample"},
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/TEST-001.mp4", MovieID: "TEST-001"},
	})
	raw.Results().SetProvenance("/tmp/TEST-001.mp4", &resultstore.ProvenanceData{
		FieldSources: map[string]string{"title": "r18dev"},
	})

	found, err := job.FindMovieResultForMovieID("TEST-001")
	require.NoError(t, err)
	assert.Equal(t, "TEST-001", found.Movie.ID)
	assert.Len(t, job.GetMovieResultsForMovieID("TEST-001"), 1)
	assert.Len(t, job.GetFileMatchInfosForMovieID("TEST-001"), 1)
	prov := job.GetProvenance("/tmp/TEST-001.mp4")
	require.NotNil(t, prov)
	assert.Equal(t, "r18dev", prov.FieldSources["title"])

	assert.NotNil(t, job.Done())
	job.MarkReverted()
	assert.Equal(t, models.JobStatusReverted, job.GetJobStatus())
}

func TestPosterEditor_ExcludeFileWithoutLifecycleEnv(t *testing.T) {
	st := resultstore.New(1, []string{"/tmp/ONLY-001.mp4"})
	pe := NewPosterEditor(st, nil)
	pe.ExcludeFile("/tmp/ONLY-001.mp4")
	assert.True(t, st.IsAllExcluded())
}

func TestPosterEditor_PreserveCachedActressesFallsBackToStoredContentID(t *testing.T) {
	st := resultstore.New(1, []string{"/tmp/PCA-001.mp4"})
	st.UpdateFileResult("/tmp/PCA-001.mp4", &resultstore.MovieResult{
		ResultID:      "res-pca",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "PCA-001", ContentID: "pca001", Title: "Before"},
		FileMatchInfo: models.FileMatchInfo{Path: "/tmp/PCA-001.mp4", MovieID: "PCA-001"},
	})
	repo := mocks.NewMockMovieRepositoryInterface(t)
	cachedActresses := []models.Actress{{ID: 7, FirstName: "Cached", LastName: "Actor"}}
	repo.EXPECT().FindByContentID(context.Background(), "pca001").Return(&models.Movie{
		ID:        "PCA-001",
		ContentID: "pca001",
		Actresses: cachedActresses,
	}, nil)
	repo.EXPECT().Upsert(context.Background(), &models.Movie{
		ID:        "PCA-001",
		ContentID: "pca001",
		Title:     "After",
		Actresses: cachedActresses,
	}).Return(nil, nil)

	pe := NewPosterEditor(st, repo)
	err := pe.UpdateMovieFamily(context.Background(), "PCA-001", "res-pca", &models.Movie{
		ID:    "PCA-001",
		Title: "After",
	}, FamilySaveOptions{PreserveCachedActresses: true})
	require.NoError(t, err)

	got, err := st.GetMovieResult("/tmp/PCA-001.mp4")
	require.NoError(t, err)
	assert.Equal(t, cachedActresses, got.Movie.Actresses)
}
