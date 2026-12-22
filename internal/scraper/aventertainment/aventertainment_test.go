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

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}

func testSettings(enabled bool) models.ScraperSettings {
	return models.ScraperSettings{Enabled: enabled, RateLimit: 0, UserAgent: "Test Agent"}
}

func mustDoc(t *testing.T, s string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(s))
	require.NoError(t, err)
	return doc
}

func htmlResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=UTF-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	return ts
}

func newAVETransportScraper(baseURL string, rt http.RoundTripper, enabled bool) *scraper {
	c := resty.New().SetRetryCount(0)
	if rt != nil {
		c.SetTransport(rt)
	}
	return &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      c,
			Enabled:     enabled,
			BaseURL:     baseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: enabled, Language: "en", BaseURL: baseURL},
		},
		language: "en",
	}
}

func newAVEHTTPTScraper(server *httptest.Server, enabled bool) *scraper {
	s := newAVETransportScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		p := req.Clone(req.Context())
		p.URL.Scheme, p.URL.Host, p.Host = "http", server.Listener.Addr().String(), server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(p)
	}), enabled)
	s.Client.SetTimeout(5 * time.Second)
	return s
}

func buildAVEDetailHTML(id, title, releaseDate, runtime, studio, desc string, genres, actresses []string) string {
	var gl, al strings.Builder
	for _, g := range genres {
		fmt.Fprintf(&gl, `<a href="/ppv/cat?cat_id=1">%s</a>`, g)
	}
	for _, a := range actresses {
		fmt.Fprintf(&al, `<a href="/ppv/idoldetail?id=1">%s</a>`, a)
	}
	cats := ""
	if gl.Len() > 0 {
		cats = `<div class="value-category">` + gl.String() + `</div>`
	}
	return fmt.Sprintf(`<html><head><title>%s - AV Entertainment</title><meta property="og:title" content="%s"/></head><body><div class="section-title"><h1>%s</h1></div><div class="product-info-block-rev"><div class="single-info"><span class="title">Product ID</span><span class="value">%s</span><span class="tag-title">%s</span></div><div class="single-info"><span class="title">Studio</span><span class="value"><a href="/ppv/studio?studio=1">%s</a></span></div><div class="single-info"><span class="title">Release Date</span><span class="value">%s</span></div><div class="single-info"><span class="title">Runtime</span><span class="value">%s</span></div><div class="single-info"><span class="title">Actress</span><span class="value">%s</span></div>%s</div><div class="product-description">%s</div><div id="PlayerCover"><img src="/vodimages/xlarge/test.jpg"/></div><a class="lightbox" href="/vodimages/screenshot/large/test-01.jpg">Screenshot</a></body></html>`, title, title, title, id, id, studio, releaseDate, runtime, al.String(), cats, desc)
}

func aveIDGuardServer(t *testing.T, detailIDs ...string) *httptest.Server {
	t.Helper()
	return newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		if r.URL.Path == "/ppv/search" {
			for i := range detailIDs {
				_, _ = fmt.Fprintf(w, `<a href="/ppv/detail/%d/">result</a>`, 1000+i)
			}
			return
		}
		for i, id := range detailIDs {
			if r.URL.Path == fmt.Sprintf("/ppv/detail/%d/", 1000+i) {
				_, _ = fmt.Fprint(w, buildAVEDetailHTML(id, "Title of "+id, "01/15/2024", "60 min", "Studio", "Desc", nil, nil))
				return
			}
		}
		http.NotFound(w, r)
	})
}

