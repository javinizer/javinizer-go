package profile

import (
	"maps"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
)

// ProfileOverrides holds sparse config overrides for a profile.
type ProfileOverrides struct {
	Scrapers *ScrapersOverride `json:"scrapers,omitempty" yaml:"scrapers,omitempty"`
	Metadata *MetadataOverride `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Matching *MatchingOverride `json:"file_matching,omitempty" yaml:"file_matching,omitempty"`
	Output   *OutputOverride   `json:"output,omitempty" yaml:"output,omitempty"`
}

// ScrapersOverride holds overrides for scraper settings and priority.
type ScrapersOverride struct {
	Priority      *[]string                           `json:"priority,omitempty" yaml:"priority,omitempty"`
	ScrapeActress *bool                               `json:"scrape_actress,omitempty" yaml:"scrape_actress,omitempty"`
	Overrides     map[string]*ScraperSettingsOverride `json:"overrides,omitempty" yaml:"overrides,omitempty"`
}

// ScraperSettingsOverride holds per-scraper override fields.
type ScraperSettingsOverride struct {
	Enabled  *bool          `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Language *string        `json:"language,omitempty" yaml:"language,omitempty"`
	Extra    map[string]any `json:"extra,omitempty" yaml:"extra,omitempty"`
}

// MetadataOverride holds overrides for metadata configuration.
type MetadataOverride struct {
	Priority         *config.PriorityConfig    `json:"priority,omitempty" yaml:"priority,omitempty"`
	NFO              *NFOOverride              `json:"nfo,omitempty" yaml:"nfo,omitempty"`
	IgnoreGenres     *[]string                 `json:"ignore_genres,omitempty" yaml:"ignore_genres,omitempty"`
	RequiredFields   *[]string                 `json:"required_fields,omitempty" yaml:"required_fields,omitempty"`
	Translation      *TranslationOverride      `json:"translation,omitempty" yaml:"translation,omitempty"`
	ActressDatabase  *ActressDatabaseOverride  `json:"actress_database,omitempty" yaml:"actress_database,omitempty"`
	GenreReplacement *GenreReplacementOverride `json:"genre_replacement,omitempty" yaml:"genre_replacement,omitempty"`
	WordReplacement  *WordReplacementOverride  `json:"word_replacement,omitempty" yaml:"word_replacement,omitempty"`
	TagDatabase      *TagDatabaseOverride      `json:"tag_database,omitempty" yaml:"tag_database,omitempty"`
}

