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
	assert.ErrorContains(t, err, "empty MovieID")
	assert.Nil(t, res)

	assert.Nil(t, New(nil, nil, nil, nil, &Config{}, nil).tryCache(t.Context(), ScrapeCmd{MovieID: "X"}, nil, time.Time{}))
	assert.Nil(t, New(nil, nil, nil, &mockMovieRepo{findErr: database.ErrNotFound}, &Config{}, nil).tryCache(t.Context(), ScrapeCmd{MovieID: "X"}, nil, time.Time{}))

	f := newFixture(t).withCachedMovie("TEST-001", "Cached Movie")
	res, err = f.build().Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
	require.NoError(t, err)
	assert.True(t, res.Cached)
	assert.Equal(t, "Cached Movie", res.Movie.Title)

	t.Run("tryCache loads persisted credits", func(t *testing.T) {
		db := newMemDB(t)
		repos := db.Repositories()
		movie := &models.Movie{ContentID: "cc", ID: "CC", Title: "Cached", Credits: []models.MovieCredit{{CreditedName: "Reported", Scraped: models.Actress{FirstName: "Candidate"}}}}
		_, err := repos.MovieRepo.Upsert(t.Context(), movie)
		require.NoError(t, err)
		creditRepo := database.NewMovieCreditRepository(db)
		credits, err := creditRepo.ListByMovie(t.Context(), movie.ContentID)
		require.NoError(t, err)
		require.NoError(t, creditRepo.UpdateSuppressed(t.Context(), credits[0].ID, true))

		res := (&Scraper{movieRepo: repos.MovieRepo, cfg: &Config{}}).tryCache(t.Context(), ScrapeCmd{MovieID: movie.ID}, nil, time.Now())
		require.NotNil(t, res)
		assert.True(t, res.Movie.Credits[0].Suppressed)
		assert.NotNil(t, res.Movie.Credits[0].Actress)
	})

	t.Run("URL input bypasses cache", func(t *testing.T) {
		const pageURL = "https://example.com/video/extracted"
		f := newFixture(t).withCachedMovie("extracted", "STALE")
		f.registry.RegisterInstance(&urlHandlerScraper{
			mockScraper: &mockScraper{name: "urlsource", enabled: true},
			canHandle:   true,
			urlResult:   &models.ScraperResult{Source: "urlsource", ID: "ARA-193", ContentID: "ARA-193", Title: "FRESH"},
		})
		s := f.withPriority([]string{"urlsource"}).build()
		for _, cmd := range []ScrapeCmd{{MovieID: pageURL, RawInput: pageURL}, {MovieID: pageURL}, {MovieID: pageURL, RawInput: pageURL, ForceRefresh: true}} {
			res, err := s.Scrape(t.Context(), cmd)
			require.NoError(t, err)
			assert.False(t, res.Cached)
			assert.True(t, res.DirectURL)
			assert.Equal(t, "FRESH", res.Movie.Title)
		}
	})

	t.Run("progress, disabled scraper, cancellation, forced refresh error, status JSON", func(t *testing.T) {
		f := newFixture(t)
		f.registry.RegisterInstance(&mockScraper{name: "off", enabled: false})
		s := f.withScraper("on", &models.ScraperResult{ID: "TEST-001", Title: "From On"}, nil).withPriority([]string{"off", "on"}).build()

		var pcts []float64
		ctx := progress.WithReporter(t.Context(), progress.ReporterFunc(func(_ progress.ProgressStep, pct float64, _ string) { pcts = append(pcts, pct) }))
		res, err := s.Scrape(ctx, ScrapeCmd{MovieID: "TEST-001"})
		require.NoError(t, err)
		assert.Equal(t, "From On", res.Movie.Title)
		require.NotEmpty(t, pcts)

		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		res, err = s.Scrape(cctx, ScrapeCmd{MovieID: "TEST-001"})
		require.NoError(t, err)
		assert.Contains(t, res.Message, "scrape canceled")

		failure := errors.New("identity db down")
		f.movieRepo.findErr = failure
		res, err = s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001", ForceRefresh: true})
		require.ErrorIs(t, err, failure)
		assert.Nil(t, res)
		res, err = s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
		require.NoError(t, err)
		assert.Equal(t, "From On", res.Movie.Title)

		data, err := json.Marshal(StatusCompleted)
		require.NoError(t, err)
		assert.Equal(t, `"completed"`, string(data))
		var st ScrapeStatus
		require.NoError(t, json.Unmarshal([]byte(`"failed"`), &st))
		assert.Equal(t, StatusFailed, st)
		assert.Error(t, json.Unmarshal([]byte(`123`), &st))
	})
}

