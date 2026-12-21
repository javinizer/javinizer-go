package profile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func TestResolveSelectedScrapers(t *testing.T) {
	p := &Profile{SelectedScrapers: []string{"dmm", "r18dev"}}
	inherited := p.ResolveSelectedScrapers(nil)
	require.Equal(t, []string{"dmm", "r18dev"}, inherited)
	inherited[0] = "changed"
	assert.Equal(t, "dmm", p.SelectedScrapers[0])
	assert.Equal(t, []string{}, p.ResolveSelectedScrapers([]string{}))

	requested := []string{"javdb"}
	selected := p.ResolveSelectedScrapers(requested)
	require.Equal(t, requested, selected)
	selected[0] = "changed"
	assert.Equal(t, "javdb", requested[0])
	assert.Nil(t, (*Profile)(nil).ResolveSelectedScrapers(nil))
}

func boolPtr(v bool) *bool              { return &v }
func intPtr(v int) *int                 { return &v }
func strPtr(v string) *string           { return &v }
func strSlicePtr(v ...string) *[]string { s := append([]string{}, v...); return &s }
func opModePtr(v operationmode.OperationMode) *operationmode.OperationMode {
	return &v
}
func unknownActressModePtr(v models.UnknownActressMode) *models.UnknownActressMode {
	return &v
}

func fullTestOverrides() ProfileOverrides {
	return ProfileOverrides{
		Scrapers: &ScrapersOverride{
			Priority:      strSlicePtr("dmm", "r18dev"),
			ScrapeActress: boolPtr(false),
			Overrides: map[string]*ScraperSettingsOverride{
				"dmm": {
					Enabled:  boolPtr(true),
					Language: strPtr("ja"),
					Extra: map[string]any{
						"timeout":                  25,
						"rate_limit":               int64(250),
						"retry_count":              uint(2),
						"placeholder_threshold":    float64(12),
						"use_flaresolverr":         true,
						"use_browser":              true,
						"scrape_bonus_screens":     true,
						"fallback_only":            true,
						"actress_thumb_from_db":    true,
						"scrape_actress":           boolPtr(false),
						"respect_retry_after":      true,
						"extra_placeholder_hashes": []any{"hash-a", "hash-b"},
					},
				},
				"javlibrary": {
					Extra: map[string]any{
						"actress_name_overrides": map[string]any{
							"abc123": map[string]any{
								"source_name": "Alice Smith",
								"first_name":  "Alice",
								"last_name":   "Smith",
							},
						},
					},
				},
			},
		},
		Metadata: &MetadataOverride{
			Priority: &config.PriorityConfig{
				Priority: []string{"dmm"},
				Fields: map[string][]string{
					"title": {"dmm", "r18dev"},
				},
			},
			NFO: &NFOOverride{
				Enabled:              boolPtr(true),
				PerFile:              boolPtr(true),
				IncludeFanart:        boolPtr(false),
				IncludeTrailer:       boolPtr(false),
				IncludeStreamDetails: boolPtr(true),
				IncludeOriginalPath:  boolPtr(true),
				ActressAsTag:         boolPtr(true),
				AddGenericRole:       boolPtr(true),
				AltNameRole:          boolPtr(true),
				UseCreditedName:      boolPtr(true),
				IncludeActressImages: boolPtr(false),
				DisplayTitle:         strPtr("[<ID>] <TITLE>"),
				FilenameTemplate:     strPtr("<ID>.custom.nfo"),
				FirstNameOrder:       boolPtr(false),
				ActressLanguageJA:    boolPtr(true),
				RatingSource:         strPtr("dmm"),
				Tagline:              strPtr("Custom Tagline"),
				UnknownActressMode:   unknownActressModePtr(models.UnknownActressModeFallback),
				UnknownActressText:   strPtr("Anon"),
				Tag:                  strSlicePtr("VR", "4K"),
				Credits:              strSlicePtr("StudioX"),
			},
			IgnoreGenres:   strSlicePtr("Sample"),
			RequiredFields: strSlicePtr("title", "id"),
			Translation: &TranslationOverride{
				Enabled:                 boolPtr(true),
				Provider:                strPtr("openai-compatible"),
				SourceLanguage:          strPtr("ja"),
				TargetLanguage:          strPtr("zh"),
				ApplyToPrimary:          boolPtr(false),
				OverwriteExistingTarget: boolPtr(false),
				Fields: &TranslationFieldsOverride{
					Title:         boolPtr(false),
					OriginalTitle: boolPtr(true),
					Description:   boolPtr(false),
					Director:      boolPtr(false),
					Maker:         boolPtr(false),
					Label:         boolPtr(false),
					Series:        boolPtr(false),
					Genres:        boolPtr(false),
					Actresses:     boolPtr(false),
				},
			},
			ActressDatabase: &ActressDatabaseOverride{
				Enabled:         boolPtr(false),
				AutoAdd:         boolPtr(false),
				ConvertAlias:    boolPtr(true),
				CollisionPolicy: strPtr("auto_keep"),
			},
			GenreReplacement: &GenreReplacementOverride{
				Enabled: boolPtr(false),
				AutoAdd: boolPtr(false),
			},
			WordReplacement: &WordReplacementOverride{
				Enabled: boolPtr(true),
			},
			TagDatabase: &TagDatabaseOverride{
				Enabled: boolPtr(true),
			},
		},
		Matching: &MatchingOverride{
			Extensions:      strSlicePtr(".mp4", ".ts"),
			MinSizeMB:       intPtr(50),
			ExcludePatterns: strSlicePtr("*sample*"),
			RegexEnabled:    boolPtr(true),
			RegexPattern:    strPtr(`([A-Z]+-\d+)`),
		},
		Output: &OutputOverride{
			FolderFormat:            strPtr("<ID> - <TITLE>"),
			FileFormat:              strPtr("<ID>"),
			SubfolderFormat:         strSlicePtr("<STUDIO>", "<ID>"),
			ActressDelimiter:        strPtr(" / "),
			ActressSortOrder:        strPtr("alphabetical_desc"),
			MaxTitleLength:          intPtr(80),
			MaxPathLength:           intPtr(200),
			FirstNameOrder:          boolPtr(true),
			ActressLanguageJA:       boolPtr(true),
			OperationMode:           opModePtr(operationmode.OperationModeInPlace),
			RenameFile:              boolPtr(false),
			AllowRevert:             boolPtr(true),
			GroupActress:            boolPtr(true),
			GroupActressMin:         intPtr(3),
			GroupActressName:        strPtr("@GroupCustom"),
			GroupUnknownActressName: strPtr("@UnknownCustom"),
			MoveSubtitles:           boolPtr(true),
			MoveFiles:               boolPtr(true),
			SubtitleExtensions:      strSlicePtr(".srt"),
			PosterFallbackMode:      strPtr("fit"),
			PosterFormat:            strPtr("poster.jpg"),
			MaxPosterHeight:         intPtr(1080),
			FanartFormat:            strPtr("fanart.jpg"),
			TrailerFormat:           strPtr("trailer.mp4"),
			ScreenshotFormat:        strPtr("shot<INDEX>.jpg"),
			ScreenshotFolder:        strPtr("shots"),
			ScreenshotPadding:       intPtr(2),
			ActressFolder:           strPtr(".cast"),
			ActressFormat:           strPtr("<ACTORNAME>.png"),
			DownloadCover:           boolPtr(false),
			DownloadPoster:          boolPtr(false),
			DownloadExtrafanart:     boolPtr(false),
			DownloadTrailer:         boolPtr(false),
			DownloadActress:         boolPtr(false),
			DownloadTimeout:         intPtr(45),
		},
	}
}

