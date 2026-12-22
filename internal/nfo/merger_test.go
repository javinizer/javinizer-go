package nfo

import (
	"context"
	"encoding/json"
	"encoding/xml"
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

func TestProvenanceFilenameAndCreditsActors(t *testing.T) {
	assert.Empty(t, makeProvenanceMap(nil, "test"))
	res := makeProvenanceMap(&models.Movie{ID: "T1", Title: "Title", CreatedAt: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)}, "nfo")
	assert.True(t, res["ID"].Source == "nfo" && res["ID"].LastUpdated != nil)

	fs, cfg := afero.NewMemMapFs(), &Config{FilenameTemplate: "<ACTORS> - <ACTRESS>.nfo", FirstNameOrder: true, UseCreditedName: true, ActressLanguageJA: true}
	gen := NewGenerator(fs, cfg)
	movie := &models.Movie{ID: "ABC-123", Credits: []models.MovieCredit{
		{CreditedName: "Yui Alias", Actress: &models.Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}},
		{CreditedName: "Aoi Alias", Actress: &models.Actress{FirstName: "Aoi", LastName: "Tsukasa", JapaneseName: "葵つかさ", Verified: true}},
	}}
	nameCfg, want := cfg.ToNFONameConfig(false, "", 0), "Yui Alias, Aoi Alias - Yui Alias.nfo"
	genPath, err := gen.ResolveAndGenerate(context.Background(), movie, "/library", nameCfg, "", nil)
	require.True(t, err == nil && ResolveNFOFilename(template.NewEngine(), movie, nameCfg) == want && genPath == filepath.ToSlash(filepath.Join("/library", want)))
	resPath, _ := ResolveNFOPath("/library", movie, nameCfg, "", template.NewEngine())
	require.Equal(t, genPath, filepath.ToSlash(resPath))
	require.NoError(t, gen.Generate(context.Background(), movie, "/direct", "", "", nil))
	_, e1 := fs.Stat(genPath)
	_, e2 := fs.Stat(filepath.Join("/direct", want))
	parsed, found, err := FindExistingNFO(fs, "/library", movie, nameCfg, "", template.NewEngine())
	require.True(t, e1 == nil && e2 == nil && err == nil && parsed != nil && filepath.ToSlash(found) == genPath)

	m2 := &models.Movie{Actresses: []models.Actress{{FirstName: "Legacy"}}}
	without := (&Generator{config: &Config{}}).buildActorsForMovie(m2)
	assert.True(t, len(without) == 1 && !(&Generator{}).creditAwareActors())
	assert.Equal(t, without, (&Generator{}).buildActorsForMovie(m2))
	m2.Credits = []models.MovieCredit{{CreditedName: "Credit"}}
	assert.True(t, (&Generator{config: &Config{}}).creditAwareActors())
	assert.Equal(t, []actor{{Name: "Credit"}}, (&Generator{config: &Config{}}).buildActorsForMovie(m2))

	g := &Generator{config: &Config{AddGenericRole: true, AltNameRole: true, IncludeActressImages: true}}
	assert.Nil(t, g.buildActorsFromCredits(nil))
	primary := &models.Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", ThumbURL: "https://example.com/yui.jpg", Verified: true}
	assert.Equal(t, []actor{{Name: "Hatano Yui", Role: "波多野結衣", Thumb: "https://example.com/yui.jpg"}}, g.buildActorsFromCredits([]models.MovieCredit{
		{Suppressed: true, Actress: primary}, {}, {Actress: primary}, {CreditedName: "Hatano Yui"},
		{CreditedName: "Aoi", Actress: &models.Actress{JapaneseName: "葵", AmbiguityQuarantined: true}},
	}))
}

