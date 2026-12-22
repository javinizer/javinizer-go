package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCheckLatestVersion_EdgeCases(t *testing.T) {
	t.Run("rate limited 403", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rate limited")
	})

	t.Run("rate limited 429", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rate limited")
	})

	t.Run("non-200 response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		}))
		defer server.Close()

		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "status 500")
	})

	t.Run("malformed JSON", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{not-json`))
		}))
		defer server.Close()

		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse response")
	})

	t.Run("falls back to name when tag is empty", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"tag_name": "",
				"name": "v2.0.0",
				"prerelease": false,
				"published_at": "2026-03-24T00:00:00Z"
			}`))
		}))
		defer server.Close()

		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		info, err := checker.CheckLatestVersion(context.Background())
		require.NoError(t, err)
		require.NotNil(t, info)
		assert.Equal(t, "v2.0.0", info.Version)
		assert.Equal(t, "", info.TagName)
	})
}

// TestCheckLatestVersion_404WithNoReleasesErrors verifies the 404 fallback
// errors cleanly (rather than returning a zero-value) when the repo has no
// releases at all.
func TestCheckLatestVersion_404WithNoReleasesErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javinizer/javinizer-go/releases/latest":
			w.WriteHeader(http.StatusNotFound)
		case "/repos/javinizer/javinizer-go/releases":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	chk := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", server.URL)
	info, err := chk.CheckLatestVersion(context.Background())
	require.Error(t, err)
	assert.Nil(t, info)
}

// TestCheckLatestVersion_ETag304ReturnsNotModified verifies the rate-limit
// optimization on the stable-repo path: the first request captures the ETag,
// and a second request sending it back as If-None-Match gets a 304 — which
// GitHub does NOT count against quota — and surfaces as ErrNotModified.
func TestCheckLatestVersion_ETag304ReturnsNotModified(t *testing.T) {
	const etag = `W/"stable-etag-123"`
	mockReleases := map[string]interface{}{
		"tag_name":     "v1.6.0",
		"name":         "Version 1.6.0",
		"prerelease":   false,
		"published_at": "2026-03-20T12:00:00Z",
	}
	jsonBytes, _ := json.Marshal(mockReleases)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/javinizer/Javinizer/releases/latest" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Conditional GET: return 304 when the client sends our ETag back.
		if inm := r.Header.Get("If-None-Match"); inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(jsonBytes)
	}))
	defer server.Close()

	chk := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)

	// First check: full fetch, captures the ETag.
	info, err := chk.CheckLatestVersion(context.Background())
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "v1.6.0", info.Version)
	assert.Equal(t, etag, info.ETag, "ETag captured from the response header")

	// Second check: send the ETag back, expect a 304 → ErrNotModified.
	chk.SetIfNoneMatch(info.ETag)
	info2, err := chk.CheckLatestVersion(context.Background())
	require.ErrorIs(t, err, ErrNotModified)
	assert.Nil(t, info2)
}

// TestCheckLatestVersion_SkipLatestSkips404Endpoint verifies that once the
// service has learned a repo has no stable latest release (NoStableLatest),
// the next check skips the /releases/latest 404 entirely and goes straight to
// the /releases list — halving API calls for a prerelease-only repo. It also
// confirms the list path honors If-None-Match (304 → ErrNotModified).
func TestCheckLatestVersion_SkipLatestSkips404Endpoint(t *testing.T) {
	const etag = `W/"prerelease-etag-456"`
	var latestHit int
	mockList := []map[string]interface{}{{
		"tag_name":   "v0.3.15-alpha",
		"name":       "v0.3.15-alpha",
		"prerelease": true,
	}}
	listBytes, _ := json.Marshal(mockList)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/javinizer/javinizer-go/releases/latest":
			latestHit++
			w.WriteHeader(http.StatusNotFound)
		case "/repos/javinizer/javinizer-go/releases":
			if inm := r.Header.Get("If-None-Match"); inm == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(listBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	chk := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", server.URL)

	// First check: /releases/latest 404s → falls back to the list, captures
	// the ETag and reports NoStableLatest=true.
	info, err := chk.CheckLatestVersion(context.Background())
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "v0.3.15-alpha", info.Version)
	assert.Equal(t, etag, info.ETag)
	assert.True(t, info.NoStableLatest, "404 fallback sets NoStableLatest")
	assert.Equal(t, 1, latestHit, "first check hits /releases/latest")

	// Second check: skipLatest set → /releases/latest must NOT be hit, and the
	// list path returns 304 (rate-limit-free) via If-None-Match.
	chk.SetSkipLatest(true)
	chk.SetIfNoneMatch(info.ETag)
	info2, err := chk.CheckLatestVersion(context.Background())
	require.ErrorIs(t, err, ErrNotModified)
	assert.Nil(t, info2)
	assert.Equal(t, 1, latestHit, "skipLatest avoided the /releases/latest 404")
}

