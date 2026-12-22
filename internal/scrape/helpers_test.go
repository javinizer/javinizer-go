package scrape

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/translation"
)

type mockScraper struct {
	name                  string
	enabled, errFirstCall bool
	result                *models.ScraperResult
	err                   error
	callCount             atomic.Int32
	settings              *models.ScraperSettings
	searchFn              func(context.Context, string) (*models.ScraperResult, error)
	panicVal              any
}

func (m *mockScraper) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	n := m.callCount.Add(1)
	if m.panicVal != nil {
		panic(m.panicVal)
	}
	if m.searchFn != nil {
		return m.searchFn(ctx, id)
	}
	if m.errFirstCall && n == 1 {
		return nil, models.NewScraperNotFoundError(m.name, "first call not found")
	}
	return m.result, m.err
}
func (m *mockScraper) Name() string                                   { return m.name }
func (m *mockScraper) GetURL(context.Context, string) (string, error) { return "", nil }
func (m *mockScraper) IsEnabled() bool                                { return m.enabled }
func (m *mockScraper) Close() error                                   { return nil }
func (m *mockScraper) Config() *models.ScraperSettings {
	if m.settings != nil {
		return m.settings
	}
	if m.result != nil {
		return &models.ScraperSettings{Enabled: m.enabled}
	}
	return nil
}

type queryResolverScraper struct {
	*mockScraper
	resolvedQuery string
	matched       bool
	resolvePanic  any
	resolved      []string
}

func (m *queryResolverScraper) ResolveSearchQuery(in string) (string, bool) {
	m.resolved = append(m.resolved, in)
	if m.resolvePanic != nil {
		panic(m.resolvePanic)
	}
	return m.resolvedQuery, m.matched
}

type cidResolverScraper struct {
	*mockScraper
	resolvedID string
	resolveErr error
	calls      atomic.Int32
}

func (c *cidResolverScraper) ResolveContentID(string) (string, error) {
	c.calls.Add(1)
	return c.resolvedID, c.resolveErr
}

type cidCtxResolverScraper struct {
	*mockScraper
	resolveFn func(context.Context, string) (string, error)
}

func (c *cidCtxResolverScraper) ResolveContentIDCtx(ctx context.Context, id string) (string, error) {
	return c.resolveFn(ctx, id)
}

type imageOnlyMockScraper struct {
	*mockScraper
	imageOnly    bool
	resolveCalls atomic.Int32
}

func (m *imageOnlyMockScraper) ImageOnly() bool { return m.imageOnly }
func (m *imageOnlyMockScraper) ResolveContentIDCtx(_ context.Context, id string) (string, error) {
	m.resolveCalls.Add(1)
	return id, nil
}

type urlHandlerScraper struct {
	*mockScraper
	canHandle          bool
	extractID          string
	extractErr, urlErr error
	urlResult          *models.ScraperResult
	urlPanic           any
}

func (s *urlHandlerScraper) CanHandleURL(raw string) bool {
	return s.canHandle && strings.HasPrefix(raw, "http")
}
func (s *urlHandlerScraper) ExtractIDFromURL(string) (string, error) {
	if s.extractErr != nil {
		return "", s.extractErr
	}
	if s.extractID != "" {
		return s.extractID, nil
	}
	return "extracted", nil
}
func (s *urlHandlerScraper) ScrapeURL(context.Context, string) (*models.ScraperResult, error) {
	if s.urlPanic != nil {
		panic(s.urlPanic)
	}
	if s.urlResult != nil {
		return s.urlResult, nil
	}
	return nil, s.urlErr
}

type mockMovieRepo struct {
	database.MovieRepositoryInterface
	findErr error
	writes  []string
}

func (m *mockMovieRepo) Create(context.Context, *models.Movie) error {
	m.writes = append(m.writes, "create")
	return nil
}
func (m *mockMovieRepo) Update(context.Context, *models.Movie) error {
	m.writes = append(m.writes, "update")
	return nil
}
func (m *mockMovieRepo) Delete(context.Context, string) error {
	m.writes = append(m.writes, "delete")
	return nil
}
func (m *mockMovieRepo) Upsert(ctx context.Context, mv *models.Movie) (*models.Movie, error) {
	m.writes = append(m.writes, "upsert")
	if m.MovieRepositoryInterface == nil {
		return mv, nil
	}
	return m.MovieRepositoryInterface.Upsert(ctx, mv)
}
func (m *mockMovieRepo) UpsertWithTranslations(_ context.Context, mv *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	m.writes = append(m.writes, "upsert_translations")
	return mv, nil
}
func (m *mockMovieRepo) FindByID(ctx context.Context, id string) (*models.Movie, error) {
	if m.findErr != nil {
		return nil, m.findErr
	}
	return m.MovieRepositoryInterface.FindByID(ctx, id)
}

type mockActressRepo struct {
	database.ActressRepositoryInterface
	byDMMID, byJP, byFirstLast          *models.Actress
	byDMMIDErr, byJPErr, byFirstLastErr error
}

