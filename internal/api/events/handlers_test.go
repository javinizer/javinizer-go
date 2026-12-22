package events

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func setupEventsDB(t *testing.T) database.EventRepositoryInterface {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return database.NewEventRepository(db)
}

func doEventsReq(method, path string, h gin.HandlerFunc, target string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, path, h)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func seedEvents(t *testing.T, repo database.EventRepositoryInterface, evs ...models.Event) {
	t.Helper()
	for i := range evs {
		require.NoError(t, repo.Create(context.Background(), &evs[i]))
	}
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func TestEventStats(t *testing.T) {
	repo, now := setupEventsDB(t), time.Now()
	seedEvents(t, repo,
		models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "s1", Source: "r18dev", CreatedAt: now},
		models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "s2", Source: "dmm", CreatedAt: now},
		models.Event{EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Message: "o1", Source: "organizer", CreatedAt: now},
		models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Message: "y1", Source: "server", CreatedAt: now},
	)
	w := doEventsReq("GET", "/api/v1/events/stats", eventStats(repo), "/api/v1/events/stats")
	require.Equal(t, 200, w.Code)
	resp := decode[eventStatsResponse](t, w)
	assert.Equal(t, int64(4), resp.Total)
	assert.Equal(t, map[string]int64{string(models.EventCategoryScraper): 2, string(models.EventCategoryOrganize): 1, string(models.EventCategorySystem): 1}, resp.ByType)

	wErr := doEventsReq("GET", "/events/stats", eventStats(&failingEventRepository{countErr: errors.New("db unavailable")}), "/events/stats")
	assert.Equal(t, 500, wErr.Code)
	assert.Contains(t, wErr.Body.String(), "Failed to count events")
}

func TestListEvents_ValidationAndDateFilter(t *testing.T) {
	repo := setupEventsDB(t)
	ts := func(day, hour int) time.Time { return time.Date(2026, 4, day, hour, 0, 0, 0, time.UTC) }
	seedEvents(t, repo,
		models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "1", Source: "test", CreatedAt: ts(13, 10)},
		models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "2", Source: "test", CreatedAt: ts(13, 16)},
		models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "3", Source: "test", CreatedAt: ts(14, 3)},
		models.Event{EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Message: "4", Source: "test", CreatedAt: ts(14, 8)},
	)
	h := listEvents(repo)
	for _, tc := range []struct {
		query, errSub string
		wantCode      int
		wantTotal     int64
	}{
		{"?start=invalid-date", "", 400, 0},
		{"?end=not-a-date", "Invalid end date format", 400, 0},
		{"?severity=critical", "Invalid severity filter", 400, 0},
		{"?type=invalid_type", "Invalid type filter", 400, 0},
		{"?source=%20%20%20", "", 400, 0},
		{"", "", 200, 4},
		{"?start=2026-04-14T04:00:00Z", "", 200, 1},
		{"?start=2026-04-13T15:00:00Z", "", 200, 3},
		{"?start=2026-04-14T00:00:00Z", "", 200, 2},
		{"?end=2026-04-14T00:00:00Z", "", 200, 2},
		{"?start=2026-04-13T12:00:00Z&end=2026-04-14T06:00:00Z", "", 200, 2},
	} {
		t.Run(tc.query, func(t *testing.T) {
			w := doEventsReq("GET", "/api/v1/events", h, "/api/v1/events"+tc.query)
			require.Equal(t, tc.wantCode, w.Code)
			if tc.errSub != "" {
				assert.Contains(t, w.Body.String(), tc.errSub)
			}
			if tc.wantCode == 200 {
				assert.Equal(t, tc.wantTotal, decode[eventListResponse](t, w).Total)
			}
		})
	}
}

func TestDeleteEvents(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, query string
		age         time.Duration
		wantCode    int
		wantDeleted int64
	}{
		{"missing param", "", 0, 400, 0},
		{"zero", "?older_than_days=0", 0, 400, 0},
		{"negative", "?older_than_days=-5", 0, 400, 0},
		{"recent preserved", "?older_than_days=1", 30 * time.Minute, 200, 0},
		{"old deleted", "?older_than_days=1", 48 * time.Hour, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupEventsDB(t)
			if tc.age > 0 {
				seedEvents(t, repo, models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "e", Source: "server", CreatedAt: now.Add(-tc.age)})
			}
			w := doEventsReq("DELETE", "/api/v1/events", deleteEvents(repo), "/api/v1/events"+tc.query)
			require.Equal(t, tc.wantCode, w.Code)
			if tc.wantCode == 200 {
				resp := decode[deleteEventsResponse](t, w)
				assert.Equal(t, tc.wantDeleted, resp.Deleted)
				assert.Contains(t, resp.Message, "1 days")
			}
		})
	}
}

type failingEventRepository struct {
	database.EventRepositoryInterface
	fail       string
	countErr   error
	countCalls int
	cutoff     time.Time
}

func (r *failingEventRepository) Count(context.Context) (int64, error) { return 0, r.countErr }
func (r *failingEventRepository) FindFiltered(context.Context, database.EventFilter, int, int) ([]models.Event, error) {
	if r.fail == "find" {
		return nil, errors.New("private database failure")
	}
	return nil, nil
}
func (r *failingEventRepository) CountFiltered(context.Context, database.EventFilter) (int64, error) {
	r.countCalls++
	if r.fail == "count" {
		return 0, errors.New("private database failure")
	}
	return 0, nil
}
func (r *failingEventRepository) DeleteOlderThan(_ context.Context, cutoff time.Time) (int64, error) {
	r.cutoff = cutoff
	return 0, errors.New("private database failure")
}

func TestRepositoryFailuresAndEmptyResult(t *testing.T) {
	for _, tc := range []struct {
		fail, msg  string
		status     int
		countCalls int
	}{
		{"find", "Failed to retrieve events", 500, 0},
		{"count", "Failed to count events", 500, 1},
		{"", "", 200, 1},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			repo := &failingEventRepository{fail: tc.fail}
			rec := doEventsReq("GET", "/events", listEvents(repo), "/events")
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.countCalls, repo.countCalls)
			require.NotContains(t, rec.Body.String(), "private database failure")
			if tc.fail != "" {
				require.Contains(t, rec.Body.String(), tc.msg)
				return
			}
			body := decode[map[string]json.RawMessage](t, rec)
			require.JSONEq(t, `[]`, string(body["events"]))
			require.JSONEq(t, `0`, string(body["total"]))
		})
	}
	repo := &failingEventRepository{}
	before := time.Now().AddDate(0, 0, -7)
	rec := doEventsReq(http.MethodDelete, "/events", deleteEvents(repo), "/events?older_than_days=7")
	after := time.Now().AddDate(0, 0, -7)
	require.Equal(t, 500, rec.Code)
	require.Contains(t, rec.Body.String(), "Failed to delete events")
	require.NotContains(t, rec.Body.String(), "private database failure")
	require.False(t, repo.cutoff.Before(before) || repo.cutoff.After(after))
}

func TestRegisterRoutes(t *testing.T) {
	repo := setupEventsDB(t)
	assert.NotPanics(t, func() { RegisterRoutes(gin.New().Group("/api/v1"), repo) })
}
