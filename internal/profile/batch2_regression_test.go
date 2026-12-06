package profile

import (
	"math"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToInt_RejectsNonFiniteAndOutOfRangeFloats(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   float64
		want    int
		wantErr bool
	}{
		{"valid positive", 42, 42, false},
		{"valid negative", -7, -7, false},
		{"min int exact", float64(math.MinInt), math.MinInt, false},
		{"fractional", 1.5, 0, true},
		{"NaN", math.NaN(), 0, true},
		{"+Inf", math.Inf(1), 0, true},
		{"-Inf", math.Inf(-1), 0, true},
		{"max float", math.MaxFloat64, 0, true},
		{"min float", -math.MaxFloat64, 0, true},
		{"2^63 overflow on 64-bit", math.Ldexp(1, 63), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := toInt(tc.input)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestProfileCopyDefaultsFrom_DeepCopiesOverrides(t *testing.T) {
	bTrue := true
	bFalse := false
	sVal := "orig"
	iVal := 10
	opMode := operationmode.OperationModeOrganize
	unkMode := models.UnknownActressModeSkip
	sliceVal := []string{"a", "b"}
	extraBool := true

	src := &Profile{
		Description:      "src",
		SelectedScrapers: []string{"dmm"},
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Priority:      &sliceVal,
				ScrapeActress: &bTrue,
				Overrides: map[string]*ScraperSettingsOverride{
					"nilEntry": nil,
					"dmm": {
						Enabled:  &bTrue,
						Language: &sVal,
						Extra: map[string]any{
							"nested_map": map[string]any{"k": "v"},
							"nested_arr": []any{"x", map[string]any{"inner": "y"}},
							"hashes":     []string{"h1"},
							"flag_ptr":   &extraBool,
							"overrides":  scraperconfig.ActressNameOverrides{"a": {SourceName: "a", FirstName: "f", LastName: "l"}},
							"raw_map":    map[string]scraperconfig.ActressNameOverride{"b": {SourceName: "b"}},
							"scalar":     123,
						},
					},
				},
			},
			Metadata: &MetadataOverride{
				Priority: &config.PriorityConfig{
					Priority: []string{"dmm"},
					Fields:   map[string][]string{"title": {"dmm"}},
				},
				NFO: &NFOOverride{
					Enabled:            &bTrue,
					DisplayTitle:       &sVal,
					UnknownActressMode: &unkMode,
					Tag:                &sliceVal,
					Credits:            &sliceVal,
				},
				IgnoreGenres:   &sliceVal,
				RequiredFields: &sliceVal,
				Translation: &TranslationOverride{
					Enabled:  &bTrue,
					Provider: &sVal,
					Fields: &TranslationFieldsOverride{
						Title: &bTrue,
					},
				},
				ActressDatabase:  &ActressDatabaseOverride{Enabled: &bTrue, CollisionPolicy: &sVal},
				GenreReplacement: &GenreReplacementOverride{Enabled: &bTrue, AutoAdd: &bFalse},
				WordReplacement:  &WordReplacementOverride{Enabled: &bTrue},
				TagDatabase:      &TagDatabaseOverride{Enabled: &bTrue},
			},
			Matching: &MatchingOverride{
				Extensions:      &sliceVal,
				MinSizeMB:       &iVal,
				ExcludePatterns: &sliceVal,
				RegexEnabled:    &bTrue,
				RegexPattern:    &sVal,
			},
			Output: &OutputOverride{
				FolderFormat:       &sVal,
				SubfolderFormat:    &sliceVal,
				MaxTitleLength:     &iVal,
				OperationMode:      &opMode,
				RenameFile:         &bTrue,
				SubtitleExtensions: &sliceVal,
			},
		},
	}

	dst := &Profile{}
	dst.CopyDefaultsFrom(src)

	*dst.Overrides.Scrapers.ScrapeActress = false
	(*dst.Overrides.Scrapers.Priority)[0] = "changed"
	*dst.Overrides.Scrapers.Overrides["dmm"].Enabled = false
	*dst.Overrides.Scrapers.Overrides["dmm"].Language = "changed"
	dst.Overrides.Scrapers.Overrides["dmm"].Extra["nested_map"].(map[string]any)["k"] = "changed"
	dst.Overrides.Scrapers.Overrides["dmm"].Extra["nested_arr"].([]any)[0] = "changed"
	dst.Overrides.Scrapers.Overrides["dmm"].Extra["hashes"].([]string)[0] = "changed"
	*dst.Overrides.Scrapers.Overrides["dmm"].Extra["flag_ptr"].(*bool) = false
	dst.Overrides.Scrapers.Overrides["dmm"].Extra["overrides"].(scraperconfig.ActressNameOverrides)["a"] = scraperconfig.ActressNameOverride{SourceName: "changed"}
	dst.Overrides.Scrapers.Overrides["dmm"].Extra["raw_map"].(map[string]scraperconfig.ActressNameOverride)["b"] = scraperconfig.ActressNameOverride{SourceName: "changed"}

	dst.Overrides.Metadata.Priority.Priority[0] = "changed"
	dst.Overrides.Metadata.Priority.Fields["title"][0] = "changed"
	*dst.Overrides.Metadata.NFO.Enabled = false
	(*dst.Overrides.Metadata.IgnoreGenres)[0] = "changed"
	*dst.Overrides.Metadata.Translation.Fields.Title = false
	*dst.Overrides.Metadata.ActressDatabase.Enabled = false
	*dst.Overrides.Metadata.GenreReplacement.Enabled = false
	*dst.Overrides.Metadata.WordReplacement.Enabled = false
	*dst.Overrides.Metadata.TagDatabase.Enabled = false
	*dst.Overrides.Matching.MinSizeMB = 999
	*dst.Overrides.Output.FolderFormat = "changed"

	assert.True(t, *src.Overrides.Scrapers.ScrapeActress)
	assert.Equal(t, "a", (*src.Overrides.Scrapers.Priority)[0])
	assert.True(t, *src.Overrides.Scrapers.Overrides["dmm"].Enabled)
	assert.Equal(t, "orig", *src.Overrides.Scrapers.Overrides["dmm"].Language)
	assert.Equal(t, "v", src.Overrides.Scrapers.Overrides["dmm"].Extra["nested_map"].(map[string]any)["k"])
	assert.Equal(t, "x", src.Overrides.Scrapers.Overrides["dmm"].Extra["nested_arr"].([]any)[0])
	assert.Equal(t, "h1", src.Overrides.Scrapers.Overrides["dmm"].Extra["hashes"].([]string)[0])
	assert.True(t, *src.Overrides.Scrapers.Overrides["dmm"].Extra["flag_ptr"].(*bool))
	assert.Equal(t, "a", src.Overrides.Scrapers.Overrides["dmm"].Extra["overrides"].(scraperconfig.ActressNameOverrides)["a"].SourceName)
	assert.Equal(t, "b", src.Overrides.Scrapers.Overrides["dmm"].Extra["raw_map"].(map[string]scraperconfig.ActressNameOverride)["b"].SourceName)
	assert.Equal(t, "dmm", src.Overrides.Metadata.Priority.Priority[0])
	assert.Equal(t, "dmm", src.Overrides.Metadata.Priority.Fields["title"][0])
	assert.True(t, *src.Overrides.Metadata.NFO.Enabled)
	assert.Equal(t, "a", (*src.Overrides.Metadata.IgnoreGenres)[0])
	assert.True(t, *src.Overrides.Metadata.Translation.Fields.Title)
	assert.True(t, *src.Overrides.Metadata.ActressDatabase.Enabled)
	assert.True(t, *src.Overrides.Metadata.GenreReplacement.Enabled)
	assert.True(t, *src.Overrides.Metadata.WordReplacement.Enabled)
	assert.True(t, *src.Overrides.Metadata.TagDatabase.Enabled)
	assert.Equal(t, 10, *src.Overrides.Matching.MinSizeMB)
	assert.Equal(t, "orig", *src.Overrides.Output.FolderFormat)

	emptySrc := &Profile{Overrides: ProfileOverrides{}}
	emptyDst := &Profile{}
	emptyDst.CopyDefaultsFrom(emptySrc)
	assert.Nil(t, emptyDst.Overrides.Scrapers)
	assert.Nil(t, emptyDst.Overrides.Metadata)
	assert.Nil(t, emptyDst.Overrides.Matching)
	assert.Nil(t, emptyDst.Overrides.Output)

	nilNested := &Profile{Overrides: ProfileOverrides{Metadata: &MetadataOverride{}}}
	nilNestedDst := &Profile{}
	nilNestedDst.CopyDefaultsFrom(nilNested)
	assert.NotNil(t, nilNestedDst.Overrides.Metadata)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.NFO)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.Translation)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.ActressDatabase)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.GenreReplacement)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.WordReplacement)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.TagDatabase)
}