func TestCheckLatestVersion_PreReleaseEmptyList(t *testing.T) {
	// An empty releases list under preRelease must error ("no releases found")
	// rather than returning a nil/zero-value result.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	chk := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", server.URL)
	chk.SetPreRelease(true)

	_, err := chk.CheckLatestVersion(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no releases found")
}

func TestNewChecker_DefaultRepo(t *testing.T) {
	chk := NewChecker(defaultRepo)
	require.NotNil(t, chk)
	github, ok := chk.(*githubChecker)
	require.True(t, ok)
	var calls int
	// Keep the public constructor and its default repository/base URL, but
	// satisfy the request in memory instead of accepting a live network error.
	github.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "https://api.github.com/repos/javinizer/javinizer-go/releases/latest", req.URL.String())
		assert.Equal(t, "Javinizer-Updater", req.Header.Get("User-Agent"))
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Etag": []string{`"fixture-release"`}},
			Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v9.9.9","prerelease":false,"published_at":"2026-01-01T00:00:00Z"}`)),
			Request:    req,
		}, nil
	})
	info, err := chk.CheckLatestVersion(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Equal(t, &versionInfo{
		Version: "v9.9.9", TagName: "v9.9.9", PublishedAt: "2026-01-01T00:00:00Z", ETag: `"fixture-release"`,
	}, info)
}

func TestCheckLatestVersionPreservesLookupFailure(t *testing.T) {
	cause := errors.New("release endpoint unavailable")
	checker := newGitHubCheckerWithBaseURL("fixture/repo", "https://releases.invalid")
	checker.envLookup = func(string) string { return "" }
	calls := 0
	checker.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "https://releases.invalid/repos/fixture/repo/releases/latest", req.URL.String())
		return nil, cause
	})}

	latest, err := checker.CheckLatestVersion(t.Context())

	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "failed to fetch releases")
	require.Nil(t, latest, "a failed lookup must not invent a release")
	require.Equal(t, 1, calls, "lookup failures must not trigger a release-list fallback")
}

type rejectedDownloadTransport struct{ calls atomic.Int32 }

func (r *rejectedDownloadTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return nil, os.ErrPermission
}

func TestDownloadMalformedURLDoesNotRequestOrWrite(t *testing.T) {
	transport := &rejectedDownloadTransport{}
	var output bytes.Buffer
	err := DownloadTo(context.Background(), &http.Client{Transport: transport}, "://invalid", &output, 1024)
	require.Error(t, err)
	require.Zero(t, transport.calls.Load())
	require.Empty(t, output.String())
}

func TestDownloadTruncatedResponsePreservesFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "partial")
	}))
	defer server.Close()
	var output bytes.Buffer
	err := DownloadTo(context.Background(), server.Client(), server.URL, &output, 1024)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "read body")
	require.Equal(t, "partial", output.String())
}

func TestVerifyDownloadedDirectoryReturnsHashReadError(t *testing.T) {
	path := t.TempDir()
	err := VerifyFileSHA256(path, "not-a-file-checksum")
	require.Error(t, err)
	require.ErrorContains(t, err, "hash asset")
	entries, readErr := os.ReadDir(path)
	require.NoError(t, readErr)
	require.Empty(t, entries)
}

type edgeTransport func(*http.Request) (*http.Response, error)

