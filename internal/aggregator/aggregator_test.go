package aggregator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenreRegexHelpers(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		want    bool
	}{
		{"^Featured", true}, {"mosaic$", true}, {".*mosaic.*", true}, {".+test", true},
		{`\d+`, true}, {"[0-9]", true}, {"(test)", true}, {"test|demo", true},
		{"test?", true}, {"test*", true}, {"test+", true},
		{"Featured Actress", false}, {"Big Tits", false}, {"", false},
	} {
		assert.Equal(t, tc.want, isRegexPattern(tc.pattern), tc.pattern)
	}

	for _, tc := range []struct {
		name     string
		patterns []string
		wantLen  int
	}{
		{"only regex", []string{"^Featured", ".*mosaic.*", "test$"}, 3},
		{"mixed", []string{"^Featured", "Plain Text", ".*mosaic.*"}, 2},
		{"plain", []string{"Featured Actress", "Big Tits"}, 0},
		{"empty", []string{}, 0},
		{"invalid", []string{"^(unclosed", "valid$"}, 1},
	} {
		gp := NewGenreProcessor(MetadataConfigFromApp(&config.MetadataConfig{IgnoreGenres: tc.patterns}), nil)
		assert.Len(t, gp.ignoreGenreRegexes, tc.wantLen, tc.name)
	}
}

