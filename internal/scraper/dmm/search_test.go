package dmm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newDMMSearchContainmentScraper(t *testing.T, repo models.ContentIDMappingRepositoryInterface) *scraper {
	t.Helper()
	var settings models.ScraperSettings
	require.NoError(t, json.Unmarshal([]byte(`{"enabled":true,"rate_limit":1,"timeout":5,"retry_count":0,"use_browser":false,"scrape_actress":false}`), &settings))
	s := newScraper(&settings, nil, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
	require.Equal(t, 1, s.Config().RateLimit)
	require.Zero(t, s.client.RetryCount)
	return s
}

func newDMMCachedSearchContainmentScraper(t *testing.T) (*scraper, func()) {
	t.Helper()
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "SSIS-200", ContentID: "ssis00200", Source: "dmm"}))
	before, err := repo.FindBySearchID(context.Background(), "SSIS-200")
	require.NoError(t, err)
	return newDMMSearchContainmentScraper(t, repo), func() {
		after, err := repo.FindBySearchID(context.Background(), "SSIS-200")
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
}

func dmmDirectProbeURLs() []string {
	return []string{
		"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00200/",
		"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ssis00200/",
		"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00200/",
		"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ssis00200/",
		"https://video.dmm.co.jp/av/content/?id=ssis00200",
		"https://video.dmm.co.jp/amateur/content/?id=ssis00200",
		"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=1ssis00200r/",
		"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=2ssis00200r/",
		"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=4ssis00200r/",
		"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=5ssis00200r/",
	}
}

type dmmDirectProbeBody struct {
	io.ReadCloser
	reads, closes atomic.Int64
	closeErr      error
}

func (b *dmmDirectProbeBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	return b.ReadCloser.Read(p)
}

func (b *dmmDirectProbeBody) Close() error {
	b.closes.Add(1)
	err := b.ReadCloser.Close()
	if b.closeErr != nil {
		return b.closeErr
	}
	return err
}

func TestParseHTMLNewSiteAndRatings(t *testing.T) {
	html := `<html><head><meta property="og:title" content="Test New Site Title"><meta property="og:description" content="Desc"><meta property="og:image" content="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg"><script type="application/ld+json">{"@type":"VideoObject","name":"Test Video","description":"JSON-LD description","aggregateRating":{"ratingValue":4.5,"ratingCount":200}}</script></head><body><h1>Test New Site Title</h1><table><tr><th>メーカー</th><td><a href="/maker/1">New Studio</a></td></tr><tr><th>シリーズ</th><td><a href="/series/1">New Series</a></td></tr></table><img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-1.jpg"/><img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-2.jpg"/><img src="https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg"/></body></html>`
	settings := createTestSettings(true, nil)
	settings.ScrapeActress = ptrBool(true)
	sc := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(true, false))
	stubDMMMetadataRequests(t, sc)
	res, err := sc.parseHTML(context.Background(), boundaryDocument(t, html), "https://video.dmm.co.jp/av/content/?id=ipx00535")
	require.NoError(t, err)
	assert.Equal(t, "dmm", res.Source)
	assert.Equal(t, "Test New Site Title", res.Title)
	assert.NotEmpty(t, res.Description)
	assert.Equal(t, "New Studio", res.Maker)
	assert.Equal(t, "New Series", res.Series)
	require.NotNil(t, res.Rating)
	assert.Equal(t, 9.0, res.Rating.Score)
	assert.Equal(t, 200, res.Rating.Votes)
	assert.Contains(t, res.CoverURL, "pl.jpg")
	assert.Len(t, res.ScreenshotURL, 2)

	for _, tc := range []struct {
		html      string
		expectNil bool
		score     float64
		votes     int
	}{
		{`<strong>Four点</strong><p class="d-review__evaluates">評価数: <strong>50</strong></p>`, false, 8.0, 50},
		{`<strong>4.5点</strong><p class="d-review__evaluates">評価数: <strong>100</strong></p>`, false, 9.0, 100},
		{`<div class="dcd-review__points"><p class="dcd-review__average">平均評価<strong>4.5</strong></p><p class="dcd-review__evaluates">総評価数<strong>2</strong>（1件のコメント）</p></div>`, false, 9.0, 2},
		{`<p class="dcd-review__average">平均評価<strong>4.5</strong></p><p class="dcd-review__evaluates">評価数: <strong>100</strong></p>`, false, 9.0, 100},
		{`<body>No rating</body>`, true, 0, 0},
	} {
		r := sc.extractRating(boundaryDocument(t, tc.html), false)
		if tc.expectNil {
			assert.Nil(t, r)
		} else {
			require.NotNil(t, r)
			assert.Equal(t, tc.score, r.Score)
			assert.Equal(t, tc.votes, r.Votes)
		}
	}
}

