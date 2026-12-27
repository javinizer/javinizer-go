package aventertainment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error { err := b.ReadCloser.Close(); b.onClose(); return err }

func mustDoc(t *testing.T, s string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(s))
	require.NoError(t, err)
	return doc
}

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func newServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	return ts
}

func newAVEScraper(baseURL string, rt http.RoundTripper, enabled bool) *scraper {
	c := resty.New().SetRetryCount(0).SetTimeout(5 * time.Second)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{BaseScraper: scraperutil.BaseScraper{Client: c, Enabled: enabled, BaseURL: baseURL, RateLimiter: ratelimit.NewLimiter(0), Settings: models.ScraperSettings{Enabled: enabled, Language: "en", BaseURL: baseURL}}, language: "en"}
}

func newAVEProxyScraper(srv *httptest.Server, enabled bool) *scraper {
	return newAVEScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", srv.Listener.Addr().String(), srv.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}), enabled)
}

func aveIDGuardServer(t *testing.T, detailIDs ...string) *httptest.Server {
	return newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if r.URL.Path == "/ppv/search" {
			for i := range detailIDs {
				_, _ = fmt.Fprintf(w, `<a href="/ppv/detail/%d/">r</a>`, 1000+i)
			}
			return
		}
		for i, id := range detailIDs {
			if r.URL.Path == fmt.Sprintf("/ppv/detail/%d/", 1000+i) {
				_, _ = fmt.Fprintf(w, `<title>Title of %[1]s</title><h1>Title of %[1]s</h1><div class="product-info-block-rev"><div class="single-info"><span class="title">Product ID</span><span class="value">%[1]s</span><span class="tag-title">%[1]s</span></div></div>`, id)
				return
			}
		}
		http.NotFound(w, r)
	})
}

func assertErrKind(t *testing.T, err error, kind models.ScraperErrorKind) {
	t.Helper()
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "err = %v", err)
	assert.Equal(t, kind, se.Kind)
}

func TestNameProxyAndResolveQuery(t *testing.T) {
	s := newScraper(&models.ScraperSettings{Enabled: true, UserAgent: "Test Agent"}, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "aventertainment", s.Name())
	for host, want := range map[string]bool{"www.aventertainments.com": true, "example.com": false, "": false} {
		_, _, ok := s.ResolveDownloadProxyForHost(host)
		assert.Equal(t, want, ok, host)
	}
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"IPX-123", "", false}, {"", "", false},
		{"1pon_020326_001", "1pon_020326_001", true}, {"1pon-020326-001", "1pon_020326_001", true},
		{"carib_020326_001", "carib_020326_001", true}, {"caribbean_020326_001", "carib_020326_001", true},
		{"CARIB_020326_001", "carib_020326_001", true}, {"050419_844-1pon-1080p", "1pon_050419_844", true},
		{"021226_001-carib-720p", "carib_021226_001", true}, {"050419_844", "1pon_050419_844", true},
		{"/path/to/1pon_020326_001.mp4", "1pon_020326_001", true}, {`C:\Videos\carib_020326_001.avi`, "carib_020326_001", true},
		{"1pon_020326_001.mp4", "1pon_020326_001", true},
	} {
		got, ok := s.ResolveSearchQuery(tt.in)
		assert.Equal(t, tt.ok, ok, tt.in)
		assert.Equal(t, tt.want, got, tt.in)
	}
	for _, u := range []string{"https://www.aventertainments.com/ppv/detail/12345", "https://www.aventertainment.com/product/AB-123/"} {
		id, err := s.ExtractIDFromURL(u)
		require.NoError(t, err)
		assert.NotEmpty(t, id)
	}
	_, err := s.ExtractIDFromURL("://invalid")
	require.Error(t, err)
}