func TestNameProxyAndResolveQuery(t *testing.T) {
	st := testSettings(true)
	s := newScraper(&st, nil, models.FlareSolverrConfig{})
	assert.Equal(t, "aventertainment", s.Name())

	for _, tc := range []struct {
		host string
		want bool
	}{
		{"www.aventertainments.com", true},
		{"example.com", false},
		{"", false},
	} {
		_, _, ok := s.ResolveDownloadProxyForHost(tc.host)
		assert.Equal(t, tc.want, ok, tc.host)
	}

	for _, tt := range []struct {
		in, want string
		wantOk   bool
	}{
		{"IPX-123", "", false},
		{"1pon_020326_001", "1pon_020326_001", true},
		{"1pon-020326-001", "1pon_020326_001", true},
		{"carib_020326_001", "carib_020326_001", true},
		{"caribbean_020326_001", "carib_020326_001", true},
		{"CARIB_020326_001", "carib_020326_001", true},
		{"050419_844-1pon-1080p", "1pon_050419_844", true},
		{"021226_001-carib-720p", "carib_021226_001", true},
		{"050419_844", "1pon_050419_844", true},
		{"", "", false},
		{"/path/to/1pon_020326_001.mp4", "1pon_020326_001", true},
		{`C:\Videos\carib_020326_001.avi`, "carib_020326_001", true},
		{"1pon_020326_001.mp4", "1pon_020326_001", true},
	} {
		t.Run(tt.in, func(t *testing.T) {
			got, ok := s.ResolveSearchQuery(tt.in)
			assert.Equal(t, tt.wantOk, ok)
			assert.Equal(t, tt.want, got)
		})
	}

	id, err := s.ExtractIDFromURL("https://www.aventertainments.com/ppv/detail/12345")
	require.NoError(t, err)
	assert.NotEmpty(t, id)
	id, err = s.ExtractIDFromURL("https://www.aventertainment.com/product/AB-123/")
	require.NoError(t, err)
	assert.NotEmpty(t, id)
	_, err = s.ExtractIDFromURL("://invalid")
	require.Error(t, err)
}