func TestCandidateURLsAndMiscHelpers(t *testing.T) {
	for _, tc := range []struct {
		href, cid     string
		browser, want bool
	}{
		{"https://www.dmm.co.jp/rental/-/detail/=/cid=mdb087/", "mdb087", false, true},
		{"https://www.dmm.co.jp/rental/-/search/=/searchstr=mdb087/", "mdb087", false, false},
		{"https://video.dmm.co.jp/av/content/?id=mdb087", "mdb087", false, false},
		{"https://video.dmm.co.jp/av/content/?id=mdb087", "mdb087", true, true},
		{"https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/", "61mdb087", false, true},
		{"javascript:void(0)", "test001", false, false},
		{"mailto:test@example.com", "test001", false, false},
	} {
		settings := createTestSettings(true, nil)
		settings.UseBrowser = tc.browser
		sc := newScraper(&settings, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, tc.browser))
		cands := sc.extractCandidateURLs(boundaryDocument(t, `<a href="`+tc.href+`">x</a>`), tc.cid)
		assert.Equal(t, tc.want, len(cands) > 0, tc.href)
	}

	s := &scraper{settings: models.ScraperSettings{Enabled: true}}
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=test001/", true},
		{"https://video.dmm.co.jp/av/content/?id=test001", true},
		{"https://www.dmm.com/digital/videoa/-/detail/=/cid=test001/", true},
		{"https://pics.dmm.co.jp/images/test.jpg", false},
		{"https://awsimgsrc.dmm.co.jp/images/test.jpg", false},
		{"https://example.com/test", false},
		{"://bad-url", false},
	} {
		assert.Equal(t, tc.want, s.CanHandleURL(tc.url), tc.url)
	}
	id, err := s.ExtractIDFromURL("https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
	require.NoError(t, err)
	assert.Equal(t, "ipx00535", id)
	id, err = s.ExtractIDFromURL("https://video.dmm.co.jp/av/content/?id=ipx00535")
	require.NoError(t, err)
	assert.Equal(t, "ipx00535", id)
	_, err = s.ExtractIDFromURL("https://example.com/no-cid-here")
	require.Error(t, err)
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"dmm.co.jp", true}, {"pics.dmm.co.jp", true}, {"dmm.com", true}, {"libredmm.com", false}, {"", false}, {"example.com", false},
	} {
		_, _, ok := s.ResolveDownloadProxyForHost(tc.host)
		assert.Equal(t, tc.want, ok, tc.host)
	}
	assert.Equal(t, "https://pics.dmm.co.jp/test.jpg", extractBackgroundImageURL(`background-image: url("https://pics.dmm.co.jp/test.jpg");`))
	assert.Equal(t, "//pics.dmm.co.jp/test.jpg", extractBackgroundImageURL(`background-image: url(//pics.dmm.co.jp/test.jpg);`))
	assert.Equal(t, "", extractBackgroundImageURL("no background-image here"))
	assert.Equal(t, "", extractBackgroundImageURL(""))
	for _, tc := range []struct{ in, want string }{
		{"きゃ", "kya"}, {"しゅ", "syu"}, {"ちょ", "tyo"}, {"にゅ", "nyu"}, {"ひょ", "hyo"}, {"みゃ", "mya"}, {"りゅ", "ryu"}, {"って", "tte"}, {"abc", "abc"}, {"", ""},
	} {
		assert.Equal(t, tc.want, hiraganaToRomaji(tc.in))
	}
	assert.NotEmpty(t, s.extractDirector(boundaryDocument(t, `<a href="?director=123">Director Name</a>`)))
	assert.Empty(t, extractContentIDCandidates(nil, []string{"test"}))
	assert.Equal(t, "ABP-000", normalizeID("abp00000"))
	assert.Equal(t, "oreco183", normalizeContentID("oreco183"))
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc123/", 350},
		{"https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=abc123/", 300},
		{"https://www.dmm.co.jp/digital/videoc/-/detail/=/cid=abc123/", 300},
		{"https://video.dmm.co.jp/amateur/content/abc123/", 250},
		{"https://video.dmm.co.jp/av/content/?id=abc123", 200},
		{"https://www.dmm.co.jp/monthly/premium/-/detail/=/cid=abc123/", 150},
		{"https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=abc123/", 100},
		{"https://www.dmm.co.jp/rental/ppr/-/detail/=/cid=abc123/", 0},
		{"https://www.dmm.co.jp/unknown/path/", 0},
	} {
		assert.Equal(t, tc.want, urlPriority(tc.url), tc.url)
	}
	disabled := newScraper(&models.ScraperSettings{Enabled: false}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))
	assert.False(t, disabled.IsEnabled())
	assert.NoError(t, newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{}).Close())
	_, err = newScraper(&models.ScraperSettings{Enabled: true}, nil, models.FlareSolverrConfig{}, dmmOptions{}).ScrapeURL(context.Background(), "https://example.com/not-handled")
	require.Error(t, err)
	_, err = newScraper(&models.ScraperSettings{Enabled: true}, testGlobalProxy, testGlobalFlareSolverr, createTestDMMOptions(false, false)).GetURL(context.Background(), "ipx-535")
	assert.ErrorContains(t, err, "movie not found on DMM")

	for _, tc := range []struct{ id, url, want string }{
		{"", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/", "RCT-00156H"},
		{"", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=dv00899ai/", ""},
		{"", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abp1234/", ""},
		{"", "https://www.dmm.co.jp/digital/videoa/-/list/=/sort=rank/", ""},
		{"DV-818AI", "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/", "DV-818AI"},
	} {
		res := &models.ScraperResult{ID: tc.id}
		fillMarkerIDFromURL(res, tc.url)
		assert.Equal(t, tc.want, res.ID)
	}
	fillMarkerIDFromURL(nil, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")

	doc := boundaryDocument(t, `<a class="fn-sampleVideoBtn" onclick="video_url: 'https://media.example/legacy.mp4'"></a><video><source src="https://media.example/streaming.mp4"></video>`)
	assert.Equal(t, "https://media.example/legacy.mp4", (&scraper{}).extractTrailerURL(doc, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc001/"))
	assert.Equal(t, "https://media.example/streaming.mp4", (&scraper{}).extractTrailerURL(doc, "https://video.dmm.co.jp/av/content/?id=abc001"))
	assert.Empty(t, (&scraper{}).extractTrailerURL(boundaryDocument(t, `<p>No trailer</p>`), "https://video.dmm.co.jp/av/content/?id=abc001"))
}

func TestScrapeURLStatusesAndStreamingContract(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusBadGateway, ""},
		{http.StatusNotFound, "not found"},
		{http.StatusTooManyRequests, ""},
		{http.StatusUnavailableForLegalReasons, "geo-restriction"},
		{http.StatusFound, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
		s := &scraper{enabled: true, rateLimiter: ratelimit.NewLimiter(0), client: resty.New().SetTransport(&dmmTestTransport{server: srv}), settings: models.ScraperSettings{Enabled: true}}
		_, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/")
		srv.Close()
		require.Error(t, err)
		if tc.want != "" {
			assert.Contains(t, err.Error(), tc.want)
		}
	}

	sBrowser := &scraper{enabled: true, rateLimiter: ratelimit.NewLimiter(0), client: resty.New(), settings: models.ScraperSettings{Enabled: true}, useBrowser: true, browserConfig: models.BrowserConfig{Enabled: true, Timeout: 1}}
	stubDMMBrowser(t, sBrowser, "https://video.dmm.co.jp/av/content/?id=test001/", "", errors.New("fixture browser failed"))
	_, err := sBrowser.ScrapeURL(context.Background(), "https://video.dmm.co.jp/av/content/?id=test001/")
	require.Error(t, err)

	const sourceURL = "https://video.dmm.co.jp/av/content/?id=abc00123"
	for _, tc := range []struct {
		name, metadata, title, description, maker string
		structured                                bool
	}{
		{"structured wins", `<script type="application/ld+json">{"@type":"Product","name":"Structured title","description":"Structured description","brand":{"name":"Structured maker"},"image":"https://fixtures.invalid/structured.jpg","subjectOf":{"uploadDate":"2025-02-03","genre":["Drama","Documentary"],"contentUrl":"https://fixtures.invalid/trailer.mp4"},"aggregateRating":{"ratingValue":4.25,"ratingCount":17}}</script>`, "Structured title", "Structured description", "Structured maker", true},
		{"HTML fallback", ``, "HTML title", "HTML description", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestDMMScraper(t)
			body := `<html><head><meta property="og:title" content="Meta title"><meta property="og:description" content="HTML description"><meta property="og:image" content="https://fixtures.invalid/html.jpg">` + tc.metadata + `</head><body><h1>HTML title</h1></body></html>`
			var reqs []string
			s.client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				reqs = append(reqs, r.Method+" "+r.URL.String())
				return dmmFixtureResponse(r, 200, body), nil
			}))
			res, err := s.ScrapeURL(context.Background(), sourceURL)
			require.NoError(t, err)
			require.Equal(t, []string{"GET " + sourceURL}, reqs)
			require.Equal(t, "ABC-123", res.ID)
			require.Equal(t, tc.title, res.Title)
			require.Equal(t, tc.description, res.Description)
			require.Equal(t, tc.maker, res.Maker)
			require.Equal(t, res.CoverURL, res.PosterURL)
			require.True(t, res.ShouldCropPoster)
			if tc.structured {
				require.Equal(t, "https://fixtures.invalid/structured.jpg", res.CoverURL)
				require.Equal(t, "https://fixtures.invalid/trailer.mp4", res.TrailerURL)
				require.Equal(t, []string{"Drama", "Documentary"}, res.Genres)
				require.Equal(t, 8.5, res.Rating.Score)
				require.Equal(t, 17, res.Rating.Votes)
			} else {
				require.Equal(t, "https://fixtures.invalid/html.jpg", res.CoverURL)
				require.Empty(t, res.TrailerURL)
				require.Nil(t, res.ReleaseDate)
				require.Nil(t, res.Rating)
			}
		})
	}
}

