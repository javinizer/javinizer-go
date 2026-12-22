package template

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ActressDetail holds raw name components for an actress, enabling FirstNameOrder-aware formatting in template tags.
type ActressDetail struct {
	FirstName    string
	LastName     string
	JapaneseName string
}

// Context holds all data available for template execution
type Context struct {
	ID        string
	ContentID string

	Title         string
	OriginalTitle string

	ReleaseDate *time.Time
	ReleaseYear int
	Runtime     int

	Director       string
	Actresses      []string
	ActressDetails []ActressDetail
	FirstName      string
	LastName       string
	ActressName    string

	Maker  string
	Label  string
	Series string

	Genres []string

	OriginalFilename string
	VideoFilePath    string
	execCtx          context.Context

	Index int

	PartNumber  int
	PartSuffix  string
	IsMultiPart bool

	mediaInfoOnce   sync.Once
	cachedMediaInfo *mediainfo.VideoInfo
	mediaInfoError  error

	Rating      float64
	Description string
	CoverURL    string
	TrailerURL  string

	Translations map[string]models.MovieTranslation

	DefaultLanguage string

	GroupActress            bool
	GroupActressMin         int
	GroupActressName        string
	GroupUnknownActressName string
	UnknownActressMode      models.UnknownActressMode

	FirstNameOrder    bool
	ActressLanguageJa bool
	ActressDelimiter  string
}

// ContextOptions holds optional configuration for building a template Context.
type ContextOptions struct {
	FirstNameOrder   bool
	ActressSortOrder string
	RenderCredits    bool
	UseCreditedName  bool
}

// NewContextFromMovie creates a template context from a Movie model.
func NewContextFromMovie(movie *models.Movie) *Context {
	return NewContextFromMovieWithOptions(movie, ContextOptions{})
}

// NewContextFromMovieWithOptions creates a template context from a Movie model with the given options.
func NewContextFromMovieWithOptions(movie *models.Movie, opts ContextOptions) *Context {
	ctx := &Context{
		ID:               movie.ID,
		ContentID:        movie.ContentID,
		Title:            movie.Title,
		OriginalTitle:    movie.OriginalTitle,
		ReleaseDate:      movie.ReleaseDate,
		ReleaseYear:      movie.ReleaseYear,
		Runtime:          movie.Runtime,
		Director:         movie.Director,
		Maker:            movie.Maker,
		Label:            movie.Label,
		Series:           movie.Series,
		OriginalFilename: movie.OriginalFileName,
		Description:      movie.Description,
		CoverURL:         movie.Poster.CoverURL,
		TrailerURL:       movie.TrailerURL,
		Translations:     buildTranslationMap(movie.Translations),
		FirstNameOrder:   opts.FirstNameOrder,
	}

	if movie.RatingScore > 0 {
		ctx.Rating = movie.RatingScore
	}

	if credits, present := movie.OrderedRenderingCredits(opts.ActressSortOrder); opts.RenderCredits && present {
		for _, credit := range credits {
			if !credit.RenderVisible() {
				continue
			}
			actress := *credit.Actress
			canonical := models.FormatActressName(actress, models.FormatActressNameOptions{
				FirstNameOrder: opts.FirstNameOrder, UnknownActressMode: models.UnknownActressModeSkip,
			})
			name, selected := credit.RenderNameWithSelection(opts.UseCreditedName, canonical)
			if name == "" {
				name = models.FormatActressName(actress, models.FormatActressNameOptions{FirstNameOrder: opts.FirstNameOrder})
			}
			detail := ActressDetail{FirstName: actress.FirstName, LastName: actress.LastName, JapaneseName: actress.JapaneseName}
			if selected {
				detail = ActressDetail{FirstName: name}
			}
			ctx.Actresses = append(ctx.Actresses, name)
			ctx.ActressDetails = append(ctx.ActressDetails, detail)
		}
	} else if len(movie.Actresses) > 0 {
		ctx.Actresses = make([]string, 0, len(movie.Actresses))
		ctx.ActressDetails = make([]ActressDetail, 0, len(movie.Actresses))
		for _, actress := range models.OrderedActresses(movie.Actresses, opts.ActressSortOrder) {
			ctx.Actresses = append(ctx.Actresses, models.FormatActressName(actress, models.FormatActressNameOptions{
				FirstNameOrder: opts.FirstNameOrder,
			}))
			ctx.ActressDetails = append(ctx.ActressDetails, ActressDetail{
				FirstName:    actress.FirstName,
				LastName:     actress.LastName,
				JapaneseName: actress.JapaneseName,
			})
		}
	}
	if len(ctx.ActressDetails) > 0 {
		ctx.FirstName = ctx.ActressDetails[0].FirstName
		ctx.LastName = ctx.ActressDetails[0].LastName
	}

	if len(movie.Genres) > 0 {
		ctx.Genres = make([]string, 0, len(movie.Genres))
		for _, genre := range movie.Genres {
			ctx.Genres = append(ctx.Genres, genre.Name)
		}
	}

	return ctx
}

