package models

import (
	_ "embed"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/schema"
)

// TestActressFullNameMethod tests FullName() method with various name combinations (AC-2.4.5)
func TestActressFullNameMethod(t *testing.T) {
	tests := []struct {
		name         string
		actress      *Actress
		expectedName string
	}{
		{
			name: "LastName and FirstName present",
			actress: &Actress{
				FirstName: "Yui",
				LastName:  "Hatano",
			},
			expectedName: "Hatano Yui",
		},
		{
			name: "FirstName only",
			actress: &Actress{
				FirstName: "Yui",
			},
			expectedName: "Yui",
		},
		{
			name: "JapaneseName only",
			actress: &Actress{
				JapaneseName: "波多野結衣",
			},
			expectedName: "波多野結衣",
		},
		{
			name: "all three names present",
			actress: &Actress{
				FirstName:    "Yui",
				LastName:     "Hatano",
				JapaneseName: "波多野結衣",
			},
			// When both FirstName and LastName present, uses those
			expectedName: "Hatano Yui",
		},
		{
			name:         "empty actress",
			actress:      &Actress{},
			expectedName: "",
		},
		{
			name: "only LastName (no FirstName)",
			actress: &Actress{
				LastName:     "Hatano",
				JapaneseName: "波多野",
			},
			// Without FirstName, LastName takes priority over JapaneseName
			expectedName: "Hatano",
		},
		{
			name: "only LastName (no FirstName, no JapaneseName)",
			actress: &Actress{
				LastName: "Hatano",
			},
			// LastName returned when it's the only name component
			expectedName: "Hatano",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := tt.actress.FullName()
			assert.Equal(t, tt.expectedName, result)
		})
	}

	t.Log("✓ FullName() method tested - complements existing tests in models_test.go")
}

func challengeRenderStateFixture() (*Movie, []MovieCredit) {
	a := Actress{ID: 3, FirstName: "Durable", Verified: true, Translations: []ActressTranslation{{Language: "en", FirstName: "Original"}}}
	m := &Movie{ContentID: "render-state", RenderGeneration: 9, Actresses: []Actress{a}, Credits: []MovieCredit{{ID: 7, ActressID: 3, Actress: &a, CreditedName: "Durable", Scraped: a}}}
	projection := m.Clone().Credits
	projection[0].OverrideName = "Presentation"
	projection[0].UserOverride = true
	projection = append(projection, MovieCredit{Actress: &Actress{FirstName: "NFO-only"}})
	return m, projection
}

func TestChallengeRenderStateInvalidation(t *testing.T) {
	for name, mutate := range map[string]func(*Movie){
		"generation":  func(m *Movie) { m.RenderGeneration++ },
		"suppression": func(m *Movie) { m.Credits[0].Suppressed = true },
		"override":    func(m *Movie) { m.Credits[0].UserOverride = true; m.Credits[0].OverrideName = "Later" },
		"canonical":   func(m *Movie) { m.Credits[0].Actress.FirstName = "Later" },
		"legacy cast": func(m *Movie) { m.Actresses[0].ThumbURL = "Later" },
	} {
		t.Run(name, func(t *testing.T) {
			m, projection := challengeRenderStateFixture()
			m.SetRenderCredits(projection)
			mutate(m)
			got, ok := m.RenderingCredits()
			require.True(t, ok)
			require.Equal(t, m.Credits, got, "changed authority must discard stale NFO-only rows")
		})
	}
}

func TestChallengeRenderStateExplicitEmpty(t *testing.T) {
	m := &Movie{Actresses: []Actress{{FirstName: "Stale"}}}
	m.SetRenderCredits(nil)
	got, ok := m.RenderingCredits()
	require.True(t, ok, "explicit empty projection must not fall back to legacy cast")
	require.Empty(t, got)
	clone := m.Clone()
	got, ok = clone.RenderingCredits()
	require.True(t, ok)
	require.Empty(t, got)
}

func TestActressCastVersionCanonicalizesOrderAndFields(t *testing.T) {
	actresses := []Actress{
		{ID: 2, DMMID: 20, FirstName: "Beta", LastName: "Actress", NameKey: "beta-actress"},
		{ID: 1, DMMID: 10, FirstName: "Alpha", LastName: "Actress", NameKey: "alpha-actress"},
		{ID: 1, DMMID: 11, FirstName: "Alpha", LastName: "Other", NameKey: "alpha-other"},
	}
	reordered := []Actress{actresses[2], actresses[0], actresses[1]}
	version := ActressCastVersion(actresses)
	if got := ActressCastVersion(reordered); got != version {
		t.Fatalf("reordered actresses changed cast version: got %q want %q", got, version)
	}
	if actresses[0].ID != 2 {
		t.Fatalf("ActressCastVersion mutated input order")
	}
	changed := append([]Actress(nil), actresses...)
	changed[0].ThumbURL = "https://example.invalid/changed.jpg"
	if got := ActressCastVersion(changed); got == version {
		t.Fatalf("cast field change did not change version: %q", got)
	}
}

