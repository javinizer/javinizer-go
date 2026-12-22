package nfo

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (g *Generator) buildActorsFromCredits(credits []models.MovieCredit) []actor {
	return g.buildActorsFromCreditsForMovie(credits, "", credits)
}

func newTestFieldMerger() (*fieldMerger, *MergeStats) {
	stats, now := &MergeStats{}, time.Now()
	return newFieldMerger(stats, make(map[string]DataSource), now, now), stats
}

func mustMerge(t *testing.T, s, n *models.Movie, st MergeStrategy, ma bool) *MergeResult {
	t.Helper()
	r, err := MergeMovieMetadataWithOptions(s, n, st, ma)
	require.NoError(t, err)
	return r
}

func mustParseActors(t *testing.T, actorXML string) *models.Movie {
	t.Helper()
	m, err := challengeParseActors(t, actorXML)
	require.NoError(t, err)
	return m
}

func assertCastBlocked(t *testing.T, err error) {
	t.Helper()
	var blocked *CastAmbiguityError
	require.ErrorAs(t, err, &blocked)
}

func challengeSourceMovie() *models.Movie {
	a := models.Actress{ID: 31, FirstName: "Alpha", JapaneseName: "甲", Verified: true}
	b := models.Actress{ID: 32, FirstName: "Beta", LastName: "Person", JapaneseName: "乙", Verified: true, ThumbURL: "https://beta.invalid/face.jpg"}
	return &models.Movie{
		ID: "CHECK-001", ContentID: "check001", Title: "Synthetic", RenderGeneration: 7, RenderDirty: true, Actresses: []models.Actress{b},
		Credits: []models.MovieCredit{
			{ID: 41, ActressID: a.ID, Actress: &a, CreditedName: "Alpha Stage", OverrideName: "Alpha Override", UserOverride: true, Suppressed: true, OrderIndex: 0},
			{ID: 42, ActressID: b.ID, Actress: &b, CreditedName: "Beta Stage", OrderIndex: 1},
		},
	}
}

func challengeLinkedSource() *models.Movie {
	m := challengeSourceMovie()
	for i := range m.Credits {
		m.Credits[i].MovieContentID = m.ContentID
	}
	return m
}

func challengeParseActors(t *testing.T, actorXML string) (*models.Movie, error) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/legacy.nfo", []byte(`<movie><title>Synthetic</title><id>CHECK-001</id>`+actorXML+`</movie>`), 0644))
	parsed, err := ParseNFO(fs, "/legacy.nfo")
	if err != nil {
		return nil, err
	}
	return parsed.Movie, nil
}

func challengeRenderCast(t *testing.T, m *models.Movie, useCredited bool) (Movie, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true, UseCreditedName: useCredited, IncludeActressImages: true, Tagline: "<ACTORS>"}).GenerateAtPath(context.Background(), m, "/cast.nfo", "", nil))
	body, err := afero.ReadFile(fs, "/cast.nfo")
	require.NoError(t, err)
	var out Movie
	require.NoError(t, xml.Unmarshal(body, &out))
	ctx := template.NewContextFromMovieWithOptions(m, template.ContextOptions{RenderCredits: true, FirstNameOrder: true, UseCreditedName: useCredited})
	names, err := template.NewEngine().Execute("<ACTORS>", ctx)
	require.NoError(t, err)
	return out, names
}

func TestMakeProvenanceMap(t *testing.T) {
	assert.Empty(t, makeProvenanceMap(nil, "test"))
	res := makeProvenanceMap(&models.Movie{ID: "T1", Title: "Title", CreatedAt: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)}, "nfo")
	require.Contains(t, res, "ID")
	assert.True(t, res["ID"].Source == "nfo" && res["ID"].LastUpdated != nil)
}

func TestGeneratedNFOFilenameMatchesResolutionAndDiscoveryWithCredits(t *testing.T) {
	fs, cfg := afero.NewMemMapFs(), &Config{FilenameTemplate: "<ACTORS> - <ACTRESS>.nfo", FirstNameOrder: true, UseCreditedName: true, ActressLanguageJA: true}
	gen := NewGenerator(fs, cfg)
	movie := &models.Movie{ID: "ABC-123", Credits: []models.MovieCredit{
		{CreditedName: "Yui Alias", Actress: &models.Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}},
		{CreditedName: "Aoi Alias", Actress: &models.Actress{FirstName: "Aoi", LastName: "Tsukasa", JapaneseName: "葵つかさ", Verified: true}},
	}}
	nameCfg, want := cfg.ToNFONameConfig(false, "", 0), "Yui Alias, Aoi Alias - Yui Alias.nfo"
	require.Equal(t, want, ResolveNFOFilename(template.NewEngine(), movie, nameCfg))
	genPath, err := gen.ResolveAndGenerate(context.Background(), movie, "/library", nameCfg, "", nil)
	require.NoError(t, err)
	require.Equal(t, filepath.ToSlash(filepath.Join("/library", want)), genPath)
	_, err = fs.Stat(genPath)
	require.NoError(t, err)
	resPath, _ := ResolveNFOPath("/library", movie, nameCfg, "", template.NewEngine())
	require.Equal(t, genPath, filepath.ToSlash(resPath))
	require.NoError(t, gen.Generate(context.Background(), movie, "/direct", "", "", nil))
	_, err = fs.Stat(filepath.Join("/direct", want))
	require.NoError(t, err)
	parsed, found, err := FindExistingNFO(fs, "/library", movie, nameCfg, "", template.NewEngine())
	require.NoError(t, err)
	require.True(t, parsed != nil && filepath.ToSlash(found) == genPath)
}