func TestSearchAndGetURLFlows(t *testing.T) {
	t.Run("detail status error", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "IPX-777", ContentID: "ipx00777", Source: "dmm"}))
		sc := newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
		sc.client.SetTransport(&dmmSearchSuccessRoundTripper{responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("ipx777"):    {200, `<a href="/digital/videoa/-/detail/=/cid=ipx00777/">IPX-777</a>`},
			digitalURLFor("ipx00777"): {502, "bad gateway"},
		}})
		res, err := sc.Search(context.Background(), "IPX-777")
		require.Error(t, err)
		assert.Nil(t, res)
		se, ok := models.AsScraperError(err)
		require.True(t, ok && se.StatusCode == http.StatusBadGateway)
	})

	t.Run("prefers search over direct URL", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "MDB-087", ContentID: "61mdb087", Source: "dmm"}))
		sc := newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
		searchPage := `<a href="/monthly/standard/-/detail/=/cid=61mdb087/">Monthly</a>`
		monthlyPage := `<html><body><h1 id="title" class="item">MDB-087 Monthly Result</h1><div class="mg-b20 lh4"><p class="mg-b20">Found through search.</p></div><table><tr><td>Release: 2024/04/05</td></tr><tr><td>Runtime: 140 minutes</td></tr></table><a href="?maker=456">Monthly Maker</a></body></html>`
		sc.client.SetTransport(&dmmSearchSuccessRoundTripper{responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("mdb087"):   {200, searchPage},
			searchURLFor("61mdb087"): {200, searchPage},
			"https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/": {200, monthlyPage},
		}})
		u, err := sc.GetURL(context.Background(), "MDB-087")
		require.NoError(t, err)
		assert.Equal(t, "https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/", u)
		res, err := sc.Search(context.Background(), "MDB-087")
		require.NoError(t, err)
		assert.Equal(t, "MDB-087 Monthly Result", res.Title)
		assert.Equal(t, "Monthly Maker", res.Maker)
		assert.Equal(t, "Found through search.", res.Description)
	})

	t.Run("search errors and browser video fetch error", func(t *testing.T) {
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "SRF-001", ContentID: "srf00001", Source: "dmm"}))
		sc := newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
		sc.client.SetTransport(newErrorTransport(errors.New("connection refused")))
		_, err := sc.GetURL(context.Background(), "SRF-001")
		require.ErrorContains(t, err, "connection refused")

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "RLNF-001", ContentID: "rlnf00001", Source: "dmm"}))
		sc.client.SetTransport(&dmmSearchSuccessRoundTripper{responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("rlnf00001"): {200, `<a href="/digital/videoa/-/detail/=/cid=rlnf00001/">RLNF-001</a>`},
			searchURLFor("rlnf-001"):  {200, `<a href="/digital/videoa/-/detail/=/cid=rlnf00001/">RLNF-001</a>`},
			searchURLFor("rlnf001"):   {200, `<a href="/digital/videoa/-/detail/=/cid=rlnf00001/">RLNF-001</a>`},
		}})
		_, err = sc.Search(ctx, "RLNF-001")
		require.Error(t, err)

		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm"}))
		stubDMMCanceledRequest(t, sc, searchURLFor("ipx535"))
		_, err = sc.GetURL(ctx, "IPX-535")
		require.ErrorContains(t, err, context.Canceled.Error())

		require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "SSIS-100", ContentID: "ssis00100", Source: "dmm"}))
		sc.client.SetTransport(&dmmSearchSuccessRoundTripper{responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("ssis100"):    {500, "error"},
			searchURLFor("ssis-100"):   {500, "error"},
			searchURLFor("ssis00100"):  {500, "error"},
			digitalURLFor("ssis00100"): {200, "<html><body>ok</body></html>"},
		}})
		_, err = sc.GetURL(context.Background(), "SSIS-100")
		se, ok := models.AsScraperError(err)
		require.True(t, ok && se.StatusCode == http.StatusInternalServerError)

		sb, _ := newRemasterTestScraper(t)
		sb.useBrowser = true
		sb.browserFetch = func(context.Context, string) (pageSnapshot, error) {
			return pageSnapshot{}, errors.New("no local chrome")
		}
		sb.cacheContentID(context.Background(), "ABF-030", "118abf030")
		sb.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "video.dmm.co.jp/amateur/content/") {
				return 200, `<h1 id="title" class="item">Amateur</h1>`
			}
			return 404, ""
		}})
		_, err = sb.Search(context.Background(), "ABF-030")
		require.ErrorContains(t, err, "browser fetch failed")

		sf, _ := newRemasterTestScraper(t)
		sf.cacheContentID(context.Background(), "HTTP-001", "http00001")
		sf.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.String(), "/detail/=") {
				return nil, errors.New("connection reset")
			}
			return dmmFixtureResponse(req, 200, `<a href="/digital/videoa/-/detail/=/cid=http00001/">HTTP-001</a>`), nil
		}))
		_, err = sf.Search(context.Background(), "HTTP-001")
		require.ErrorContains(t, err, "failed to fetch data from DMM")

		sw, wRepo := newRemasterTestScraper(t)
		sw.rateLimiter = ratelimit.NewLimiter(time.Hour)
		require.NoError(t, wRepo.Create(context.Background(), &models.ContentIDMapping{SearchID: "ABC", ContentID: "abc", Source: sw.Name()}))
		sw.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return dmmFixtureResponse(req, 200, `<a href="https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc/">candidate</a>`), nil
		}))
		wCtx, wCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer wCancel()
		res, err := sw.Search(wCtx, "abc")
		require.Nil(t, res)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "rate limit wait failed")
	})
}

func TestBatch6_GetURLCtxWithResolutionAborts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		direct    bool
		cancelErr bool
		wantCode  int
	}{
		{"search 403", false, false, http.StatusForbidden},
		{"search cancel", false, true, 0},
		{"direct 403", true, false, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newDMMTestRepo(t)
			require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "IPX-535", ContentID: "ipx00535", Source: "dmm"}))
			var hits atomic.Int32
			s := &scraper{
				enabled: true, contentIDRepo: repo, rateLimiter: ratelimit.NewLimiter(0),
				client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if tc.direct && strings.HasPrefix(r.URL.Path, "/search/") {
						return dmmFixtureResponse(r, http.StatusOK, "<html></html>"), nil
					}
					hits.Add(1)
					if tc.cancelErr {
						return nil, context.Canceled
					}
					return dmmFixtureResponse(r, http.StatusForbidden, "blocked"), nil
				})),
			}
			_, _, err := s.getURLCtxWithResolution(context.Background(), "IPX-535")
			require.Error(t, err)
			if tc.cancelErr {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				se, ok := models.AsScraperError(err)
				require.True(t, ok && se.StatusCode == tc.wantCode)
			}
			assert.Equal(t, int32(1), hits.Load())
		})
	}
}

