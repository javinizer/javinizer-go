package javdb

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/challengedetect"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func TestJavDBCloudflareAmbientMarkersNotFlaggedAsChallenge(t *testing.T) {
	realSearchHTML := `<!DOCTYPE html><html><head><title>ATID-712 搜尋結果 | JavDB 成人影片數據庫</title></head><body>` +
		`<div class="movie-list"><div class="item"><a href="/v/atid712"><div class="video-title"><strong>ATID-712</strong> Fixture</div><div class="uid">ATID-712</div></a></div></div>` +
		`<a href="/cdn-cgi/l/email-protection">support</a>` +
		`<div id="login-modal"><input name="captcha" type="text"></div>` +
		`<script defer src="https://static.cloudflareinsights.com/beacon.min.js" data-cf-beacon='{"token":"abc"}'></script>` +
		`<script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script>` +
		`</body></html>`

	t.Run("direct 200 search page does not escalate to FlareSolverr", func(t *testing.T) {
		fsCalled := false
		fsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fsCalled = true
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(fsServer.Close)

		s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{
			Enabled: true,
			URL:     fsServer.URL,
			Timeout: 2,
		})
		require.NotNil(t, s.flaresolverr)
		t.Cleanup(func() { require.NoError(t, s.Close()) })

		s.client = resty.New().SetTransport(offlineFixtureTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(realSearchHTML)),
				Request:    req,
			}, nil
		}))

		got, err := s.fetchPageCtx(context.Background(), "https://javdb.com/search?q=ATID-712&f=all")
		require.NoError(t, err)
		require.Equal(t, realSearchHTML, got)
		require.False(t, fsCalled)
	})

	t.Run("FlareSolverr resolved search page is accepted", func(t *testing.T) {
		fsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Cmd, URL, Session string }
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			w.Header().Set("Content-Type", "application/json")
			switch req.Cmd {
			case "sessions.create":
				_, _ = io.WriteString(w, `{"status":"ok","session":"s1"}`)
			case "sessions.destroy":
				_, _ = io.WriteString(w, `{"status":"ok"}`)
			case "request.get":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "ok",
					"solution": map[string]any{
						"response": realSearchHTML,
						"cookies":  []map[string]string{{"name": "cf_clearance", "value": "ok"}},
					},
				})
			}
		}))
		t.Cleanup(fsServer.Close)

		s := newScraper(&models.ScraperSettings{Enabled: true, UseFlareSolverr: true}, nil, models.FlareSolverrConfig{
			Enabled: true,
			URL:     fsServer.URL,
			Timeout: 2,
		})
		require.NotNil(t, s.flaresolverr)
		t.Cleanup(func() { require.NoError(t, s.Close()) })

		s.client = resty.New().SetTransport(offlineFixtureTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("<html><title>Just a moment...</title><script>window._cf_chl_opt={};</script></html>")),
				Request:    req,
			}, nil
		}))

		got, err := s.fetchPageCtx(context.Background(), "https://javdb.com/search?q=ATID-712&f=all")
		require.NoError(t, err)
		require.Equal(t, realSearchHTML, got)
	})

	t.Run("real archived detail fixture is not flagged", func(t *testing.T) {
		f, err := os.Open("testdata/real_detail_eyan172.html.gz")
		require.NoError(t, err)
		defer f.Close()
		gz, err := gzip.NewReader(f)
		require.NoError(t, err)
		defer gz.Close()
		raw, err := io.ReadAll(gz)
		require.NoError(t, err)
		require.False(t, challengedetect.IsCloudflareChallengePage(string(raw)))
	})
}