func TestRequiredFieldsValidation(t *testing.T) {
	d := time.Date(2023, 1, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		required []string
		movie    *models.ScraperResult
		wantErr  string
	}{
		{"all present", []string{"ID", "Title", "ReleaseDate"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Title: "T", ReleaseDate: &d}, ""},
		{"missing one", []string{"ID", "Title", "Director"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Title: "T"}, "missing required fields: Director"},
		{"missing many", []string{"ID", "Title", "Director", "Maker", "ReleaseDate"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001"}, "missing required fields: Title, Director, Maker, ReleaseDate"},
		{"missing id and title", []string{"ID", "Title"}, &models.ScraperResult{Source: "r18dev"}, "missing required fields: ID, Title"},
		{"case insensitive", []string{"id", "TITLE", "ReLEaSeDate"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Title: "T", ReleaseDate: &d}, ""},
		{"cover and poster", []string{"cover_url", "poster"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", CoverURL: "c", PosterURL: "p"}, ""},
		{"content_id", []string{"content_id"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", ContentID: "ipx00001"}, ""},
		{"rating_score", []string{"rating_score"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Rating: &models.Rating{Score: 4.5, Votes: 100}}, ""},
		{"rating zero valid", []string{"rating"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Rating: &models.Rating{}}, ""},
		{"empty required", []string{}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001"}, ""},
		{"unknown ignored", []string{"ID", "UnknownField"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001"}, ""},
		{"actresses present", []string{"actresses"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Actresses: []models.ActressInfo{{FirstName: "A", LastName: "B"}}}, ""},
		{"actresses empty", []string{"actresses"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Actresses: []models.ActressInfo{}}, "missing required fields: Actresses"},
		{"genres present", []string{"genres"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Genres: []string{"Drama"}}, ""},
		{"screenshots present", []string{"screenshots"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", ScreenshotURL: []string{"https://example.com/1.jpg"}}, ""},
		{"runtime present", []string{"runtime"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001", Runtime: 120}, ""},
		{"runtime zero", []string{"runtime"}, &models.ScraperResult{Source: "r18dev", ID: "IPX-001"}, "missing required fields: Runtime"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agg := newAggregatorNoDB(&Config{
				Metadata:         MetadataConfigFromApp(&config.MetadataConfig{RequiredFields: tc.required, Priority: config.PriorityConfig{Priority: []string{"r18dev"}}}),
				ScrapersPriority: []string{"r18dev"},
			})
			movie, _, err := agg.Aggregate([]*models.ScraperResult{tc.movie})
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.NotNil(t, movie)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, movie)
			}
		})
	}

	aliasGroups := map[string][]string{
		"ContentID":     {"contentid", "content_id", "CONTENTID"},
		"CoverURL":      {"coverurl", "cover_url", "cover", "COVER"},
		"PosterURL":     {"posterurl", "poster_url", "poster"},
		"TrailerURL":    {"trailerurl", "trailer_url", "trailer"},
		"Screenshots":   {"screenshots", "screenshot_url", "screenshoturl", "SCREENSHOTURL"},
		"OriginalTitle": {"originaltitle", "original_title"},
		"ReleaseDate":   {"releasedate", "release_date"},
		"Label":         {"label"},
		"Description":   {"plot"},
		"Series":        {"set"},
		"Genres":        {"genre"},
	}
	for canonical, aliases := range aliasGroups {
		for _, alias := range aliases {
			err := validateRequiredFieldsScraped(&models.Movie{ID: "IPX-001"}, []string{alias})
			require.ErrorContains(t, err, canonical, "alias=%s", alias)
		}
	}
}

func TestAggregateConcurrency(t *testing.T) {
	db := openAggregatorTestDB(t)
	genreRepo := database.NewGenreReplacementRepository(db)
	aliasRepo := database.NewActressAliasRepository(db)
	require.NoError(t, genreRepo.Create(context.Background(), &models.GenreReplacement{Original: "ドラマ", Replacement: "Drama"}))
	require.NoError(t, aliasRepo.Create(context.Background(), &models.ActressAlias{AliasName: "Yui Hatano", CanonicalName: "Hatano Yui"}))

	appCfg := &config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev", "dmm"}},
		Metadata: config.MetadataConfig{
			Priority:         config.PriorityConfig{Priority: []string{"r18dev", "dmm"}},
			GenreReplacement: config.GenreReplacementConfig{Enabled: true, AutoAdd: true},
			ActressDatabase:  config.ActressDatabaseConfig{Enabled: true, ConvertAlias: true},
			IgnoreGenres:     []string{"^Featured", "Sample"},
		},
	}
	cfg := testConfigFromAppConfig(appCfg)
	agg := New(cfg, NewGenreProcessor(cfg.Metadata, genreRepo), NewWordProcessor(cfg.Metadata, database.NewWordReplacementRepository(db)), NewAliasResolver(cfg.Metadata, aliasRepo))
	d := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	mkResults := func(id string) []*models.ScraperResult {
		return []*models.ScraperResult{
			{
				Source: "r18dev", Language: "en", ID: id, Title: "R18 " + id, Description: "R18 Desc",
				ReleaseDate: &d, Runtime: 120,
				Genres:    []string{"ドラマ", "Romance", "Sample", "Featured Actress"},
				Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", DMMID: 12345}},
			},
			{Source: "dmm", ID: id, Title: "DMM " + id, Description: "DMM Desc", ReleaseDate: &d, Runtime: 120},
		}
	}

	const workers = 10
	const reloads = 4
	done := make(chan error, workers+reloads)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			id := fmt.Sprintf("IPX-%03d", idx%3)
			target := agg
			if idx%2 == 1 {
				target = newAggregatorNoDB(cfg)
			}
			movie, _, err := target.Aggregate(mkResults(id))
			if err != nil {
				done <- err
				return
			}
			if movie.ID != id || movie.Title != "R18 "+id || movie.Description != "R18 Desc" {
				done <- fmt.Errorf("unexpected movie %+v", movie)
				return
			}
			if target == agg {
				hasDrama := false
				for _, g := range movie.Genres {
					if g.Name == "Drama" {
						hasDrama = true
					}
					if g.Name == "Sample" || g.Name == "Featured Actress" {
						done <- fmt.Errorf("ignored genre leaked: %s", g.Name)
						return
					}
				}
				if !hasDrama || len(movie.Actresses) != 1 || movie.Actresses[0].FullName() != "Hatano Yui" {
					done <- fmt.Errorf("unexpected replacement/alias result: %+v", movie)
					return
				}
			}
			done <- nil
		}(i)
	}
	for i := 0; i < reloads; i++ {
		go func() {
			agg.ReloadReplacementCaches(context.Background())
			done <- nil
		}()
	}
	for i := 0; i < workers+reloads; i++ {
		require.NoError(t, <-done)
	}
}

func TestAggregateNilPartialAndInvalidData(t *testing.T) {
	agg := newSimpleAggregator("r18dev", "dmm")
	d := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		results []*models.ScraperResult
		check   func(t *testing.T, m *models.Movie)
	}{
		{
			name: "nil vs empty actresses and genres",
			results: []*models.ScraperResult{
				{Source: "r18dev", ID: "IPX-001", Title: "T", Actresses: nil, Genres: nil},
				{Source: "dmm", ID: "IPX-001", Title: "T", Actresses: []models.ActressInfo{}, Genres: []string{}},
			},
			check: func(t *testing.T, m *models.Movie) {
				assert.Empty(t, m.Actresses)
				assert.Empty(t, m.Genres)
			},
		},
		{
			name:    "empty id and negative runtime",
			results: []*models.ScraperResult{{Source: "r18dev", ID: "", Title: "T", Runtime: -120}},
			check: func(t *testing.T, m *models.Movie) {
				assert.Equal(t, "", m.ID)
				assert.Equal(t, 0, m.Runtime)
			},
		},
		{
			name: "minimal valid and partial actress",
			results: []*models.ScraperResult{{
				Source: "r18dev", ID: "IPX-001", Title: "Minimal",
				Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}},
			}},
			check: func(t *testing.T, m *models.Movie) {
				assert.Equal(t, "Minimal", m.Title)
				assert.Empty(t, m.Description)
				require.Len(t, m.Actresses, 1)
				assert.Equal(t, 0, m.Actresses[0].DMMID)
			},
		},
		{
			name: "actress DMMID upgraded from negative placeholder",
			results: []*models.ScraperResult{
				{Source: "r18dev", ID: "IPX-001", Title: "T", Actresses: []models.ActressInfo{{JapaneseName: "波多野結衣", DMMID: -123456}}},
				{Source: "dmm", ID: "IPX-001", Title: "T", Actresses: []models.ActressInfo{{JapaneseName: "波多野結衣", DMMID: 12345}}},
			},
			check: func(t *testing.T, m *models.Movie) {
				require.Len(t, m.Actresses, 1)
				assert.Equal(t, 12345, m.Actresses[0].DMMID)
			},
		},
		{
			name: "gap filling and duplicate blank genres",
			results: []*models.ScraperResult{
				{Source: "r18dev", ID: "IPX-001", Title: "Valid Title", ReleaseDate: &d, Genres: []string{"Drama", "", "Drama", "  "}},
				{Source: "dmm", ID: "IPX-001", Description: "Valid Desc", Runtime: 120, Genres: []string{"Romance"}, Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}},
			},
			check: func(t *testing.T, m *models.Movie) {
				assert.Equal(t, "Valid Title", m.Title)
				assert.Equal(t, "Valid Desc", m.Description)
				require.NotNil(t, m.ReleaseDate)
				assert.Equal(t, d, *m.ReleaseDate)
				assert.Equal(t, 120, m.Runtime)
				assert.NotEmpty(t, m.Genres)
				assert.NotEmpty(t, m.Actresses)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			movie, _, err := agg.Aggregate(tc.results)
			require.NoError(t, err)
			require.NotNil(t, movie)
			tc.check(t, movie)
		})
	}
}

func TestActressAliasAndMerger(t *testing.T) {
	enabledCfg := &MetadataConfig{ActressDatabase: actressDatabaseConfigView{Enabled: true, ConvertAlias: true}}
	cache := map[string]string{"Yui Hatano": "Hatano Yui", "Jun Amamiya": "Amamiya Jun", "波多野結衣": "はたのゆい"}

	t.Run("alias resolver direct cases", func(t *testing.T) {
		ar := newAliasResolverWithCache(enabledCfg, nil, map[string]string{
			"波多野結衣":      "Hatano Yui",
			"Yui Hatano": "Hatano Yui",
		})
		for _, tc := range []struct {
			name    string
			ar      *aliasResolver
			actress *models.Actress
			wantJP  string
			wantF   string
			wantL   string
		}{
			{"nil actress", ar, nil, "", "", ""},
			{"japanese", ar, &models.Actress{JapaneseName: "波多野結衣"}, "Hatano Yui", "", ""},
			{"first+last", ar, &models.Actress{FirstName: "Yui", LastName: "Hatano"}, "", "Yui", "Hatano"},
			{"reversed", newAliasResolverWithCache(enabledCfg, nil, map[string]string{"Hatano Yui": "Hatano Yui"}), &models.Actress{FirstName: "Yui", LastName: "Hatano"}, "", "Yui", "Hatano"},
			{"no match", ar, &models.Actress{JapaneseName: "未知名"}, "未知名", "", ""},
			{"empty", ar, &models.Actress{}, "", "", ""},
			{"single canonical sets jp", newAliasResolverWithCache(enabledCfg, nil, map[string]string{"Yui Hatano": "波多野結衣"}), &models.Actress{FirstName: "Yui", LastName: "Hatano"}, "波多野結衣", "Yui", "Hatano"},
		} {
			tc.ar.Resolve(tc.actress)
			if tc.actress != nil {
				assert.Equal(t, tc.wantJP, tc.actress.JapaneseName, tc.name)
				assert.Equal(t, tc.wantF, tc.actress.FirstName, tc.name)
				assert.Equal(t, tc.wantL, tc.actress.LastName, tc.name)
			}
		}

		mononym := NewAliasResolver(enabledCfg, nil)
		mononym.cache[models.NormalizeActressNameKey("RION")] = "Anzai Rara"
		mononym.cache[models.NormalizeActressNameKey("JULIA")] = "JULIA_CANON"
		a1 := &models.Actress{FirstName: "RION"}
		mononym.Resolve(a1)
		assert.Equal(t, "Anzai", a1.LastName)
		assert.Equal(t, "Rara", a1.FirstName)
		assert.Equal(t, "Anzai Rara", mononym.CanonicalName("", "RION", ""))
		a2 := &models.Actress{LastName: "JULIA"}
		mononym.Resolve(a2)
		assert.Equal(t, "JULIA_CANON", a2.JapaneseName)
		assert.Equal(t, "JULIA_CANON", mononym.CanonicalName("", "", "JULIA"))
	})

	t.Run("merger alias and multi-source", func(t *testing.T) {
		merger := newActressMerger()
		resolver := newAliasResolverWithCache(enabledCfg, nil, cache)
		disabledConvert := newAliasResolverWithCache(&MetadataConfig{ActressDatabase: actressDatabaseConfigView{Enabled: true, ConvertAlias: false}}, nil, cache)
		disabledDB := newAliasResolverWithCache(&MetadataConfig{ActressDatabase: actressDatabaseConfigView{Enabled: false, ConvertAlias: true}}, nil, cache)

		for _, tc := range []struct {
			name    string
			sources []actressSource
			opts    actressMergeOptions
			check   func(t *testing.T, got []models.Actress)
		}{
			{
				name:    "alias first+last and jp and unknown",
				sources: []actressSource{{Source: "r18dev", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}, {JapaneseName: "波多野結衣"}, {FirstName: "Unknown", LastName: "Actress"}}}},
				opts:    actressMergeOptions{Priority: []string{"r18dev"}, AliasResolver: resolver},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 3)
					assert.Equal(t, "Hatano Yui", got[0].FullName())
					assert.Equal(t, "はたのゆい", got[1].JapaneseName)
					assert.Equal(t, "Actress Unknown", got[2].FullName())
				},
			},
			{
				name:    "conversion disabled",
				sources: []actressSource{{Source: "r18dev", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}}},
				opts:    actressMergeOptions{Priority: []string{"r18dev"}, AliasResolver: disabledConvert},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 1)
					assert.Equal(t, "Yui", got[0].FirstName)
				},
			},
			{
				name:    "db disabled",
				sources: []actressSource{{Source: "r18dev", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}}},
				opts:    actressMergeOptions{Priority: []string{"r18dev"}, AliasResolver: disabledDB},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 1)
					assert.Equal(t, "Hatano Yui", got[0].FullName())
				},
			},
			{
				name: "multi-source priority merge by name",
				sources: []actressSource{
					{Source: "r18dev", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}}},
					{Source: "dmm", Actresses: []models.ActressInfo{{DMMID: 12345, JapaneseName: "波多野結衣", ThumbURL: "https://example.com/thumb.jpg"}}},
				},
				opts: actressMergeOptions{Priority: []string{"r18dev", "dmm"}},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 1)
					assert.Equal(t, 12345, got[0].DMMID)
					assert.Equal(t, "https://example.com/thumb.jpg", got[0].ThumbURL)
				},
			},
			{
				name: "same DMMID fills missing fields",
				sources: []actressSource{
					{Source: "r18dev", Actresses: []models.ActressInfo{{DMMID: 12345, ThumbURL: "https://r18dev.example.com/thumb.jpg"}}},
					{Source: "dmm", Actresses: []models.ActressInfo{{DMMID: 12345, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}}},
				},
				opts: actressMergeOptions{Priority: []string{"r18dev", "dmm"}},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 1)
					assert.Equal(t, "Yui", got[0].FirstName)
					assert.Equal(t, "Hatano", got[0].LastName)
					assert.Equal(t, "波多野結衣", got[0].JapaneseName)
					assert.Equal(t, "https://r18dev.example.com/thumb.jpg", got[0].ThumbURL)
				},
			},
			{
				name:    "unknown actress fallback",
				sources: []actressSource{{Source: "r18dev"}},
				opts:    actressMergeOptions{Priority: []string{"r18dev"}, SkipUnknown: false, UnknownText: "Unknown"},
				check: func(t *testing.T, got []models.Actress) {
					require.Len(t, got, 1)
					assert.Equal(t, "Unknown", got[0].FirstName)
				},
			},
			{
				name:    "skip unknown",
				sources: []actressSource{{Source: "r18dev", Actresses: []models.ActressInfo{{FirstName: "Unknown", LastName: "Actress"}}}},
				opts:    actressMergeOptions{Priority: []string{"r18dev"}, SkipUnknown: true, UnknownText: "unknown"},
				check:   func(t *testing.T, got []models.Actress) { assert.Empty(t, got) },
			},
		} {
			t.Run(tc.name, func(t *testing.T) { tc.check(t, merger.Merge(tc.sources, tc.opts)) })
		}
	})

	t.Run("isUnknownActress", func(t *testing.T) {
		for _, tc := range []struct {
			info        models.ActressInfo
			nameKey     string
			unknownText string
			want        bool
		}{
			{models.ActressInfo{FirstName: "Unknown"}, "", "unknown", true},
			{models.ActressInfo{JapaneseName: "Unknown"}, "", "unknown", true},
			{models.ActressInfo{LastName: "Unknown"}, "", "unknown", true},
			{models.ActressInfo{FirstName: "UNKNOWN"}, "", "unknown", true},
			{models.ActressInfo{FirstName: "Yui", LastName: "Unknown"}, "", "unknown", true},
			{models.ActressInfo{JapaneseName: "未知の女優"}, "different", "未知の女優", true},
			{models.ActressInfo{JapaneseName: "テスト女優"}, "", "unknown", false},
			{models.ActressInfo{FirstName: "Unknown"}, "", "", false},
		} {
			nk := tc.nameKey
			if nk == "" {
				nk = resolveNameKey(tc.info.JapaneseName, tc.info.FirstName, tc.info.LastName)
			}
			assert.Equal(t, tc.want, isUnknownActress(tc.info, nk, tc.unknownText))
		}
	})
}

