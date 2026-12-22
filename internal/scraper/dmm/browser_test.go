package dmm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func missingChromeEnv(t *testing.T, key string) func(string) string {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "offline-chrome-does-not-exist")
	return func(name string) string {
		if name == key {
			return missing
		}
		return ""
	}
}

func TestBrowserContainerAndURLValidation(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"CHROME_BIN", "/usr/bin/chromium"},
		{"CHROME_PATH", "/usr/bin/google-chrome"},
		{"CHROME_BIN", ""},
	} {
		t.Run("container/"+tc.key+"="+tc.val, func(t *testing.T) {
			t.Setenv("CHROME_BIN", "")
			t.Setenv("CHROME_PATH", "")
			if tc.val != "" {
				t.Setenv(tc.key, tc.val)
			}
			assert.False(t, system.IsRunningInContainer(afero.NewMemMapFs()))
		})
	}

	for _, tc := range []struct{ rawURL, wantErr string }{
		{"", "browser URL is required"},
		{"ht!tp://invalid-url", "invalid browser URL"},
		{"file:///tmp/test.html", "invalid browser URL scheme"},
		{"ftp://example.com/file", "scheme"},
		{"https:///path-only", "invalid browser URL: missing host"},
		{"http://localhost:99999/invalid", "invalid browser URL port: 99999"},
		{"http://localhost:0/path", "port"},
		{"http://localhost:abc/path", "port"},
		{"http://localhost:8080/path", ""},
		{"http://localhost:1/path", ""},
		{"http://localhost:65535/path", ""},
		{"http://192.168.1.1:8080/page", ""},
		{"https://video.dmm.co.jp/av/content/?id=test123", ""},
	} {
		err := validateBrowserURL(tc.rawURL)
		if tc.wantErr == "" {
			assert.NoError(t, err, tc.rawURL)
		} else {
			assert.ErrorContains(t, err, tc.wantErr, tc.rawURL)
		}
	}
}

func TestFetchWithBrowserValidationAndConfig(t *testing.T) {
	for _, tc := range []struct {
		url, wantErr string
		timeout      int
	}{
		{"ht!tp://invalid-url", "invalid browser URL", 5},
		{"", "browser URL is required", 5},
		{"http://localhost:99999", "invalid browser URL port: 99999", 0},
		{"", "required", 0},
	} {
		_, err := fetchWithBrowser(context.Background(), tc.url, tc.timeout, nil, missingChromeEnv(t, "CHROME_BIN"), afero.NewMemMapFs())
		assert.ErrorContains(t, err, tc.wantErr)
	}

	for _, tc := range []struct {
		name    string
		proxy   *models.ProxyProfile
		envKey  string
		docker  bool
		wantErr string
	}{
		{"proxy with creds", &models.ProxyProfile{URL: "http://proxy.example.com:8080", Username: "user", Password: "pass"}, "CHROME_BIN", false, "offline-chrome-does-not-exist"},
		{"proxy no creds", &models.ProxyProfile{URL: "http://proxy.example.com:8080"}, "CHROME_BIN", false, "offline-chrome-does-not-exist"},
		{"proxy missing scheme", &models.ProxyProfile{URL: "proxy-no-scheme:8080", Username: "user", Password: "pass"}, "CHROME_BIN", false, "offline-chrome-does-not-exist"},
		{"nil proxy", nil, "CHROME_BIN", false, "offline-chrome-does-not-exist"},
		{"explicit CHROME_PATH", nil, "CHROME_PATH", false, "offline-chrome-does-not-exist"},
		{"container detected", nil, "CHROME_BIN", true, "offline-chrome-does-not-exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			if tc.docker {
				require.NoError(t, afero.WriteFile(fs, "/.dockerenv", []byte(""), 0o644))
				require.True(t, system.IsRunningInContainer(fs))
			}
			_, err := fetchWithBrowser(context.Background(), "https://www.dmm.co.jp/", 1, tc.proxy, missingChromeEnv(t, tc.envKey), fs)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := fetchWithBrowser(ctx, "https://www.dmm.co.jp/", 5, nil, missingChromeEnv(t, "CHROME_BIN"), afero.NewMemMapFs())
	require.Error(t, err)

	_, err = (&scraper{}).fetchBrowserPage(context.Background(), "")
	assert.ErrorContains(t, err, "browser URL is required")

	env := func(k string) string {
		if k == "CHROME_BIN" {
			return "/env/chrome-bin"
		}
		return "/env/chrome-path"
	}
	assert.Equal(t, "/custom/chrome", resolveBrowserBinaryPath(" /custom/chrome ", env))
	assert.Equal(t, "/env/chrome-bin", resolveBrowserBinaryPath("", env))
	assert.Equal(t, "/env/chrome-path", resolveBrowserBinaryPath("", func(k string) string {
		if k == "CHROME_PATH" {
			return "/env/chrome-path"
		}
		return ""
	}))

	emptyURL, err := buildBrowserProxyURL(nil)
	require.NoError(t, err)
	assert.Empty(t, emptyURL)
	encoded, err := buildBrowserProxyURL(&models.ProxyProfile{URL: "proxy.example.com:8080", Username: "u@name", Password: "p:w/d#1"})
	require.NoError(t, err)
	assert.Equal(t, "http://u%40name:p%3Aw%2Fd%231@proxy.example.com:8080", encoded)
	_, err = buildBrowserProxyURL(&models.ProxyProfile{URL: "http://proxy.invalid/%zz"})
	require.Error(t, err)
	_, err = fetchWithBrowserConfig(ctx, "https://video.dmm.co.jp/av/content/?id=ipx00535", models.BrowserConfig{BinaryPath: "/nonexistent/chrome-bin", Timeout: 1}, &models.ProxyProfile{URL: "http://proxy.invalid/%zz"}, func(string) string { return "" }, afero.NewMemMapFs())
	require.Error(t, err)
}

type cookieProtocolExecutor struct {
	commands []network.SetCookieParams
	failAt   int
	failure  error
}

func (e *cookieProtocolExecutor) Execute(_ context.Context, method string, params, result any) error {
	if method != network.CommandSetCookie {
		return fmt.Errorf("unexpected protocol method %q", method)
	}
	cookie, ok := params.(*network.SetCookieParams)
	if !ok {
		return fmt.Errorf("unexpected protocol parameters %T", params)
	}
	if result != nil {
		return fmt.Errorf("unexpected protocol result %T", result)
	}
	e.commands = append(e.commands, *cookie)
	if len(e.commands) == e.failAt {
		return e.failure
	}
	return nil
}

func TestAgeVerificationCookieProtocolContract(t *testing.T) {
	firstFailure := errors.New("age-cookie transport disconnected")
	secondFailure := errors.New("locale-cookie transport disconnected")
	for _, tc := range []struct {
		name      string
		failAt    int
		failure   error
		wantError string
		wantCount int
	}{
		{"success", 0, nil, "", 2},
		{"first command fails", 1, firstFailure, "failed to set age_check_done cookie: age-cookie transport disconnected", 1},
		{"second command fails", 2, secondFailure, "failed to set cklg cookie: locale-cookie transport disconnected", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &cookieProtocolExecutor{failAt: tc.failAt, failure: tc.failure}
			err := setAgeVerificationCookies(cdp.WithExecutor(context.Background(), exec))
			if tc.failure == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.failure)
				require.EqualError(t, err, tc.wantError)
			}
			require.Len(t, exec.commands, tc.wantCount)
			require.Equal(t, network.SetCookieParams{Name: "age_check_done", Value: "1", Domain: ".dmm.co.jp"}, exec.commands[0])
			if tc.wantCount == 2 {
				require.Equal(t, network.SetCookieParams{Name: "cklg", Value: "ja", Domain: ".dmm.co.jp"}, exec.commands[1])
			}
		})
	}
}