func TestBuildActorsForMovieAndCreditsPatchBranches(t *testing.T) {
	movie := &models.Movie{Actresses: []models.Actress{{FirstName: "Legacy"}}}
	without := (&Generator{config: &Config{}}).buildActorsForMovie(movie)
	assert.Len(t, without, 1)
	assert.False(t, (&Generator{}).creditAwareActors())
	assert.Equal(t, without, (&Generator{}).buildActorsForMovie(movie))
	movie.Credits = []models.MovieCredit{{CreditedName: "Credit"}}
	withCfg := (&Generator{config: &Config{}}).buildActorsForMovie(movie)
	assert.Equal(t, []actor{{Name: "Credit"}}, withCfg)
	assert.True(t, (&Generator{config: &Config{}}).creditAwareActors())

	g := &Generator{config: &Config{AddGenericRole: true, AltNameRole: true, IncludeActressImages: true}}
	assert.Nil(t, g.buildActorsFromCredits(nil))
	primary := &models.Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", ThumbURL: "https://example.com/yui.jpg", Verified: true}
	actors := g.buildActorsFromCredits([]models.MovieCredit{
		{Suppressed: true, Actress: primary}, {}, {Actress: primary}, {CreditedName: "Hatano Yui"},
		{CreditedName: "Aoi", Actress: &models.Actress{JapaneseName: "葵", AmbiguityQuarantined: true}},
	})
	assert.Equal(t, []actor{{Name: "Hatano Yui", Role: "波多野結衣", Thumb: "https://example.com/yui.jpg"}}, actors)
}

