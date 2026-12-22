package models

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScraperResultJSONUnmarshal tests ScraperResult JSON unmarshaling (AC-2.5.2)
func TestScraperResultJSONUnmarshal(t *testing.T) {
	tests := []struct {
		name       string
		jsonString string
		wantErr    bool
		validate   func(*testing.T, *ScraperResult)
	}{
		{
			name:       "unmarshal valid JSON to ScraperResult",
			jsonString: `{"source":"r18dev","id":"IPX-123","title":"Test Movie","actresses":[{"dmm_id":123456,"japanese_name":"波多野結衣"}],"genres":["Drama"]}`,
			wantErr:    false,
			validate: func(t *testing.T, sr *ScraperResult) {
				assert.Equal(t, "r18dev", sr.Source)
				assert.Equal(t, "IPX-123", sr.ID)
				assert.Equal(t, "Test Movie", sr.Title)
				assert.Len(t, sr.Actresses, 1)
				assert.Equal(t, 123456, sr.Actresses[0].DMMID)
				assert.Len(t, sr.Genres, 1)
			},
		},
		{
			name:       "unmarshal with missing fields uses zero values",
			jsonString: `{"source":"dmm","id":"IPX-456","title":"Minimal"}`,
			wantErr:    false,
			validate: func(t *testing.T, sr *ScraperResult) {
				assert.Equal(t, "dmm", sr.Source)
				assert.Equal(t, "IPX-456", sr.ID)
				assert.Equal(t, "Minimal", sr.Title)
				assert.Nil(t, sr.ReleaseDate, "missing ReleaseDate should be nil")
				assert.Equal(t, 0, sr.Runtime, "missing Runtime should be zero")
				assert.Empty(t, sr.Actresses, "missing actresses should be empty array")
			},
		},
		{
			name:       "unmarshal invalid JSON returns error",
			jsonString: `{"source":"invalid" "missing comma"}`,
			wantErr:    true,
			validate:   nil,
		},
		{
			name:       "unmarshal with extra JSON fields ignored gracefully",
			jsonString: `{"source":"r18dev","id":"IPX-789","title":"Extra Fields","extra_field":"should_be_ignored","another_extra":123}`,
			wantErr:    false,
			validate: func(t *testing.T, sr *ScraperResult) {
				assert.Equal(t, "r18dev", sr.Source)
				assert.Equal(t, "IPX-789", sr.ID)
				assert.Equal(t, "Extra Fields", sr.Title)
				// Extra fields are ignored, struct should be valid
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var result ScraperResult
			err := json.Unmarshal([]byte(tt.jsonString), &result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)
			if tt.validate != nil {
				tt.validate(t, &result)
			}
		})
	}
}

// TestActressInfoFullNameMethod tests ActressInfo.FullName() method (AC-2.5.5)
func TestActressInfoFullNameMethod(t *testing.T) {
	tests := []struct {
		name         string
		actress      *ActressInfo
		expectedName string
	}{
		{
			name: "full name with first and last",
			actress: &ActressInfo{
				FirstName:    "Yui",
				LastName:     "Hatano",
				JapaneseName: "波多野結衣",
			},
			expectedName: "Hatano Yui",
		},
		{
			name: "first name only",
			actress: &ActressInfo{
				FirstName:    "Yui",
				LastName:     "",
				JapaneseName: "結衣",
			},
			expectedName: "Yui",
		},
		{
			name: "japanese name fallback",
			actress: &ActressInfo{
				FirstName:    "",
				LastName:     "",
				JapaneseName: "波多野結衣",
			},
			expectedName: "波多野結衣",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fullName := tt.actress.FullName()
			assert.Equal(t, tt.expectedName, fullName)
		})
	}
}

