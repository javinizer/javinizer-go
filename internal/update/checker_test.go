package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

type edgeTransport func(*http.Request) (*http.Response, error)

func (f edgeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type edgeReadFailure struct{}

func (edgeReadFailure) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (edgeReadFailure) Close() error             { return nil }

func TestCheckLatestVersion_EdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr string
		wantVer string
	}{
		{"403 rate limited", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, "rate limited", ""},
		{"429 rate limited", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, "rate limited", ""},
		{"500 status", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		}, "status 500", ""},
		{"malformed json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{not-json`)) }, "failed to parse response", ""},
		{"read body error", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
		}, "failed to read response", ""},
		{"fallback to name when tag empty", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"","name":"v2.0.0","prerelease":false,"published_at":"2026-03-24T00:00:00Z"}`))
		}, "", "v2.0.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			info, err := newGitHubCheckerWithBaseURL("javinizer/Javinizer", srv.URL).CheckLatestVersion(context.Background())
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantVer, info.Version)
			assert.Empty(t, info.TagName)
		})
	}
}

func TestCheckLatestVersion_FallbackETagAndPrerelease(t *testing.T) {
	t.Run("404 with empty list errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/javinizer/javinizer-go/releases" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		info, err := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", srv.URL).CheckLatestVersion(context.Background())
		require.Error(t, err)
		assert.Nil(t, info)
	})

	t.Run("ETag 304 returns ErrNotModified", func(t *testing.T) {
		const etag = `W/"stable-etag-123"`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/javinizer/Javinizer/releases/latest" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = w.Write([]byte(`{"tag_name":"v1.6.0","name":"Version 1.6.0","prerelease":false,"published_at":"2026-03-20T12:00:00Z"}`))
		}))
		defer srv.Close()
		chk := newGitHubCheckerWithBaseURL("javinizer/Javinizer", srv.URL)
		info, err := chk.CheckLatestVersion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "v1.6.0", info.Version)
		assert.Equal(t, etag, info.ETag)
		chk.SetIfNoneMatch(info.ETag)
		info2, err := chk.CheckLatestVersion(context.Background())
		require.ErrorIs(t, err, ErrNotModified)
		assert.Nil(t, info2)
	})

	t.Run("SkipLatest avoids 404 endpoint", func(t *testing.T) {
		const etag = `W/"prerelease-etag-456"`
		var latestHit int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/javinizer/javinizer-go/releases/latest":
				latestHit++
				w.WriteHeader(http.StatusNotFound)
			case "/repos/javinizer/javinizer-go/releases":
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", etag)
				_, _ = w.Write([]byte(`[{"tag_name":"v0.3.15-alpha","name":"v0.3.15-alpha","prerelease":true}]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		chk := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", srv.URL)
		info, err := chk.CheckLatestVersion(context.Background())
		require.NoError(t, err)
		assert.True(t, info.NoStableLatest)
		assert.Equal(t, 1, latestHit)
		chk.SetSkipLatest(true)
		chk.SetIfNoneMatch(info.ETag)
		_, err = chk.CheckLatestVersion(context.Background())
		require.ErrorIs(t, err, ErrNotModified)
		assert.Equal(t, 1, latestHit)
	})

	t.Run("PreRelease empty list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[]`)) }))
		defer srv.Close()
		chk := newGitHubCheckerWithBaseURL("javinizer/javinizer-go", srv.URL)
		chk.SetPreRelease(true)
		_, err := chk.CheckLatestVersion(context.Background())
		require.ErrorContains(t, err, "no releases found")
	})

	t.Run("PreRelease rate limit", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			var reqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				assert.Equal(t, "/repos/fixture/repo/releases?per_page=1", r.URL.RequestURI())
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0-rc1"}]`)
			}))
			chk := newGitHubCheckerWithBaseURL("fixture/repo", srv.URL)
			chk.SetPreRelease(true)
			latest, err := chk.CheckLatestVersion(context.Background())
			srv.Close()
			require.EqualError(t, err, fmt.Sprintf("prerelease release lookup failed: rate limited by GitHub API (status: %d)", status))
			require.Nil(t, latest)
			require.EqualValues(t, 1, reqs.Load())
		}
	})

	t.Run("filters drafts and honors prerelease flag", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", `"etag-1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v9.9.9", "name": "Draft", "draft": true, "prerelease": false},
				{"tag_name": "", "name": "", "draft": false, "prerelease": false},
				{"tag_name": "v2.0.0", "name": "Unlabeled RC", "draft": false, "prerelease": true, "published_at": "2026-01-01T00:00:00Z"},
				{"tag_name": "", "name": "v1.9.0", "draft": false, "prerelease": false},
			})
		}))
		defer srv.Close()
		infos, etag, err := newGitHubCheckerWithBaseURL("owner/repo", srv.URL).getRecentReleaseInfos(context.Background(), 10)
		require.NoError(t, err)
		assert.Equal(t, `"etag-1"`, etag)
		require.Len(t, infos, 2)
		assert.Equal(t, "v2.0.0", infos[0].Version)
		assert.True(t, infos[0].Prerelease)
		assert.Equal(t, "v1.9.0", infos[1].Version)
		assert.False(t, infos[1].Prerelease)
	})
}

