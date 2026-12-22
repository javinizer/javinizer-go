package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventRepository_FindByID_NotFound(t *testing.T) {
	t.Parallel()
	db := newDatabaseTestDB(t)
	repo := NewEventRepository(db)
	_, err := repo.FindByID(context.TODO(), 99999)
	assert.Error(t, err)
}

func TestEventRepository_DeleteOlderThan(t *testing.T) {
	t.Parallel()
	db := newDatabaseTestDB(t)
	repo := NewEventRepository(db)
	now := time.Now().UTC()
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "old event 1", Source: "test", CreatedAt: now.Add(-72 * time.Hour),
	}))
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "old event 2", Source: "test", CreatedAt: now.Add(-48 * time.Hour),
	}))
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "recent event", Source: "test", CreatedAt: now.Add(-1 * time.Hour),
	}))
	cutoff := now.Add(-24 * time.Hour)
	deleted, err := repo.DeleteOlderThan(context.TODO(), cutoff)
	require.NoError(t, err)
	require.Positive(t, deleted, "should have deleted old events")
	count, err := repo.Count(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
	remaining, err := repo.FindFiltered(context.TODO(), EventFilter{Severity: models.SeverityInfo}, 10, 0)
	require.NoError(t, err)
	assert.Len(t, remaining, 1)
	assert.Equal(t, "recent event", remaining[0].Message)
}

func TestEventRepository_CountGroupBySource(t *testing.T) {
	t.Parallel()
	db := newDatabaseTestDB(t)
	repo := NewEventRepository(db)
	for i := 0; i < 3; i++ {
		require.NoError(t, repo.Create(context.TODO(), &models.Event{
			EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "r18dev", Source: "r18dev", CreatedAt: time.Now().UTC(),
		}))
	}
	for i := 0; i < 2; i++ {
		require.NoError(t, repo.Create(context.TODO(), &models.Event{
			EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "dmm", Source: "dmm", CreatedAt: time.Now().UTC(),
		}))
	}
	bySource, err := repo.CountGroupBySource(context.TODO())
	require.NoError(t, err)
	assert.Equal(t, int64(3), bySource["r18dev"])
	assert.Equal(t, int64(2), bySource["dmm"])
	assert.Len(t, bySource, 2)
}

func TestEventRepository_OrderByCreatedAtDesc(t *testing.T) {
	t.Parallel()
	db := newDatabaseTestDB(t)
	repo := NewEventRepository(db)
	now := time.Now().UTC()
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "first", Source: "test", CreatedAt: now.Add(-2 * time.Hour),
	}))
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "second", Source: "test", CreatedAt: now.Add(-1 * time.Hour),
	}))
	require.NoError(t, repo.Create(context.TODO(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "third", Source: "test", CreatedAt: now,
	}))
	events, err := repo.FindFiltered(context.TODO(), EventFilter{EventType: models.EventCategorySystem}, 10, 0)
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, "third", events[0].Message)
	assert.Equal(t, "second", events[1].Message)
	assert.Equal(t, "first", events[2].Message)
}

func newEventFilterTestRepository(t *testing.T) (*DB, *EventRepository) {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.AutoMigrate(&models.Event{}))
	return db, NewEventRepository(db)
}

func TestEventFilteredRepository_TimeZonesAndPrecision(t *testing.T) {
	t.Parallel()
	_, repo := newEventFilterTestRepository(t)
	ctx := context.Background()
	startUTC := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for i, delta := range []time.Duration{-time.Second, 0, 500 * time.Millisecond, time.Second} {
		require.NoError(t, repo.Create(ctx, &models.Event{Message: fmt.Sprint(i), CreatedAt: startUTC.Add(delta)}))
	}
	for _, offset := range []int{-7 * 3600, 0, 5*3600 + 30*60} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			zone := time.FixedZone("filter", offset)
			start := startUTC.Add(250 * time.Millisecond).In(zone)
			end := startUTC.Add(time.Second + 750*time.Millisecond).In(zone)
			filter := EventFilter{Start: &start, End: &end}
			rows, err := repo.FindFiltered(ctx, filter, -1, 0)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			assert.Equal(t, "2", rows[0].Message)
			assert.Equal(t, "1", rows[1].Message)
			count, err := repo.CountFiltered(ctx, filter)
			require.NoError(t, err)
			assert.Equal(t, int64(2), count)
		})
	}
}

func TestEventFilteredRepository_Errors(t *testing.T) {
	t.Parallel()
	db, repo := newEventFilterTestRepository(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rows, err := repo.FindFiltered(ctx, EventFilter{}, 2, 0)
	assert.Nil(t, rows)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "find filtered events: context canceled", err.Error())
	count, err := repo.CountFiltered(ctx, EventFilter{})
	assert.Zero(t, count)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "count filtered events: context canceled", err.Error())
	require.NoError(t, db.Close())
	rows, err = repo.FindFiltered(context.Background(), EventFilter{}, 2, 0)
	assert.Nil(t, rows)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "find filtered events:")
	count, err = repo.CountFiltered(context.Background(), EventFilter{})
	assert.Zero(t, count)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "count filtered events:")
}
