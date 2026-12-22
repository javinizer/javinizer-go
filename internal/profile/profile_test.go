package profile

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func ptr[T any](v T) *T                 { return &v }
func strSlicePtr(v ...string) *[]string { s := append([]string{}, v...); return &s }

func fullTestOverrides() ProfileOverrides {
	return ProfileOverrides{
		Scrapers: &ScrapersOverride{
			Priority:      strSlicePtr("dmm", "r18dev"),
			ScrapeActress: ptr(false),
			Overrides: map[string]*ScraperSettingsOverride{
				"dmm": {
					Enabled: ptr(true), Language: ptr("ja"),
					Extra: map[string]any{
						"timeout": 25, "rate_limit": int64(250), "retry_count": uint(2),
						"placeholder_threshold": float64(12), "use_flaresolverr": true,
						"use_browser": true, "scrape_bonus_screens": true, "fallback_only": true,
						"actress_thumb_from_db": true, "scrape_actress": ptr(false),
						"respect_retry_after": true, "extra_placeholder_hashes": []any{"hash-a", "hash-b"},
					},
				},
				"javlibrary": {
					Extra: map[string]any{
						"actress_name_overrides": map[string]any{
							"abc123": map[string]any{"source_name": "Alice Smith", "first_name": "Alice", "last_name": "Smith"},
						},
					},
				},
			},
		},
		Metadata: &MetadataOverride{
			Priority: &config.PriorityConfig{Priority: []string{"dmm"}, Fields: map[string][]string{"title": {"dmm", "r18dev"}}},
			NFO: &NFOOverride{
				Enabled: ptr(true), PerFile: ptr(true), IncludeFanart: ptr(false), IncludeTrailer: ptr(false),
				IncludeStreamDetails: ptr(true), IncludeOriginalPath: ptr(true), ActressAsTag: ptr(true),
				AddGenericRole: ptr(true), AltNameRole: ptr(true), UseCreditedName: ptr(true),
				IncludeActressImages: ptr(false), DisplayTitle: ptr("[<ID>] <TITLE>"),
				FilenameTemplate: ptr("<ID>.custom.nfo"), FirstNameOrder: ptr(false),
				ActressLanguageJA: ptr(true), RatingSource: ptr("dmm"), Tagline: ptr("Custom Tagline"),
				UnknownActressMode: ptr(models.UnknownActressModeFallback), UnknownActressText: ptr("Anon"),
				Tag: strSlicePtr("VR", "4K"), Credits: strSlicePtr("StudioX"),
			},
			IgnoreGenres: strSlicePtr("Sample"), RequiredFields: strSlicePtr("title", "id"),
			Translation: &TranslationOverride{
				Enabled: ptr(true), Provider: ptr("openai-compatible"), SourceLanguage: ptr("ja"),
				TargetLanguage: ptr("zh"), ApplyToPrimary: ptr(false), OverwriteExistingTarget: ptr(false),
				Fields: &TranslationFieldsOverride{
					Title: ptr(false), OriginalTitle: ptr(true), Description: ptr(false),
					Director: ptr(false), Maker: ptr(false), Label: ptr(false),
					Series: ptr(false), Genres: ptr(false), Actresses: ptr(false),
				},
			},
			ActressDatabase:  &ActressDatabaseOverride{Enabled: ptr(false), AutoAdd: ptr(false), ConvertAlias: ptr(true), CollisionPolicy: ptr("auto_keep")},
			GenreReplacement: &GenreReplacementOverride{Enabled: ptr(false), AutoAdd: ptr(false)},
			WordReplacement:  &WordReplacementOverride{Enabled: ptr(true)},
			TagDatabase:      &TagDatabaseOverride{Enabled: ptr(true)},
		},
		Matching: &MatchingOverride{
			Extensions: strSlicePtr(".mp4", ".ts"), MinSizeMB: ptr(50),
			ExcludePatterns: strSlicePtr("*sample*"), RegexEnabled: ptr(true), RegexPattern: ptr(`([A-Z]+-\d+)`),
		},
		Output: &OutputOverride{
			FolderFormat: ptr("<ID> - <TITLE>"), FileFormat: ptr("<ID>"),
			SubfolderFormat: strSlicePtr("<STUDIO>", "<ID>"), ActressDelimiter: ptr(" / "),
			ActressSortOrder: ptr("alphabetical_desc"), MaxTitleLength: ptr(80), MaxPathLength: ptr(200),
			FirstNameOrder: ptr(true), ActressLanguageJA: ptr(true),
			OperationMode: ptr(operationmode.OperationModeInPlace), RenameFile: ptr(false),
			AllowRevert: ptr(true), GroupActress: ptr(true), GroupActressMin: ptr(3),
			GroupActressName: ptr("@GroupCustom"), GroupUnknownActressName: ptr("@UnknownCustom"),
			MoveSubtitles: ptr(true), MoveFiles: ptr(true), SubtitleExtensions: strSlicePtr(".srt"),
			PosterFallbackMode: ptr("fit"), PosterFormat: ptr("poster.jpg"), MaxPosterHeight: ptr(1080),
			FanartFormat: ptr("fanart.jpg"), TrailerFormat: ptr("trailer.mp4"),
			ScreenshotFormat: ptr("shot<INDEX>.jpg"), ScreenshotFolder: ptr("shots"),
			ScreenshotPadding: ptr(2), ActressFolder: ptr(".cast"), ActressFormat: ptr("<ACTORNAME>.png"),
			DownloadCover: ptr(false), DownloadPoster: ptr(false), DownloadExtrafanart: ptr(false),
			DownloadTrailer: ptr(false), DownloadActress: ptr(false), DownloadTimeout: ptr(45),
		},
	}
}

