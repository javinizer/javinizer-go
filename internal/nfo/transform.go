package nfo

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
)

type nfoRating struct {
	source string
	max    int
	score  float64
	votes  int
}

type nfoInput struct {
	id            string
	contentID     string
	title         string
	originalTitle string
	plot          string
	director      string
	maker         string
	label         string
	series        string
	releaseDate   string
	year          int
	runtime       int
	rating        *nfoRating
	actors        []actor
	genres        []string
	tags          []string
	thumbs        []Thumb
	fanart        *fanart
	trailerURL    string
	fileInfo      *fileInfo
	originalPath  string
	tagline       string
	credits       string
}

func (g *Generator) transformMovieForNFO(ctx context.Context, movie *models.Movie, videoFilePath, partSuffix string, partNumber int, isMultiPart bool, tags []string) (nfoInput, error) {
	title := g.resolveTitle(movie)
	genres := g.resolveGenres(movie)
	actors := g.buildActorsForMovie(movie)
	releaseDate, year := g.resolveReleaseDate(movie)
	rating := g.resolveRating(movie)
	thumbs := g.resolvePosterThumbs(movie)
	fanartThumbs := g.resolveFanart(movie)
	trailerURL := g.resolveTrailer(movie)
	videoInfo, fi := g.analyzeVideo(ctx, videoFilePath)
	originalPath := g.resolveOriginalPath(movie)
	tmplCtx := g.movieTemplateContext(ctx, movie, videoFilePath, partSuffix, partNumber, isMultiPart)
	if videoInfo != nil {
		tmplCtx.SetCachedMediaInfo(videoInfo)
	}
	tagline, err := g.resolveTagline(ctx, tmplCtx)
	if err != nil {
		return nfoInput{}, err
	}
	credits := g.resolveCredits()

	tagList, err := g.mergeTags(ctx, tmplCtx, actors, tags)
	if err != nil {
		return nfoInput{}, err
	}

	return nfoInput{
		id:            movie.ID,
		contentID:     movie.ContentID,
		title:         title,
		originalTitle: movie.OriginalTitle,
		plot:          movie.Description,
		director:      movie.Director,
		maker:         movie.Maker,
		label:         movie.Label,
		series:        movie.Series,
		releaseDate:   releaseDate,
		year:          year,
		runtime:       movie.Runtime,
		rating:        rating,
		actors:        actors,
		genres:        genres,
		tags:          tagList,
		thumbs:        thumbs,
		fanart:        fanartThumbs,
		trailerURL:    trailerURL,
		fileInfo:      fi,
		originalPath:  originalPath,
		tagline:       tagline,
		credits:       credits,
	}, nil
}

func (g *Generator) resolveTitle(movie *models.Movie) string {
	if movie.DisplayTitle != "" {
		return movie.DisplayTitle
	}
	return movie.Title
}

func (g *Generator) resolveGenres(movie *models.Movie) []string {
	genres := make([]string, 0, len(movie.Genres))
	for _, genre := range movie.Genres {
		genres = append(genres, genre.Name)
	}
	return genres
}

func (g *Generator) resolveReleaseDate(movie *models.Movie) (date string, year int) {
	if movie.ReleaseDate != nil {
		return movie.ReleaseDate.Format("2006-01-02"), movie.ReleaseDate.Year()
	}
	if movie.ReleaseYear > 0 {
		return "", movie.ReleaseYear
	}
	return "", 0
}

func (g *Generator) resolveRating(movie *models.Movie) *nfoRating {
	if movie.RatingScore <= 0 {
		return nil
	}
	return &nfoRating{
		source: g.config.RatingSource,
		max:    10,
		score:  movie.RatingScore,
		votes:  movie.RatingVotes,
	}
}

func (g *Generator) resolvePosterThumbs(movie *models.Movie) []Thumb {
	if movie.Poster.CoverURL == "" {
		return nil
	}
	return []Thumb{{Aspect: "poster", Value: movie.Poster.CoverURL}}
}

func (g *Generator) resolveFanart(movie *models.Movie) *fanart {
	if !g.config.IncludeFanart || len(movie.Screenshots) == 0 {
		return nil
	}
	thumbs := make([]Thumb, 0, len(movie.Screenshots))
	for _, url := range movie.Screenshots {
		thumbs = append(thumbs, Thumb{Value: url})
	}
	return &fanart{Thumbs: thumbs}
}

func (g *Generator) resolveTrailer(movie *models.Movie) string {
	if g.config.IncludeTrailer && movie.TrailerURL != "" {
		return movie.TrailerURL
	}
	return ""
}

func (g *Generator) resolveOriginalPath(movie *models.Movie) string {
	if g.config.IncludeOriginalPath && movie.OriginalFileName != "" {
		return movie.OriginalFileName
	}
	return ""
}

func (g *Generator) resolveTagline(ctx context.Context, tmplCtx *template.Context) (string, error) {
	return g.renderConfiguredText(ctx, tmplCtx, "tagline", g.config.Tagline)
}