func TestSearchContainmentAndBlankCache(t *testing.T) {
	t.Run("rejects over-depth search docs", func(t *testing.T) {
		physical := "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ssis00200/"
		digital := digitalURLFor("ssis00200")
		anchor := `<a href="` + physical + `">SSIS-200</a>`
		malformed := anchor + strings.Repeat("<dl>", 511)
		_, err := goquery.NewDocumentFromReader(strings.NewReader(anchor + strings.Repeat("<dl>", 510)))
		require.NoError(t, err)
		_, err = goquery.NewDocumentFromReader(strings.NewReader(malformed))
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		queries := []string{searchURLFor("ssis200"), searchURLFor("ssis-200"), searchURLFor("ssis00200")}
		probes := dmmDirectProbeURLs()
		for _, tc := range []struct {
			name        string
			validSearch bool
			directWorks bool
			wantURL     string
		}{
			{"later valid search", true, false, digital},
			{"all fail", false, false, ""},
			{"direct recovers", false, true, digital},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, assertUnchanged := newDMMCachedSearchContainmentScraper(t)
				var reqs []string
				s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					u := req.URL.String()
					reqs = append(reqs, u)
					status, body := http.StatusOK, malformed
					switch u {
					case queries[0]:
					case queries[1]:
						if tc.validSearch {
							body = "<html><body>" + strings.Repeat("x", 600) + `<a href="` + digital + `">SSIS-200</a></body></html>`
						}
					case queries[2]:
						if tc.validSearch {
							body = "<html><body>No additional results</body></html>"
						}
					default:
						require.Contains(t, probes, u)
						status, body = http.StatusNotFound, "not found"
						if tc.directWorks && u == digital {
							status, body = http.StatusOK, "available"
						}
					}
					resp := dmmFixtureResponse(req, status, body)
					t.Cleanup(func() { _ = resp.Body.Close() })
					return resp, nil
				}))
				got, err := s.GetURL(context.Background(), "SSIS-200")
				if tc.wantURL == "" {
					require.EqualError(t, err, "no scrapable URL found for movie on DMM")
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, tc.wantURL, got)
				wantReqs := append([]string(nil), queries...)
				if !tc.validSearch {
					wantReqs = append(wantReqs, probes...)
				}
				require.Equal(t, wantReqs, reqs)
				assertUnchanged()
			})
		}
	})

	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"canceled", func() (context.Context, context.CancelFunc) {
			c, fn := context.WithCancel(context.Background())
			fn()
			return c, fn
		}, context.Canceled},
		{"deadline", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Unix(1, 0))
		}, context.DeadlineExceeded},
	} {
		t.Run("scrapeURL/"+tc.name, func(t *testing.T) {
			s := newDMMSearchContainmentScraper(t, nil)
			calls := 0
			s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return nil, fmt.Errorf("unexpected: %s", req.URL)
			}))
			ctx, cancel := tc.ctx()
			defer cancel()
			res, err := s.ScrapeURL(ctx, digitalURLFor("ssis00200"))
			require.Nil(t, res)
			var se *models.ScraperError
			require.ErrorAs(t, err, &se)
			require.Equal(t, "rate limit wait failed: "+tc.want.Error(), se.Message)
			require.Zero(t, calls)
		})
	}

	for _, tc := range []struct {
		name, value string
		hasMatch    bool
	}{
		{"empty mapping", "", true},
		{"whitespace mapping", " \t ", true},
		{"no match", "", false},
	} {
		t.Run("blankCache/"+tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := newDMMTestRepo(t)
			require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "TST-123", ContentID: tc.value, Source: "dmm"}))
			s := newDMMSearchContainmentScraper(t, repo)
			const related = "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=tst00123/"
			body := `<a href="https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=alt00042/">Other</a>`
			if tc.hasMatch {
				body += `<a href="` + related + `">Target</a>`
			}
			s.client.SetTransport(&remasterRoundTripper{serve: func(string) (int, string) { return http.StatusOK, body }})
			got, err := s.GetURL(ctx, "TST-123")
			mapping, lerr := repo.FindBySearchID(ctx, "TST-123")
			require.NoError(t, lerr)
			if !tc.hasMatch {
				require.ErrorContains(t, err, "no matching content-id")
				require.Equal(t, tc.value, mapping.ContentID)
				return
			}
			require.NoError(t, err)
			require.Equal(t, related, got)
			require.Equal(t, "tst00123", mapping.ContentID)
		})
	}

	t.Run("no match preserves cache and recovers", func(t *testing.T) {
		ctx := context.Background()
		repo := newDMMTestRepo(t)
		require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "ABP-420", ContentID: "abp00420", Source: "dmm"}))
		before, err := repo.GetAll(ctx)
		require.NoError(t, err)
		var settings models.ScraperSettings
		require.NoError(t, json.Unmarshal([]byte(`{"enabled":true,"rate_limit":0,"timeout":5,"retry_count":0,"use_browser":false,"scrape_actress":false}`), &settings))
		s := newScraper(&settings, nil, models.FlareSolverrConfig{}, dmmOptions{ContentIDRepo: repo})
		queries := []string{searchURLFor("ipx535"), searchURLFor("ipx00535"), searchURLFor("ipx-535")}
		const nonProduct = `<a href="/help/">Help</a><a href="/search/=/searchstr=ipx535/">IPX-535</a><a href="/mono/dvd/-/detail/=/cid=abp00420/">Other</a>`
		responses := map[string]string{queries[0]: nonProduct, queries[1]: nonProduct, queries[2]: nonProduct}
		var reqs []string
		s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			reqs = append(reqs, req.Method+" "+req.URL.String())
			return dmmFixtureResponse(req, 200, responses[req.URL.String()]), nil
		}))
		got, err := s.ResolveContentIDCtx(ctx, "IPX-535")
		require.Empty(t, got)
		se, ok := models.AsScraperError(err)
		require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
		afterMiss, err := repo.GetAll(ctx)
		require.NoError(t, err)
		require.Equal(t, before, afterMiss)

		responses[queries[0]] = nonProduct + `<a href="/mono/dvd/-/detail/=/cid=ipx00535/">IPX-535</a>`
		got, err = s.ResolveContentIDCtx(ctx, "IPX-535")
		require.NoError(t, err)
		require.Equal(t, "ipx00535", got)
		cached, err := repo.FindBySearchID(ctx, "IPX-535")
		require.NoError(t, err)
		require.Equal(t, "ipx00535", cached.ContentID)
		reqsBefore := len(reqs)
		got, err = s.ResolveContentIDCtx(ctx, "IPX-535")
		require.NoError(t, err)
		require.Equal(t, "ipx00535", got)
		require.Len(t, reqs, reqsBefore)
	})
}

type dmmObservedWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *dmmObservedWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

type dmmCancelAfterCheckContext struct {
	context.Context
	cancel context.CancelFunc
}

func (ctx dmmCancelAfterCheckContext) Err() error {
	err := ctx.Context.Err()
	ctx.cancel()
	return err
}

func assertDMMImmediateRateLimitSlot(t *testing.T, limiter *ratelimit.Limiter) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	obs := &dmmObservedWaitContext{Context: ctx, waiting: make(chan struct{})}
	res := make(chan error, 1)
	done := make(chan struct{})
	go func() { defer close(done); res <- limiter.Wait(obs) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case err := <-res:
		require.NoError(t, err)
	case <-obs.waiting:
		t.Fatal("cancelled probe consumed immediate slot")
	case <-time.After(2 * time.Second):
		t.Fatal("rate-limit call stalled")
	}
}

func TestTryDirectURLsCancellation(t *testing.T) {
	for _, delay := range []time.Duration{0, time.Hour} {
		t.Run("preflight/"+delay.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reqs := 0
			s := &scraper{rateLimiter: ratelimit.NewLimiter(delay), client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				reqs++
				return dmmFixtureResponse(req, http.StatusNotFound, ""), nil
			}))}
			assert.Nil(t, s.tryDirectURLs(dmmCancelAfterCheckContext{Context: ctx, cancel: cancel}, "h_123ipx00535"))
			assert.Zero(t, reqs)
			assertDMMImmediateRateLimitSlot(t, s.rateLimiter)
		})
	}

	for _, firstStatus := range []int{0, http.StatusOK, http.StatusFound} {
		t.Run(fmt.Sprintf("inflight/%d", firstStatus), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			started := make(chan context.Context, 1)
			release := make(chan struct{})
			done := make(chan struct{})
			out := make(chan []urlCandidate, 1)
			var reqs atomic.Int32
			wantReqs := int32(1)
			if firstStatus != 0 {
				wantReqs++
			}
			s := &scraper{rateLimiter: ratelimit.NewLimiter(0), client: resty.New().SetRetryCount(0).SetTimeout(time.Minute).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				n := reqs.Add(1)
				if firstStatus != 0 && n == 1 {
					return dmmFixtureResponse(req, firstStatus, ""), nil
				}
				if n == wantReqs {
					started <- req.Context()
				}
				select {
				case <-req.Context().Done():
					return nil, req.Context().Err()
				case <-release:
					return nil, errors.New("released")
				}
			}))}
			go func() { defer close(done); out <- s.tryDirectURLs(ctx, "h_123ipx00535") }()
			t.Cleanup(func() { cancel(); close(release); <-done })
			select {
			case reqCtx := <-started:
				cancel()
				cands := <-out
				require.ErrorIs(t, reqCtx.Err(), context.Canceled)
				assert.Equal(t, wantReqs, reqs.Load())
				if firstStatus == 0 {
					assert.Nil(t, cands)
				} else {
					assert.Equal(t, []urlCandidate{{url: "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=ipx00535/", priority: 350, contentID: "ipx00535", idLength: 8}}, cands)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("probe did not start")
			}
		})
	}

	t.Run("queued cancellation", func(t *testing.T) {
		limiter := ratelimit.NewLimiter(time.Hour)
		require.NoError(t, limiter.Wait(context.Background()))
		ctx, cancel := context.WithCancel(context.Background())
		obs := &dmmObservedWaitContext{Context: ctx, waiting: make(chan struct{})}
		var reqs atomic.Int32
		s := &scraper{rateLimiter: limiter, client: resty.New().SetRetryCount(0).SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			reqs.Add(1)
			return dmmFixtureResponse(req, http.StatusOK, ""), nil
		}))}
		out := make(chan []urlCandidate, 1)
		done := make(chan struct{})
		go func() { defer close(done); out <- s.tryDirectURLs(obs, "ssis00200") }()
		t.Cleanup(func() { cancel(); <-done })
		<-obs.waiting
		cancel()
		require.Nil(t, <-out)
		require.Zero(t, reqs.Load())
	})
}

