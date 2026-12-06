package database

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistoryRepository(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}

	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewHistoryRepository(db)

	t.Run("Create history record", func(t *testing.T) {
		history := &models.History{
			MovieID:      "IPX-001",
			Operation:    models.HistoryOpScrape,
			Status:       models.HistoryStatusSuccess,
			OriginalPath: "/path/to/original.mp4",
			NewPath:      "/path/to/new.mp4",
		}

		err := repo.Create(context.TODO(), history)
		require.NoError(t, err)
		assert.NotZero(t, history.ID)
	})

	t.Run("FindByID", func(t *testing.T) {
		history := &models.History{
			MovieID:   "IPX-002",
			Operation: models.HistoryOpOrganize,
			Status:    models.HistoryStatusSuccess,
		}

		err := repo.Create(context.TODO(), history)
		require.NoError(t, err)

		found, err := repo.FindByID(context.TODO(), history.ID)
		require.NoError(t, err)
		assert.Equal(t, "IPX-002", found.MovieID)
		assert.Equal(t, models.HistoryOpOrganize, found.Operation)
	})

	t.Run("FindByID not found", func(t *testing.T) {
		_, err := repo.FindByID(context.TODO(), 99999)
		assert.Error(t, err)
	})

	t.Run("ListFiltered by movie ID", func(t *testing.T) {
		histories := []*models.History{
			{MovieID: "IPX-100", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess},
			{MovieID: "IPX-100", Operation: models.HistoryOpDownload, Status: models.HistoryStatusSuccess},
			{MovieID: "IPX-100", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess},
		}

		for _, h := range histories {
			require.NoError(t, repo.Create(context.TODO(), h))
		}

		results, err := repo.ListFiltered(context.TODO(), HistoryFilter{MovieID: "IPX-100"}, 0, 0)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 3)

		operations := make(map[string]bool)
		for _, r := range results {
			if r.MovieID == "IPX-100" {
				operations[string(r.Operation)] = true
			}
		}
		assert.True(t, operations[string(models.HistoryOpScrape)])
		assert.True(t, operations[string(models.HistoryOpDownload)])
		assert.True(t, operations[string(models.HistoryOpOrganize)])
	})

	t.Run("Count", func(t *testing.T) {
		initialCount, err := repo.Count(context.TODO())
		require.NoError(t, err)

		for i := 0; i < 3; i++ {
			require.NoError(t, repo.Create(context.TODO(), &models.History{
				MovieID:   "IPX-700",
				Operation: models.HistoryOperation("count_test"),
				Status:    models.HistoryStatusSuccess,
			}))
		}

		newCount, err := repo.Count(context.TODO())
		require.NoError(t, err)
		assert.Equal(t, initialCount+3, newCount)
	})

	t.Run("Delete", func(t *testing.T) {
		history := &models.History{
			MovieID:   "IPX-1000",
			Operation: models.HistoryOperation("delete_test"),
			Status:    models.HistoryStatusSuccess,
		}
		require.NoError(t, repo.Create(context.TODO(), history))
		require.NoError(t, repo.Delete(context.TODO(), history.ID))

		_, err = repo.FindByID(context.TODO(), history.ID)
		assert.Error(t, err)
	})

	t.Run("DeleteByMovieID", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			require.NoError(t, repo.Create(context.TODO(), &models.History{
				MovieID:   "IPX-1100",
				Operation: models.HistoryOperation("bulk_delete_test"),
				Status:    models.HistoryStatusSuccess,
			}))
		}

		require.NoError(t, repo.DeleteByMovieID(context.TODO(), "IPX-1100"))

		results, err := repo.ListFiltered(context.TODO(), HistoryFilter{MovieID: "IPX-1100"}, 0, 0)
		require.NoError(t, err)
		assert.Empty(t, results)
	})

	t.Run("DeleteOlderThan", func(t *testing.T) {
		oldHistory := &models.History{
			MovieID:   "IPX-1200",
			Operation: models.HistoryOperation("old_record"),
			Status:    models.HistoryStatusSuccess,
		}
		require.NoError(t, repo.Create(context.TODO(), oldHistory))

		futureTime := time.Now().Add(1 * time.Hour)
		require.NoError(t, repo.DeleteOlderThan(context.TODO(), futureTime))

		_, err = repo.FindByID(context.TODO(), oldHistory.ID)
		assert.Error(t, err)
	})

	t.Run("List with pagination", func(t *testing.T) {
		for i := 0; i < 15; i++ {
			require.NoError(t, repo.Create(context.TODO(), &models.History{
				MovieID:   "IPX-1300",
				Operation: models.HistoryOperation("list_test"),
				Status:    models.HistoryStatusSuccess,
			}))
		}

		page1, err := repo.List(context.TODO(), 5, 0)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(page1), 5)

		page2, err := repo.List(context.TODO(), 5, 5)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(page2), 5)

		if len(page1) > 0 && len(page2) > 0 {
			assert.NotEqual(t, page1[0].ID, page2[0].ID)
		}
	})

	t.Run("Create with all fields populated", func(t *testing.T) {
		history := &models.History{
			MovieID:      "IPX-HIST-001",
			Operation:    models.HistoryOperation("complete_test"),
			Status:       models.HistoryStatusSuccess,
			OriginalPath: "/original/path/file.mp4",
			NewPath:      "/new/path/file.mp4",
			ErrorMessage: "Test error message",
			Metadata:     `{"key":"value"}`,
			DryRun:       false,
		}

		require.NoError(t, repo.Create(context.TODO(), history))
		assert.NotZero(t, history.ID)

		found, err := repo.FindByID(context.TODO(), history.ID)
		require.NoError(t, err)
		assert.Equal(t, "/original/path/file.mp4", found.OriginalPath)
		assert.Equal(t, "/new/path/file.mp4", found.NewPath)
		assert.Equal(t, "Test error message", found.ErrorMessage)
		assert.Equal(t, `{"key":"value"}`, found.Metadata)
		assert.False(t, found.DryRun)
	})

	t.Run("DeleteAll non-existent movie", func(t *testing.T) {
		err := repo.DeleteByMovieID(context.TODO(), "NONEXISTENT-MOVIE-999")
		assert.NoError(t, err)
	})

	t.Run("List with zero limit and negative offset", func(t *testing.T) {
		results, err := repo.List(context.TODO(), 0, 0)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 1)

		results, err = repo.List(context.TODO(), 10, -5)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(results), 0)
	})
}