func TestResolveSelectedScrapersAndNormalizeSlug(t *testing.T) {
	p := &Profile{SelectedScrapers: []string{"dmm", "r18dev"}}
	inherited := p.ResolveSelectedScrapers(nil)
	require.Equal(t, []string{"dmm", "r18dev"}, inherited)
	inherited[0] = "changed"
	assert.Equal(t, "dmm", p.SelectedScrapers[0])
	assert.Equal(t, []string{}, p.ResolveSelectedScrapers([]string{}))

	req := []string{"javdb"}
	selected := p.ResolveSelectedScrapers(req)
	require.Equal(t, req, selected)
	selected[0] = "changed"
	assert.Equal(t, "javdb", req[0])
	assert.Nil(t, (*Profile)(nil).ResolveSelectedScrapers(nil))

	for _, tc := range []struct{ in, want string }{
		{"Anime 4K!", "anime-4k"}, {"  my_custom__profile ", "my-custom-profile"},
		{"---VR/Movies: 2026---", "vr-movies-2026"}, {"A & B + C", "a-b-c"},
		{"default", ""}, {"  DEFAULT  ", ""}, {"--default--", ""}, {"___", ""}, {"", ""},
	} {
		assert.Equal(t, tc.want, NormalizeSlug(tc.in), tc.in)
	}
}

func TestValidateAndOverriddenSections(t *testing.T) {
	validPlan := applyplan.Default(applyplan.VideoOperationOrganize, "/library/vr")
	require.NoError(t, Validate(&Profile{ID: "id-1", Slug: "vr-collection", Name: "VR Collection", DefaultApplyPlan: validPlan, Overrides: fullTestOverrides()}))

	for _, bad := range []*Profile{
		nil,
		{Slug: "valid", Name: "   "},
		{Slug: "", Name: "Valid"},
		{Slug: "default", Name: "Default"},
		{Slug: "Default", Name: "Default"},
		{Slug: "Invalid_Slug", Name: "Valid"},
		{Slug: "bad-plan", Name: "Bad", DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize}},
	} {
		assert.Error(t, Validate(bad))
	}
	for _, key := range []string{"proxy", "download_proxy", "api_key", "base_url", "user_agent", "cookies", "API_KEY"} {
		assert.Error(t, Validate(&Profile{
			Slug: "bad-extra", Name: "Bad",
			Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{
				"nil": nil, "dmm": {Extra: map[string]any{key: "secret"}},
			}}},
		}), key)
	}

	assert.Empty(t, OverriddenSections(ProfileOverrides{}))
	assert.Empty(t, OverriddenSections(ProfileOverrides{Metadata: &MetadataOverride{Translation: &TranslationOverride{}}}))
	assert.Empty(t, OverriddenSections(ProfileOverrides{
		Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {}}},
		Metadata: &MetadataOverride{
			Priority: &config.PriorityConfig{}, NFO: &NFOOverride{},
			Translation:     &TranslationOverride{Fields: &TranslationFieldsOverride{}},
			ActressDatabase: &ActressDatabaseOverride{}, GenreReplacement: &GenreReplacementOverride{},
			WordReplacement: &WordReplacementOverride{}, TagDatabase: &TagDatabaseOverride{},
		},
		Matching: &MatchingOverride{}, Output: &OutputOverride{},
	}))
	assert.Equal(t, []string{"file_matching", "metadata", "output", "scrapers"}, OverriddenSections(fullTestOverrides()))

	for _, tc := range []struct {
		ov   ProfileOverrides
		want []string
	}{
		{ProfileOverrides{Metadata: &MetadataOverride{TagDatabase: &TagDatabaseOverride{Enabled: ptr(true)}}}, []string{"metadata"}},
		{ProfileOverrides{Metadata: &MetadataOverride{WordReplacement: &WordReplacementOverride{Enabled: ptr(true)}}}, []string{"metadata"}},
		{ProfileOverrides{Metadata: &MetadataOverride{GenreReplacement: &GenreReplacementOverride{AutoAdd: ptr(false)}}}, []string{"metadata"}},
		{ProfileOverrides{Metadata: &MetadataOverride{ActressDatabase: &ActressDatabaseOverride{ConvertAlias: ptr(true)}}}, []string{"metadata"}},
		{ProfileOverrides{Metadata: &MetadataOverride{Translation: &TranslationOverride{Fields: &TranslationFieldsOverride{Title: ptr(false)}}}}, []string{"metadata"}},
		{ProfileOverrides{Metadata: &MetadataOverride{NFO: &NFOOverride{IncludeOriginalPath: ptr(true)}}}, []string{"metadata"}},
		{ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {Language: ptr("ja")}}}}, []string{"scrapers"}},
	} {
		assert.Equal(t, tc.want, OverriddenSections(tc.ov))
	}
}

