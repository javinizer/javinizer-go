package libredmm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearch_APIv1_FullResponse(t *testing.T) {
	const rawBody = `{
		"movie": {
			"code": "IPX-535",
			"base_code": "IPX-535",
			"work_anchor": "1219",
			"pseudo_code": "IPX-535~1219",
			"title": "サンプルタイトル 桜空もも",
			"release_date": "2020-09-13",
			"runtime_minutes": 119,
			"description": "作品の説明テキスト",
			"cover": {
				"url": "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg",
				"thumb_url": "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535ps.jpg",
				"source": "large",
				"width": 800,
				"height": 538,
				"kind": "jacket"
			},
			"sample_images": [
				"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg",
				"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg"
			],
			"sample_images_small": [
				"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg"
			],
			"review": {
				"average": 4.75,
				"count": 60
			},
			"actresses": [
				{
					"id": 1039157,
					"name": "桜空もも",
					"ruby": "さくらもも",
					"image_url": "https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg"
				}
			],
			"makers": [{"id": 1219, "name": "アイデアポケット"}],
			"labels": [{"id": 1561, "name": "ティッシュ"}],
			"series": [{"id": 201541, "name": "いきなりSEX"}],
			"directors": [{"id": 108180, "name": "ZAMPA"}],
			"genres": [{"id": 79015, "name": "4K"}, {"id": 6533, "name": "ハイビジョン"}],
			"products": [
				{
					"content_id": "9ipx535",
					"service": "mono",
					"floor": "dvd",
					"url": "https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=9ipx535/",
					"preferred": false
				},
				{
					"content_id": "ipx00535",
					"service": "digital",
					"floor": "videoa",
					"url": "https://video.dmm.co.jp/av/content/?id=ipx00535",
					"preferred": true
				}
			]
		}
	}`

	var requestedPaths []string
	posterBytes := posterFixture(t, 600, 800)
	client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path == "/api/v1/movies/ipx00535":
			requestedPaths = append(requestedPaths, req.URL.Path)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type":     []string{"application/json"},
					"Content-Location": []string{"/api/v1/movies/IPX-535"},
				},
				Body:    io.NopCloser(strings.NewReader(rawBody)),
				Request: req,
			}, nil
		case strings.HasSuffix(req.URL.Path, "ps.jpg"):
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"image/png"}},
				Body:       io.NopCloser(strings.NewReader(string(posterBytes))),
				Request:    req,
			}, nil
		case req.Method == http.MethodHead:
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Length": []string{"32768"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL)
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	}))

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     defaultBaseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "ipx00535")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, []string{"/api/v1/movies/ipx00535"}, requestedPaths)
	assert.Equal(t, "libredmm", result.Source)
	assert.Equal(t, "https://www.libredmm.com/movies/IPX-535", result.SourceURL)
	assert.Equal(t, "IPX-535", result.ID)
	assert.Equal(t, "ipx00535", result.ContentID)
	assert.Equal(t, "サンプルタイトル 桜空もも", result.Title)
	assert.Equal(t, "作品の説明テキスト", result.Description)
	require.NotNil(t, result.ReleaseDate)
	assert.Equal(t, "2020-09-13", result.ReleaseDate.Format("2006-01-02"))
	assert.Equal(t, 119, result.Runtime)
	assert.Equal(t, "ZAMPA", result.Director)
	assert.Equal(t, "アイデアポケット", result.Maker)
	assert.Equal(t, "ティッシュ", result.Label)
	assert.Equal(t, "いきなりSEX", result.Series)
	assert.Equal(t, []string{"4K", "ハイビジョン"}, result.Genres)
	require.Len(t, result.Actresses, 1)
	assert.Equal(t, 1039157, result.Actresses[0].DMMID)
	assert.Equal(t, "桜空もも", result.Actresses[0].JapaneseName)
	assert.Equal(t, "https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg", result.Actresses[0].ThumbURL)
	require.NotNil(t, result.Rating)
	assert.Equal(t, 9.5, result.Rating.Score, "DMM 4.75/5 stars on the 10-point scale the NFO declares")
	assert.Equal(t, 60, result.Rating.Votes)
	assert.Equal(t, []string{
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg",
		"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-2.jpg",
	}, result.ScreenshotURL)
}

func TestSearch_APIv1_WorksDisambiguation(t *testing.T) {
	var paths []string
	client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		switch req.URL.Path {
		case "/api/v1/movies/MIDV-001":
			body := `{"code":"MIDV-001","works":[{"code":"MIDV-001~1509","base_code":"MIDV-001","maker":"ムーディーズ","title":"Work 1"},{"code":"MIDV-001~40034","base_code":"MIDV-001","maker":"Other","title":"Work 2"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		case "/api/v1/movies/MIDV-001~1509":
			body := `{"movie":{"code":"MIDV-001~1509","base_code":"MIDV-001","title":"グラビアソープ","runtime_minutes":156,"description":"詳細な説明","makers":[{"id":1509,"name":"ムーディーズ"}],"products":[{"content_id":"midv00001","preferred":true}]}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	}))

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     defaultBaseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "MIDV-001")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, []string{"/api/v1/movies/MIDV-001", "/api/v1/movies/MIDV-001~1509"}, paths)
	assert.Equal(t, "MIDV-001", result.ID)
	assert.Equal(t, "midv00001", result.ContentID)
	assert.Equal(t, "https://www.libredmm.com/movies/MIDV-001~1509", result.SourceURL)
	assert.Equal(t, "グラビアソープ", result.Title)
	assert.Equal(t, "詳細な説明", result.Description)
	assert.Equal(t, 156, result.Runtime)
}

