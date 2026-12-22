package dmm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractRemasterCandidates_SeparatorPinnedTSeries(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(
		`<html><body><a href="/mono/dvd/-/detail/=/cid=t28123h/">hit</a></body></html>`))
	require.NoError(t, err)

	cands := extractRemasterContentIDCandidates(doc, "t", "h", "")
	require.Len(t, cands, 1, "t28123h matches a separator-pinned T-28123-HD query")
	assert.Equal(t, "t28123h", cands[0].contentID)

	cands = extractRemasterContentIDCandidates(doc, "t28", "h", "")
	assert.Empty(t, cands, "the prefix-free five-digit reading belongs to series t, not t28")

	doc2, err := goquery.NewDocumentFromReader(strings.NewReader(
		`<html><body><a href="/mono/dvd/-/detail/=/cid=9t28123h/">hit</a></body></html>`))
	require.NoError(t, err)
	cands = extractRemasterContentIDCandidates(doc2, "t28", "h", "")
	require.Len(t, cands, 1, "the catalog-prefixed cid is the T28 series")

	assert.True(t, cachedRemasterIdentityMatches("x", "t28123h", "h", "t", "", false))
	assert.False(t, cachedRemasterIdentityMatches("x", "t28123h", "h", "t28", "", false))
	assert.True(t, cachedRemasterIdentityMatches("x", "9t28123h", "h", "t28", "", false))
	assert.False(t, remasterid.AnchoredCIDSeriesMatches("t28123", "t"), "marker-free cids never match a series")
}

// Wait failure in the variation loop surfaces as a wrapped error.
func TestRemaster_RateLimitWaitFailure(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.rateLimiter = ratelimit.NewLimiter(time.Hour)
	s.client.SetTransport(statusTransport(200))
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.ResolveContentIDCtx(ctx, "RCT-156H")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate limit wait failed")
}

// Wait failure during verification breaks the URL loop.
func TestRemaster_VerifyRateLimitWaitFailure(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.rateLimiter = ratelimit.NewLimiter(time.Hour)
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, err := s.verifyCandidateDisplayID(ctx, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, displayUnverifiable, st)
}

// hrefs whose cid/id params don't match the extraction regex produce no raw cid.
func TestExtractRemaster_RawEmptySkipped(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>` +
		`<a href="/mono/dvd/-/detail/=/cid=/">empty cid</a>` +
		`<a href="https://video.dmm.co.jp/av/content/?id=">empty id</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=1rct00156h/">wanted</a>` +
		`</body></html>`))
	require.NoError(t, err)
	cands := extractRemasterContentIDCandidates(doc, "rct", "h", "")
	require.Len(t, cands, 1)
	assert.Equal(t, "1rct00156h", cands[0].contentID)
}

func TestRemasterSearchSpellings_NilForUnparseable(t *testing.T) {
	assert.Nil(t, remasterSearchSpellings("plainword"))
	assert.Nil(t, remasterSearchSpellings(""))
}

func TestExtractRemasterContentIDCandidates_Forms(t *testing.T) {
	assert.Empty(t, extractRemasterContentIDCandidates(nil, "rct", "h", ""))

	doc, derr := goquery.NewDocumentFromReader(strings.NewReader(`<html><body>` +
		`<a>no href</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=1rct00156h/">wanted</a>` +
		`<a href="https://video.dmm.co.jp/av/content/?id=1rct00156h">video form</a>` +
		`<a href="https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/">full url form</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=1ipx00535h/">wrong series</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=1rct00156/">base no marker</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=ab12zz/">malformed</a>` +
		`<a href="/digital/videoa/-/detail/=/cid=x/">no regex match</a>` +
		`</body></html>`))
	require.NoError(t, derr)
	cands := extractRemasterContentIDCandidates(doc, "rct", "h", "")
	require.Len(t, cands, 3)
	for _, c := range cands {
		assert.Equal(t, "1rct00156h", c.contentID)
	}
}