func TestGetURLClosesDirectProbeResponses(t *testing.T) {
	probes := dmmDirectProbeURLs()
	queries := []string{searchURLFor("ssis200"), searchURLFor("ssis-200"), searchURLFor("ssis00200")}
	for _, tc := range []struct {
		name, location, wantURL                    string
		status                                     int
		redirectErr                                error
		transportErr, contextErr, closeErr, cancel bool
	}{
		{"nonempty_not_found", "", "", http.StatusNotFound, nil, false, false, false, false},
		{"nonempty_server_error", "", "", http.StatusServiceUnavailable, nil, false, false, false, false},
		{"success", "", probes[0], http.StatusOK, nil, false, false, false, false},
		{"redirect_without_location", "", probes[0], http.StatusFound, nil, false, false, false, false},
		{"redirect_return_last", "/probe-destination", probes[0], http.StatusFound, http.ErrUseLastResponse, false, false, false, false},
		{"redirect_followed", "/probe-destination", probes[0], http.StatusFound, nil, false, false, false, false},
		{"redirect_rejected", "/probe-destination", "", http.StatusFound, errors.New("rejected"), false, false, false, false},
		{"malformed_redirect", "%invalid", "", http.StatusFound, nil, false, false, false, false},
		{"transport_error_then_success", "", probes[0], http.StatusOK, nil, true, false, false, false},
		{"canceled_without_response", "", "", 0, nil, false, true, false, true},
		{"close_error_keeps_candidate", "", probes[0], http.StatusOK, nil, false, false, true, false},
		{"canceled_after_success_headers", "", probes[0], http.StatusOK, nil, false, false, false, true},
		{"canceled_after_failure_headers", "", "", http.StatusNotFound, nil, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, assertUnchanged := newDMMCachedSearchContainmentScraper(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if tc.redirectErr != nil {
				s.client.GetClient().CheckRedirect = func(*http.Request, []*http.Request) error { return tc.redirectErr }
			}
			type obsResp struct {
				search bool
				body   *dmmDirectProbeBody
				resp   *http.Response
			}
			var observed []obsResp
			var requested, directRequested []string
			t.Cleanup(func() {
				for _, e := range observed {
					if e.body.closes.Load() == 0 {
						_ = e.resp.Body.Close()
					}
				}
			})
			s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				for _, e := range observed {
					require.EqualValues(t, 1, e.body.closes.Load())
				}
				requested = append(requested, req.URL.String())
				search := strings.HasPrefix(req.URL.Path, "/search/")
				status, content, header := tc.status, strings.Repeat("x", 4096), make(http.Header)
				if search {
					status, content = http.StatusOK, "<html><body>No candidates</body></html>"
				} else if req.URL.Path == "/probe-destination" {
					status = http.StatusOK
				} else {
					directRequested = append(directRequested, req.URL.String())
					if tc.contextErr {
						cancel()
						return nil, req.Context().Err()
					}
					if tc.transportErr && len(directRequested) == 1 {
						return nil, errors.New("fixture transport failure")
					}
					if tc.location != "" {
						header.Set("Location", tc.location)
					}
				}
				body := &dmmDirectProbeBody{ReadCloser: io.NopCloser(strings.NewReader(content))}
				if !search && tc.closeErr {
					body.closeErr = errors.New("close err")
				}
				resp := &http.Response{StatusCode: status, Header: header, Request: req, Body: body, ContentLength: int64(len(content))}
				observed = append(observed, obsResp{search, body, resp})
				if !search && tc.cancel {
					cancel()
				}
				return resp, nil
			}))
			got, err := s.GetURL(ctx, "SSIS-200")
			if tc.cancel {
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, probes[:1], directRequested)
			} else if tc.wantURL == "" {
				require.Error(t, err)
				require.Equal(t, probes, directRequested)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.wantURL, got)
				require.Equal(t, probes, directRequested)
			}
			require.Equal(t, queries, requested[:3])
			for _, e := range observed {
				require.EqualValues(t, 1, e.body.closes.Load())
				if e.search {
					require.Positive(t, e.body.reads.Load())
				} else {
					require.Zero(t, e.body.reads.Load())
				}
			}
			assertUnchanged()
		})
	}

	t.Run("loopback connections", func(t *testing.T) {
		s, assertUnchanged := newDMMCachedSearchContainmentScraper(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		released := make(chan struct{}, 10)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/search/") {
				_, _ = io.WriteString(w, "<html><body>No candidates</body></html>")
				return
			}
			w.Header().Set("Content-Length", "1048576")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "nonempty unfinished direct response")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			released <- struct{}{}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(srv.CloseClientConnections)
		localURL, err := url.Parse(srv.URL)
		require.NoError(t, err)
		tr := &http.Transport{Proxy: nil, MaxConnsPerHost: 1}
		t.Cleanup(tr.CloseIdleConnections)
		var observed []*dmmDirectProbeBody
		s.client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			for _, b := range observed {
				require.EqualValues(t, 1, b.closes.Load())
			}
			local := req.Clone(req.Context())
			local.URL.Scheme, local.URL.Host, local.Host = localURL.Scheme, localURL.Host, localURL.Host
			resp, err := tr.RoundTrip(local)
			if err != nil {
				return resp, err
			}
			if !strings.HasPrefix(req.URL.Path, "/search/") {
				b := &dmmDirectProbeBody{ReadCloser: resp.Body}
				resp.Body = b
				observed = append(observed, b)
			}
			return resp, nil
		}))
		got, err := s.GetURL(ctx, "SSIS-200")
		require.Empty(t, got)
		require.EqualError(t, err, "no scrapable URL found for movie on DMM")
		require.Len(t, observed, 10)
		for range observed {
			select {
			case <-released:
			case <-ctx.Done():
				t.Fatal("probe connection not released")
			}
		}
		assertUnchanged()
	})
}

type deleteFailingCIDRepo struct{ cached *models.ContentIDMapping }

func (f *deleteFailingCIDRepo) FindBySearchID(context.Context, string) (*models.ContentIDMapping, error) {
	return f.cached, nil
}
func (f *deleteFailingCIDRepo) Create(context.Context, *models.ContentIDMapping) error { return nil }
func (f *deleteFailingCIDRepo) Delete(context.Context, string) error {
	return errors.New("delete failed")
}
func (f *deleteFailingCIDRepo) GetAll(context.Context) ([]models.ContentIDMapping, error) {
	return nil, nil
}

type cancelAfterSearchTransport struct{ cancel context.CancelFunc }

func (t *cancelAfterSearchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.String(), "/search/=") {
		return dmmFixtureResponse(req, 200, `<a href="/mono/dvd/-/detail/=/cid=1rct00156h/">R</a><a href="/mono/dvd/-/detail/=/cid=1rct00156v/">V</a><a href="/mono/dvd/-/detail/=/cid=1rct00156uh/">U</a><a href="/mono/dvd/-/detail/=/cid=1rct00156eh/">E</a>`), nil
	}
	t.cancel()
	return nil, context.Canceled
}