func (m *mockActressRepo) FindByDMMID(context.Context, int) (*models.Actress, error) {
	return m.byDMMID, m.byDMMIDErr
}
func (m *mockActressRepo) FindByJapaneseName(context.Context, string) (*models.Actress, error) {
	return m.byJP, m.byJPErr
}
func (m *mockActressRepo) FindByFirstNameLastName(context.Context, string, string) (*models.Actress, error) {
	return m.byFirstLast, m.byFirstLastErr
}

type stubTranslator struct {
	warning, code string
	translated    bool
	fn            func(context.Context, *models.Movie) (string, string, bool, *translation.TranslationOutput)
}

func (s *stubTranslator) Translate(ctx context.Context, m *models.Movie) (string, string, bool, *translation.TranslationOutput) {
	if s.fn != nil {
		return s.fn(ctx, m)
	}
	return s.warning, s.code, s.translated, nil
}

type partialIdentityAggregator struct{ movie *models.Movie }

func (a *partialIdentityAggregator) Aggregate([]*models.ScraperResult) (*models.Movie, *aggregator.AggregateResult, error) {
	return a.movie.Clone(), &aggregator.AggregateResult{FieldSources: map[string]string{"title": "identity-adapter"}}, nil
}
func (a *partialIdentityAggregator) AggregateWithPriority(in []*models.ScraperResult, _ []string) (*models.Movie, *aggregator.AggregateResult, error) {
	return a.Aggregate(in)
}
func (*partialIdentityAggregator) ReloadReplacementCaches(context.Context) {}

type netTimeoutError struct{}

func (netTimeoutError) Error() string   { return "i/o timeout" }
func (netTimeoutError) Timeout() bool   { return true }
func (netTimeoutError) Temporary() bool { return true }

type testFixture struct {
	t         *testing.T
	db        *database.DB
	cfg       *config.Config
	registry  *scraperutil.ScraperRegistry
	movieRepo *mockMovieRepo
}

func newMemDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newFixture(t *testing.T) *testFixture {
	t.Helper()
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	db := newMemDB(t)
	return &testFixture{t, db, cfg, scraperutil.NewScraperRegistry(), &mockMovieRepo{MovieRepositoryInterface: database.NewMovieRepository(db)}}
}

func (f *testFixture) withScraper(name string, r *models.ScraperResult, err error) *testFixture {
	if r != nil && r.Source == "" {
		r.Source = name
	}
	f.registry.RegisterInstance(&mockScraper{name: name, enabled: true, result: r, err: err})
	f.cfg.Scrapers.Priority = append(f.cfg.Scrapers.Priority, name)
	return f
}

func (f *testFixture) addImageOnlyScraper(name string, r *models.ScraperResult, err error) *imageOnlyMockScraper {
	if r != nil && r.Source == "" {
		r.Source = name
	}
	sc := &imageOnlyMockScraper{mockScraper: &mockScraper{name: name, enabled: true, result: r, err: err}, imageOnly: true}
	f.registry.RegisterInstance(sc)
	f.cfg.Scrapers.Priority = append(f.cfg.Scrapers.Priority, name)
	return sc
}

func (f *testFixture) withPriority(p []string) *testFixture { f.cfg.Scrapers.Priority = p; return f }
func (f *testFixture) withCachedMovie(id, title string) *testFixture {
	_, err := f.movieRepo.Upsert(f.t.Context(), &models.Movie{ID: id, Title: title})
	require.NoError(f.t, err)
	return f
}

func (f *testFixture) build() *Scraper {
	aggCfg := &aggregator.Config{Metadata: aggregator.MetadataConfigFromApp(&f.cfg.Metadata), ScrapersPriority: f.cfg.Scrapers.Priority}
	agg := aggregator.New(aggCfg, aggregator.NewGenreProcessor(aggCfg.Metadata, database.NewGenreReplacementRepository(f.db)), aggregator.NewWordProcessor(aggCfg.Metadata, database.NewWordReplacementRepository(f.db)), aggregator.NewAliasResolver(aggCfg.Metadata, database.NewActressAliasRepository(f.db)))
	return New(f.registry, agg, database.NewActressRepository(f.db), f.movieRepo, ConfigFromAppConfig(f.cfg), nil)
}

func newRegistry(scrapers ...models.Scraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	for _, sc := range scrapers {
		reg.RegisterInstance(sc)
	}
	return reg
}

func newBudgetEngine(t *testing.T, tr Translator, scrapers ...models.Scraper) *Scraper {
	t.Helper()
	names := make([]string, len(scrapers))
	for i, sc := range scrapers {
		names[i] = sc.Name()
	}
	return New(newRegistry(scrapers...), aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{}, ScrapersPriority: names}, nil, nil, nil), nil, nil, &Config{ScrapersPriority: names, QueryTimeout: 100 * time.Millisecond, TranslationEnabled: tr != nil}, tr)
}

func callerContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func warningLogEntries(t *testing.T, logPath, movieID string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var entries []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["level"] == "warning" && e["movie_id"] == movieID {
			entries = append(entries, e)
		}
	}
	return entries
}