func TestExtractorsAndParsers(t *testing.T) {
	const base = "https://www.aventertainments.com"
	for _, tt := range [][2]string{
		{`<div class="product-description">Desc.</div>`, "Desc."}, {`<div class="product-detail"><div class="description">Detailed.</div></div>`, "Detailed."},
		{`<div class="value-description">Value text.</div>`, "Value text."}, {`<meta name="description" content="Meta desc">`, "Meta desc"},
		{`<div class="product-description"></div>`, ""}, {`<div class="product-description">Real<script>var x=1;</script>Text</div>`, "RealText"},
		{`<meta name="description" content=""><title>No desc</title>`, ""},
	} {
		assert.Equal(t, tt[1], extractDescription(mustDoc(t, tt[0])))
	}
	for _, tt := range []struct {
		html string
		want []string
	}{
		{`<div class="value-category"><a>Action</a><a>Romance</a><a>Drama</a></div>`, []string{"Action", "Romance", "Drama"}},
		{`<a href="/cat?cat_id=123">Horror</a>`, []string{"Horror"}}, {`<a href="/genre?dept=456">Comedy</a>`, []string{"Comedy"}},
		{`<div class="value-category"><a>Action</a><a>Action</a><a>Romance</a></div>`, []string{"Action", "Romance"}}, {`<div></div>`, []string{}},
	} {
		assert.Equal(t, tt.want, extractGenres(mustDoc(t, tt.html).Selection))
	}
	assert.Empty(t, extractGenres(nil))
	assert.Nil(t, extractActresses(nil))
	for _, tt := range [][2]string{{`<img id="PlayerCover" src="/vodimages/xlarge/ipx123.jpg"/>`, base + "/vodimages/xlarge/ipx123.jpg"}, {`<meta property="og:image" content="https://cdn.example.com/poster.jpg"/>`, "https://cdn.example.com/poster.jpg"}, {`<div>No</div>`, ""}} {
		assert.Equal(t, tt[1], extractPosterURL(mustDoc(t, tt[0]), tt[0], base))
	}
	for _, tt := range [][2]string{{`<a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a>`, base + "/vodimages/gallery/large/ipx123/cover.jpg"}, {`<div>/vodimages/gallery/large/ipx123/cover.jpg</div>`, base + "/vodimages/gallery/large/ipx123/cover.jpg"}, {`<div>No</div>`, ""}} {
		assert.Equal(t, tt[1], extractCoverURL(mustDoc(t, tt[0]), tt[0], base))
	}
	assert.Equal(t, base+"/vodimages/gallery/large/fixture.jpg", extractCoverURL(mustDoc(t, `<html></html>`), `script vodimages/gallery/large/fixture.jpg`, base))
	assert.Equal(t, []string{base + "/vodimages/screenshot/large/fixture.jpg", base + "/vodimages/gallery/large/fixture/001.webp"},
		extractScreenshotURLs(mustDoc(t, `<html></html>`), `href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' src='https://www.aventertainments.com/vodimages/gallery/large/fixture/001.webp'`, base, true))

	const shotBase = "https://example.invalid/detail/"
	const shotContent = `<a class="lightbox" href=" "></a><a class="lightbox" href="/vodimages/screenshot/large/first.webp"></a><a class="lightbox" href="https://example.invalid/vodimages/screenshot/large/first.webp"></a><a class="lightbox" href="/vodimages/screenshot/large/second.jpg"></a><img src="/vodimages/gallery/large/fixture/001.webp"><img src="https://example.invalid/vodimages/gallery/large/fixture/001.webp">`
	shotDoc := mustDoc(t, shotContent)
	std := []string{"https://example.invalid/vodimages/screenshot/large/first.webp", "https://example.invalid/vodimages/screenshot/large/second.jpg"}
	assert.Equal(t, std, extractScreenshotURLs(shotDoc, shotContent, shotBase, false))
	assert.Equal(t, append(std, "https://example.invalid/vodimages/gallery/large/fixture/001.webp"), extractScreenshotURLs(shotDoc, shotContent, shotBase, true))

	di := extractDetailInfo(mustDoc(t, `<div class="section-title"><h1>IPX-123 - Title</h1></div><div class="product-info-block-rev"><div class="single-info"><span class="title">商品番号</span><span class="value">IPX-123</span><span class="tag-title">IPX-123</span></div><div class="single-info"><span class="title">発売日</span><span class="value">03/15/2024</span></div><div class="single-info"><span class="title">収録時間</span><span class="value">120 分</span></div><div class="single-info"><span class="title">スタジオ</span><span class="value"><a href="#">Test Studio</a></span></div><div class="single-info"><span class="title">カテゴリ</span><span class="value-category"><a href="#">Action</a><a href="#">Drama</a></span></div><div class="single-info"><span class="title">主演女優</span><span class="value"><a href="/ppv_actressdetail/1">A1</a><a href="/ppv_actressdetail/2">A2</a></span></div></div>`))
	assert.Equal(t, []string{"IPX-123 - Title", "IPX-123", "03/15/2024", "120 分", "Test Studio"}, []string{di.Title, di.ProductID, di.ReleaseDateRaw, di.RuntimeRaw, di.Studio})
	assert.Equal(t, []string{"Action", "Drama"}, di.Categories)
	assert.Len(t, di.Actresses, 2)

	assert.Equal(t, []string{base + "/ppv/detail/123/1/1/new_detail", base + "/ppv/detail/456/2/1/new_detail"}, extractDetailLinks(`<a href="/ppv/detail/123/1/1/new_detail">1</a><a href="/ppv/detail/456/2/1/new_detail">2</a><a href="/ppv/search?keyword=ipx">S</a><a href="https://external.com">E</a>`, base))
	assert.Equal(t, []string{base + "/ppv/detail/12345/"}, extractDetailLinks(`<a href=" ">e</a><a href="/ppv/detail/12345/">1</a><a href="/ppv/detail/12345/">d</a>`, base))
	assert.Empty(t, extractDetailLinks(strings.Repeat("<dl>", 511), base))

	fullHTML := `<html><head><title>IPX-123 - Test Title</title></head><body><span class="tag-title">IPX-123</span><h1 class="section-title">Test Title</h1><div class="product-info-block-rev"><div class="single-info"><span class="title">商品番号</span><span class="value">IPX-123</span></div><div class="single-info"><span class="title">発売日</span><span class="value">2024-03-15</span></div><div class="single-info"><span class="title">収録時間</span><span class="value">120 分</span></div><div class="single-info"><span class="title">スタジオ</span><span class="value"><a href="#">Test Studio</a></span></div></div><div class="product-description">Test desc</div><div class="value-category"><a href="#">Action</a></div><div class="single-info"><span class="title">主演女優</span><span class="value"><a href="/ppv_actressdetail/1">田中愛</a></span></div><div id="PlayerCover"><img src="/vodimages/xlarge/poster.jpg"/></div><a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a><a href="/vodimages/screenshot/large/ipx123/screenshot.jpg" class="lightbox"></a></body></html>`
	parsed := parseDetailPage(mustDoc(t, fullHTML), fullHTML, base+"/ppv/detail/123", "IPX-123", "en", false)
	assert.Equal(t, []string{"aventertainment", "IPX-123", "Test Studio", "Test desc"}, []string{parsed.Source, parsed.ID, parsed.Maker, parsed.Description})
	assert.Contains(t, parsed.Title, "Test Title")
	assert.Equal(t, []string{"Action"}, parsed.Genres)
	assert.Equal(t, []models.ActressInfo{{JapaneseName: "田中愛"}}, parsed.Actresses)
	assert.NotNil(t, parsed.ReleaseDate)
	assert.Equal(t, 120, parsed.Runtime)
	assert.Equal(t, 90, parseRuntime("90"))
	assert.Zero(t, parseRuntime(""))
	assert.Equal(t, "Test Studio", findMaker(`<span class="title">Studio</span><span class="value"><a href="/ppv/studio?id=1">Test Studio</a></span>`))
	assert.Equal(t, "2024/01/15", findDate(`発売日</span><span class="value">2024/01/15</span>`))
	assert.Empty(t, findDate("no date"))
	rtHTML := `<span class="title">収録時間</span><span class="value">1:30</span><meta property="og:title" content="Title">`
	assert.Equal(t, 90, ParseHTML(mustDoc(t, rtHTML), rtHTML, base+"/ppv/detail/123", "en", false).Runtime)

	s := &scraper{language: "ja"}
	res, err := s.ParseHTML(mustDoc(t, `<title>Example - AV Entertainment</title><div class="product-description">Meaningful<script>bad()</script><style>bad</style><a data-target="#more">Read more</a></div>`), base+"/ppv/detail/ABP-123/")
	require.NoError(t, err)
	assert.Equal(t, []string{"Meaningful", "ja"}, []string{res.Description, res.Language})
	assert.Equal(t, "http://%", s.applyLanguage("http://%"))
	assert.Contains(t, s.applyLanguage(base+"/ppv/detail/12345/?languageID=1"), "languageID=2")
	s.language = "en"
	assert.Contains(t, s.applyLanguage(base+"/ppv/detail/12345/?languageID=2"), "languageID=1")
	assert.Equal(t, []models.ActressInfo{{FirstName: "Solo"}, {FirstName: "Ada", LastName: "Van Example"}, {JapaneseName: "花子"}, {FirstName: "\u200b"}},
		extractActresses(mustDoc(t, `<a href="/ppv/idoldetail/1">&#x3000;&nbsp;&#9;</a><a href="/ppv/idoldetail/1"> Solo </a><a href="/ppv/idoldetail/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/ppv/idoldetail/1">花子</a><a href="/ppv/idoldetail/1">Solo</a><a href="/ppv/idoldetail/1">&#x200b;</a>`).Selection))
}