func TestScraperResultNormalizeMediaURLs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		input      string
		wantPoster string // PosterURL is left unchanged: ps.jpg is the portrait poster
		wantCover  string // CoverURL is upgraded to pl.jpg (the landscape jacket)
	}{
		{
			name:       "pics dmm ps stays as poster, cover upgraded",
			input:      "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg",
			wantPoster: "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg",
			wantCover:  "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg",
		},
		{
			name:       "awsimgsrc co jp ps stays as poster, cover upgraded",
			input:      "https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535ps.jpg",
			wantPoster: "https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535ps.jpg",
			wantCover:  "https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:       "awsimgsrc com ps stays as poster, cover upgraded",
			input:      "https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535ps.jpg",
			wantPoster: "https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535ps.jpg",
			wantCover:  "https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535pl.jpg",
		},
		{
			name:       "keeps query string on cover",
			input:      "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg?foo=bar",
			wantPoster: "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg?foo=bar",
			wantCover:  "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg?foo=bar",
		},
		{
			name:       "non dmm url unchanged",
			input:      "https://images.example.com/aldn560ps.jpg",
			wantPoster: "https://images.example.com/aldn560ps.jpg",
			wantCover:  "https://images.example.com/aldn560ps.jpg",
		},
		{
			name:       "already pl unchanged",
			input:      "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg",
			wantPoster: "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg",
			wantCover:  "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ScraperResult{
				PosterURL: tt.input,
				CoverURL:  tt.input,
			}
			result.NormalizeMediaURLs()
			assert.Equal(t, tt.wantPoster, result.PosterURL)
			assert.Equal(t, tt.wantCover, result.CoverURL)
		})
	}
}

func TestScraperResultNormalizeMediaURLs_NilReceiver(t *testing.T) {
	t.Parallel()

	var result *ScraperResult
	assert.NotPanics(t, func() {
		result.NormalizeMediaURLs()
	})
}

