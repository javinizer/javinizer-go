package events

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func setupEventsTestDeps(t *testing.T) (*core.APIDeps, *database.DB) {
	t.Helper()

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	eventRepo := database.NewEventRepository(db)

	deps := &core.APIDeps{
		Repos: database.Repositories{
			EventRepo: eventRepo,
		},
	}

	return deps, db
}

func seedEventsData(t *testing.T, deps *core.APIDeps) {
	t.Helper()

	events := []*models.Event{
		{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "Scrape succeeded", Source: "r18dev", CreatedAt: time.Now().Add(-2 * time.Hour)},
		{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "Scrape failed", Source: "dmm", CreatedAt: time.Now().Add(-1 * time.Hour)},
		{EventType: models.EventCategoryOrganize, Severity: models.SeverityInfo, Message: "Organize completed", Source: "organizer", CreatedAt: time.Now().Add(-30 * time.Minute)},
		{EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Message: "File conflict", Source: "organizer", CreatedAt: time.Now().Add(-20 * time.Minute)},
		{EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Message: "Server started", Source: "server", CreatedAt: time.Now().Add(-10 * time.Minute)},
		{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "Config reloaded", Source: "server", CreatedAt: time.Now().Add(-5 * time.Minute)},
	}

	for _, e := range events {
		require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), e))
	}
}

func TestEventStats_ByType(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{
		EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "scrape 1", Source: "r18dev", CreatedAt: time.Now(),
	}))
	require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{
		EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "scrape 2", Source: "dmm", CreatedAt: time.Now(),
	}))
	require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{
		EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Message: "organize 1", Source: "organizer", CreatedAt: time.Now(),
	}))
	require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Message: "system 1", Source: "server", CreatedAt: time.Now(),
	}))

	router := newTestRouter(http.MethodGet, "/api/v1/events/stats", eventStats(deps.Repos.EventRepo))

	w := performRequest(router, http.MethodGet, "/api/v1/events/stats", nil)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp eventStatsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, int64(4), resp.Total)
	assert.Equal(t, int64(2), resp.ByType[string(models.EventCategoryScraper)])
	assert.Equal(t, int64(1), resp.ByType[string(models.EventCategoryOrganize)])
	assert.Equal(t, int64(1), resp.ByType[string(models.EventCategorySystem)])
}

func TestListEvents_InvalidDateFilter(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	w := performRequest(router, http.MethodGet, "/api/v1/events?start=invalid-date", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDeleteEvents(t *testing.T) {
	tests := []struct {
		name           string
		queryParams    string
		seedData       bool
		expectedStatus int
		validateFn     func(*testing.T, *deleteEventsResponse)
	}{
		{
			name:           "missing older_than_days parameter",
			queryParams:    "",
			seedData:       false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "invalid older_than_days zero",
			queryParams:    "?older_than_days=0",
			seedData:       false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "invalid older_than_days negative",
			queryParams:    "?older_than_days=-5",
			seedData:       false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "valid delete with seeded data",
			queryParams:    "?older_than_days=1",
			seedData:       true,
			expectedStatus: http.StatusOK,
			validateFn: func(t *testing.T, resp *deleteEventsResponse) {
				// All seeded events are within the last 2 hours, so none should be deleted with 1 day
				assert.Equal(t, int64(0), resp.Deleted)
				assert.Contains(t, resp.Message, "1 days")
			},
		},
		{
			name:           "delete old events",
			queryParams:    "?older_than_days=1",
			seedData:       false, // manually seed old events
			expectedStatus: http.StatusOK,
			validateFn: func(t *testing.T, resp *deleteEventsResponse) {
				assert.True(t, resp.Deleted > 0, "should have deleted old events")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deps, db := setupEventsTestDeps(t)
			defer func() { _ = db.Close() }()

			if tt.seedData {
				seedEventsData(t, deps)
			}

			// For "delete old events" test, manually seed old events
			if tt.name == "delete old events" {
				oldEvent := &models.Event{
					EventType: models.EventCategorySystem,
					Severity:  models.SeverityInfo,
					Message:   "Old event",
					Source:    "server",
					CreatedAt: time.Now().Add(-48 * time.Hour), // 2 days ago
				}
				require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), oldEvent))
			}

			router := newTestRouter(http.MethodDelete, "/api/v1/events", deleteEvents(deps.Repos.EventRepo))

			w := performRequest(router, http.MethodDelete, "/api/v1/events"+tt.queryParams, nil)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK && tt.validateFn != nil {
				var resp deleteEventsResponse
				err := json.Unmarshal(w.Body.Bytes(), &resp)
				require.NoError(t, err)
				tt.validateFn(t, &resp)
			}
		})
	}
}