func TestResolveRemaster_QueryErrorPaths(t *testing.T) {
	t.Run("transport error", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(newErrorTransport(errors.New("boom")))
		_, err := s.ResolveContentIDCtx(context.Background(), "RCT-156H")
		require.Error(t, err)
	})

	t.Run("403 status", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(statusTransport(403))
		_, err := s.ResolveContentIDCtx(context.Background(), "RCT-156H")
		require.Error(t, err)
	})

	t.Run("500 status", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(statusTransport(500))
		_, err := s.ResolveContentIDCtx(context.Background(), "RCT-156H")
		require.Error(t, err)
	})

	t.Run("canceled ctx", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(statusTransport(200))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.ResolveContentIDCtx(ctx, "RCT-156H")
		require.Error(t, err)
	})
}

// The markerless resolution path surfaces search failures the same way the
// marker path does: a failed rate-limit wait, geo-block status codes and
// non-200 search responses all wrap into resolution errors.
func TestResolveContentID_MarkerlessQueryErrorPaths(t *testing.T) {
	t.Run("rate limit wait failure", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.rateLimiter = ratelimit.NewLimiter(time.Hour)
		require.NoError(t, s.rateLimiter.Wait(context.Background()))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.ResolveContentIDCtx(ctx, "IPX-535")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rate limit wait failed")
	})

	t.Run("403 status", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(statusTransport(403))
		_, err := s.ResolveContentIDCtx(context.Background(), "IPX-535")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "access blocked")
	})

	t.Run("500 status", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(statusTransport(500))
		_, err := s.ResolveContentIDCtx(context.Background(), "IPX-535")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "status code 500")
	})
}

// A context cancelled before the URL finder's search loop surfaces as a
// wrapped cancellation error: the raw-cid bypass needs no HTTP for
// resolution, so the failed rate-limit wait is the first cancellation the
// finder observes.
func TestGetURL_SearchCancelledMidLoop(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.rateLimiter = ratelimit.NewLimiter(time.Hour)
	require.NoError(t, s.rateLimiter.Wait(context.Background()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) { return 404, "" }})

	_, err := s.GetURL(ctx, "118ipx00535")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func statusTransport(status int) http.RoundTripper {
	return newStatusTransport(status)
}

func TestVerifyCandidateDisplayID_EdgeInputs(t *testing.T) {
	s, _ := newRemasterTestScraper(t)

	st, err := s.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"", "https://example.com/x"})
	require.NoError(t, err)
	assert.Equal(t, displayUnverifiable, st)

	s2, _ := newRemasterTestScraper(t)
	s2.client.SetTransport(newErrorTransport(errors.New("boom")))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, err = s2.verifyCandidateDisplayID(ctx, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, displayUnverifiable, st)

	s3, _ := newRemasterTestScraper(t)
	s3.client.SetTransport(newErrorTransport(errors.New("boom")))
	st, err = s3.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	require.NoError(t, err)
	assert.Equal(t, displayUnverifiable, st)

	s4, _ := newRemasterTestScraper(t)
	s4.client.SetTransport(statusTransport(404))
	st, err = s4.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	require.NoError(t, err)
	assert.Equal(t, displayUnverifiable, st)
}

func TestRemasterVerifyCatalogSuffixIdentity(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		return 200, `<table><tr><td>品番：</td><td>IPX-535Z-HD</td></tr></table>`
	}})
	st, err := s.verifyCandidateDisplayID(context.Background(), "ipx535zh", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1ipx00535zh/"})
	require.NoError(t, err)
	assert.Equal(t, displayVerified, st)

	s2, _ := newRemasterTestScraper(t)
	s2.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		return 200, `<table><tr><td>品番：</td><td>IPX-535-HD</td></tr></table>`
	}})
	st, err = s2.verifyCandidateDisplayID(context.Background(), "ipx535zh", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1ipx00535h/"})
	require.NoError(t, err)
	assert.Equal(t, displayRejected, st)
}

type cancelTransport struct {
	cancel context.CancelFunc
}

func (t *cancelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.cancel()
	return nil, context.Canceled
}

