package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/translation"
)

func TestScrape_CoreFlows(t *testing.T) {
	res, err := newFixture(t).build().Scrape(t.Context(), ScrapeCmd{})
	assert.True(t, res == nil && err != nil)
	assert.ErrorContains(t, err, "empty MovieID")
	assert.True(t, New(nil, nil, nil, nil, &Config{}, nil).tryCache(t.Context(), ScrapeCmd{MovieID: "X"}, nil, time.Time{}) == nil && New(nil, nil, nil, &mockMovieRepo{findErr: database.ErrNotFound}, &Config{}, nil).tryCache(t.Context(), ScrapeCmd{MovieID: "X"}, nil, time.Time{}) == nil)

	res, err = newFixture(t).withCachedMovie("TEST-001", "Cached Movie").build().Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
	require.True(t, err == nil && res.Cached && res.Movie.Title == "Cached Movie")

	db := newMemDB(t)
	repos := db.Repositories()
	mv := &models.Movie{ContentID: "cc", ID: "CC", Title: "Cached", Credits: []models.MovieCredit{{CreditedName: "Reported", Scraped: models.Actress{FirstName: "Candidate"}}}}
	_, err = repos.MovieRepo.Upsert(t.Context(), mv)
	require.NoError(t, err)
	cr := database.NewMovieCreditRepository(db)
	credits, err := cr.ListByMovie(t.Context(), mv.ContentID)
	require.NoError(t, err)
	require.NoError(t, cr.UpdateSuppressed(t.Context(), credits[0].ID, true))
	cached := (&Scraper{movieRepo: repos.MovieRepo, cfg: &Config{}}).tryCache(t.Context(), ScrapeCmd{MovieID: mv.ID}, nil, time.Now())
	require.True(t, cached != nil && cached.Movie.Credits[0].Suppressed && cached.Movie.Credits[0].Actress != nil)

	const pageURL = "https://example.com/video/extracted"
	f := newFixture(t).withCachedMovie("extracted", "STALE")
	f.registry.RegisterInstance(&urlHandlerScraper{mockScraper: &mockScraper{name: "urlsource", enabled: true}, canHandle: true, urlResult: &models.ScraperResult{Source: "urlsource", ID: "ARA-193", ContentID: "ARA-193", Title: "FRESH"}})
	s := f.withPriority([]string{"urlsource"}).build()
	for _, cmd := range []ScrapeCmd{{MovieID: pageURL, RawInput: pageURL}, {MovieID: pageURL}, {MovieID: pageURL, RawInput: pageURL, ForceRefresh: true}} {
		r, err := s.Scrape(t.Context(), cmd)
		require.True(t, err == nil && !r.Cached && r.DirectURL && r.Movie.Title == "FRESH")
	}

	f2 := newFixture(t)
	f2.registry.RegisterInstance(&mockScraper{name: "off"})
	s2 := f2.withScraper("on", &models.ScraperResult{ID: "TEST-001", Title: "From On"}, nil).withPriority([]string{"off", "on"}).build()
	var pcts []float64
	pctx := progress.WithReporter(t.Context(), progress.ReporterFunc(func(_ progress.ProgressStep, pct float64, _ string) { pcts = append(pcts, pct) }))
	res, err = s2.Scrape(pctx, ScrapeCmd{MovieID: "TEST-001"})
	require.True(t, err == nil && res.Movie.Title == "From On" && len(pcts) > 0)

	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	res, err = s2.Scrape(cctx, ScrapeCmd{MovieID: "TEST-001"})
	require.NoError(t, err)
	assert.Contains(t, res.Message, "scrape canceled")
	failure := errors.New("identity db down")
	f2.movieRepo.findErr = failure
	res, err = s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001", ForceRefresh: true})
	require.True(t, errors.Is(err, failure) && res == nil)
	res, err = s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
	require.True(t, err == nil && res.Movie.Title == "From On")

	data, err := json.Marshal(StatusCompleted)
	var st ScrapeStatus
	require.True(t, err == nil && string(data) == `"completed"` && json.Unmarshal([]byte(`"failed"`), &st) == nil && st == StatusFailed && json.Unmarshal([]byte(`123`), &st) != nil)
}