func TestGetURLErrorPaths(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newAVEScraper("https://ave.local", nil, true).GetURL(ctx, "STARS-123")
	require.ErrorIs(t, err, context.Canceled)
	for _, status := range []int{403, 451, 429, 503} {
		var hits atomic.Int32
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(status) })
		_, err := newAVEScraper(srv.URL, nil, true).GetURL(context.Background(), "STARS-123")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, status, se.StatusCode)
		if status != 503 {
			assert.Equal(t, int32(1), hits.Load())
		}
	}
	var cfHits atomic.Int32
	cfSrv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		cfHits.Add(1)
		_, _ = w.Write([]byte(`<title>Just a moment...</title>Checking your browser before accessing`))
	})
	_, err = newAVEScraper(cfSrv.URL, nil, true).GetURL(context.Background(), "STARS-123")
	assertErrKind(t, err, models.ScraperErrorKindBlocked)
	assert.Equal(t, int32(1), cfHits.Load())
	for _, tc := range []struct {
		err     error
		wantSub string
	}{{errors.New("network unreachable"), "network unreachable"}, {context.DeadlineExceeded, ""}} {
		_, err := newAVEScraper("https://ave.local", roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, tc.err }), true).GetURL(context.Background(), "STARS-123")
		if tc.wantSub != "" {
			require.ErrorContains(t, err, tc.wantSub)
		} else {
			require.ErrorIs(t, err, tc.err)
		}
	}
	for _, mode := range []string{"403", "503", "cancel"} {
		cctx, ccancel := context.WithCancel(context.Background())
		var hits atomic.Int32
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/ppv/search") {
				_, _ = w.Write([]byte(`<a href="/ppv/detail/1001">1</a><a href="/ppv/detail/1002">2</a>`))
				return
			}
			hit := hits.Add(1)
			if mode == "cancel" && hit == 1 {
				_, _ = w.Write([]byte(`Other`))
				ccancel()
				return
			}
			if mode == "403" {
				w.WriteHeader(403)
				return
			}
			w.WriteHeader(503)
		})
		_, err := newAVEScraper(srv.URL, nil, true).GetURL(cctx, "STARS-123")
		ccancel()
		if mode == "cancel" {
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, int32(1), hits.Load())
			continue
		}
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		want := 503
		if mode == "403" {
			want = 403
			assert.Equal(t, int32(1), hits.Load())
		}
		assert.Equal(t, want, se.StatusCode)
	}
	bctx, bcancel := context.WithCancel(context.Background())
	defer bcancel()
	var bHits atomic.Int32
	_, err = newAVEScraper("https://ave.local", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/ppv/search") {
			return htmlResp(r, 200, `<a href="/ppv/detail/1001">1</a><a href="/ppv/detail/1002">2</a>`), nil
		}
		bHits.Add(1)
		resp := htmlResp(r, 200, "")
		resp.Body = &cancelOnCloseBody{ReadCloser: io.NopCloser(strings.NewReader(`Other`)), onClose: bcancel}
		return resp, nil
	}), true).GetURL(bctx, "STARS-123")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), bHits.Load())
}