func TestEventStats_RepoError(t *testing.T) {
	mockRepo := mocks.NewMockEventRepositoryInterface(t)
	// eventlog.GetStats calls repo.Count first
	mockRepo.EXPECT().Count(context.Background()).Return(int64(0), errors.New("db unavailable"))

	router := newTestRouter(http.MethodGet, "/events/stats", eventStats(mockRepo))

	w := performRequest(router, "GET", "/events/stats", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "Failed to count events")
}

func TestListEvents_DateFilter(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	e1 := &models.Event{
		EventType: models.EventCategoryScraper, Severity: models.SeverityError,
		Message: "4/13 10:00Z", Source: "test",
		CreatedAt: time.Date(2026, 4, 13, 10, 0, 0, 0, time.UTC),
	}
	e2 := &models.Event{
		EventType: models.EventCategorySystem, Severity: models.SeverityInfo,
		Message: "4/13 16:00Z", Source: "test",
		CreatedAt: time.Date(2026, 4, 13, 16, 0, 0, 0, time.UTC),
	}
	e3 := &models.Event{
		EventType: models.EventCategoryScraper, Severity: models.SeverityInfo,
		Message: "4/14 03:00Z", Source: "test",
		CreatedAt: time.Date(2026, 4, 14, 3, 0, 0, 0, time.UTC),
	}
	e4 := &models.Event{
		EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn,
		Message: "4/14 08:00Z", Source: "test",
		CreatedAt: time.Date(2026, 4, 14, 8, 0, 0, 0, time.UTC),
	}

	for _, e := range []*models.Event{e1, e2, e3, e4} {
		require.NoError(t, deps.Repos.EventRepo.Create(context.Background(), e))
	}

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	tests := []struct {
		name          string
		queryParams   string
		expectedTotal int64
	}{
		{
			name:          "no filter returns all",
			queryParams:   "",
			expectedTotal: 4,
		},
		{
			// EST (UTC-4): user sets 4/14 midnight local -> API sends 2026-04-14T04:00:00Z
			// Filters: created_at >= 2026-04-14T04:00:00Z
			// Includes: 4/14 08:00Z (only event after 04:00 UTC on 4/14)
			name:          "EST start=4/14 midnight local",
			queryParams:   "?start=2026-04-14T04:00:00Z",
			expectedTotal: 1,
		},
		{
			// JST (UTC+9): user sets 4/14 midnight local -> API sends 2026-04-13T15:00:00Z
			// Filters: created_at >= 2026-04-13T15:00:00Z
			// Includes: 4/13 16:00Z, 4/14 03:00Z, 4/14 08:00Z (all after 15:00 UTC on 4/13)
			// Excludes: 4/13 10:00Z (before 15:00 UTC)
			name:          "JST start=4/14 midnight local",
			queryParams:   "?start=2026-04-13T15:00:00Z",
			expectedTotal: 3,
		},
		{
			// Start at UTC midnight 4/14
			// Filters: created_at >= 2026-04-14T00:00:00Z
			// Includes: 4/14 03:00Z, 4/14 08:00Z
			// Excludes: 4/13 10:00Z, 4/13 16:00Z
			name:          "start=4/14 UTC midnight",
			queryParams:   "?start=2026-04-14T00:00:00Z",
			expectedTotal: 2,
		},
		{
			// End filter: events before 4/14 midnight UTC
			// Filters: created_at < 2026-04-14T00:00:00Z
			// Includes: 4/13 10:00Z, 4/13 16:00Z (all events before midnight 4/14)
			name:          "end=4/14 UTC midnight",
			queryParams:   "?end=2026-04-14T00:00:00Z",
			expectedTotal: 2,
		},
		{
			// Range filter: from 4/13 12:00 to 4/14 06:00 UTC
			// Includes: 4/13 16:00Z, 4/14 03:00Z
			name:          "range 4/13 12:00 to 4/14 06:00 UTC",
			queryParams:   "?start=2026-04-13T12:00:00Z&end=2026-04-14T06:00:00Z",
			expectedTotal: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := performRequest(router, http.MethodGet, "/api/v1/events"+tt.queryParams, nil)

			assert.Equal(t, http.StatusOK, w.Code)

			var resp eventListResponse
			err := json.Unmarshal(w.Body.Bytes(), &resp)
			require.NoError(t, err)

			assert.Equal(t, tt.expectedTotal, resp.Total)
		})
	}
}

