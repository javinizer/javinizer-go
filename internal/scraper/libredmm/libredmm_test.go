// Additional test cases for libredmm scraper coverage

package libredmm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseReleaseDate tests release date parsing
func TestParseReleaseDate(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    time.Time
		hasWant bool
	}{
		{
			name:    "RFC3339 format",
			input:   "2024-01-15T00:00:00Z",
			want:    time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC),
			hasWant: true,
		},
		{
			name:    "RFC3339 with fractional seconds",
			input:   "2024-01-15T12:30:45.123456Z",
			want:    time.Date(2024, 1, 15, 12, 30, 45, 123456000, time.UTC),
			hasWant: true,
		},
		{
			name:    "Simple date format",
			input:   "2024-01-15",
			want:    time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC),
			hasWant: true,
		},
		{
			name:    "DateTime format",
			input:   "2024-01-15 12:30:45",
			want:    time.Date(2024, 1, 15, 12, 30, 45, 0, time.UTC),
			hasWant: true,
		},
		{
			name:    "empty string",
			input:   "",
			hasWant: false,
		},
		{
			name:    "invalid format",
			input:   "invalid",
			hasWant: false,
		},
		{
			name:    "Japanese format",
			input:   "2024/01/15",
			hasWant: false,
		},
		{
			name:    "whitespace only",
			input:   "   ",
			hasWant: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseReleaseDate(tt.input)

			if tt.hasWant {
				require.NotNil(t, result)
				assert.Equal(t, tt.want.Unix(), result.Unix())
			} else {
				assert.Nil(t, result)
			}
		})
	}
}

