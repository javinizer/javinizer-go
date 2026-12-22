package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScraperResultJSONAndClone(t *testing.T) {
	t.Parallel()
	var sr ScraperResult
	require.NoError(t, json.Unmarshal([]byte(`{"source":"r18dev","id":"IPX-123","title":"Test","actresses":[{"dmm_id":123456,"japanese_name":"波多野結衣"}],"genres":["Drama"],"extra":1}`), &sr))
	assert.Equal(t, "r18dev", sr.Source)
	assert.Equal(t, 123456, sr.Actresses[0].DMMID)
	assert.Len(t, sr.Genres, 1)

	var min ScraperResult
	require.NoError(t, json.Unmarshal([]byte(`{"source":"dmm","id":"IPX-456","title":"Min"}`), &min))
	assert.Nil(t, min.ReleaseDate)
	assert.Empty(t, min.Actresses)
	assert.Error(t, json.Unmarshal([]byte(`{"source":"bad" "x"}`), &min))

	var nilSR *ScraperResult
	assert.Nil(t, nilSR.Clone())

	date := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	orig := &ScraperResult{
		Source: "dmm", ID: "IPX-1", ReleaseDate: &date, Rating: &Rating{Score: 9.5, Votes: 100},
		Actresses: []ActressInfo{{FirstName: "A"}}, Genres: []string{"Drama"},
		ScreenshotURL: []string{"s1.jpg"}, Translations: []MovieTranslation{{Language: "en", Title: "Eng"}},
	}
	clone := orig.Clone()
	require.Equal(t, orig, clone)
	clone.Actresses[0].FirstName = "B"
	clone.Genres[0] = "Comedy"
	clone.ScreenshotURL[0] = "s2.jpg"
	clone.Translations[0].Title = "Changed"
	*clone.ReleaseDate = time.Time{}
	clone.Rating.Score = 0
	assert.Equal(t, "A", orig.Actresses[0].FirstName)
	assert.Equal(t, "Drama", orig.Genres[0])
	assert.Equal(t, "s1.jpg", orig.ScreenshotURL[0])
	assert.Equal(t, "Eng", orig.Translations[0].Title)
	assert.Equal(t, date, *orig.ReleaseDate)
	assert.Equal(t, 9.5, orig.Rating.Score)

	emptyClone := (&ScraperResult{Source: "x"}).Clone()
	assert.Nil(t, emptyClone.ReleaseDate)
	assert.Nil(t, emptyClone.Rating)
	assert.Nil(t, emptyClone.Actresses)
	assert.Nil(t, emptyClone.Genres)
	assert.Nil(t, emptyClone.ScreenshotURL)
	assert.Nil(t, emptyClone.Translations)
}

func TestScraperResultNormalizeMediaURLs(t *testing.T) {
	t.Parallel()
	var nilSR *ScraperResult
	assert.NotPanics(t, func() { nilSR.NormalizeMediaURLs() })

	for _, tc := range []struct{ in, cover string }{
		{"https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg", "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg"},
		{"https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535ps.jpg", "https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535pl.jpg"},
		{"https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535ps.jpg", "https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535pl.jpg"},
		{"https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560ps.jpg?foo=bar", "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg?foo=bar"},
		{"https://images.example.com/aldn560ps.jpg", "https://images.example.com/aldn560ps.jpg"},
		{"https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg", "https://pics.dmm.co.jp/mono/movie/adult/aldn560/aldn560pl.jpg"},
	} {
		sr := &ScraperResult{PosterURL: tc.in, CoverURL: tc.in}
		sr.NormalizeMediaURLs()
		assert.Equal(t, tc.in, sr.PosterURL)
		assert.Equal(t, tc.cover, sr.CoverURL)
	}

	assert.Equal(t, "/path/to/file.pl.jpg", replacePathSuffixIgnoreCase("/path/to/file.PS.jpg", "ps.jpg", "pl.jpg"))
	assert.Equal(t, "/path/to/file.png", replacePathSuffixIgnoreCase("/path/to/file.png", "ps.jpg", "pl.jpg"))
	assert.Equal(t, "", normalizeDMMPosterURL(""))
	assert.Equal(t, "", normalizeDMMPosterURL("  "))
	assert.Equal(t, "://not-a-url", normalizeDMMPosterURL("://not-a-url"))
	assert.Equal(t, "https://example.com/img/ps.jpg", normalizeDMMPosterURL("https://example.com/img/ps.jpg"))
}