func TestRemasterResolutionAndVerification(t *testing.T) {
	t.Run("separator pinned T series", func(t *testing.T) {
		doc := boundaryDocument(t, `<a href="/mono/dvd/-/detail/=/cid=t28123h/">hit</a>`)
		cands := extractRemasterContentIDCandidates(doc, "t", "h", "")
		require.Len(t, cands, 1)
		assert.Equal(t, "t28123h", cands[0].contentID)
		assert.Empty(t, extractRemasterContentIDCandidates(doc, "t28", "h", ""))
		assert.Len(t, extractRemasterContentIDCandidates(boundaryDocument(t, `<a href="/mono/dvd/-/detail/=/cid=9t28123h/">hit</a>`), "t28", "h", ""), 1)
		assert.True(t, cachedRemasterIdentityMatches("x", "t28123h", "h", "t", "", false))
		assert.False(t, cachedRemasterIdentityMatches("x", "t28123h", "h", "t28", "", false))
		assert.True(t, cachedRemasterIdentityMatches("x", "9t28123h", "h", "t28", "", false))
		assert.False(t, remasterid.AnchoredCIDSeriesMatches("t28123", "t"))
	})

	t.Run("candidate extraction forms and spellings", func(t *testing.T) {
		assert.Nil(t, remasterSearchSpellings("plainword"))
		assert.Nil(t, remasterSearchSpellings(""))
		assert.Empty(t, extractRemasterContentIDCandidates(nil, "rct", "h", ""))
		cands := extractRemasterContentIDCandidates(boundaryDocument(t, `<a href="/mono/dvd/-/detail/=/cid=/">e</a><a href="https://video.dmm.co.jp/av/content/?id=">e</a><a href="/digital/videoa/-/detail/=/cid=1rct00156h/">w</a><a>n</a><a href="https://video.dmm.co.jp/av/content/?id=1rct00156h">v</a><a href="https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/">f</a><a href="/digital/videoa/-/detail/=/cid=1ipx00535h/">s</a><a href="/digital/videoa/-/detail/=/cid=1rct00156/">b</a><a href="/digital/videoa/-/detail/=/cid=ab12zz/">m</a><a href="/digital/videoa/-/detail/=/cid=x/">x</a>`), "rct", "h", "")
		require.Len(t, cands, 3)
	})

	t.Run("query error paths", func(t *testing.T) {
		for _, tc := range []struct {
			name, id, want string
			rt             http.RoundTripper
			cancel, wait   bool
		}{
			{"remaster transport", "RCT-156H", "", newErrorTransport(errors.New("boom")), false, false},
			{"remaster 403", "RCT-156H", "", newStatusTransport(403), false, false},
			{"remaster 500", "RCT-156H", "", newStatusTransport(500), false, false},
			{"remaster canceled", "RCT-156H", "", newStatusTransport(200), true, false},
			{"remaster wait fail", "RCT-156H", "rate limit wait failed", newStatusTransport(200), true, true},
			{"markerless wait fail", "IPX-535", "rate limit wait failed", newStatusTransport(200), true, true},
			{"markerless 403", "IPX-535", "access blocked", newStatusTransport(403), false, false},
			{"markerless 500", "IPX-535", "status code 500", newStatusTransport(500), false, false},
			{"raw cid canceled", "118ipx00535", "", newStatusTransport(404), true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, _ := newRemasterTestScraper(t)
				s.client.SetTransport(tc.rt)
				if tc.wait {
					s.rateLimiter = ratelimit.NewLimiter(time.Hour)
					require.NoError(t, s.rateLimiter.Wait(context.Background()))
				}
				ctx := context.Background()
				if tc.cancel {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				var err error
				if tc.id == "118ipx00535" {
					_, err = s.GetURL(ctx, tc.id)
				} else {
					_, err = s.ResolveContentIDCtx(ctx, tc.id)
				}
				require.Error(t, err)
				if tc.want != "" {
					assert.Contains(t, err.Error(), tc.want)
				}
			})
		}
	})

	t.Run("verify edge inputs, suffix, browser, and cancellation", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		st, err := s.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"", "https://example.com/x"})
		require.NoError(t, err)
		assert.Equal(t, displayUnverifiable, st)

		s.rateLimiter = ratelimit.NewLimiter(time.Hour)
		require.NoError(t, s.rateLimiter.Wait(context.Background()))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		st, err = s.verifyCandidateDisplayID(ctx, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, displayUnverifiable, st)

		for _, rt := range []http.RoundTripper{newErrorTransport(errors.New("boom")), newStatusTransport(404)} {
			s2, _ := newRemasterTestScraper(t)
			s2.client.SetTransport(rt)
			st, err = s2.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
			require.NoError(t, err)
			assert.Equal(t, displayUnverifiable, st)
		}

		for _, tc := range []struct {
			cid, display string
			want         displayStatus
		}{
			{"1ipx00535zh", "IPX-535Z-HD", displayVerified},
			{"1ipx00535h", "IPX-535-HD", displayRejected},
		} {
			s2, _ := newRemasterTestScraper(t)
			s2.client.SetTransport(&remasterRoundTripper{serve: func(string) (int, string) {
				return 200, `<table><tr><td>品番：</td><td>` + tc.display + `</td></tr></table>`
			}})
			st, err = s2.verifyCandidateDisplayID(context.Background(), "ipx535zh", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=" + tc.cid + "/"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
		}

		for _, tc := range []struct {
			query, display, cid string
			want                displayStatus
		}{
			{"T28-123-HD", "T-28123-HD", "1t28123h", displayRejected},
			{"T-28123-HD", "T28-123-HD", "t28123h", displayRejected},
			{"T28-123-HD", "T28-123-HD", "1t28123h", displayVerified},
			{"T-28123-HD", "T-28123-HD", "t28123h", displayVerified},
			{"T28.123.HD", "t28-123-HD", "1t28123h", displayVerified},
		} {
			s2, _ := newRemasterTestScraper(t)
			s2.client.SetTransport(&remasterRoundTripper{serve: func(string) (int, string) {
				return 200, `<table><tr><th>品番</th><td>` + tc.display + `</td></tr></table>`
			}})
			st, err = s2.verifyCandidateDisplayID(context.Background(), tc.query, []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=" + tc.cid + "/"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
		}

		for _, tc := range []struct {
			display string
			fail    bool
			want    displayStatus
		}{
			{"RCT-156-HD", false, displayVerified},
			{"RCT-999-HD", false, displayRejected},
			{"", false, displayUnverifiable},
			{"", true, displayUnverifiable},
		} {
			s2, _ := newRemasterTestScraper(t)
			s2.useBrowser = true
			s2.browserFetch = func(_ context.Context, u string) (pageSnapshot, error) {
				if tc.fail {
					return pageSnapshot{}, errors.New("browser unavailable")
				}
				return pageSnapshot{HTML: `<table><tr><td>品番：</td><td>` + tc.display + `</td></tr></table>`, URL: u}, nil
			}
			st, err = s2.verifyCandidateDisplayID(context.Background(), "rct156h", []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
		}

		sCancel, _ := newRemasterTestScraper(t)
		stubDMMCanceledRequest(t, sCancel, "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/")
		st, err = sCancel.verifyCandidateDisplayID(ctx, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, displayUnverifiable, st)

		ctx2, cancel2 := context.WithCancel(context.Background())
		s2, _ := newRemasterTestScraper(t)
		s2.useBrowser = true
		s2.browserFetch = func(context.Context, string) (pageSnapshot, error) {
			cancel2()
			return pageSnapshot{}, context.Canceled
		}
		st, err = s2.verifyCandidateDisplayID(ctx2, "rct156h", []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, displayUnverifiable, st)

		ctx3, cancel3 := context.WithCancel(context.Background())
		s3, _ := newRemasterTestScraper(t)
		s3.client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { cancel3(); return nil, context.Canceled }))
		st, err = s3.verifyCandidateDisplayID(ctx3, "rct156h", []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/"})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, displayUnverifiable, st)

		ctx4, cancel4 := context.WithCancel(context.Background())
		s4, _ := newRemasterTestScraper(t)
		s4.client.SetTransport(&cancelAfterSearchTransport{cancel: cancel4})
		_, err = s4.ResolveContentIDCtx(ctx4, "RCT-156H")
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("deduplicates URLs, ambiguity, shortest wins, bindResolvedCID", func(t *testing.T) {
		for _, browser := range []bool{false, true} {
			s, _ := newRemasterTestScraper(t)
			s.useBrowser = browser
			hits := map[string]int{}
			urls := []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/", "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/"}
			if browser {
				urls = []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"}
			}
			page := `<table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table>`
			s.browserFetch = func(_ context.Context, u string) (pageSnapshot, error) {
				hits[u]++
				return pageSnapshot{HTML: page, URL: u}, nil
			}
			s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
				if strings.Contains(u, "/search/=") {
					var b strings.Builder
					for _, u := range urls {
						b.WriteString(`<a href="` + u + `">P</a><a href="` + u + `">D</a>`)
					}
					return 200, b.String()
				}
				hits[u]++
				return 200, page
			}})
			cid, err := s.ResolveContentID("RCT-156H")
			require.NoError(t, err)
			assert.Equal(t, "1rct00156h", cid)
			for _, u := range urls {
				assert.Equal(t, 1, hits[u])
			}
		}

		sa, _ := newRemasterTestScraper(t)
		sa.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "/search/=") {
				return 200, `<a href="/mono/dvd/-/detail/=/cid=dv00899ai/">A</a><a href="/mono/dvd/-/detail/=/cid=dv00123ai/">B</a>`
			}
			return 200, `<table><tr><td>商品番号：</td><td>dv00899ai</td></tr></table>`
		}})
		_, err := sa.ResolveContentIDCtx(context.Background(), "DV-818AI")
		require.Error(t, err)

		sb, _ := newRemasterTestScraper(t)
		sb.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "/search/=") {
				return 200, `<a href="/digital/videoa/-/detail/=/cid=1rct00156h/">r</a><a href="/digital/videoa/-/detail/=/cid=1rct00156/">b</a>`
			}
			return 404, ""
		}})
		cid, err := sb.ResolveContentIDCtx(context.Background(), "RCT-156")
		require.NoError(t, err)
		assert.Equal(t, "rct00156", cid)

		for _, tc := range []struct {
			u, r string
			want bool
		}{
			{"1rct00156h", "1rct00156h", true}, {"rct00156h", "1rct00156h", true}, {"1rct00156hr", "1rct00156h", true},
			{"1rct00156hd", "1rct00156h", false}, {"1rct00156", "1rct00156h", false}, {"2rct00156h", "1rct00156h", true},
		} {
			assert.Equal(t, tc.want, bindResolvedCID(tc.u, tc.r, false))
		}
	})
}