func TestReplacePathSuffixIgnoreCase(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		suffix      string
		replacement string
		want        string
	}{
		{"replaces suffix", "/path/to/file.PS.jpg", "ps.jpg", "pl.jpg", "/path/to/file.pl.jpg"},
		{"no match returns original", "/path/to/file.png", "ps.jpg", "pl.jpg", "/path/to/file.png"},
		{"case insensitive", "/path/PS.JPG", "ps.jpg", "pl.jpg", "/path/pl.jpg"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := replacePathSuffixIgnoreCase(tc.path, tc.suffix, tc.replacement)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNormalizeDMMPosterURL_EdgeCases(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty string", "", ""},
		{"whitespace only", "  ", ""},
		{"invalid url", "://not-a-url", "://not-a-url"},
		{"non-DMM host unchanged", "https://example.com/img/ps.jpg", "https://example.com/img/ps.jpg"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeDMMPosterURL(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestScraperResult_Clone(t *testing.T) {
	t.Run("nil receiver returns nil", func(t *testing.T) {
		var sr *ScraperResult
		assert.Nil(t, sr.Clone())
	})

	t.Run("deep copies slices and pointers", func(t *testing.T) {
		date := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
		orig := &ScraperResult{
			Source:        "dmm",
			ID:            "IPX-1",
			ReleaseDate:   &date,
			Rating:        &Rating{Score: 9.5, Votes: 100},
			Actresses:     []ActressInfo{{FirstName: "A"}},
			Genres:        []string{"Drama"},
			ScreenshotURL: []string{"s1.jpg"},
			Translations:  []MovieTranslation{{Language: "en", Title: "Eng"}},
		}

		clone := orig.Clone()
		require.NotNil(t, clone)
		assert.Equal(t, orig, clone)

		clone.Actresses[0].FirstName = "B"
		clone.Genres[0] = "Comedy"
		clone.ScreenshotURL[0] = "s2.jpg"
		clone.Translations[0].Title = "Changed"
		*clone.ReleaseDate = time.Time{}
		clone.Rating.Score = 0

		assert.Equal(t, "A", orig.Actresses[0].FirstName, "Actresses slice must be deep-copied")
		assert.Equal(t, "Drama", orig.Genres[0], "Genres slice must be deep-copied")
		assert.Equal(t, "s1.jpg", orig.ScreenshotURL[0], "ScreenshotURL slice must be deep-copied")
		assert.Equal(t, "Eng", orig.Translations[0].Title, "Translations slice must be deep-copied")
		assert.Equal(t, date, *orig.ReleaseDate, "ReleaseDate pointer must be deep-copied")
		assert.Equal(t, 9.5, orig.Rating.Score, "Rating pointer must be deep-copied")
	})

	t.Run("nil slices and pointers stay nil", func(t *testing.T) {
		clone := (&ScraperResult{Source: "x"}).Clone()
		require.NotNil(t, clone)
		assert.Nil(t, clone.ReleaseDate)
		assert.Nil(t, clone.Rating)
		assert.Nil(t, clone.Actresses)
		assert.Nil(t, clone.Genres)
		assert.Nil(t, clone.ScreenshotURL)
		assert.Nil(t, clone.Translations)
	})
}

func TestNewScraperStatusErrorClassifiesKinds(t *testing.T) {
	tests := []struct {
		status int
		want   ScraperErrorKind
	}{
		{status: 404, want: ScraperErrorKindNotFound},
		{status: 429, want: ScraperErrorKindRateLimited},
		{status: 401, want: ScraperErrorKindBlocked},
		{status: 403, want: ScraperErrorKindBlocked},
		{status: 451, want: ScraperErrorKindBlocked},
		{status: 502, want: ScraperErrorKindUnavailable},
		{status: 418, want: ScraperErrorKindUnknown},
	}

	for _, tt := range tests {
		err := NewScraperStatusError("Test", tt.status, "")
		if err.Kind != tt.want {
			t.Fatalf("status %d -> kind %q, want %q", tt.status, err.Kind, tt.want)
		}
	}
}

func TestScraperError_ErrorFallbacks(t *testing.T) {
	tests := []struct {
		name string
		err  *ScraperError
		want string
	}{
		{
			name: "nil receiver",
			err:  nil,
			want: "",
		},
		{
			name: "explicit message wins",
			err: &ScraperError{
				Scraper: "DMM",
				Message: "explicit message",
			},
			want: "explicit message",
		},
		{
			name: "status with scraper",
			err: &ScraperError{
				Scraper:    "DMM",
				StatusCode: 503,
			},
			want: "DMM returned status code 503",
		},
		{
			name: "status without scraper",
			err: &ScraperError{
				StatusCode: 404,
			},
			want: "scraper returned status code 404",
		},
		{
			name: "scraper only",
			err: &ScraperError{
				Scraper: "DMM",
			},
			want: "DMM scraper error",
		},
		{
			name: "generic fallback",
			err:  &ScraperError{},
			want: "scraper error",
		},
	}

	for _, tt := range tests {
		got := tt.err.Error()
		if got != tt.want {
			t.Fatalf("%s: Error() = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestScraperError_Unwrap(t *testing.T) {
	var nilErr *ScraperError
	if nilErr.Unwrap() != nil {
		t.Fatalf("nil receiver Unwrap() should return nil")
	}

	cause := errors.New("root cause")
	err := &ScraperError{Cause: cause}
	if err.Unwrap() != cause {
		t.Fatalf("Unwrap() did not return cause")
	}
}

func TestScraperError_ConstructorsTrimAndDefaults(t *testing.T) {
	notFound := NewScraperNotFoundError("JavDB", "  no result  ")
	if notFound.Message != "no result" {
		t.Fatalf("not found message should be trimmed, got %q", notFound.Message)
	}

	challengeWithMessage := NewScraperChallengeError("JavDB", "  challenge blocked  ")
	if challengeWithMessage.Message != "challenge blocked" {
		t.Fatalf("challenge message should be trimmed, got %q", challengeWithMessage.Message)
	}

	challengeDefault := NewScraperChallengeError("JavDB", "")
	if challengeDefault.Message == "" {
		t.Fatal("expected default challenge message")
	}
	if challengeDefault.Kind != ScraperErrorKindBlocked {
		t.Fatalf("expected blocked kind, got %q", challengeDefault.Kind)
	}
	if !challengeDefault.Temporary || !challengeDefault.Retryable {
		t.Fatal("expected challenge error to be temporary and retryable")
	}
}

func TestR18DumpReferencesAreOpaqueOwnedAndNeverJSONAuthority(t *testing.T) {
	var absent *ScraperResult
	require.Nil(t, absent.R18DumpActorReferences())
	r := &ScraperResult{Title: "Keep omitted public fields"}
	require.Nil(t, r.R18DumpActorReferences())
	ids := []string{"7", "007", "opaque-A"}
	r.SetR18DumpActorReferences(ids)
	ids[0] = "changed"
	require.Equal(t, []string{"7", "007", "opaque-A"}, r.R18DumpActorReferences())
	getter := r.R18DumpActorReferences()
	getter[0] = "changed"
	clone := r.Clone()
	clone.SetR18DumpActorReferences([]string{"other"})
	require.Equal(t, []string{"7", "007", "opaque-A"}, r.R18DumpActorReferences())
	encoded, err := json.Marshal(r)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "opaque-A")
	require.NoError(t, json.Unmarshal([]byte(`{"source":"r18dev","r18DumpActorReferences":["7"],"r18_dump_actor_references":["007"]}`), r))
	require.Nil(t, r.R18DumpActorReferences())
	require.Equal(t, "Keep omitted public fields", r.Title)
	r.SetR18DumpActorReferences([]string{"7"})
	require.Error(t, json.Unmarshal([]byte(`{"title":7}`), r))
	require.Nil(t, r.R18DumpActorReferences(), "failed typed JSON decode still clears authority")
	r.SetR18DumpActorReferences([]string{})
	require.NotNil(t, r.R18DumpActorReferences(), "known empty dump cast is not HTTP identity")
	require.NotNil(t, r.Clone().R18DumpActorReferences())
	r.SetR18DumpActorReferences(nil)
	require.Nil(t, r.R18DumpActorReferences())
	r.SetR18DumpActorReferences(make([]string, 1000))
	require.Len(t, r.R18DumpActorReferences(), 65, "retain one bounded overflow sentinel")
}

// TestTableName tests the TableName() methods
func TestTableName(t *testing.T) {
	tests := []struct {
		name     string
		model    interface{ TableName() string }
		expected string
	}{
		{"Movie", Movie{}, "movies"},
		{"MovieTranslation", MovieTranslation{}, "movie_translations"},
		{"Actress", Actress{}, "actresses"},
		{"Genre", Genre{}, "genres"},
		{"MovieTag", MovieTag{}, "movie_tags"},
		{"History", History{}, "history"},
		{"Profile", Profile{}, "profiles"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.model.TableName()
			if result != tt.expected {
				t.Errorf("%s.TableName() = %q, want %q", tt.name, result, tt.expected)
			}
		})
	}
}

func TestHistoryOperation_String(t *testing.T) {
	assert.Equal(t, "scrape", HistoryOpScrape.String())
	assert.Equal(t, "organize", HistoryOpOrganize.String())
	assert.Equal(t, "download", HistoryOpDownload.String())
	assert.Equal(t, "nfo", HistoryOpNFO.String())
}

func TestHistoryOperation_ScanInvalid(t *testing.T) {
	var op HistoryOperation
	op.Scan(123) // no-op for unsupported types
	assert.Equal(t, HistoryOperation(""), op)
}

func TestHistoryOperation_Value(t *testing.T) {
	v, err := HistoryOpScrape.Value()
	require.NoError(t, err)
	assert.Equal(t, "scrape", v)
}

func TestHistoryStatus_String(t *testing.T) {
	assert.Equal(t, "success", HistoryStatusSuccess.String())
	assert.Equal(t, "failed", HistoryStatusFailed.String())
	assert.Equal(t, "reverted", HistoryStatusReverted.String())
}

func TestHistoryStatus_ScanInvalid(t *testing.T) {
	var s HistoryStatus
	s.Scan(42) // no-op for unsupported types
	assert.Equal(t, HistoryStatus(""), s)
}

func TestHistoryStatus_Value(t *testing.T) {
	v, err := HistoryStatusSuccess.Value()
	require.NoError(t, err)
	assert.Equal(t, "success", v)
}

func TestFormatActressName_FullName(t *testing.T) {
	a := Actress{
		FirstName:    "John",
		LastName:     "Doe",
		JapaneseName: "山田",
	}
	result := FormatActressName(a, FormatActressNameOptions{})
	assert.Contains(t, result, "Doe")
}

func TestFormatActressName_OnlyLastName(t *testing.T) {
	a := Actress{LastName: "Doe"}
	result := FormatActressName(a, FormatActressNameOptions{})
	assert.Contains(t, result, "Doe")
}

func TestFormatActressName_OnlyJapaneseName(t *testing.T) {
	a := Actress{JapaneseName: "山田"}
	result := FormatActressName(a, FormatActressNameOptions{JapaneseNames: true})
	assert.Equal(t, "山田", result)
}

func TestFormatActressName_Empty(t *testing.T) {
	a := Actress{}
	result := FormatActressName(a, FormatActressNameOptions{})
	assert.Equal(t, "Unknown", result)
}

func TestFormatActressName_FirstNameOrder(t *testing.T) {
	a := Actress{FirstName: "John", LastName: "Doe"}
	result := FormatActressName(a, FormatActressNameOptions{FirstNameOrder: true})
	assert.Equal(t, "John Doe", result)
}

func TestFormatActressName_SkipUnknown(t *testing.T) {
	a := Actress{}
	result := FormatActressName(a, FormatActressNameOptions{UnknownActressMode: UnknownActressModeSkip})
	assert.Equal(t, "", result)
}

func TestOrchestrationState_Clone(t *testing.T) {
	errMsg := "poster failed"
	orig := OrchestrationState{
		DisplayTitleApplied: true,
		PosterGenerated:     false,
		Persisted:           true,
		PosterError:         &errMsg,
	}
	cloned := orig.Clone()
	assert.Equal(t, orig.DisplayTitleApplied, cloned.DisplayTitleApplied)
	assert.Equal(t, orig.Persisted, cloned.Persisted)
	assert.Equal(t, *orig.PosterError, *cloned.PosterError)
	*cloned.PosterError = "changed"
	assert.NotEqual(t, *orig.PosterError, *cloned.PosterError)
}

func TestOrchestrationState_CloneNil(t *testing.T) {
	var orig *OrchestrationState
	cloned := orig.Clone()
	assert.Equal(t, OrchestrationState{}, cloned)
}

func TestRescrapeStatus_Scan(t *testing.T) {
	var rs RescrapeStatus
	err := rs.Scan([]byte(`"needed"`))
	require.NoError(t, err)
}

func TestRescrapeStatus_ScanInvalid(t *testing.T) {
	var rs RescrapeStatus
	err := rs.Scan(123)
	assert.Error(t, err)
}

func TestRescrapeStatus_Value(t *testing.T) {
	rs := RescrapeStatusSuccess
	v, err := rs.Value()
	require.NoError(t, err)
	assert.Equal(t, "success", v)
}

func TestResolveSearchQueryForScraper_NoResolver(t *testing.T) {
	// A scraper that doesn't implement ScraperQueryResolver returns input unchanged, false
	s := &mockNoResolverScraper{}
	result, ok := ResolveSearchQueryForScraper(s, "ABC-001")
	assert.Equal(t, "", result)
	assert.False(t, ok)
}

// mockNoResolverScraper is a minimal Scraper that doesn't implement ScraperQueryResolver
type mockNoResolverScraper struct{}

func (m *mockNoResolverScraper) Name() string { return "mock" }
func (m *mockNoResolverScraper) Search(_ context.Context, _ string) (*ScraperResult, error) {
	return nil, nil
}
func (m *mockNoResolverScraper) GetURL(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockNoResolverScraper) IsEnabled() bool                                    { return true }
func (m *mockNoResolverScraper) Close() error                                       { return nil }
func (m *mockNoResolverScraper) Config() *ScraperSettings                           { return &ScraperSettings{Enabled: true} }

func TestFormatActressNameV4(t *testing.T) {
	tests := []struct {
		name     string
		actress  Actress
		opts     FormatActressNameOptions
		expected string
	}{
		{"JapaneseName only", Actress{JapaneseName: "田中太郎"}, FormatActressNameOptions{}, "田中太郎"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FormatActressName(tt.actress, tt.opts)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestAPITokenTableNameV4(t *testing.T) {
	token := ApiToken{}
	assert.Equal(t, "api_tokens", token.TableName())
}

func TestRescrapeStatusStringV4(t *testing.T) {
	rs := RescrapeStatus("completed")
	result := rs.String()
	assert.Equal(t, "completed", result)
}

func TestRescrapeStatusMarshalJSONV4(t *testing.T) {
	rs := RescrapeStatus("completed")
	data, err := rs.MarshalJSON()
	assert.NoError(t, err)
	assert.Equal(t, `"completed"`, string(data))
}

func TestRescrapeStatusUnmarshalJSONV4(t *testing.T) {
	var rs RescrapeStatus
	err := rs.UnmarshalJSON([]byte(`"pending"`))
	assert.NoError(t, err)
	assert.Equal(t, RescrapeStatus("pending"), rs)
}

func TestProxyRedactV4(t *testing.T) {
	proxy := ProxyConfig{
		Enabled:  true,
		Profiles: map[string]ProxyProfile{"test": {URL: "http://user:pass@proxy.example.com:8080"}},
	}
	redacted := proxy.Redact()
	if p, ok := redacted.Profiles["test"]; ok {
		// Credentials should be redacted (not contain plaintext user:pass)
		assert.NotContains(t, p.URL, "user:pass")
	}
}

func TestRedactProxyProfilesV4(t *testing.T) {
	profiles := map[string]ProxyProfile{
		"test": {
			URL: "http://user:pass@proxy.example.com:8080",
		},
	}
	cfg := ProxyConfig{Enabled: true, Profiles: profiles}
	redacted := cfg.Redact()
	require.NotNil(t, redacted.Profiles)
}