func TestScraperError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		want   ScraperErrorKind
	}{
		{404, ScraperErrorKindNotFound}, {429, ScraperErrorKindRateLimited},
		{401, ScraperErrorKindBlocked}, {403, ScraperErrorKindBlocked}, {451, ScraperErrorKindBlocked},
		{502, ScraperErrorKindUnavailable}, {418, ScraperErrorKindUnknown},
	} {
		assert.Equal(t, tc.want, NewScraperStatusError("Test", tc.status, "").Kind)
	}

	for _, tc := range []struct {
		err  *ScraperError
		want string
	}{
		{nil, ""},
		{&ScraperError{Scraper: "DMM", Message: "explicit"}, "explicit"},
		{&ScraperError{Scraper: "DMM", StatusCode: 503}, "DMM returned status code 503"},
		{&ScraperError{StatusCode: 404}, "scraper returned status code 404"},
		{&ScraperError{Scraper: "DMM"}, "DMM scraper error"},
		{&ScraperError{}, "scraper error"},
	} {
		assert.Equal(t, tc.want, tc.err.Error())
	}

	var nilErr *ScraperError
	assert.Nil(t, nilErr.Unwrap())
	cause := errors.New("root")
	assert.Equal(t, cause, (&ScraperError{Cause: cause}).Unwrap())

	assert.Equal(t, "no result", NewScraperNotFoundError("JavDB", "  no result  ").Message)
	assert.Equal(t, "blocked", NewScraperChallengeError("JavDB", "  blocked  ").Message)
	ch := NewScraperChallengeError("JavDB", "")
	assert.NotEmpty(t, ch.Message)
	assert.Equal(t, ScraperErrorKindBlocked, ch.Kind)
	assert.True(t, ch.Temporary && ch.Retryable)

	rateErr := NewScraperStatusError("fixture", 429, "retry later")
	for _, tc := range []struct {
		in   error
		want *ScraperError
	}{
		{nil, nil},
		{nilErr, nil},
		{errors.New("ordinary"), nil},
		{fmt.Errorf("wrap: %w", rateErr), rateErr},
	} {
		got, ok := AsScraperError(tc.in)
		assert.Equal(t, tc.want != nil, ok)
		if tc.want == nil {
			assert.Nil(t, got)
		} else {
			assert.Same(t, tc.want, got)
			assert.True(t, got.Retryable)
		}
	}
}

func TestR18DumpReferencesAreOpaqueOwnedAndNeverJSONAuthority(t *testing.T) {
	t.Parallel()
	var absent *ScraperResult
	assert.Nil(t, absent.R18DumpActorReferences())
	r := &ScraperResult{Title: "Keep"}
	assert.Nil(t, r.R18DumpActorReferences())
	ids := []string{"7", "007", "opaque-A"}
	r.SetR18DumpActorReferences(ids)
	ids[0] = "changed"
	assert.Equal(t, []string{"7", "007", "opaque-A"}, r.R18DumpActorReferences())
	getter := r.R18DumpActorReferences()
	getter[0] = "changed"
	clone := r.Clone()
	clone.SetR18DumpActorReferences([]string{"other"})
	assert.Equal(t, []string{"7", "007", "opaque-A"}, r.R18DumpActorReferences())
	encoded, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "opaque-A")
	require.NoError(t, json.Unmarshal([]byte(`{"source":"r18dev","r18DumpActorReferences":["7"],"r18_dump_actor_references":["007"]}`), r))
	assert.Nil(t, r.R18DumpActorReferences())
	assert.Equal(t, "Keep", r.Title)
	r.SetR18DumpActorReferences([]string{"7"})
	assert.Error(t, json.Unmarshal([]byte(`{"title":7}`), r))
	assert.Nil(t, r.R18DumpActorReferences())
	r.SetR18DumpActorReferences([]string{})
	assert.NotNil(t, r.R18DumpActorReferences())
	assert.NotNil(t, r.Clone().R18DumpActorReferences())
	r.SetR18DumpActorReferences(nil)
	assert.Nil(t, r.R18DumpActorReferences())
	r.SetR18DumpActorReferences(make([]string, 1000))
	assert.Len(t, r.R18DumpActorReferences(), 65)
}