func TestRemasterVerifyCancellation(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	stubDMMCanceledRequest(t, s, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st, err := s.verifyCandidateDisplayID(ctx, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, displayUnverifiable, st)

	ctx2, cancel2 := context.WithCancel(context.Background())
	s2, _ := newRemasterTestScraper(t)
	s2.useBrowser = true
	s2.browserFetch = func(ctx context.Context, u string) (pageSnapshot, error) {
		cancel2()
		return pageSnapshot{}, context.Canceled
	}
	st, err = s2.verifyCandidateDisplayID(ctx2, "rct156h", []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, displayUnverifiable, st)

	ctx3, cancel3 := context.WithCancel(context.Background())
	s3, _ := newRemasterTestScraper(t)
	s3.client.SetTransport(&cancelTransport{cancel: cancel3})
	st, err = s3.verifyCandidateDisplayID(ctx3, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, displayUnverifiable, st)
}

func TestRemasterResolveCancellationPropagates(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	ctx, cancel := context.WithCancel(context.Background())
	s.client.SetTransport(&cancelAfterSearchTransport{cancel: cancel})
	_, err := s.ResolveContentIDCtx(ctx, "RCT-156H")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

type cancelAfterSearchTransport struct {
	cancel context.CancelFunc
}

func (t *cancelAfterSearchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.String(), "/search/=") {
		h := make(http.Header)
		h.Set("Content-Type", "text/html")
		body := `<a href="/mono/dvd/-/detail/=/cid=1rct00156h/">R</a>` +
			`<a href="/mono/dvd/-/detail/=/cid=1rct00156v/">V</a>` +
			`<a href="/mono/dvd/-/detail/=/cid=1rct00156uh/">U</a>` +
			`<a href="/mono/dvd/-/detail/=/cid=1rct00156eh/">E</a>`
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	t.cancel()
	return nil, context.Canceled
}

// A cached AI mapping whose page publishes no 品番 can no longer be verified
// in-flow (AI cid numbers diverge from display numbers), so the
// canonical-spelling fill is withheld: the mapping is invalidated and the
// query re-resolves through the verified resolver. When the resolver cannot
// verify the release either, the search misses honestly instead of
// publishing the unverified page's metadata under the query's identity.
func TestSearchCachedAIWithoutPageIdentityMissesHonestly(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.cacheContentID(context.Background(), "DV-818AI", "dv00899ai")
	rt := &remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "cid=dv00899ai"):
			return 200, "<html><body><h1 id=\"title\" class=\"item\">AI Remaster</h1></body></html>"
		}
		return 404, ""
	}}
	s.client.SetTransport(rt)

	res, err := s.Search(context.Background(), "DV-818AI")
	require.Error(t, err, "an unverifiable cached mapping must not publish the query identity")
	assert.Nil(t, res)
	assert.Positive(t, rt.searchN, "the mapping was invalidated and resolution re-ran")
}

// A freshly resolved AI query whose fetched page publishes no 品番 keeps the
// canonical-spelling fill: the resolver verified the query's release
// against a product-page 品番 earlier in the same call, so the identity-less
// page's metadata may be labeled with the query's canonical spelling. The
// monthly page carries the 品番 the resolver verifies; the URL finder then
// selects the digital page, which publishes none.
func TestSearchFreshResolutionFillsEmptyPageID(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "searchstr=dv00818ai/"):
			// The resolver's spelling finds the monthly product page.
			return 200, `<html><body><a href="/monthly/premium/-/detail/=/cid=dv00899ai/">remaster</a></body></html>`
		case strings.Contains(u, "searchstr=dv00899ai/"):
			// The URL finder's content-id spelling finds the digital page.
			return 200, `<html><body><a href="/digital/videoa/-/detail/=/cid=dv00899ai/">remaster</a></body></html>`
		case strings.Contains(u, "/monthly/"):
			return 200, `<html><body><h1 id="title" class="item">AI Remaster</h1>` +
				`<table><tr><td>品番：</td><td>DV-818-AI</td></tr></table></body></html>`
		case strings.Contains(u, "/digital/"):
			return 200, `<html><body><h1 id="title" class="item">AI Remaster (digital)</h1></body></html>`
		case strings.Contains(u, "/search/="):
			return 200, `<html><body></body></html>`
		}
		return 404, ""
	}})

	res, err := s.Search(context.Background(), "DV-818AI")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "dv00899ai", res.ContentID)
	assert.Equal(t, "DV-818AI", res.ID, "this-call verification gates the canonical query fill")
	assert.Equal(t, "AI Remaster (digital)", res.Title, "the metadata comes from the fetched digital page")
}