func TestSearchIDGuardsAndErrors(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html></html>"))
	})
	_, err := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: srv.URL}, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-123")
	assert.ErrorContains(t, err, "not found")
	for _, tc := range []struct {
		req, wantID string
		listed      []string
		wantIdx     int
	}{
		{"ABC-123", "", []string{"ABC-999"}, 0}, {"PBD-123", "", []string{"CWPBD-123"}, 0},
		{"ARS-123", "", []string{"STARS-123"}, 0}, {"MIX-100", "", []string{"AMIX-100"}, 0},
		{"S2M-055", "", []string{"S2M-056"}, 0}, {"S2M-055", "", []string{"S2MBD-055"}, 0},
		{"n1234", "", []string{"n1235"}, 0}, {"10mu_020326_01", "", []string{"10mu_020326_02"}, 0},
		{"10mu_020326_01", "", []string{"1pon_020326_01"}, 0}, {"LUXU-1500", "", []string{"259LUXU-1500", "300LUXU-1500"}, 0},
		{"IPX-535", "", []string{"IPX-535HD"}, 0}, {"12345", "", []string{"ABC-999"}, 0},
		{"S2M-055", "S2M-055", []string{"S2M-056", "S2M-055"}, 1}, {"S2MBD-012", "S2MBD-012", []string{"S2MBD-012"}, 0},
		{"MCB3DBD-25", "MCB3DBD-25", []string{"MCB3DBD-25"}, 0}, {"CW3D2BD-12", "CW3D2BD-12", []string{"CW3D2BD-12"}, 0},
		{"n1234", "N1234", []string{"n1235", "n1234"}, 1}, {"n1234", "N1234", []string{"N1234"}, 0},
		{"N1234", "N01234", []string{"n01234"}, 0}, {"10mu_020326_01", "10MU-020326-01", []string{"10mu_020326_02", "10mu_020326_01"}, 1},
		{"10mu_020326_01", "10MU-020326-01", []string{"10MU-020326-01"}, 0}, {"pacopa_020326_123", "PACOPA-020326-123", []string{"pacopa_020326_123"}, 0},
		{"heyzo_hd_1234", "HEYZO-HD-1234", []string{"heyzo_hd_1234"}, 0}, {"IPX-535", "IPX-535", []string{"IPX-535"}, 0},
		{"IPX-535", "IPX-00535", []string{"IPX-00535"}, 0}, {"SKYHD-123", "SKYHD-123", []string{"SKYHD-123"}, 0},
		{"HEYZO-1234", "HEYZO-1234", []string{"HEYZO-1234"}, 0}, {"1pon_020326_001", "1PON-020326-001", []string{"1PON-020326-001"}, 0},
		{"carib_020326_001", "CARIB-020326-001", []string{"CARIB-020326-001"}, 0}, {"050419_844-1pon-1080p", "1PON-050419-844", []string{"1PON-050419-844"}, 0},
		{"021226_001-carib-720p", "CARIB-021226-001", []string{"CARIB-021226-001"}, 0}, {"259LUXU-1500", "259LUXU-1500", []string{"ABC-999", "259LUXU-1500"}, 1},
		{"259LUXU-1500", "259LUXU-1500", []string{"LUXU-1500", "259LUXU-1500"}, 1}, {"259LUXU-1500", "LUXU-1500", []string{"ABC-999", "LUXU-1500"}, 1},
		{"LUXU-1500", "259LUXU-1500", []string{"ABC-999", "259LUXU-1500"}, 1}, {"dl-IPX-123", "IPX-123", []string{"IPX-123"}, 0},
		{"IPX-123", "IPX-123", []string{"dl-IPX-123"}, 0}, {"st_SSIS-001", "SSIS-001", []string{"SSIS-001"}, 0},
		{"DL_CWPBD-163", "CWPBD-163", []string{"CWPBD-163"}, 0}, {"CWPBD-163", "CWPBD-163", []string{"DL_CWPBD-163"}, 0},
		{"IPX-535HD", "IPX-535HD", []string{"IPX-535", "IPX-535HD"}, 1}, {"IPX-535H", "IPX-535HD", []string{"IPX-535HD"}, 0},
		{"PBD-123", "PBD-123", []string{"CWPBD-123", "PBD-123"}, 1}, {"ST-001", "ST-001", []string{"ST-001"}, 0},
		{"DL-123", "DL-123", []string{"DL-123"}, 0},
	} {
		res, err := newAVEProxyScraper(aveIDGuardServer(t, tc.listed...), true).Search(context.Background(), tc.req)
		if tc.wantID == "" {
			require.Nil(t, res, tc.req)
			assertErrKind(t, err, models.ScraperErrorKindNotFound)
			continue
		}
		require.NoError(t, err, tc.req)
		require.Equal(t, tc.wantID, res.ID)
		require.Contains(t, res.SourceURL, fmt.Sprintf("/ppv/detail/%d/", 1000+tc.wantIdx))
	}
	for _, status := range []int{0, 502} {
		calls := 0
		res, err := newAVEScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if status == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return htmlResp(req, status, ""), nil
		}), true).Search(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/")
		require.Nil(t, res)
		require.Equal(t, 1, calls)
		if status == 0 {
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		} else {
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			require.Equal(t, status, se.StatusCode)
		}
	}
}