func TestConfigAndErrors(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority, cfg.Scrapers.ScrapeActress, cfg.Scrapers.RequestTimeoutSeconds = []string{"r18dev", "javdb"}, true, 60
	cfg.Metadata.Priority.Fields = map[string][]string{"screenshot_url": {"__skip__"}}
	cfg.Metadata.Translation.Enabled, cfg.Metadata.Translation.TargetLanguage, cfg.Metadata.Translation.SourceLanguage = true, "ja", "en"
	cfg.System.TempDir = "/tmp/javinizer"
	got := ConfigFromAppConfig(cfg)
	assert.True(t, len(got.ScreenshotPriority) == 1 && got.ScreenshotPriority[0] == "__skip__" && got.TranslationSettingsHash != "" && got.QueryTimeout == 60*time.Second && got.TempDir == "/tmp/javinizer")
	cfg.Metadata.Translation.Enabled = false
	assert.Empty(t, ConfigFromAppConfig(cfg).TranslationSettingsHash)

	for _, tc := range []struct {
		kinds []models.ScraperErrorKind
		want  models.ScraperErrorKind
	}{
		{nil, models.ScraperErrorKindUnknown},
		{[]models.ScraperErrorKind{models.ScraperErrorKindUnavailable, models.ScraperErrorKindRateLimited, models.ScraperErrorKindNotFound}, models.ScraperErrorKindNotFound},
		{[]models.ScraperErrorKind{models.ScraperErrorKindRateLimited, models.ScraperErrorKindBlocked}, models.ScraperErrorKindBlocked},
		{[]models.ScraperErrorKind{models.ScraperErrorKindUnavailable, models.ScraperErrorKindRateLimited}, models.ScraperErrorKindRateLimited},
		{[]models.ScraperErrorKind{""}, models.ScraperErrorKindUnknown},
		{[]models.ScraperErrorKind{models.ScraperErrorKindUnknown, models.ScraperErrorKindNotFound}, models.ScraperErrorKindNotFound},
		{[]models.ScraperErrorKind{"custom"}, models.ScraperErrorKindUnknown},
	} {
		var errs []models.ScraperError
		for _, k := range tc.kinds {
			errs = append(errs, models.ScraperError{Kind: k})
		}
		assert.Equal(t, tc.want, classifyFailures(errs))
	}

	failures := []models.ScraperError{
		{Scraper: "dmm", Kind: models.ScraperErrorKindUnavailable}, {Scraper: " ", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: "javdb", Kind: models.ScraperErrorKindBlocked}, {Scraper: "dmm", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: "libredmm", Kind: models.ScraperErrorKindUnavailable}, {Scraper: "r18dev"},
	}
	assert.Equal(t, []any{[]string(nil), []string{"dmm", "libredmm"}, []string{"javdb"}, []string{"r18dev"}, []string(nil)}, []any{
		failingScrapersForKind(nil, models.ScraperErrorKindUnavailable), failingScrapersForKind(failures, models.ScraperErrorKindUnavailable),
		failingScrapersForKind(failures, models.ScraperErrorKindBlocked), failingScrapersForKind(failures, models.ScraperErrorKindUnknown),
		failingScrapersForKind(failures, models.ScraperErrorKindNotFound),
	})
	assert.Equal(t, "No results from any scraper", buildNoResultsError(nil))
	assert.Contains(t, buildNoResultsError([]models.ScraperError{{Scraper: "s1", Cause: errors.New("timeout")}}), "s1: timeout")
	assert.Contains(t, buildNoResultsError([]models.ScraperError{{Scraper: "s1"}}), "s1: no result")

	scfg := &Config{ScrapersPriority: []string{"d"}}
	assert.Equal(t, [][]string{{"a"}, {"c"}, {"d"}, nil}, [][]string{resolveScraperNames([]string{"a"}, []string{"b"}, scfg), resolveScraperNames(nil, []string{"c"}, nil), resolveScraperNames([]string{}, nil, scfg), resolveScraperNames(nil, nil, nil)})

	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, err := range []error{&url.Error{Op: "Get", URL: "https://x", Err: opErr}, netTimeoutError{}, fmt.Errorf("dial: %w", opErr), &models.ScraperError{Scraper: "x", Kind: models.ScraperErrorKindUnknown, Cause: opErr}} {
		assert.Equal(t, models.ScraperErrorKindUnavailable, classifyScraperError("s", err, "").Kind)
	}
	assert.Equal(t, []any{"orig scraper error", "custom", models.ScraperErrorKindUnknown}, []any{
		classifyScraperError("test", &models.ScraperError{Scraper: "orig", Cause: errors.New("root")}, "").Message,
		classifyScraperError("test", errors.New("x"), "custom").Message,
		classifyScraperError("test", errors.New("logic"), "").Kind,
	})
	assert.True(t, isContextError(t.Context(), fmt.Errorf("w: %w", context.DeadlineExceeded)) && isContextError(t.Context(), fmt.Errorf("w: %w", context.Canceled)) && !isContextError(t.Context(), errors.New("plain")))
	assert.Equal(t, []string{"scrape timed out", "scrape canceled"}, []string{classifyContextError("s", context.DeadlineExceeded).Message, classifyContextError("s", context.Canceled).Message})
}