func TestMergeWithExistingNFO_SidecarsAndSlices(t *testing.T) {
	fs, dir := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "media")
	require.NoError(t, fs.MkdirAll(dir, 0700))
	sidecar, body := filepath.Join(dir, "TEST-001.nfo"), []byte(`<movie><title>Incomplete NFO</movie>`)
	require.NoError(t, afero.WriteFile(fs, sidecar, body, 0600))
	m := &models.Movie{ID: "TEST-001", Title: "Scraped title"}
	res := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()}).MergeWithExistingNFO(m, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: filepath.Join(dir, "TEST-001.mp4")}, ScalarStrategy: PreferNFO})
	after, _ := afero.ReadFile(fs, sidecar)
	require.True(t, res.Err == nil && res.Movie == m && !res.Merged && res.MergeStats == nil && res.FoundNFOPath == sidecar && string(after) == string(body))

	for _, actorXML := range []string{`<actor><name>Unclassified Previous Alias</name></actor>`, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="bad"/></actor>`} {
		f2 := afero.NewMemMapFs()
		require.NoError(t, f2.MkdirAll("/incoming", 0755))
		b := []byte(`<movie><title>Synthetic</title><id>CHECK-001</id>` + actorXML + `</movie>`)
		require.NoError(t, afero.WriteFile(f2, "/incoming/CHECK-001.nfo", b, 0644))
		impl := NewGenerator(f2, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()})
		opts := MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/CHECK-001.mp4"}, ScalarStrategy: PreferNFO, ArrayStrategy: true}
		r := impl.MergeWithExistingNFO(challengeLinkedSource(), opts)
		assertCastBlocked(t, r.Err)
		af, _ := afero.ReadFile(f2, "/incoming/CHECK-001.nfo")
		require.True(t, filepath.Base(r.Err.Error()) != "" && string(af) == string(b))
		require.Contains(t, r.Err.Error(), "CHECK-001.nfo")
		opts.ForceOverwrite = true
		require.NoError(t, impl.MergeWithExistingNFO(challengeLinkedSource(), opts).Err)
	}

	f3 := afero.NewMemMapFs()
	require.NoError(t, f3.MkdirAll("/incoming", 0755))
	require.NoError(t, afero.WriteFile(f3, "/incoming/AUDIT-002.nfo", []byte(`<movie><title>Existing</title><id>AUDIT-002</id><actor><name>Suppressed Person</name></actor></movie>`), 0644))
	a := models.Actress{ID: 2, FirstName: "Suppressed", LastName: "Person", Verified: true}
	ms := &models.Movie{ID: "AUDIT-002", ContentID: "audit002", Title: "Synthetic", Actresses: []models.Actress{}, Credits: []models.MovieCredit{{ID: 2, ActressID: 2, Actress: &a, CreditedName: "Suppressed Person", Suppressed: true}}}
	gen := NewGenerator(f3, &Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true})
	before, err := gen.movieToNFO(context.Background(), ms, "", "", 0, false, nil)
	require.True(t, err == nil && len(before.Actors) == 0)
	merged := gen.MergeWithExistingNFO(ms, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/AUDIT-002.mp4"}, ScalarStrategy: PreferScraper})
	require.True(t, merged.Merged)
	require.NoError(t, gen.GenerateAtPath(context.Background(), merged.Movie, "/after.nfo", "", nil))
	data, _ := afero.ReadFile(f3, "/after.nfo")
	var af Movie
	require.NoError(t, xml.Unmarshal(data, &af))
	require.Empty(t, af.Actors)

	f4 := afero.NewMemMapFs()
	require.NoError(t, f4.MkdirAll("/source", 0755))
	require.NoError(t, afero.WriteFile(f4, "/source/ABC-001.nfo", []byte("<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n<movie>\n  <id>ABC-001</id>\n</movie>"), 0644))
	assert.True(t, (&Generator{fs: f4, templateEngine: template.NewEngine()}).MergeWithExistingNFO(&models.Movie{ID: "ABC-001", Title: "Test"}, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/source/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartSuffix: "-cd1", PartNumber: 1}, ScalarStrategy: PreferNFO}).Merged)

	r := mergeActressSlices([]models.Actress{{JapaneseName: "テスト", DMMID: 10}}, []models.Actress{{JapaneseName: "テスト", FirstName: "FilledFirst", LastName: "FilledLast"}}, false)
	require.True(t, len(r) == 1 && r[0].FirstName == "FilledFirst" && r[0].LastName == "FilledLast" && r[0].DMMID == 10)
	r = mergeActressSlices([]models.Actress{{DMMID: 10, FirstName: "SFirst", LastName: "SLast"}}, []models.Actress{{JapaneseName: "テスト", FirstName: "SFirst", LastName: "SLast"}}, false)
	require.True(t, len(r) == 1 && r[0].JapaneseName == "テスト")
	fm, _ := newTestFieldMerger()
	assert.Len(t, mergeSlice("test", []string{"a", "b"}, []string{"c", "d"}, MergeArrays, fm, func(string) string { return "" }), 4)
	fm, _ = newTestFieldMerger()
	assert.Equal(t, []string{"b"}, mergeSlice("test", []string{"a"}, []string{"b"}, PreferNFO, fm, func(s string) string { return s }))
	assert.Equal(t, []string{"nfo1.jpg"}, mustMerge(t, &models.Movie{ID: "T1"}, &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg"}}, PreferNFO, true).Merged.Screenshots)
	ss := mustMerge(t, &models.Movie{ID: "T1", Screenshots: []string{"scr1.jpg", "shared.jpg"}}, &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg", "shared.jpg"}}, MergeArrays, true).Merged.Screenshots
	shared := 0
	for _, s := range ss {
		if s == "shared.jpg" {
			shared++
		}
	}
	assert.True(t, shared == 1 && len(ss) == 3)
	assert.Equal(t, []string{"scr1.jpg"}, mustMerge(t, &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"scr1.jpg"}}, &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"nfo1.jpg"}}, PreferScraper, false).Merged.Screenshots)
	names := map[string]bool{}
	for _, g := range mustMerge(t, &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Action"}, {Name: "Drama"}}}, &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Comedy"}, {Name: "drama"}}}, MergeArrays, true).Merged.Genres {
		names[g.Name] = true
	}
	assert.True(t, (names["Action"] || names["action"]) && (names["Comedy"] || names["comedy"]))
}

func TestChallengeNFOLinkRejectsAndContracts(t *testing.T) {
	for _, tc := range [][2]string{
		{`version="1" selection="canonical" movie="other" credit="42"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="999"`, "Old Alias"},
		{`version="1" selection="canonical" movie="" credit="42"`, "Old Alias"},
		{`version="1" selection="canonical" credit="42"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="0"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="-1"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="bad"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="184467440737095516160"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001"`, "Old Alias"},
		{`version="2" selection="canonical" movie="check001" credit="42"`, "Old Alias"},
		{`movie="check001" credit="42"`, "Old Alias"},
		{`version="1" movie="check001" credit="42"`, "Old Alias"},
		{`version="1" selection="authoritative" movie="check001" credit="42"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="41"`, "Old Alias"},
		{`version="1" selection="canonical" movie="check001" credit="41"`, "Beta Person"},
		{`version="bad" selection="canonical" movie="check001" credit="42"`, ""},
	} {
		parsed, err := challengeParseActors(t, `<actor><name>`+tc[1]+`</name><javinizer-credit `+tc[0]+`/></actor>`)
		if err == nil {
			_, err = MergeMovieMetadataWithOptions(challengeLinkedSource(), parsed, PreferNFO, true)
		}
		assertCastBlocked(t, err)
	}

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