// Clone creates a copy of the context.
func (c *Context) Clone() *Context {
	clone := Context{
		ID:                      c.ID,
		ContentID:               c.ContentID,
		Title:                   c.Title,
		OriginalTitle:           c.OriginalTitle,
		ReleaseDate:             c.ReleaseDate,
		ReleaseYear:             c.ReleaseYear,
		Runtime:                 c.Runtime,
		Director:                c.Director,
		ActressName:             c.ActressName,
		FirstName:               c.FirstName,
		LastName:                c.LastName,
		Maker:                   c.Maker,
		Label:                   c.Label,
		Series:                  c.Series,
		OriginalFilename:        c.OriginalFilename,
		VideoFilePath:           c.VideoFilePath,
		Index:                   c.Index,
		PartNumber:              c.PartNumber,
		PartSuffix:              c.PartSuffix,
		IsMultiPart:             c.IsMultiPart,
		Rating:                  c.Rating,
		Description:             c.Description,
		CoverURL:                c.CoverURL,
		TrailerURL:              c.TrailerURL,
		DefaultLanguage:         c.DefaultLanguage,
		GroupActress:            c.GroupActress,
		GroupActressMin:         c.GroupActressMin,
		GroupActressName:        c.GroupActressName,
		GroupUnknownActressName: c.GroupUnknownActressName,
		UnknownActressMode:      c.UnknownActressMode,
		FirstNameOrder:          c.FirstNameOrder,
		ActressLanguageJa:       c.ActressLanguageJa,
		ActressDelimiter:        c.ActressDelimiter,
		cachedMediaInfo:         c.cachedMediaInfo,
		mediaInfoError:          c.mediaInfoError,
	}

	if c.Actresses != nil {
		clone.Actresses = make([]string, len(c.Actresses))
		copy(clone.Actresses, c.Actresses)
	}

	if c.ActressDetails != nil {
		clone.ActressDetails = make([]ActressDetail, len(c.ActressDetails))
		copy(clone.ActressDetails, c.ActressDetails)
	}

	if c.Genres != nil {
		clone.Genres = make([]string, len(c.Genres))
		copy(clone.Genres, c.Genres)
	}

	if c.Translations != nil {
		clone.Translations = make(map[string]models.MovieTranslation, len(c.Translations))
		for k, v := range c.Translations {
			clone.Translations[k] = v
		}
	}

	return &clone
}

// SetExecCtx sets the execution context used for cancellable media analysis.
func (c *Context) SetExecCtx(ctx context.Context) { c.execCtx = ctx }

// SetCachedMediaInfo pre-seeds the cached video metadata so getMediaInfo skips its lazy mediainfo.Analyze call.
func (c *Context) SetCachedMediaInfo(info *mediainfo.VideoInfo) {
	if info != nil {
		c.cachedMediaInfo = info
	}
}

func (c *Context) getMediaInfo() *mediainfo.VideoInfo {
	c.mediaInfoOnce.Do(func() {
		if c.cachedMediaInfo != nil || c.mediaInfoError != nil {
			return
		}
		if c.VideoFilePath == "" {
			c.mediaInfoError = fmt.Errorf("no video file path")
			return
		}
		analyzeCtx := c.execCtx
		if analyzeCtx == nil {
			analyzeCtx = context.Background()
		}
		c.cachedMediaInfo, c.mediaInfoError = mediainfo.Analyze(analyzeCtx, c.VideoFilePath)
	})
	return c.cachedMediaInfo
}

func buildTranslationMap(translations []models.MovieTranslation) map[string]models.MovieTranslation {
	if len(translations) == 0 {
		return map[string]models.MovieTranslation{}
	}

	m := make(map[string]models.MovieTranslation, len(translations))
	for _, translation := range translations {
		lang := normalizeLanguageCode(translation.Language)
		if lang == "" {
			continue
		}

		if _, exists := m[lang]; !exists {
			m[lang] = translation
		}
	}

	return m
}

func normalizeLanguageCode(lang string) string {
	lang = strings.TrimSpace(strings.ToLower(lang))
	if lang == "" {
		return ""
	}

	lang = strings.ReplaceAll(lang, "_", "-")
	if idx := strings.Index(lang, "-"); idx > 0 {
		lang = lang[:idx]
	}

	if len(lang) != 2 || lang[0] < 'a' || lang[0] > 'z' || lang[1] < 'a' || lang[1] > 'z' {
		return ""
	}

	return lang
}

func (c *Context) formatActressNameLang(detail ActressDetail, preferJa bool, firstNameOrderHint *bool) string {
	if preferJa && detail.JapaneseName != "" {
		return detail.JapaneseName
	}
	if detail.FirstName != "" && detail.LastName != "" {
		firstNameOrder := c.FirstNameOrder
		if firstNameOrderHint != nil {
			firstNameOrder = *firstNameOrderHint
		}
		if firstNameOrder {
			return detail.FirstName + " " + detail.LastName
		}
		return detail.LastName + " " + detail.FirstName
	}
	if detail.FirstName != "" {
		return detail.FirstName
	}
	if detail.LastName != "" {
		return detail.LastName
	}
	return detail.JapaneseName
}

func (c *Context) formatActressNamesLang(preferJa bool, firstNameOrderHint *bool) []string {
	if len(c.ActressDetails) == 0 {
		return c.Actresses
	}
	names := make([]string, len(c.ActressDetails))
	for i, detail := range c.ActressDetails {
		names[i] = c.formatActressNameLang(detail, preferJa, firstNameOrderHint)
	}
	return names
}

func (c *Context) groupActressMin() int {
	if c.GroupActressMin <= 0 {
		return 2
	}
	return c.GroupActressMin
}

func (c *Context) skipUnknownActress() bool {
	return c.UnknownActressMode != models.UnknownActressModeFallback
}