func TestCloneAndCopyDefaultsFrom_DeepCopies(t *testing.T) {
	assert.Nil(t, clonePtr[bool](nil))
	var nilSlice []string
	emptySlice := []string{}
	populated := []string{"a", "b"}
	srcOv := ProfileOverrides{
		Matching: &MatchingOverride{Extensions: &nilSlice, ExcludePatterns: &emptySlice},
		Metadata: &MetadataOverride{NFO: &NFOOverride{Tag: &populated}, Translation: &TranslationOverride{Fields: &TranslationFieldsOverride{}}},
	}
	cp := cloneProfileOverrides(srcOv)
	require.NotNil(t, cp.Matching.Extensions)
	assert.Nil(t, *cp.Matching.Extensions)
	assert.NotSame(t, srcOv.Matching.Extensions, cp.Matching.Extensions)
	assert.NotNil(t, *cp.Matching.ExcludePatterns)
	assert.Empty(t, *cp.Matching.ExcludePatterns)
	(*cp.Metadata.NFO.Tag)[0] = "z"
	assert.Equal(t, []string{"a", "b"}, *srcOv.Metadata.NFO.Tag)
	assert.NotSame(t, srcOv.Metadata.Translation.Fields, cp.Metadata.Translation.Fields)

	extraBool := true
	ov := fullTestOverrides()
	ov.Scrapers.Overrides["nilEntry"] = nil
	ov.Scrapers.Overrides["dmm"].Extra = map[string]any{
		"nested_map": map[string]any{"k": "v"},
		"nested_arr": []any{"x", map[string]any{"inner": "y"}},
		"hashes":     []string{"h1"},
		"flag_ptr":   &extraBool,
		"overrides":  scraperconfig.ActressNameOverrides{"a": {SourceName: "a", FirstName: "f", LastName: "l"}},
		"raw_map":    map[string]scraperconfig.ActressNameOverride{"b": {SourceName: "b"}},
		"scalar":     123,
	}
	src := &Profile{Description: "src", SelectedScrapers: []string{"dmm"}, Overrides: ov}
	dst := &Profile{}
	dst.CopyDefaultsFrom(src)

	*dst.Overrides.Scrapers.ScrapeActress = true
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
	*dst.Overrides.Metadata.Translation.Fields.Title = true
	*dst.Overrides.Metadata.ActressDatabase.Enabled = true
	*dst.Overrides.Metadata.GenreReplacement.Enabled = true
	*dst.Overrides.Metadata.WordReplacement.Enabled = false
	*dst.Overrides.Metadata.TagDatabase.Enabled = false
	*dst.Overrides.Matching.MinSizeMB = 999
	*dst.Overrides.Output.FolderFormat = "changed"

	assert.False(t, *src.Overrides.Scrapers.ScrapeActress)
	assert.Equal(t, "dmm", (*src.Overrides.Scrapers.Priority)[0])
	assert.True(t, *src.Overrides.Scrapers.Overrides["dmm"].Enabled)
	assert.Equal(t, "ja", *src.Overrides.Scrapers.Overrides["dmm"].Language)
	assert.Equal(t, "v", src.Overrides.Scrapers.Overrides["dmm"].Extra["nested_map"].(map[string]any)["k"])
	assert.Equal(t, "x", src.Overrides.Scrapers.Overrides["dmm"].Extra["nested_arr"].([]any)[0])
	assert.Equal(t, "h1", src.Overrides.Scrapers.Overrides["dmm"].Extra["hashes"].([]string)[0])
	assert.True(t, *src.Overrides.Scrapers.Overrides["dmm"].Extra["flag_ptr"].(*bool))
	assert.Equal(t, "a", src.Overrides.Scrapers.Overrides["dmm"].Extra["overrides"].(scraperconfig.ActressNameOverrides)["a"].SourceName)
	assert.Equal(t, "b", src.Overrides.Scrapers.Overrides["dmm"].Extra["raw_map"].(map[string]scraperconfig.ActressNameOverride)["b"].SourceName)
	assert.Equal(t, "dmm", src.Overrides.Metadata.Priority.Priority[0])
	assert.Equal(t, "dmm", src.Overrides.Metadata.Priority.Fields["title"][0])
	assert.True(t, *src.Overrides.Metadata.NFO.Enabled)
	assert.Equal(t, "Sample", (*src.Overrides.Metadata.IgnoreGenres)[0])
	assert.False(t, *src.Overrides.Metadata.Translation.Fields.Title)
	assert.False(t, *src.Overrides.Metadata.ActressDatabase.Enabled)
	assert.False(t, *src.Overrides.Metadata.GenreReplacement.Enabled)
	assert.True(t, *src.Overrides.Metadata.WordReplacement.Enabled)
	assert.True(t, *src.Overrides.Metadata.TagDatabase.Enabled)
	assert.Equal(t, 50, *src.Overrides.Matching.MinSizeMB)
	assert.Equal(t, "<ID> - <TITLE>", *src.Overrides.Output.FolderFormat)

	emptyDst := &Profile{}
	emptyDst.CopyDefaultsFrom(&Profile{})
	assert.Nil(t, emptyDst.Overrides.Scrapers)
	assert.Nil(t, emptyDst.Overrides.Metadata)
	assert.Nil(t, emptyDst.Overrides.Matching)
	assert.Nil(t, emptyDst.Overrides.Output)

	nilNestedDst := &Profile{}
	nilNestedDst.CopyDefaultsFrom(&Profile{Overrides: ProfileOverrides{Metadata: &MetadataOverride{}}})
	require.NotNil(t, nilNestedDst.Overrides.Metadata)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.NFO)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.Translation)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.ActressDatabase)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.GenreReplacement)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.WordReplacement)
	assert.Nil(t, nilNestedDst.Overrides.Metadata.TagDatabase)
}

