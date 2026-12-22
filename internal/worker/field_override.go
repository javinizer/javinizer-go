package worker

import (
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

var supportedFieldOverrideKeys = []string{
	"id", "content_id", "title", "display_title", "original_title",
	"description", "director", "maker", "label", "series", "runtime",
	"release_date", "rating_score", "rating_votes", "actresses", "genres",
	"screenshot_urls", "poster_url", "cover_url", "trailer_url",
	"should_crop_poster",
}

var fieldOverrideKeys = func() map[string]struct{} {
	m := make(map[string]struct{}, len(supportedFieldOverrideKeys))
	for _, k := range supportedFieldOverrideKeys {
		m[k] = struct{}{}
	}
	return m
}()

func applyFieldOverride(movie *models.Movie, prov *resultstore.ProvenanceData, fieldKey, source string) error {
	if movie == nil {
		return fmt.Errorf("cannot override field on nil movie")
	}
	if prov == nil {
		return fmt.Errorf("no provenance available for field override")
	}
	if _, ok := fieldOverrideKeys[fieldKey]; !ok {
		return fmt.Errorf("unsupported field: %s", fieldKey)
	}
	result := findScraperResult(prov.ScraperResults, source)
	if result == nil {
		if synth := scrape.ScraperResultFromCachedMovie(movie); synth != nil {
			result = findScraperResult([]*models.ScraperResult{synth}, source)
		}
	}
	if result == nil {
		return fmt.Errorf("source %q did not contribute to this movie", source)
	}

	setFieldSource := func(key string) {
		if prov.FieldSources == nil {
			prov.FieldSources = make(map[string]string)
		}
		prov.FieldSources[key] = source
	}

	switch fieldKey {
	case "id":
		movie.ID = result.ID
	case "content_id":
		movie.ContentID = result.ContentID
	case "title", "display_title":
		movie.Title = result.Title
		movie.DisplayTitle = result.Title
		setFieldSource("title")
		setFieldSource("display_title")
		return nil
	case "original_title":
		movie.OriginalTitle = result.OriginalTitle
	case "description":
		movie.Description = result.Description
	case "director":
		movie.Director = result.Director
	case "maker":
		movie.Maker = result.Maker
	case "label":
		movie.Label = result.Label
	case "series":
		movie.Series = result.Series
	case "runtime":
		movie.Runtime = result.Runtime
	case "release_date":
		movie.ReleaseDate = result.ReleaseDate
		if result.ReleaseDate != nil {
			movie.ReleaseYear = result.ReleaseDate.Year()
		} else {
			movie.ReleaseYear = 0
		}
	case "rating_score":
		movie.RatingScore = 0
		if result.Rating != nil {
			movie.RatingScore = result.Rating.Score
		}
	case "rating_votes":
		movie.RatingVotes = 0
		if result.Rating != nil {
			movie.RatingVotes = result.Rating.Votes
		}
	case "actresses":
		movie.Actresses = actressesFromScraperInfo(result.Actresses)
		setFieldSource("actresses")
		rebuildActressSources(prov, movie.Actresses, source)
		scrape.BuildCreditsFromScrape(movie, prov.ActressSources, prov.ScraperResults)
		return nil
	case "genres":
		if len(result.Genres) == 0 {
			movie.Genres = nil
		} else {
			genres := make([]models.Genre, 0, len(result.Genres))
			for _, name := range result.Genres {
				genres = append(genres, models.Genre{Name: name})
			}
			movie.Genres = genres
		}
	case "screenshot_urls":
		movie.Screenshots = append([]string(nil), result.ScreenshotURL...)
	case "poster_url":
		prevEffective := effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL)
		movie.Poster.PosterURL = result.PosterURL
		clearPosterCropGeometry(movie)
		if effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != prevEffective {
			movie.Poster.CroppedPosterURL = ""
		}
	case "cover_url":
		prevCover := movie.Poster.CoverURL
		movie.Poster.CoverURL = result.CoverURL
		if movie.Poster.PosterURL == "" {
			prevEffective := effectivePosterSourceOf(movie.Poster.PosterURL, prevCover)
			clearPosterCropGeometry(movie)
			if effectivePosterSourceOf(movie.Poster.PosterURL, movie.Poster.CoverURL) != prevEffective {
				movie.Poster.CroppedPosterURL = ""
			}
		}
	case "trailer_url":
		movie.TrailerURL = result.TrailerURL
	case "should_crop_poster":
		movie.Poster.ShouldCropPoster = result.ShouldCropPoster
		clearPosterCropGeometry(movie)
	default:
		return fmt.Errorf("unhandled field: %s", fieldKey)
	}
	setFieldSource(fieldKey)
	return nil
}

func findScraperResult(results []*models.ScraperResult, source string) *models.ScraperResult {
	for _, r := range results {
		if r != nil && r.Source == source {
			return r
		}
	}
	return nil
}

func actressesFromScraperInfo(infos []models.ActressInfo) []models.Actress {
	if len(infos) == 0 {
		return nil
	}
	out := make([]models.Actress, 0, len(infos))
	for _, info := range infos {
		out = append(out, models.Actress{
			DMMID:        info.DMMID,
			FirstName:    info.FirstName,
			LastName:     info.LastName,
			JapaneseName: info.JapaneseName,
			ThumbURL:     info.ThumbURL,
		})
	}
	return out
}

func rebuildActressSources(prov *resultstore.ProvenanceData, actresses []models.Actress, source string) {
	if len(actresses) == 0 {
		prov.ActressSources = nil
		return
	}
	sources := make(map[string]string, len(actresses))
	for _, a := range actresses {
		key := scrape.ActressSourceKey(a)
		if key == "" {
			continue
		}
		sources[key] = source
	}
	if len(sources) == 0 {
		prov.ActressSources = nil
		return
	}
	prov.ActressSources = sources
}