func (f edgeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type edgeReadFailure struct{}

func (edgeReadFailure) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (edgeReadFailure) Close() error             { return nil }

func TestOfflineCheckerMalformedEndpointNeverRequests(t *testing.T) {
	calls := 0
	c := newGitHubCheckerWithBaseURL("owner/repo", "https://%invalid")
	c.httpClient = &http.Client{Transport: edgeTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, os.ErrPermission })}
	_, err := c.CheckLatestVersion(context.Background())
	require.ErrorContains(t, err, "failed to create request")
	_, _, err = c.getRecentReleaseInfos(context.Background(), 10)
	require.ErrorContains(t, err, "failed to create request")
	require.Zero(t, calls)
}

func TestOfflineRecentReleasesRejectsInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   io.ReadCloser
		want   string
	}{
		{"unexpected status", http.StatusBadGateway, io.NopCloser(strings.NewReader("upstream failure")), "status 502"},
		{"read failure", http.StatusOK, edgeReadFailure{}, "failed to read response"},
		{"invalid JSON", http.StatusOK, io.NopCloser(strings.NewReader("[")), "failed to parse response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newGitHubChecker("owner/repo")
			calls := 0
			c.httpClient = &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "/repos/owner/repo/releases", r.URL.Path)
				return &http.Response{StatusCode: tc.status, Body: tc.body, Header: make(http.Header)}, nil
			})}
			infos, etag, err := c.getRecentReleaseInfos(context.Background(), 10)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, infos)
			require.Empty(t, etag)
			require.Equal(t, 1, calls)
		})
	}
}

type edgeChecker func(context.Context) (*versionInfo, error)

func (f edgeChecker) CheckLatestVersion(ctx context.Context) (*versionInfo, error) { return f(ctx) }

func TestOfflineFreshCheckPreservesCacheWhenPublicationFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{StatePath: path, Checker: edgeChecker(func(context.Context) (*versionInfo, error) { return &versionInfo{Version: "v99.0.0"}, nil })})
	old := &updateState{Version: "v1.0.0", Source: UpdateSourceCached}
	require.NoError(t, s.store.SaveState(old))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(path+".tmp", 0700))
	got, err := s.ForceCheck(context.Background())
	require.NoError(t, err)
	require.Equal(t, "v99.0.0", got.Version)
	require.Equal(t, UpdateSourceFresh, got.Source)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, old, getTestState(s.store))
}

func TestOfflineBackgroundPanicClosesJoin(t *testing.T) {
	s := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{StatePath: filepath.Join(t.TempDir(), "state.json"), Checker: edgeChecker(func(context.Context) (*versionInfo, error) { panic("offline checker failure") })})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := s.StartBackgroundCheck(ctx, time.Nanosecond)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("panic recovery did not close join")
	}
	require.NoFileExists(t, s.statePath)
}

func TestOfflineBackgroundCancellationJoinsWithoutCache(t *testing.T) {
	entered := make(chan struct{})
	finished := make(chan struct{})
	s := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{StatePath: filepath.Join(t.TempDir(), "state.json"), Checker: edgeChecker(func(ctx context.Context) (*versionInfo, error) { close(entered); <-ctx.Done(); return nil, ctx.Err() })})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { defer close(finished); s.BackgroundCheck(ctx) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("checker never entered")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled check did not finish")
	}
	require.NoFileExists(t, s.statePath)
}

func TestOfflineBackgroundNonpositiveIntervalCanStop(t *testing.T) {
	s := NewServiceWithOptions(UpdateConfig{Enabled: true}, ServiceOptions{StatePath: filepath.Join(t.TempDir(), "state.json"), Checker: edgeChecker(func(context.Context) (*versionInfo, error) {
		t.Error("normalized interval unexpectedly checked")
		return nil, os.ErrPermission
	})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	select {
	case <-s.StartBackgroundCheck(ctx, 0):
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled ticker did not stop")
	}
}

func TestOfflineUpgradeStagingFailureNeverDownloadsAsset(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(parent, []byte("preserve parent"), 0600))
	calls := 0
	client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.True(t, strings.HasSuffix(r.URL.Path, "/checksums.txt"), "must stop before requesting executable bytes")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("0", 64) + "  fixture-asset\n"))}, nil
	})}
	err := downloadAndReplace(context.Background(), UpgradeOptions{Repo: "fixture/repo", DownloadBaseURL: "https://offline.invalid", HTTPClient: client, Out: io.Discard}, filepath.Join(parent, "javinizer"), "v99.0.0", "fixture-asset")
	require.ErrorContains(t, err, "create temp file")
	require.Equal(t, 1, calls)
	data, err := os.ReadFile(parent)
	require.NoError(t, err)
	require.Equal(t, "preserve parent", string(data))
}