func TestScrapeURLAndHTMLAdapterAndNesting(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = fmt.Fprint(w, `<html><body>some content</body></html>`)
	})
	res, err := newAVEProxyScraper(srv, true).ScrapeURL(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/1/1/new_detail?item_no=1pon-012345-001")
	require.NoError(t, err)
	assert.Equal(t, "aventertainment", res.Source)
	_, err = newAVEProxyScraper(srv, true).ScrapeURL(context.Background(), "https://example.com/test")
	require.ErrorContains(t, err, "not handled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newAVEProxyScraper(srv, true).ScrapeURL(ctx, "https://www.aventertainments.com/ppv/detail/123/1/1/new_detail")
	require.Error(t, err)
	_, err = newAVEProxyScraper(srv, false).Search(context.Background(), "ABC-123")
	require.ErrorContains(t, err, "disabled")
	_, err = newAVEProxyScraper(srv, true).GetURL(context.Background(), "")
	require.ErrorContains(t, err, "cannot be empty")

	const sourceURL, coverURL = "https://www.aventertainments.com/ppv/detail/IPX123/", "https://www.aventertainments.com/vodimages/gallery/large/ipx123/cover.jpg"
	doc := mustDoc(t, `<title>Script cover movie - AV Entertainment</title><span class="tag-title">IPX123</span><div class="product-description">Description remains intact.</div><script>const coverMarkup = "<a class='lightbox' href='`+coverURL+`'>Cover</a>";</script>`)
	require.Zero(t, doc.Find("a.lightbox, #PlayerCover img, meta[property='og:image']").Length())
	s := newScraper(&models.ScraperSettings{Language: "ja", ScrapeBonusScreens: true}, nil, models.FlareSolverrConfig{})
	s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unexpected request") }))
	var parser models.HTMLParser = s
	got, err := parser.ParseHTML(doc, sourceURL)
	require.NoError(t, err)
	assert.Equal(t, []string{"IPX123", "IPX123", "ja", "Script cover movie", "Description remains intact.", coverURL, coverURL},
		[]string{got.ID, got.ContentID, got.Language, got.Title, got.Description, got.CoverURL, got.PosterURL})
	require.True(t, got.ShouldCropPoster)
	require.Empty(t, got.ScreenshotURL)

	root := &html.Node{Type: html.DocumentNode}
	invalid := &html.Node{Type: html.ErrorNode}
	root.AppendChild(invalid)
	var ep models.HTMLParser = newScraper(&models.ScraperSettings{Language: "en"}, nil, models.FlareSolverrConfig{})
	got, err = ep.ParseHTML(goquery.NewDocumentFromNode(root), sourceURL)
	require.Nil(t, got)
	require.ErrorContains(t, err, "aventertainment: failed to render document to HTML")
	require.Same(t, invalid, root.FirstChild)

	deep := strings.Repeat("<dl>", 511)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		calls := 0
		ns := newAVEScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) { calls++; return htmlResp(req, 200, deep), nil }), true)
		if search {
			res, err = ns.Search(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
		} else {
			res, err = ns.ScrapeURL(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
		}
		require.Nil(t, res)
		require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
		require.Equal(t, 1, calls)
	}
}