// NFOOverride holds overrides for NFO metadata settings.
type NFOOverride struct {
	Enabled              *bool                      `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	PerFile              *bool                      `json:"per_file,omitempty" yaml:"per_file,omitempty"`
	IncludeFanart        *bool                      `json:"include_fanart,omitempty" yaml:"include_fanart,omitempty"`
	IncludeTrailer       *bool                      `json:"include_trailer,omitempty" yaml:"include_trailer,omitempty"`
	IncludeStreamDetails *bool                      `json:"include_stream_details,omitempty" yaml:"include_stream_details,omitempty"`
	IncludeOriginalPath  *bool                      `json:"include_originalpath,omitempty" yaml:"include_originalpath,omitempty"`
	ActressAsTag         *bool                      `json:"actress_as_tag,omitempty" yaml:"actress_as_tag,omitempty"`
	AddGenericRole       *bool                      `json:"add_generic_role,omitempty" yaml:"add_generic_role,omitempty"`
	AltNameRole          *bool                      `json:"alt_name_role,omitempty" yaml:"alt_name_role,omitempty"`
	UseCreditedName      *bool                      `json:"use_credited_name,omitempty" yaml:"use_credited_name,omitempty"`
	IncludeActressImages *bool                      `json:"include_actress_images,omitempty" yaml:"include_actress_images,omitempty"`
	DisplayTitle         *string                    `json:"display_title,omitempty" yaml:"display_title,omitempty"`
	FilenameTemplate     *string                    `json:"filename_template,omitempty" yaml:"filename_template,omitempty"`
	FirstNameOrder       *bool                      `json:"first_name_order,omitempty" yaml:"first_name_order,omitempty"`
	ActressLanguageJA    *bool                      `json:"actress_language_ja,omitempty" yaml:"actress_language_ja,omitempty"`
	RatingSource         *string                    `json:"rating_source,omitempty" yaml:"rating_source,omitempty"`
	Tagline              *string                    `json:"tagline,omitempty" yaml:"tagline,omitempty"`
	UnknownActressMode   *models.UnknownActressMode `json:"unknown_actress_mode,omitempty" yaml:"unknown_actress_mode,omitempty"`
	UnknownActressText   *string                    `json:"unknown_actress_text,omitempty" yaml:"unknown_actress_text,omitempty"`
	Tag                  *[]string                  `json:"tag,omitempty" yaml:"tag,omitempty"`
	Credits              *[]string                  `json:"credits,omitempty" yaml:"credits,omitempty"`
}

// TranslationOverride holds overrides for translation settings.
type TranslationOverride struct {
	Enabled                 *bool                      `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Provider                *string                    `json:"provider,omitempty" yaml:"provider,omitempty"`
	SourceLanguage          *string                    `json:"source_language,omitempty" yaml:"source_language,omitempty"`
	TargetLanguage          *string                    `json:"target_language,omitempty" yaml:"target_language,omitempty"`
	ApplyToPrimary          *bool                      `json:"apply_to_primary,omitempty" yaml:"apply_to_primary,omitempty"`
	OverwriteExistingTarget *bool                      `json:"overwrite_existing_target,omitempty" yaml:"overwrite_existing_target,omitempty"`
	Fields                  *TranslationFieldsOverride `json:"fields,omitempty" yaml:"fields,omitempty"`
}

// TranslationFieldsOverride holds per-field translation toggles.
type TranslationFieldsOverride struct {
	Title         *bool `json:"title,omitempty" yaml:"title,omitempty"`
	OriginalTitle *bool `json:"original_title,omitempty" yaml:"original_title,omitempty"`
	Description   *bool `json:"description,omitempty" yaml:"description,omitempty"`
	Director      *bool `json:"director,omitempty" yaml:"director,omitempty"`
	Maker         *bool `json:"maker,omitempty" yaml:"maker,omitempty"`
	Label         *bool `json:"label,omitempty" yaml:"label,omitempty"`
	Series        *bool `json:"series,omitempty" yaml:"series,omitempty"`
	Genres        *bool `json:"genres,omitempty" yaml:"genres,omitempty"`
	Actresses     *bool `json:"actresses,omitempty" yaml:"actresses,omitempty"`
}