func TestNormalizeSlug(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"Anime 4K!", "anime-4k"},
		{"  my_custom__profile ", "my-custom-profile"},
		{"---VR/Movies: 2026---", "vr-movies-2026"},
		{"A & B + C", "a-b-c"},
		{"default", ""},
		{"  DEFAULT  ", ""},
		{"--default--", ""},
		{"___", ""},
		{"", ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, NormalizeSlug(tc.input), "input=%q", tc.input)
	}
}

func TestValidate(t *testing.T) {
	validPlan := applyplan.Default(applyplan.VideoOperationOrganize, "/library/vr")
	validProfile := &Profile{
		ID:               "id-1",
		Slug:             "vr-collection",
		Name:             "VR Collection",
		DefaultApplyPlan: validPlan,
		Overrides:        fullTestOverrides(),
	}
	require.NoError(t, Validate(validProfile))

	assert.Error(t, Validate(nil))
	assert.Error(t, Validate(&Profile{Slug: "valid", Name: "   "}))
	assert.Error(t, Validate(&Profile{Slug: "", Name: "Valid"}))
	assert.Error(t, Validate(&Profile{Slug: "default", Name: "Default"}))
	assert.Error(t, Validate(&Profile{Slug: "Default", Name: "Default"}))
	assert.Error(t, Validate(&Profile{Slug: "Invalid_Slug", Name: "Valid"}))
	assert.Error(t, Validate(&Profile{
		Slug:             "bad-plan",
		Name:             "Bad Plan",
		DefaultApplyPlan: &applyplan.Plan{Version: 1, VideoOperation: applyplan.VideoOperationOrganize},
	}))

	for _, key := range []string{"proxy", "download_proxy", "api_key", "base_url", "user_agent", "cookies", "API_KEY"} {
		err := Validate(&Profile{
			Slug: "bad-extra",
			Name: "Bad Extra",
			Overrides: ProfileOverrides{
				Scrapers: &ScrapersOverride{
					Overrides: map[string]*ScraperSettingsOverride{
						"nil": nil,
						"dmm": {Extra: map[string]any{key: "secret"}},
					},
				},
			},
		})
		require.Error(t, err, "expected forbidden key %q to fail validation", key)
	}
}

