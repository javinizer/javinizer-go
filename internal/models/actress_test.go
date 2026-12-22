package models

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/schema"
)

func TestActressFullNameAndSplit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a    Actress
		want string
	}{
		{Actress{FirstName: "Yui", LastName: "Hatano"}, "Hatano Yui"},
		{Actress{FirstName: "Yui"}, "Yui"},
		{Actress{JapaneseName: "波多野結衣"}, "波多野結衣"},
		{Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}, "Hatano Yui"},
		{Actress{}, ""},
		{Actress{LastName: "Hatano", JapaneseName: "波多野"}, "Hatano"},
		{Actress{LastName: "Hatano"}, "Hatano"},
	} {
		assert.Equal(t, tc.want, tc.a.FullName())
	}

	for _, tc := range []struct{ in, first, last string }{
		{"", "", ""},
		{" \t\r\n\v\f", "", ""},
		{"\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000", "", ""},
		{"\u3000花子\u00a0", "花子", ""},
		{" Hana\tExample ", "Hana", "Example"},
		{"\u2003Mary\u00a0Jane\nvan\tExample\u3000", "Mary", "Jane van Example"},
		{" \u200b\ufeff ", "\u200b\ufeff", ""},
		{"Hana\u200bExample", "Hana\u200bExample", ""},
		{" \xffA\u3000B\xfe C ", "\xffA", "B\xfe C"},
	} {
		first, last := SplitFullName(tc.in)
		assert.Equal(t, tc.first, first)
		assert.Equal(t, tc.last, last)
	}
}

func TestRenderStateInvalidationAndExplicitEmpty(t *testing.T) {
	t.Parallel()
	fixture := func() (*Movie, []MovieCredit) {
		a := Actress{ID: 3, FirstName: "Durable", Verified: true, Translations: []ActressTranslation{{Language: "en", FirstName: "Original"}}}
		m := &Movie{ContentID: "render-state", RenderGeneration: 9, Actresses: []Actress{a}, Credits: []MovieCredit{{ID: 7, ActressID: 3, Actress: &a, CreditedName: "Durable", Scraped: a}}}
		proj := m.Clone().Credits
		proj[0].OverrideName = "Presentation"
		proj[0].UserOverride = true
		return m, append(proj, MovieCredit{Actress: &Actress{FirstName: "NFO-only"}})
	}
	for name, mutate := range map[string]func(*Movie){
		"generation":  func(m *Movie) { m.RenderGeneration++ },
		"suppression": func(m *Movie) { m.Credits[0].Suppressed = true },
		"override":    func(m *Movie) { m.Credits[0].UserOverride = true; m.Credits[0].OverrideName = "Later" },
		"canonical":   func(m *Movie) { m.Credits[0].Actress.FirstName = "Later" },
		"legacy cast": func(m *Movie) { m.Actresses[0].ThumbURL = "Later" },
	} {
		m, proj := fixture()
		m.SetRenderCredits(proj)
		mutate(m)
		got, ok := m.RenderingCredits()
		require.True(t, ok, name)
		assert.Equal(t, m.Credits, got, name)
	}

	m := &Movie{Actresses: []Actress{{FirstName: "Stale"}}}
	m.SetRenderCredits(nil)
	for _, target := range []*Movie{m, m.Clone()} {
		got, ok := target.RenderingCredits()
		require.True(t, ok)
		assert.Empty(t, got)
	}
}