type mockGenreLookupRepo struct {
	replacements map[string]string
	createErr    error
}

func (m *mockGenreLookupRepo) GetReplacementMap(_ context.Context) (map[string]string, error) {
	return m.replacements, nil
}

func (m *mockGenreLookupRepo) Create(_ context.Context, r *models.GenreReplacement) error {
	if m.replacements == nil {
		m.replacements = make(map[string]string)
	}
	m.replacements[r.Original] = r.Replacement
	return m.createErr
}

func TestAggregatorNilAndHelpers(t *testing.T) {
	var nilAgg *Aggregator
	_, _, err := nilAgg.Aggregate(nil)
	assert.ErrorContains(t, err, "nil")
	_, _, err = nilAgg.AggregateWithPriority(nil, nil)
	assert.ErrorContains(t, err, "nil")
	nilAgg.ReloadReplacementCaches(context.Background())

	aggNilMeta := &Aggregator{cfg: &Config{Metadata: nil}, resolvedPriorities: map[string][]string{}, actressMerger: newActressMerger()}
	res := []*models.ScraperResult{{Source: "r18dev", ID: "IPX-001", Title: "Test"}}
	_, _, err = aggNilMeta.Aggregate(res)
	assert.ErrorContains(t, err, "nil config")
	_, _, err = aggNilMeta.AggregateWithPriority(res, []string{"r18dev"})
	assert.ErrorContains(t, err, "nil config")

	assert.Nil(t, ConfigFromAppConfig(nil))
	assert.Nil(t, MetadataConfigFromApp(nil))
	assert.Nil(t, New(nil, nil, nil, nil))
	assert.Nil(t, getFieldPriorityFromConfig(nil, "Title"))
	assert.Equal(t, "html_parser", toSnakeCase("HTMLParser"))

	var nilAR *aliasResolver
	nilAR.Reload(context.Background())
	var nilGP *genreProcessor
	assert.False(t, nilGP.isIgnored("anything"))
	nilGP.Reload(context.Background())
	var nilWP *wordProcessor
	nilWP.Reload(context.Background())

	_, _, err = newAggregatorNoDB(testConfigFromAppConfig(&config.Config{})).AggregateWithPriority(nil, []string{"r18dev"})
	assert.ErrorContains(t, err, "no scraper results to aggregate")

	aggFallback := newAggregatorNoDB(&Config{Metadata: nil, ScrapersPriority: []string{"dmm", "r18dev"}})
	assert.Equal(t, []string{"dmm", "r18dev"}, aggFallback.resolvedPriorities["ID"])
	assert.Equal(t, []string{"dmm", "r18dev"}, aggFallback.resolvedPriorities["Actress"])

	fieldCfg := &Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{
		Priority: []string{"dmm", "r18dev"},
		Fields:   map[string][]string{"title": {"r18dev", "libredmm"}},
	}}}
	assert.Equal(t, []string{"r18dev", "libredmm"}, getFieldPriorityFromConfig(fieldCfg, "title"))
	assert.Equal(t, []string{"dmm", "r18dev"}, getFieldPriorityFromConfig(fieldCfg, "series"))

	gpErr := NewGenreProcessor(&MetadataConfig{GenreReplacement: genreReplacementConfigView{Enabled: true, AutoAdd: true}},
		&mockGenreLookupRepo{replacements: map[string]string{}, createErr: errors.New("db error")})
	assert.Equal(t, "NewGenre", gpErr.applyReplacement("NewGenre"))

	appCfg := config.DefaultConfig(nil, nil)
	appCfg.Scrapers.Priority = []string{"r18dev", "dmm"}
	aggCfg := testConfigFromAppConfig(appCfg)
	eng := template.NewEngine()
	aggCfg.TemplateEngine = eng
	gp := newGenreProcessorWithCache(aggCfg.Metadata, nil, map[string]string{"Creampie": "中出し"})
	ar := newAliasResolverWithCache(aggCfg.Metadata, nil, map[string]string{"Yua Mikami": "三上悠亜"})
	agg := New(aggCfg, gp, NewWordProcessor(aggCfg.Metadata, nil), ar)
	require.NotNil(t, agg)
	assert.Equal(t, eng, agg.templateEngine)
	assert.Equal(t, "中出し", gp.applyReplacement("Creampie"))
	agg.ReloadReplacementCaches(context.Background())
}