func TestMergeWithExistingNFO_SidecarBehaviors(t *testing.T) {
	t.Run("unreadable sidecar keeps scraper", func(t *testing.T) {
		fs, dir := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "media")
		require.NoError(t, fs.MkdirAll(dir, 0700))
		sidecar, body := filepath.Join(dir, "TEST-001.nfo"), []byte(`<movie><title>Incomplete NFO</movie>`)
		require.NoError(t, afero.WriteFile(fs, sidecar, body, 0600))
		m := &models.Movie{ID: "TEST-001", Title: "Scraped title"}
		res := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()}).MergeWithExistingNFO(m, MergeWithExistingOptions{
			Match: models.FileMatchInfo{Path: filepath.Join(dir, "TEST-001.mp4")}, ScalarStrategy: PreferNFO,
		})
		require.NoError(t, res.Err)
		require.True(t, res.Movie == m && !res.Merged && res.MergeStats == nil && res.FoundNFOPath == sidecar)
		after, err := afero.ReadFile(fs, sidecar)
		require.NoError(t, err)
		require.Equal(t, body, after)
	})

	t.Run("does not swallow cast blocks", func(t *testing.T) {
		for _, actorXML := range []string{`<actor><name>Unclassified Previous Alias</name></actor>`, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="bad"/></actor>`} {
			fs := afero.NewMemMapFs()
			require.NoError(t, fs.MkdirAll("/incoming", 0755))
			body := []byte(`<movie><title>Synthetic</title><id>CHECK-001</id>` + actorXML + `</movie>`)
			require.NoError(t, afero.WriteFile(fs, "/incoming/CHECK-001.nfo", body, 0644))
			impl := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()})
			opts := MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/CHECK-001.mp4"}, ScalarStrategy: PreferNFO, ArrayStrategy: true}
			res := impl.MergeWithExistingNFO(challengeLinkedSource(), opts)
			assertCastBlocked(t, res.Err)
			require.Contains(t, res.Err.Error(), "CHECK-001.nfo")
			after, err := afero.ReadFile(fs, "/incoming/CHECK-001.nfo")
			require.NoError(t, err)
			require.Equal(t, body, after)
			opts.ForceOverwrite = true
			require.NoError(t, impl.MergeWithExistingNFO(challengeLinkedSource(), opts).Err)
		}
	})

	t.Run("keeps suppressed credit hidden", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/incoming", 0755))
		require.NoError(t, afero.WriteFile(fs, "/incoming/AUDIT-002.nfo", []byte(`<movie><title>Existing</title><id>AUDIT-002</id><actor><name>Suppressed Person</name></actor></movie>`), 0644))
		a := models.Actress{ID: 2, FirstName: "Suppressed", LastName: "Person", Verified: true}
		m := &models.Movie{ID: "AUDIT-002", ContentID: "audit002", Title: "Synthetic", Actresses: []models.Actress{}, Credits: []models.MovieCredit{{ID: 2, ActressID: 2, Actress: &a, CreditedName: "Suppressed Person", Suppressed: true}}}
		gen := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true})
		before, err := gen.movieToNFO(context.Background(), m, "", "", 0, false, nil)
		require.NoError(t, err)
		require.Empty(t, before.Actors)
		merged := gen.MergeWithExistingNFO(m, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/AUDIT-002.mp4"}, ScalarStrategy: PreferScraper})
		require.True(t, merged.Merged)
		require.NoError(t, gen.GenerateAtPath(context.Background(), merged.Movie, "/after.nfo", "", nil))
		data, err := afero.ReadFile(fs, "/after.nfo")
		require.NoError(t, err)
		var after Movie
		require.NoError(t, xml.Unmarshal(data, &after))
		require.Empty(t, after.Actors)
	})

	t.Run("nil config multipart", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/source", 0755))
		require.NoError(t, afero.WriteFile(fs, "/source/ABC-001.nfo", []byte("<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n<movie>\n  <id>ABC-001</id>\n</movie>"), 0644))
		res := (&Generator{fs: fs, templateEngine: template.NewEngine()}).MergeWithExistingNFO(&models.Movie{ID: "ABC-001", Title: "Test"}, MergeWithExistingOptions{
			Match: models.FileMatchInfo{Path: "/source/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartSuffix: "-cd1", PartNumber: 1}, ScalarStrategy: PreferNFO,
		})
		assert.True(t, res.Merged)
	})
}

func TestMergeActressesSlicesAndGenres(t *testing.T) {
	r := mergeActressSlices([]models.Actress{{JapaneseName: "テスト", DMMID: 10}}, []models.Actress{{JapaneseName: "テスト", FirstName: "FilledFirst", LastName: "FilledLast"}}, false)
	require.Len(t, r, 1)
	assert.Equal(t, []any{"FilledFirst", "FilledLast", 10}, []any{r[0].FirstName, r[0].LastName, r[0].DMMID})
	r = mergeActressSlices([]models.Actress{{DMMID: 10, FirstName: "SFirst", LastName: "SLast"}}, []models.Actress{{JapaneseName: "テスト", FirstName: "SFirst", LastName: "SLast"}}, false)
	require.Len(t, r, 1)
	assert.Equal(t, "テスト", r[0].JapaneseName)

	fm, _ := newTestFieldMerger()
	assert.Len(t, mergeSlice("test", []string{"a", "b"}, []string{"c", "d"}, MergeArrays, fm, func(string) string { return "" }), 4)
	fm, _ = newTestFieldMerger()
	assert.Equal(t, []string{"b"}, mergeSlice("test", []string{"a"}, []string{"b"}, PreferNFO, fm, func(s string) string { return s }))

	res := mustMerge(t, &models.Movie{ID: "T1"}, &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg"}}, PreferNFO, true)
	assert.Equal(t, []string{"nfo1.jpg"}, res.Merged.Screenshots)

	res = mustMerge(t, &models.Movie{ID: "T1", Screenshots: []string{"scr1.jpg", "shared.jpg"}}, &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg", "shared.jpg"}}, MergeArrays, true)
	shared := 0
	for _, s := range res.Merged.Screenshots {
		if s == "shared.jpg" {
			shared++
		}
	}
	assert.Contains(t, res.Merged.Screenshots, "scr1.jpg")
	assert.Contains(t, res.Merged.Screenshots, "nfo1.jpg")
	assert.Equal(t, 1, shared)

	res = mustMerge(t, &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"scr1.jpg"}}, &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"nfo1.jpg"}}, PreferScraper, false)
	assert.Equal(t, []string{"scr1.jpg"}, res.Merged.Screenshots)

	res = mustMerge(t, &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Action"}, {Name: "Drama"}}}, &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Comedy"}, {Name: "drama"}}}, MergeArrays, true)
	names := map[string]bool{}
	for _, g := range res.Merged.Genres {
		names[g.Name] = true
	}
	assert.True(t, (names["Action"] || names["action"]) && (names["Comedy"] || names["comedy"]))
}

func TestChallengeNFOLinkRejectsUntrustedClaims(t *testing.T) {
	for _, tc := range []struct{ name, marker, nameText string }{
		{"cross movie", `version="1" selection="canonical" movie="other" credit="42"`, "Old Alias"},
		{"unknown credit", `version="1" selection="canonical" movie="check001" credit="999"`, "Old Alias"},
		{"empty movie", `version="1" selection="canonical" movie="" credit="42"`, "Old Alias"},
		{"missing movie", `version="1" selection="canonical" credit="42"`, "Old Alias"},
		{"zero credit", `version="1" selection="canonical" movie="check001" credit="0"`, "Old Alias"},
		{"negative credit", `version="1" selection="canonical" movie="check001" credit="-1"`, "Old Alias"},
		{"nonnumeric credit", `version="1" selection="canonical" movie="check001" credit="bad"`, "Old Alias"},
		{"overflow credit", `version="1" selection="canonical" movie="check001" credit="184467440737095516160"`, "Old Alias"},
		{"missing credit", `version="1" selection="canonical" movie="check001"`, "Old Alias"},
		{"unknown version", `version="2" selection="canonical" movie="check001" credit="42"`, "Old Alias"},
		{"missing version", `movie="check001" credit="42"`, "Old Alias"},
		{"missing selection", `version="1" movie="check001" credit="42"`, "Old Alias"},
		{"unknown selection", `version="1" selection="authoritative" movie="check001" credit="42"`, "Old Alias"},
		{"duplicate link", `version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"`, "Old Alias"},
		{"conflicting dup", `version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="41"`, "Old Alias"},
		{"wrong owner", `version="1" selection="canonical" movie="check001" credit="41"`, "Beta Person"},
		{"blank actor", `version="bad" selection="canonical" movie="check001" credit="42"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := challengeParseActors(t, `<actor><name>`+tc.nameText+`</name><javinizer-credit `+tc.marker+`/></actor>`)
			if err == nil {
				_, err = MergeMovieMetadataWithOptions(challengeLinkedSource(), parsed, PreferNFO, true)
			}
			assertCastBlocked(t, err)
		})
	}
}

func TestChallengeNFOLinkContracts(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		m := challengeLinkedSource()
		m.Credits[1].OverrideName, m.Credits[1].UserOverride, m.Credits[1].Suppressed = "Current Alias", true, hidden
		merged := mustMerge(t, m, mustParseActors(t, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="42"/></actor>`), PreferNFO, true)
		rendered, names := challengeRenderCast(t, merged.Merged, false)
		if hidden {
			require.True(t, len(rendered.Actors) == 0 && names == "")
		} else {
			require.True(t, len(rendered.Actors) == 1 && rendered.Actors[0].Name == "Current Alias")
		}
		require.Equal(t, m.Credits, merged.Merged.Credits)
	}
	for _, rev := range []bool{false, true} {
		rows := []string{`<actor><name>Shared Historical</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="41"/></actor>`, `<actor><name>Shared Historical</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/></actor>`}
		if rev {
			rows[0], rows[1] = rows[1], rows[0]
		}
		_, err := MergeMovieMetadataWithOptions(challengeLinkedSource(), mustParseActors(t, rows[0]+rows[1]), PreferNFO, true)
		assertCastBlocked(t, err)
	}
	m := challengeLinkedSource()
	m.Credits[1].Origin = "user"
	_, err := MergeMovieMetadataWithOptions(m, mustParseActors(t, `<actor><name>Unclassified Historical</name></actor>`), PreferNFO, true)
	assertCastBlocked(t, err)
	mustMerge(t, m, &models.Movie{ID: m.ID, ContentID: m.ContentID, SourceName: "nfo", Actresses: []models.Actress{{FirstName: "Other", LastName: "Actor"}}}, PreferNFO, true)
	for _, mode := range []string{"no credits", "wrong credit movie", "deleted credit"} {
		src := challengeLinkedSource()
		switch mode {
		case "no credits":
			src.Credits = nil
		case "wrong credit movie":
			src.Credits[1].MovieContentID = "other"
		case "deleted credit":
			src.Credits = src.Credits[:1]
		}
		_, err = MergeMovieMetadataWithOptions(src, mustParseActors(t, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="42"/></actor>`), PreferNFO, true)
		assertCastBlocked(t, err)
	}
}

func TestChallengeRoundTripsAndOwnership(t *testing.T) {
	for _, mode := range []string{"same selected names", "override versus another canonical", "Japanese role bridge"} {
		src := challengeLinkedSource()
		src.Credits[0].Suppressed = false
		src.Credits[0].UserOverride, src.Credits[0].OverrideName = true, "Shared Name"
		src.Credits[1].UserOverride, src.Credits[1].OverrideName = true, "Shared Name"
		wantRows := 1
		if mode == "override versus another canonical" {
			src.Credits[0].OverrideName, src.Credits[1].OverrideName, wantRows = "Beta Person", "Different Name", 2
		} else if mode == "Japanese role bridge" {
			src.Credits[0].OverrideName, src.Credits[1].OverrideName, wantRows = "Alpha Selected", "Beta Selected", 2
			src.Credits[0].Actress.JapaneseName = src.Credits[1].Actress.JapaneseName
		}
		fs := afero.NewMemMapFs()
		require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true, AltNameRole: mode == "Japanese role bridge"}).GenerateAtPath(t.Context(), src, "/shared.nfo", "", nil))
		p, err := ParseNFO(fs, "/shared.nfo")
		require.NoError(t, err)
		require.Len(t, p.Movie.Actresses, wantRows)
		mustMerge(t, src, p.Movie, PreferNFO, true)
	}
	src := challengeLinkedSource()
	src.Credits, src.Actresses = src.Credits[1:], []models.Actress{*src.Credits[1].Actress}
	merged := mustMerge(t, src, mustParseActors(t, `<actor><name>Imported Display</name><role>乙</role></actor>`), PreferNFO, false)
	fs := afero.NewMemMapFs()
	require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true}).GenerateAtPath(t.Context(), merged.Merged, "/roundtrip.nfo", "", nil))
	gen, err := ParseNFO(fs, "/roundtrip.nfo")
	require.NoError(t, err)
	require.Equal(t, "Imported", gen.Movie.Actresses[0].FirstName)
	next := mustMerge(t, src, gen.Movie, PreferNFO, false)
	rendered, _ := challengeRenderCast(t, next.Merged, false)
	require.Equal(t, "Imported Display", rendered.Actors[0].Name)

	for _, durable := range []bool{false, true} {
		m := challengeLinkedSource()
		if !durable {
			for i := range m.Credits {
				m.Credits[i].ID = 0
			}
		}
		p := mustParseActors(t, `<actor><name>Beta Person</name></actor>`)
		require.Equal(t, "CHECK-001", p.ContentID)
		mg := mustMerge(t, m, p, PreferNFO, true)
		want, source := "CHECK-001", "nfo"
		if durable {
			want, source = m.ContentID, "scraper"
		}
		require.Equal(t, []string{want, source}, []string{mg.Merged.ContentID, mg.Provenance["ContentID"].Source})
		rows := NewGenerator(nil, &Config{FirstNameOrder: true}).buildActorsForMovie(mg.Merged)
		if durable {
			require.Equal(t, m.ContentID, rows[0].PresentationLinks[0].MovieContentID)
		} else {
			require.Empty(t, rows[0].PresentationLinks)
		}
	}
	_, err = MergeMovieMetadataWithOptions(nil, mustParseActors(t, `<actor><name>Beta Person</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/></actor>`), PreferNFO, true)
	assertCastBlocked(t, err)

	a := models.Actress{FirstName: "Canonical", Verified: true}
	proj := models.Movie{ContentID: "movie", Credits: []models.MovieCredit{{ID: 1, MovieContentID: "movie", Actress: &a}}}
	proj.SetRenderCredits([]models.MovieCredit{{ID: 2, MovieContentID: "movie", Actress: &a}})
	rows := NewGenerator(nil, &Config{FirstNameOrder: true}).buildActorsForMovie(&proj)
	require.True(t, len(rows) == 1 && len(rows[0].PresentationLinks) == 0)
}

func TestLegacyCastGateAndThumbFallback(t *testing.T) {
	for _, sel := range []string{"none", "origin", "override", "suppressed", "forced", "configured credited"} {
		for _, replace := range []bool{false, true} {
			a := models.Actress{FirstName: "Canonical", Verified: true}
			c := models.MovieCredit{Actress: &a, CreditedName: "Reported"}
			switch sel {
			case "origin":
				c.Origin = "user"
			case "override":
				c.UserOverride, c.OverrideName = true, "Selected"
			case "suppressed":
				c.Suppressed = true
			case "forced":
				c.DisplayForceCanonical = true
			}
			m := &models.Movie{ID: "TEST-001", ContentID: "test001", Credits: []models.MovieCredit{c}, Actresses: []models.Actress{a}}
			_, err := mergeMovieMetadataWithRenderPolicy(m, mustParseActors(t, `<actor><name>Unclassified Face</name></actor>`), PreferScraper, !replace, sel == "configured credited")
			if sel != "none" && !replace {
				assertCastBlocked(t, err)
			} else {
				require.NoError(t, err)
			}
		}
	}
	assertCastBlocked(t, bindPresentationLinks(challengeLinkedSource(), nil, [][]models.ActorPresentationLink{{{Version: "1"}}}, nil))

	id := models.Actress{ID: 1, FirstName: "Canonical", LastName: "Person", JapaneseName: "正名", Verified: true}
	for _, force := range []bool{false, true} {
		m := &models.Movie{ID: "CAST-001", Title: "Title", Credits: []models.MovieCredit{{ActressID: 1, Actress: &id, DisplayForceCanonical: force}}}
		n := &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "NFO", LastName: "Name", JapaneseName: "正名", ThumbURL: "https://nfo.invalid/thumb.jpg"}, {}}}
		ren, _ := challengeRenderCast(t, mustMerge(t, m, n, PreferNFO, false).Merged, false)
		require.True(t, len(ren.Actors) == 1 && ren.Actors[0].Thumb == "https://nfo.invalid/thumb.jpg")
		m.Credits[0].Suppressed = true
		ren, names := challengeRenderCast(t, mustMerge(t, m, n, PreferNFO, false).Merged, false)
		require.True(t, len(ren.Actors) == 0 && names == "")
	}
}

func TestChallengeNFOProjectionInvariants(t *testing.T) {
	t.Run("union ambiguity", func(t *testing.T) {
		m := challengeSourceMovie()
		before := m.Clone()
		mg := mustMerge(t, m, &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "Beta", LastName: "Person", JapaneseName: "甲", ThumbURL: "https://wrong.invalid/face.jpg"}}}, PreferNFO, true)
		ren, names := challengeRenderCast(t, mg.Merged, false)
		require.Len(t, ren.Actors, 1)
		assert.Equal(t, []string{"Beta Person", "https://beta.invalid/face.jpg", "Beta Person"}, []string{ren.Actors[0].Name, ren.Actors[0].Thumb, names})
		ja := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(mg.Merged)
		require.True(t, len(ja) == 1 && ja[0].Name == "乙")
		assert.Equal(t, before.Credits, mg.Merged.Credits)
		assert.Equal(t, before, m)
	})
	t.Run("override canonical collision", func(t *testing.T) {
		m := challengeSourceMovie()
		m.Credits[0].OverrideName = "Shared Alias"
		m.Credits[1].Actress.FirstName, m.Credits[1].Actress.LastName = "Shared", "Alias"
		m.Actresses = []models.Actress{*m.Credits[1].Actress}
		mg := mustMerge(t, m, &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "Ｓｈａｒｅｄ", LastName: " Alias  ", JapaneseName: "別名"}}}, PreferNFO, true)
		ren, names := challengeRenderCast(t, mg.Merged, false)
		require.True(t, len(ren.Actors) == 1 && ren.Actors[0].Name == "Shared Alias" && names == "Shared Alias")
		ja := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(mg.Merged)
		require.True(t, len(ja) == 1 && ja[0].Name == "乙")
	})
	t.Run("repeated suppressed and new names", func(t *testing.T) {
		m := challengeSourceMovie()
		mg := mustMerge(t, m, &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "Alpha", LastName: "Override"}, {FirstName: "Alpha", LastName: "Stage"}, {JapaneseName: "甲"}, {FirstName: "New", LastName: "Face"}, {FirstName: "New", LastName: "Face"}}}, PreferNFO, true)
		ren, names := challengeRenderCast(t, mg.Merged, true)
		require.Len(t, ren.Actors, 2)
		assert.Equal(t, []string{"Beta Stage", "New Face"}, []string{ren.Actors[0].Name, ren.Actors[1].Name})
		assert.Contains(t, names, "Beta Stage")
		assert.Contains(t, names, "New Face")
		assert.NotContains(t, names, "Alpha")
		wire, err := json.Marshal(mg.Merged)
		require.NoError(t, err)
		var restored models.Movie
		require.NoError(t, json.Unmarshal(wire, &restored))
		assert.Equal(t, m.Credits, restored.Credits)
	})
	t.Run("invalidates after mutation", func(t *testing.T) {
		m := challengeSourceMovie()
		mg := mustMerge(t, m, &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "New", LastName: "Face"}}}, PreferNFO, true)
		mg.Merged.Credits[1].Suppressed = true
		ren, names := challengeRenderCast(t, mg.Merged, false)
		require.True(t, len(ren.Actors) == 0 && names == "")
	})
	t.Run("hidden alias bridge order independent", func(t *testing.T) {
		for _, rev := range []bool{false, true} {
			m, actors := challengeSourceMovie(), []models.Actress{{FirstName: "Temporary", LastName: "Face"}, {FirstName: "Temporary", LastName: "Face", JapaneseName: "甲"}}
			if rev {
				actors[0], actors[1] = actors[1], actors[0]
			}
			ren, names := challengeRenderCast(t, mustMerge(t, m, &models.Movie{ID: m.ID, Actresses: actors}, PreferNFO, true).Merged, false)
			require.True(t, len(ren.Actors) == 1 && ren.Actors[0].Name == "Beta Person")
			assert.NotContains(t, names, "Temporary")
		}
	})
}

func TestMergePreservesCreditsWhenNFOCastDoesNotContribute(t *testing.T) {
	for _, strategy := range []MergeStrategy{PreferScraper, PreferNFO, PreserveExisting, FillMissingOnly, MergeArrays} {
		for _, mergeArrays := range []bool{false, true} {
			t.Run(string(strategy)+map[bool]string{false: "/replace", true: "/merge"}[mergeArrays], func(t *testing.T) {
				first := models.Actress{ID: 1, FirstName: "Canonical", LastName: "First", ThumbURL: "https://first.invalid/thumb.jpg", Verified: true, Translations: []models.ActressTranslation{{Language: "en", FirstName: "Translation"}}}
				second := models.Actress{ID: 2, FirstName: "Canonical", LastName: "Second", ThumbURL: "https://second.invalid/thumb.jpg", Verified: true}
				hidden, quar := models.Actress{ID: 3, FirstName: "Suppressed", Verified: true}, models.Actress{ID: 4, FirstName: "Quarantined", AmbiguityQuarantined: true}
				scraped := &models.Movie{
					ID: "CREDIT-001", ContentID: "credit001", Title: "Scraper title", Actresses: []models.Actress{first, second, hidden, quar},
					Credits: []models.MovieCredit{
						{ID: 20, MovieContentID: "credit001", ActressID: second.ID, Actress: &second, CreditedName: "Reported Second", OrderIndex: 0, OrderPinned: true, DisplayForceCanonical: true},
						{ID: 10, MovieContentID: "credit001", ActressID: first.ID, Actress: &first, CreditedName: "Reported First", OverrideName: "Selected First", UserOverride: true, OrderIndex: 1, Origin: "user", Scraped: first},
						{ID: 30, MovieContentID: "credit001", ActressID: hidden.ID, Actress: &hidden, CreditedName: "Suppressed", Suppressed: true, OrderIndex: 2},
						{ID: 40, MovieContentID: "credit001", ActressID: quar.ID, Actress: &quar, CreditedName: "Quarantined", OrderIndex: 3},
					},
				}
				res, err := MergeMovieMetadataWithOptions(scraped, &models.Movie{ID: scraped.ID, Title: "NFO title"}, strategy, mergeArrays)
				require.NoError(t, err)
				require.Equal(t, scraped.Credits, res.Merged.Credits)
				require.Equal(t, scraped.Actresses, res.Merged.Actresses)
				fs := afero.NewMemMapFs()
				require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true, UseCreditedName: true, IncludeActressImages: true, Tagline: "<ACTORS>"}).GenerateAtPath(context.Background(), res.Merged, "/result.nfo", "", nil))
				data, err := afero.ReadFile(fs, "/result.nfo")
				require.NoError(t, err)
				var ren Movie
				require.NoError(t, xml.Unmarshal(data, &ren))
				require.Len(t, ren.Actors, 2)
				assert.Equal(t, []any{"Canonical Second", 0, "https://second.invalid/thumb.jpg"}, []any{ren.Actors[0].Name, ren.Actors[0].Order, ren.Actors[0].Thumb})
				assert.Equal(t, []any{"Selected First", 1, "https://first.invalid/thumb.jpg"}, []any{ren.Actors[1].Name, ren.Actors[1].Order, ren.Actors[1].Thumb})
				assert.Contains(t, ren.Tagline, "Canonical Second")
				assert.Contains(t, ren.Tagline, "Selected First")
				assert.NotContains(t, ren.Tagline, "Suppressed")
				assert.NotContains(t, ren.Tagline, "Quarantined")
			})
		}
	}
}

func TestRemapParsedNFOTitleForMerge(t *testing.T) {
	m := &models.Movie{ID: "MKMP-094", Title: "[MKMP-094] Ayaka Tomoda"}
	RemapParsedNFOTitleForMerge(m, "Ayaka Tomoda")
	assert.Equal(t, []string{"", "[MKMP-094] Ayaka Tomoda"}, []string{m.Title, m.DisplayTitle})
	assert.NotPanics(t, func() { RemapParsedNFOTitleForMerge(nil, "") })
	for _, tc := range []struct{ name, title, id, want string }{
		{"bracketed", "[MKMP-094] Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"unbracketed", "MKMP-094 Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"bracketed sep", "[MKMP-094] - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"unbracketed sep", "MKMP-094 - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"year suffix", "MKMP-094 - Ayaka Tomoda (2024)", "MKMP-094", "Ayaka Tomoda (2024)"},
		{"colon sep", "MKMP-094: Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"dash sep", "MKMP-094-Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"space sep", "MKMP-094 Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"no prefix", "Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"empty id", "[MKMP-094] Ayaka Tomoda", "", "[MKMP-094] Ayaka Tomoda"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mv := &models.Movie{ID: tc.id, Title: tc.title}
			RemapParsedNFOTitleForMerge(mv, "")
			assert.Equal(t, []string{tc.want, ""}, []string{mv.Title, mv.DisplayTitle})
		})
	}
}

func TestMergeMetadataEdgeCasesAndStrategies(t *testing.T) {
	ts := time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)
	res := mustMerge(t, &models.Movie{ContentID: "IPX-123", ID: "IPX-123", Title: "Scraped", Poster: models.PosterState{ShouldCropPoster: true}, UpdatedAt: ts}, nil, PreferScraper, false)
	require.NotNil(t, res.Provenance["ShouldCropPoster"].LastUpdated)
	assert.Equal(t, ts, *res.Provenance["ShouldCropPoster"].LastUpdated)
	assert.Equal(t, "N-001", mustMerge(t, nil, &models.Movie{ID: "N-001", Title: "NFO Title"}, PreferScraper, true).Merged.ID)
	_, err := MergeMovieMetadataWithOptions(nil, nil, PreferNFO, true)
	assert.Error(t, err)
	now := time.Now()
	assert.Equal(t, now, mustMerge(t, &models.Movie{ID: "T1", CreatedAt: now.Add(-time.Hour)}, &models.Movie{ID: "T1", CreatedAt: now}, PreferNFO, true).Merged.CreatedAt)
	assert.Equal(t, 0, countNonEmptyFields(nil))

	full := &models.Movie{
		ID: "TEST-001", ContentID: "test001", DisplayTitle: "Display", Title: "Title", OriginalTitle: "Original",
		Description: "Desc", ReleaseYear: 2024, Runtime: 120, Director: "Director", Maker: "Maker", Label: "Label",
		Series: "Series", RatingScore: 7.5, RatingVotes: 100, TrailerURL: "https://example.com/trailer.mp4",
		OriginalFileName: "test.mp4", SourceName: "r18dev", SourceURL: "https://example.com", Poster: models.PosterState{ShouldCropPoster: true},
	}
	for _, f := range []string{"ID", "ContentID", "DisplayTitle", "Title", "ReleaseYear", "Runtime", "RatingScore", "RatingVotes", "ShouldCropPoster"} {
		assert.False(t, isFieldEmptySpec(f, full), f)
	}
	assert.True(t, isFieldEmptySpec("UnknownField", full))

	fm, _ := newTestFieldMerger()
	assert.Equal(t, "Scraper Maker", mergeStringField("Maker", "Scraper Maker", "NFO Maker", MergeStrategy("unknown"), fm))
	fm, _ = newTestFieldMerger()
	assert.Equal(t, 120, mergeScalarField("Runtime", 120, 90, MergeStrategy("unknown"), fm, func(v int) bool { return v == 0 }))
	fm, stats := newTestFieldMerger()
	assert.Equal(t, "Scraper-Label", mergeStringField("Label", "Scraper-Label", "", MergeArrays, fm))
	assert.Equal(t, 1, stats.FromScraper)
	assert.Empty(t, mustMerge(t, &models.Movie{ID: "T1", Director: "Director A"}, &models.Movie{ID: "T1"}, PreferNFO, true).Merged.Director)
	for _, tc := range []struct {
		scr, nfo, want int
		st             MergeStrategy
	}{{0, 120, 120, PreferNFO}, {90, 0, 90, PreferNFO}, {90, 120, 120, PreferNFO}, {90, 120, 90, PreferScraper}} {
		assert.Equal(t, tc.want, mustMerge(t, &models.Movie{ID: "T1", Runtime: tc.scr}, &models.Movie{ID: "T1", Runtime: tc.nfo}, tc.st, true).Merged.Runtime)
	}
}

func TestStrategyAndPresetParsing(t *testing.T) {
	for _, tc := range []struct {
		in        string
		want, err bool
	}{{"unknown", false, true}, {"replace", false, false}, {"", true, false}} {
		g, e := ParseArrayStrategy(tc.in)
		assert.True(t, g == tc.want && (e != nil) == tc.err, tc.in)
	}
	for _, tc := range []struct {
		in   string
		want MergeStrategy
		err  bool
	}{
		{"", PreferNFO, false}, {"prefer-scraper", PreferScraper, false}, {"prefer-nfo", PreferNFO, false},
		{"merge-arrays", MergeArrays, false}, {"preserve-existing", PreserveExisting, false},
		{"fill-missing-only", FillMissingOnly, false}, {"PREFER-NFO", PreferNFO, false}, {"invalid", PreferNFO, true},
	} {
		g, e := ParseScalarStrategy(tc.in)
		assert.Equal(t, tc.err, e != nil, tc.in)
		if !tc.err {
			assert.Equal(t, tc.want, g, tc.in)
		}
	}
	for _, tc := range []struct {
		p, is, ia, ws, wa string
		err               bool
	}{
		{"", "prefer-scraper", "merge", "prefer-scraper", "merge", false},
		{"conservative", "", "", "preserve-existing", "merge", false},
		{"gap-fill", "", "", "fill-missing-only", "merge", false},
		{"aggressive", "", "", "prefer-scraper", "replace", false},
		{"invalid-preset", "prefer-nfo", "merge", "", "", true},
	} {
		s, a, e := ApplyPreset(tc.p, tc.is, tc.ia)
		assert.Equal(t, tc.err, e != nil, tc.p)
		if !tc.err {
			assert.Equal(t, []string{tc.ws, tc.wa}, []string{s, a})
		}
	}
	for _, tc := range []struct {
		p         string
		is, ws    MergeStrategy
		ia, wa, e bool
	}{
		{"invalid", PreferNFO, PreferNFO, true, true, true},
		{"", PreferScraper, PreferScraper, false, false, false},
		{"conservative", PreferScraper, PreserveExisting, false, true, false},
		{"gap-fill", PreferScraper, FillMissingOnly, false, true, false},
		{"aggressive", PreferNFO, PreferScraper, true, false, false},
	} {
		s, a, e := ApplyPresetTyped(tc.p, tc.is, tc.ia)
		assert.True(t, s == tc.ws && a == tc.wa && (e != nil) == tc.e, tc.p)
	}
}

func TestCreditPresentationCompoundOptions(t *testing.T) {
	choices := []string{"canonical", "credited", "override", "force", "force-override", "canonical-credit-fallback"}
	for _, kind := range []string{"bilingual", "last-only", "japanese-only", "unnamed"} {
		for _, ja := range []bool{false, true} {
			for _, first := range []bool{false, true} {
				for _, mode := range []models.UnknownActressMode{models.UnknownActressModeSkip, models.UnknownActressModeFallback} {
					for _, choice := range choices {
						t.Run(fmt.Sprintf("%s/ja=%v/first=%v/%s/%s", kind, ja, first, mode, choice), func(t *testing.T) {
							a := models.Actress{ID: 1, FirstName: "Given", LastName: "Family", JapaneseName: "日本名", Verified: true}
							if kind == "last-only" {
								a.FirstName, a.JapaneseName = "", ""
							} else if kind == "japanese-only" {
								a.FirstName, a.LastName = "", ""
							} else if kind == "unnamed" {
								a.FirstName, a.LastName, a.JapaneseName = "", "", ""
							}
							c := models.MovieCredit{ID: 2, MovieContentID: "presentation", ActressID: 1, Actress: &a}
							if choice != "canonical" {
								c.CreditedName, c.CreditedJapaneseName = "  Reported Alias  ", "報告名"
							}
							if choice == "override" || choice == "force-override" {
								c.UserOverride, c.OverrideName = true, " Selected Alias "
							}
							if choice == "force" || choice == "force-override" {
								c.DisplayForceCanonical = true
							}
							useCredited := choice != "canonical" && choice != "canonical-credit-fallback"
							m := &models.Movie{ID: "PRESENTATION", ContentID: "presentation", Credits: []models.MovieCredit{c}, Actresses: []models.Actress{a}}
							before := m.Clone()
							out, err := NewGenerator(afero.NewMemMapFs(), &Config{Tagline: "<ACTORS>", ActressLanguageJA: ja, FirstNameOrder: first, UseCreditedName: useCredited, UnknownActressMode: mode, UnknownActressText: "Unidentified"}).movieToNFO(context.Background(), m, "", "", 0, false, nil)
							require.NoError(t, err)
							want := models.FormatActressName(a, models.FormatActressNameOptions{JapaneseNames: ja, FirstNameOrder: first, UnknownActressMode: models.UnknownActressModeSkip})
							sel := "canonical"
							if c.UserOverride {
								want, sel = "Selected Alias", "override"
							} else if (useCredited && !c.DisplayForceCanonical) || (want == "" && c.CreditedName != "") {
								want, sel = "Reported Alias", "credited"
							}
							wantTag := want
							if want == "" && mode == models.UnknownActressModeFallback {
								want = "Unidentified"
							}
							if want == "" {
								require.Empty(t, out.Actors)
							} else {
								require.True(t, len(out.Actors) == 1 && out.Actors[0].Name == want && len(out.Actors[0].PresentationLinks) == 1 && out.Actors[0].PresentationLinks[0].Selection == sel)
							}
							require.Equal(t, wantTag, out.Tagline)
							require.Equal(t, before, m)
						})
					}
				}
			}
		}
	}
}
