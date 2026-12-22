package nfo

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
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

func TestMakeProvenanceMap_NilInput(t *testing.T) {
	// Should not panic on nil input
	provenance := makeProvenanceMap(nil, "test")
	assert.Empty(t, provenance)
}

func creditFilenameMovie() *models.Movie {
	return &models.Movie{
		ID: "ABC-123",
		Credits: []models.MovieCredit{
			{CreditedName: "Yui Alias", Actress: &models.Actress{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}},
			{CreditedName: "Aoi Alias", Actress: &models.Actress{FirstName: "Aoi", LastName: "Tsukasa", JapaneseName: "葵つかさ", Verified: true}},
		},
	}
}

func TestGeneratedNFOFilenameMatchesResolutionAndDiscoveryWithCredits(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FilenameTemplate:  "<ACTORS> - <ACTRESS>.nfo",
		FirstNameOrder:    true,
		UseCreditedName:   true,
		ActressLanguageJA: true,
	}
	generator := NewGenerator(fs, cfg)
	movie := creditFilenameMovie()
	nameCfg := cfg.ToNFONameConfig(false, "", 0)

	wantFilename := "Yui Alias, Aoi Alias - Yui Alias.nfo"
	require.Equal(t, wantFilename, ResolveNFOFilename(template.NewEngine(), movie, nameCfg))

	generatedPath, err := generator.ResolveAndGenerate(context.Background(), movie, "/library", nameCfg, "", nil)
	require.NoError(t, err)
	require.Equal(t, filepath.ToSlash(filepath.Join("/library", wantFilename)), generatedPath)
	_, err = fs.Stat(generatedPath)
	require.NoError(t, err)

	resolvedPath, _ := ResolveNFOPath("/library", movie, nameCfg, "", template.NewEngine())
	require.Equal(t, generatedPath, filepath.ToSlash(resolvedPath))

	require.NoError(t, generator.Generate(context.Background(), movie, "/direct", "", "", nil))
	_, err = fs.Stat(filepath.Join("/direct", wantFilename))
	require.NoError(t, err)

	parsed, discoveredPath, err := FindExistingNFO(fs, "/library", movie, nameCfg, "", template.NewEngine())
	require.NoError(t, err)
	require.NotNil(t, parsed)
	require.Equal(t, generatedPath, filepath.ToSlash(discoveredPath))
}

// buildActorsFromCredits exercises credit rendering without a movie ownership key.
func (g *Generator) buildActorsFromCredits(credits []models.MovieCredit) []actor {
	return g.buildActorsFromCreditsForMovie(credits, "", credits)
}

func TestBuildActorsForMoviePatchBranches(t *testing.T) {
	movie := &models.Movie{Actresses: []models.Actress{{FirstName: "Legacy"}}}
	withoutCredits := (&Generator{config: &Config{}}).buildActorsForMovie(movie)
	assert.Len(t, withoutCredits, 1)
	assert.False(t, (&Generator{}).creditAwareActors())
	assert.Equal(t, withoutCredits, (&Generator{}).buildActorsForMovie(movie))

	movie.Credits = []models.MovieCredit{{CreditedName: "Credit"}}
	withConfig := (&Generator{config: &Config{}}).buildActorsForMovie(movie)
	assert.Len(t, withConfig, 1)
	assert.Equal(t, "Credit", withConfig[0].Name)
	assert.True(t, (&Generator{config: &Config{}}).creditAwareActors())
}

func TestBuildActorsFromCreditsPatchBranches(t *testing.T) {
	g := &Generator{config: &Config{AddGenericRole: true, AltNameRole: true, IncludeActressImages: true}}
	assert.Nil(t, g.buildActorsFromCredits(nil))

	primary := &models.Actress{
		FirstName:    "Yui",
		LastName:     "Hatano",
		JapaneseName: "波多野結衣",
		ThumbURL:     "https://example.com/yui.jpg",
		Verified:     true,
	}
	credits := []models.MovieCredit{
		{Suppressed: true, Actress: primary},
		{},
		{Actress: primary},
		{CreditedName: "Hatano Yui"},
		{CreditedName: "Aoi", Actress: &models.Actress{JapaneseName: "葵", Verified: false, AmbiguityQuarantined: true}},
	}

	actors := g.buildActorsFromCredits(credits)
	assert.Equal(t, []actor{
		{Name: "Hatano Yui", Role: "波多野結衣", Thumb: "https://example.com/yui.jpg"},
	}, actors)
}

func TestMergeWithExistingNFOKeepsScraperResultWhenSidecarCannotParse(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := filepath.Join(t.TempDir(), "media")
	require.NoError(t, fs.MkdirAll(dir, 0700))
	sidecar := filepath.Join(dir, "TEST-001.nfo")
	body := []byte(`<movie><title>Incomplete NFO</movie>`)
	require.NoError(t, afero.WriteFile(fs, sidecar, body, 0600))

	impl := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()})
	movie := &models.Movie{ID: "TEST-001", Title: "Scraped title"}
	result := impl.MergeWithExistingNFO(movie, MergeWithExistingOptions{
		Match:          models.FileMatchInfo{Path: filepath.Join(dir, "TEST-001.mp4")},
		ScalarStrategy: PreferNFO,
	})
	require.NoError(t, result.Err, "an unreadable sidecar is not a cast merge ambiguity")
	require.Same(t, movie, result.Movie)
	require.False(t, result.Merged)
	require.Nil(t, result.MergeStats)
	require.Equal(t, sidecar, result.FoundNFOPath)
	after, err := afero.ReadFile(fs, sidecar)
	require.NoError(t, err)
	require.Equal(t, body, after)
}

// Tests targeting uncovered lines in mergeActressSlices (merger.go:486).
// Uncovered areas:
//   - findNFOMatch JP name range loop (L573-576)
//   - findNFOMatch romanized name range loop (L585-588)
//   - Phase 2 reverse match merge body (L653-683)

// --- findNFOMatch: JP name range loop (L573-576) ---
// When multiple scraped actresses share the same JP name, the second one
// enters Phase 2 and findNFOMatch looks up the JP name in nfoIndicesByJpName.
// The range loop iterates but the NFO entry is already matched from Phase 1.

// --- findNFOMatch: romanized name range loop (L585-588) ---

// --- Phase 2 with preferNFO=true and unmatched scraped actress ---

// --- Case-insensitive JP name matching ---

// --- Phase 2: unmatched scraped actress with JP name that matches an already-matched NFO actress ---
// This exercises findNFOMatch's JP name range loop (L573) where entries are iterated but matched.

// --- Phase 2: unmatched scraped actress with romanized name that matches an already-matched NFO actress ---

// --- preferNFO=false with scraped having empty name fields, NFO fills them ---

func TestMergeActressSlices_PreferNFOFalse_ScrapedEmptyNamesFilledFromNFO(t *testing.T) {
	scraped := []models.Actress{
		{JapaneseName: "テスト", DMMID: 10, FirstName: "", LastName: ""},
	}
	nfo := []models.Actress{
		{JapaneseName: "テスト", FirstName: "FilledFirst", LastName: "FilledLast"},
	}

	result := mergeActressSlices(scraped, nfo, false)
	require.Len(t, result, 1)
	assert.Equal(t, "FilledFirst", result[0].FirstName)
	assert.Equal(t, "FilledLast", result[0].LastName)
	assert.Equal(t, 10, result[0].DMMID)
}

// --- preferNFO=true with scraped having non-empty name fields, NFO overwrites ---