func TestAggregateLiteralReplacementPreservesLeadingLatin(t *testing.T) {
	db := openAggregatorTestDB(t)
	repo := database.NewWordReplacementRepository(db)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{
		Original: "X***", Replacement: "Replacement", MatchMode: models.MatchModeLiteral,
	}))
	cfg := ConfigFromAppConfig(&config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{WordReplacement: config.WordReplacementConfig{Enabled: true}},
	})
	agg := New(cfg, nil, NewWordProcessor(cfg.Metadata, repo), nil)
	input := &models.ScraperResult{Source: "r18dev", Language: "en", ID: "IPX-001", Title: "preX*** X*** éX*** 日X***"}
	original := input.Clone()

	movie, result, err := agg.Aggregate([]*models.ScraperResult{input})
	require.NoError(t, err)
	require.Equal(t, "preX*** Replacement éX*** 日Replacement", movie.Title)
	require.Equal(t, "r18dev", result.FieldSources["title"])
	require.Equal(t, original, input)
}

func TestAggregateRatingDiagnosticSurvivesFallback(t *testing.T) {
	for _, entrypoint := range []string{"Aggregate", "AggregateWithPriority"} {
		for _, tc := range []struct {
			name                string
			preferred, fallback models.Rating
			wantScore           float64
			wantVotes           int
			wantSource          string
			wantRejected        []string
		}{
			{"invalid preferred", models.Rating{Score: 85, Votes: 100}, models.Rating{Score: 7.5, Votes: 200}, 7.5, 200, "dmm", []string{"r18dev(85.00)"}},
			{"all invalid", models.Rating{Score: 85, Votes: 100}, models.Rating{Score: 50, Votes: 200}, 0, 0, "", []string{"r18dev(85.00)", "dmm(50.00)"}},
			{"all valid", models.Rating{Score: 6, Votes: 100}, models.Rating{Score: 7.5, Votes: 200}, 6, 100, "r18dev", nil},
			{"votes-only preferred", models.Rating{Score: 0, Votes: 12}, models.Rating{Score: 8.4, Votes: 200}, 8.4, 200, "dmm", nil},
			{"votes without score", models.Rating{Score: 0, Votes: 12}, models.Rating{Score: 0, Votes: 30}, 0, 0, "", nil},
		} {
			t.Run(entrypoint+"/"+tc.name, func(t *testing.T) {
				priority := []string{"r18dev", "dmm"}
				configured := priority
				if entrypoint == "AggregateWithPriority" {
					configured = []string{"dmm", "r18dev"}
				}
				agg := New(ConfigFromAppConfig(&config.Config{Scrapers: config.ScrapersConfig{Priority: configured}}), nil, nil, nil)
				inputs := []*models.ScraperResult{
					{Source: "dmm", Language: "ja", ID: "IPX-001", Title: "Fallback", Rating: &tc.fallback},
					{Source: "r18dev", Language: "en", ID: "IPX-001", Title: "Preferred", Rating: &tc.preferred},
				}
				originals := []*models.ScraperResult{inputs[0].Clone(), inputs[1].Clone()}
				var (
					movie  *models.Movie
					result *AggregateResult
					err    error
				)
				if entrypoint == "Aggregate" {
					movie, result, err = agg.Aggregate(inputs)
				} else {
					movie, result, err = agg.AggregateWithPriority(inputs, priority)
				}
				require.NoError(t, err)
				require.Equal(t, tc.wantScore, movie.RatingScore)
				require.Equal(t, tc.wantVotes, movie.RatingVotes)
				for _, field := range []string{"rating_score", "rating_votes"} {
					if tc.wantSource == "" {
						require.NotContains(t, result.FieldSources, field)
					} else {
						require.Equal(t, tc.wantSource, result.FieldSources[field])
					}
				}
				if len(tc.wantRejected) == 0 {
					require.Empty(t, movie.RatingWarning)
				} else {
					for _, rej := range tc.wantRejected {
						require.Contains(t, movie.RatingWarning, rej)
					}
					if tc.wantSource != "" {
						require.NotContains(t, movie.RatingWarning, tc.wantSource)
					}
				}
				require.Equal(t, originals, inputs)
			})
		}
	}
}