func TestSearch_APIv1_WorksDisambiguationLoopGuard(t *testing.T) {
	calls := 0
	client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		body := `{"code":"MIDV-001","works":[{"code":"MIDV-001~1509","base_code":"MIDV-001"}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}))

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     defaultBaseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 1,
	}

	result, err := s.Search(context.Background(), "MIDV-001")
	require.Nil(t, result)
	require.Error(t, err)
	assert.Equal(t, 2, calls)
}

func TestSearch_APIv1_RejectsHTMLShell(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
	}{
		{
			name:        "html content-type",
			contentType: "text/html; charset=utf-8",
			body:        `<!doctype html><html><script>{"a":1}</script></html>`,
		},
		{
			name:        "html body without content-type",
			contentType: "",
			body:        `<!doctype html><html><body>app shell</body></html>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				header := http.Header{}
				if tc.contentType != "" {
					header.Set("Content-Type", tc.contentType)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     header,
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Request:    req,
				}, nil
			}))

			s := &scraper{
				BaseScraper: scraperutil.BaseScraper{
					Client:      client,
					Enabled:     true,
					BaseURL:     defaultBaseURL,
					RateLimiter: ratelimit.NewLimiter(0),
					Settings:    models.ScraperSettings{Enabled: true},
				},
				pollInterval:    0,
				maxPollAttempts: 1,
			}

			result, err := s.Search(context.Background(), "IPX-535")
			require.Nil(t, result)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "unexpected HTML response")
		})
	}
}

func TestSearch_APIv1_ProblemJSONErrors(t *testing.T) {
	t.Run("404 problem+json returns not found error", func(t *testing.T) {
		client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": []string{"application/problem+json"}},
				Body:       io.NopCloser(strings.NewReader(`{"title":"Not Found","status":404,"detail":"movie not found on Fanza; it will be looked up again later"}`)),
				Request:    req,
			}, nil
		}))

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     defaultBaseURL,
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
			pollInterval:    0,
			maxPollAttempts: 1,
		}

		_, err := s.Search(context.Background(), "MISSING-999")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})

	t.Run("429 problem+json surfaces detail message", func(t *testing.T) {
		client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": []string{"application/problem+json"}, "Retry-After": []string{"60"}},
				Body:       io.NopCloser(strings.NewReader(`{"title":"Too Many Requests","status":429,"detail":"lookup rate limit exceeded"}`)),
				Request:    req,
			}, nil
		}))

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     defaultBaseURL,
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
			pollInterval:    0,
			maxPollAttempts: 1,
		}

		_, err := s.Search(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusTooManyRequests, se.StatusCode)
		assert.Contains(t, se.Message, "lookup rate limit exceeded")
	})

	t.Run("200 problem+json detail without movie returns error", func(t *testing.T) {
		client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/problem+json"}},
				Body:       io.NopCloser(strings.NewReader(`{"title":"Unavailable","detail":"catalog maintenance"}`)),
				Request:    req,
			}, nil
		}))

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     defaultBaseURL,
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
			pollInterval:    0,
			maxPollAttempts: 1,
		}

		result, err := s.Search(context.Background(), "IPX-535")
		require.Nil(t, result)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "catalog maintenance")
	})

	t.Run("503 problem+json with title only surfaces title", func(t *testing.T) {
		client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": []string{"application/problem+json"}},
				Body:       io.NopCloser(strings.NewReader(`{"title":"Service Unavailable","status":503}`)),
				Request:    req,
			}, nil
		}))

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     defaultBaseURL,
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
			pollInterval:    0,
			maxPollAttempts: 1,
		}

		_, err := s.Search(context.Background(), "IPX-535")
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, http.StatusServiceUnavailable, se.StatusCode)
		assert.Contains(t, se.Message, "Service Unavailable")
		assert.Equal(t, "", (*apiResponse)(nil).errorMessage())
	})

	t.Run("200 empty json returns not found instead of fake result", func(t *testing.T) {
		client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
				Request:    req,
			}, nil
		}))

		s := &scraper{
			BaseScraper: scraperutil.BaseScraper{
				Client:      client,
				Enabled:     true,
				BaseURL:     defaultBaseURL,
				RateLimiter: ratelimit.NewLimiter(0),
				Settings:    models.ScraperSettings{Enabled: true},
			},
			pollInterval:    0,
			maxPollAttempts: 1,
		}

		result, err := s.Search(context.Background(), "IPX-535")
		require.Nil(t, result)
		require.Error(t, err)
		se, ok := models.AsScraperError(err)
		require.True(t, ok)
		assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	})
}