func TestDownloadItemPrefix(t *testing.T) {
	page := func(item string) string {
		return `<div class="product-info-block-rev"><div class="single-info"><span class="title">Item#</span> <span class="tag-title">` + item + ` </span></div><div class="single-info"><span class="title">Series</span> <span class="value"><a href="/ppv/series?series=1849">Debut</a></span></div></div>`
	}
	for item, want := range map[string]string{
		"DLSMBD-115": "SMBD-115", "DL1pon_020326_001": "1PON-020326-001", "DLcarib_122526-001": "CARIB-122526-001",
		"DL3D-CW3D2BD-04": "3D-CW3D2BD-04", "DL_CWPBD-163": "CWPBD-163", "DL-123": "DL-123", "IPX-123": "IPX-123",
	} {
		t.Run(item, func(t *testing.T) {
			html := page(item)
			assert.Equal(t, want, extractCandidateID(html))
			res := parseDetailPage(mustDoc(t, html), html, "https://www.aventertainments.com/ppv/detail?pro=8823", "", "en", false)
			assert.Equal(t, want, res.ID)
			assert.Equal(t, "Debut", res.Series)
		})
	}
}

func TestPlaceholderDescription(t *testing.T) {
	assert.Empty(t, extractDescription(mustDoc(t, `<meta name="description" content="Site blurb"><div class="product-description"> -- </div>`)))
}

func TestTrailerURL(t *testing.T) {
	const page = `<html><body><div id="player"><video><source src="https://ppvclips02.aventertainments.com/01m3u8/DT-68/DT-68.m3u8" type="application/x-mpegurl" /></video></div></body></html>`
	for html, want := range map[string]string{page: "https://ppvclips02.aventertainments.com/01m3u8/DT-68/DT-68.m3u8", "<html></html>": ""} {
		assert.Equal(t, want, ParseHTML(mustDoc(t, html), html, "https://www.aventertainments.com/ppv/detail?pro=31703", "en", false).TrailerURL)
	}
}