func TestApplyProfile_FullOverridesAndIsolation(t *testing.T) {
	_, err := ApplyProfile(nil, &Profile{Slug: "s", Name: "S"})
	require.Error(t, err)

	base := config.DefaultConfig(nil, nil)
	base.Server.Port = 9999
	base.API.Security.MaxFilesPerScan = 555
	base.Database.DSN = "/custom/db.sqlite"
	base.Logging.Level = "debug"
	base.System.TempDir = "/custom/temp"
	base.Performance.MaxWorkers = 8
	base.MediaInfo.CLIEnabled = true
	base.UI.Language = "ja"
	base.WebUI.DefaultReviewView = "detail"
	base.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.internal:8080", Username: "u", Password: "p"}}}
	base.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true, Profile: "main"}
	base.Metadata.Translation.OpenAI.APIKey = "sk-secret"
	base.Metadata.Translation.OpenAICompatible.BaseURL = "http://localhost:11434/v1"
	base.Metadata.Translation.OpenAICompatible.Model = "qwen2.5"
	base.Metadata.Translation.OpenAICompatible.APIKey = "local-secret"
	base.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
		Enabled: false, Language: "en", BaseURL: "https://www.dmm.co.jp", APIKey: "dmm-secret",
		UserAgent: "CustomUA/1.0", Cookies: map[string]string{"age_check_done": "1"},
		Proxy: &models.ProxyConfig{Enabled: true, Profile: "main"}, DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "main"},
	}

	nilMerged, err := ApplyProfile(base, nil)
	require.NoError(t, err)
	assert.NotSame(t, base, nilMerged)
	assert.Equal(t, 9999, nilMerged.Server.Port)

	prof := &Profile{Slug: "full", Name: "Full", Overrides: fullTestOverrides()}
	prof.Overrides.Scrapers.Overrides["newscraper"] = &ScraperSettingsOverride{
		Language: ptr("en"),
		Extra:    map[string]any{"extra_placeholder_hashes": []string{"h1"}, "scrape_actress": nil, "respect_retry_after": nil},
	}
	merged, err := ApplyProfile(base, prof)
	require.NoError(t, err)

	assert.Equal(t, 9999, merged.Server.Port)
	assert.Equal(t, "sk-secret", merged.Metadata.Translation.OpenAI.APIKey)
	assert.Equal(t, "local-secret", merged.Metadata.Translation.OpenAICompatible.APIKey)

	dmm := merged.Scrapers.Overrides["dmm"]
	require.NotNil(t, dmm)
	assert.True(t, dmm.Enabled)
	assert.Equal(t, "ja", dmm.Language)
	assert.Equal(t, 25, dmm.Timeout)
	assert.Equal(t, 250, dmm.RateLimit)
	assert.Equal(t, 2, dmm.RetryCount)
	assert.Equal(t, 12, dmm.PlaceholderThresholdKB)
	assert.True(t, dmm.UseFlareSolverr && dmm.UseBrowser && dmm.ScrapeBonusScreens && dmm.FallbackOnly && dmm.ActressThumbFromDB)
	require.NotNil(t, dmm.ScrapeActress)
	assert.False(t, *dmm.ScrapeActress)
	require.NotNil(t, dmm.RespectRetryAfter)
	assert.True(t, *dmm.RespectRetryAfter)
	assert.Equal(t, []string{"hash-a", "hash-b"}, dmm.ExtraPlaceholderHashes)
	assert.Equal(t, "dmm-secret", dmm.APIKey)
	assert.Equal(t, "1", dmm.Cookies["age_check_done"])
	assert.Equal(t, scraperconfig.ActressNameOverrides{"abc123": {SourceName: "Alice Smith", FirstName: "Alice", LastName: "Smith"}}, merged.Scrapers.Overrides["javlibrary"].ActressNameOverrides)

	assert.Equal(t, []string{"dmm", "r18dev"}, merged.Scrapers.Priority)
	assert.Equal(t, "[<ID>] <TITLE>", merged.Metadata.NFO.Format.DisplayTitle)
	assert.Equal(t, "zh", merged.Metadata.Translation.TargetLanguage)
	assert.Equal(t, "auto_keep", merged.Metadata.ActressDatabase.CollisionPolicy)
	assert.Equal(t, 50, merged.Matching.MinSizeMB)
	assert.Equal(t, "alphabetical_desc", merged.Output.Template.ActressSortOrder)
	assert.Equal(t, "original", base.Output.Template.ActressSortOrder)
	assert.Equal(t, operationmode.OperationModeInPlace, merged.Output.Operation.OperationMode)
	assert.Equal(t, 45, merged.Output.Download.DownloadTimeout)
	assert.False(t, base.Scrapers.Overrides["dmm"].Enabled)
	assert.True(t, base.Output.Download.DownloadPoster)

	merged.Metadata.NFO.Extra.Tag[0] = "MUTATED"
	assert.Equal(t, "VR", (*prof.Overrides.Metadata.NFO.Tag)[0])
}