func TestOverriddenSections(t *testing.T) {
	assert.Empty(t, OverriddenSections(ProfileOverrides{}))
	assert.Empty(t, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{
			Translation: &TranslationOverride{},
		},
	}))
	assert.Empty(t, OverriddenSections(ProfileOverrides{
		Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {}}},
		Metadata: &MetadataOverride{
			Priority:         &config.PriorityConfig{},
			NFO:              &NFOOverride{},
			Translation:      &TranslationOverride{Fields: &TranslationFieldsOverride{}},
			ActressDatabase:  &ActressDatabaseOverride{},
			GenreReplacement: &GenreReplacementOverride{},
			WordReplacement:  &WordReplacementOverride{},
			TagDatabase:      &TagDatabaseOverride{},
		},
		Matching: &MatchingOverride{},
		Output:   &OutputOverride{},
	}))

	assert.Equal(t,
		[]string{"file_matching", "metadata", "output", "scrapers"},
		OverriddenSections(fullTestOverrides()),
	)

	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{TagDatabase: &TagDatabaseOverride{Enabled: boolPtr(true)}},
	}))
	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{WordReplacement: &WordReplacementOverride{Enabled: boolPtr(true)}},
	}))
	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{GenreReplacement: &GenreReplacementOverride{AutoAdd: boolPtr(false)}},
	}))
	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{ActressDatabase: &ActressDatabaseOverride{ConvertAlias: boolPtr(true)}},
	}))
	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{Translation: &TranslationOverride{Fields: &TranslationFieldsOverride{Title: boolPtr(false)}}},
	}))
	assert.Equal(t, []string{"metadata"}, OverriddenSections(ProfileOverrides{
		Metadata: &MetadataOverride{NFO: &NFOOverride{IncludeOriginalPath: boolPtr(true)}},
	}))
	assert.Equal(t, []string{"scrapers"}, OverriddenSections(ProfileOverrides{
		Scrapers: &ScrapersOverride{Overrides: map[string]*ScraperSettingsOverride{"dmm": {Language: strPtr("ja")}}},
	}))
}