func TestExtractorsAndParsers(t *testing.T) {
	const base = "https://www.aventertainments.com"

	for _, tt := range []struct{ html, want string }{
		{`<div class="product-description">This is the product description.</div>`, "This is the product description."},
		{`<div class="product-detail"><div class="description">Detailed description here.</div></div>`, "Detailed description here."},
		{`<div class="value-description">Value description text.</div>`, "Value description text."},
		{`<meta name="description" content="Meta description content">`, "Meta description content"},
		{`<div class="product-description"></div>`, ""},
		{`<div class="product-description">Real text<script>var x=1;</script>More text</div>`, "Real textMore text"},
		{`<meta name="description" content=""><title>No description</title>`, ""},
	} {
		assert.Equal(t, tt.want, extractDescription(mustDoc(t, tt.html)))
	}

	for _, tt := range []struct {
		html string
		want []string
	}{
		{`<div class="value-category"><a href="#">Action</a><a href="#">Romance</a><a href="#">Drama</a></div>`, []string{"Action", "Romance", "Drama"}},
		{`<div><a href="/cat?cat_id=123">Horror</a></div>`, []string{"Horror"}},
		{`<div><a href="/genre?dept=456">Comedy</a></div>`, []string{"Comedy"}},
		{`<div class="value-category"><a href="#">Action</a><a href="#">Action</a><a href="#">Romance</a></div>`, []string{"Action", "Romance"}},
		{`<div></div>`, []string{}},
	} {
		assert.Equal(t, tt.want, extractGenres(mustDoc(t, tt.html).Selection))
	}
	assert.Empty(t, extractGenres(nil))
	assert.Nil(t, extractActresses(nil))

	for _, tt := range []struct{ html, want string }{
		{`<div><img id="PlayerCover" src="/vodimages/xlarge/ipx123.jpg"/></div>`, base + "/vodimages/xlarge/ipx123.jpg"},
		{`<meta property="og:image" content="https://cdn.example.com/poster.jpg"/>`, "https://cdn.example.com/poster.jpg"},
		{`<div>No poster info</div>`, ""},
	} {
		assert.Equal(t, tt.want, extractPosterURL(mustDoc(t, tt.html), tt.html, base))
	}
	for _, tt := range []struct{ html, want string }{
		{`<a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a>`, base + "/vodimages/gallery/large/ipx123/cover.jpg"},
		{`<div>link to /vodimages/gallery/large/ipx123/cover.jpg here</div>`, base + "/vodimages/gallery/large/ipx123/cover.jpg"},
		{`<div>No cover info</div>`, ""},
	} {
		assert.Equal(t, tt.want, extractCoverURL(mustDoc(t, tt.html), tt.html, base))
	}
	assert.Equal(t, base+"/vodimages/gallery/large/fixture.jpg", extractCoverURL(mustDoc(t, `<html></html>`), `script has vodimages/gallery/large/fixture.jpg`, base))
	assert.Equal(t,
		[]string{base + "/vodimages/screenshot/large/fixture.jpg", base + "/vodimages/gallery/large/fixture/001.webp"},
		extractScreenshotURLs(mustDoc(t, `<html></html>`), `href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' href='https://www.aventertainments.com/vodimages/screenshot/large/fixture.jpg' src='https://www.aventertainments.com/vodimages/gallery/large/fixture/001.webp'`, base, true),
	)

	const shotBase = "https://example.invalid/detail/"
	const shotContent = `<a class="lightbox" href=" "></a><a class="lightbox" href="/vodimages/screenshot/large/first.webp"></a><a class="lightbox" href="https://example.invalid/vodimages/screenshot/large/first.webp"></a><a class="lightbox" href="/vodimages/screenshot/large/second.jpg"></a><img src="/vodimages/gallery/large/fixture/001.webp"><img src="https://example.invalid/vodimages/gallery/large/fixture/001.webp">`
	shotDoc := mustDoc(t, shotContent)
	std := []string{"https://example.invalid/vodimages/screenshot/large/first.webp", "https://example.invalid/vodimages/screenshot/large/second.jpg"}
	assert.Equal(t, std, extractScreenshotURLs(shotDoc, shotContent, shotBase, false))
	assert.Equal(t, append(std, "https://example.invalid/vodimages/gallery/large/fixture/001.webp"), extractScreenshotURLs(shotDoc, shotContent, shotBase, true))

	detailInfo := extractDetailInfo(mustDoc(t, `<div class="section-title"><h1>IPX-123 - Test Movie Title</h1></div><div class="product-info-block-rev"><div class="single-info"><span class="title">商品番号</span><span class="value">IPX-123</span><span class="tag-title">IPX-123</span></div><div class="single-info"><span class="title">発売日</span><span class="value">03/15/2024</span></div><div class="single-info"><span class="title">収録時間</span><span class="value">120 分</span></div><div class="single-info"><span class="title">スタジオ</span><span class="value"><a href="#">Test Studio</a></span></div><div class="single-info"><span class="title">カテゴリ</span><span class="value-category"><a href="#">Action</a><a href="#">Drama</a></span></div><div class="single-info"><span class="title">主演女優</span><span class="value"><a href="/ppv_actressdetail/1">Actress One</a><a href="/ppv_actressdetail/2">Actress Two</a></span></div></div>`))
	assert.Equal(t, "IPX-123 - Test Movie Title", detailInfo.Title)
	assert.Equal(t, "IPX-123", detailInfo.ProductID)
	assert.Equal(t, "03/15/2024", detailInfo.ReleaseDateRaw)
	assert.Equal(t, "120 分", detailInfo.RuntimeRaw)
	assert.Equal(t, "Test Studio", detailInfo.Studio)
	assert.Equal(t, []string{"Action", "Drama"}, detailInfo.Categories)
	assert.Len(t, detailInfo.Actresses, 2)

	assert.Equal(t, []string{base + "/ppv/detail/123/1/1/new_detail", base + "/ppv/detail/456/2/1/new_detail"},
		extractDetailLinks(`<a href="/ppv/detail/123/1/1/new_detail">1</a><a href="/ppv/detail/456/2/1/new_detail">2</a><a href="/ppv/search?keyword=ipx">S</a><a href="https://external.com">E</a>`, base))
	assert.Equal(t, []string{base + "/ppv/detail/12345/"},
		extractDetailLinks(`<a href=" ">empty</a><a href="/ppv/detail/12345/">one</a><a href="/ppv/detail/12345/">duplicate</a>`, base))
	assert.Empty(t, extractDetailLinks(strings.Repeat("<dl>", 511), base))

	fullHTML := `<html><head><title>IPX-123 - Test Title</title></head><body><span class="tag-title">IPX-123</span><h1 class="section-title">Test Title</h1><div class="product-info-block-rev"><div class="single-info"><span class="title">商品番号</span><span class="value">IPX-123</span></div><div class="single-info"><span class="title">発売日</span><span class="value">2024-03-15</span></div><div class="single-info"><span class="title">収録時間</span><span class="value">120 分</span></div><div class="single-info"><span class="title">スタジオ</span><span class="value"><a href="#">Test Studio</a></span></div></div><div class="product-description">Test description text</div><div class="value-category"><a href="#">Action</a></div><div class="single-info"><span class="title">主演女優</span><span class="value"><a href="/ppv_actressdetail/1">田中愛</a></span></div><div id="PlayerCover"><img src="/vodimages/xlarge/poster.jpg"/></div><a href="/vodimages/gallery/large/ipx123/cover.jpg" class="lightbox"></a><a href="/vodimages/screenshot/large/ipx123/screenshot.jpg" class="lightbox"></a></body></html>`
	parsed := parseDetailPage(mustDoc(t, fullHTML), fullHTML, base+"/ppv/detail/123", "IPX-123", "en", false)
	assert.Equal(t, "aventertainment", parsed.Source)
	assert.Equal(t, "IPX-123", parsed.ID)
	assert.Contains(t, parsed.Title, "Test Title")
	assert.Equal(t, "Test Studio", parsed.Maker)
	assert.Equal(t, "Test description text", parsed.Description)
	assert.Equal(t, []string{"Action"}, parsed.Genres)
	require.Len(t, parsed.Actresses, 1)
	assert.Equal(t, "田中愛", parsed.Actresses[0].JapaneseName)
	assert.NotNil(t, parsed.ReleaseDate)
	assert.Equal(t, 120, parsed.Runtime)

	assert.Equal(t, 90, parseRuntime("90"))
	assert.Equal(t, 0, parseRuntime(""))
	assert.Equal(t, "Test Studio", findMaker(`<span class="title">Studio</span><span class="value"><a href="/ppv/studio?id=1">Test Studio</a></span>`))
	assert.Equal(t, "2024/01/15", findDate(`発売日</span><span class="value">2024/01/15</span>`))
	assert.Equal(t, "", findDate("no date here"))
	rtHTML := `<span class="title">収録時間</span><span class="value">1:30</span> <meta property="og:title" content="Title">`
	assert.Equal(t, 90, ParseHTML(mustDoc(t, rtHTML), rtHTML, base+"/ppv/detail/123", "en", false).Runtime)

	s := &scraper{language: "ja"}
	res, err := s.ParseHTML(mustDoc(t, `<title>Example - AV Entertainment</title><div class="product-description">Meaningful description<script>bad()</script><style>bad</style><a data-target="#more">Read more</a></div>`), base+"/ppv/detail/ABP-123/")
	require.NoError(t, err)
	assert.Equal(t, "Meaningful description", res.Description)
	assert.Equal(t, "ja", res.Language)
	assert.Equal(t, "http://%", s.applyLanguage("http://%"))
	assert.Contains(t, s.applyLanguage(base+"/ppv/detail/12345/?languageID=1"), "languageID=2")
	s.language = "en"
	assert.Contains(t, s.applyLanguage(base+"/ppv/detail/12345/?languageID=2"), "languageID=1")

	assert.Equal(t, []models.ActressInfo{{FirstName: "Solo"}, {FirstName: "Ada", LastName: "Van Example"}, {JapaneseName: "花子"}, {FirstName: "\u200b"}},
		extractActresses(mustDoc(t, `<a href="/ppv/idoldetail/1">&#x3000;&nbsp;&#9;</a><a href="/ppv/idoldetail/1"> Solo </a><a href="/ppv/idoldetail/1"> Ada&nbsp;Van&#x2009;Example </a><a href="/ppv/idoldetail/1">花子</a><a href="/ppv/idoldetail/1">Solo</a><a href="/ppv/idoldetail/1">&#x200b;</a>`).Selection))
}

