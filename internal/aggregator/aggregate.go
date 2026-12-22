package aggregator

import (
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// Aggregate combines multiple scraper results into a single Movie
func (a *Aggregator) Aggregate(results []*models.ScraperResult) (*models.Movie, *AggregateResult, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("Aggregate called on nil Aggregator")
	}
	return a.aggregateWithPriority(results, func(field string) []string {
		return a.resolvedPriorities[field]
	})
}

// AggregateWithPriority combines scraper results into a Movie using a custom scraper priority override.
func (a *Aggregator) AggregateWithPriority(results []*models.ScraperResult, customPriority []string) (*models.Movie, *AggregateResult, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("AggregateWithPriority called on nil Aggregator")
	}
	return a.aggregateWithPriority(results, func(field string) []string {
		if a.cfg != nil && a.cfg.Metadata != nil {
			if fp := a.cfg.Metadata.Priority.PerFieldOverride(toSnakeCase(field)); len(fp) > 0 {
				return fp
			}
		}
		return customPriority
	})
}

type stringFieldSpec struct {
	fieldKey    string
	priorityKey string
	getter      func(*models.ScraperResult) string
	setter      func(*models.Movie, string)
}

var stringFieldSpecs = []stringFieldSpec{
	{"id", "ID", func(r *models.ScraperResult) string { return r.ID }, func(m *models.Movie, v string) { m.ID = foldRemasterDisplayID(v) }},
	{"content_id", "ContentID", func(r *models.ScraperResult) string { return r.ContentID }, func(m *models.Movie, v string) { m.ContentID = v }},
	{"original_title", "OriginalTitle", func(r *models.ScraperResult) string { return r.OriginalTitle }, func(m *models.Movie, v string) { m.OriginalTitle = v }},
	{"description", "Description", func(r *models.ScraperResult) string { return r.Description }, func(m *models.Movie, v string) { m.Description = v }},
	{"director", "Director", func(r *models.ScraperResult) string { return r.Director }, func(m *models.Movie, v string) { m.Director = v }},
	{"maker", "Maker", func(r *models.ScraperResult) string { return r.Maker }, func(m *models.Movie, v string) { m.Maker = v }},
	{"label", "Label", func(r *models.ScraperResult) string { return r.Label }, func(m *models.Movie, v string) { m.Label = v }},
	{"series", "Series", func(r *models.ScraperResult) string { return r.Series }, func(m *models.Movie, v string) { m.Series = v }},
	{"poster_url", "PosterURL", func(r *models.ScraperResult) string { return r.PosterURL }, func(m *models.Movie, v string) { m.Poster.PosterURL = v }},
	{"cover_url", "CoverURL", func(r *models.ScraperResult) string { return r.CoverURL }, func(m *models.Movie, v string) { m.Poster.CoverURL = v }},
	{"trailer_url", "TrailerURL", func(r *models.ScraperResult) string { return r.TrailerURL }, func(m *models.Movie, v string) { m.TrailerURL = v }},
}

func pickByPriority[T any](resultsBySource map[string]*models.ScraperResult, priority []string, extract func(*models.ScraperResult) (T, bool)) (T, string, bool) {
	for _, source := range priority {
		if result, exists := resultsBySource[source]; exists {
			if val, ok := extract(result); ok {
				return val, source, true
			}
		}
	}
	var zero T
	return zero, "", false
}

func assignStringFields(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(field string) []string, fieldSources map[string]string) {
	for _, spec := range stringFieldSpecs {
		if val, source, ok := pickByPriority(resultsBySource, priorityFunc(spec.priorityKey), func(r *models.ScraperResult) (string, bool) {
			v := spec.getter(r)
			return v, v != ""
		}); ok {
			fieldSources[spec.fieldKey] = source
			spec.setter(movie, val)
		}
	}
}