func TestApplyProfile_ErrorsAndToInt(t *testing.T) {
	base := config.DefaultConfig(nil, nil)
	_, err := ApplyProfile(base, &Profile{Overrides: ProfileOverrides{Output: &OutputOverride{OperationMode: ptr(operationmode.OperationMode("bogus"))}}})
	require.Error(t, err)
	_, err = ApplyProfile(base, &Profile{Overrides: ProfileOverrides{Output: &OutputOverride{ActressSortOrder: ptr("invalid")}}})
	require.ErrorContains(t, err, "output.actress_sort_order")

	_, err = ApplyProfile(base, &Profile{Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{
		Overrides: map[string]*ScraperSettingsOverride{"dmm": {Extra: map[string]any{"timeout": json.Number("15")}}},
	}}})
	require.NoError(t, err)

	for _, extra := range []map[string]any{
		{"api_key": "x"}, {"timeout": 1.5}, {"timeout": "15"}, {"timeout": json.Number("bad")},
		{"rate_limit": "bad"}, {"retry_count": "bad"}, {"placeholder_threshold": "bad"},
		{"use_flaresolverr": "yes"}, {"use_browser": "yes"}, {"scrape_bonus_screens": "yes"},
		{"fallback_only": "yes"}, {"actress_thumb_from_db": "yes"}, {"scrape_actress": "yes"},
		{"scrape_actress": (*bool)(nil)}, {"respect_retry_after": "yes"},
		{"extra_placeholder_hashes": []any{123}}, {"extra_placeholder_hashes": "not-slice"},
		{"actress_name_overrides": map[string]any{"a": "not-object"}},
		{"actress_name_overrides": map[string]any{"a": map[string]any{}}},
		{"actress_name_overrides": "not-map"},
	} {
		_, err := ApplyProfile(base, &Profile{Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{
			Overrides: map[string]*ScraperSettingsOverride{"dmm": {Extra: extra}},
		}}})
		require.Error(t, err, "extra=%v", extra)
	}

	nilDstBase := config.DefaultConfig(nil, nil)
	nilDstBase.Scrapers.Overrides = nil
	for _, tc := range []struct {
		base *config.Config
		ov   ProfileOverrides
	}{
		{base, ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{
			"javlibrary": {Extra: map[string]any{"actress_name_overrides": scraperconfig.ActressNameOverrides{"bob1": {SourceName: "Bob Lee", FirstName: "Bob", LastName: "Lee"}}}},
			"dmm":        nil,
			"fc2":        {Extra: map[string]any{"extra_placeholder_hashes": nil, "actress_name_overrides": nil, "unused": 1}},
		}}}},
		{nilDstBase, ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{
			"dmm":        {Enabled: ptr(true)},
			"javlibrary": {Extra: map[string]any{"actress_name_overrides": map[string]scraperconfig.ActressNameOverride{"a1": {SourceName: "A One", FirstName: "A", LastName: "One"}}}},
		}}}},
		{nilDstBase, ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{
			"javlibrary": {Extra: map[string]any{"actress_name_overrides": map[string]any{"b2": scraperconfig.ActressNameOverride{SourceName: "B Two", FirstName: "B", LastName: "Two"}}}},
		}}}},
		{base, ProfileOverrides{Scrapers: &ScrapersOverride{Priority: strSlicePtr("dmm")}}},
	} {
		out, err := ApplyProfile(tc.base, &Profile{Slug: "ok", Overrides: tc.ov})
		require.NoError(t, err)
		assert.NotNil(t, out)
	}

	for _, tc := range []struct {
		in      float64
		want    int
		wantErr bool
	}{
		{42, 42, false}, {-7, -7, false}, {float64(math.MinInt), math.MinInt, false},
		{1.5, 0, true}, {math.NaN(), 0, true}, {math.Inf(1), 0, true}, {math.Inf(-1), 0, true},
		{math.MaxFloat64, 0, true}, {-math.MaxFloat64, 0, true}, {math.Ldexp(1, 63), 0, true},
	} {
		got, err := toInt(tc.in)
		if tc.wantErr {
			assert.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		}
	}
}