func TestCheckerTransportAuthAndErrors(t *testing.T) {
	t.Run("default repo", func(t *testing.T) {
		chk := NewChecker(defaultRepo)
		github, ok := chk.(*githubChecker)
		require.True(t, ok)
		calls := 0
		github.httpClient.Transport = edgeTransport(func(req *http.Request) (*http.Response, error) {
			calls++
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
		assert.Equal(t, &versionInfo{Version: "v9.9.9", TagName: "v9.9.9", PublishedAt: "2026-01-01T00:00:00Z", ETag: `"fixture-release"`}, info)
	})

	t.Run("preserves lookup failure", func(t *testing.T) {
		cause := errors.New("release endpoint unavailable")
		c := newGitHubCheckerWithBaseURL("fixture/repo", "https://releases.invalid")
		c.envLookup = func(string) string { return "" }
		calls := 0
		c.httpClient = &http.Client{Transport: edgeTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, cause })}
		latest, err := c.CheckLatestVersion(t.Context())
		require.ErrorIs(t, err, cause)
		require.ErrorContains(t, err, "failed to fetch releases")
		require.Nil(t, latest)
		require.Equal(t, 1, calls)
	})

	t.Run("malformed endpoint never requests", func(t *testing.T) {
		calls := 0
		c := newGitHubCheckerWithBaseURL("owner/repo", "https://%invalid")
		c.httpClient = &http.Client{Transport: edgeTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, os.ErrPermission })}
		_, err := c.CheckLatestVersion(context.Background())
		require.ErrorContains(t, err, "failed to create request")
		_, _, err = c.getRecentReleaseInfos(context.Background(), 10)
		require.ErrorContains(t, err, "failed to create request")
		require.Zero(t, calls)
	})

	t.Run("recent releases invalid responses", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   io.ReadCloser
			want   string
		}{
			{"status 502", http.StatusBadGateway, io.NopCloser(strings.NewReader("upstream")), "status 502"},
			{"read failure", http.StatusOK, edgeReadFailure{}, "failed to read response"},
			{"invalid JSON", http.StatusOK, io.NopCloser(strings.NewReader("[")), "failed to parse response"},
		} {
			c := newGitHubChecker("owner/repo")
			c.httpClient = &http.Client{Transport: edgeTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: tc.body, Header: make(http.Header)}, nil
			})}
			infos, etag, err := c.getRecentReleaseInfos(context.Background(), 10)
			require.ErrorContains(t, err, tc.want, tc.name)
			require.Nil(t, infos)
			require.Empty(t, etag)
		}
	})

	t.Run("recent releases network error", func(t *testing.T) {
		_, _, err := newGitHubCheckerWithBaseURL("javinizer/Javinizer", "http://127.0.0.1:1").getRecentReleaseInfos(context.Background(), 10)
		require.ErrorContains(t, err, "failed to fetch releases")
	})

	t.Run("auth token env vars", func(t *testing.T) {
		var receivedAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"tag_name":"v1.0.0","prerelease":false}`))
		}))
		defer srv.Close()
		for _, tc := range []struct{ env, val string }{{"GH_TOKEN", "gh-tok"}, {"GITHUB_TOKEN", "github-tok"}} {
			t.Run(tc.env, func(t *testing.T) {
				t.Setenv("GH_TOKEN", "")
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv(tc.env, tc.val)
				_, err := newGitHubCheckerWithBaseURL("javinizer/Javinizer", srv.URL).CheckLatestVersion(context.Background())
				require.NoError(t, err)
				assert.Equal(t, "Bearer "+tc.val, receivedAuth)
			})
		}
	})

	t.Run("dataDir env override", func(t *testing.T) {
		t.Setenv("JAVINIZER_DATA_DIR", "/custom/data/path")
		assert.Equal(t, "/custom/data/path", dataDir())
	})
}

func TestCompareVersionsAndParseInt(t *testing.T) {
	for _, tc := range []struct {
		current, latest string
		want            int
		nonSemver       bool
	}{
		{"1.0.rc1", "1.0.0", 0, false},
		{"1.2.3-rc1", "1.2.3", -1, false},
		{"1.2.3", "1.2.3-rc1", 1, false},
		{"1.2.3-rc1", "1.2.3-rc1", 0, false},
		{"", "", 0, false},
		{"1.0", "1.0.0", 0, false},
		{"v1.2.3beta", "v1.2.10beta", -1, true},
		{"v1.2.10beta", "v1.2.3beta", 1, true},
		{"v1.2.3-01", "v1.2.3", -1, true},
		{"v1.2.3", "v1.2.3-01", 1, true},
	} {
		if tc.nonSemver {
			require.False(t, semver.IsValid(tc.current) && semver.IsValid(tc.latest))
		}
		assert.Equal(t, tc.want, CompareVersions(tc.current, tc.latest), "%s vs %s", tc.current, tc.latest)
	}

	for _, tc := range []struct {
		in   string
		want int
	}{{"42", 42}, {"0", 0}, {"1rc1", 1}} {
		n, err := parseStringToInt(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, n)
	}
}