func TestAggregateAliasCacheSurvivesCanceledReload(t *testing.T) {
	db := openAggregatorTestDB(t)
	repo := database.NewActressAliasRepository(db)
	require.NoError(t, repo.Create(context.Background(), &models.ActressAlias{AliasName: "旧名花子", CanonicalName: "正名花子"}))
	cfg := ConfigFromAppConfig(&config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{ActressDatabase: config.ActressDatabaseConfig{Enabled: true, ConvertAlias: true}},
	})
	agg := New(cfg, nil, nil, NewAliasResolver(cfg.Metadata, repo))
	assertNames := func(want ...string) {
		t.Helper()
		input := &models.ScraperResult{
			Source: "r18dev", Language: "ja", ID: "IPX-001", Title: "Alias cache",
			Actresses: []models.ActressInfo{{JapaneseName: "旧名花子"}, {JapaneseName: "旧名葵"}},
		}
		original := input.Clone()
		movie, _, err := agg.Aggregate([]*models.ScraperResult{input})
		require.NoError(t, err)
		names := make([]string, len(movie.Actresses))
		for i, a := range movie.Actresses {
			names[i] = a.JapaneseName
		}
		require.ElementsMatch(t, want, names)
		require.Equal(t, original, input)
	}
	assertNames("正名花子", "旧名葵")
	require.NoError(t, repo.Create(context.Background(), &models.ActressAlias{AliasName: "旧名葵", CanonicalName: "正名葵"}))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	agg.ReloadReplacementCaches(canceled)
	assertNames("正名花子", "旧名葵")
	agg.ReloadReplacementCaches(context.Background())
	assertNames("正名花子", "正名葵")
}