func TestHistoryRepository_GetStats(t *testing.T) {
	cfg := &Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewHistoryRepository(db)

	empty, err := repo.GetStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &HistoryStats{}, empty)

	seed := []models.History{
		{MovieID: "S-1", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess},
		{MovieID: "S-2", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed},
		{MovieID: "S-3", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess},
		{MovieID: "S-4", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusReverted},
		{MovieID: "S-5", Operation: models.HistoryOpDownload, Status: models.HistoryStatusSuccess},
		{MovieID: "S-6", Operation: models.HistoryOpNFO, Status: models.HistoryStatusFailed},
		{MovieID: "S-7", Operation: models.HistoryOperation("custom"), Status: models.HistoryStatus("other")},
	}
	for i := range seed {
		require.NoError(t, repo.Create(t.Context(), &seed[i]))
	}

	stats, err := repo.GetStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &HistoryStats{
		Total:    7,
		Success:  3,
		Failed:   2,
		Reverted: 1,
		Scrape:   2,
		Organize: 2,
		Download: 1,
		NFO:      1,
	}, stats)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = repo.GetStats(canceled)
	require.ErrorIs(t, err, context.Canceled)

	require.NoError(t, db.Close())
	_, err = repo.GetStats(t.Context())
	require.Error(t, err)
}