// --- preferNFO=true with NFO having empty FirstName, scraped has value ---

// --- preferNFO=false with scraped having JapaneseName, NFO also has JapaneseName ---

func TestMergeSlice_MergeArraysNoDedupKey(t *testing.T) {
	stats := &MergeStats{}
	provenance := make(map[string]DataSource)
	now := time.Now()
	fm := newFieldMerger(stats, provenance, now, now)

	scraped := []string{"a", "b"}
	nfo := []string{"c", "d"}

	result := mergeSlice("test", scraped, nfo, MergeArrays, fm, func(s string) string { return "" })
	// With no dedup key, all items should be included
	assert.Len(t, result, 4)
}

func TestMergeSlice_PreferNFO(t *testing.T) {
	stats := &MergeStats{}
	provenance := make(map[string]DataSource)
	now := time.Now()
	fm := newFieldMerger(stats, provenance, now, now)

	scraped := []string{"a"}
	nfo := []string{"b"}
	result := mergeSlice("test", scraped, nfo, PreferNFO, fm, func(s string) string { return s })
	assert.Equal(t, []string{"b"}, result)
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

func TestChallengeNFOLinkRejectsUntrustedClaims(t *testing.T) {
	for _, tc := range []struct{ name, marker, nameText string }{
		{"cross movie", `<javinizer-credit version="1" selection="canonical" movie="other" credit="42"/>`, "Old Alias"},
		{"unknown credit", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="999"/>`, "Old Alias"},
		{"empty movie", `<javinizer-credit version="1" selection="canonical" movie="" credit="42"/>`, "Old Alias"},
		{"missing movie", `<javinizer-credit version="1" selection="canonical" credit="42"/>`, "Old Alias"},
		{"zero credit", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="0"/>`, "Old Alias"},
		{"negative credit", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="-1"/>`, "Old Alias"},
		{"nonnumeric credit", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="bad"/>`, "Old Alias"},
		{"overflow credit", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="184467440737095516160"/>`, "Old Alias"},
		{"missing credit", `<javinizer-credit version="1" selection="canonical" movie="check001"/>`, "Old Alias"},
		{"unknown version", `<javinizer-credit version="2" selection="canonical" movie="check001" credit="42"/>`, "Old Alias"},
		{"missing version", `<javinizer-credit movie="check001" credit="42"/>`, "Old Alias"},
		{"missing selection", `<javinizer-credit version="1" movie="check001" credit="42"/>`, "Old Alias"},
		{"unknown selection", `<javinizer-credit version="1" selection="authoritative" movie="check001" credit="42"/>`, "Old Alias"},
		{"duplicate link", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/>`, "Old Alias"},
		{"conflicting duplicate link", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/><javinizer-credit version="1" selection="canonical" movie="check001" credit="41"/>`, "Old Alias"},
		{"link disagrees with name owner", `<javinizer-credit version="1" selection="canonical" movie="check001" credit="41"/>`, "Beta Person"},
		{"malformed blank actor", `<javinizer-credit version="bad" selection="canonical" movie="check001" credit="42"/>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := challengeParseActors(t, `<actor><name>`+tc.nameText+`</name>`+tc.marker+`</actor>`)
			if err == nil {
				_, err = MergeMovieMetadataWithOptions(challengeLinkedSource(), parsed, PreferNFO, true)
			}
			require.Error(t, err)
			var blocked *CastAmbiguityError
			require.True(t, errors.As(err, &blocked), "invalid marker must stay a typed actionable block, not an ordinary swallowed parse error: %v", err)
		})
	}
}