// rawCIDSearchServer serves the URL finder's search page with the given
// product cid and the product page with the given 品番 row (empty pinzan
// omits it).
func rawCIDSearchServer(cid, pinzan string) *remasterRoundTripper {
	page := `<html><body><h1 id="title" class="item">Remaster</h1></body></html>`
	if pinzan != "" {
		page = `<html><body><h1 id="title" class="item">Remaster</h1>` +
			`<table><tr><td>品番：</td><td>` + pinzan + `</td></tr></table></body></html>`
	}
	return &remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "/search/="):
			return 200, `<html><body><a href="/digital/videoa/-/detail/=/cid=` + cid + `/">remaster</a></body></html>`
		case strings.Contains(u, "cid="+cid):
			return 200, page
		}
		return 404, ""
	}}
}

// The same conflict from an unpadded raw AI query whose resolved URL cid is
// padded: the padding-normalized echo binds the release, and the conflict
// verdict is number-free either way.
func TestSearchRawAICIDUnpaddedQueryConflictingPageRejected(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.client.SetTransport(rawCIDSearchServer("1rct00156ai", "RCT-157"))

	res, err := s.Search(context.Background(), "1rct156ai")
	require.Error(t, err, "the unpadded raw AI query's page names the base release and must miss honestly")
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "different release")
}

// The raw-cid gate itself: pageDisplayIdentityForCID's conflict verdicts for
// the marker-bearing cid the URL carries, skipped for markerless and absent
// cids.
func TestRawRemasterCIDPageConflict(t *testing.T) {
	page := func(display string) *goquery.Document {
		t.Helper()
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(
			"<html><body><table><tr><td>品番：</td><td>" + display + "</td></tr></table></body></html>"))
		require.NoError(t, err)
		return doc
	}
	rctURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/"
	dvAIURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=dv00899ai/"
	for _, tc := range []struct {
		name string
		doc  *goquery.Document
		url  string
		want bool
	}{
		{"wrong number conflicts", page("RCT-157-HD"), rctURL, true},
		{"matching number passes", page("RCT-156-HD"), rctURL, false},
		{"markerless row conflicts", page("RCT-157"), rctURL, true},
		{"foreign series conflicts", page("ABC-156-HD"), rctURL, true},
		{"no pinzan row passes", page("???"), rctURL, false},
		{"nil document passes", nil, rctURL, false},
		{"ai cid adopts a same-series number", page("DV-819-AI"), dvAIURL, false},
		{"ai cid foreign series conflicts", page("ABC-999-AI"), dvAIURL, true},
		{"ai cid markerless row conflicts", page("RCT-157"), dvAIURL, true},
		{"ai cid marker swap conflicts", page("RCT-157-HD"), dvAIURL, true},
		{"markerless cid is never gated", page("RCT-157-HD"), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156/", false},
		{"cid-less URL passes", page("RCT-157-HD"), "https://www.dmm.co.jp/digital/videoa/-/list/=/article=keyword/", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, rawRemasterCIDPageConflict(tc.doc, tc.url))
		})
	}
}

func TestExtractIdentifiers_RawMarkerFold(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	for _, tc := range []struct {
		cid, wantID string
	}{
		{"1rct00156hd", "RCT-156H"},
		{"1ipx00535zhd", "IPX-535ZH"},
		{"1dv00818ai", ""},
		{"1ipx00535", "IPX-535"},
		// The literal CID keeps padding; the T28 display number does not.
		{"1t28000123hd", "T28-123H"},
	} {
		res := &models.ScraperResult{}
		s.extractIdentifiers(res, nil, "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid="+tc.cid+"/", true)
		assert.Equal(t, tc.cid, res.ContentID, tc.cid)
		assert.Equal(t, tc.wantID, res.ID, tc.cid)
	}
}

func TestRemasterBrowserCandidateVerification(t *testing.T) {
	for _, tc := range []struct {
		name, display string
		fail          bool
		want          displayStatus
	}{
		{"matching", "RCT-156-HD", false, displayVerified},
		{"conflicting", "RCT-999-HD", false, displayRejected},
		{"missing", "", false, displayUnverifiable},
		{"fetch_error", "", true, displayUnverifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newRemasterTestScraper(t)
			s.useBrowser = true
			calls := 0
			s.browserFetch = func(ctx context.Context, u string) (pageSnapshot, error) {
				calls++
				assert.Equal(t, "https://video.dmm.co.jp/av/content/?id=1rct00156h", u)
				if tc.fail {
					return pageSnapshot{}, errors.New("browser unavailable")
				}
				return pageSnapshot{HTML: `<table><tr><td>品番：</td><td>` + tc.display + `</td></tr></table>`, URL: u}, nil
			}
			got, err := s.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, 1, calls)
		})
	}
}