func TestCloneProfileOverrides_PointerAndSliceSemantics(t *testing.T) {
	assert.Nil(t, clonePtr[bool](nil))

	var nilSlice []string
	emptySlice := []string{}
	populated := []string{"a", "b"}
	src := ProfileOverrides{
		Matching: &MatchingOverride{
			Extensions:      &nilSlice,
			ExcludePatterns: &emptySlice,
		},
		Metadata: &MetadataOverride{
			NFO: &NFOOverride{
				Tag: &populated,
			},
			Translation: &TranslationOverride{
				Fields: &TranslationFieldsOverride{},
			},
		},
	}

	cp := cloneProfileOverrides(src)
	require.NotNil(t, cp.Matching)
	require.NotNil(t, cp.Matching.Extensions)
	assert.Nil(t, *cp.Matching.Extensions)
	assert.NotSame(t, src.Matching.Extensions, cp.Matching.Extensions)
	require.NotNil(t, cp.Matching.ExcludePatterns)
	assert.NotNil(t, *cp.Matching.ExcludePatterns)
	assert.Empty(t, *cp.Matching.ExcludePatterns)
	assert.NotSame(t, src.Matching.ExcludePatterns, cp.Matching.ExcludePatterns)

	require.NotNil(t, cp.Metadata.NFO.Tag)
	assert.Equal(t, []string{"a", "b"}, *cp.Metadata.NFO.Tag)
	(*cp.Metadata.NFO.Tag)[0] = "z"
	assert.Equal(t, []string{"a", "b"}, *src.Metadata.NFO.Tag)

	require.NotNil(t, cp.Metadata.Translation.Fields)
	assert.NotSame(t, src.Metadata.Translation.Fields, cp.Metadata.Translation.Fields)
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
	base.Scrapers.Proxy = models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles:       map[string]models.ProxyProfile{"main": {URL: "http://proxy.internal:8080", Username: "u", Password: "p"}},
	}
	base.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true, Profile: "main"}
	base.Metadata.Translation.OpenAI.APIKey = "sk-secret"
	base.Metadata.Translation.OpenAICompatible.BaseURL = "http://localhost:11434/v1"
	base.Metadata.Translation.OpenAICompatible.Model = "qwen2.5"
	base.Metadata.Translation.OpenAICompatible.APIKey = "local-secret"
	base.Scrapers.Overrides["dmm"] = &models.ScraperSettings{
		Enabled:       false,
		Language:      "en",
		BaseURL:       "https://www.dmm.co.jp",
		APIKey:        "dmm-secret",
		UserAgent:     "CustomUA/1.0",
		Cookies:       map[string]string{"age_check_done": "1"},
		Proxy:         &models.ProxyConfig{Enabled: true, Profile: "main"},
		DownloadProxy: &models.ProxyConfig{Enabled: true, Profile: "main"},
	}

	nilMerged, err := ApplyProfile(base, nil)
	require.NoError(t, err)
	assert.NotSame(t, base, nilMerged)
	assert.Equal(t, 9999, nilMerged.Server.Port)

	prof := &Profile{
		Slug:      "full",
		Name:      "Full Profile",
		Overrides: fullTestOverrides(),
	}
	prof.Overrides.Scrapers.Overrides["newscraper"] = &ScraperSettingsOverride{
		Language: strPtr("en"),
		Extra: map[string]any{
			"extra_placeholder_hashes": []string{"h1"},
			"scrape_actress":           nil,
			"respect_retry_after":      nil,
		},
	}

	merged, err := ApplyProfile(base, prof)
	require.NoError(t, err)

	assert.Equal(t, 9999, merged.Server.Port)
	assert.Equal(t, 555, merged.API.Security.MaxFilesPerScan)
	assert.Equal(t, "/custom/db.sqlite", merged.Database.DSN)
	assert.Equal(t, "debug", merged.Logging.Level)
	assert.Equal(t, "/custom/temp", merged.System.TempDir)
	assert.Equal(t, 8, merged.Performance.MaxWorkers)
	assert.True(t, merged.MediaInfo.CLIEnabled)
	assert.Equal(t, "ja", merged.UI.Language)
	assert.Equal(t, "detail", merged.WebUI.DefaultReviewView)
	assert.Equal(t, "sk-secret", merged.Metadata.Translation.OpenAI.APIKey)
	assert.Equal(t, "local-secret", merged.Metadata.Translation.OpenAICompatible.APIKey)
	assert.Equal(t, "qwen2.5", merged.Metadata.Translation.OpenAICompatible.Model)
	assert.Equal(t, "main", merged.Output.Download.DownloadProxy.Profile)

	dmm := merged.Scrapers.Overrides["dmm"]
	require.NotNil(t, dmm)
	assert.True(t, dmm.Enabled)
	assert.Equal(t, "ja", dmm.Language)
	assert.Equal(t, 25, dmm.Timeout)
	assert.Equal(t, 250, dmm.RateLimit)
	assert.Equal(t, 2, dmm.RetryCount)
	assert.Equal(t, 12, dmm.PlaceholderThresholdKB)
	assert.True(t, dmm.UseFlareSolverr)
	assert.True(t, dmm.UseBrowser)
	assert.True(t, dmm.ScrapeBonusScreens)
	assert.True(t, dmm.FallbackOnly)
	assert.True(t, dmm.ActressThumbFromDB)
	require.NotNil(t, dmm.ScrapeActress)
	assert.False(t, *dmm.ScrapeActress)
	require.NotNil(t, dmm.RespectRetryAfter)
	assert.True(t, *dmm.RespectRetryAfter)
	assert.Equal(t, []string{"hash-a", "hash-b"}, dmm.ExtraPlaceholderHashes)
	javlib := merged.Scrapers.Overrides["javlibrary"]
	require.NotNil(t, javlib)
	assert.Equal(t, scraperconfig.ActressNameOverrides{
		"abc123": {SourceName: "Alice Smith", FirstName: "Alice", LastName: "Smith"},
	}, javlib.ActressNameOverrides)
	assert.Equal(t, "https://www.dmm.co.jp", dmm.BaseURL)
	assert.Equal(t, "dmm-secret", dmm.APIKey)
	assert.Equal(t, "CustomUA/1.0", dmm.UserAgent)
	assert.Equal(t, "1", dmm.Cookies["age_check_done"])
	require.NotNil(t, dmm.Proxy)
	assert.Equal(t, "main", dmm.Proxy.Profile)
	require.NotNil(t, dmm.DownloadProxy)
	assert.Equal(t, "main", dmm.DownloadProxy.Profile)

	assert.Equal(t, []string{"dmm", "r18dev"}, merged.Scrapers.Priority)
	assert.False(t, merged.Scrapers.ScrapeActress)
	assert.Equal(t, []string{"dmm"}, merged.Metadata.Priority.Priority)
	assert.Equal(t, []string{"dmm", "r18dev"}, merged.Metadata.Priority.Fields["title"])
	assert.True(t, merged.Metadata.NFO.Feature.PerFile)
	assert.True(t, merged.Metadata.NFO.Feature.IncludeOriginalPath)
	assert.True(t, merged.Metadata.NFO.Feature.UseCreditedName)
	assert.Equal(t, "[<ID>] <TITLE>", merged.Metadata.NFO.Format.DisplayTitle)
	assert.Equal(t, models.UnknownActressModeFallback, merged.Metadata.NFO.Format.UnknownActressMode)
	assert.Equal(t, []string{"VR", "4K"}, merged.Metadata.NFO.Extra.Tag)
	assert.Equal(t, []string{"StudioX"}, merged.Metadata.NFO.Extra.Credits)
	assert.Equal(t, []string{"Sample"}, merged.Metadata.IgnoreGenres)
	assert.Equal(t, []string{"title", "id"}, merged.Metadata.RequiredFields)
	assert.True(t, merged.Metadata.Translation.Enabled)
	assert.Equal(t, "openai-compatible", merged.Metadata.Translation.Provider)
	assert.Equal(t, "zh", merged.Metadata.Translation.TargetLanguage)
	assert.False(t, merged.Metadata.Translation.Fields.Title)
	assert.True(t, merged.Metadata.Translation.Fields.OriginalTitle)
	assert.False(t, merged.Metadata.ActressDatabase.Enabled)
	assert.True(t, merged.Metadata.ActressDatabase.ConvertAlias)
	assert.Equal(t, "auto_keep", merged.Metadata.ActressDatabase.CollisionPolicy)
	assert.False(t, merged.Metadata.GenreReplacement.Enabled)
	assert.True(t, merged.Metadata.WordReplacement.Enabled)
	assert.True(t, merged.Metadata.TagDatabase.Enabled)
	assert.Equal(t, []string{".mp4", ".ts"}, merged.Matching.Extensions)
	assert.Equal(t, 50, merged.Matching.MinSizeMB)
	assert.Equal(t, []string{"*sample*"}, merged.Matching.ExcludePatterns)
	assert.True(t, merged.Matching.RegexEnabled)
	assert.Equal(t, "<ID> - <TITLE>", merged.Output.Template.FolderFormat)
	assert.Equal(t, "alphabetical_desc", merged.Output.Template.ActressSortOrder)
	assert.Equal(t, "original", base.Output.Template.ActressSortOrder)
	assert.Equal(t, operationmode.OperationModeInPlace, merged.Output.Operation.OperationMode)
	assert.False(t, merged.Output.Operation.RenameFile)
	assert.True(t, merged.Output.Operation.AllowRevert)
	assert.Equal(t, "fit", merged.Output.MediaFormat.PosterFallbackMode)
	assert.Equal(t, 1080, merged.Output.MediaFormat.MaxPosterHeight)
	assert.False(t, merged.Output.Download.DownloadPoster)
	assert.Equal(t, 45, merged.Output.Download.DownloadTimeout)

	assert.False(t, base.Scrapers.Overrides["dmm"].Enabled)
	assert.Equal(t, "en", base.Scrapers.Overrides["dmm"].Language)
	assert.True(t, base.Output.Operation.RenameFile)
	assert.True(t, base.Output.Download.DownloadPoster)

	merged.Metadata.NFO.Extra.Tag[0] = "MUTATED"
	assert.Equal(t, "VR", (*prof.Overrides.Metadata.NFO.Tag)[0])
}