func TestActressOrderingAndVersions(t *testing.T) {
	t.Parallel()
	actresses := []Actress{
		{ID: 2, DMMID: 20, FirstName: "Beta", LastName: "Actress", NameKey: "beta-actress"},
		{ID: 1, DMMID: 10, FirstName: "Alpha", LastName: "Actress", NameKey: "alpha-actress"},
		{ID: 1, DMMID: 11, FirstName: "Alpha", LastName: "Other", NameKey: "alpha-other"},
	}
	version := ActressCastVersion(actresses)
	assert.Equal(t, version, ActressCastVersion([]Actress{actresses[2], actresses[0], actresses[1]}))
	assert.Equal(t, uint(2), actresses[0].ID)
	changed := append([]Actress(nil), actresses...)
	changed[0].ThumbURL = "https://example.invalid/changed.jpg"
	assert.NotEqual(t, version, ActressCastVersion(changed))

	movie := &Movie{Credits: []MovieCredit{
		{ID: 1, ActressID: 7, Actress: &Actress{ID: 7, FirstName: "Alice"}, ManualOrder: new(0)},
		{ID: 2, ActressID: 8, Suppressed: true},
		{ID: 3, ActressID: 9, Actress: &Actress{ID: 9, FirstName: "Zoe"}},
	}}
	orderVer := ActressOrderVersion(movie.Credits)
	assert.Equal(t, orderVer, ActressOrderVersion([]MovieCredit{movie.Credits[0], movie.Credits[2]}))
	cp := movie.Clone()
	*cp.Credits[0].ManualOrder = 1
	assert.NotEqual(t, orderVer, ActressOrderVersion(cp.Credits))
	assert.Equal(t, 0, *movie.Credits[0].ManualOrder)
	cp.Credits[0].ManualOrder = nil
	assert.NotEqual(t, orderVer, ActressOrderVersion(cp.Credits))
	ordered, _ := movie.OrderedRenderingCredits("alphabetical_desc")
	assert.Equal(t, uint(7), ordered[0].ActressID)

	cast := []Actress{
		{ID: 1, JapaneseName: "あ"},
		{ID: 2, LastName: "Minami", FirstName: "Yui"},
		{ID: 3, FirstName: "Anna", Translations: []ActressTranslation{{DisplayName: "アンナ"}}},
		{ID: 4, LastName: " minami ", FirstName: "AI"},
		{ID: 5, LastName: "MINAMI", FirstName: "ai"},
		{ID: 6, JapaneseName: "い"},
	}
	for _, tc := range []struct {
		order string
		ids   []uint
	}{
		{"", []uint{1, 2, 3, 4, 5, 6}},
		{"original", []uint{1, 2, 3, 4, 5, 6}},
		{"alphabetical_asc", []uint{3, 4, 5, 2, 1, 6}},
		{"alphabetical_desc", []uint{2, 4, 5, 3, 1, 6}},
	} {
		got := OrderedActresses(cast, tc.order)
		for i, id := range tc.ids {
			assert.Equal(t, id, got[i].ID, tc.order)
			if id == 3 {
				assert.Equal(t, "アンナ", got[i].Translations[0].DisplayName)
			}
		}
		got[0].ID = 99
		assert.Equal(t, uint(1), cast[0].ID)
	}

	manual := &Movie{Credits: []MovieCredit{
		{ID: 1, Actress: &Actress{LastName: "Z"}, OrderIndex: 9},
		{ID: 2, Actress: &Actress{LastName: "B"}, ManualOrder: new(1)},
		{ID: 3, Actress: &Actress{LastName: "C"}, ManualOrder: new(0)},
	}}
	manual.SetRenderCredits(append(manual.Credits, MovieCredit{Actress: &Actress{LastName: "A"}}))
	for _, order := range []string{"original", "alphabetical_asc", "alphabetical_desc"} {
		credits, present := manual.OrderedRenderingCredits(order)
		require.True(t, present)
		names := make([]string, len(credits))
		for i, c := range credits {
			names[i] = c.Actress.LastName
		}
		assert.Equal(t, []string{"C", "B", "Z", "A"}, names)
		assert.Equal(t, 9, credits[2].OrderIndex)
		assert.Equal(t, uint(1), manual.Credits[0].ID)
	}
	manual.Credits = []MovieCredit{{ID: 1}, {ID: 2, Actress: &Actress{LastName: "Z"}}}
	credits, _ := manual.OrderedRenderingCredits("alphabetical_desc")
	assert.Equal(t, uint(2), credits[0].ID)
}