func TestRemasterPageIdentityGuards(t *testing.T) {
	t.Run("fresh conflicting page rejected", func(t *testing.T) {
		s, _ := newRemasterTestScraper(t)
		s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			switch {
			case strings.Contains(u, "searchstr=rct00156h/"):
				return 200, `<a href="/monthly/premium/-/detail/=/cid=9rct00156h/">r</a>`
			case strings.Contains(u, "searchstr=9rct00156h/"):
				return 200, `<a href="/digital/videoa/-/detail/=/cid=9rct00156h/">r</a>`
			case strings.Contains(u, "/monthly/"):
				return 200, `<h1 id="title" class="item">R</h1><table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table>`
			case strings.Contains(u, "/digital/"):
				return 200, `<h1 id="title" class="item">W</h1><table><tr><td>品番：</td><td>RCT-157-HD</td></tr></table>`
			case strings.Contains(u, "/search/="):
				return 200, ""
			}
			return 404, ""
		}})
		res, err := s.Search(context.Background(), "RCT-156H")
		require.ErrorContains(t, err, "different release")
		assert.Nil(t, res)
	})

	t.Run("cached AI and H self-heal and invalidate failures", func(t *testing.T) {
		s1, _ := newRemasterTestScraper(t)
		s1.contentIDRepo = &deleteFailingCIDRepo{cached: &models.ContentIDMapping{SearchID: "DV-818AI", ContentID: "dv00999ai", Source: "dmm"}}
		s1.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "searchstr=dv00999ai/") {
				return 200, `<a href="/digital/videoa/-/detail/=/cid=dv00999ai/">s</a>`
			}
			if strings.Contains(u, "cid=dv00999ai") {
				return 200, `<h1 id="title" class="item">W</h1>`
			}
			return 404, ""
		}})
		_, err := s1.Search(context.Background(), "DV-818AI")
		require.ErrorContains(t, err, "no identity")

		s2, _ := newRemasterTestScraper(t)
		s2.contentIDRepo = &deleteFailingCIDRepo{cached: &models.ContentIDMapping{SearchID: "RCT-156H", ContentID: "1rct00156h", Source: "dmm"}}
		s2.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "/search/=") {
				return 200, `<a href="/digital/videoa/-/detail/=/cid=1rct00156h/">s</a>`
			}
			if strings.Contains(u, "cid=1rct00156h") {
				return 200, `<h1 id="title" class="item">W</h1><table><tr><td>品番：</td><td>RCT-157-HD</td></tr></table>`
			}
			return 404, ""
		}})
		_, err = s2.Search(context.Background(), "RCT-156H")
		require.ErrorContains(t, err, "different release")

		s3, repo3 := newRemasterTestScraper(t)
		s3.cacheContentID(context.Background(), "RCT-156H", "1rct00156h")
		s3.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "cid=1rct00156h") {
				return 200, `<h1 id="title" class="item">Base</h1><table><tr><td>品番：</td><td>RCT-157</td></tr></table>`
			}
			if strings.Contains(u, "/search/=") {
				return 200, ""
			}
			return 404, ""
		}})
		_, err = s3.Search(context.Background(), "RCT-156H")
		require.ErrorContains(t, err, "movie not found")
		_, lerr := repo3.FindBySearchID(context.Background(), "RCT-156H")
		assert.Error(t, lerr)

		s4, _ := newRemasterTestScraper(t)
		s4.cacheContentID(context.Background(), "DV-818AI", "dv00899ai")
		rt4 := &remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "cid=dv00899ai") {
				return 200, `<h1 id="title" class="item">AI Remaster</h1>`
			}
			return 404, ""
		}}
		s4.client.SetTransport(rt4)
		_, err = s4.Search(context.Background(), "DV-818AI")
		require.Error(t, err)
		assert.Positive(t, rt4.searchN)

		s5, _ := newRemasterTestScraper(t)
		s5.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			switch {
			case strings.Contains(u, "searchstr=dv00818ai/"):
				return 200, `<a href="/monthly/premium/-/detail/=/cid=dv00899ai/">r</a>`
			case strings.Contains(u, "searchstr=dv00899ai/"):
				return 200, `<a href="/digital/videoa/-/detail/=/cid=dv00899ai/">r</a>`
			case strings.Contains(u, "/monthly/"):
				return 200, `<h1 id="title" class="item">AI</h1><table><tr><td>品番：</td><td>DV-818-AI</td></tr></table>`
			case strings.Contains(u, "/digital/"):
				return 200, `<h1 id="title" class="item">AI (digital)</h1>`
			case strings.Contains(u, "/search/="):
				return 200, ""
			}
			return 404, ""
		}})
		res, err := s5.Search(context.Background(), "DV-818AI")
		require.NoError(t, err)
		assert.Equal(t, "DV-818AI", res.ID)
		assert.Equal(t, "AI (digital)", res.Title)

		s6, _ := newRemasterTestScraper(t)
		s6.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
			if strings.Contains(u, "/search/=") {
				return 200, `<a href="/digital/videoa/-/detail/=/cid=1rct00156ai/">r</a>`
			}
			if strings.Contains(u, "cid=1rct00156ai") {
				return 200, `<h1 id="title" class="item">R</h1><table><tr><td>品番：</td><td>RCT-157</td></tr></table>`
			}
			return 404, ""
		}})
		_, err = s6.Search(context.Background(), "1rct156ai")
		require.ErrorContains(t, err, "different release")
	})

	t.Run("page and raw CID conflict helpers", func(t *testing.T) {
		page := func(d string) *goquery.Document {
			return boundaryDocument(t, "<table><tr><td>品番：</td><td>"+d+"</td></tr></table>")
		}
		for _, tc := range []struct {
			doc   *goquery.Document
			query string
			want  bool
		}{
			{nil, "DV-818AI", true}, {page("???"), "DV-818AI", true}, {page("12345"), "DV-818AI", true},
			{page("DV-818-AI"), "remastered", true}, {page("RCT-157"), "RCT-156H", false},
			{page("RCT157"), "RCT-156H", false}, {page("RCT-157E"), "RCT-156H", false},
			{page("RCT-157Z"), "RCT-156H", false}, {page("RCT-157"), "remastered", true},
			{page("DV-819-AI"), "DV-818AI", false}, {page("DV-818-AI"), "DV-818AI", true},
		} {
			assert.Equal(t, tc.want, pageDisplayIdentityMatchesQuery(tc.doc, tc.query))
		}
		rctURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/"
		dvURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=dv00899ai/"
		for _, tc := range []struct {
			doc  *goquery.Document
			url  string
			want bool
		}{
			{page("RCT-157-HD"), rctURL, true}, {page("RCT-156-HD"), rctURL, false},
			{page("RCT-157"), rctURL, true}, {page("ABC-156-HD"), rctURL, true},
			{page("???"), rctURL, false}, {nil, rctURL, false},
			{page("DV-819-AI"), dvURL, false}, {page("ABC-999-AI"), dvURL, true},
			{page("RCT-157"), dvURL, true}, {page("RCT-157-HD"), dvURL, true},
			{page("RCT-157-HD"), "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156/", false},
			{page("RCT-157-HD"), "https://www.dmm.co.jp/digital/videoa/-/list/=/article=keyword/", false},
		} {
			assert.Equal(t, tc.want, rawRemasterCIDPageConflict(tc.doc, tc.url))
		}
		s, _ := newRemasterTestScraper(t)
		for _, tc := range []struct{ cid, want string }{
			{"1rct00156hd", "RCT-156H"}, {"1ipx00535zhd", "IPX-535ZH"}, {"1dv00818ai", ""},
			{"1ipx00535", "IPX-535"}, {"1t28000123hd", "T28-123H"},
		} {
			res := &models.ScraperResult{}
			s.extractIdentifiers(res, nil, "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid="+tc.cid+"/", true)
			assert.Equal(t, tc.cid, res.ContentID)
			assert.Equal(t, tc.want, res.ID)
		}
		assert.Equal(t, "T-28123H", canonicalRemasterDisplayID("T-28123-HD"))
		for _, tc := range []struct{ cid, want string }{
			{"t28123h", "T-28123H"}, {"t281234hd", "T-281234H"}, {"dv00899ai", "DV-00899AI"}, {"unparseable", "UNPARSEABLE"},
		} {
			assert.Equal(t, tc.want, t28CidDisplayID(tc.cid))
		}
	})
}

