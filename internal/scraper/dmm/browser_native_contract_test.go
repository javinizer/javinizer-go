package dmm_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/dmm"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/require"
)

func TestNativeBrowserScrapeURLCookieAndRenderingContract(t *testing.T) {
	if os.Getenv("JAVINIZER_TEST_NATIVE_DMM_BROWSER") != "1" {
		t.Skip("dedicated native-browser coverage lane only")
	}
	chrome := os.Getenv("CHROME_BIN")
	require.NotEmpty(t, chrome)
	resolved, err := exec.LookPath(chrome)
	require.NoError(t, err)
	version, err := exec.Command(resolved, "--version").CombinedOutput()
	require.NoError(t, err, "real browser executable must start: %s", version)
	t.Logf("native browser: %s", strings.TrimSpace(string(version)))

	const fixtureAuthority = "video.dmm.co.jp:18080"
	const fixtureOrigin = "http://" + fixtureAuthority
	type observedRequest struct{ path, query, age, locale, userAgent string }
	var mu sync.Mutex
	var observed []observedRequest
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Hostname() == "api.video.dmm.co.jp" {
			t.Error("a list redirect must not request a product title")
		}
		if r.Method != http.MethodGet || r.URL.Scheme != "http" || r.URL.Host != fixtureAuthority || r.Host != fixtureAuthority {
			http.Error(w, "fixture proxy: upstream access forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/av/content/" || (r.URL.RawQuery != "id=ipx00535" && r.URL.RawQuery != "id=ipx00536") {
			http.Error(w, "fixture proxy: unknown resource", http.StatusNotFound)
			return
		}
		cookieValue := func(name string) string {
			if c, err := r.Cookie(name); err == nil {
				return c.Value
			}
			return ""
		}
		mu.Lock()
		observed = append(observed, observedRequest{r.URL.Path, r.URL.RawQuery, cookieValue("age_check_done"), cookieValue("cklg"), r.UserAgent()})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Query().Get("id") == "ipx00536" {
			_, _ = fmt.Fprint(w, `<!doctype html><html><head><title>Fixture unavailable</title></head><body>No movie metadata<script>history.replaceState(null, '', '/av/list/?id=ipx00536')</script></body></html>`)
			return
		}
		_, _ = fmt.Fprint(w, `<!doctype html><html><head><link rel="icon" href="data:,"></head><body><h1>not rendered</h1><script>document.querySelector('h1').textContent = 'Native browser rendered fixture';</script></body></html>`)
	}))
	defer proxy.Close()

	registry := scraperutil.NewScraperRegistry()
	dmm.Register(registry)
	constructor, ok := registry.GetScraperConstructor("dmm")
	require.True(t, ok)
	sc, err := constructor(scraperutil.ScraperDeps{
		Settings: models.ScraperSettings{Enabled: true, UseBrowser: true, UserAgent: "fixture-ordinary-http-client"},
		Browser:  models.BrowserConfig{Enabled: true, Timeout: 30},
		GlobalProxy: &models.ProxyConfig{
			Enabled: true, DefaultProfile: "fixture",
			Profiles: map[string]models.ProxyProfile{"fixture": {URL: proxy.URL}},
		},
	})
	require.NoError(t, err)
	defer func() { require.NoError(t, sc.Close()) }()
	handler, ok := sc.(models.URLHandler)
	require.True(t, ok)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	const sourceURL = fixtureOrigin + "/av/content/?id=ipx00535"
	require.True(t, handler.CanHandleURL(sourceURL))
	result, err := handler.ScrapeURL(ctx, sourceURL)
	require.NoError(t, err)
	require.Equal(t, "Native browser rendered fixture", result.Title)
	require.Equal(t, "IPX-535", result.ID)
	require.Equal(t, "ipx00535", result.ContentID)
	require.Equal(t, sourceURL, result.SourceURL)

	result, err = handler.ScrapeURL(ctx, fixtureOrigin+"/av/content/?id=ipx00536")
	require.Nil(t, result)
	typed, ok := models.AsScraperError(err)
	require.True(t, ok && typed.Kind == models.ScraperErrorKindNotFound)

	mu.Lock()
	requests := append([]observedRequest(nil), observed...)
	mu.Unlock()
	for _, query := range []string{"id=ipx00535", "id=ipx00536"} {
		found := false
		for _, req := range requests {
			if req.path == "/av/content/" && req.query == query {
				found = true
				require.Equal(t, "1", req.age)
				require.Equal(t, "ja", req.locale)
				require.NotEqual(t, "fixture-ordinary-http-client", req.userAgent)
				require.Contains(t, req.userAgent, "Chrome/")
			}
		}
		require.True(t, found)
	}
}