func TestImageOnlyFallbackAndBudget(t *testing.T) {
	for _, tc := range []struct {
		metaErr  error
		wantKind models.ScraperErrorKind
		wantMsg  string
	}{
		{models.NewScraperNotFoundError("meta", "movie not found"), models.ScraperErrorKindNotFound, "No metadata from any scraper (image-only sources returned artwork only): meta: movie not found"},
		{models.NewScraperStatusError("meta", 403, "blocked"), models.ScraperErrorKindBlocked, "No metadata from any scraper (image-only sources returned artwork only): meta: blocked"},
		{nil, models.ScraperErrorKindNotFound, "No metadata from any scraper (image-only sources returned artwork only)"},
	} {
		f := newFixture(t).withScraper("meta", nil, tc.metaErr)
		f.addImageOnlyScraper("avchannel", nil, models.NewScraperNotFoundError("avchannel", "not found"))
		f.addImageOnlyScraper("xcity", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/cover.jpg"}, nil)
		res, err := f.withPriority([]string{"meta", "avchannel", "xcity"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})
		require.NoError(t, err)
		assert.Equal(t, []any{tc.wantKind, []string{"meta"}, tc.wantMsg}, []any{res.FailureKind, res.FailureScrapers, res.Message})
	}

	f := newFixture(t)
	art := f.addImageOnlyScraper("xcity", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/c.jpg"}, nil)
	miss := f.addImageOnlyScraper("avchannel", nil, models.NewScraperNotFoundError("avchannel", "not found"))
	res, err := f.withPriority([]string{"xcity", "avchannel"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})
	require.True(t, err == nil && res.FailureKind == models.ScraperErrorKindNoMetadataSource && art.callCount.Load()+art.resolveCalls.Load()+miss.callCount.Load()+miss.resolveCalls.Load() == 0)
	res, err = newFixture(t).withPriority([]string{"missing"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})
	require.True(t, err == nil && res.FailureKind == models.ScraperErrorKindUnknown)

	artS := &imageOnlyMockScraper{mockScraper: &mockScraper{name: "art"}, imageOnly: true}
	decS := &imageOnlyMockScraper{mockScraper: &mockScraper{name: "dec"}}
	metaS := &mockScraper{name: "meta"}
	assert.True(t, onlyImageResults([]*models.ScraperResult{{Source: "art"}}, []models.Scraper{artS, decS, metaS}) && !onlyImageResults([]*models.ScraperResult{{Source: "dec"}}, []models.Scraper{artS, decS, metaS}) && !onlyImageResults([]*models.ScraperResult{{Source: "meta"}}, []models.Scraper{metaS}))
	assert.Equal(t, "No metadata from any scraper (image-only sources returned artwork only)", buildImageOnlyError(nil))

	hit := func(n string, fb bool) *mockScraper {
		return &mockScraper{name: n, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: fb}, result: &models.ScraperResult{Source: n, ID: "TEST-001"}}
	}
	missS := func(n string, fb bool) *mockScraper {
		return &mockScraper{name: n, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: fb}, err: models.NewScraperNotFoundError(n, "not found")}
	}
	for _, tc := range []struct {
		sc        []models.Scraper
		wantSrc   []string
		wantFails int
		wantFB    bool
	}{
		{[]models.Scraper{hit("a", false), hit("fb", true)}, []string{"a"}, 0, false},
		{[]models.Scraper{missS("a", false), hit("fb", true)}, []string{"fb"}, 1, true},
		{[]models.Scraper{missS("a", false), missS("fb", true)}, nil, 2, true},
		{[]models.Scraper{hit("fb", true)}, []string{"fb"}, 0, true},
		{[]models.Scraper{&imageOnlyMockScraper{mockScraper: hit("xcity", false), imageOnly: true}, missS("a", false), hit("fb", true)}, []string{"xcity", "fb"}, 1, true},
	} {
		results, failures := (&Scraper{}).queryWithFallback(t.Context(), "TEST-001", "test-001", "", tc.sc, time.Now())
		var sources []string
		for _, r := range results {
			sources = append(sources, r.Source)
		}
		assert.Equal(t, []any{tc.wantSrc, tc.wantFails, tc.wantFB}, []any{sources, len(failures), tc.sc[len(tc.sc)-1].(*mockScraper).callCount.Load() > 0})
	}

	off := &cidResolverScraper{mockScraper: &mockScraper{name: "off", settings: &models.ScraperSettings{Enabled: false}}, resolvedID: "from-off"}
	fb := &cidResolverScraper{mockScraper: &mockScraper{name: "fb", enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: true}}, resolvedID: "from-fb"}
	pri := &cidResolverScraper{mockScraper: &mockScraper{name: "pri", enabled: true, settings: &models.ScraperSettings{Enabled: true}}, resolvedID: "from-pri"}
	errRes := &cidResolverScraper{mockScraper: &mockScraper{name: "err", enabled: true}, resolveErr: errors.New("boom")}
	sr := &Scraper{registry: newRegistry(off, fb, pri, errRes)}
	assert.Equal(t, []string{"ABC-123", "from-pri", "from-fb"}, []string{sr.resolveContentID(t.Context(), "ABC-123", nil), sr.resolveContentID(t.Context(), "ABC-123", []string{"off", "fb", "pri"}), sr.resolveContentID(t.Context(), "ABC-123", []string{"off", "fb"})})
	assert.True(t, off.calls.Load() == 0 && sr.resolveContentID(t.Context(), "ABC-123", []string{"off"}) == "from-off" && sr.resolveContentID(t.Context(), "ABC-123", []string{"err"}) == "ABC-123")

	hang := func(n string, isFB bool) models.Scraper {
		ms := &mockScraper{name: n, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: isFB}, searchFn: func(ctx context.Context, _ string) (*models.ScraperResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		if isFB {
			return &cidCtxResolverScraper{ms, func(ctx context.Context, _ string) (string, error) { <-ctx.Done(); return "", ctx.Err() }}
		}
		return ms
	}
	var trCtxErr error
	tr := &stubTranslator{fn: func(ctx context.Context, _ *models.Movie) (string, string, bool, *translation.TranslationOutput) {
		trCtxErr = ctx.Err()
		return "", "", true, nil
	}}
	res, err = newBudgetEngine(t, tr, hang("r18dev", false), &mockScraper{name: "libredmm", enabled: true, result: &models.ScraperResult{Source: "libredmm", ID: "ABC-123", Title: "Fast"}}).Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
	require.True(t, err == nil && res.Movie.Title == "Fast" && trCtxErr == nil)
	for _, names := range [][]string{{"javstash"}, {"javstash", "javbus"}} {
		var sc []models.Scraper
		for _, n := range names {
			sc = append(sc, hang(n, true))
		}
		r, err := newBudgetEngine(t, nil, sc...).Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
		require.True(t, err == nil && r.FailureKind == models.ScraperErrorKindUnavailable)
		assert.Equal(t, names, r.FailureScrapers)
	}
}