func (a *Aggregator) aggregateWithPriority(results []*models.ScraperResult, priorityFunc func(field string) []string) (*models.Movie, *AggregateResult, error) {
	if a == nil || a.cfg == nil || a.cfg.Metadata == nil {
		return nil, nil, fmt.Errorf("aggregateWithPriority called on Aggregator with nil config")
	}
	if len(results) == 0 {
		return nil, nil, fmt.Errorf("no scraper results to aggregate")
	}

	scraped := &models.Movie{}
	fieldSources := make(map[string]string)

	resultsBySource := make(map[string]*models.ScraperResult)
	for _, result := range results {
		resultsBySource[result.Source] = result
	}

	assignStringFields(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignTitle(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignShouldCropPoster(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignRuntime(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignReleaseDate(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignRating(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignActresses(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignGenres(scraped, resultsBySource, priorityFunc, fieldSources)
	a.assignScreenshots(scraped, resultsBySource, priorityFunc, fieldSources)

	if scraped.ReleaseDate != nil {
		scraped.ReleaseYear = scraped.ReleaseDate.Year()
	}

	a.assignSourceMetadata(scraped, resultsBySource, results, priorityFunc)

	scraped.Translations = a.buildTranslations(results, scraped, priorityFunc)

	if a.wordProcessor != nil {
		a.wordProcessor.applyToMovie(scraped)
	}

	if len(a.cfg.Metadata.RequiredFields) > 0 {
		if err := validateRequiredFieldsScraped(scraped, a.cfg.Metadata.RequiredFields); err != nil {
			return nil, nil, fmt.Errorf("required field validation failed: %w", err)
		}
	}

	now := time.Now().UTC()
	scraped.CreatedAt = now
	scraped.UpdatedAt = now

	result := &AggregateResult{
		FieldSources:       fieldSources,
		ResolvedPriorities: a.resolvedPriorities,
	}

	return scraped, result, nil
}

func (a *Aggregator) assignTitle(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	if title, source, ok := pickByPriority(resultsBySource, priorityFunc("Title"), func(r *models.ScraperResult) (string, bool) {
		return r.Title, r.Title != ""
	}); ok {
		fieldSources["title"] = source
		fieldSources["display_title"] = source
		movie.Title = title
	}
}

func (a *Aggregator) assignShouldCropPoster(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	if crop, source, ok := pickByPriority(resultsBySource, priorityFunc("PosterURL"), func(r *models.ScraperResult) (bool, bool) {
		return r.ShouldCropPoster, r.PosterURL != ""
	}); ok {
		movie.Poster.ShouldCropPoster = crop
		if crop {
			fieldSources["should_crop_poster"] = source
		}
	}
}

func (a *Aggregator) assignRuntime(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	if runtime, source, ok := pickByPriority(resultsBySource, priorityFunc("Runtime"), func(r *models.ScraperResult) (int, bool) {
		return r.Runtime, r.Runtime > 0
	}); ok {
		fieldSources["runtime"] = source
		movie.Runtime = runtime
	}
}

func (a *Aggregator) assignReleaseDate(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	if releaseDate, source, ok := pickByPriority(resultsBySource, priorityFunc("ReleaseDate"), func(r *models.ScraperResult) (*time.Time, bool) {
		return r.ReleaseDate, r.ReleaseDate != nil
	}); ok {
		fieldSources["release_date"] = source
		movie.ReleaseDate = releaseDate
	}
}

func (a *Aggregator) assignRating(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	priority := priorityFunc("Rating")
	ratingScore, ratingVotes, ratingSource, ratingWarning := a.getRatingByPriorityWithSource(resultsBySource, priority)
	movie.RatingScore = ratingScore
	movie.RatingVotes = ratingVotes
	if ratingSource != "" {
		fieldSources["rating_score"] = ratingSource
		fieldSources["rating_votes"] = ratingSource
	}
	if ratingWarning != "" {
		movie.RatingWarning = ratingWarning
	}
}

func (a *Aggregator) assignActresses(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	priority := priorityFunc("Actress")
	movie.Actresses = a.getActressesByPriorityWithSource(resultsBySource, priority, fieldSources)
}

func (a *Aggregator) assignGenres(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	priority := priorityFunc("Genre")
	genreNames, genreSource := a.getGenresByPriorityWithSource(resultsBySource, priority)
	movie.Genres = make([]models.Genre, 0, len(genreNames))
	seen := make(map[string]struct{}, len(genreNames))
	for _, name := range genreNames {
		replacedName := name
		if a.wordProcessor != nil {
			replacedName = a.wordProcessor.Apply(replacedName)
		}
		if a.genreProcessor != nil {
			replacedName = a.genreProcessor.applyReplacement(replacedName)
		}
		replacedName = strings.TrimSpace(replacedName)
		if replacedName == "" {
			continue
		}
		if a.genreProcessor != nil && a.genreProcessor.isIgnored(replacedName) {
			continue
		}
		dedupKey := strings.ToLower(replacedName)
		if _, exists := seen[dedupKey]; exists {
			continue
		}
		seen[dedupKey] = struct{}{}
		movie.Genres = append(movie.Genres, models.Genre{Name: replacedName})
	}
	if genreSource != "" {
		fieldSources["genres"] = genreSource
	}
}

func (a *Aggregator) assignScreenshots(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, priorityFunc func(string) []string, fieldSources map[string]string) {
	priority := priorityFunc("ScreenshotURL")
	movie.Screenshots = a.getScreenshotsByPriorityWithSource(resultsBySource, priority, fieldSources)
}

func (a *Aggregator) assignSourceMetadata(movie *models.Movie, resultsBySource map[string]*models.ScraperResult, results []*models.ScraperResult, priorityFunc func(string) []string) {
	candidates := make([]*models.ScraperResult, 0, len(results))
	for _, source := range priorityFunc("Title") {
		if result, exists := resultsBySource[source]; exists {
			candidates = append(candidates, result)
		}
	}
	candidates = append(candidates, results...)
	chosen := candidates[0]
	for _, result := range candidates {
		if result.Title != "" {
			chosen = result
			break
		}
	}
	movie.SourceName = chosen.Source
	movie.SourceURL = chosen.SourceURL
}

func (a *Aggregator) getRatingByPriorityWithSource(
	results map[string]*models.ScraperResult,
	priority []string,
) (float64, int, string, string) {
	var skipped []string
	for _, source := range priority {
		if result, exists := results[source]; exists {
			if result.Rating != nil && result.Rating.Score > 0 {
				score := result.Rating.Score
				if score < ratingMinValid || score > ratingMaxValid {
					skipped = append(skipped, fmt.Sprintf("%s(%.2f)", source, score))
					continue
				}
				return score, result.Rating.Votes, source, skippedWarning(skipped)
			}
		}
	}
	return 0, 0, "", skippedWarning(skipped)
}

func skippedWarning(skipped []string) string {
	if len(skipped) == 0 {
		return ""
	}
	return fmt.Sprintf("skipped out-of-range rating(s): %s (valid range [%.1f, %.1f])", strings.Join(skipped, ", "), ratingMinValid, ratingMaxValid)
}

func isUnknownActress(info models.ActressInfo, nameKey string, unknownText string) bool {
	if unknownText == "" {
		return false
	}
	return nameKey == unknownText ||
		models.NormalizeActressNameKey(info.JapaneseName) == unknownText ||
		models.NormalizeActressNameKey(info.FirstName) == unknownText ||
		models.NormalizeActressNameKey(info.LastName) == unknownText
}

func resolveNameKey(japaneseName, firstName, lastName string) string {
	if k := models.NormalizeActressNameKey(japaneseName); k != "" {
		return k
	}
	if k := models.NormalizeActressNameKey(firstName + " " + lastName); k != "" {
		return k
	}
	return models.NormalizeActressNameKey(lastName + " " + firstName)
}

func resolveCanonicalNameKey(resolver *aliasResolver, japaneseName, firstName, lastName string) string {
	if resolver != nil {
		if canonical := resolver.CanonicalName(japaneseName, firstName, lastName); canonical != "" {
			if k := models.NormalizeActressNameKey(canonical); k != "" {
				return k
			}
		}
	}
	return resolveNameKey(japaneseName, firstName, lastName)
}

func (a *Aggregator) getActressesByPriorityWithSource(
	results map[string]*models.ScraperResult,
	priority []string,
	fieldSources map[string]string,
) []models.Actress {
	sources := make([]actressSource, 0, len(priority))
	for _, src := range priority {
		if r, ok := results[src]; ok {
			sources = append(sources, actressSource{
				Source:    src,
				Actresses: r.Actresses,
			})
		}
	}

	skipUnknown := false
	unknownText := ""
	if a.cfg != nil {
		skipUnknown = !a.cfg.Metadata.NFO.IsUnknownActressFallback()
		unknownText = a.cfg.Metadata.NFO.UnknownActressText
	}

	opts := actressMergeOptions{
		Priority:      priority,
		SkipUnknown:   skipUnknown,
		UnknownText:   unknownText,
		AliasResolver: a.aliasResolver,
	}

	result := a.actressMerger.Merge(sources, opts)

	if len(result) > 0 && fieldSources != nil {
		for _, src := range priority {
			if r, ok := results[src]; ok && len(r.Actresses) > 0 {
				fieldSources["actresses"] = src
				break
			}
		}
	}

	return result
}

func (a *Aggregator) getGenresByPriorityWithSource(
	results map[string]*models.ScraperResult,
	priority []string,
) ([]string, string) {
	for _, source := range priority {
		if result, exists := results[source]; exists {
			if len(result.Genres) > 0 {
				return result.Genres, source
			}
		}
	}
	return []string{}, ""
}

const (
	ratingMinValid = 0.1
	ratingMaxValid = 10.0
)

func (a *Aggregator) getScreenshotsByPriorityWithSource(
	results map[string]*models.ScraperResult,
	priority []string,
	fieldSources map[string]string,
) []string {
	for _, source := range priority {
		if result, exists := results[source]; exists {
			screenshotCount := len(result.ScreenshotURL)
			if screenshotCount > 0 {
				logging.Debugf("Screenshots: Using %s (%d screenshots)", source, screenshotCount)
				if fieldSources != nil {
					fieldSources["screenshot_urls"] = source
				}
				return result.ScreenshotURL
			}
			logging.Debugf("Screenshots: %s has 0 screenshots, checking next priority", source)
		}
	}
	logging.Debugf("Screenshots: All sources returned empty screenshots")
	return []string{}
}