func TestConfigAndErrors(t *testing.T) {
	assert.Nil(t, ConfigFromAppConfig(nil))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev", "javdb"}
	cfg.Scrapers.ScrapeActress = true
	cfg.Scrapers.RequestTimeoutSeconds = 60
	cfg.Metadata.Priority.Fields = map[string][]string{"screenshot_url": {"__skip__"}}
	cfg.Metadata.Translation.Enabled = true
	cfg.Metadata.Translation.TargetLanguage = "ja"
	cfg.Metadata.Translation.SourceLanguage = "en"
	cfg.System.TempDir = "/tmp/javinizer"
	got := ConfigFromAppConfig(cfg)
	assert.Equal(t, []string{"__skip__"}, got.ScreenshotPriority)
	assert.NotEmpty(t, got.TranslationSettingsHash)
	assert.Equal(t, 60*time.Second, got.QueryTimeout)
	assert.Equal(t, "/tmp/javinizer", got.TempDir)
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
		{[]models.ScraperErrorKind{models.ScraperErrorKind("custom")}, models.ScraperErrorKindUnknown},
	} {
		var errs []models.ScraperError
		for _, k := range tc.kinds {
			errs = append(errs, models.ScraperError{Kind: k})
		}
		assert.Equal(t, tc.want, classifyFailures(errs))
	}

	assert.Nil(t, failingScrapersForKind(nil, models.ScraperErrorKindUnavailable))
	failures := []models.ScraperError{
		{Scraper: "dmm", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: " ", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: "javdb", Kind: models.ScraperErrorKindBlocked},
		{Scraper: "dmm", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: "libredmm", Kind: models.ScraperErrorKindUnavailable},
		{Scraper: "r18dev", Kind: ""},
	}
	assert.Equal(t, []string{"dmm", "libredmm"}, failingScrapersForKind(failures, models.ScraperErrorKindUnavailable))
	assert.Equal(t, []string{"javdb"}, failingScrapersForKind(failures, models.ScraperErrorKindBlocked))
	assert.Equal(t, []string{"r18dev"}, failingScrapersForKind(failures, models.ScraperErrorKindUnknown))
	assert.Nil(t, failingScrapersForKind(failures, models.ScraperErrorKindNotFound))

	assert.Equal(t, "No results from any scraper", buildNoResultsError(nil))
	assert.Contains(t, buildNoResultsError([]models.ScraperError{{Scraper: "s1", Cause: errors.New("timeout")}}), "s1: timeout")
	assert.Contains(t, buildNoResultsError([]models.ScraperError{{Scraper: "s1"}}), "s1: no result")

	scfg := &Config{ScrapersPriority: []string{"d"}}
	assert.Equal(t, []string{"a"}, resolveScraperNames([]string{"a"}, []string{"b"}, scfg))
	assert.Equal(t, []string{"c"}, resolveScraperNames(nil, []string{"c"}, nil))
	assert.Equal(t, []string{"d"}, resolveScraperNames([]string{}, nil, scfg))
	assert.Nil(t, resolveScraperNames(nil, nil, nil))

	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	assert.Equal(t, models.ScraperErrorKindUnavailable, classifyScraperError("s", &url.Error{Op: "Get", URL: "https://x", Err: opErr}, "").Kind)
	assert.Equal(t, models.ScraperErrorKindUnavailable, classifyScraperError("s", netTimeoutError{}, "").Kind)
	assert.Equal(t, models.ScraperErrorKindUnavailable, classifyScraperError("s", fmt.Errorf("dial: %w", opErr), "").Kind)
	assert.Equal(t, models.ScraperErrorKindUnavailable, classifyScraperError("s", &models.ScraperError{Scraper: "x", Kind: models.ScraperErrorKindUnknown, Cause: opErr}, "").Kind)
	assert.Equal(t, "orig scraper error", classifyScraperError("test", &models.ScraperError{Scraper: "orig", Cause: errors.New("root")}, "").Message)
	assert.Equal(t, "custom", classifyScraperError("test", errors.New("x"), "custom").Message)
	assert.Equal(t, models.ScraperErrorKindUnknown, classifyScraperError("test", errors.New("logic"), "").Kind)
	assert.True(t, isContextError(t.Context(), fmt.Errorf("w: %w", context.DeadlineExceeded)))
	assert.True(t, isContextError(t.Context(), fmt.Errorf("w: %w", context.Canceled)))
	assert.False(t, isContextError(t.Context(), errors.New("plain")))
	assert.Equal(t, "scrape timed out", classifyContextError("s", context.DeadlineExceeded).Message)
	assert.Equal(t, "scrape canceled", classifyContextError("s", context.Canceled).Message)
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
		assert.Equal(t, tc.wantKind, res.FailureKind)
		assert.Equal(t, []string{"meta"}, res.FailureScrapers)
		assert.Equal(t, tc.wantMsg, res.Message)
	}

	f := newFixture(t)
	art := f.addImageOnlyScraper("xcity", &models.ScraperResult{ID: "STAR-835", CoverURL: "https://img.test/c.jpg"}, nil)
	miss := f.addImageOnlyScraper("avchannel", nil, models.NewScraperNotFoundError("avchannel", "not found"))
	res, err := f.withPriority([]string{"xcity", "avchannel"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})
	require.NoError(t, err)
	assert.Equal(t, models.ScraperErrorKindNoMetadataSource, res.FailureKind)
	assert.Zero(t, art.callCount.Load()+art.resolveCalls.Load()+miss.callCount.Load()+miss.resolveCalls.Load())

	res, err = newFixture(t).withPriority([]string{"missing"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "STAR-835", ForceRefresh: true})
	require.NoError(t, err)
	assert.Equal(t, models.ScraperErrorKindUnknown, res.FailureKind)

	artS := &imageOnlyMockScraper{mockScraper: &mockScraper{name: "art"}, imageOnly: true}
	decS := &imageOnlyMockScraper{mockScraper: &mockScraper{name: "dec"}, imageOnly: false}
	metaS := &mockScraper{name: "meta"}
	assert.True(t, onlyImageResults([]*models.ScraperResult{{Source: "art"}}, []models.Scraper{artS, decS, metaS}))
	assert.False(t, onlyImageResults([]*models.ScraperResult{{Source: "dec"}}, []models.Scraper{artS, decS, metaS}))
	assert.False(t, onlyImageResults([]*models.ScraperResult{{Source: "meta"}}, []models.Scraper{metaS}))
	assert.Equal(t, "No metadata from any scraper (image-only sources returned artwork only)", buildImageOnlyError(nil))

	hit := func(name string, fb bool) *mockScraper {
		return &mockScraper{name: name, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: fb}, result: &models.ScraperResult{Source: name, ID: "TEST-001"}}
	}
	missS := func(name string, fb bool) *mockScraper {
		return &mockScraper{name: name, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: fb}, err: models.NewScraperNotFoundError(name, "not found")}
	}
	for _, tc := range []struct {
		scrapers   []models.Scraper
		wantSrc    []string
		wantFails  int
		wantFBCall bool
	}{
		{[]models.Scraper{hit("a", false), hit("fb", true)}, []string{"a"}, 0, false},
		{[]models.Scraper{missS("a", false), hit("fb", true)}, []string{"fb"}, 1, true},
		{[]models.Scraper{missS("a", false), missS("fb", true)}, nil, 2, true},
		{[]models.Scraper{hit("fb", true)}, []string{"fb"}, 0, true},
		{[]models.Scraper{&imageOnlyMockScraper{mockScraper: hit("xcity", false), imageOnly: true}, missS("a", false), hit("fb", true)}, []string{"xcity", "fb"}, 1, true},
	} {
		results, failures := (&Scraper{}).queryWithFallback(t.Context(), "TEST-001", "test-001", "", tc.scrapers, time.Now())
		var sources []string
		for _, r := range results {
			sources = append(sources, r.Source)
		}
		assert.Equal(t, tc.wantSrc, sources)
		assert.Len(t, failures, tc.wantFails)
		assert.Equal(t, tc.wantFBCall, tc.scrapers[len(tc.scrapers)-1].(*mockScraper).callCount.Load() > 0)
	}

	off := &cidResolverScraper{mockScraper: &mockScraper{name: "off", enabled: false, settings: &models.ScraperSettings{Enabled: false}}, resolvedID: "from-off"}
	fb := &cidResolverScraper{mockScraper: &mockScraper{name: "fb", enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: true}}, resolvedID: "from-fb"}
	pri := &cidResolverScraper{mockScraper: &mockScraper{name: "pri", enabled: true, settings: &models.ScraperSettings{Enabled: true}}, resolvedID: "from-pri"}
	errRes := &cidResolverScraper{mockScraper: &mockScraper{name: "err", enabled: true}, resolveErr: errors.New("boom")}
	sr := &Scraper{registry: newRegistry(off, fb, pri, errRes)}
	assert.Equal(t, "ABC-123", sr.resolveContentID(t.Context(), "ABC-123", nil))
	assert.Equal(t, "from-pri", sr.resolveContentID(t.Context(), "ABC-123", []string{"off", "fb", "pri"}))
	assert.Equal(t, "from-fb", sr.resolveContentID(t.Context(), "ABC-123", []string{"off", "fb"}))
	assert.Zero(t, off.calls.Load())
	assert.Equal(t, "from-off", sr.resolveContentID(t.Context(), "ABC-123", []string{"off"}))
	assert.Equal(t, "ABC-123", sr.resolveContentID(t.Context(), "ABC-123", []string{"err"}))

	hang := func(name string, isFB bool) models.Scraper {
		ms := &mockScraper{name: name, enabled: true, settings: &models.ScraperSettings{Enabled: true, FallbackOnly: isFB}, searchFn: func(ctx context.Context, _ string) (*models.ScraperResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		if isFB {
			return &cidCtxResolverScraper{mockScraper: ms, resolveFn: func(ctx context.Context, _ string) (string, error) { <-ctx.Done(); return "", ctx.Err() }}
		}
		return ms
	}
	var trCtxErr error
	tr := &stubTranslator{fn: func(ctx context.Context, _ *models.Movie) (string, string, bool, *translation.TranslationOutput) {
		trCtxErr = ctx.Err()
		return "", "", true, nil
	}}
	fast := &mockScraper{name: "libredmm", enabled: true, result: &models.ScraperResult{Source: "libredmm", ID: "ABC-123", Title: "Fast"}}
	res, err = newBudgetEngine(t, tr, hang("r18dev", false), fast).Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
	require.NoError(t, err)
	assert.Equal(t, "Fast", res.Movie.Title)
	assert.NoError(t, trCtxErr)

	for _, names := range [][]string{{"javstash"}, {"javstash", "javbus"}} {
		var sc []models.Scraper
		for _, n := range names {
			sc = append(sc, hang(n, true))
		}
		res, err := newBudgetEngine(t, nil, sc...).Scrape(callerContext(t), ScrapeCmd{MovieID: "ABC-123", ForceRefresh: true})
		require.NoError(t, err)
		assert.Equal(t, models.ScraperErrorKindUnavailable, res.FailureKind)
		assert.Equal(t, names, res.FailureScrapers)
	}
}