// TestParseActresses tests actress parsing
func TestParseActresses(t *testing.T) {
	tests := []struct {
		name    string
		entries []actressPayload
		base    string
		wantLen int
	}{
		{
			name: "single Western actress",
			entries: []actressPayload{
				{Name: "Alice Johnson", ImageURL: "https://example.com/alice.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "single Japanese actress",
			entries: []actressPayload{
				{Name: "山田花子", ImageURL: "https://example.com/hanako.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "multiple actresses",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: "https://example.com/alice.jpg"},
				{Name: "Bob", ImageURL: "https://example.com/bob.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 2,
		},
		{
			name: "duplicate actresses deduplicated",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: "https://example.com/alice.jpg"},
				{Name: "Alice", ImageURL: "https://example.com/alice2.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name:    "empty entries",
			entries: []actressPayload{},
			base:    "https://www.libredmm.com",
			wantLen: 0,
		},
		{
			name: "empty name skipped",
			entries: []actressPayload{
				{Name: "", ImageURL: "https://example.com/empty.jpg"},
				{Name: "Valid", ImageURL: "https://example.com/valid.jpg"},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
		{
			name: "empty image URL",
			entries: []actressPayload{
				{Name: "Alice", ImageURL: ""},
			},
			base:    "https://www.libredmm.com",
			wantLen: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseActresses(tt.entries, tt.base)
			assert.Len(t, result, tt.wantLen)
		})
	}
}

// TestNormalizeMovieURL tests URL normalization
func TestNormalizeMovieURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		base  string
		want  string
		ok    bool
	}{
		{
			name:  "movie URL with JSON suffix",
			input: "https://www.libredmm.com/movies/IPX-535.json",
			base:  "https://www.libredmm.com",
			want:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			ok:    true,
		},
		{
			name:  "movie URL without JSON suffix",
			input: "https://www.libredmm.com/movies/IPX-535",
			base:  "https://www.libredmm.com",
			want:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			ok:    true,
		},
		{
			name:  "api v1 movie URL",
			input: "https://www.libredmm.com/api/v1/movies/IPX-535",
			base:  "https://www.libredmm.com",
			want:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			ok:    true,
		},
		{
			name:  "search URL with query",
			input: "https://www.libredmm.com/search?q=IPX535",
			base:  "https://www.libredmm.com",
			want:  "https://www.libredmm.com/api/v1/movies/IPX535",
			ok:    true,
		},
		{
			name:  "search URL with CID parameter",
			input: "https://www.libredmm.com/search?cid=IPX-535",
			base:  "https://www.libredmm.com",
			want:  "", // normalizeMovieURL only handles 'q' parameter, not 'cid'
			ok:    false,
		},
		{
			name:  "non-HTTP URL",
			input: "IPX535",
			base:  "https://www.libredmm.com",
			want:  "",
			ok:    false,
		},
		{
			name:  "non-libredmm URL",
			input: "https://www.mgstage.com/product/MIDE-123",
			base:  "https://www.libredmm.com",
			want:  "",
			ok:    false,
		},
		{
			name:  "invalid URL",
			input: "not-a-url",
			base:  "https://www.libredmm.com",
			want:  "",
			ok:    false,
		},
		{
			name:  "URL with special characters in path",
			input: "https://www.libredmm.com/movies/IPX%20535",
			base:  "https://www.libredmm.com",
			want:  "https://www.libredmm.com/api/v1/movies/IPX%20535",
			ok:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, ok := normalizeMovieURL(tt.input, tt.base)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestBuildSearchURL tests search URL building
func TestBuildSearchURL(t *testing.T) {
	tests := []struct {
		name  string
		base  string
		query string
		want  string
	}{
		{
			name:  "standard query",
			base:  "https://www.libredmm.com",
			query: "IPX535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX535",
		},
		{
			name:  "query with spaces",
			base:  "https://www.libredmm.com",
			query: "IPX 535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX%20535",
		},
		{
			name:  "base with trailing slash",
			base:  "https://www.libredmm.com/",
			query: "IPX535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX535",
		},
		{
			name:  "empty query",
			base:  "https://www.libredmm.com",
			query: "",
			want:  "https://www.libredmm.com/api/v1/movies/",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := buildSearchURL(tt.base, tt.query)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestExtractIDFromURL tests ID extraction from URLs
func TestExtractIDFromURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{
			name: "movie URL singular (not supported)",
			url:  "https://www.libredmm.com/movie/ipx-535",
			want: "",
		},
		{
			name: "movie URL with JSON suffix singular (not supported)",
			url:  "https://www.libredmm.com/movie/ipx-535.json",
			want: "",
		},
		{
			name: "movies URL plural",
			url:  "https://www.libredmm.com/movies/IPX-535",
			want: "IPX-535",
		},
		{
			name: "search URL with q parameter (not supported, use cid)",
			url:  "https://www.libredmm.com/search?q=ipx-535",
			want: "",
		},
		{
			name: "search URL with cid parameter",
			url:  "https://www.libredmm.com/search?cid=ipx-535",
			want: "ipx-535",
		},
		{
			name: "URL with CID in path",
			url:  "https://www.libredmm.com/movie/?cid=ipx-535",
			want: "ipx-535",
		},
		{
			name: "empty URL",
			url:  "",
			want: "",
		},
		{
			name: "invalid URL",
			url:  "not-a-url",
			want: "",
		},
		{
			name: "URL with special characters",
			url:  "https://www.libredmm.com/movies/IPX%20535",
			want: "IPX 535",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractIDFromURL(tt.url)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestResolveURL tests URL resolution
func TestResolveURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		raw  string
		want string
	}{
		{
			name: "absolute URL unchanged",
			base: "https://example.com/foo/bar",
			raw:  "https://other.com/x",
			want: "https://other.com/x",
		},
		{
			name: "protocol-relative URL",
			base: "https://example.com/foo/bar",
			raw:  "//cdn.example.com/image.jpg",
			want: "https://cdn.example.com/image.jpg",
		},
		{
			name: "root-relative URL",
			base: "https://example.com/foo/bar",
			raw:  "/baz",
			want: "https://example.com/baz",
		},
		{
			name: "relative path",
			base: "https://example.com/foo/bar",
			raw:  "qux",
			want: "https://example.com/foo/qux",
		},
		{
			name: "parent directory",
			base: "https://example.com/foo/bar",
			raw:  "../baz",
			want: "https://example.com/baz",
		},
		{
			name: "empty raw URL",
			base: "https://example.com/foo/bar",
			raw:  "",
			want: "",
		},
		{
			name: "whitespace only",
			base: "https://example.com/foo/bar",
			raw:  "   ",
			want: "",
		},
		{
			name: "URL with query params",
			base: "https://example.com/foo/bar",
			raw:  "image.jpg?foo=bar",
			// Shared ResolveURL correctly resolves relative URLs with query params
			want: "https://example.com/foo/image.jpg?foo=bar",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scraperutil.ResolveURL(tt.base, tt.raw)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestDedupeStrings tests string deduplication
func TestDedupeStrings(t *testing.T) {
	tests := []struct {
		name  string
		input []string
		want  []string
	}{
		{
			name:  "simple deduplication",
			input: []string{"a", "b", "a", "c"},
			want:  []string{"a", "b", "c"},
		},
		{
			name:  "all duplicates",
			input: []string{"a", "a", "a"},
			want:  []string{"a"},
		},
		{
			name:  "empty input",
			input: []string{},
			want:  []string{},
		},
		{
			name:  "empty strings filtered out",
			input: []string{"", "a", "", "b", ""},
			want:  []string{"a", "b"},
		},
		{
			name:  "whitespace strings filtered out",
			input: []string{"  ", "a", "   ", "b"},
			want:  []string{"a", "b"},
		},
		{
			name:  "case sensitive",
			input: []string{"A", "a", "B"},
			want:  []string{"A", "a", "B"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := dedupeStrings(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestFirstNonEmpty tests first non-empty string
func TestFirstNamedEntity(t *testing.T) {
	tests := []struct {
		name  string
		input []namedEntity
		want  string
	}{
		{
			name:  "first non-empty",
			input: []namedEntity{{Name: ""}, {Name: ""}, {Name: "hello"}, {Name: ""}},
			want:  "hello",
		},
		{
			name:  "all empty",
			input: []namedEntity{{Name: ""}, {Name: ""}, {Name: ""}},
			want:  "",
		},
		{
			name:  "empty input",
			input: []namedEntity{},
			want:  "",
		},
		{
			name:  "first is non-empty",
			input: []namedEntity{{Name: "first"}, {Name: "second"}, {Name: "third"}},
			want:  "first",
		},
		{
			name:  "whitespace filtered",
			input: []namedEntity{{Name: ""}, {Name: "  "}, {Name: "valid"}},
			want:  "valid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := firstNamedEntity(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestCleanString tests string cleaning
func TestCleanString(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "whitespace trimmed",
			input: "  hello world  ",
			want:  "hello world",
		},
		{
			name:  "non-breaking spaces replaced",
			input: "hello\u00a0world",
			want:  "hello world",
		},
		{
			name:  "multiple spaces collapsed",
			input: "hello    world",
			want:  "hello world",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "only whitespace",
			input: "   \t  ",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scraperutil.CleanString(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestHasJapanese tests Japanese character detection
func TestHasJapanese(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "kanji only",
			input: "山田",
			want:  true,
		},
		{
			name:  "hiragana only",
			input: "やまだ",
			want:  true,
		},
		{
			name:  "katakana only",
			input: "ヤマダ",
			want:  true,
		},
		{
			name:  "mixed Japanese and English",
			input: "山田 Alice",
			want:  true,
		},
		{
			name:  "English only",
			input: "Alice Johnson",
			want:  false,
		},
		{
			name:  "empty string",
			input: "",
			want:  false,
		},
		{
			name:  "numbers and symbols",
			input: "123-456",
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scraperutil.HasJapanese(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestToHTTPS tests HTTP to HTTPS conversion
func TestToHTTPS(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "http converted to https",
			input: "http://example.com/image.jpg",
			want:  "https://example.com/image.jpg",
		},
		{
			name:  "https unchanged",
			input: "https://example.com/image.jpg",
			want:  "https://example.com/image.jpg",
		},
		{
			name:  "already https with path",
			input: "https://cdn.example.com/foo/bar.jpg",
			want:  "https://cdn.example.com/foo/bar.jpg",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "whitespace trimmed and converted",
			input: "  http://example.com  ",
			want:  "https://example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := toHTTPS(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestIsHTTPURL tests HTTP URL detection
func TestIsHTTPURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "http URL",
			input: "http://example.com",
			want:  true,
		},
		{
			name:  "https URL",
			input: "https://example.com",
			want:  true,
		},
		{
			name:  "ftp URL",
			input: "ftp://example.com",
			want:  false,
		},
		{
			name:  "no scheme",
			input: "example.com",
			want:  false,
		},
		{
			name:  "empty string",
			input: "",
			want:  false,
		},
		{
			name:  "invalid URL",
			input: "not-a-url",
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scraperutil.IsHTTPURL(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestWaitForRateLimit tests rate limiting
// TestPayloadToResult tests result conversion from payload
func TestPayloadToResult(t *testing.T) {
	tests := []struct {
		name       string
		payload    *moviePayload
		sourceURL  string
		fallbackID string
		wantErr    bool
	}{
		{
			name: "full payload",
			payload: &moviePayload{
				Code:        "IPX-535",
				BaseCode:    "IPX-535",
				Title:       "Test Movie",
				Description: "Test description",
				ReleaseDate: "2024-01-15",
				Directors:   []namedEntity{{ID: 1, Name: "Director A"}},
				Makers:      []namedEntity{{ID: 2, Name: "Maker A"}},
				Labels:      []namedEntity{{ID: 3, Name: "Label A"}},
				Genres:      []namedEntity{{ID: 4, Name: "Genre A"}},
				Actresses:   []actressPayload{{ID: 10, Name: "Actress A", ImageURL: "https://example.com/a.jpg"}},
				Cover: &coverPayload{
					URL:      "https://example.com/cover.jpg",
					ThumbURL: "https://example.com/thumb.jpg",
				},
				SampleImages: []string{"https://example.com/s1.jpg"},
				Review:       &reviewPayload{Average: 4.5, Count: 10},
				Products:     []productPayload{{ContentID: "ipx00535", Preferred: true}},
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name:       "nil payload",
			payload:    nil,
			sourceURL:  "https://www.libredmm.com/search?q=IPX535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name:       "empty payload uses fallback",
			payload:    &moviePayload{},
			sourceURL:  "https://www.libredmm.com/movies/EMPTY",
			fallbackID: "FALLBACK-ID",
			wantErr:    false,
		},
		{
			name: "review zero not set",
			payload: &moviePayload{
				Code:     "IPX-535",
				BaseCode: "IPX-535",
				Title:    "Test",
				Review:   &reviewPayload{Average: 0, Count: 0},
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
		{
			name: "runtime zero not set",
			payload: &moviePayload{
				Code:           "IPX-535",
				BaseCode:       "IPX-535",
				Title:          "Test",
				RuntimeMinutes: 0,
			},
			sourceURL:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			fallbackID: "IPX535",
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := payloadToResult(tt.payload, tt.sourceURL, tt.fallbackID, nil)

			if tt.wantErr {
				assert.Nil(t, result)
			} else {
				assert.NotNil(t, result)
				assert.Equal(t, "libredmm", result.Source)

				if tt.payload != nil {
					if tt.payload.BaseCode != "" {
						assert.Equal(t, tt.payload.BaseCode, result.ID)
					}
					if tt.payload.Title != "" {
						assert.Equal(t, tt.payload.Title, result.Title)
					}
					if tt.payload.Description != "" {
						assert.Equal(t, tt.payload.Description, result.Description)
					}
				}
			}
		})
	}
}

// TestResolveSearchQuery tests search query resolution
func TestResolveSearchQuery(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		{
			name:  "libredmm movie URL",
			input: "https://www.libredmm.com/movies/IPX-535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX-535",
			ok:    true,
		},
		{
			name:  "libredmm search URL",
			input: "https://www.libredmm.com/search?q=IPX535",
			want:  "https://www.libredmm.com/api/v1/movies/IPX535",
			ok:    true,
		},
		{
			name:  "non-libredmm URL",
			input: "https://www.mgstage.com/product/MIDE-123",
			want:  "",
			ok:    false,
		},
		{
			name:  "plain ID",
			input: "IPX535",
			want:  "",
			ok:    false,
		},
		{
			name:  "empty input",
			input: "",
			want:  "",
			ok:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://www.libredmm.com")
			scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

			result, ok := scraper.ResolveSearchQuery(tt.input)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestGetURLErrorPaths tests GetURL error scenarios
func TestGetURLErrorPaths(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:    "empty ID",
			input:   "",
			wantErr: true,
		},
		{
			name:    "whitespace only",
			input:   "   ",
			wantErr: true,
		},
		{
			name:    "plain ID returns search URL",
			input:   "IPX535",
			wantErr: false,
		},
		{
			name:    "movie ID with hyphen",
			input:   "IPX-535",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := testSettings("https://www.libredmm.com")
			scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})

			url, err := scraper.GetURL(context.Background(), tt.input)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Empty(t, url)
			} else {
				assert.NoError(t, err)
				assert.Contains(t, url, "libredmm.com")
			}
		})
	}
}

// TestSearchProcessingTimeout tests timeout during processing
func TestSearchProcessingTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/movies/ZZZ-99999":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprint(w, `{"err":"still processing"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	settings := testSettings(server.URL)

	scraper := newScraper(&settings, nil, models.FlareSolverrConfig{})
	scraper.maxPollAttempts = 2
	scraper.pollInterval = 1 * time.Millisecond

	result, err := scraper.Search(context.Background(), "ZZZ-99999")
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "still processing")
}

// TestPayloadToResultCoverURLFallback tests cover URL fallback when poster probe fails
func TestPayloadToResult_CoverURLFallback(t *testing.T) {
	coverURL := "https://pics.dmm.co.jp/digital/video/118abp880/118abp880pl.jpg"
	payload := &moviePayload{
		Cover: &coverPayload{
			URL:      coverURL,
			ThumbURL: "https://pics.dmm.co.jp/digital/video/118abp880/118abp880ps.jpg",
		},
		Code:     "ABP-880",
		BaseCode: "ABP-880",
		Products: []productPayload{{ContentID: "118abp880", Preferred: true}},
		Title:    "Movie Title",
	}

	// Force the exact poster probe to fail before any DNS or socket calls.
	requests := 0
	client := &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			requests++
			assert.Equal(t, http.MethodGet, req.Method)
			assert.Equal(t, "https://awsimgsrc.dmm.com/dig/digital/video/118abp880/118abp880ps.jpg", req.URL.String())
			return nil, fmt.Errorf("network disabled")
		}),
	}

	result := payloadToResult(payload, "https://www.libredmm.com/api/v1/movies/ABP-880", "ABP-880", client)
	require.NotNil(t, result)
	expectedCoverURL := "https://awsimgsrc.dmm.com/dig/digital/video/118abp880/118abp880pl.jpg"
	assert.Equal(t, expectedCoverURL, result.CoverURL)
	assert.Equal(t, expectedCoverURL, result.PosterURL)
	assert.True(t, result.ShouldCropPoster)
	assert.Equal(t, 1, requests)
}

// TestStripJSONSuffix tests JSON suffix stripping
func TestStripJSONSuffix(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "JSON suffix removed",
			input: "https://www.libredmm.com/movies/IPX-535.json",
			want:  "https://www.libredmm.com/movies/IPX-535",
		},
		{
			name:  "no JSON suffix unchanged",
			input: "https://www.libredmm.com/movies/IPX-535",
			want:  "https://www.libredmm.com/movies/IPX-535",
		},
		{
			name:  "JSON in filename not removed",
			input: "https://example.com/movies.JSON/file.json",
			want:  "https://example.com/movies.JSON/file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripJSONSuffix(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// TestHasJapanese_FullNames tests full Japanese name detection
func TestHasJapanese_FullNames(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "full name with kanji",
			input: "山田花子",
			want:  true,
		},
		{
			name:  "full name with hiragana",
			input: "やまだはなこ",
			want:  true,
		},
		{
			name:  "full name with katakana",
			input: "ヤマダハナコ",
			want:  true,
		},
		{
			name:  "full name with mixed scripts",
			input: "山田 ハナコ",
			want:  true,
		},
		{
			name:  "English name",
			input: "Alice Johnson",
			want:  false,
		},
		{
			name:  "mixed English and Japanese",
			input: "Alice 山田",
			want:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := scraperutil.HasJapanese(tt.input)
			assert.Equal(t, tt.want, result)
		})
	}
}

// ========== Helper types and functions for testing ==========

// testSettings creates test scraper settings for LibreDMM
func testSettings(baseURL string) models.ScraperSettings {
	return models.ScraperSettings{
		Enabled:   true,
		RateLimit: 0,
		BaseURL:   baseURL,
	}
}

// roundTripperFunc is a test helper for HTTP round tripper
type roundTripperFunc func(req *http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