func TestBrowserTitleFallbackLocation(t *testing.T) {
	const source = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
	const hit = `{"id":"1fsvss00004","title":"VR product"}`
	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range []struct {
			name, location string
			match          bool
		}{
			{"same product", source + "&ref=search", true},
			{"different product", "https://video.dmm.co.jp/av/content/?id=1fsvss00005", false},
			{"list", "https://video.dmm.co.jp/av/list/?id=1fsvss00004", false},
			{"missing", "", false},
			{"invalid", "://", false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				s := newVideoSearchScraper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.URL.String() == videoSearchAPIURL:
						return dmmFixtureResponse(r, 200, searchBody(hit)), nil
					case strings.HasPrefix(r.URL.Path, "/search/"):
						return dmmFixtureResponse(r, 200, `<a href="`+source+`">VR</a>`), nil
					default:
						return dmmFixtureResponse(r, 404, ""), nil
					}
				}))
				s.useBrowser = true
				s.contentIDRepo = newDMMTestRepo(t)
				s.browserFetch = func(_ context.Context, target string) (pageSnapshot, error) {
					require.Equal(t, source, target)
					return pageSnapshot{HTML: redirectedShellHTML, URL: tc.location}, nil
				}
				var got *models.ScraperResult
				var err error
				if method == "Search" {
					got, err = s.Search(t.Context(), "FSVSS-004")
				} else {
					got, err = s.ScrapeURL(t.Context(), source)
				}
				if tc.match {
					require.NoError(t, err)
					require.Equal(t, "VR product", got.Title)
					require.Equal(t, "1fsvss00004", got.ContentID)
					require.Equal(t, source, got.SourceURL)
					return
				}
				require.Nil(t, got)
				se, ok := models.AsScraperError(err)
				require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
			})
		}
	}
}