func TestListEvents_InvalidSeverity_Uncovered(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	w := performRequest(router, http.MethodGet, "/api/v1/events?severity=critical", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp["error"], "Invalid severity filter")
}

func TestListEvents_InvalidType_Uncovered(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	w := performRequest(router, http.MethodGet, "/api/v1/events?type=invalid_type", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp["error"], "Invalid type filter")
}

func TestListEvents_EmptySourceFilter_Uncovered(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	// Source filter with only whitespace should return 400
	w := performRequest(router, http.MethodGet, "/api/v1/events?source=%20%20%20", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestListEvents_InvalidEndDateFormat_Uncovered(t *testing.T) {
	deps, db := setupEventsTestDeps(t)
	defer func() { _ = db.Close() }()

	router := newTestRouter(http.MethodGet, "/api/v1/events", listEvents(deps.Repos.EventRepo))

	w := performRequest(router, http.MethodGet, "/api/v1/events?end=not-a-date", nil)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp["error"], "Invalid end date format")
}

type failingEventRepository struct {
	database.EventRepositoryInterface
	fail       string
	countCalls int
	cutoff     time.Time
}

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

func TestListEventsRepositoryFailuresAndEmptyResult(t *testing.T) {
	for _, tc := range []struct {
		fail       string
		status     int
		message    string
		countCalls int
	}{
		{"find", http.StatusInternalServerError, "Failed to retrieve events", 0},
		{"count", http.StatusInternalServerError, "Failed to count events", 1},
		{"", http.StatusOK, "", 1},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			repo := &failingEventRepository{fail: tc.fail}
			router := newTestRouter(http.MethodGet, "/events", listEvents(repo))
			rec := performRequest(router, http.MethodGet, "/events", nil)
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.countCalls, repo.countCalls)
			require.NotContains(t, rec.Body.String(), "private database failure")
			if tc.fail != "" {
				require.Contains(t, rec.Body.String(), tc.message)
				return
			}
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.JSONEq(t, `[]`, string(body["events"]))
			require.JSONEq(t, `0`, string(body["total"]))
		})
	}
}

func TestDeleteEventsRepositoryFailure(t *testing.T) {
	repo := &failingEventRepository{}
	router := newTestRouter(http.MethodDelete, "/events", deleteEvents(repo))
	before := time.Now().AddDate(0, 0, -7)
	rec := performRequest(router, http.MethodDelete, "/events?older_than_days=7", nil)
	after := time.Now().AddDate(0, 0, -7)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "Failed to delete events")
	require.NotContains(t, rec.Body.String(), "private database failure")
	require.False(t, repo.cutoff.Before(before))
	require.False(t, repo.cutoff.After(after))
}

func TestRegisterRoutes(t *testing.T) {
	r := gin.New()
	protected := r.Group("/api/v1")

	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })

	repos := db.Repositories()

	assert.NotPanics(t, func() {
		RegisterRoutes(protected, repos.EventRepo)
	})
}

func newTestRouter(method, path string, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, handler)
	return router
}

func performRequest(router http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}