func TestActressOrderVersionAndProjection(t *testing.T) {
	movie := &Movie{Credits: []MovieCredit{
		{ID: 1, ActressID: 7, Actress: &Actress{ID: 7, FirstName: "Alice"}, ManualOrder: new(0)},
		{ID: 2, ActressID: 8, Suppressed: true},
		{ID: 3, ActressID: 9, Actress: &Actress{ID: 9, FirstName: "Zoe"}},
	}}
	version := ActressOrderVersion(movie.Credits)
	visible := []MovieCredit{movie.Credits[0], movie.Credits[2]}
	require.Equal(t, version, ActressOrderVersion(visible))
	copy := movie.Clone()
	*copy.Credits[0].ManualOrder = 1
	require.NotEqual(t, version, ActressOrderVersion(copy.Credits))
	require.Equal(t, 0, *movie.Credits[0].ManualOrder)
	copy.Credits[0].ManualOrder = nil
	require.NotEqual(t, version, ActressOrderVersion(copy.Credits))
	ordered, _ := movie.OrderedRenderingCredits("alphabetical_desc")
	require.Equal(t, uint(7), ordered[0].ActressID)
}

func TestActressOrderStableEnglishNames(t *testing.T) {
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
		t.Run(tc.order, func(t *testing.T) {
			ordered := OrderedActresses(cast, tc.order)
			for i, id := range tc.ids {
				require.Equal(t, id, ordered[i].ID)
				if id == 3 {
					require.Equal(t, "アンナ", ordered[i].Translations[0].DisplayName)
				}
			}
			ordered[0].ID = 99
			require.Equal(t, uint(1), cast[0].ID)
		})
	}
}

func TestActressOrderManualProjection(t *testing.T) {
	movie := &Movie{Credits: []MovieCredit{
		{ID: 1, Actress: &Actress{LastName: "Z"}, OrderIndex: 9},
		{ID: 2, Actress: &Actress{LastName: "B"}, ManualOrder: new(1)},
		{ID: 3, Actress: &Actress{LastName: "C"}, ManualOrder: new(0)},
	}}
	movie.SetRenderCredits(append(movie.Credits, MovieCredit{Actress: &Actress{LastName: "A"}}))
	for _, order := range []string{"original", "alphabetical_asc", "alphabetical_desc"} {
		credits, present := movie.OrderedRenderingCredits(order)
		require.True(t, present)
		var names []string
		for _, c := range credits {
			names = append(names, c.Actress.LastName)
		}
		require.Equal(t, []string{"C", "B", "Z", "A"}, names)
		require.Equal(t, 9, credits[2].OrderIndex)
		require.Equal(t, uint(1), movie.Credits[0].ID)
	}
	movie.Credits = []MovieCredit{{ID: 1}, {ID: 2, Actress: &Actress{LastName: "Z"}}}
	credits, _ := movie.OrderedRenderingCredits("alphabetical_desc")
	require.Equal(t, uint(2), credits[0].ID)
}

func TestActressScrapeEvidenceIsServerOnlyAndDetached(t *testing.T) {
	info := ActressInfo{FirstName: "Reported", JapaneseName: "報告", ThumbURL: "reported.jpg"}
	actress := Actress{FirstName: "Canonical"}
	actress.SetScrapeEvidence("first", info, 2)
	movie := &Movie{Actresses: []Actress{actress}, Credits: []MovieCredit{{Scraped: actress}}}
	clone := movie.Clone()
	clone.Actresses[0].SetScrapeEvidence("other", ActressInfo{}, 4)
	clone.Credits[0].Scraped.SetScrapeEvidence("other", ActressInfo{}, 4)
	for _, original := range []Actress{movie.Actresses[0], movie.Credits[0].Scraped} {
		source, evidence, priority := original.ScrapeEvidence()
		require.Equal(t, "first", source)
		require.Equal(t, info, evidence)
		require.Equal(t, 2, priority)
	}
	encoded, err := json.Marshal(actress)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "reported.jpg")
	var decoded Actress
	require.NoError(t, json.Unmarshal([]byte(`{"first_name":"Client","scrapeEvidence":{"source":"forged"},"scrape_evidence":{"source":"forged"}}`), &decoded))
	source, _, _ := decoded.ScrapeEvidence()
	require.Empty(t, source)
	parsed, err := schema.Parse(&Actress{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	require.NotContains(t, parsed.FieldsByName, "scrapeEvidence")
}

func TestSplitFullNameWhitespaceAndByteContract(t *testing.T) {
	for _, tc := range []struct{ name, input, first, last string }{
		{"empty", "", "", ""},
		{"ascii whitespace", " \t\r\n\v\f", "", ""},
		{"unicode whitespace", "\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000", "", ""},
		{"one", "\u3000花子\u00a0", "花子", ""},
		{"two", " Hana\tExample ", "Hana", "Example"},
		{"many", "\u2003Mary\u00a0Jane\nvan\tExample\u3000", "Mary", "Jane van Example"},
		{"zero width is not whitespace", " \u200b\ufeff ", "\u200b\ufeff", ""},
		{"zero width inside name", "Hana\u200bExample", "Hana\u200bExample", ""},
		{"invalid UTF8 retained", " \xffA\u3000B\xfe C ", "\xffA", "B\xfe C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, last := SplitFullName(tc.input)
			if first != tc.first || last != tc.last {
				t.Fatalf("SplitFullName(%q) = (%q, %q), want (%q, %q)", tc.input, first, last, tc.first, tc.last)
			}
		})
	}
}