func TestSerialization_JSONModelAndYAML(t *testing.T) {
	ov := fullTestOverrides()
	raw, err := json.Marshal(ov)
	require.NoError(t, err)
	var asMap map[string]any
	require.NoError(t, json.Unmarshal(raw, &asMap))
	assert.Contains(t, asMap, "file_matching")
	assert.NotContains(t, asMap, "matching")
	var decodedMeta config.MetadataConfig
	metaBytes, _ := json.Marshal(asMap["metadata"])
	require.NoError(t, json.Unmarshal(metaBytes, &decodedMeta))
	assert.True(t, decodedMeta.NFO.Feature.IncludeOriginalPath)
	assert.Equal(t, "[<ID>] <TITLE>", decodedMeta.NFO.Format.DisplayTitle)
	var decodedMatch config.MatchingConfig
	matchBytes, _ := json.Marshal(asMap["file_matching"])
	require.NoError(t, json.Unmarshal(matchBytes, &decodedMatch))
	assert.Equal(t, 50, decodedMatch.MinSizeMB)
	var decodedOut config.OutputConfig
	outBytes, _ := json.Marshal(asMap["output"])
	require.NoError(t, json.Unmarshal(outBytes, &decodedOut))
	assert.Equal(t, 45, decodedOut.Download.DownloadTimeout)

	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	plan := &applyplan.Plan{
		VideoCollisionPolicy: videocollision.Replace, Version: applyplan.Version1,
		VideoOperation: applyplan.VideoOperationLeaveInPlace, NFOOutput: applyplan.NFOOutputWrite,
		MediaPolicy: applyplan.MediaPolicyMissing,
		Merge:       &applyplan.MergePolicy{ScalarStrategy: applyplan.ScalarPreserveExisting, ArrayStrategy: applyplan.ArrayMerge, SourcePreset: applyplan.PresetConservative},
	}
	p := &Profile{
		ID: "prof-id", Slug: "vr-4k", Name: "VR 4K", Description: "VR workflow",
		SourceDir: "/in/vr", DestinationDir: "/out/vr", DefaultApplyPlan: plan,
		SelectedScrapers: []string{"r18dev", "dmm"}, Overrides: ov, Version: 3, CreatedAt: now, UpdatedAt: now,
	}
	m, err := EncodeModel(p)
	require.NoError(t, err)
	assert.Equal(t, `["r18dev","dmm"]`, m.SelectedScrapers)
	decoded, err := DecodeModel(m)
	require.NoError(t, err)
	assert.Equal(t, p.SelectedScrapers, decoded.SelectedScrapers)
	assert.Equal(t, p.DefaultApplyPlan, decoded.DefaultApplyPlan)
	assert.Equal(t, []string{"file_matching", "metadata", "output", "scrapers"}, OverriddenSections(decoded.Overrides))

	csvDec, err := DecodeModel(&models.Profile{ID: "csv", Slug: "csv", Name: "CSV", SelectedScrapers: "r18dev, dmm"})
	require.NoError(t, err)
	assert.Equal(t, []string{"r18dev", "dmm"}, csvDec.SelectedScrapers)

	_, err = EncodeModel(nil)
	assert.Error(t, err)
	_, err = DecodeModel(nil)
	assert.Error(t, err)
	_, err = EncodeModel(&Profile{DefaultApplyPlan: &applyplan.Plan{Version: 99}})
	assert.Error(t, err)
	_, err = EncodeModel(&Profile{Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {Extra: map[string]any{"bad": func() {}}}}}}})
	assert.Error(t, err)
	badPlan, invalidPlan := "{", `{"version":99,"video_operation":"organize","destination":"/x","nfo_output":"write","media_policy":"missing"}`
	for _, bad := range []*models.Profile{
		{DefaultApplyPlan: &badPlan}, {DefaultApplyPlan: &invalidPlan},
		{SelectedScrapers: "[bad"}, {Overrides: "{bad"},
	} {
		_, err = DecodeModel(bad)
		assert.Error(t, err)
	}

	ymlProf := &Profile{
		ID: "db-only-id", Slug: "anime", Name: "Anime", Description: "Anime profile",
		SourceDir: "/in/anime", DestinationDir: "/out/anime",
		DefaultApplyPlan: applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""),
		SelectedScrapers: []string{"javdb"},
		Overrides: ProfileOverrides{
			Metadata: &MetadataOverride{NFO: &NFOOverride{IncludeOriginalPath: ptr(true)}},
			Output:   &OutputOverride{FolderFormat: ptr("<ID>")},
		},
		Version: 9, CreatedAt: now, UpdatedAt: now,
	}
	yml, err := MarshalYAML(ymlProf)
	require.NoError(t, err)
	assert.NotContains(t, string(yml), "db-only-id")
	assert.Contains(t, string(yml), "include_originalpath: true")
	restored, err := UnmarshalYAML(yml)
	require.NoError(t, err)
	assert.Empty(t, restored.ID)
	assert.Equal(t, "anime", restored.Slug)
	assert.True(t, *restored.Overrides.Metadata.NFO.IncludeOriginalPath)
	assert.Equal(t, "<ID>", *restored.Overrides.Output.FolderFormat)

	minYAML, err := MarshalYAML(&Profile{Slug: "minimal", Name: "Minimal"})
	require.NoError(t, err)
	assert.NotContains(t, string(minYAML), "overrides:")
	_, err = MarshalYAML(nil)
	assert.Error(t, err)
	for _, bad := range []string{"", "null\n", "slug: ok\nserver:\n  port: 8080\n", "slug: ok\nname: Bad\ndefault_apply_plan:\n  version: 2\n  video_operation: organize\n"} {
		_, err = UnmarshalYAML([]byte(bad))
		assert.Error(t, err)
	}
}

