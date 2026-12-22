package eventlog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newEventTestDB(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestEmitter(t *testing.T) {
	t.Parallel()
	repo := database.NewEventRepository(newEventTestDB(t, ":memory:"))
	emitter := NewEmitter(repo)

	cases := []struct {
		fn       func(context.Context, string, string, models.EventSeverity, map[string]any) error
		cat      models.EventCategory
		sev      models.EventSeverity
		src, msg string
		inCtx    map[string]any
		wantCtx  map[string]any
		rawCtx   string
	}{
		{emitter.EmitScraperEvent, models.EventCategoryScraper, models.SeverityInfo, "r18dev", "m1", map[string]any{"movie_id": "ABC-001"}, map[string]any{"movie_id": "ABC-001"}, ""},
		{emitter.EmitOrganizeEvent, models.EventCategoryOrganize, models.SeverityWarn, "move", "m2", map[string]any{"batch_id": "b1"}, map[string]any{"batch_id": "b1"}, ""},
		{emitter.EmitSystemEvent, models.EventCategorySystem, models.SeverityDebug, "srv", "m3", map[string]any{"port": 8080}, map[string]any{"port": float64(8080)}, ""},
		{emitter.EmitScraperEvent, models.EventCategoryScraper, models.SeverityError, "dmm", "m4", nil, nil, ""},
		{emitter.EmitSystemEvent, models.EventCategorySystem, models.SeverityError, "bad", "m5", map[string]any{"fn": func() {}}, nil, `{"error":"failed to marshal context"}`},
	}
	for _, tc := range cases {
		require.NoError(t, tc.fn(context.Background(), tc.src, tc.msg, tc.sev, tc.inCtx))
	}

	all, err := repo.List(context.Background(), 20, 0)
	require.NoError(t, err)
	require.Len(t, all, len(cases))
	scraperEvents, err := repo.FindFiltered(context.Background(), database.EventFilter{EventType: models.EventCategoryScraper}, 10, 0)
	require.NoError(t, err)
	require.Len(t, scraperEvents, 2)
	byMsg := make(map[string]models.Event, len(all))
	for _, ev := range all {
		byMsg[ev.Message] = ev
	}
	for _, tc := range cases {
		ev := byMsg[tc.msg]
		assert.Equal(t, tc.cat, ev.EventType)
		assert.Equal(t, tc.sev, ev.Severity)
		assert.Equal(t, tc.src, ev.Source)
		assert.NotZero(t, ev.CreatedAt)
		if tc.wantCtx != nil {
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(ev.Context), &got))
			assert.Equal(t, tc.wantCtx, got)
		} else {
			assert.Equal(t, tc.rawCtx, ev.Context)
		}
	}
	emitted, failed := emitter.Stats()
	assert.Equal(t, int64(len(cases)), emitted)
	assert.Equal(t, int64(1), failed)

	nilEmitter := NewEmitter(nil)
	emitted, failed = nilEmitter.Stats()
	assert.Zero(t, emitted+failed)
	require.ErrorContains(t, nilEmitter.EmitScraperEvent(context.Background(), "s", "m", models.SeverityError, nil), "repository is nil")
	_, failed = nilEmitter.Stats()
	assert.Equal(t, int64(1), failed)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorContains(t, emitter.EmitOrganizeEvent(ctx, "s", "m", models.SeverityInfo, nil), "context cancelled")
}

type stubEventRepo struct {
	database.EventRepositoryInterface
	total          int64
	totalErr       error
	filteredCounts map[database.EventFilter]int64
	filteredErr    error
	groupBySource  map[string]int64
	groupByErr     error
}

func (s *stubEventRepo) Count(context.Context) (int64, error) { return s.total, s.totalErr }
func (s *stubEventRepo) CountGroupBySource(context.Context) (map[string]int64, error) {
	return s.groupBySource, s.groupByErr
}
func (s *stubEventRepo) CountFiltered(_ context.Context, f database.EventFilter) (int64, error) {
	if s.filteredErr != nil {
		return 0, s.filteredErr
	}
	return s.filteredCounts[f], nil
}