func TestIsKnownInvalidDMMActressThumbnail(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "missing image extension", url: "https://pics.dmm.co.jp/mono/actjpgs/iseya_takami", want: true},
		{name: "AWS missing image extension", url: "https://awsimgsrc.dmm.co.jp/pics_dig/mono/actjpgs/iseya_takami?width=125", want: true},
		{name: "DMM placeholder", url: "https://pics.dmm.co.jp/mono/noimage/now_printing.jpg", want: true},
		{name: "valid DMM actress image", url: "https://pics.dmm.co.jp/mono/actjpgs/iseya_takami.jpg", want: false},
		{name: "custom extensionless image", url: "https://example.com/mono/actjpgs/custom", want: false},
		{name: "unrelated DMM extensionless URL", url: "https://www.dmm.co.jp/mono/actjpgs/custom", want: false},
		{name: "other DMM placeholder", url: "https://pics.dmm.co.jp/mono/noimage/other.jpg", want: false},
		{name: "malformed escape", url: "https://pics.dmm.co.jp/%zz", want: false},
		{name: "non HTTP scheme", url: "ftp://pics.dmm.co.jp/mono/actjpgs/name", want: false},
		{name: "directory", url: "https://pics.dmm.co.jp/mono/actjpgs/", want: false},
		{name: "uppercase host and path", url: " https://PICS.DMM.CO.JP/MONO/NOIMAGE/NOW_PRINTING.JPG ", want: true},
		{name: "similar host", url: "https://pics.dmm.co.jp.example.com/mono/actjpgs/name", want: false},
		{name: "blank", url: "", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, IsKnownInvalidDMMActressThumbnail(test.url))
		})
	}
}

// TestActressTranslationTableName tests the TableName method
func TestActressTranslationTableName(t *testing.T) {
	t.Parallel()
	at := ActressTranslation{}
	tableName := at.TableName()
	assert.Equal(t, "actress_translations", tableName)
}

func TestCastNameProvenanceAdditiveCloneContract(t *testing.T) {
	for _, provenance := range [][]CastNameProvenance{nil, {}, {{Source: "javlibrary", SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", State: CastNameUnknownOrder}}} {
		original := &ScraperResult{Actresses: []ActressInfo{{FirstName: "Yorimoto", LastName: "Shiori"}}, CastNameProvenance: provenance}
		clone := original.Clone()
		require.Equal(t, original, clone)
		before, err := json.Marshal(original)
		require.NoError(t, err)
		var roundtrip ScraperResult
		require.NoError(t, json.Unmarshal(before, &roundtrip))
		require.Equal(t, original.Actresses, roundtrip.Actresses)
		if len(provenance) > 0 {
			require.Equal(t, provenance, roundtrip.CastNameProvenance)
			clone.CastNameProvenance[0].DisplayName = "changed"
			require.Equal(t, "Yorimoto Shiori", original.CastNameProvenance[0].DisplayName)
		} else {
			require.NotContains(t, string(before), "cast_name_provenance")
		}
	}
}

func TestScraperResultCloneCastNameEvidence(t *testing.T) {
	t.Parallel()
	for _, evidence := range [][]CastNameEvidence{nil, {}, {{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", ManualOverride: true}}} {
		original := &ScraperResult{Source: "javlibrary", CastNameEvidence: evidence}
		clone := original.Clone()
		require.Equal(t, original, clone, "nil and non-nil empty evidence retain their shape")
		if len(evidence) > 0 {
			clone.CastNameEvidence[0] = CastNameEvidence{SourceID: "other", DisplayName: "Other Name"}
			require.Equal(t, CastNameEvidence{SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", ManualOverride: true}, original.CastNameEvidence[0], "editing cloned provenance must not change the source result")
		}
		before, err := json.Marshal(original)
		require.NoError(t, err)
		original.CastNameEvidence = nil
		after, err := json.Marshal(original)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after), "transient source evidence never leaks into raw JSON")
	}
}

// TestGenreTranslationTableName tests the TableName method
func TestGenreTranslationTableName(t *testing.T) {
	t.Parallel()
	gt := GenreTranslation{}
	tableName := gt.TableName()
	assert.Equal(t, "genre_translations", tableName)
}