func (g *Generator) movieTemplateContext(applyCtx context.Context, movie *models.Movie, videoFilePath, partSuffix string, partNumber int, isMultiPart bool) *template.Context {
	ctx := g.config.ToNFONameConfig(false, "", 0).TemplateRenderOptions().NewContext(movie)
	ctx.SetExecCtx(applyCtx)
	ctx.VideoFilePath = videoFilePath
	ctx.PartSuffix = partSuffix
	ctx.PartNumber = partNumber
	ctx.IsMultiPart = isMultiPart
	return ctx
}

func (g *Generator) renderConfiguredText(ctx context.Context, tmplCtx *template.Context, label, tmpl string) (string, error) {
	if tmpl == "" || !strings.Contains(tmpl, "<") || tmplCtx == nil {
		return tmpl, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if vErr := g.templateEngine.ValidateTags(tmpl); vErr != nil {
		logging.Warnf("nfo: dropping %s %q: %v", label, tmpl, vErr)
		return "", nil
	}
	rendered, err := g.templateEngine.ExecuteWithContext(ctx, tmpl, tmplCtx)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		logging.Warnf("nfo: dropping %s %q: template error: %v", label, tmpl, err)
		return "", nil
	}
	return rendered, nil
}

func (g *Generator) resolveCredits() string {
	if len(g.config.Credits) == 0 {
		return ""
	}
	return strings.Join(g.config.Credits, ", ")
}

func (g *Generator) buildActorsForMovie(movie *models.Movie) []actor {
	if !g.creditAwareActors() {
		return NewGenerator(g.fs, nil).buildActors(movie.Actresses)
	}
	if credits, present := movie.OrderedRenderingCredits(g.config.ActressSortOrder); present {
		return g.buildActorsFromCreditsForMovie(credits, movie.ContentID, movie.Credits)
	}
	return g.buildActors(models.OrderedActresses(movie.Actresses, g.config.ActressSortOrder))
}

func (g *Generator) creditAwareActors() bool {
	return g.config != nil
}

func (g *Generator) resolveCreditDisplayName(credit models.MovieCredit) string {
	canonical := ""
	if credit.Actress != nil {
		canonical = g.formatCreditCanonicalName(*credit.Actress)
	}
	name := credit.RenderName(g.config.UseCreditedName, canonical)
	if name == "" && credit.Actress != nil {
		return g.formatActressName(*credit.Actress)
	}
	return name
}

func (g *Generator) buildActorsFromCreditsForMovie(credits []models.MovieCredit, contentID string, authority []models.MovieCredit) []actor {
	if len(credits) == 0 {
		return nil
	}
	actors := make([]actor, 0, len(credits))
	seen := make(map[string]struct{}, len(credits))
	for i := range credits {
		credit := credits[i]
		if credit.Suppressed {
			continue
		}
		if credit.Actress != nil {
			if !credit.Actress.Verified && credit.Actress.AmbiguityQuarantined {
				continue
			}
		}
		name := g.resolveCreditDisplayName(credit)
		if strings.TrimSpace(name) == "" {
			continue
		}
		nameKey := normalizeActressNameForDedup(name)
		if nameKey != "" {
			if _, exists := seen[nameKey]; exists {
				continue
			}
			seen[nameKey] = struct{}{}
		}
		act := actor{
			Name:  name,
			Order: len(actors),
		}
		if contentID != "" && credit.ID != 0 && credit.MovieContentID == contentID {
			selection := "canonical"
			canonical := ""
			if credit.Actress != nil {
				canonical = g.formatCreditCanonicalName(*credit.Actress)
			}
			if _, selected := credit.RenderNameWithSelection(g.config.UseCreditedName, canonical); selected {
				selection = "credited"
				if credit.UserOverride && strings.TrimSpace(credit.OverrideName) != "" {
					selection = "override"
				}
			}
			act.PresentationLinks = []actorPresentationLink{{Selection: selection, Version: "1", MovieContentID: contentID, CreditID: strconv.FormatUint(uint64(credit.ID), 10)}}
		}
		if g.config.AddGenericRole {
			act.Role = "Actress"
		}
		actress := credit.Actress
		if g.config.AltNameRole && actress != nil && actress.JapaneseName != "" &&
			models.NormalizeActressNameKey(actress.JapaneseName) != normalizeActressNameForDedup(name) {
			act.Role = actress.JapaneseName
		}
		if g.config.IncludeActressImages && actress != nil && actress.ThumbURL != "" {
			act.Thumb = actress.ThumbURL
		}
		actors = append(actors, act)
	}
	stripAmbiguousGeneratedLinks(actors, authority, contentID)
	return actors
}

