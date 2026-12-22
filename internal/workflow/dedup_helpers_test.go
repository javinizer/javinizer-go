package workflow

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/translation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDedupHelpers_Coverage(t *testing.T) {
	ctx := context.Background()

	t.Run("diff specs director and runtime", func(t *testing.T) {
		nfoMovie := &models.Movie{Director: "Dir A", Runtime: 90}
		scrapedMovie := &models.Movie{Director: "Dir B", Runtime: 120}
		mergedMovie := &models.Movie{Director: "Dir B", Runtime: 120}
		diffs := identifyDifferences(nfoMovie, scrapedMovie, mergedMovie)
		require.Len(t, diffs, 2)
		assert.Equal(t, "director", diffs[0].Field)
		assert.Equal(t, "runtime", diffs[1].Field)
	})

	t.Run("factory MaxFilesPerScan", func(t *testing.T) {
		f := &WorkflowFactory{fc: workflowFactoryConfig{MaxFilesPerScan: 42}}
		assert.Equal(t, 42, f.MaxFilesPerScan())
	})

	t.Run("revert log invalid opID edge branches", func(t *testing.T) {
		rl := &dbRevertLog{repo: &dedupMockBatchOpRepo{}}
		err := rl.FinalizeDeleteIntentCopyDigest(ctx, "not-a-num", "", "")
		require.Error(t, err)
		err = rl.RecordMoveIntent(ctx, "not-a-num", "", "")
		require.Error(t, err)
		require.NoError(t, rl.RecordDeleteIntent(ctx, "1", nil))
		rl.CaptureSnapshot(ctx, "", ApplyCmd{})
		rl.CaptureSnapshot(ctx, "", ApplyCmd{Movie: &models.Movie{ID: "ABC-1"}})
		rl.CaptureSnapshot(ctx, "not-a-num", ApplyCmd{Movie: &models.Movie{ID: "ABC-1"}})
		_, err = rl.mergeJournalInTx(ctx, 1, "1", "test", "", "")
		require.Error(t, err)
	})

	t.Run("scrape orchestrator persists translation output", func(t *testing.T) {
		movie := &models.Movie{ID: "TR-001", ContentID: "tr001", Title: "Title"}
		sc := &mockScraperInterface{result: &scrape.ScrapeResult{
			Movie: movie,
			TranslationOutput: &translation.TranslationOutput{
				GenreTranslations:   []models.GenreTranslationData{{}},
				ActressTranslations: []models.ActressTranslationData{{}},
			},
		}}
		repo := &dedupMockMovieRepo{}
		orch := newScrapeOrchestrator(sc, repo, "", nil, nfo.NFONameConfig{}, nil)
		res, meta, err := orch.Execute(ctx, scrape.ScrapeCmd{MovieID: "TR-001"})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.True(t, meta.Persisted)
	})
}

type dedupMockMovieRepo struct {
	database.MovieRepositoryInterface
	upserted *models.Movie
}

func (m *dedupMockMovieRepo) UpsertWithTranslations(_ context.Context, movie *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	m.upserted = movie
	return movie, nil
}

type dedupMockBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
}

func (*dedupMockBatchOpRepo) UpdateJournalInTx(context.Context, uint, database.JournalUpdateFn) error {
	return database.ErrNotFound
}