func TestGetURLErrorPaths(t *testing.T) {
	t.Run("cancelled context before search", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := newAVETransportScraper("https://ave.local", nil, true).GetURL(ctx, "STARS-123")
		require.ErrorIs(t, err, context.Canceled)
	})
	for _, status := range []int{http.StatusForbidden, http.StatusUnavailableForLegalReasons, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run("search_"+http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
			})
			_, err := newAVETransportScraper(srv.URL, nil, true).GetURL(context.Background(), "STARS-123")
			se, ok := models.AsScraperError(err)
			require.True(t, ok)
			assert.Equal(t, status, se.StatusCode)
			if status != http.StatusServiceUnavailable {
				assert.Equal(t, int32(1), hits.Load())
			}
		})
	}
	t.Run("cloudflare challenge aborts", func(t *testing.T) {
		var hits atomic.Int32
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title><body>Checking your browser before accessing</body></html>`))
		})
		_, err := newAVETransportScraper(srv.URL, nil, true).GetURL(context.Background(), "STARS-123")
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindBlocked, se.Kind)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("transport and deadline errors", func(t *testing.T) {
		_, err := newAVETransportScraper("https://ave.local", roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network unreachable")
		}), true).GetURL(context.Background(), "STARS-123")
		require.ErrorContains(t, err, "network unreachable")
		_, err = newAVETransportScraper("https://ave.local", roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}), true).GetURL(context.Background(), "STARS-123")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	for _, mode := range []string{"403", "503", "cancel"} {
		t.Run("candidate_"+mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var hits atomic.Int32
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/ppv/search") {
					_, _ = w.Write([]byte(`<a href="/ppv/detail/1001">item1</a><a href="/ppv/detail/1002">item2</a>`))
					return
				}
				hit := hits.Add(1)
				if mode == "cancel" && hit == 1 {
					_, _ = w.Write([]byte(`<html><body>Other product</body></html>`))
					cancel()
					return
				}
				if mode == "403" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			_, err := newAVETransportScraper(srv.URL, nil, true).GetURL(ctx, "STARS-123")
			require.Error(t, err)
			if mode == "cancel" {
				assert.ErrorIs(t, err, context.Canceled)
				assert.Equal(t, int32(1), hits.Load())
			} else {
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				if mode == "403" {
					assert.Equal(t, http.StatusForbidden, se.StatusCode)
					assert.Equal(t, int32(1), hits.Load())
				} else {
					assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
				}
			}
		})
	}
	t.Run("cancel between candidates", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var hits atomic.Int32
		s := newAVETransportScraper("https://ave.local", roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/ppv/search") {
				return htmlResp(r, http.StatusOK, `<a href="/ppv/detail/1001">1</a><a href="/ppv/detail/1002">2</a>`), nil
			}
			hits.Add(1)
			resp := htmlResp(r, http.StatusOK, "")
			resp.Body = &cancelOnCloseBody{ReadCloser: io.NopCloser(strings.NewReader(`<html><body>Other</body></html>`)), onClose: cancel}
			return resp, nil
		}), true)
		_, err := s.GetURL(ctx, "STARS-123")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), hits.Load())
	})
}

func TestSearchIDGuardsAndErrors(t *testing.T) {
	t.Run("empty results not found", func(t *testing.T) {
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body></body></html>"))
		})
		st := testSettings(true)
		st.BaseURL = srv.URL
		_, err := newScraper(&st, nil, models.FlareSolverrConfig{}).Search(context.Background(), "IPX-123")
		assert.ErrorContains(t, err, "not found")
	})
	for _, tc := range []struct {
		name, req string
		listed    []string
	}{
		{"other title", "ABC-123", []string{"ABC-999"}},
		{"longer series", "PBD-123", []string{"CWPBD-123"}},
		{"ARS rejects STARS", "ARS-123", []string{"STARS-123"}},
		{"MIX rejects AMIX", "MIX-100", []string{"AMIX-100"}},
		{"S2M-055 rejects S2M-056", "S2M-055", []string{"S2M-056"}},
		{"S2M-055 rejects S2MBD-055", "S2M-055", []string{"S2MBD-055"}},
		{"n1234 rejects n1235", "n1234", []string{"n1235"}},
		{"10mu wrong seq", "10mu_020326_01", []string{"10mu_020326_02"}},
		{"10mu wrong site", "10mu_020326_01", []string{"1pon_020326_01"}},
		{"ambiguous prefix tie", "LUXU-1500", []string{"259LUXU-1500", "300LUXU-1500"}},
		{"suffix mismatch", "IPX-535", []string{"IPX-535HD"}},
		{"unparsed numeric", "12345", []string{"ABC-999"}},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			res, err := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true).Search(context.Background(), tc.req)
			require.Nil(t, res)
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "error %v", err)
			require.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
		})
	}
	for _, tc := range []struct {
		req, wantID string
		listed      []string
		wantIdx     int
	}{
		{"S2M-055", "S2M-055", []string{"S2M-056", "S2M-055"}, 1},
		{"S2MBD-012", "S2MBD-012", []string{"S2MBD-012"}, 0},
		{"MCB3DBD-25", "MCB3DBD-25", []string{"MCB3DBD-25"}, 0},
		{"CW3D2BD-12", "CW3D2BD-12", []string{"CW3D2BD-12"}, 0},
		{"n1234", "N1234", []string{"n1235", "n1234"}, 1},
		{"n1234", "N1234", []string{"N1234"}, 0},
		{"N1234", "N01234", []string{"n01234"}, 0},
		{"10mu_020326_01", "10MU-020326-01", []string{"10mu_020326_02", "10mu_020326_01"}, 1},
		{"10mu_020326_01", "10MU-020326-01", []string{"10MU-020326-01"}, 0},
		{"pacopa_020326_123", "PACOPA-020326-123", []string{"pacopa_020326_123"}, 0},
		{"heyzo_hd_1234", "HEYZO-HD-1234", []string{"heyzo_hd_1234"}, 0},
		{"IPX-535", "IPX-535", []string{"IPX-535"}, 0},
		{"IPX-535", "IPX-00535", []string{"IPX-00535"}, 0},
		{"SKYHD-123", "SKYHD-123", []string{"SKYHD-123"}, 0},
		{"HEYZO-1234", "HEYZO-1234", []string{"HEYZO-1234"}, 0},
		{"1pon_020326_001", "1PON-020326-001", []string{"1PON-020326-001"}, 0},
		{"carib_020326_001", "CARIB-020326-001", []string{"CARIB-020326-001"}, 0},
		{"050419_844-1pon-1080p", "1PON-050419-844", []string{"1PON-050419-844"}, 0},
		{"021226_001-carib-720p", "CARIB-021226-001", []string{"CARIB-021226-001"}, 0},
		{"259LUXU-1500", "259LUXU-1500", []string{"ABC-999", "259LUXU-1500"}, 1},
		{"259LUXU-1500", "259LUXU-1500", []string{"LUXU-1500", "259LUXU-1500"}, 1},
		{"259LUXU-1500", "LUXU-1500", []string{"ABC-999", "LUXU-1500"}, 1},
		{"LUXU-1500", "259LUXU-1500", []string{"ABC-999", "259LUXU-1500"}, 1},
		{"dl-IPX-123", "IPX-123", []string{"IPX-123"}, 0},
		{"IPX-123", "IPX-123", []string{"dl-IPX-123"}, 0},
		{"st_SSIS-001", "SSIS-001", []string{"SSIS-001"}, 0},
		{"DL_CWPBD-163", "CWPBD-163", []string{"CWPBD-163"}, 0},
		{"CWPBD-163", "CWPBD-163", []string{"DL_CWPBD-163"}, 0},
		{"IPX-535HD", "IPX-535HD", []string{"IPX-535", "IPX-535HD"}, 1},
		{"IPX-535H", "IPX-535HD", []string{"IPX-535HD"}, 0},
		{"PBD-123", "PBD-123", []string{"CWPBD-123", "PBD-123"}, 1},
		{"ST-001", "ST-001", []string{"ST-001"}, 0},
		{"DL-123", "DL-123", []string{"DL-123"}, 0},
	} {
		t.Run("match_"+tc.req+"_"+tc.wantID, func(t *testing.T) {
			res, err := newAVEHTTPTScraper(aveIDGuardServer(t, tc.listed...), true).Search(context.Background(), tc.req)
			require.NoError(t, err)
			require.Equal(t, tc.wantID, res.ID)
			require.Contains(t, res.SourceURL, fmt.Sprintf("/ppv/detail/%d/", 1000+tc.wantIdx))
		})
	}
	for _, tc := range []struct {
		name         string
		status       int
		transportErr bool
	}{
		{"non-success status", http.StatusBadGateway, false},
		{"read failure", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newAVETransportScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if tc.transportErr {
					return nil, io.ErrUnexpectedEOF
				}
				return htmlResp(req, tc.status, ""), nil
			}), true)
			res, err := s.Search(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/")
			require.Nil(t, res)
			require.Equal(t, 1, calls)
			if tc.transportErr {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				se, ok := models.AsScraperError(err)
				require.True(t, ok)
				require.Equal(t, tc.status, se.StatusCode)
			}
		})
	}
}

func TestScrapeURLAndHTMLAdapterAndNesting(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = fmt.Fprint(w, `<html><body>some content</body></html>`)
	})
	res, err := newAVEHTTPTScraper(srv, true).ScrapeURL(context.Background(), "https://www.aventertainments.com/ppv/detail/12345/1/1/new_detail?item_no=1pon-012345-001")
	require.NoError(t, err)
	assert.Equal(t, "aventertainment", res.Source)
	_, err = newAVEHTTPTScraper(srv, true).ScrapeURL(context.Background(), "https://example.com/test")
	require.ErrorContains(t, err, "not handled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = newAVEHTTPTScraper(srv, true).ScrapeURL(ctx, "https://www.aventertainments.com/ppv/detail/123/1/1/new_detail")
	require.Error(t, err)
	_, err = newAVEHTTPTScraper(srv, false).Search(context.Background(), "ABC-123")
	require.ErrorContains(t, err, "disabled")
	_, err = newAVEHTTPTScraper(srv, true).GetURL(context.Background(), "")
	require.ErrorContains(t, err, "cannot be empty")

	t.Run("HTML adapter preserves script cover", func(t *testing.T) {
		const sourceURL = "https://www.aventertainments.com/ppv/detail/IPX123/"
		const coverURL = "https://www.aventertainments.com/vodimages/gallery/large/ipx123/cover.jpg"
		doc := mustDoc(t, `<html><head><title>Script cover movie - AV Entertainment</title></head><body><span class="tag-title">IPX123</span><div class="product-description">Description remains intact.</div><script>const coverMarkup = "<a class='lightbox' href='`+coverURL+`'>Cover</a>";</script></body></html>`)
		require.Zero(t, doc.Find("a.lightbox, #PlayerCover img, meta[property='og:image']").Length())
		s := newScraper(&models.ScraperSettings{Language: "ja", ScrapeBonusScreens: true}, nil, models.FlareSolverrConfig{})
		s.Client.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("unexpected fixture request")
		}))
		var parser models.HTMLParser = s
		got, err := parser.ParseHTML(doc, sourceURL)
		require.NoError(t, err)
		require.Equal(t, "IPX123", got.ID)
		require.Equal(t, "IPX123", got.ContentID)
		require.Equal(t, "ja", got.Language)
		require.Equal(t, "Script cover movie", got.Title)
		require.Equal(t, "Description remains intact.", got.Description)
		require.Equal(t, coverURL, got.CoverURL)
		require.Equal(t, coverURL, got.PosterURL)
		require.True(t, got.ShouldCropPoster)
		require.Empty(t, got.ScreenshotURL)
	})

	t.Run("HTML adapter rejects unrenderable document", func(t *testing.T) {
		root := &html.Node{Type: html.DocumentNode}
		invalid := &html.Node{Type: html.ErrorNode}
		root.AppendChild(invalid)
		s := newScraper(&models.ScraperSettings{Language: "en"}, nil, models.FlareSolverrConfig{})
		var parser models.HTMLParser = s
		got, err := parser.ParseHTML(goquery.NewDocumentFromNode(root), "https://www.aventertainments.com/ppv/detail/IPX123/")
		require.Nil(t, got)
		require.ErrorContains(t, err, "aventertainment: failed to render document to HTML")
		require.Same(t, invalid, root.FirstChild)
	})

	deep := strings.Repeat("<dl>", 511)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(strings.Repeat("<dl>", 510)))
	require.NoError(t, err)
	_, err = goquery.NewDocumentFromReader(strings.NewReader(deep))
	require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
	for _, search := range []bool{false, true} {
		t.Run(map[bool]string{false: "nesting_direct", true: "nesting_search"}[search], func(t *testing.T) {
			calls := 0
			s := newAVETransportScraper("https://www.aventertainments.com", roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return htmlResp(req, 200, deep), nil
			}), true)
			if search {
				res, err = s.Search(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
			} else {
				res, err = s.ScrapeURL(context.Background(), "https://www.aventertainments.com/product_lists.aspx?item_no=ABC-123")
			}
			require.Nil(t, res)
			require.ErrorContains(t, err, "open stack of elements exceeds 512 nodes")
			require.Equal(t, 1, calls)
		})
	}
}