func TestRedirectedDMMShell(t *testing.T) {
	for _, method := range []string{"Search", "ScrapeURL"} {
		for _, tc := range []struct {
			name, httpBody, browserBody, browserURL, wantTitle string
			browser, direct                                    bool
			browserErr                                         error
			wantCalls                                          int
		}{
			{name: "shell without browser", httpBody: redirectedShellHTML},
			{name: "direct probe shell", direct: true, httpBody: redirectedShellHTML},
			{name: "shell after rendering", browser: true, httpBody: redirectedShellHTML, browserBody: redirectedShellHTML, wantCalls: 1},
			{name: "browser returns to legacy site", browser: true, httpBody: redirectedShellHTML, browserBody: `<h1>Navigation</h1>`, browserURL: "https://www.dmm.co.jp/", wantCalls: 1},
			{name: "rendered product", browser: true, httpBody: redirectedShellHTML, browserBody: redirectedProductHTML, wantTitle: "Verified product", wantCalls: 1},
			{name: "server rendered product", httpBody: redirectedProductHTML, wantTitle: "Verified product"},
			{name: "browser cancellation", browser: true, httpBody: redirectedShellHTML, browserErr: context.Canceled, wantCalls: 1},
			{name: "browser failure", browser: true, httpBody: redirectedShellHTML, browserErr: errors.New("render failed"), wantCalls: 1},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				original := fmt.Sprintf(digitalURL, "vrxs00084")
				finalURL := fmt.Sprintf(newDigitalURL, "vrxs00084")
				repo := newDMMTestRepo(t)
				require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{SearchID: "VRXS-084", ContentID: "vrxs00084", Source: "dmm"}))
				var requests []string
				s := &scraper{enabled: true, scrapeActress: true, useBrowser: tc.browser, contentIDRepo: repo, rateLimiter: ratelimit.NewLimiter(0)}
				s.client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requests = append(requests, req.URL.String())
					status, body, header := http.StatusOK, "", make(http.Header)
					switch {
					case strings.Contains(req.URL.Path, "/search/"):
						body = `<a href="` + original + `">result</a>`
						if tc.direct {
							body = "<html><body>No candidates</body></html>"
						}
					case req.URL.String() == original:
						status = http.StatusMovedPermanently
						header.Set("Location", finalURL)
					case req.URL.String() == finalURL:
						body = tc.httpBody
					default:
						if tc.direct {
							status = http.StatusNotFound
						} else {
							t.Fatalf("unexpected request: %s", req.URL)
						}
					}
					return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				}))
				calls := 0
				s.browserFetch = func(_ context.Context, got string) (pageSnapshot, error) {
					calls++
					require.Equal(t, finalURL, got)
					if tc.browserURL != "" {
						got = tc.browserURL
					}
					return pageSnapshot{HTML: tc.browserBody, URL: got}, tc.browserErr
				}
				var result *models.ScraperResult
				var err error
				if method == "Search" {
					result, err = s.Search(context.Background(), "VRXS-084")
				} else {
					result, err = s.ScrapeURL(context.Background(), original)
				}
				require.Contains(t, requests, finalURL)
				require.Equal(t, tc.wantCalls, calls)
				if tc.wantTitle == "" {
					require.Error(t, err)
					require.Nil(t, result)
					if tc.browserErr != nil {
						require.ErrorIs(t, err, tc.browserErr)
					} else {
						se, ok := models.AsScraperError(err)
						require.True(t, ok && se.Kind == models.ScraperErrorKindNotFound)
					}
					return
				}
				require.NoError(t, err)
				require.Equal(t, tc.wantTitle, result.Title)
				require.Len(t, result.Actresses, 1)
				require.Equal(t, 123, result.Actresses[0].DMMID)
				require.Equal(t, "https://media.example/fixture.mp4", result.TrailerURL)
				require.Equal(t, original, result.SourceURL)
			})
		}
	}
}

func TestDMMRedirectDomainAndPolicyGuards(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		reject       bool
	}{
		{"foreign host", "https://video.dmm.co.jp.evil.example/av/content/?id=test", false},
		{"rejected redirect", "https://video.dmm.co.jp/av/content/?id=test", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := fmt.Sprintf(digitalURL, "test00001")
			s := &scraper{useBrowser: true, rateLimiter: ratelimit.NewLimiter(0)}
			s.client = resty.New().SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				header := make(http.Header)
				status, body := http.StatusOK, redirectedProductHTML
				if req.URL.String() == original {
					status = http.StatusFound
					header.Set("Location", tc.target)
				} else {
					require.False(t, tc.reject)
					require.Equal(t, tc.target, req.URL.String())
				}
				return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}))
			if tc.reject {
				s.client.GetClient().CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect blocked") }
			}
			s.browserFetch = func(context.Context, string) (pageSnapshot, error) {
				t.Fatal("must not launch browser for rejected/foreign redirect")
				return pageSnapshot{}, nil
			}
			res, err := s.ScrapeURL(context.Background(), original)
			require.Error(t, err)
			require.Nil(t, res)
		})
	}
}