func TestFieldSourcesInvariant_AggregationOutputMatchesProvenanceKeys(t *testing.T) {
	agg := newSimpleAggregator("src1")
	d := time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC)
	movie, aggResult, err := agg.Aggregate([]*models.ScraperResult{{
		Source: "src1", ID: "MOV-001", ContentID: "mov001", Title: "Test Movie",
		OriginalTitle: "オリジナル", Description: "A test", Director: "Dir",
		Maker: "Test Studio", Label: "LBL", Series: "SRS", Runtime: 120,
		ReleaseDate: &d, Rating: &models.Rating{Score: 8.5, Votes: 100},
		PosterURL: "https://example.com/poster.jpg", CoverURL: "https://example.com/cover.jpg",
		TrailerURL: "https://example.com/trailer.mp4",
		Actresses:  []models.ActressInfo{{DMMID: 1, JapaneseName: "Test"}},
		Genres:     []string{"Genre1"}, ScreenshotURL: []string{"https://example.com/screen1.jpg"},
		ShouldCropPoster: true,
	}})
	require.NoError(t, err)
	require.NotNil(t, movie)
	wantKeys := []string{
		"id", "content_id", "title", "display_title", "original_title",
		"description", "director", "maker", "label", "series",
		"poster_url", "cover_url", "trailer_url", "runtime", "release_date",
		"rating_score", "rating_votes", "actresses", "genres", "screenshot_urls", "should_crop_poster",
	}
	actualKeys := make([]string, 0, len(aggResult.FieldSources))
	for k := range aggResult.FieldSources {
		actualKeys = append(actualKeys, k)
	}
	assert.ElementsMatch(t, wantKeys, actualKeys)
}

func TestFoldRemasterDisplayID(t *testing.T) {
	cases := map[string]string{
		"RCT-156-HD": "RCT-156H", "RCT-156_HD": "RCT-156H", "RCT-156 HD": "RCT-156H",
		"RCT-156-H": "RCT-156H", "rct-156-h": "RCT-156H", "RCT-156H": "RCT-156H",
		"DV-818-AI": "DV-818AI", "DV.818.AI": "DV-818AI",
		"RCT156H": "RCT-156H", "RCT156HD": "RCT-156H", "RCT156AI": "RCT-156AI", "dv899ai": "DV-899AI",
		"RCT.156.HD": "RCT-156H", "RCT_156H": "RCT-156H", "RCT.00156.HD": "RCT-00156H",
		"RCT-156-Z-H": "RCT-156ZH", "RCT-156Z-HD": "RCT-156ZH", "RCT.156.Z.HD": "RCT-156ZH", "RCT156ZH": "RCT-156ZH", "RCT-156-Z-AI": "RCT-156ZAI",
		"T28-123-HD": "T28-123H", "T28123H": "T-28123H", "T28123AI": "T-28123AI", "T2812H": "T28-12H", "T281234H": "T-281234H",
		"1rct00156h": "1RCT00156H", "1rct00156hd": "1RCT00156HD", "dv00899ai": "DV00899AI", "AC3640H": "AC3640H",
		"vacation2024hd": "vacation2024hd", "1080P-HD": "1080P-HD", "1080H": "1080H", "BIRTHDAY2024HD": "BIRTHDAY2024HD",
		"RCT-156-HD-AI": "RCT-156H", "DV-818-AI-HD": "DV-818AI",
		"RCT-156": "RCT-156", "IPX-00535Z": "IPX-00535Z", "MIDV123": "MIDV123", "ABCHD": "ABCHD", "HD-123": "HD-123", "53dv899": "53dv899",
		" RCT-156-HD ": "RCT-156H", " IPX-535 ": " IPX-535 ",
	}
	for in, want := range cases {
		assert.Equal(t, want, foldRemasterDisplayID(in), in)
	}
}