// ActressDatabaseOverride holds overrides for actress database settings.
type ActressDatabaseOverride struct {
	Enabled         *bool   `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	AutoAdd         *bool   `json:"auto_add,omitempty" yaml:"auto_add,omitempty"`
	ConvertAlias    *bool   `json:"convert_alias,omitempty" yaml:"convert_alias,omitempty"`
	CollisionPolicy *string `json:"collision_policy,omitempty" yaml:"collision_policy,omitempty"`
}

// GenreReplacementOverride holds overrides for genre replacement settings.
type GenreReplacementOverride struct {
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	AutoAdd *bool `json:"auto_add,omitempty" yaml:"auto_add,omitempty"`
}

// WordReplacementOverride holds overrides for word replacement settings.
type WordReplacementOverride struct {
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// TagDatabaseOverride holds overrides for tag database settings.
type TagDatabaseOverride struct {
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// MatchingOverride holds overrides for file matching settings.
type MatchingOverride struct {
	Extensions      *[]string `json:"extensions,omitempty" yaml:"extensions,omitempty"`
	MinSizeMB       *int      `json:"min_size_mb,omitempty" yaml:"min_size_mb,omitempty"`
	ExcludePatterns *[]string `json:"exclude_patterns,omitempty" yaml:"exclude_patterns,omitempty"`
	RegexEnabled    *bool     `json:"regex_enabled,omitempty" yaml:"regex_enabled,omitempty"`
	RegexPattern    *string   `json:"regex_pattern,omitempty" yaml:"regex_pattern,omitempty"`
}

// OutputOverride holds overrides for file output and media settings.
type OutputOverride struct {
	FolderFormat            *string                      `json:"folder_format,omitempty" yaml:"folder_format,omitempty"`
	FileFormat              *string                      `json:"file_format,omitempty" yaml:"file_format,omitempty"`
	SubfolderFormat         *[]string                    `json:"subfolder_format,omitempty" yaml:"subfolder_format,omitempty"`
	ActressDelimiter        *string                      `json:"actress_delimiter,omitempty" yaml:"actress_delimiter,omitempty"`
	ActressSortOrder        *string                      `json:"actress_sort_order,omitempty" yaml:"actress_sort_order,omitempty"`
	MaxTitleLength          *int                         `json:"max_title_length,omitempty" yaml:"max_title_length,omitempty"`
	MaxPathLength           *int                         `json:"max_path_length,omitempty" yaml:"max_path_length,omitempty"`
	FirstNameOrder          *bool                        `json:"first_name_order,omitempty" yaml:"first_name_order,omitempty"`
	ActressLanguageJA       *bool                        `json:"actress_language_ja,omitempty" yaml:"actress_language_ja,omitempty"`
	OperationMode           *operationmode.OperationMode `json:"operation_mode,omitempty" yaml:"operation_mode,omitempty"`
	RenameFile              *bool                        `json:"rename_file,omitempty" yaml:"rename_file,omitempty"`
	AllowRevert             *bool                        `json:"allow_revert,omitempty" yaml:"allow_revert,omitempty"`
	GroupActress            *bool                        `json:"group_actress,omitempty" yaml:"group_actress,omitempty"`
	GroupActressMin         *int                         `json:"group_actress_min,omitempty" yaml:"group_actress_min,omitempty"`
	GroupActressName        *string                      `json:"group_actress_name,omitempty" yaml:"group_actress_name,omitempty"`
	GroupUnknownActressName *string                      `json:"group_unknown_actress_name,omitempty" yaml:"group_unknown_actress_name,omitempty"`
	MoveSubtitles           *bool                        `json:"move_subtitles,omitempty" yaml:"move_subtitles,omitempty"`
	MoveFiles               *bool                        `json:"move_files,omitempty" yaml:"move_files,omitempty"`
	SubtitleExtensions      *[]string                    `json:"subtitle_extensions,omitempty" yaml:"subtitle_extensions,omitempty"`
	PosterFallbackMode      *string                      `json:"poster_fallback_mode,omitempty" yaml:"poster_fallback_mode,omitempty"`
	PosterFormat            *string                      `json:"poster_format,omitempty" yaml:"poster_format,omitempty"`
	MaxPosterHeight         *int                         `json:"max_poster_height,omitempty" yaml:"max_poster_height,omitempty"`
	FanartFormat            *string                      `json:"fanart_format,omitempty" yaml:"fanart_format,omitempty"`
	TrailerFormat           *string                      `json:"trailer_format,omitempty" yaml:"trailer_format,omitempty"`
	ScreenshotFormat        *string                      `json:"screenshot_format,omitempty" yaml:"screenshot_format,omitempty"`
	ScreenshotFolder        *string                      `json:"screenshot_folder,omitempty" yaml:"screenshot_folder,omitempty"`
	ScreenshotPadding       *int                         `json:"screenshot_padding,omitempty" yaml:"screenshot_padding,omitempty"`
	ActressFolder           *string                      `json:"actress_folder,omitempty" yaml:"actress_folder,omitempty"`
	ActressFormat           *string                      `json:"actress_format,omitempty" yaml:"actress_format,omitempty"`
	DownloadCover           *bool                        `json:"download_cover,omitempty" yaml:"download_cover,omitempty"`
	DownloadPoster          *bool                        `json:"download_poster,omitempty" yaml:"download_poster,omitempty"`
	DownloadExtrafanart     *bool                        `json:"download_extrafanart,omitempty" yaml:"download_extrafanart,omitempty"`
	DownloadTrailer         *bool                        `json:"download_trailer,omitempty" yaml:"download_trailer,omitempty"`
	DownloadActress         *bool                        `json:"download_actress,omitempty" yaml:"download_actress,omitempty"`
	DownloadTimeout         *int                         `json:"download_timeout,omitempty" yaml:"download_timeout,omitempty"`
}

// OverriddenSections returns the names of config sections that have overrides.
func OverriddenSections(o ProfileOverrides) []string {
	var sections []string
	if hasMatchingOverrides(o.Matching) {
		sections = append(sections, "file_matching")
	}
	if hasMetadataOverrides(o.Metadata) {
		sections = append(sections, "metadata")
	}
	if hasOutputOverrides(o.Output) {
		sections = append(sections, "output")
	}
	if hasScraperOverrides(o.Scrapers) {
		sections = append(sections, "scrapers")
	}
	return sections
}

func hasScraperOverrides(so *ScrapersOverride) bool {
	if so == nil {
		return false
	}
	if so.Priority != nil || so.ScrapeActress != nil {
		return true
	}
	for _, ov := range so.Overrides {
		if ov != nil && (ov.Enabled != nil || ov.Language != nil || len(ov.Extra) > 0) {
			return true
		}
	}
	return false
}

func hasMetadataOverrides(mo *MetadataOverride) bool {
	if mo == nil {
		return false
	}
	return (mo.Priority != nil && (mo.Priority.Priority != nil || len(mo.Priority.Fields) > 0)) ||
		hasNFOOverrides(mo.NFO) ||
		mo.IgnoreGenres != nil ||
		mo.RequiredFields != nil ||
		hasTranslationOverrides(mo.Translation) ||
		hasActressDatabaseOverrides(mo.ActressDatabase) ||
		hasGenreReplacementOverrides(mo.GenreReplacement) ||
		hasWordReplacementOverrides(mo.WordReplacement) ||
		hasTagDatabaseOverrides(mo.TagDatabase)
}

func hasNFOOverrides(n *NFOOverride) bool {
	if n == nil {
		return false
	}
	return n.Enabled != nil ||
		n.PerFile != nil ||
		n.IncludeFanart != nil ||
		n.IncludeTrailer != nil ||
		n.IncludeStreamDetails != nil ||
		n.IncludeOriginalPath != nil ||
		n.ActressAsTag != nil ||
		n.AddGenericRole != nil ||
		n.AltNameRole != nil ||
		n.UseCreditedName != nil ||
		n.IncludeActressImages != nil ||
		n.DisplayTitle != nil ||
		n.FilenameTemplate != nil ||
		n.FirstNameOrder != nil ||
		n.ActressLanguageJA != nil ||
		n.RatingSource != nil ||
		n.Tagline != nil ||
		n.UnknownActressMode != nil ||
		n.UnknownActressText != nil ||
		n.Tag != nil ||
		n.Credits != nil
}

func hasTranslationOverrides(t *TranslationOverride) bool {
	if t == nil {
		return false
	}
	return t.Enabled != nil ||
		t.Provider != nil ||
		t.SourceLanguage != nil ||
		t.TargetLanguage != nil ||
		t.ApplyToPrimary != nil ||
		t.OverwriteExistingTarget != nil ||
		hasTranslationFieldsOverrides(t.Fields)
}

func hasTranslationFieldsOverrides(f *TranslationFieldsOverride) bool {
	if f == nil {
		return false
	}
	return f.Title != nil ||
		f.OriginalTitle != nil ||
		f.Description != nil ||
		f.Director != nil ||
		f.Maker != nil ||
		f.Label != nil ||
		f.Series != nil ||
		f.Genres != nil ||
		f.Actresses != nil
}

func hasActressDatabaseOverrides(a *ActressDatabaseOverride) bool {
	if a == nil {
		return false
	}
	return a.Enabled != nil || a.AutoAdd != nil || a.ConvertAlias != nil || a.CollisionPolicy != nil
}

func hasGenreReplacementOverrides(g *GenreReplacementOverride) bool {
	if g == nil {
		return false
	}
	return g.Enabled != nil || g.AutoAdd != nil
}

func hasWordReplacementOverrides(w *WordReplacementOverride) bool {
	return w != nil && w.Enabled != nil
}

func hasTagDatabaseOverrides(t *TagDatabaseOverride) bool {
	return t != nil && t.Enabled != nil
}

func hasMatchingOverrides(m *MatchingOverride) bool {
	if m == nil {
		return false
	}
	return m.Extensions != nil || m.MinSizeMB != nil || m.ExcludePatterns != nil || m.RegexEnabled != nil || m.RegexPattern != nil
}

func hasOutputOverrides(o *OutputOverride) bool {
	if o == nil {
		return false
	}
	return o.FolderFormat != nil ||
		o.FileFormat != nil ||
		o.SubfolderFormat != nil ||
		o.ActressDelimiter != nil ||
		o.ActressSortOrder != nil ||
		o.MaxTitleLength != nil ||
		o.MaxPathLength != nil ||
		o.FirstNameOrder != nil ||
		o.ActressLanguageJA != nil ||
		o.OperationMode != nil ||
		o.RenameFile != nil ||
		o.AllowRevert != nil ||
		o.GroupActress != nil ||
		o.GroupActressMin != nil ||
		o.GroupActressName != nil ||
		o.GroupUnknownActressName != nil ||
		o.MoveSubtitles != nil ||
		o.MoveFiles != nil ||
		o.SubtitleExtensions != nil ||
		o.PosterFallbackMode != nil ||
		o.PosterFormat != nil ||
		o.MaxPosterHeight != nil ||
		o.FanartFormat != nil ||
		o.TrailerFormat != nil ||
		o.ScreenshotFormat != nil ||
		o.ScreenshotFolder != nil ||
		o.ScreenshotPadding != nil ||
		o.ActressFolder != nil ||
		o.ActressFormat != nil ||
		o.DownloadCover != nil ||
		o.DownloadPoster != nil ||
		o.DownloadExtrafanart != nil ||
		o.DownloadTrailer != nil ||
		o.DownloadActress != nil ||
		o.DownloadTimeout != nil
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStringSlicePtr(p *[]string) *[]string {
	if p == nil {
		return nil
	}
	cp := cloneStringSlice(*p)
	return &cp
}

func cloneExtraValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			cp[k] = cloneExtraValue(item)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = cloneExtraValue(item)
		}
		return cp
	case []string:
		return cloneStringSlice(val)
	case *bool:
		return clonePtr(val)
	case scraperconfig.ActressNameOverrides:
		return maps.Clone(val)
	case map[string]scraperconfig.ActressNameOverride:
		return maps.Clone(val)
	default:
		return v
	}
}

func cloneProfileOverrides(src ProfileOverrides) ProfileOverrides {
	return ProfileOverrides{
		Scrapers: cloneScrapersOverride(src.Scrapers),
		Metadata: cloneMetadataOverride(src.Metadata),
		Matching: cloneMatchingOverride(src.Matching),
		Output:   cloneOutputOverride(src.Output),
	}
}

func cloneScrapersOverride(src *ScrapersOverride) *ScrapersOverride {
	if src == nil {
		return nil
	}
	cp := &ScrapersOverride{
		Priority:      cloneStringSlicePtr(src.Priority),
		ScrapeActress: clonePtr(src.ScrapeActress),
	}
	if src.Overrides != nil {
		cp.Overrides = make(map[string]*ScraperSettingsOverride, len(src.Overrides))
		for name, ov := range src.Overrides {
			if ov == nil {
				cp.Overrides[name] = nil
				continue
			}
			item := &ScraperSettingsOverride{
				Enabled:  clonePtr(ov.Enabled),
				Language: clonePtr(ov.Language),
			}
			if ov.Extra != nil {
				item.Extra = make(map[string]any, len(ov.Extra))
				for k, v := range ov.Extra {
					item.Extra[k] = cloneExtraValue(v)
				}
			}
			cp.Overrides[name] = item
		}
	}
	return cp
}

func cloneMetadataOverride(src *MetadataOverride) *MetadataOverride {
	if src == nil {
		return nil
	}
	var priority *config.PriorityConfig
	if src.Priority != nil {
		p := &config.PriorityConfig{
			Priority: cloneStringSlice(src.Priority.Priority),
		}
		if src.Priority.Fields != nil {
			p.Fields = make(map[string][]string, len(src.Priority.Fields))
			for field, order := range src.Priority.Fields {
				p.Fields[field] = cloneStringSlice(order)
			}
		}
		priority = p
	}
	return &MetadataOverride{
		Priority:         priority,
		NFO:              cloneNFOOverride(src.NFO),
		IgnoreGenres:     cloneStringSlicePtr(src.IgnoreGenres),
		RequiredFields:   cloneStringSlicePtr(src.RequiredFields),
		Translation:      cloneTranslationOverride(src.Translation),
		ActressDatabase:  cloneActressDatabaseOverride(src.ActressDatabase),
		GenreReplacement: cloneGenreReplacementOverride(src.GenreReplacement),
		WordReplacement:  cloneWordReplacementOverride(src.WordReplacement),
		TagDatabase:      cloneTagDatabaseOverride(src.TagDatabase),
	}
}

func cloneNFOOverride(src *NFOOverride) *NFOOverride {
	if src == nil {
		return nil
	}
	return &NFOOverride{
		Enabled:              clonePtr(src.Enabled),
		PerFile:              clonePtr(src.PerFile),
		IncludeFanart:        clonePtr(src.IncludeFanart),
		IncludeTrailer:       clonePtr(src.IncludeTrailer),
		IncludeStreamDetails: clonePtr(src.IncludeStreamDetails),
		IncludeOriginalPath:  clonePtr(src.IncludeOriginalPath),
		ActressAsTag:         clonePtr(src.ActressAsTag),
		AddGenericRole:       clonePtr(src.AddGenericRole),
		AltNameRole:          clonePtr(src.AltNameRole),
		UseCreditedName:      clonePtr(src.UseCreditedName),
		IncludeActressImages: clonePtr(src.IncludeActressImages),
		DisplayTitle:         clonePtr(src.DisplayTitle),
		FilenameTemplate:     clonePtr(src.FilenameTemplate),
		FirstNameOrder:       clonePtr(src.FirstNameOrder),
		ActressLanguageJA:    clonePtr(src.ActressLanguageJA),
		RatingSource:         clonePtr(src.RatingSource),
		Tagline:              clonePtr(src.Tagline),
		UnknownActressMode:   clonePtr(src.UnknownActressMode),
		UnknownActressText:   clonePtr(src.UnknownActressText),
		Tag:                  cloneStringSlicePtr(src.Tag),
		Credits:              cloneStringSlicePtr(src.Credits),
	}
}

func cloneTranslationOverride(src *TranslationOverride) *TranslationOverride {
	if src == nil {
		return nil
	}
	var fields *TranslationFieldsOverride
	if src.Fields != nil {
		fields = &TranslationFieldsOverride{
			Title:         clonePtr(src.Fields.Title),
			OriginalTitle: clonePtr(src.Fields.OriginalTitle),
			Description:   clonePtr(src.Fields.Description),
			Director:      clonePtr(src.Fields.Director),
			Maker:         clonePtr(src.Fields.Maker),
			Label:         clonePtr(src.Fields.Label),
			Series:        clonePtr(src.Fields.Series),
			Genres:        clonePtr(src.Fields.Genres),
			Actresses:     clonePtr(src.Fields.Actresses),
		}
	}
	return &TranslationOverride{
		Enabled:                 clonePtr(src.Enabled),
		Provider:                clonePtr(src.Provider),
		SourceLanguage:          clonePtr(src.SourceLanguage),
		TargetLanguage:          clonePtr(src.TargetLanguage),
		ApplyToPrimary:          clonePtr(src.ApplyToPrimary),
		OverwriteExistingTarget: clonePtr(src.OverwriteExistingTarget),
		Fields:                  fields,
	}
}

func cloneActressDatabaseOverride(src *ActressDatabaseOverride) *ActressDatabaseOverride {
	if src == nil {
		return nil
	}
	return &ActressDatabaseOverride{
		Enabled:         clonePtr(src.Enabled),
		AutoAdd:         clonePtr(src.AutoAdd),
		ConvertAlias:    clonePtr(src.ConvertAlias),
		CollisionPolicy: clonePtr(src.CollisionPolicy),
	}
}

func cloneGenreReplacementOverride(src *GenreReplacementOverride) *GenreReplacementOverride {
	if src == nil {
		return nil
	}
	return &GenreReplacementOverride{
		Enabled: clonePtr(src.Enabled),
		AutoAdd: clonePtr(src.AutoAdd),
	}
}

func cloneWordReplacementOverride(src *WordReplacementOverride) *WordReplacementOverride {
	if src == nil {
		return nil
	}
	return &WordReplacementOverride{
		Enabled: clonePtr(src.Enabled),
	}
}

func cloneTagDatabaseOverride(src *TagDatabaseOverride) *TagDatabaseOverride {
	if src == nil {
		return nil
	}
	return &TagDatabaseOverride{
		Enabled: clonePtr(src.Enabled),
	}
}

func cloneMatchingOverride(src *MatchingOverride) *MatchingOverride {
	if src == nil {
		return nil
	}
	return &MatchingOverride{
		Extensions:      cloneStringSlicePtr(src.Extensions),
		MinSizeMB:       clonePtr(src.MinSizeMB),
		ExcludePatterns: cloneStringSlicePtr(src.ExcludePatterns),
		RegexEnabled:    clonePtr(src.RegexEnabled),
		RegexPattern:    clonePtr(src.RegexPattern),
	}
}

func cloneOutputOverride(src *OutputOverride) *OutputOverride {
	if src == nil {
		return nil
	}
	return &OutputOverride{
		FolderFormat:            clonePtr(src.FolderFormat),
		FileFormat:              clonePtr(src.FileFormat),
		SubfolderFormat:         cloneStringSlicePtr(src.SubfolderFormat),
		ActressDelimiter:        clonePtr(src.ActressDelimiter),
		ActressSortOrder:        clonePtr(src.ActressSortOrder),
		MaxTitleLength:          clonePtr(src.MaxTitleLength),
		MaxPathLength:           clonePtr(src.MaxPathLength),
		FirstNameOrder:          clonePtr(src.FirstNameOrder),
		ActressLanguageJA:       clonePtr(src.ActressLanguageJA),
		OperationMode:           clonePtr(src.OperationMode),
		RenameFile:              clonePtr(src.RenameFile),
		AllowRevert:             clonePtr(src.AllowRevert),
		GroupActress:            clonePtr(src.GroupActress),
		GroupActressMin:         clonePtr(src.GroupActressMin),
		GroupActressName:        clonePtr(src.GroupActressName),
		GroupUnknownActressName: clonePtr(src.GroupUnknownActressName),
		MoveSubtitles:           clonePtr(src.MoveSubtitles),
		MoveFiles:               clonePtr(src.MoveFiles),
		SubtitleExtensions:      cloneStringSlicePtr(src.SubtitleExtensions),
		PosterFallbackMode:      clonePtr(src.PosterFallbackMode),
		PosterFormat:            clonePtr(src.PosterFormat),
		MaxPosterHeight:         clonePtr(src.MaxPosterHeight),
		FanartFormat:            clonePtr(src.FanartFormat),
		TrailerFormat:           clonePtr(src.TrailerFormat),
		ScreenshotFormat:        clonePtr(src.ScreenshotFormat),
		ScreenshotFolder:        clonePtr(src.ScreenshotFolder),
		ScreenshotPadding:       clonePtr(src.ScreenshotPadding),
		ActressFolder:           clonePtr(src.ActressFolder),
		ActressFormat:           clonePtr(src.ActressFormat),
		DownloadCover:           clonePtr(src.DownloadCover),
		DownloadPoster:          clonePtr(src.DownloadPoster),
		DownloadExtrafanart:     clonePtr(src.DownloadExtrafanart),
		DownloadTrailer:         clonePtr(src.DownloadTrailer),
		DownloadActress:         clonePtr(src.DownloadActress),
		DownloadTimeout:         clonePtr(src.DownloadTimeout),
	}
}
