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
	ctx := context.TODO()
	db := openTestDB(t)
	repo := NewHistoryRepository(db)
	h := &models.History{MovieID: "IPX-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess, OriginalPath: "/a.mp4", NewPath: "/b.mp4", ErrorMessage: "msg", Metadata: `{"k":"v"}`}
	require.NoError(t, repo.Create(ctx, h))
	assert.NotZero(t, h.ID)
	found, err := repo.FindByID(ctx, h.ID)
	require.NoError(t, err)
	assert.Equal(t, "IPX-001", found.MovieID)
	_, err = repo.FindByID(ctx, 99999)
	assert.Error(t, err)
	for _, op := range []models.HistoryOperation{models.HistoryOpScrape, models.HistoryOpDownload, models.HistoryOpOrganize} {
		require.NoError(t, repo.Create(ctx, &models.History{MovieID: "IPX-100", Operation: op, Status: models.HistoryStatusSuccess}))
	}
	filtered, err := repo.ListFiltered(ctx, HistoryFilter{MovieID: "IPX-100"}, 0, 0)
	require.NoError(t, err)
	assert.Len(t, filtered, 3)
	cnt, err := repo.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(4), cnt)
	require.NoError(t, repo.Delete(ctx, h.ID))
	_, err = repo.FindByID(ctx, h.ID)
	assert.Error(t, err)
	require.NoError(t, repo.DeleteByMovieID(ctx, "IPX-100"))
	require.NoError(t, repo.DeleteByMovieID(ctx, "NONEXISTENT-999"))
	filtered, err = repo.ListFiltered(ctx, HistoryFilter{MovieID: "IPX-100"}, 0, 0)
	require.NoError(t, err)
	assert.Empty(t, filtered)
	old := &models.History{MovieID: "IPX-1200", Operation: "old_record", Status: models.HistoryStatusSuccess}
	require.NoError(t, repo.Create(ctx, old))
	require.NoError(t, repo.DeleteOlderThan(ctx, time.Now().Add(time.Hour)))
	_, err = repo.FindByID(ctx, old.ID)
	assert.Error(t, err)
	for i := 0; i < 6; i++ {
		require.NoError(t, repo.Create(ctx, &models.History{MovieID: "IPX-1300", Operation: "list_test", Status: models.HistoryStatusSuccess}))
	}
	p1, err := repo.List(ctx, 2, 0)
	require.NoError(t, err)
	p2, err := repo.List(ctx, 2, 2)
	require.NoError(t, err)
	assert.NotEqual(t, p1[0].ID, p2[0].ID)
	all, err := repo.List(ctx, 0, 0)
	require.NoError(t, err)
	assert.Len(t, all, 6)
	neg, err := repo.List(ctx, 10, -5)
	require.NoError(t, err)
	assert.NotEmpty(t, neg)
}

func TestHistoryRepository_GetStats(t *testing.T) {
	db := openTestDB(t)
	repo := NewHistoryRepository(db)
	empty, err := repo.GetStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &HistoryStats{}, empty)
	for _, h := range []models.History{
		{MovieID: "S-1", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess},
		{MovieID: "S-2", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed},
		{MovieID: "S-3", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess},
		{MovieID: "S-4", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusReverted},
		{MovieID: "S-5", Operation: models.HistoryOpDownload, Status: models.HistoryStatusSuccess},
		{MovieID: "S-6", Operation: models.HistoryOpNFO, Status: models.HistoryStatusFailed},
		{MovieID: "S-7", Operation: "custom", Status: "other"},
	} {
		require.NoError(t, repo.Create(t.Context(), &h))
	}
	stats, err := repo.GetStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &HistoryStats{Total: 7, Success: 3, Failed: 2, Reverted: 1, Scrape: 2, Organize: 2, Download: 1, NFO: 1}, stats)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = repo.GetStats(canceled)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, db.Close())
	_, err = repo.GetStats(t.Context())
	require.Error(t, err)
}

func TestHistoryFilteredRepository(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.AutoMigrate(&models.History{}))
	repo := NewHistoryRepository(db)
	ctx := context.Background()
	filter := HistoryFilter{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed}
	for i := 0; i < 3; i++ {
		require.NoError(t, repo.Create(ctx, &models.History{MovieID: "A", Operation: filter.Operation, Status: filter.Status, CreatedAt: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)}))
	}
	require.NoError(t, repo.Create(ctx, &models.History{MovieID: "B", Operation: filter.Operation, Status: filter.Status}))
	for _, limit := range []int{0, -1, 2} {
		rows, err := repo.ListFiltered(ctx, filter, limit, 1)
		require.NoError(t, err)
		want := 3
		if limit > 0 {
			want = 2
		}
		require.Len(t, rows, want)
		for i := 1; i < len(rows); i++ {
			assert.True(t, rows[i-1].CreatedAt.After(rows[i].CreatedAt))
		}
	}
	count, err := repo.CountFiltered(ctx, filter)
	require.NoError(t, err)
	assert.Equal(t, int64(3), count)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	count, err = repo.CountFiltered(canceled, filter)
	assert.Zero(t, count)
	assert.ErrorIs(t, err, context.Canceled)
	rows, err := repo.ListFiltered(canceled, filter, 2, 0)
	assert.Nil(t, rows)
	assert.ErrorIs(t, err, context.Canceled)
	require.NoError(t, db.Close())
	_, err = repo.CountFiltered(ctx, filter)
	require.Error(t, err)
	_, err = repo.ListFiltered(ctx, filter, 2, 0)
	require.Error(t, err)
}