func TestApplyProfile_ValidationAndExtraErrors(t *testing.T) {
	base := config.DefaultConfig(nil, nil)

	_, err := ApplyProfile(base, &Profile{
		Slug: "bad-mode",
		Overrides: ProfileOverrides{
			Output: &OutputOverride{OperationMode: opModePtr(operationmode.OperationMode("bogus"))},
		},
	})
	require.Error(t, err)

	_, err = ApplyProfile(base, &Profile{
		Overrides: ProfileOverrides{Output: &OutputOverride{ActressSortOrder: strPtr("invalid")}},
	})
	require.ErrorContains(t, err, "output.actress_sort_order")

	_, err = ApplyProfile(base, &Profile{
		Slug: "bad-json-num",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"dmm": {Extra: map[string]any{"timeout": json.Number("15")}},
				},
			},
		},
	})
	require.NoError(t, err)

	badExtras := []map[string]any{
		{"api_key": "x"},
		{"timeout": 1.5},
		{"timeout": "15"},
		{"timeout": json.Number("bad")},
		{"rate_limit": "bad"},
		{"retry_count": "bad"},
		{"placeholder_threshold": "bad"},
		{"use_flaresolverr": "yes"},
		{"use_browser": "yes"},
		{"scrape_bonus_screens": "yes"},
		{"fallback_only": "yes"},
		{"actress_thumb_from_db": "yes"},
		{"scrape_actress": "yes"},
		{"scrape_actress": (*bool)(nil)},
		{"respect_retry_after": "yes"},
		{"extra_placeholder_hashes": []any{123}},
		{"extra_placeholder_hashes": "not-slice"},
		{"actress_name_overrides": map[string]any{"a": "not-object"}},
		{"actress_name_overrides": map[string]any{"a": map[string]any{}}},
		{"actress_name_overrides": "not-map"},
	}
	for _, extra := range badExtras {
		_, err := ApplyProfile(base, &Profile{
			Slug: "bad-extra",
			Overrides: ProfileOverrides{
				Scrapers: &ScrapersOverride{
					Overrides: map[string]*ScraperSettingsOverride{
						"dmm": {Extra: extra},
					},
				},
			},
		})
		require.Error(t, err, "extra=%v", extra)
	}

	directANO, err := ApplyProfile(base, &Profile{
		Slug: "javlib-direct",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"javlibrary": {
						Extra: map[string]any{
							"actress_name_overrides": scraperconfig.ActressNameOverrides{
								"bob1": {SourceName: "Bob Lee", FirstName: "Bob", LastName: "Lee"},
							},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, scraperconfig.ActressNameOverrides{
		"bob1": {SourceName: "Bob Lee", FirstName: "Bob", LastName: "Lee"},
	}, directANO.Scrapers.Overrides["javlibrary"].ActressNameOverrides)

	out, err := ApplyProfile(base, &Profile{
		Slug: "nil-scraper",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"dmm": nil,
					"fc2": {
						Extra: map[string]any{
							"extra_placeholder_hashes":      nil,
							"actress_name_overrides":        nil,
							"actress_name_overrides_unused": 1,
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.NotNil(t, out)

	nilDstBase := config.DefaultConfig(nil, nil)
	nilDstBase.Scrapers.Overrides = nil
	outNilDst, err := ApplyProfile(nilDstBase, &Profile{
		Slug: "nil-dst-overrides",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"dmm": {Enabled: boolPtr(true)},
					"javlibrary": {
						Extra: map[string]any{
							"actress_name_overrides": map[string]scraperconfig.ActressNameOverride{
								"a1": {SourceName: "A One", FirstName: "A", LastName: "One"},
							},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.True(t, outNilDst.Scrapers.Overrides["dmm"].Enabled)
	assert.Equal(t, scraperconfig.ActressNameOverride{SourceName: "A One", FirstName: "A", LastName: "One"}, outNilDst.Scrapers.Overrides["javlibrary"].ActressNameOverrides["a1"])

	outTypedANO, err := ApplyProfile(nilDstBase, &Profile{
		Slug: "typed-ano",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"javlibrary": {
						Extra: map[string]any{
							"actress_name_overrides": map[string]any{
								"b2": scraperconfig.ActressNameOverride{SourceName: "B Two", FirstName: "B", LastName: "Two"},
							},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, scraperconfig.ActressNameOverride{SourceName: "B Two", FirstName: "B", LastName: "Two"}, outTypedANO.Scrapers.Overrides["javlibrary"].ActressNameOverrides["b2"])

	outNoScraperMap, err := ApplyProfile(base, &Profile{
		Slug: "no-scraper-map",
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{Priority: strSlicePtr("dmm")},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"dmm"}, outNoScraperMap.Scrapers.Priority)
}

func TestProfileOverrides_JSONTagsMatchConfigContract(t *testing.T) {
	ov := fullTestOverrides()
	raw, err := json.Marshal(ov)
	require.NoError(t, err)

	var asMap map[string]any
	require.NoError(t, json.Unmarshal(raw, &asMap))
	assert.Contains(t, asMap, "file_matching")
	assert.NotContains(t, asMap, "matching")

	metaMap := asMap["metadata"].(map[string]any)
	nfoMap := metaMap["nfo"].(map[string]any)
	assert.Contains(t, nfoMap, "include_originalpath")
	assert.Contains(t, nfoMap, "use_credited_name")

	var decodedMeta config.MetadataConfig
	metaBytes, err := json.Marshal(asMap["metadata"])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(metaBytes, &decodedMeta))
	assert.Equal(t, []string{"dmm", "r18dev"}, decodedMeta.Priority.Fields["title"])
	assert.True(t, decodedMeta.NFO.Feature.IncludeOriginalPath)
	assert.Equal(t, "[<ID>] <TITLE>", decodedMeta.NFO.Format.DisplayTitle)
	assert.Equal(t, []string{"VR", "4K"}, decodedMeta.NFO.Extra.Tag)

	var decodedMatching config.MatchingConfig
	matchBytes, err := json.Marshal(asMap["file_matching"])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(matchBytes, &decodedMatching))
	assert.Equal(t, 50, decodedMatching.MinSizeMB)

	var decodedOutput config.OutputConfig
	outBytes, err := json.Marshal(asMap["output"])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(outBytes, &decodedOutput))
	assert.Equal(t, "<ID> - <TITLE>", decodedOutput.Template.FolderFormat)
	assert.Equal(t, operationmode.OperationModeInPlace, decodedOutput.Operation.OperationMode)
	assert.Equal(t, "fit", decodedOutput.MediaFormat.PosterFallbackMode)
	assert.Equal(t, 45, decodedOutput.Download.DownloadTimeout)
}

func TestEncodeDecodeModel(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	plan := &applyplan.Plan{
		VideoCollisionPolicy: videocollision.Replace,
		Version:              applyplan.Version1,
		VideoOperation:       applyplan.VideoOperationLeaveInPlace,
		NFOOutput:            applyplan.NFOOutputWrite,
		MediaPolicy:          applyplan.MediaPolicyMissing,
		Merge: &applyplan.MergePolicy{
			ScalarStrategy: applyplan.ScalarPreserveExisting,
			ArrayStrategy:  applyplan.ArrayMerge,
			SourcePreset:   applyplan.PresetConservative,
		},
	}

	p := &Profile{
		ID:               "prof-id",
		Slug:             "vr-4k",
		Name:             "VR 4K",
		Description:      "VR workflow",
		SourceDir:        "/in/vr",
		DestinationDir:   "/out/vr",
		DefaultApplyPlan: plan,
		SelectedScrapers: []string{"r18dev", "dmm"},
		Overrides:        fullTestOverrides(),
		Version:          3,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	m, err := EncodeModel(p)
	require.NoError(t, err)
	assert.Equal(t, "prof-id", m.ID)
	assert.Equal(t, `["r18dev","dmm"]`, m.SelectedScrapers)
	require.NotNil(t, m.DefaultApplyPlan)
	assert.Equal(t, uint64(3), m.Version)

	decoded, err := DecodeModel(m)
	require.NoError(t, err)
	assert.Equal(t, p.ID, decoded.ID)
	assert.Equal(t, p.Slug, decoded.Slug)
	assert.Equal(t, p.Name, decoded.Name)
	assert.Equal(t, p.Description, decoded.Description)
	assert.Equal(t, p.SourceDir, decoded.SourceDir)
	assert.Equal(t, p.DestinationDir, decoded.DestinationDir)
	assert.Equal(t, p.SelectedScrapers, decoded.SelectedScrapers)
	assert.Equal(t, p.DefaultApplyPlan, decoded.DefaultApplyPlan)
	assert.Equal(t, []string{"file_matching", "metadata", "output", "scrapers"}, OverriddenSections(decoded.Overrides))
	assert.Equal(t, uint64(3), decoded.Version)

	legacyCSV := &models.Profile{
		ID:               "csv-id",
		Slug:             "csv",
		Name:             "CSV",
		SelectedScrapers: "r18dev, dmm",
		Overrides:        "",
	}
	decodedCSV, err := DecodeModel(legacyCSV)
	require.NoError(t, err)
	assert.Equal(t, []string{"r18dev", "dmm"}, decodedCSV.SelectedScrapers)

	_, err = EncodeModel(nil)
	assert.Error(t, err)
	_, err = DecodeModel(nil)
	assert.Error(t, err)
	_, err = EncodeModel(&Profile{DefaultApplyPlan: &applyplan.Plan{Version: 99}})
	assert.Error(t, err)
	_, err = EncodeModel(&Profile{
		Overrides: ProfileOverrides{
			Scrapers: &ScrapersOverride{
				Overrides: map[string]*ScraperSettingsOverride{
					"dmm": {Extra: map[string]any{"bad": func() {}}},
				},
			},
		},
	})
	assert.Error(t, err)

	badPlan := "{"
	_, err = DecodeModel(&models.Profile{DefaultApplyPlan: &badPlan})
	assert.Error(t, err)
	invalidPlan := `{"version":99,"video_operation":"organize","destination":"/x","nfo_output":"write","media_policy":"missing"}`
	_, err = DecodeModel(&models.Profile{DefaultApplyPlan: &invalidPlan})
	assert.Error(t, err)
	_, err = DecodeModel(&models.Profile{SelectedScrapers: "[bad"})
	assert.Error(t, err)
	_, err = DecodeModel(&models.Profile{Overrides: "{bad"})
	assert.Error(t, err)
}

func TestMarshalUnmarshalYAML(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	p := &Profile{
		ID:               "db-only-id",
		Slug:             "anime",
		Name:             "Anime",
		Description:      "Anime profile",
		SourceDir:        "/in/anime",
		DestinationDir:   "/out/anime",
		DefaultApplyPlan: applyplan.Default(applyplan.VideoOperationLeaveInPlace, ""),
		SelectedScrapers: []string{"javdb"},
		Overrides: ProfileOverrides{
			Metadata: &MetadataOverride{
				NFO: &NFOOverride{IncludeOriginalPath: boolPtr(true)},
			},
			Output: &OutputOverride{
				FolderFormat: strPtr("<ID>"),
			},
		},
		Version:   9,
		CreatedAt: now,
		UpdatedAt: now,
	}

	raw, err := MarshalYAML(p)
	require.NoError(t, err)
	text := string(raw)
	assert.NotContains(t, text, "db-only-id")
	assert.NotContains(t, text, "version: 9")
	assert.NotContains(t, text, "created_at")
	assert.NotContains(t, text, "updated_at")
	assert.Contains(t, text, "video_operation: leave-in-place")
	assert.Contains(t, text, "include_originalpath: true")

	restored, err := UnmarshalYAML(raw)
	require.NoError(t, err)
	assert.Empty(t, restored.ID)
	assert.Equal(t, uint64(0), restored.Version)
	assert.True(t, restored.CreatedAt.IsZero())
	assert.Equal(t, "anime", restored.Slug)
	assert.Equal(t, "Anime", restored.Name)
	assert.Equal(t, "Anime profile", restored.Description)
	assert.Equal(t, "/in/anime", restored.SourceDir)
	assert.Equal(t, "/out/anime", restored.DestinationDir)
	assert.Equal(t, []string{"javdb"}, restored.SelectedScrapers)
	require.NotNil(t, restored.DefaultApplyPlan)
	assert.Equal(t, applyplan.VideoOperationLeaveInPlace, restored.DefaultApplyPlan.VideoOperation)
	require.NotNil(t, restored.Overrides.Metadata)
	require.NotNil(t, restored.Overrides.Metadata.NFO)
	assert.True(t, *restored.Overrides.Metadata.NFO.IncludeOriginalPath)
	assert.Equal(t, "<ID>", *restored.Overrides.Output.FolderFormat)

	minimalYAML, err := MarshalYAML(&Profile{Slug: "minimal", Name: "Minimal"})
	require.NoError(t, err)
	assert.False(t, strings.Contains(string(minimalYAML), "overrides:"))

	_, err = MarshalYAML(nil)
	assert.Error(t, err)
	_, err = UnmarshalYAML([]byte(""))
	assert.Error(t, err)
	_, err = UnmarshalYAML([]byte("null\n"))
	assert.Error(t, err)
	_, err = UnmarshalYAML([]byte("slug: ok\nserver:\n  port: 8080\n"))
	assert.Error(t, err)
	_, err = UnmarshalYAML([]byte("slug: ok\nname: Bad\ndefault_apply_plan:\n  version: 2\n  video_operation: organize\n"))
	assert.Error(t, err)
}