func TestActressFormattingAndMiscModels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a    ActressInfo
		want string
	}{
		{ActressInfo{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}, "Hatano Yui"},
		{ActressInfo{FirstName: "Yui", JapaneseName: "結衣"}, "Yui"},
		{ActressInfo{JapaneseName: "波多野結衣"}, "波多野結衣"},
	} {
		assert.Equal(t, tc.want, tc.a.FullName())
	}

	for _, tc := range []struct {
		a    Actress
		opts FormatActressNameOptions
		want string
	}{
		{Actress{FirstName: "John", LastName: "Doe", JapaneseName: "山田"}, FormatActressNameOptions{}, "Doe John"},
		{Actress{LastName: "Doe"}, FormatActressNameOptions{}, "Doe"},
		{Actress{JapaneseName: "山田"}, FormatActressNameOptions{JapaneseNames: true}, "山田"},
		{Actress{JapaneseName: "田中太郎"}, FormatActressNameOptions{}, "田中太郎"},
		{Actress{}, FormatActressNameOptions{}, "Unknown"},
		{Actress{FirstName: "John", LastName: "Doe"}, FormatActressNameOptions{FirstNameOrder: true}, "John Doe"},
		{Actress{}, FormatActressNameOptions{UnknownActressMode: UnknownActressModeSkip}, ""},
	} {
		assert.Equal(t, tc.want, FormatActressName(tc.a, tc.opts))
	}

	errMsg := "poster failed"
	orig := OrchestrationState{DisplayTitleApplied: true, Persisted: true, PosterError: &errMsg}
	cloned := orig.Clone()
	assert.Equal(t, orig, cloned)
	*cloned.PosterError = "changed"
	assert.Equal(t, "poster failed", *orig.PosterError)
	var nilState *OrchestrationState
	assert.Equal(t, OrchestrationState{}, nilState.Clone())

	q, ok := ResolveSearchQueryForScraper(&mockNoResolverScraper{}, "ABC-001")
	assert.Empty(t, q)
	assert.False(t, ok)

	proxy := ProxyConfig{Enabled: true, Profiles: map[string]ProxyProfile{"test": {URL: "http://user:pass@proxy.example.com:8080"}}}
	redacted := proxy.Redact()
	require.Contains(t, redacted.Profiles, "test")
	assert.NotContains(t, redacted.Profiles["test"].URL, "user:pass")
}

type mockNoResolverScraper struct{}

func (*mockNoResolverScraper) Name() string { return "mock" }
func (*mockNoResolverScraper) Search(_ context.Context, _ string) (*ScraperResult, error) {
	return nil, nil
}
func (*mockNoResolverScraper) GetURL(_ context.Context, _ string) (string, error) { return "", nil }
func (*mockNoResolverScraper) IsEnabled() bool                                    { return true }
func (*mockNoResolverScraper) Close() error                                       { return nil }
func (*mockNoResolverScraper) Config() *ScraperSettings                           { return &ScraperSettings{Enabled: true} }