func (g *Generator) buildActors(movieActresses []models.Actress) []actor {
	if len(movieActresses) == 0 {
		return nil
	}

	actors := make([]actor, 0, len(movieActresses))
	seenDMMID := make(map[int]struct{})
	seenNames := make(map[string]struct{})

	for _, a := range movieActresses {
		actorName := g.formatActressName(a)
		nameKey := normalizeActressNameForDedup(actorName)

		if a.DMMID > 0 {
			if _, exists := seenDMMID[a.DMMID]; exists {
				continue
			}
			if nameKey != "" {
				if _, exists := seenNames[nameKey]; exists {
					continue
				}
			}
			seenDMMID[a.DMMID] = struct{}{}
			if nameKey != "" {
				seenNames[nameKey] = struct{}{}
			}
		} else {
			if _, exists := seenNames[nameKey]; exists {
				continue
			}
			seenNames[nameKey] = struct{}{}
		}

		act := actor{
			Name:  actorName,
			Order: len(actors),
		}

		if g.config.AddGenericRole {
			act.Role = "Actress"
		}

		if g.config.AltNameRole && a.JapaneseName != "" {
			act.Role = a.JapaneseName
		}

		if g.config.IncludeActressImages && a.ThumbURL != "" {
			act.Thumb = a.ThumbURL
		}

		actors = append(actors, act)
	}

	return actors
}

func (g *Generator) mergeTags(ctx context.Context, tmplCtx *template.Context, actors []actor, callerTags []string) ([]string, error) {
	var tags []string
	tagSet := make(map[string]bool)

	addTag := func(tag string) {
		if tag != "" && !tagSet[tag] {
			tags = append(tags, tag)
			tagSet[tag] = true
		}
	}

	if g.config.ActressAsTag {
		for _, act := range actors {
			skipUnknownTag := g.config.UnknownActressMode != models.UnknownActressModeFallback && act.Name == g.config.UnknownActressText
			if !skipUnknownTag {
				addTag(act.Name)
			}
		}
	}

	for _, tag := range callerTags {
		addTag(tag)
	}

	for _, tag := range g.config.Tag {
		rendered, err := g.renderConfiguredText(ctx, tmplCtx, "tag", tag)
		if err != nil {
			return nil, err
		}
		addTag(rendered)
	}

	return tags, nil
}

func (g *Generator) buildNFO(input nfoInput) *Movie {
	nfo := &Movie{
		ID:            input.id,
		Title:         input.title,
		OriginalTitle: input.originalTitle,
		SortTitle:     input.id,
		Plot:          input.plot,
		Director:      input.director,
		Studio:        input.maker,
		Maker:         input.maker,
		Label:         input.label,
		Set:           SetString(input.series),
	}

	if input.contentID != "" {
		nfo.UniqueID = append(nfo.UniqueID, uniqueID{
			Type:    "contentid",
			Default: true,
			Value:   input.contentID,
		})
	}

	if input.releaseDate != "" {
		nfo.ReleaseDate = input.releaseDate
		nfo.Premiered = input.releaseDate
	}
	if input.year > 0 {
		nfo.Year = input.year
	}

	if input.runtime > 0 {
		nfo.Runtime = input.runtime
	}

	if input.rating != nil {
		nfo.Ratings = ratings{
			Rating: []rating{
				{
					Name:    input.rating.source,
					Max:     input.rating.max,
					Default: true,
					Value:   input.rating.score,
					Votes:   input.rating.votes,
				},
			},
		}
	}

	if len(input.actors) > 0 {
		nfo.Actors = input.actors
	}

	if len(input.genres) > 0 {
		nfo.Genres = input.genres
	}

	if len(input.thumbs) > 0 {
		nfo.Thumb = input.thumbs
	}

	if input.fanart != nil {
		nfo.Fanart = input.fanart
	}

	if input.trailerURL != "" {
		nfo.Trailer = input.trailerURL
	}

	if input.fileInfo != nil {
		nfo.FileInfo = input.fileInfo
	}

	if input.originalPath != "" {
		nfo.OriginalPath = input.originalPath
	}

	if len(input.tags) > 0 {
		nfo.Tags = input.tags
	}

	if input.tagline != "" {
		nfo.Tagline = input.tagline
	}

	if input.credits != "" {
		nfo.Credits = input.credits
	}

	return nfo
}

func normalizeActressNameForDedup(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
}

func (g *Generator) formatActressName(actress models.Actress) string {
	return models.FormatActressName(actress, models.FormatActressNameOptions{
		JapaneseNames:      g.config.ActressLanguageJA,
		FirstNameOrder:     g.config.FirstNameOrder,
		UnknownActress:     g.config.UnknownActressText,
		UnknownActressMode: g.config.UnknownActressMode,
	})
}

func (g *Generator) formatCreditCanonicalName(actress models.Actress) string {
	return models.FormatActressName(actress, models.FormatActressNameOptions{
		JapaneseNames:      g.config.ActressLanguageJA,
		FirstNameOrder:     g.config.FirstNameOrder,
		UnknownActressMode: models.UnknownActressModeSkip,
	})
}