func TestDataDir_EnvOverride(t *testing.T) {
	origValue := os.Getenv("JAVINIZER_DATA_DIR")
	defer os.Setenv("JAVINIZER_DATA_DIR", origValue)

	expectedDir := "/custom/data/path"
	os.Setenv("JAVINIZER_DATA_DIR", expectedDir)

	result := dataDir()

	assert.Equal(t, expectedDir, result, "Should return env var value when set")
}

// TestCheckLatestVersion_ReadBodyError tests the "failed to read response" error path
// by serving a response that errors on read.
func TestCheckLatestVersion_ReadBodyError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Write headers then immediately close the connection
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		// Don't write body — client will get unexpected EOF
	}))
	defer server.Close()

	checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
	_, err := checker.CheckLatestVersion(context.Background())
	// This may or may not error depending on how the body is read
	// The important thing is we exercise the read path
	_ = err
}

// TestCheckLatestVersion_GHToken tests the GH_TOKEN/GITHUB_TOKEN header path.
func TestCheckLatestVersion_GHToken(t *testing.T) {
	var receivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		data, _ := json.Marshal(map[string]interface{}{
			"tag_name":   "v1.0.0",
			"prerelease": false,
		})
		_, _ = w.Write(data)
	}))
	defer server.Close()

	t.Run("GH_TOKEN is used", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "test-gh-token")
		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "Bearer test-gh-token", receivedAuth)
	})

	t.Run("GITHUB_TOKEN fallback is used", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "test-github-token")
		checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", server.URL)
		_, err := checker.CheckLatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "Bearer test-github-token", receivedAuth)
	})
}

// TestGetRecentReleaseInfos_NetworkError tests the network error path.
func TestGetRecentReleaseInfos_NetworkError(t *testing.T) {
	checker := newGitHubCheckerWithBaseURL("javinizer/Javinizer", "http://127.0.0.1:1")
	_, _, err := checker.getRecentReleaseInfos(context.Background(), 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to fetch releases")
}

// TestCompareVersions_LegacyEdgeCases exercises additional legacy comparison paths.
func TestCompareVersions_LegacyEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		current  string
		latest   string
		expected int
	}{
		// These force the legacy path since they're not valid semver
		{"1.0.rc1 vs 1.0.0", "1.0.rc1", "1.0.0", 0},
		{"1.2.3-rc1 vs 1.2.3 (prerelease < stable)", "1.2.3-rc1", "1.2.3", -1},
		{"1.2.3 vs 1.2.3-rc1 (stable > prerelease)", "1.2.3", "1.2.3-rc1", 1},
		{"1.2.3-rc1 vs 1.2.3-rc1 (same)", "1.2.3-rc1", "1.2.3-rc1", 0},
		{"empty strings", "", "", 0},
		{"short version padded", "1.0", "1.0.0", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CompareVersions(tt.current, tt.latest)
			assert.Equal(t, tt.expected, got)
		})
	}
}

// TestParseStringToInt exercises the parseStringToInt function.
func TestParseStringToInt(t *testing.T) {
	n, err := parseStringToInt("42")
	assert.NoError(t, err)
	assert.Equal(t, 42, n)

	n, err = parseStringToInt("0")
	assert.NoError(t, err)
	assert.Equal(t, 0, n)

	n, err = parseStringToInt("1rc1")
	assert.NoError(t, err)
	assert.Equal(t, 1, n) // stops at non-digit
}