func doc2(t *testing.T, display string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(
		"<html><table><tr><td>品番：</td><td>" + display + "</td></tr></table></html>"))
	assert.NoError(t, err)
	return doc
}

type remasterRoundTripper struct {
	serve   func(url string) (int, string)
	hits    []string
	detailN int
	searchN int
}

func (rt *remasterRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	rt.hits = append(rt.hits, u)
	if strings.Contains(u, "/search/=") {
		rt.searchN++
	}
	if strings.Contains(u, "/detail/=") {
		rt.detailN++
	}
	status, body := rt.serve(u)
	h := make(http.Header)
	h.Set("Content-Type", "text/html")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func newRemasterTestScraper(t *testing.T) (*scraper, *database.ContentIDMappingRepository) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := database.NewContentIDMappingRepository(db)
	settings := createTestSettings(true, nil)
	s := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})
	return s, repo
}

func TestBindResolvedCID(t *testing.T) {
	cases := []struct {
		urlCID   string
		resolved string
		want     bool
	}{
		{"1rct00156h", "1rct00156h", true},
		{"rct00156h", "1rct00156h", true},
		{"1rct00156hr", "1rct00156h", true},
		{"1rct00156hd", "1rct00156h", false},
		{"1rct00156", "1rct00156h", false},
		{"2rct00156h", "1rct00156h", true},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, bindResolvedCID(tc.urlCID, tc.resolved, false), "%s vs %s", tc.urlCID, tc.resolved)
	}
}

func TestResolveRemasterContentID_AmbiguityUnverifiable(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	rt := &remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "/search/="):
			return 200, `<html><body><a href="/mono/dvd/-/detail/=/cid=dv00899ai/">A</a><a href="/mono/dvd/-/detail/=/cid=dv00123ai/">B</a></body></html>`
		case strings.Contains(u, "/detail/="):
			return 200, `<html><body><table><tr><td>商品番号：</td><td>dv00899ai</td></tr></table></body></html>`
		}
		return 404, ""
	}}
	s.client.SetTransport(rt)

	_, err := s.ResolveContentIDCtx(context.Background(), "DV-818AI")
	require.Error(t, err)
}

func TestResolveContentID_BaseQueryShortestWins_Preserved(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	rt := &remasterRoundTripper{serve: func(u string) (int, string) {
		if strings.Contains(u, "/search/=") {
			return 200, `<html><body>` +
				`<a href="/digital/videoa/-/detail/=/cid=1rct00156h/">remaster</a>` +
				`<a href="/digital/videoa/-/detail/=/cid=1rct00156/">base</a>` +
				`</body></html>`
		}
		return 404, ""
	}}
	s.client.SetTransport(rt)

	cid, err := s.ResolveContentIDCtx(context.Background(), "RCT-156")
	require.NoError(t, err)
	assert.Equal(t, "rct00156", cid, "base query keeps shortest-candidate selection")
}

func TestRemasterVerificationDeduplicatesURLs(t *testing.T) {
	for _, browser := range []bool{false, true} {
		t.Run(map[bool]string{false: "http", true: "browser"}[browser], func(t *testing.T) {
			s, _ := newRemasterTestScraper(t)
			s.useBrowser = browser
			hits := map[string]int{}
			urls := []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/", "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/"}
			if browser {
				urls = []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"}
			}
			page := `<table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table>`
			s.browserFetch = func(ctx context.Context, u string) (pageSnapshot, error) {
				hits[u]++
				return pageSnapshot{HTML: page, URL: u}, nil
			}
			s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
				if strings.Contains(u, "/search/=") {
					html := ""
					for _, url := range urls {
						html += `<a href="` + url + `">Product</a><a href="` + url + `">Duplicate</a>`
					}
					return 200, html
				}
				hits[u]++
				return 200, page
			}})
			cid, err := s.ResolveContentID("RCT-156H")
			require.NoError(t, err)
			assert.Equal(t, "1rct00156h", cid)
			for _, url := range urls {
				assert.Equal(t, 1, hits[url], url)
			}
		})
	}
}