func TestChallengeRoundTripsLegacyGateAndInvariants(t *testing.T) {
	for _, mode := range []string{"same selected names", "override versus another canonical", "Japanese role bridge"} {
		src := challengeLinkedSource()
		src.Credits[0].Suppressed, src.Credits[0].UserOverride, src.Credits[0].OverrideName = false, true, "Shared Name"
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
		require.True(t, err == nil && len(p.Movie.Actresses) == wantRows)
		mustMerge(t, src, p.Movie, PreferNFO, true)
	}
	src := challengeLinkedSource()
	src.Credits, src.Actresses = src.Credits[1:], []models.Actress{*src.Credits[1].Actress}
	merged := mustMerge(t, src, mustParseActors(t, `<actor><name>Imported Display</name><role>乙</role></actor>`), PreferNFO, false)
	fs := afero.NewMemMapFs()
	require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true}).GenerateAtPath(t.Context(), merged.Merged, "/roundtrip.nfo", "", nil))
	gen, err := ParseNFO(fs, "/roundtrip.nfo")
	require.True(t, err == nil && gen.Movie.Actresses[0].FirstName == "Imported")
	rendered, _ := challengeRenderCast(t, mustMerge(t, src, gen.Movie, PreferNFO, false).Merged, false)
	require.Equal(t, "Imported Display", rendered.Actors[0].Name)

	for _, durable := range []bool{false, true} {
		m := challengeLinkedSource()
		if !durable {
			for i := range m.Credits {
				m.Credits[i].ID = 0
			}
		}
		mg := mustMerge(t, m, mustParseActors(t, `<actor><name>Beta Person</name></actor>`), PreferNFO, true)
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

	for _, sel := range []string{"none", "origin", "override", "suppressed", "forced", "configured credited"} {
		for _, replace := range []bool{false, true} {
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
			_, err := mergeMovieMetadataWithRenderPolicy(&models.Movie{ID: "TEST-001", ContentID: "test001", Credits: []models.MovieCredit{c}, Actresses: []models.Actress{a}}, mustParseActors(t, `<actor><name>Unclassified Face</name></actor>`), PreferScraper, !replace, sel == "configured credited")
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

	m1 := challengeSourceMovie()
	before := m1.Clone()
	mg1 := mustMerge(t, m1, &models.Movie{ID: m1.ID, Actresses: []models.Actress{{FirstName: "Beta", LastName: "Person", JapaneseName: "甲", ThumbURL: "https://wrong.invalid/face.jpg"}}}, PreferNFO, true)
	ren1, names1 := challengeRenderCast(t, mg1.Merged, false)
	ja1 := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(mg1.Merged)
	require.True(t, len(ren1.Actors) == 1 && ren1.Actors[0].Name == "Beta Person" && ren1.Actors[0].Thumb == "https://beta.invalid/face.jpg" && names1 == "Beta Person" && len(ja1) == 1 && ja1[0].Name == "乙")
	assert.Equal(t, before.Credits, mg1.Merged.Credits)
	assert.Equal(t, before, m1)

	m2 := challengeSourceMovie()
	m2.Credits[0].OverrideName, m2.Credits[1].Actress.FirstName, m2.Credits[1].Actress.LastName = "Shared Alias", "Shared", "Alias"
	m2.Actresses = []models.Actress{*m2.Credits[1].Actress}
	mg2 := mustMerge(t, m2, &models.Movie{ID: m2.ID, Actresses: []models.Actress{{FirstName: "Ｓｈａｒｅｄ", LastName: " Alias  ", JapaneseName: "別名"}}}, PreferNFO, true)
	ren2, names2 := challengeRenderCast(t, mg2.Merged, false)
	ja2 := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(mg2.Merged)
	require.True(t, len(ren2.Actors) == 1 && ren2.Actors[0].Name == "Shared Alias" && names2 == "Shared Alias" && len(ja2) == 1 && ja2[0].Name == "乙")

	m3 := challengeSourceMovie()
	mg3 := mustMerge(t, m3, &models.Movie{ID: m3.ID, Actresses: []models.Actress{{FirstName: "Alpha", LastName: "Override"}, {FirstName: "Alpha", LastName: "Stage"}, {JapaneseName: "甲"}, {FirstName: "New", LastName: "Face"}, {FirstName: "New", LastName: "Face"}}}, PreferNFO, true)
	ren3, names3 := challengeRenderCast(t, mg3.Merged, true)
	require.True(t, len(ren3.Actors) == 2 && ren3.Actors[0].Name == "Beta Stage" && ren3.Actors[1].Name == "New Face")
	assert.True(t, containsAll(names3, "Beta Stage", "New Face") && !containsAll(names3, "Alpha"))
	wire, _ := json.Marshal(mg3.Merged)
	var restored models.Movie
	require.NoError(t, json.Unmarshal(wire, &restored))
	assert.Equal(t, m3.Credits, restored.Credits)

	m4 := challengeSourceMovie()
	mg4 := mustMerge(t, m4, &models.Movie{ID: m4.ID, Actresses: []models.Actress{{FirstName: "New", LastName: "Face"}}}, PreferNFO, true)
	mg4.Merged.Credits[1].Suppressed = true
	ren4, names4 := challengeRenderCast(t, mg4.Merged, false)
	require.True(t, len(ren4.Actors) == 0 && names4 == "")

	for _, rev := range []bool{false, true} {
		m5, actors := challengeSourceMovie(), []models.Actress{{FirstName: "Temporary", LastName: "Face"}, {FirstName: "Temporary", LastName: "Face", JapaneseName: "甲"}}
		if rev {
			actors[0], actors[1] = actors[1], actors[0]
		}
		ren5, names5 := challengeRenderCast(t, mustMerge(t, m5, &models.Movie{ID: m5.ID, Actresses: actors}, PreferNFO, true).Merged, false)
		require.True(t, len(ren5.Actors) == 1 && ren5.Actors[0].Name == "Beta Person" && !containsAll(names5, "Temporary"))
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !assert.ObjectsAreEqual(true, len(sub) > 0 && func() bool { return len(s) >= len(sub) && indexStr(s, sub) >= 0 }()) {
			return false
		}
	}
	return true
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestMergePreservesCreditsAndRemapAndStrategies(t *testing.T) {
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
	for _, st := range []MergeStrategy{PreferScraper, PreferNFO, PreserveExisting, FillMissingOnly, MergeArrays} {
		for _, ma := range []bool{false, true} {
			res := mustMerge(t, scraped, &models.Movie{ID: scraped.ID, Title: "NFO title"}, st, ma)
			require.Equal(t, scraped.Credits, res.Merged.Credits)
			require.Equal(t, scraped.Actresses, res.Merged.Actresses)
			fs := afero.NewMemMapFs()
			require.NoError(t, NewGenerator(fs, &Config{FirstNameOrder: true, UseCreditedName: true, IncludeActressImages: true, Tagline: "<ACTORS>"}).GenerateAtPath(context.Background(), res.Merged, "/result.nfo", "", nil))
			data, _ := afero.ReadFile(fs, "/result.nfo")
			var ren Movie
			require.NoError(t, xml.Unmarshal(data, &ren))
			require.True(t, len(ren.Actors) == 2 && ren.Actors[0].Name == "Canonical Second" && ren.Actors[0].Order == 0 && ren.Actors[0].Thumb == "https://second.invalid/thumb.jpg" && ren.Actors[1].Name == "Selected First" && ren.Actors[1].Order == 1 && ren.Actors[1].Thumb == "https://first.invalid/thumb.jpg")
			assert.True(t, containsAll(ren.Tagline, "Canonical Second", "Selected First") && !containsAll(ren.Tagline, "Suppressed") && !containsAll(ren.Tagline, "Quarantined"))
		}
	}

	mv := &models.Movie{ID: "MKMP-094", Title: "[MKMP-094] Ayaka Tomoda"}
	RemapParsedNFOTitleForMerge(mv, "Ayaka Tomoda")
	assert.True(t, mv.Title == "" && mv.DisplayTitle == "[MKMP-094] Ayaka Tomoda")
	assert.NotPanics(t, func() { RemapParsedNFOTitleForMerge(nil, "") })
	for _, tc := range [][3]string{
		{"[MKMP-094] Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"}, {"MKMP-094 Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"[MKMP-094] - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"}, {"MKMP-094 - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"MKMP-094 - Ayaka Tomoda (2024)", "MKMP-094", "Ayaka Tomoda (2024)"}, {"MKMP-094: Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"MKMP-094-Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"}, {"Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"}, {"[MKMP-094] Ayaka Tomoda", "", "[MKMP-094] Ayaka Tomoda"},
	} {
		x := &models.Movie{ID: tc[1], Title: tc[0]}
		RemapParsedNFOTitleForMerge(x, "")
		assert.Equal(t, []string{tc[2], ""}, []string{x.Title, x.DisplayTitle})
	}

	ts := time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)
	res := mustMerge(t, &models.Movie{ContentID: "IPX-123", ID: "IPX-123", Title: "Scraped", Poster: models.PosterState{ShouldCropPoster: true}, UpdatedAt: ts}, nil, PreferScraper, false)
	require.True(t, res.Provenance["ShouldCropPoster"].LastUpdated != nil && *res.Provenance["ShouldCropPoster"].LastUpdated == ts)
	assert.Equal(t, "N-001", mustMerge(t, nil, &models.Movie{ID: "N-001", Title: "NFO Title"}, PreferScraper, true).Merged.ID)
	_, err := MergeMovieMetadataWithOptions(nil, nil, PreferNFO, true)
	assert.Error(t, err)
	now := time.Now()
	assert.True(t, mustMerge(t, &models.Movie{ID: "T1", CreatedAt: now.Add(-time.Hour)}, &models.Movie{ID: "T1", CreatedAt: now}, PreferNFO, true).Merged.CreatedAt == now && countNonEmptyFields(nil) == 0)

	full := &models.Movie{ID: "TEST-001", ContentID: "test001", DisplayTitle: "Display", Title: "Title", OriginalTitle: "Original", Description: "Desc", ReleaseYear: 2024, Runtime: 120, Director: "Director", Maker: "Maker", Label: "Label", Series: "Series", RatingScore: 7.5, RatingVotes: 100, TrailerURL: "https://example.com/trailer.mp4", OriginalFileName: "test.mp4", SourceName: "r18dev", SourceURL: "https://example.com", Poster: models.PosterState{ShouldCropPoster: true}}
	for _, f := range []string{"ID", "ContentID", "DisplayTitle", "Title", "ReleaseYear", "Runtime", "RatingScore", "RatingVotes", "ShouldCropPoster"} {
		assert.False(t, isFieldEmptySpec(f, full), f)
	}
	assert.True(t, isFieldEmptySpec("UnknownField", full))
	fm, stats := newTestFieldMerger()
	assert.Equal(t, "Scraper Maker", mergeStringField("Maker", "Scraper Maker", "NFO Maker", MergeStrategy("unknown"), fm))
	fm, _ = newTestFieldMerger()
	assert.Equal(t, 120, mergeScalarField("Runtime", 120, 90, MergeStrategy("unknown"), fm, func(v int) bool { return v == 0 }))
	fm, stats = newTestFieldMerger()
	assert.True(t, mergeStringField("Label", "Scraper-Label", "", MergeArrays, fm) == "Scraper-Label" && stats.FromScraper == 1)
	assert.Empty(t, mustMerge(t, &models.Movie{ID: "T1", Director: "Director A"}, &models.Movie{ID: "T1"}, PreferNFO, true).Merged.Director)
	for _, tc := range []struct {
		s, n, w int
		st      MergeStrategy
	}{{0, 120, 120, PreferNFO}, {90, 0, 90, PreferNFO}, {90, 120, 120, PreferNFO}, {90, 120, 90, PreferScraper}} {
		assert.Equal(t, tc.w, mustMerge(t, &models.Movie{ID: "T1", Runtime: tc.s}, &models.Movie{ID: "T1", Runtime: tc.n}, tc.st, true).Merged.Runtime)
	}

	for _, tc := range []struct {
		in      string
		w, wErr bool
	}{{"unknown", false, true}, {"replace", false, false}, {"", true, false}} {
		g, e := ParseArrayStrategy(tc.in)
		assert.True(t, g == tc.w && (e != nil) == tc.wErr)
	}
	for _, tc := range []struct {
		in   string
		w    MergeStrategy
		wErr bool
	}{{"", PreferNFO, false}, {"prefer-scraper", PreferScraper, false}, {"prefer-nfo", PreferNFO, false}, {"merge-arrays", MergeArrays, false}, {"preserve-existing", PreserveExisting, false}, {"fill-missing-only", FillMissingOnly, false}, {"PREFER-NFO", PreferNFO, false}, {"invalid", PreferNFO, true}} {
		g, e := ParseScalarStrategy(tc.in)
		assert.True(t, (e != nil) == tc.wErr && (tc.wErr || g == tc.w))
	}
	for _, tc := range []struct {
		p, is, ia, ws, wa string
		wErr              bool
	}{{"", "prefer-scraper", "merge", "prefer-scraper", "merge", false}, {"conservative", "", "", "preserve-existing", "merge", false}, {"gap-fill", "", "", "fill-missing-only", "merge", false}, {"aggressive", "", "", "prefer-scraper", "replace", false}, {"invalid-preset", "prefer-nfo", "merge", "", "", true}} {
		s, a, e := ApplyPreset(tc.p, tc.is, tc.ia)
		assert.True(t, (e != nil) == tc.wErr && (tc.wErr || (s == tc.ws && a == tc.wa)))
	}
	for _, tc := range []struct {
		p         string
		is, ws    MergeStrategy
		ia, wa, e bool
	}{{"invalid", PreferNFO, PreferNFO, true, true, true}, {"", PreferScraper, PreferScraper, false, false, false}, {"conservative", PreferScraper, PreserveExisting, false, true, false}, {"gap-fill", PreferScraper, FillMissingOnly, false, true, false}, {"aggressive", PreferNFO, PreferScraper, true, false, false}} {
		s, a, e := ApplyPresetTyped(tc.p, tc.is, tc.ia)
		assert.True(t, s == tc.ws && a == tc.wa && (e != nil) == tc.e)
	}
}

func TestCreditPresentationCompoundOptions(t *testing.T) {
	for _, kind := range []string{"bilingual", "last-only", "japanese-only", "unnamed"} {
		for _, ja := range []bool{false, true} {
			for _, first := range []bool{false, true} {
				for _, mode := range []models.UnknownActressMode{models.UnknownActressModeSkip, models.UnknownActressModeFallback} {
					for _, choice := range []string{"canonical", "credited", "override", "force", "force-override", "canonical-credit-fallback"} {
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
						want, sel := models.FormatActressName(a, models.FormatActressNameOptions{JapaneseNames: ja, FirstNameOrder: first, UnknownActressMode: models.UnknownActressModeSkip}), "canonical"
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
						require.True(t, out.Tagline == wantTag)
						require.Equal(t, before, m)
					}
				}
			}
		}
	}
}