func TestSearch_APIv1_202NullBodyAndRetryAfter(t *testing.T) {
	calls := 0
	client := resty.New().SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{
				StatusCode: http.StatusAccepted,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"3"}},
				Body:       io.NopCloser(strings.NewReader("null")),
				Request:    req,
			}, nil
		}
		data, _ := json.Marshal(apiResponse{
			Movie: &moviePayload{
				Code:        "IPX-535",
				BaseCode:    "IPX-535",
				Title:       "Ready After Poll",
				Description: "Loaded after async fetch",
			},
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(string(data))),
			Request:    req,
		}, nil
	}))

	s := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     defaultBaseURL,
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
		pollInterval:    0,
		maxPollAttempts: 3,
	}

	result, err := s.Search(context.Background(), "IPX-535")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 2, calls)
	assert.Equal(t, "Ready After Poll", result.Title)
	assert.Equal(t, "Loaded after async fetch", result.Description)
}

func TestParseRetryAfterAndPollWaitDuration(t *testing.T) {
	now := time.Date(2026, 11, 29, 7, 30, 0, 0, time.UTC)

	assert.Equal(t, 3*time.Second, parseRetryAfter("3", now))
	assert.Equal(t, time.Duration(0), parseRetryAfter("0", now))
	assert.Equal(t, time.Duration(0), parseRetryAfter("-5", now))
	assert.Equal(t, time.Duration(0), parseRetryAfter("", now))
	assert.Equal(t, time.Duration(0), parseRetryAfter("invalid", now))
	assert.Equal(t, 5*time.Second, parseRetryAfter(now.Add(5*time.Second).Format(http.TimeFormat), now))
	assert.Equal(t, time.Duration(0), parseRetryAfter(now.Add(-5*time.Second).Format(http.TimeFormat), now))

	sZero := &scraper{pollInterval: 0}
	assert.Equal(t, time.Duration(0), sZero.pollWaitDuration(3*time.Second))

	sDefault := &scraper{pollInterval: 1500 * time.Millisecond}
	assert.Equal(t, 1500*time.Millisecond, sDefault.pollWaitDuration(0))
	assert.Equal(t, minRetryAfterDelay, sDefault.pollWaitDuration(500*time.Millisecond))
	assert.Equal(t, 3*time.Second, sDefault.pollWaitDuration(3*time.Second))
	assert.Equal(t, maxRetryAfterDelay, sDefault.pollWaitDuration(60*time.Second))
}

func TestPayloadToResult_Fallbacks(t *testing.T) {
	t.Run("sample_images_small and cover thumb_url and non-preferred product", func(t *testing.T) {
		payload := &moviePayload{
			Code:  "ABC-001",
			Title: "Fallback Test",
			Cover: &coverPayload{
				ThumbURL: "https://example.com/thumb.jpg",
			},
			SampleImagesSmall: []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001-1.jpg"},
			Products: []productPayload{
				{ContentID: "", Preferred: true},
				{ContentID: "abc00001", Preferred: false},
			},
		}
		result := payloadToResult(payload, "https://www.libredmm.com/api/v1/movies/ABC-001", "ABC-001", nil)
		assert.Equal(t, "ABC-001", result.ID)
		assert.Equal(t, "abc00001", result.ContentID)
		assert.Equal(t, "https://example.com/thumb.jpg", result.CoverURL)
		assert.Equal(t, []string{"https://pics.dmm.co.jp/digital/video/abc00001/abc00001jp-1.jpg"}, result.ScreenshotURL)
	})

	t.Run("toMovieWebURL handles spaces and pseudo_code without double escaping", func(t *testing.T) {
		assert.Equal(t, "https://www.libredmm.com/movies/MIDV-001~1509", toMovieWebURL("https://www.libredmm.com/api/v1/movies/MIDV-001~1509", "MIDV-001~1509"))
		assert.Equal(t, "https://www.libredmm.com/movies/IPX%20535", toMovieWebURL("https://www.libredmm.com/api/v1/movies/IPX%20535", "IPX 535"))
		assert.Equal(t, "https://www.libredmm.com/movies/IPX-535", toMovieWebURL("https://www.libredmm.com/api/v1/movies/IPX-535", ""))
		assert.Equal(t, "https://www.libredmm.com/api/v1/movies/IPX-535", normalizeOrEmpty("https://www.libredmm.com/api/v1/movies/IPX-535"))
		assert.Equal(t, "IPX-535", extractIDFromURL("https://www.libredmm.com/api/v1/movies/IPX-535"))
	})
}

func normalizeOrEmpty(raw string) string {
	got, _ := normalizeMovieURL(raw, defaultBaseURL)
	return got
}