func TestActressScrapeEvidenceAndProvenance(t *testing.T) {
	t.Parallel()
	info := ActressInfo{FirstName: "Reported", JapaneseName: "報告", ThumbURL: "reported.jpg"}
	actress := Actress{FirstName: "Canonical"}
	actress.SetScrapeEvidence("first", info, 2)
	movie := &Movie{Actresses: []Actress{actress}, Credits: []MovieCredit{{Scraped: actress}}}
	clone := movie.Clone()
	clone.Actresses[0].SetScrapeEvidence("other", ActressInfo{}, 4)
	clone.Credits[0].Scraped.SetScrapeEvidence("other", ActressInfo{}, 4)
	for _, original := range []Actress{movie.Actresses[0], movie.Credits[0].Scraped} {
		source, evidence, priority := original.ScrapeEvidence()
		assert.Equal(t, "first", source)
		assert.Equal(t, info, evidence)
		assert.Equal(t, 2, priority)
	}
	encoded, err := json.Marshal(actress)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "reported.jpg")
	var decoded Actress
	require.NoError(t, json.Unmarshal([]byte(`{"first_name":"Client","scrapeEvidence":{"source":"forged"},"scrape_evidence":{"source":"forged"}}`), &decoded))
	source, _, _ := decoded.ScrapeEvidence()
	assert.Empty(t, source)
	parsed, err := schema.Parse(&Actress{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	assert.NotContains(t, parsed.FieldsByName, "scrapeEvidence")

	for _, prov := range [][]CastNameProvenance{nil, {}, {{Source: "javlibrary", SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", State: CastNameUnknownOrder}}} {
		orig := &ScraperResult{Actresses: []ActressInfo{{FirstName: "Yorimoto", LastName: "Shiori"}}, CastNameProvenance: prov}
		cp := orig.Clone()
		assert.Equal(t, orig, cp)
		raw, err := json.Marshal(orig)
		require.NoError(t, err)
		var rt ScraperResult
		require.NoError(t, json.Unmarshal(raw, &rt))
		assert.Equal(t, orig.Actresses, rt.Actresses)
		if len(prov) > 0 {
			assert.Equal(t, prov, rt.CastNameProvenance)
			cp.CastNameProvenance[0].DisplayName = "changed"
			assert.Equal(t, "Yorimoto Shiori", orig.CastNameProvenance[0].DisplayName)
		} else {
			assert.NotContains(t, string(raw), "cast_name_provenance")
		}
	}

	for _, ev := range [][]CastNameEvidence{nil, {}, {{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", ManualOverride: true}}} {
		orig := &ScraperResult{Source: "javlibrary", CastNameEvidence: ev}
		cp := orig.Clone()
		assert.Equal(t, orig, cp)
		if len(ev) > 0 {
			cp.CastNameEvidence[0] = CastNameEvidence{SourceID: "other", DisplayName: "Other"}
			assert.Equal(t, "Yorimoto Shiori", orig.CastNameEvidence[0].DisplayName)
		}
		before, err := json.Marshal(orig)
		require.NoError(t, err)
		orig.CastNameEvidence = nil
		after, err := json.Marshal(orig)
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after))
	}
}

func TestIsKnownInvalidDMMActressThumbnail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://pics.dmm.co.jp/mono/actjpgs/iseya_takami", true},
		{"https://awsimgsrc.dmm.co.jp/pics_dig/mono/actjpgs/iseya_takami?width=125", true},
		{"https://pics.dmm.co.jp/mono/noimage/now_printing.jpg", true},
		{" https://PICS.DMM.CO.JP/MONO/NOIMAGE/NOW_PRINTING.JPG ", true},
		{"https://pics.dmm.co.jp/mono/actjpgs/iseya_takami.jpg", false},
		{"https://example.com/mono/actjpgs/custom", false},
		{"https://www.dmm.co.jp/mono/actjpgs/custom", false},
		{"https://pics.dmm.co.jp/mono/noimage/other.jpg", false},
		{"https://pics.dmm.co.jp/%zz", false},
		{"ftp://pics.dmm.co.jp/mono/actjpgs/name", false},
		{"https://pics.dmm.co.jp/mono/actjpgs/", false},
		{"https://pics.dmm.co.jp.example.com/mono/actjpgs/name", false},
		{"", false},
	} {
		assert.Equal(t, tc.want, IsKnownInvalidDMMActressThumbnail(tc.url), tc.url)
	}
}