type cancelSeverityRepo struct {
	*database.EventRepository
	cancel        context.CancelFunc
	severityCalls []models.EventSeverity
	groupCalls    int
}

func (r *cancelSeverityRepo) CountFiltered(ctx context.Context, f database.EventFilter) (int64, error) {
	if f.Severity != "" {
		r.severityCalls = append(r.severityCalls, f.Severity)
		r.cancel()
	}
	return r.EventRepository.CountFiltered(ctx, f)
}

func (r *cancelSeverityRepo) CountGroupBySource(ctx context.Context) (map[string]int64, error) {
	r.groupCalls++
	return r.EventRepository.CountGroupBySource(ctx)
}

func TestGetStats(t *testing.T) {
	t.Parallel()
	okRepo := &stubEventRepo{
		total: 42,
		filteredCounts: map[database.EventFilter]int64{
			{EventType: models.EventCategoryScraper}: 10, {EventType: models.EventCategoryOrganize}: 20, {EventType: models.EventCategorySystem}: 12,
			{Severity: models.SeverityDebug}: 5, {Severity: models.SeverityInfo}: 15, {Severity: models.SeverityWarn}: 10, {Severity: models.SeverityError}: 12,
		},
		groupBySource: map[string]int64{"r18dev": 10, "system": 12},
	}
	for _, tc := range []struct {
		name    string
		repo    *stubEventRepo
		wantErr string
	}{
		{"success", okRepo, ""},
		{"count err", &stubEventRepo{totalErr: assert.AnError}, "count events"},
		{"filtered err", &stubEventRepo{total: 10, filteredErr: assert.AnError}, "count events by type"},
		{"group err", &stubEventRepo{total: 10, groupByErr: assert.AnError}, "count events by source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats, err := GetStats(context.Background(), tc.repo)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, int64(42), stats.Total)
			assert.Equal(t, map[string]int64{"scraper": 10, "organize": 20, "system": 12}, stats.ByType)
			assert.Equal(t, map[string]int64{"debug": 5, "info": 15, "warn": 10, "error": 12}, stats.BySeverity)
			assert.Equal(t, map[string]int64{"r18dev": 10, "system": 12}, stats.BySource)
		})
	}

	repo := database.NewEventRepository(newEventTestDB(t, filepath.Join(t.TempDir(), "events.db")))
	for _, ev := range []models.Event{
		{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Source: "scraper", Message: "m1"},
		{EventType: models.EventCategoryOrganize, Severity: models.SeverityWarn, Source: "organizer", Message: "m2"},
		{EventType: models.EventCategorySystem, Severity: models.SeverityError, Source: "system", Message: "m3"},
		{EventType: models.EventCategorySystem, Severity: models.SeverityDebug, Source: "system", Message: "m4"},
	} {
		require.NoError(t, repo.Create(context.Background(), &ev))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boundary := &cancelSeverityRepo{EventRepository: repo, cancel: cancel}
	stats, err := GetStats(ctx, boundary)
	require.Nil(t, stats)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "count events by severity debug:")
	require.Equal(t, []models.EventSeverity{models.SeverityDebug}, boundary.severityCalls)
	require.Zero(t, boundary.groupCalls)

	complete, err := GetStats(context.Background(), repo)
	require.NoError(t, err)
	assert.Equal(t, int64(4), complete.Total)
	assert.Equal(t, map[string]int64{"scraper": 1, "organize": 1, "system": 2}, complete.ByType)
	assert.Equal(t, map[string]int64{"debug": 1, "info": 1, "warn": 1, "error": 1}, complete.BySeverity)
	assert.Equal(t, map[string]int64{"scraper": 1, "organizer": 1, "system": 2}, complete.BySource)
}