func TestChallengeNFOLinkClassifiesHistoricalNamesWithoutRevivingHiddenCredits(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("suppressed=%v", hidden), func(t *testing.T) {
			m := challengeLinkedSource()
			m.Credits[1].OverrideName, m.Credits[1].UserOverride = "Current Alias", true
			m.Credits[1].Suppressed = hidden
			parsed, err := challengeParseActors(t, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="42"/></actor>`)
			require.NoError(t, err)
			merged, err := MergeMovieMetadataWithOptions(m, parsed, PreferNFO, true)
			require.NoError(t, err)
			rendered, names := challengeRenderCast(t, merged.Merged, false)
			if hidden {
				require.Empty(t, rendered.Actors)
				require.Empty(t, names)
			} else {
				require.Len(t, rendered.Actors, 1)
				require.Equal(t, "Current Alias", rendered.Actors[0].Name)
			}
			require.Equal(t, m.Credits, merged.Merged.Credits)
		})
	}
}

func TestChallengeNFOLinkComponentConflictsCannotDependOnRowOrder(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		rows := []string{`<actor><name>Shared Historical</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="41"/></actor>`, `<actor><name>Shared Historical</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/></actor>`}
		if reverse {
			rows[0], rows[1] = rows[1], rows[0]
		}
		parsed, err := challengeParseActors(t, rows[0]+rows[1])
		require.NoError(t, err)
		_, err = MergeMovieMetadataWithOptions(challengeLinkedSource(), parsed, PreferNFO, true)
		var blocked *CastAmbiguityError
		require.True(t, errors.As(err, &blocked))
	}
}

func TestChallengeLegacyGateUsesParserProvenanceNotSourceLabel(t *testing.T) {
	m := challengeLinkedSource()
	m.Credits[1].Origin = "user" // Includes a cleared override.
	parsed, err := challengeParseActors(t, `<actor><name>Unclassified Historical</name></actor>`)
	require.NoError(t, err)
	_, err = MergeMovieMetadataWithOptions(m, parsed, PreferNFO, true)
	var blocked *CastAmbiguityError
	require.True(t, errors.As(err, &blocked))
	// An existing database/review movie is not a parsed NFO just because its
	// ordinary source metadata retained an earlier NFO merge's label.
	existing := &models.Movie{ID: m.ID, ContentID: m.ContentID, SourceName: "nfo", Actresses: []models.Actress{{FirstName: "Other", LastName: "Actor"}}}
	_, err = MergeMovieMetadataWithOptions(m, existing, PreferNFO, true)
	require.NoError(t, err)
}

func TestChallengeNFOLinkRequiresActualCreditMembership(t *testing.T) {
	for _, mode := range []string{"no credits", "wrong credit movie", "deleted credit"} {
		t.Run(mode, func(t *testing.T) {
			m := challengeLinkedSource()
			switch mode {
			case "no credits":
				m.Credits = nil
			case "wrong credit movie":
				m.Credits[1].MovieContentID = "other"
			case "deleted credit":
				m.Credits = m.Credits[:1]
			}
			parsed, err := challengeParseActors(t, `<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="42"/></actor>`)
			require.NoError(t, err)
			_, err = MergeMovieMetadataWithOptions(m, parsed, PreferNFO, true)
			var blocked *CastAmbiguityError
			require.True(t, errors.As(err, &blocked), "same number without actual source-movie membership cannot become a rendering link")
		})
	}
}

func TestChallengeExistingNFOMergeDoesNotSwallowCastBlocks(t *testing.T) {
	for _, actorXML := range []string{
		`<actor><name>Unclassified Previous Alias</name></actor>`,
		`<actor><name>Historical Alias</name><javinizer-credit version="1" selection="override" movie="check001" credit="bad"/></actor>`,
	} {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/incoming", 0755))
		body := []byte(`<movie><title>Synthetic</title><id>CHECK-001</id>` + actorXML + `</movie>`)
		require.NoError(t, afero.WriteFile(fs, "/incoming/CHECK-001.nfo", body, 0644))
		impl := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: template.NewEngine()})
		opts := MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/CHECK-001.mp4"}, ScalarStrategy: PreferNFO, ArrayStrategy: true}
		result := impl.MergeWithExistingNFO(challengeLinkedSource(), opts)
		var blocked *CastAmbiguityError
		require.True(t, errors.As(result.Err, &blocked), "typed block cannot downgrade to scraper-only success")
		require.Contains(t, result.Err.Error(), "CHECK-001.nfo")
		after, err := afero.ReadFile(fs, "/incoming/CHECK-001.nfo")
		require.NoError(t, err)
		require.Equal(t, body, after)
		opts.ForceOverwrite = true
		result = impl.MergeWithExistingNFO(challengeLinkedSource(), opts)
		require.NoError(t, result.Err, "explicitly ignoring old NFO is a supported recovery")
	}
}

func TestChallengeGeneratedSharedPresentationRoundTrip(t *testing.T) {
	for _, mode := range []string{"same selected names", "override versus another canonical", "Japanese role bridge"} {
		t.Run(mode, func(t *testing.T) {
			source := challengeLinkedSource()
			source.Credits[0].Suppressed = false
			source.Credits[0].UserOverride = true
			source.Credits[0].OverrideName = "Shared Name"
			source.Credits[1].UserOverride = true
			source.Credits[1].OverrideName = "Shared Name"
			wantRows := 1
			if mode == "override versus another canonical" {
				source.Credits[0].OverrideName = "Beta Person"
				source.Credits[1].OverrideName = "Different Name"
				wantRows = 2
			}
			if mode == "Japanese role bridge" {
				source.Credits[0].OverrideName = "Alpha Selected"
				source.Credits[1].OverrideName = "Beta Selected"
				source.Credits[0].Actress.JapaneseName = source.Credits[1].Actress.JapaneseName
				wantRows = 2
			}
			fs := afero.NewMemMapFs()
			generator := NewGenerator(fs, &Config{FirstNameOrder: true, AltNameRole: mode == "Japanese role bridge"})
			require.NoError(t, generator.GenerateAtPath(t.Context(), source, "/shared.nfo", "", nil))
			parsed, err := ParseNFO(fs, "/shared.nfo")
			require.NoError(t, err)
			require.Len(t, parsed.Movie.Actresses, wantRows)
			_, err = MergeMovieMetadataWithOptions(source, parsed.Movie, PreferNFO, true)
			require.NoError(t, err, "unchanged generated NFO should remain mergeable")
		})
	}
}

func TestChallengeCanonicalNFOPresentationSurvivesGeneratedRoundTrip(t *testing.T) {
	source := challengeLinkedSource()
	// This is an unedited source credit; PreferNFO legitimately imports a name
	// through its known Japanese counterpart. Default output omits alt roles.
	source.Credits = source.Credits[1:]
	source.Actresses = []models.Actress{*source.Credits[0].Actress}
	original, err := challengeParseActors(t, `<actor><name>Imported Display</name><role>乙</role></actor>`)
	require.NoError(t, err)
	merged, err := MergeMovieMetadataWithOptions(source, original, PreferNFO, false)
	require.NoError(t, err)
	fs := afero.NewMemMapFs()
	generator := NewGenerator(fs, &Config{FirstNameOrder: true})
	require.NoError(t, generator.GenerateAtPath(t.Context(), merged.Merged, "/roundtrip.nfo", "", nil))
	generated, err := ParseNFO(fs, "/roundtrip.nfo")
	require.NoError(t, err)
	require.Equal(t, "Imported", generated.Movie.Actresses[0].FirstName)
	next, err := MergeMovieMetadataWithOptions(source, generated.Movie, PreferNFO, false)
	require.NoError(t, err)
	rendered, _ := challengeRenderCast(t, next.Merged, false)
	require.Equal(t, "Imported Display", rendered.Actors[0].Name, "ordinary NFO-selected presentation must remain stable across repeated Apply")
}

func TestLegacyCastGateSelectionAndStrategy(t *testing.T) {
	for _, selection := range []string{"none", "origin", "override", "suppressed", "forced", "configured credited"} {
		for _, replace := range []bool{false, true} {
			t.Run(selection+map[bool]string{false: "/merge", true: "/scraper replace"}[replace], func(t *testing.T) {
				a := models.Actress{FirstName: "Canonical", Verified: true}
				c := models.MovieCredit{Actress: &a, CreditedName: "Reported"}
				switch selection {
				case "origin":
					c.Origin = "user"
				case "override":
					c.UserOverride = true
					c.OverrideName = "Selected"
				case "suppressed":
					c.Suppressed = true
				case "forced":
					c.DisplayForceCanonical = true
				}
				m := &models.Movie{ID: "TEST-001", ContentID: "test001", Credits: []models.MovieCredit{c}, Actresses: []models.Actress{a}}
				parsed, err := challengeParseActors(t, `<actor><name>Unclassified Face</name></actor>`)
				require.NoError(t, err)
				_, err = mergeMovieMetadataWithRenderPolicy(m, parsed, PreferScraper, !replace, selection == "configured credited")
				if selection != "none" && !replace {
					var blocked *CastAmbiguityError
					require.ErrorAs(t, err, &blocked)
				} else {
					require.NoError(t, err)
				}
			})
		}
	}
	// Public setter misuse cannot turn unmatched metadata into valid references.
	source := challengeLinkedSource()
	err := bindPresentationLinks(source, nil, [][]models.ActorPresentationLink{{{Version: "1"}}}, nil)
	var blocked *CastAmbiguityError
	require.ErrorAs(t, err, &blocked)
}

func TestNFODurableCreditOwnershipSurvivesLegacyContentIDFallback(t *testing.T) {
	for _, durable := range []bool{false, true} {
		m := challengeLinkedSource()
		if !durable {
			for i := range m.Credits {
				m.Credits[i].ID = 0
			}
		}
		parsed, err := challengeParseActors(t, `<actor><name>Beta Person</name></actor>`)
		require.NoError(t, err)
		require.Equal(t, "CHECK-001", parsed.ContentID)
		merged, err := MergeMovieMetadataWithOptions(m, parsed, PreferNFO, true)
		require.NoError(t, err)
		want, source := "CHECK-001", "nfo"
		if durable {
			want, source = m.ContentID, "scraper"
		}
		require.Equal(t, want, merged.Merged.ContentID)
		require.Equal(t, source, merged.Provenance["ContentID"].Source)
		rows := NewGenerator(nil, &Config{FirstNameOrder: true}).buildActorsForMovie(merged.Merged)
		if durable {
			require.Equal(t, m.ContentID, rows[0].PresentationLinks[0].MovieContentID)
		} else {
			require.Empty(t, rows[0].PresentationLinks)
		}
	}
	parsed, err := challengeParseActors(t, `<actor><name>Beta Person</name><javinizer-credit version="1" selection="canonical" movie="check001" credit="42"/></actor>`)
	require.NoError(t, err)
	_, err = MergeMovieMetadataWithOptions(nil, parsed, PreferNFO, true)
	var ambiguity *CastAmbiguityError
	require.ErrorAs(t, err, &ambiguity)
}

func TestGeneratedLinkRequiresMembershipInDurableSourceNotJustProjectionID(t *testing.T) {
	a := models.Actress{FirstName: "Canonical", Verified: true}
	source := models.Movie{ContentID: "movie", Credits: []models.MovieCredit{{ID: 1, MovieContentID: "movie", Actress: &a}}}
	source.SetRenderCredits([]models.MovieCredit{{ID: 2, MovieContentID: "movie", Actress: &a}})
	rows := NewGenerator(nil, &Config{FirstNameOrder: true}).buildActorsForMovie(&source)
	require.Len(t, rows, 1)
	require.Empty(t, rows[0].PresentationLinks)
}

func TestMergedCreditPresentationEmptyAndThumbFallback(t *testing.T) {
	identity := models.Actress{ID: 1, FirstName: "Canonical", LastName: "Person", JapaneseName: "正名", Verified: true}
	for _, force := range []bool{false, true} {
		movie := &models.Movie{ID: "CAST-001", Title: "Title", Credits: []models.MovieCredit{{ActressID: 1, Actress: &identity, DisplayForceCanonical: force}}}
		nfoMovie := &models.Movie{ID: movie.ID, Actresses: []models.Actress{{FirstName: "NFO", LastName: "Name", JapaneseName: "正名", ThumbURL: "https://nfo.invalid/thumb.jpg"}, {}}}
		result, err := MergeMovieMetadataWithOptions(movie, nfoMovie, PreferNFO, false)
		require.NoError(t, err)
		rendered, _ := challengeRenderCast(t, result.Merged, false)
		require.Len(t, rendered.Actors, 1)
		require.Equal(t, "https://nfo.invalid/thumb.jpg", rendered.Actors[0].Thumb)
		movie.Credits[0].Suppressed = true
		result, err = MergeMovieMetadataWithOptions(movie, nfoMovie, PreferNFO, false)
		require.NoError(t, err)
		rendered, names := challengeRenderCast(t, result.Merged, false)
		require.Empty(t, rendered.Actors)
		require.Empty(t, names)
	}
}

func challengeRenderCast(t *testing.T, m *models.Movie, useCredited bool) (Movie, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	g := NewGenerator(fs, &Config{FirstNameOrder: true, UseCreditedName: useCredited, IncludeActressImages: true, Tagline: "<ACTORS>"})
	require.NoError(t, g.GenerateAtPath(context.Background(), m, "/cast.nfo", "", nil))
	body, err := afero.ReadFile(fs, "/cast.nfo")
	require.NoError(t, err)
	var result Movie
	require.NoError(t, xml.Unmarshal(body, &result))
	ctx := template.NewContextFromMovieWithOptions(m, template.ContextOptions{RenderCredits: true, FirstNameOrder: true, UseCreditedName: useCredited})
	names, err := template.NewEngine().Execute("<ACTORS>", ctx)
	require.NoError(t, err)
	return result, names
}

func challengeSourceMovie() *models.Movie {
	a := models.Actress{ID: 31, FirstName: "Alpha", JapaneseName: "甲", Verified: true}
	b := models.Actress{ID: 32, FirstName: "Beta", LastName: "Person", JapaneseName: "乙", Verified: true, ThumbURL: "https://beta.invalid/face.jpg"}
	return &models.Movie{ID: "CHECK-001", ContentID: "check001", Title: "Synthetic", RenderGeneration: 7, RenderDirty: true,
		Actresses: []models.Actress{b},
		Credits: []models.MovieCredit{
			{ID: 41, ActressID: a.ID, Actress: &a, CreditedName: "Alpha Stage", OverrideName: "Alpha Override", UserOverride: true, Suppressed: true, OrderIndex: 0},
			{ID: 42, ActressID: b.ID, Actress: &b, CreditedName: "Beta Stage", OrderIndex: 1},
		},
	}
}

func TestChallengeNFOProjectionUnionAmbiguity(t *testing.T) {
	m := challengeSourceMovie()
	before := m.Clone()
	// Japanese and romanized keys point at different owners. Neither field
	// may win by lookup order, and the hidden owner must stay hidden.
	n := &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "Beta", LastName: "Person", JapaneseName: "甲", ThumbURL: "https://wrong.invalid/face.jpg"}}}
	merged, err := MergeMovieMetadataWithOptions(m, n, PreferNFO, true)
	require.NoError(t, err)
	rendered, names := challengeRenderCast(t, merged.Merged, false)
	require.Len(t, rendered.Actors, 1)
	require.Equal(t, "Beta Person", rendered.Actors[0].Name)
	require.Equal(t, "https://beta.invalid/face.jpg", rendered.Actors[0].Thumb)
	require.Equal(t, "Beta Person", names)
	ja := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(merged.Merged)
	require.Len(t, ja, 1)
	require.Equal(t, "乙", ja[0].Name, "ambiguous NFO fields cannot replace a source identity's presentation")
	require.Equal(t, before.Credits, merged.Merged.Credits, "render merge cannot rewrite identity authority")
	require.Equal(t, before, m, "merge cannot mutate its source")
}

func TestChallengeNFOProjectionOverrideCanonicalCollision(t *testing.T) {
	m := challengeSourceMovie()
	m.Credits[0].OverrideName = "Shared Alias"
	m.Credits[1].Actress.FirstName = "Shared"
	m.Credits[1].Actress.LastName = "Alias"
	m.Actresses = []models.Actress{*m.Credits[1].Actress}
	n := &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "Ｓｈａｒｅｄ", LastName: " Alias  ", JapaneseName: "別名"}}}
	merged, err := MergeMovieMetadataWithOptions(m, n, PreferNFO, true)
	require.NoError(t, err)
	rendered, names := challengeRenderCast(t, merged.Merged, false)
	require.Len(t, rendered.Actors, 1)
	require.Equal(t, "Shared Alias", rendered.Actors[0].Name)
	require.Equal(t, "Shared Alias", names)
	ja := NewGenerator(afero.NewMemMapFs(), &Config{ActressLanguageJA: true}).buildActorsForMovie(merged.Merged)
	require.Len(t, ja, 1)
	require.Equal(t, "乙", ja[0].Name)
}

func TestChallengeNFOProjectionRepeatedSuppressedAndNewNames(t *testing.T) {
	m := challengeSourceMovie()
	n := &models.Movie{ID: m.ID, Actresses: []models.Actress{
		{FirstName: "Alpha", LastName: "Override"}, {FirstName: "Alpha", LastName: "Stage"}, {JapaneseName: "甲"},
		{FirstName: "New", LastName: "Face"}, {FirstName: "New", LastName: "Face"},
	}}
	merged, err := MergeMovieMetadataWithOptions(m, n, PreferNFO, true)
	require.NoError(t, err)
	rendered, names := challengeRenderCast(t, merged.Merged, true)
	require.Len(t, rendered.Actors, 2)
	require.Equal(t, "Beta Stage", rendered.Actors[0].Name)
	require.Equal(t, "New Face", rendered.Actors[1].Name)
	require.Contains(t, names, "Beta Stage")
	require.Contains(t, names, "New Face")
	require.NotContains(t, names, "Alpha")
	require.Equal(t, m.Credits, merged.Merged.Credits)
	wire, err := json.Marshal(merged.Merged)
	require.NoError(t, err)
	var restored models.Movie
	require.NoError(t, json.Unmarshal(wire, &restored))
	require.Equal(t, m.Credits, restored.Credits, "render-only NFO cast must not enter serialized credits")
}

func TestChallengeNFOProjectionInvalidatesAfterUserMutation(t *testing.T) {
	m := challengeSourceMovie()
	n := &models.Movie{ID: m.ID, Actresses: []models.Actress{{FirstName: "New", LastName: "Face"}}}
	merged, err := MergeMovieMetadataWithOptions(m, n, PreferNFO, true)
	require.NoError(t, err)
	require.Len(t, merged.Merged.Credits, 2)
	merged.Merged.Credits[1].Suppressed = true
	rendered, names := challengeRenderCast(t, merged.Merged, false)
	require.Empty(t, rendered.Actors, "stale presentation cannot outlive changed authoritative credits")
	require.Empty(t, names)
}

func TestChallengeNFOProjectionHiddenAliasBridgeIsOrderIndependent(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "alias first", true: "linked row first"}[reverse], func(t *testing.T) {
			m := challengeSourceMovie()
			actors := []models.Actress{{FirstName: "Temporary", LastName: "Face"}, {FirstName: "Temporary", LastName: "Face", JapaneseName: "甲"}}
			if reverse {
				actors[0], actors[1] = actors[1], actors[0]
			}
			merged, err := MergeMovieMetadataWithOptions(m, &models.Movie{ID: m.ID, Actresses: actors}, PreferNFO, true)
			require.NoError(t, err)
			rendered, names := challengeRenderCast(t, merged.Merged, false)
			require.Len(t, rendered.Actors, 1, "all connected NFO rows must respect a suppressed source regardless of row order")
			require.Equal(t, "Beta Person", rendered.Actors[0].Name)
			require.NotContains(t, names, "Temporary")
		})
	}
}

func mergeCreditFixture() *models.Movie {
	first := models.Actress{ID: 1, FirstName: "Canonical", LastName: "First", ThumbURL: "https://first.invalid/thumb.jpg", Verified: true, Translations: []models.ActressTranslation{{Language: "en", FirstName: "Translation"}}}
	second := models.Actress{ID: 2, FirstName: "Canonical", LastName: "Second", ThumbURL: "https://second.invalid/thumb.jpg", Verified: true}
	hidden := models.Actress{ID: 3, FirstName: "Suppressed", Verified: true}
	quarantined := models.Actress{ID: 4, FirstName: "Quarantined", AmbiguityQuarantined: true}
	return &models.Movie{
		ID: "CREDIT-001", ContentID: "credit001", Title: "Scraper title",
		// The credit order deliberately differs from the legacy projection.
		Actresses: []models.Actress{first, second, hidden, quarantined},
		Credits: []models.MovieCredit{
			{ID: 20, MovieContentID: "credit001", ActressID: second.ID, Actress: &second, CreditedName: "Reported Second", OrderIndex: 0, OrderPinned: true, DisplayForceCanonical: true},
			{ID: 10, MovieContentID: "credit001", ActressID: first.ID, Actress: &first, CreditedName: "Reported First", OverrideName: "Selected First", UserOverride: true, OrderIndex: 1, Origin: "user", Scraped: first},
			{ID: 30, MovieContentID: "credit001", ActressID: hidden.ID, Actress: &hidden, CreditedName: "Suppressed", Suppressed: true, OrderIndex: 2},
			{ID: 40, MovieContentID: "credit001", ActressID: quarantined.ID, Actress: &quarantined, CreditedName: "Quarantined", OrderIndex: 3},
		},
	}
}

func TestMergePreservesCreditsWhenNFOCastDoesNotContribute(t *testing.T) {
	for _, strategy := range []MergeStrategy{PreferScraper, PreferNFO, PreserveExisting, FillMissingOnly, MergeArrays} {
		for _, mergeArrays := range []bool{false, true} {
			t.Run(string(strategy)+map[bool]string{false: "/replace", true: "/merge"}[mergeArrays], func(t *testing.T) {
				scraped := mergeCreditFixture()
				result, err := MergeMovieMetadataWithOptions(scraped, &models.Movie{ID: scraped.ID, Title: "NFO title"}, strategy, mergeArrays)
				require.NoError(t, err)
				require.Equal(t, scraped.Credits, result.Merged.Credits)
				require.Equal(t, scraped.Actresses, result.Merged.Actresses)
				assertMergedCreditOutput(t, result.Merged)
			})
		}
	}
}

func assertMergedCreditOutput(t *testing.T, movie *models.Movie) {
	t.Helper()
	fs := afero.NewMemMapFs()
	g := NewGenerator(fs, &Config{FirstNameOrder: true, UseCreditedName: true, IncludeActressImages: true, Tagline: "<ACTORS>"})
	require.NoError(t, g.GenerateAtPath(context.Background(), movie, "/result.nfo", "", nil))
	data, err := afero.ReadFile(fs, "/result.nfo")
	require.NoError(t, err)
	var rendered Movie
	require.NoError(t, xml.Unmarshal(data, &rendered))
	require.Len(t, rendered.Actors, 2)
	require.Equal(t, "Canonical Second", rendered.Actors[0].Name)
	require.Equal(t, "Selected First", rendered.Actors[1].Name)
	require.Equal(t, 0, rendered.Actors[0].Order)
	require.Equal(t, 1, rendered.Actors[1].Order)
	require.Equal(t, "https://second.invalid/thumb.jpg", rendered.Actors[0].Thumb)
	require.Equal(t, "https://first.invalid/thumb.jpg", rendered.Actors[1].Thumb)
	require.Contains(t, rendered.Tagline, "Canonical Second")
	require.Contains(t, rendered.Tagline, "Selected First")
	require.NotContains(t, rendered.Tagline, "Suppressed")
	require.NotContains(t, rendered.Tagline, "Quarantined")
}

func TestExistingNFOMergeKeepsSuppressedCreditHidden(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/incoming", 0755))
	require.NoError(t, afero.WriteFile(fs, "/incoming/AUDIT-002.nfo", []byte(`<movie><title>Existing</title><id>AUDIT-002</id><actor><name>Suppressed Person</name></actor></movie>`), 0644))
	a := models.Actress{ID: 2, FirstName: "Suppressed", LastName: "Person", Verified: true}
	movie := &models.Movie{ID: "AUDIT-002", ContentID: "audit002", Title: "Synthetic", Actresses: []models.Actress{}, Credits: []models.MovieCredit{{ID: 2, ActressID: 2, Actress: &a, CreditedName: "Suppressed Person", Suppressed: true}}}
	cfg := &Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true}
	generator := NewGenerator(fs, cfg)
	before, err := generator.movieToNFO(context.Background(), movie, "", "", 0, false, nil)
	require.NoError(t, err)
	require.Empty(t, before.Actors)
	merged := generator.MergeWithExistingNFO(movie, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/incoming/AUDIT-002.mp4"}, ScalarStrategy: PreferScraper})
	require.True(t, merged.Merged)
	require.NoError(t, generator.GenerateAtPath(context.Background(), merged.Movie, "/after.nfo", "", nil))
	data, err := afero.ReadFile(fs, "/after.nfo")
	require.NoError(t, err)
	var after Movie
	require.NoError(t, xml.Unmarshal(data, &after))
	t.Logf("credits_after=%d actors_after=%+v", len(merged.Movie.Credits), after.Actors)
	require.Empty(t, after.Actors, "stale NFO cannot revive explicitly suppressed credit")
}

func TestRemapParsedNFOTitleForMerge_MovesTitleToDisplayTitle(t *testing.T) {
	movie := &models.Movie{ID: "MKMP-094", Title: "[MKMP-094] Ayaka Tomoda"}
	RemapParsedNFOTitleForMerge(movie, "Ayaka Tomoda")
	assert.Equal(t, "", movie.Title, "Title is cleared so the merge treats the NFO <title> as a display title")
	assert.Equal(t, "[MKMP-094] Ayaka Tomoda", movie.DisplayTitle, "NFO <title> is carried as the display title")
}

func TestRemapParsedNFOTitleForMerge_NilMovieDoesNotPanic(t *testing.T) {
	assert.NotPanics(t, func() {
		RemapParsedNFOTitleForMerge(nil, "")
	})
}

// TestRemapParsedNFOTitleForMerge_PreservesStrippedFallbackWhenScrapedEmpty
// guards codex P2 finding 2: when the scraper returned no base title (sparse
// result or temporary title-extraction failure), moving the NFO <title> to
// DisplayTitle would empty both merge inputs and the critical-field safety
// valve would fall back to "[Unknown Title]". Instead the code prefix is
// stripped and the title is kept in Title as the base-title fallback.
func TestRemapParsedNFOTitleForMerge_PreservesStrippedFallbackWhenScrapedEmpty(t *testing.T) {
	cases := []struct {
		name  string
		title string
		id    string
		want  string
	}{
		{"bracketed code prefix", "[MKMP-094] Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"unbracketed code prefix", "MKMP-094 Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"separator after bracketed code", "[MKMP-094] - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"separator after unbracketed code", "MKMP-094 - Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"separator with year suffix", "MKMP-094 - Ayaka Tomoda (2024)", "MKMP-094", "Ayaka Tomoda (2024)"},
		{"colon separator", "MKMP-094: Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"bare dash separator", "MKMP-094-Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"space separator", "MKMP-094 Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"no code prefix stays verbatim", "Ayaka Tomoda", "MKMP-094", "Ayaka Tomoda"},
		{"empty movie id leaves title verbatim", "[MKMP-094] Ayaka Tomoda", "", "[MKMP-094] Ayaka Tomoda"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: tc.id, Title: tc.title}
			RemapParsedNFOTitleForMerge(movie, "")
			assert.Equal(t, tc.want, movie.Title, "Title keeps a stripped base-title fallback")
			assert.Equal(t, "", movie.DisplayTitle, "DisplayTitle is not populated when serving as fallback")
		})
	}
}

func TestMergeWithExistingNFO_NilNFOConfig_MultipartPartNumberThreaded(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/source", 0755))
	nfoContent := "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n<movie>\n  <id>ABC-001</id>\n</movie>"
	require.NoError(t, afero.WriteFile(fs, "/source/ABC-001.nfo", []byte(nfoContent), 0644))
	nfoImpl := &Generator{
		fs:             fs,
		config:         nil,
		templateEngine: template.NewEngine(),
	}
	scraped := &models.Movie{ID: "ABC-001", Title: "Test"}
	result := nfoImpl.MergeWithExistingNFO(scraped, MergeWithExistingOptions{
		Match:          models.FileMatchInfo{Path: "/source/ABC-001-cd1.mp4", MovieID: "ABC-001", IsMultiPart: true, PartSuffix: "-cd1", PartNumber: 1},
		ScalarStrategy: PreferNFO,
	})
	assert.True(t, result.Merged, "should merge with existing NFO even with nil nfoConfig")
}

// TestMergeBoolField_Timestamps tests provenance timestamps
func TestMergeBoolField_Timestamps(t *testing.T) {
	scrapedTS := time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)

	scraped := &models.Movie{
		ContentID: "IPX-123",
		ID:        "IPX-123",
		Title:     "Scraped",
		Poster:    models.PosterState{ShouldCropPoster: true},
		UpdatedAt: scrapedTS,
	}

	result, err := MergeMovieMetadataWithOptions(scraped, nil, PreferScraper, false)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.NotNil(t, result.Provenance["ShouldCropPoster"].LastUpdated)
	assert.Equal(t, scrapedTS, *result.Provenance["ShouldCropPoster"].LastUpdated)
}

// --- mergeActressSlices: Phase 2 reverse matching (scraped JapaneseName -> NFO JapaneseName) ---

func TestIsFieldEmpty_Miss2_VariousFields(t *testing.T) {
	movie := &models.Movie{
		ID:               "TEST-001",
		ContentID:        "test001",
		DisplayTitle:     "Display",
		Title:            "Title",
		OriginalTitle:    "Original",
		Description:      "Desc",
		ReleaseYear:      2024,
		Runtime:          120,
		Director:         "Director",
		Maker:            "Maker",
		Label:            "Label",
		Series:           "Series",
		RatingScore:      7.5,
		RatingVotes:      100,
		TrailerURL:       "https://example.com/trailer.mp4",
		OriginalFileName: "test.mp4",
		SourceName:       "r18dev",
		SourceURL:        "https://example.com",
		Poster:           models.PosterState{ShouldCropPoster: true},
	}

	// These should NOT be empty
	assert.False(t, isFieldEmptySpec("ID", movie))
	assert.False(t, isFieldEmptySpec("ContentID", movie))
	assert.False(t, isFieldEmptySpec("DisplayTitle", movie))
	assert.False(t, isFieldEmptySpec("Title", movie))
	assert.False(t, isFieldEmptySpec("ReleaseYear", movie))
	assert.False(t, isFieldEmptySpec("Runtime", movie))
	assert.False(t, isFieldEmptySpec("RatingScore", movie))
	assert.False(t, isFieldEmptySpec("RatingVotes", movie))
	assert.False(t, isFieldEmptySpec("ShouldCropPoster", movie)) // true → !true == false (not empty)

	// Default case (unknown field)
	assert.True(t, isFieldEmptySpec("UnknownField", movie))
}

// --- Miss3 coverage for merger.go ---
// Focuses on: mergeActressSlices Phase 2 reverse matching,
// mergeStringField critical field paths, mergeScalarField with both values

// mergeStringField: unknown strategy → default to scraper
func TestMiss3_MergeStringField_UnknownStrategy(t *testing.T) {
	stats := &MergeStats{}
	provenance := make(map[string]DataSource)
	now := time.Now()
	fm := newFieldMerger(stats, provenance, now, now)

	result := mergeStringField("Maker", "Scraper Maker", "NFO Maker", MergeStrategy("unknown"), fm)
	assert.Equal(t, "Scraper Maker", result)
}

// mergeScalarField: both values present with unknown strategy
func TestMiss3_MergeScalarField_BothPresentUnknown(t *testing.T) {
	stats := &MergeStats{}
	provenance := make(map[string]DataSource)
	now := time.Now()
	fm := newFieldMerger(stats, provenance, now, now)

	result := mergeScalarField("Runtime", 120, 90, MergeStrategy("unknown"), fm, func(v int) bool { return v == 0 })
	assert.Equal(t, 120, result) // Unknown defaults to scraper
}

// MergeMovieMetadataWithOptions: scraped nil → return nfo
func TestMiss3_MergeMovieMetadata_ScrapedNil(t *testing.T) {
	nfo := &models.Movie{ID: "N-001", Title: "NFO Title"}
	result, err := MergeMovieMetadataWithOptions(nil, nfo, PreferScraper, true)
	require.NoError(t, err)
	assert.Equal(t, "N-001", result.Merged.ID)
}

// countNonEmptyFields: nil movie
// makeProvenanceMap: nil movie

// --- merger.go miss lines: critical field both-empty fallback, PreferScraper
// strict mode with empty scraper, PreferNFO strict mode with empty NFO,
// unknown merge strategy, mergeScalarField conflicts, mergeActresses with
// MergeArrays, makeProvenanceMap with timestamps, countNonEmptyFields,
// isFieldEmpty for all fields ---

func TestMergeStringField_NFOEmptyUsesScraper(t *testing.T) {
	stats := &MergeStats{}
	provenance := make(map[string]DataSource)
	now := time.Now()
	fm := newFieldMerger(stats, provenance, now, now)

	result := mergeStringField("Label", "Scraper-Label", "", MergeArrays, fm)
	assert.Equal(t, "Scraper-Label", result)
	assert.Equal(t, 1, stats.FromScraper)
}

func TestCountNonEmptyFields_Nil(t *testing.T) {
	assert.Equal(t, 0, countNonEmptyFields(nil))
}

// TestMergeStringField_NFOEmpty_PreferNFO_StrictMode covers PreferNFO strict mode with empty NFO
func TestMergeStringField_NFOEmpty_PreferNFO_StrictMode_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Director: "Director A"}
	nfo := &models.Movie{ID: "T1", Director: ""}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	// PreferNFO strict: uses empty NFO value
	assert.Equal(t, "", result.Merged.Director)
}

// TestMergeScalarField_ScraperEmpty covers scraped empty branch
func TestMergeScalarField_ScraperEmpty_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Runtime: 0}
	nfo := &models.Movie{ID: "T1", Runtime: 120}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	assert.Equal(t, 120, result.Merged.Runtime)
}

// TestMergeScalarField_NFOEmpty covers NFO empty branch
func TestMergeScalarField_NFOEmpty_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Runtime: 90}
	nfo := &models.Movie{ID: "T1", Runtime: 0}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	assert.Equal(t, 90, result.Merged.Runtime)
}

// TestMergeScalarField_BothHaveData_PreferNFO covers PreferNFO conflict
func TestMergeScalarField_BothHaveData_PreferNFO_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Runtime: 90}
	nfo := &models.Movie{ID: "T1", Runtime: 120}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	assert.Equal(t, 120, result.Merged.Runtime)
}

// TestMergeScalarField_BothHaveData_PreferScraper covers PreferScraper conflict
func TestMergeScalarField_BothHaveData_PreferScraper_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Runtime: 90}
	nfo := &models.Movie{ID: "T1", Runtime: 120}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferScraper, true)
	require.NoError(t, err)
	assert.Equal(t, 90, result.Merged.Runtime)
}

// TestMergeActressSlices_ScraperEmptyJapaneseName_NFillsIn covers !preferNFO with empty scraper JapaneseName
// The actresses must have matching names for mergeActressSlices to pair them.
func TestMergeActressSlices_ScraperEmptyJapaneseName_NFillsIn_Partial(t *testing.T) {
	scraped := []models.Actress{
		{JapaneseName: "", DMMID: 10, FirstName: "SFirst", LastName: "SLast"},
	}
	nfo := []models.Actress{
		{JapaneseName: "テスト", FirstName: "SFirst", LastName: "SLast"},
	}

	result := mergeActressSlices(scraped, nfo, false)
	require.Len(t, result, 1)
	// Scraper JapaneseName is empty, so NFO fills in
	assert.Equal(t, "テスト", result[0].JapaneseName)
}

// TestMergeSlice_ScraperEmpty covers scraped empty
func TestMergeSlice_ScraperEmpty_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Screenshots: nil}
	nfo := &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg"}}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"nfo1.jpg"}, result.Merged.Screenshots)
}

// TestMergeSlice_BothHaveData_MergeArrays covers MergeArrays dedup
func TestMergeSlice_BothHaveData_MergeArrays_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Screenshots: []string{"scr1.jpg", "shared.jpg"}}
	nfo := &models.Movie{ID: "T1", Screenshots: []string{"nfo1.jpg", "shared.jpg"}}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, MergeArrays, true)
	require.NoError(t, err)
	// Should deduplicate "shared.jpg"
	assert.Contains(t, result.Merged.Screenshots, "scr1.jpg")
	assert.Contains(t, result.Merged.Screenshots, "nfo1.jpg")
	// "shared.jpg" should appear once
	count := 0
	for _, s := range result.Merged.Screenshots {
		if s == "shared.jpg" {
			count++
		}
	}
	assert.Equal(t, 1, count)
}

// TestMergeSlice_BothHaveData_PreferScraper covers PreferScraper for slices
// When mergeArrays=false, arrays use the scalarStrategy
func TestMergeSlice_BothHaveData_PreferScraper_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"scr1.jpg"}}
	nfo := &models.Movie{ID: "T1", Title: "T", Screenshots: []string{"nfo1.jpg"}}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferScraper, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"scr1.jpg"}, result.Merged.Screenshots)
}

// TestMergeGenres_BothHaveData_MergeArrays covers MergeArrays for genres
func TestMergeGenres_BothHaveData_MergeArrays_Partial(t *testing.T) {
	scraped := &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Action"}, {Name: "Drama"}}}
	nfo := &models.Movie{ID: "T1", Genres: []models.Genre{{Name: "Comedy"}, {Name: "drama"}}}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, MergeArrays, true)
	require.NoError(t, err)
	// "drama" and "Drama" should be deduplicated (case-insensitive)
	names := make(map[string]bool)
	for _, g := range result.Merged.Genres {
		names[g.Name] = true
	}
	assert.True(t, names["Action"] || names["action"])
	assert.True(t, names["Comedy"] || names["comedy"])
}

// TestMergeMovieMetadataWithOptions_BothNil covers both nil error
func TestMergeMovieMetadataWithOptions_BothNil_Partial(t *testing.T) {
	_, err := MergeMovieMetadataWithOptions(nil, nil, PreferNFO, true)
	assert.Error(t, err)
}

// TestMergeMovieMetadataWithOptions_ScraperTimestamps covers scraped timestamp fallback
func TestMergeMovieMetadataWithOptions_ScraperTimestamps_Partial(t *testing.T) {
	now := time.Now()
	earlier := now.Add(-1 * time.Hour)

	scraped := &models.Movie{ID: "T1", CreatedAt: earlier}
	nfo := &models.Movie{ID: "T1", CreatedAt: now}

	result, err := MergeMovieMetadataWithOptions(scraped, nfo, PreferNFO, true)
	require.NoError(t, err)
	// NFO CreatedAt is later, should be used
	assert.Equal(t, now, result.Merged.CreatedAt)
}

// TestMakeProvenanceMap_NoTimestampsUsesCreatedAt covers fallback to CreatedAt
func TestMakeProvenanceMap_NoTimestampsUsesCreatedAt_Partial(t *testing.T) {
	created := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	m := &models.Movie{ID: "T1", Title: "Title", CreatedAt: created}

	result := makeProvenanceMap(m, "nfo")
	assert.Contains(t, result, "ID")
	if ds, ok := result["ID"]; ok {
		assert.Equal(t, "nfo", ds.Source)
		assert.NotNil(t, ds.LastUpdated)
	}
}

// TestParseArrayStrategy_UnknownStrategy covers unknown input
func TestParseArrayStrategy_UnknownStrategy_Partial(t *testing.T) {
	result, err := ParseArrayStrategy("unknown")
	assert.False(t, result) // zero-value on error
	assert.Error(t, err)
}

// TestParseArrayStrategy_Replace covers "replace"
func TestParseArrayStrategy_Replace_Partial(t *testing.T) {
	result, err := ParseArrayStrategy("replace")
	assert.False(t, result)
	assert.NoError(t, err)
}

// TestParseArrayStrategy_Empty covers empty string default
func TestParseArrayStrategy_Empty_Partial(t *testing.T) {
	result, err := ParseArrayStrategy("")
	assert.True(t, result) // default is merge
	assert.NoError(t, err)
}

// TestApplyPreset_Empty covers empty preset (no-op)
func TestApplyPreset_Empty_Partial(t *testing.T) {
	s, a, err := ApplyPreset("", "prefer-scraper", "merge")
	assert.NoError(t, err)
	assert.Equal(t, "prefer-scraper", s)
	assert.Equal(t, "merge", a)
}

// TestApplyPreset_Conservative covers conservative preset
func TestApplyPreset_Conservative_Partial(t *testing.T) {
	s, a, err := ApplyPreset("conservative", "", "")
	assert.NoError(t, err)
	assert.Equal(t, "preserve-existing", s)
	assert.Equal(t, "merge", a)
}

// TestApplyPreset_GapFill covers gap-fill preset
func TestApplyPreset_GapFill_Partial(t *testing.T) {
	s, a, err := ApplyPreset("gap-fill", "", "")
	assert.NoError(t, err)
	assert.Equal(t, "fill-missing-only", s)
	assert.Equal(t, "merge", a)
}

// TestApplyPreset_Aggressive covers aggressive preset
func TestApplyPreset_Aggressive_Partial(t *testing.T) {
	s, a, err := ApplyPreset("aggressive", "", "")
	assert.NoError(t, err)
	assert.Equal(t, "prefer-scraper", s)
	assert.Equal(t, "replace", a)
}

// TestApplyPresetTyped_Invalid covers invalid preset
func TestApplyPresetTyped_Invalid_Partial(t *testing.T) {
	s, a, err := ApplyPresetTyped("invalid", PreferNFO, true)
	assert.Error(t, err)
	assert.Equal(t, PreferNFO, s)
	assert.True(t, a)
}

// TestApplyPresetTyped_Empty covers empty preset
func TestApplyPresetTyped_Empty_Partial(t *testing.T) {
	s, a, err := ApplyPresetTyped("", PreferScraper, false)
	assert.NoError(t, err)
	assert.Equal(t, PreferScraper, s)
	assert.False(t, a)
}

// TestApplyPresetTyped_Conservative covers conservative typed
func TestApplyPresetTyped_Conservative_Partial(t *testing.T) {
	s, a, err := ApplyPresetTyped("conservative", PreferScraper, false)
	assert.NoError(t, err)
	assert.Equal(t, PreserveExisting, s)
	assert.True(t, a)
}

// TestApplyPresetTyped_GapFill covers gap-fill typed
func TestApplyPresetTyped_GapFill_Partial(t *testing.T) {
	s, a, err := ApplyPresetTyped("gap-fill", PreferScraper, false)
	assert.NoError(t, err)
	assert.Equal(t, FillMissingOnly, s)
	assert.True(t, a)
}

// TestApplyPresetTyped_Aggressive covers aggressive typed
func TestApplyPresetTyped_Aggressive_Partial(t *testing.T) {
	s, a, err := ApplyPresetTyped("aggressive", PreferNFO, true)
	assert.NoError(t, err)
	assert.Equal(t, PreferScraper, s)
	assert.False(t, a)
}

func TestParseScalarStrategyExtra(t *testing.T) {
	tests := []struct {
		input string
		want  MergeStrategy
		err   bool
	}{
		{"", PreferNFO, false},
		{"prefer-scraper", PreferScraper, false},
		{"prefer-nfo", PreferNFO, false},
		{"merge-arrays", MergeArrays, false},
		{"preserve-existing", PreserveExisting, false},
		{"fill-missing-only", FillMissingOnly, false},
		{"PREFER-NFO", PreferNFO, false},
		{"invalid", PreferNFO, true},
	}
	for _, tt := range tests {
		got, err := ParseScalarStrategy(tt.input)
		if tt.err {
			assert.Error(t, err, "input=%q", tt.input)
		} else {
			assert.NoError(t, err, "input=%q", tt.input)
			assert.Equal(t, tt.want, got, "input=%q", tt.input)
		}
	}
}

func TestApplyPreset_V5_InvalidPreset(t *testing.T) {
	_, _, err := ApplyPreset("invalid-preset", "prefer-nfo", "merge")
	if err == nil {
		t.Error("expected error for invalid preset")
	}
}

func TestCreditPresentationCompoundOptions(t *testing.T) {
	for _, kind := range []string{"bilingual", "last-only", "japanese-only", "unnamed"} {
		for _, ja := range []bool{false, true} {
			for _, first := range []bool{false, true} {
				for _, mode := range []models.UnknownActressMode{models.UnknownActressModeSkip, models.UnknownActressModeFallback} {
					for _, choice := range []string{"canonical", "credited", "override", "force", "force-override", "canonical-credit-fallback"} {
						t.Run(fmt.Sprintf("%s/ja=%v/first=%v/%s/%s", kind, ja, first, mode, choice), func(t *testing.T) {
							a := models.Actress{ID: 1, FirstName: "Given", LastName: "Family", JapaneseName: "日本名", Verified: true}
							switch kind {
							case "last-only":
								a.FirstName = ""
								a.JapaneseName = ""
							case "japanese-only":
								a.FirstName = ""
								a.LastName = ""
							case "unnamed":
								a.FirstName = ""
								a.LastName = ""
								a.JapaneseName = ""
							}
							c := models.MovieCredit{ID: 2, MovieContentID: "presentation", ActressID: 1, Actress: &a}
							if choice != "canonical" {
								c.CreditedName = "  Reported Alias  "
								c.CreditedJapaneseName = "報告名"
							}
							if choice == "override" || choice == "force-override" {
								c.UserOverride = true
								c.OverrideName = " Selected Alias "
							}
							if choice == "force" || choice == "force-override" {
								c.DisplayForceCanonical = true
							}
							useCredited := choice != "canonical" && choice != "canonical-credit-fallback"
							m := &models.Movie{ID: "PRESENTATION", ContentID: "presentation", Credits: []models.MovieCredit{c}, Actresses: []models.Actress{a}}
							before := m.Clone()
							g := NewGenerator(afero.NewMemMapFs(), &Config{Tagline: "<ACTORS>", ActressLanguageJA: ja, FirstNameOrder: first, UseCreditedName: useCredited, UnknownActressMode: mode, UnknownActressText: "Unidentified", IncludeActressImages: false})
							out, err := g.movieToNFO(context.Background(), m, "", "", 0, false, nil)
							require.NoError(t, err)
							want := models.FormatActressName(a, models.FormatActressNameOptions{JapaneseNames: ja, FirstNameOrder: first, UnknownActressMode: models.UnknownActressModeSkip})
							selection := "canonical"
							if c.UserOverride {
								want = "Selected Alias"
								selection = "override"
							} else if (useCredited && !c.DisplayForceCanonical) || (want == "" && c.CreditedName != "") {
								want = "Reported Alias"
								selection = "credited"
							}
							wantTagline := want
							if want == "" && mode == models.UnknownActressModeFallback {
								want = "Unidentified"
							}
							if want == "" {
								require.Empty(t, out.Actors)
							} else {
								require.Len(t, out.Actors, 1)
								require.Equal(t, want, out.Actors[0].Name)
								require.Len(t, out.Actors[0].PresentationLinks, 1)
								require.Equal(t, selection, out.Actors[0].PresentationLinks[0].Selection)
							}
							require.Equal(t, wantTagline, out.Tagline)
							require.Equal(t, before, m)
						})
					}
				}
			}
		}
	}
}