func TestUnprovenT28PrefixBoundaries(t *testing.T) {
	for _, cid := range []string{"55t28123h", "n_600t28123h", "55t28123ai", "n_600t28123ai"} {
		tID, t28ID := "T-28123H", "T28-123H"
		if strings.HasSuffix(cid, "ai") {
			tID, t28ID = "T-28999AI", "T28-456AI"
		}
		for _, page := range []struct{ display, wantID string }{
			{tID, tID}, {t28ID, t28ID}, {"", ""}, {"unknown", ""},
		} {
			t.Run("search/"+cid+"/"+page.display, func(t *testing.T) {
				s, repo := newRemasterTestScraper(t)
				require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: cid, ContentID: cid, Source: s.Name()}))
				s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
					if strings.Contains(u, "/search/=") {
						return 200, `<a href="/mono/dvd/-/detail/=/cid=` + cid + `/">c</a>`
					}
					if strings.Contains(u, "cid="+cid+"/") {
						return 200, `<h1 id='title' class='item'>P</h1><table><tr><td>品番：</td><td>` + page.display + `</td></tr></table>`
					}
					return 404, ""
				}})
				res, err := s.Search(context.Background(), cid)
				require.NoError(t, err)
				assert.Equal(t, cid, res.ContentID)
				assert.Equal(t, page.wantID, res.ID)
			})
		}
	}

	type pageCase struct {
		name, display, wantID string
		wantError             bool
	}
	for _, src := range []struct{ prefix, tail, suffix string }{
		{"55", "123", ""}, {"55", "00123", ""}, {"874", "123", ""}, {"1038", "123", ""},
		{"n_1137", "123", ""}, {"77", "123", ""}, {"h_999", "123", ""}, {"n_600", "123", ""},
		{"55", "1234", "e"}, {"n_1137", "00123", "z"}, {"77", "00123456789012345678901234567890", ""},
	} {
		for _, marker := range []string{"h", "hd", "ai"} {
			cid := src.prefix + "t28" + src.tail + src.suffix + marker
			assert.Empty(t, t28CidDisplayID(cid))
			folded, wrongMarker := "H", "AI"
			tNum, t28Num := "28"+src.tail, remasterid.TrimNumberZeros(src.tail)
			if marker == "ai" {
				folded, wrongMarker = "AI", "H"
				tNum, t28Num = "28999", "456"
			}
			suf := strings.ToUpper(src.suffix)
			wrongSuf := "Z"
			if suf == "Z" {
				wrongSuf = "E"
			}
			tID, t28ID := "T-"+tNum+suf+folded, "T28-"+t28Num+suf+folded
			pages := []pageCase{
				{"missing", "", "", false}, {"unparseable", "unknown", "", false},
				{"T", tID, tID, false}, {"T28", t28ID, t28ID, false},
				{"foreign", "ABC-" + t28Num + suf + folded, "", true},
				{"wrongMarker", "T-" + tNum + suf + wrongMarker, "", true},
				{"wrongSuffix", "T28-" + t28Num + wrongSuf + folded, "", true},
				{"markerlessT", "T-" + tNum + suf, "", true},
				{"markerlessT28", "T28-" + t28Num + suf, "", true},
			}
			if marker != "ai" {
				pages = append(pages, pageCase{"wrongT", "T-" + tNum + "1" + suf + folded, "", true}, pageCase{"wrongT28", "T28-" + t28Num + "1" + suf + folded, "", true})
			}
			for _, page := range pages {
				t.Run("url/"+cid+"/"+page.name, func(t *testing.T) {
					s, _ := newRemasterTestScraper(t)
					s.client.SetTransport(&remasterRoundTripper{serve: func(string) (int, string) {
						body := `<h1 id='title' class='item'>P</h1><table>`
						if page.display != "" {
							body += `<tr><td>品番：</td><td>` + page.display + `</td></tr>`
						}
						return 200, body + `</table>`
					}})
					res, err := s.ScrapeURL(context.Background(), "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid="+cid+"/")
					if page.wantError {
						require.ErrorContains(t, err, "different release")
						assert.Nil(t, res)
						return
					}
					require.NoError(t, err)
					assert.Equal(t, cid, res.ContentID)
					assert.Equal(t, page.wantID, res.ID)
				})
			}
		}
	}
}

func Benchmark_ErrorHandling(b *testing.B) {
	settings := models.ScraperSettings{Enabled: true}
	sc := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, createTestDMMOptions(false, false))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = sc.ResolveContentID(fmt.Sprintf("TEST-%d", i))
	}
}