func TestSourceMetadataUsesTitlePriorityConsistently(t *testing.T) {
	for _, tp := range [][]string{{"b"}, {"missing", "b"}, {"missing"}, {}} {
		for _, rev := range []bool{false, true} {
			agg := New(&Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{Priority: []string{"a", "b"}, Fields: map[string][]string{"title": tp}}}}, nil, nil, nil)
			a := &models.ScraperResult{Source: "a", Title: "a title", SourceURL: "https://example.invalid/a"}
			b := &models.ScraperResult{Source: "b", Title: "b title", SourceURL: "https://example.invalid/b"}
			results := []*models.ScraperResult{a, b}
			if rev {
				results = []*models.ScraperResult{b, a}
			}
			normal, _, err := agg.Aggregate(results)
			require.NoError(t, err)
			custom, _, err := agg.AggregateWithPriority(results, []string{"a", "b"})
			require.NoError(t, err)
			want := b
			if len(tp) == 0 {
				want = a
			} else if len(tp) == 1 && tp[0] == "missing" {
				want = results[0]
			}
			require.Equal(t, want.Source, normal.SourceName)
			require.Equal(t, want.SourceURL, normal.SourceURL)
			require.Equal(t, normal.SourceName, custom.SourceName)
			require.Equal(t, normal.SourceURL, custom.SourceURL)
		}
	}
}

func TestTranslationPriorityExcludesEachField(t *testing.T) {
	for _, field := range []struct{ key, name string }{
		{"title", "Title"}, {"original_title", "OriginalTitle"}, {"description", "Description"},
		{"director", "Director"}, {"maker", "Maker"}, {"label", "Label"}, {"series", "Series"},
	} {
		for _, explicit := range []bool{false, true} {
			agg := New(&Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{Priority: []string{"a"}, Fields: map[string][]string{field.key: {"missing"}}}}}, nil, nil, nil)
			r := &models.ScraperResult{Source: "a", Language: "ja", Title: "t", OriginalTitle: "o", Description: "d", Director: "dir", Maker: "m", Label: "l", Series: "s"}
			if explicit {
				r.Translations = []models.MovieTranslation{{Language: "ja", Title: "t", OriginalTitle: "o", Description: "d", Director: "dir", Maker: "m", Label: "l", Series: "s"}}
				r.Language = ""
			}
			movie, _, err := agg.Aggregate([]*models.ScraperResult{r})
			require.NoError(t, err)
			require.Len(t, movie.Translations, 1)
			require.Empty(t, reflect.ValueOf(movie.Translations[0]).FieldByName(field.name).String())
			require.Empty(t, reflect.ValueOf(*movie).FieldByName(field.name).String())
		}
	}
}

func copyMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func newAliasResolverWithCache(cfg *MetadataConfig, repo aliasLookup, cache map[string]string) *aliasResolver {
	return &aliasResolver{cfg: cfg, repo: repo, cache: copyMap(cache)}
}

func newGenreProcessorWithCache(cfg *MetadataConfig, repo genreLookup, cache map[string]string) *genreProcessor {
	gp := &genreProcessor{cfg: cfg, repo: repo, cache: copyMap(cache)}
	gp.mu.Lock()
	gp.compileRegexes()
	gp.mu.Unlock()
	return gp
}

func newWordProcessorWithCache(cfg *MetadataConfig, repo wordLookup, cache map[string]string) *wordProcessor {
	copied := copyMap(cache)
	entries := make([]wordReplacementEntry, 0, len(copied))
	for orig, repl := range copied {
		entries = append(entries, wordReplacementEntry{orig: orig, repl: repl})
	}
	return &wordProcessor{cfg: cfg, repo: repo, cache: copied, sorted: buildWordReplacementSorted(entries)}
}

func newWordProcessorWithEntries(cfg *MetadataConfig, entries []wordReplacementEntry) *wordProcessor {
	cache := make(map[string]string, len(entries))
	for _, e := range entries {
		cache[e.orig] = e.repl
	}
	return &wordProcessor{cfg: cfg, sorted: buildWordReplacementSorted(entries), cache: cache}
}

func testConfigFromAppConfig(cfg *config.Config) *Config {
	return &Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: append([]string(nil), cfg.Scrapers.Priority...)}
}

func newAggregatorNoDB(cfg *Config) *Aggregator {
	return New(cfg, NewGenreProcessor(cfg.Metadata, nil), NewWordProcessor(cfg.Metadata, nil), NewAliasResolver(cfg.Metadata, nil))
}

func newSimpleAggregator(priority ...string) *Aggregator {
	return newAggregatorNoDB(&Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{Priority: priority}}, ScrapersPriority: priority})
}

func openAggregatorTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db")})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

type modeFakeLookup struct{ rows []struct{ o, r, m string } }

func (f *modeFakeLookup) GetReplacementMap(context.Context) (map[string]string, error) {
	return nil, nil
}
func (f *modeFakeLookup) GetReplacementEntries(context.Context) ([]models.WordReplacement, error) {
	rows := make([]models.WordReplacement, 0, len(f.rows))
	for _, r := range f.rows {
		rows = append(rows, models.WordReplacement{Original: r.o, Replacement: r.r, MatchMode: r.m})
	}
	return rows, nil
}

func TestWordProcessor_WildcardsLiteralsAndBoundaries(t *testing.T) {
	cfg := MetadataConfigFromApp(&config.MetadataConfig{WordReplacement: config.WordReplacementConfig{Enabled: true}})
	oneWild := func(pattern, repl string) *wordProcessor {
		return newWordProcessorWithEntries(cfg, []wordReplacementEntry{{orig: pattern, repl: repl, wildcardRe: compileWildcardPattern(pattern)}})
	}
	for _, in := range []string{"チ○ポ", "チ◯ポ", "チ〇ポ", "チ●ポ", "チ*ポ", "チ＊ポ", "チ×ポ", "チ✕ポ", "チ✖ポ"} {
		assert.Equal(t, "チンポ", oneWild("チ?ポ", "チンポ").Apply(in), in)
	}
	for _, tc := range []struct{ name, pattern, repl, in, want string }{
		{"multi glyph run", "チ?ポ", "チンポ", "チ●●ポを咥える人妻", "チンポを咥える人妻"},
		{"embedded cjk", "ま?こ[1]", "まんこ", "彼女のま●こ[1]の話", "彼女のまんこの話"},
		{"sentinel collapse", "チ??ポ", "ダブル", "チ●ポ", "ダブル"},
		{"fullwidth sentinel", "チ？ポ", "全角", "チ○ポ", "全角"},
		{"literal suffix present", "ま?こ[1]", "まんこ", "ま○こ[1]", "まんこ"},
		{"literal suffix absent", "ま?こ[1]", "まんこ", "ま○こ2", "ま○こ2"},
		{"no backtrack cjk", "チ?", "X", "チ○●x", "チ○●x"},
		{"no backtrack latin tail", "F?", "Fuck", "F***○d", "F***○d"},
		{"latin over-extension", "F?", "Fuck", "F****d", "F****d"},
		{"standalone latin run", "F?", "Fuck", "F***", "Fuck"},
		{"spaced latin run", "F?", "Fuck", "彼は F*** が好き", "彼は Fuck が好き"},
		{"cjk seam replaces", "F?", "Fuck", "F●●ま", "Fuckま"},
		{"latin seam blocks", "F?", "Fuck", "F●●x", "F●●x"},
		{"no sentinel literal", "ワイルド", "W", "ワイルド", "W"},
		{"no sentinel blocked by latin", "ワイルド", "W", "ワイルドx", "ワイルドx"},
		{"no sentinel bounded in cjk", "ワイルド", "W", "彼女のワイルド時代", "彼女のW時代"},
		{"leading latin blocks", "?ポ", "Y", "x●ポ", "x●ポ"},
		{"leading cjk boundary passes", "?ポ", "Y", "彼●ポ", "彼Y"},
	} {
		assert.Equal(t, tc.want, oneWild(tc.pattern, tc.repl).Apply(tc.in), tc.name)
	}
	assert.True(t, compileWildcardPattern("") == nil && compileWildcardPattern("?") != nil && compileWildcardPattern("チ?ポ") != nil)
	assert.Equal(t, "hello", NewWordProcessor(cfg, nil).Apply("hello"))

	wpLit := newWordProcessorWithCache(cfg, nil, map[string]string{"foo": "bar", "baz": "qux", "F***": "Fuck", "F***e": "Force", "F*****g": "Forcing"})
	assert.Equal(t, "bar qux", wpLit.Apply("foo baz"))
	assert.Equal(t, "hello", wpLit.Apply("hello"))
	movie := &models.Movie{Title: "F****d Entry"}
	wpLit.applyToMovie(movie)
	assert.Equal(t, "F****d Entry", movie.Title)

	wp := NewWordProcessor(cfg, &modeFakeLookup{rows: []struct{ o, r, m string }{{"", "BOOM", "wildcard"}, {"old", "new", ""}, {"ok", "fine", "literal"}, {"チ?ポ", "チンポ", "wildcard"}}})
	done := make(chan string, 1)
	go func() { done <- wp.Apply("anything at all") }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Apply hung on empty-original wildcard entry")
	}
	assert.True(t, wp.Apply("old") == "new" && wp.Apply("ok") == "fine" && wp.Apply("チ●ポ") == "チンポ" && wp.Apply("unchanged") == "unchanged")

	const text = "日é*界"
	for _, tc := range []struct {
		text          string
		offset        int
		before, after rune
	}{
		{"", 0, -1, -1}, {text, -1, -1, -1}, {text, 0, -1, '日'}, {text, len("日"), '日', 'é'},
		{text, len("日é"), 'é', '*'}, {text, len("日é*"), '*', '界'}, {text, len(text), '界', -1}, {text, len(text) + 1, -1, -1},
	} {
		require.Equal(t, [2]rune{tc.before, tc.after}, [2]rune{boundaryRuneBefore(tc.text, tc.offset), boundaryRuneAfter(tc.text, tc.offset)})
	}
}