type stubProfileRepo struct {
	database.ProfileRepositoryInterface
	findBySlugFn func(context.Context, string) (*models.Profile, error)
	createFn     func(context.Context, *models.Profile) error
	updateFn     func(context.Context, *models.Profile) error
}

func (s *stubProfileRepo) FindBySlug(ctx context.Context, slug string) (*models.Profile, error) {
	if s.findBySlugFn != nil {
		return s.findBySlugFn(ctx, slug)
	}
	return nil, database.ErrNotFound
}
func (s *stubProfileRepo) Create(ctx context.Context, p *models.Profile) error {
	if s.createFn != nil {
		return s.createFn(ctx, p)
	}
	return nil
}
func (s *stubProfileRepo) Update(ctx context.Context, p *models.Profile) error {
	if s.updateFn != nil {
		return s.updateFn(ctx, p)
	}
	return nil
}

func TestLifecycleHelpersAndCreateUpdate(t *testing.T) {
	inner := errors.New("bad value")
	valErr := &ValidationError{Err: inner}
	assert.Equal(t, "bad value", valErr.Error())
	assert.ErrorIs(t, valErr, inner)

	slugErr := &SlugConflictError{Slug: "anime-4k"}
	assert.Equal(t, `profile slug "anime-4k" already exists`, slugErr.Error())
	assert.True(t, errors.Is(slugErr, ErrSlugConflict) && !errors.Is(slugErr, inner))

	src := &Profile{
		Description: "4K library", SourceDir: "/in", DestinationDir: "/out",
		DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize},
		SelectedScrapers: []string{"r18dev", "dmm"},
	}
	p := &Profile{Name: "  Anime 4K  "}
	p.CopyDefaultsFrom(nil)
	p.CopyDefaultsFrom(src)
	PrepareNew(p)
	assert.True(t, p.ID != "" && p.Version == 1 && p.Name == "Anime 4K" && p.Slug == "anime-4k")
	assert.NotSame(t, src.DefaultApplyPlan, p.DefaultApplyPlan)
	p.SelectedScrapers[0] = "changed"
	assert.Equal(t, "r18dev", src.SelectedScrapers[0])

	var ve *ValidationError
	_, err := PrepareForSave(&Profile{}, nil)
	require.ErrorAs(t, err, &ve)

	called := false
	model, err := PrepareForSave(&Profile{
		ID: "p1", Name: "Alpha", Slug: "alpha",
		DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize, Destination: "/movies"},
	}, func(got *Profile) error {
		called = true
		assert.Equal(t, applyplan.MediaPolicyMissing, got.DefaultApplyPlan.MediaPolicy)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, called && model.Slug == "alpha")

	effErr := errors.New("effective invalid")
	_, err = PrepareForSave(&Profile{ID: "p1", Name: "Alpha", Slug: "alpha"}, func(*Profile) error { return effErr })
	require.ErrorAs(t, err, &ve)
	require.ErrorIs(t, err, effErr)

	_, err = PrepareForSave(&Profile{
		ID: "p1", Name: "Alpha", Slug: "alpha",
		Overrides: ProfileOverrides{Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {Extra: map[string]any{"bad": func() {}}}}}},
	}, nil)
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "marshal profile overrides")

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	created := now.Add(-time.Hour)
	dbErr := errors.New("db failure")
	valid := func() *Profile { return &Profile{ID: "p1", Name: "Alpha", Slug: "alpha"} }

	require.ErrorAs(t, Create(ctx, &stubProfileRepo{}, &Profile{}, nil), &ve)
	require.ErrorAs(t, Update(ctx, &stubProfileRepo{}, &Profile{}, nil), &ve)

	for _, tc := range []struct {
		name    string
		repo    *stubProfileRepo
		wantErr error
		wantMsg string
	}{
		{"find_err", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr }}, dbErr, "failed to check existing profile slug"},
		{"existing_conflict", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) {
			return &models.Profile{ID: "other", Slug: "alpha"}, nil
		}}, ErrSlugConflict, ""},
		{"dup_key_race", &stubProfileRepo{createFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey }}, ErrSlugConflict, ""},
		{"generic_err", &stubProfileRepo{createFn: func(context.Context, *models.Profile) error { return dbErr }}, dbErr, "failed to save profile"},
	} {
		err := Create(ctx, tc.repo, valid(), nil)
		require.ErrorIs(t, err, tc.wantErr, tc.name)
		if tc.wantMsg != "" {
			assert.Contains(t, err.Error(), tc.wantMsg, tc.name)
		}
	}

	p = valid()
	require.NoError(t, Create(ctx, &stubProfileRepo{createFn: func(_ context.Context, m *models.Profile) error {
		m.Version, m.CreatedAt, m.UpdatedAt = 1, now, now
		return nil
	}}, p, nil))
	assert.True(t, p.Version == 1 && p.CreatedAt.Equal(now))

	ownSlug := func(context.Context, string) (*models.Profile, error) {
		return &models.Profile{ID: "p1", Slug: "alpha"}, nil
	}
	for _, tc := range []struct {
		name    string
		repo    *stubProfileRepo
		wantErr error
	}{
		{"find_err", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) { return nil, dbErr }}, dbErr},
		{"other_owner", &stubProfileRepo{findBySlugFn: func(context.Context, string) (*models.Profile, error) {
			return &models.Profile{ID: "other", Slug: "alpha"}, nil
		}}, ErrSlugConflict},
		{"dup_key_race", &stubProfileRepo{findBySlugFn: ownSlug, updateFn: func(context.Context, *models.Profile) error { return database.ErrDuplicateKey }}, ErrSlugConflict},
		{"generic_err", &stubProfileRepo{updateFn: func(context.Context, *models.Profile) error { return dbErr }}, dbErr},
	} {
		require.ErrorIs(t, Update(ctx, tc.repo, valid(), nil), tc.wantErr, tc.name)
	}

	p = valid()
	require.NoError(t, Update(ctx, &stubProfileRepo{
		findBySlugFn: ownSlug,
		updateFn: func(_ context.Context, m *models.Profile) error {
			m.Version, m.CreatedAt, m.UpdatedAt = 2, created, now
			return nil
		},
	}, p, nil))
	assert.True(t, p.Version == 2 && p.CreatedAt.Equal(created) && p.UpdatedAt.Equal(now))
}
