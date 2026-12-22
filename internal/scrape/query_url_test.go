package scrape

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
)

func TestQueryRawAndQueryAll(t *testing.T) {
	panicRes := &queryResolverScraper{mockScraper: &mockScraper{name: "panic-resolver", enabled: true}, resolvePanic: "fixture query resolver failed"}
	engine := NewQueryOnly(newRegistry(
		&mockScraper{name: "ok", enabled: true, searchFn: func(_ context.Context, id string) (*models.ScraperResult, error) {
			return &models.ScraperResult{Source: "ok", ID: id, Title: "Hello"}, nil
		}},
		&mockScraper{name: "nilres", enabled: true}, &mockScraper{name: "disabled"},
		&urlHandlerScraper{mockScraper: &mockScraper{name: "urlres", enabled: true, searchFn: func(_ context.Context, id string) (*models.ScraperResult, error) {
			return &models.ScraperResult{Source: "urlres", ID: id, Title: "Hello"}, nil
		}}, canHandle: true, extractID: "URL-123", urlErr: models.NewScraperNotFoundError("urlres", "not a direct page")},
		panicRes,
	))
	var nilCtx context.Context
	res, ferr := engine.QueryRaw(nilCtx, "TEST-001", "ok")
	require.True(t, ferr == nil && res.Title == "Hello")
	res, ferr = engine.QueryRaw(t.Context(), "TEST-001", "nilres")
	assert.True(t, res == nil && ferr == nil)
	_, f1 := engine.QueryRaw(t.Context(), "TEST-001", "disabled")
	_, f2 := engine.QueryRaw(t.Context(), "TEST-001", "nonexistent")
	assert.True(t, strings.Contains(f1.Message, "not enabled") && strings.Contains(f2.Message, "not registered"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, ferr = engine.QueryRaw(ctx, "TEST-001", "nilres")
	assert.Equal(t, models.ScraperErrorKindUnavailable, ferr.Kind)
	res, ferr = engine.QueryRaw(t.Context(), "https://example.com/video/URL-123", "urlres")
	require.True(t, ferr == nil && res.ID == "URL-123")
	res, ferr = engine.QueryRaw(t.Context(), "QUERY-001", "panic-resolver")
	assert.True(t, res == nil && ferr.Message == "panic: fixture query resolver failed" && panicRes.callCount.Load() == 0)
	assert.Equal(t, []string{"QUERY-001"}, panicRes.resolved)
	results, failures := (&Scraper{}).queryAll(nilCtx, "TEST-001", "test-001", "", []models.Scraper{&mockScraper{name: "ok", enabled: true, result: &models.ScraperResult{ID: "TEST-001"}}}, time.Now())
	assert.True(t, len(results) == 1 && len(failures) == 0)
}

func TestQuerySingle_ResolverPanicAndURLDispatch(t *testing.T) {
	okRetry := &queryResolverScraper{mockScraper: &mockScraper{name: "retry", result: &models.ScraperResult{ID: "MOV-001", Title: "Retried"}, errFirstCall: true}, resolvedQuery: "MAPPED-001", matched: true}
	assert.Equal(t, "Retried", querySingle(t.Context(), "MOV-001", "", okRetry).result.Title)
	bothFail := &queryResolverScraper{mockScraper: &mockScraper{name: "mf", searchFn: func(_ context.Context, q string) (*models.ScraperResult, error) {
		if q == "MAPPED-001" {
			return nil, models.NewScraperNotFoundError("mf", "not found")
		}
		return nil, errors.New("also not found")
	}}, resolvedQuery: "MAPPED-001", matched: true}
	assert.Contains(t, querySingle(t.Context(), "MOV-001", "", bothFail).failure.Message, "mapped query")
	ctxRetry := &queryResolverScraper{mockScraper: &mockScraper{name: "mapped", searchFn: func(_ context.Context, q string) (*models.ScraperResult, error) {
		if strings.HasPrefix(q, "MAPPED-") {
			return nil, models.NewScraperNotFoundError("mapped", "mapped not found")
		}
		return nil, context.DeadlineExceeded
	}}, resolvedQuery: "MAPPED-TEST-001", matched: true}
	assert.Equal(t, models.ScraperErrorKindUnavailable, querySingle(t.Context(), "TEST-001", "", ctxRetry).failure.Kind)
	assert.Equal(t, "MOV-001", querySingle(t.Context(), "MOV-001", "", &queryResolverScraper{mockScraper: &mockScraper{name: "nm", result: &models.ScraperResult{ID: "MOV-001"}}}).result.ID)

	for _, tc := range []struct {
		err  error
		kind models.ScraperErrorKind
	}{
		{models.NewScraperStatusError("test", 429, "429"), models.ScraperErrorKindRateLimited},
		{models.NewScraperStatusError("test", 403, "403"), models.ScraperErrorKindBlocked},
		{models.NewScraperStatusError("test", 503, "503"), models.ScraperErrorKindUnavailable},
		{&url.Error{Op: "Get", URL: "https://example.com", Err: errors.New("dial")}, models.ScraperErrorKindUnavailable},
	} {
		ms := &queryResolverScraper{mockScraper: &mockScraper{name: "test", err: tc.err}, resolvedQuery: "MAPPED", matched: true}
		assert.True(t, querySingle(t.Context(), "MOV-001", "", ms).failure.Kind == tc.kind && ms.callCount.Load() == 1)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.ErrorIs(t, querySingle(ctx, "MOV-001", "", &mockScraper{name: "c"}).failure, context.Canceled)
	_, err := safeSearch(t.Context(), &mockScraper{name: "p", panicVal: "boom"}, "TEST-001")
	assert.ErrorContains(t, err, "panic")

	newURL := func(res *models.ScraperResult, err error, panicVal any) *urlHandlerScraper {
		return &urlHandlerScraper{mockScraper: &mockScraper{name: "test-scraper", enabled: true, err: errors.New("unimpl")}, canHandle: true, urlResult: res, urlErr: err, urlPanic: panicVal}
	}
	assert.True(t, querySingle(t.Context(), "id", "https://example.com/p", newURL(nil, nil, nil)).failure.Kind == models.ScraperErrorKindUnknown && querySingle(t.Context(), "id", "https://example.com/p", newURL(&models.ScraperResult{Title: "no-id"}, nil, nil)).failure.Kind == models.ScraperErrorKindUnknown)
	statusZero := models.NewScraperStatusError("OtherName", 0, "request failed")
	statusZero.Cause = &url.Error{Op: "Get", URL: "https://example.com/v/abc", Err: errors.New("connection refused")}
	out := querySingle(t.Context(), "IPX-123", "https://example.com/v/abc", newURL(nil, statusZero, nil))
	assert.Equal(t, []any{"test-scraper", models.ScraperErrorKindUnavailable, "OtherName"}, []any{out.failure.Scraper, out.failure.Kind, statusZero.Scraper})
	assert.Contains(t, querySingle(ctx, "id", "https://example.com/p", newURL(nil, context.Canceled, nil)).failure.Message, "cancel")
	assert.NotContains(t, querySingle(t.Context(), "id", "https://example.com/page?token=secret", newURL(nil, nil, "boom at https://example.com/page?token=secret")).failure.Message, "token=secret")
}

func TestResolveScrapeInputAndRedaction(t *testing.T) {
	resolved, _, err := resolveScrapeInput(t.Context(), ScrapeCmd{MovieID: "https://example.com/video/IPX-123"}, newRegistry(&urlHandlerScraper{mockScraper: &mockScraper{name: "ok", enabled: true}, canHandle: true, extractID: "IPX-123"}), &Config{})
	require.True(t, err == nil && resolved.RawInput != "" && resolved.MovieID == "IPX-123")
	got, _, err := resolveScrapeInput(t.Context(), ScrapeCmd{RawInput: "https://example.com/v/123?token=secret"}, newRegistry(&urlHandlerScraper{mockScraper: &mockScraper{name: "fail", enabled: true}, canHandle: true, extractErr: errors.New("extract failed")}), &Config{})
	require.True(t, err == nil && got.MovieID == "https://example.com/v/123" && got.RawInput == "https://example.com/v/123?token=secret" && strings.Contains(got.ParseWarning, "could not be parsed"))

	for _, tc := range [][2]string{
		{"https://example.com/v/123?token=secret#frag", "https://example.com/v/123"}, {"https://example.com/v/123", "https://example.com/v/123"},
		{"https://example.com?token=x", "https://example.com"}, {"IPX-123", "IPX-123"}, {"ABC-?123", "ABC-?123"}, {"", ""},
		{"https://user:pass@example.com/v/123?token=secret", "https://example.com/v/123"}, {"https://user:pass@example.com/v/123", "https://example.com/v/123"},
	} {
		assert.Equal(t, tc[1], RedactURLQuery(tc[0]))
	}
	for _, tc := range [][2]string{
		{"https://cdn.example.com/c.jpg?X-Amz-Signature=a&X-Amz-Credential=b", "https://cdn.example.com/c.jpg"},
		{"https://example.com/v?auth_token=s&session_id=x&token=t&api-key=k&access_key=a&private_key=p&jwt=j&bearer=b&hmac=h&id=1", "https://example.com/v?id=1"},
		{"https://www.javlibrary.com/en/vl_searchbyid.php?keyword=IPX-123", "https://www.javlibrary.com/en/vl_searchbyid.php?keyword=IPX-123"},
		{"://invalid-url", "://invalid-url"},
	} {
		assert.Equal(t, tc[1], RedactSourceURL(tc[0]))
	}
	assert.Equal(t, []string{"GET https://redacted:redacted@example.com/path failed", "timeout", ""}, []string{RedactEmbeddedURLs("GET https://alice:secret@example.com/path?token=xyz#frag failed"), RedactEmbeddedURLs("timeout"), RedactEmbeddedURLs("")})

	const rawURL = "https://example.com/page?token=secret"
	plain := errors.New("unrelated")
	assert.True(t, redactErrorURL(nil, rawURL) == nil && redactErrorURL(plain, rawURL) == plain)
	rDL := redactErrorURL(fmt.Errorf("fetch %s: %w", rawURL, context.DeadlineExceeded), rawURL)
	assert.True(t, !strings.Contains(rDL.Error(), "token=secret") && errors.Is(rDL, context.DeadlineExceeded) && errors.Is(redactErrorURL(fmt.Errorf("fetch %s: %w", rawURL, context.Canceled), rawURL), context.Canceled))
	rSE, ok := models.AsScraperError(redactErrorURL(&models.ScraperError{Scraper: "test", Kind: models.ScraperErrorKindUnknown, Message: "outer " + rawURL, Cause: fmt.Errorf("inner %s", rawURL)}, rawURL))
	require.True(t, ok && !strings.Contains(rSE.Message, "token=secret") && !strings.Contains(rSE.Cause.Error(), "token=secret") && !strings.Contains(redactErrorURL(fmt.Errorf("boom at %s", rawURL), rawURL).Error(), "token=secret"))
}

func TestQueryWithBreaker_PlaceholderSkipAndBoundary(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "20000")
		w.WriteHeader(200)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		pri      []string
		name     string
		wantSkip bool
		wantHits int32
	}{{[]string{"__skip__"}, "r18dev", true, 0}, {[]string{"dmm"}, "libredmm", true, 0}, {[]string{"dmm"}, "dmm", false, 1}, {nil, "r18dev", false, 1}} {
		hits.Store(0)
		var sawSkip bool
		sc := &mockScraper{name: tc.name, enabled: true, searchFn: func(ctx context.Context, id string) (*models.ScraperResult, error) {
			sawSkip = placeholder.ShouldSkipFilter(ctx)
			urls, _ := placeholder.FilterURLs(ctx, resty.New(), []string{srv.URL + "/1.jpg"}, placeholder.Config{Enabled: true, Threshold: 10 * 1024, Hashes: []string{"deadbeef"}})
			return &models.ScraperResult{Source: tc.name, ID: id, Title: "T", ScreenshotURL: urls}, nil
		}}
		out := (&Scraper{cfg: &Config{ScreenshotPriority: tc.pri}}).queryWithBreaker(t.Context(), "DASD-026", "", sc)
		require.True(t, out.result != nil && sawSkip == tc.wantSkip && hits.Load() == tc.wantHits)
	}

	for _, tc := range []struct {
		title   string
		wantErr bool
	}{{"Fixture title", false}, {"", true}} {
		var queries []string
		var ctxs []context.Context
		adapter := &mockScraper{name: "fixture", enabled: true, searchFn: func(ctx context.Context, q string) (*models.ScraperResult, error) {
			ctxs, queries = append(ctxs, ctx), append(queries, q)
			return &models.ScraperResult{Source: "fixture", ID: "QUERY-001", Title: tc.title}, nil
		}}
		agg := aggregator.New(&aggregator.Config{Metadata: &aggregator.MetadataConfig{RequiredFields: []string{"ID", "Title"}}, ScrapersPriority: []string{"fixture"}}, nil, nil, nil)
		repo := &mockMovieRepo{}
		var nilCtx context.Context
		res, err := New(newRegistry(adapter), agg, nil, repo, nil, nil).Scrape(nilCtx, ScrapeCmd{RawInput: " QUERY-001 ", SelectedScrapers: []string{"fixture"}})
		if tc.wantErr {
			require.True(t, res == nil && err.Error() == "required field validation failed: missing required fields: Title")
		} else {
			require.True(t, err == nil && res.FieldSources["title"] == "fixture")
		}
		assert.True(t, len(queries) == 1 && queries[0] == "QUERY-001" && ctxs[0] != nil && len(repo.writes) == 0)
	}
}
