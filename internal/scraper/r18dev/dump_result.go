package r18dev

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/remasterid"
)

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func (s *scraper) resultFromDump(d *models.DumpMovie) *models.ScraperResult {
	movieID := resolveMovieID(d.DVDID, d.ContentID)

	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: baseURL + "/videos/vod/movies/detail/-/combined=" + d.ContentID + "/json",
		Language:  s.language,
		ID:        movieID,
		ContentID: d.ContentID,
		Runtime:   d.Runtime,
	}

	fields := dumpLocalizedFields(d)
	result.Translations = buildLocalizedTranslations(s.Name(), fields)
	applyLocalizedStrings(s.language, fields, result)
	result.ReleaseDate = parseReleaseDate(d.ReleaseDate)
	s.resolveDumpActresses(d, result)
	s.resolveDumpGenres(d, result)
	s.resolveDumpMediaURLs(d, result)

	return result
}

func dumpLocalizedFields(d *models.DumpMovie) localizedMovieFields {
	fields := localizedMovieFields{
		TitleEn:       d.TitleEn,
		TitleJa:       d.TitleJa,
		DescriptionEn: d.CommentEn,
		DescriptionJa: d.CommentJa,
	}
	if d.Director != nil {
		fields.DirectorEn, fields.DirectorJa = resolveDirectorPair(d.Director.NameRomaji, d.Director.NameKanji)
	}
	if d.Maker != nil {
		fields.MakerEn = d.Maker.NameEn
		fields.MakerJa = d.Maker.NameJa
	}
	if d.Label != nil {
		fields.LabelEn = d.Label.NameEn
		fields.LabelJa = d.Label.NameJa
	}
	if d.Series != nil {
		fields.SeriesEn = d.Series.NameEn
		fields.SeriesJa = d.Series.NameJa
	}
	return fields
}

func (s *scraper) resolveDumpActresses(d *models.DumpMovie, result *models.ScraperResult) {
	result.Actresses = make([]models.ActressInfo, 0, len(d.Actresses))
	refs := make([]string, 0, min(len(d.Actresses), 65))
	for _, a := range d.Actresses {
		if len(refs) < 65 {
			refs = append(refs, a.ID)
		}
		result.Actresses = append(result.Actresses, buildActressInfo(atoiSafe(a.ID), a.ImageURL, a.NameRomaji, a.NameKanji))
	}
	result.SetR18DumpActorReferences(refs)
}

func (s *scraper) resolveDumpGenres(d *models.DumpMovie, result *models.ScraperResult) {
	result.Genres = make([]string, 0, len(d.Categories))
	for _, c := range d.Categories {
		if name := selectLocalizedGenre(s.language, c.NameEn, c.NameJa, ""); name != "" {
			result.Genres = append(result.Genres, name)
		}
	}
}

func (s *scraper) resolveDumpMediaURLs(d *models.DumpMovie, result *models.ScraperResult) {
	coverURL := r18devdump.NormalizeDumpURL(d.JacketFullURL)
	if coverURL != "" {
		coverURL = imageutil.NormalizeDMMScreenshotURL(coverURL)
		coverURL = imageutil.UpgradeCoverResolution(coverURL)
		coverURL = imageutil.UpgradeDMMCoverCDN(coverURL)
		result.CoverURL = coverURL
	}

	if coverURL != "" {
		result.PosterURL = coverURL
		result.ShouldCropPoster = true
	} else if posterURL := r18devdump.NormalizeDumpURL(d.JacketThumbURL); posterURL != "" {
		posterURL = imageutil.NormalizeDMMScreenshotURL(posterURL)
		posterURL = imageutil.UpgradeDMMCoverCDN(posterURL)
		result.PosterURL = posterURL
	}

	for _, rel := range r18devdump.ExpandGallery(d.GalleryFirst, d.GalleryLast) {
		if u := r18devdump.NormalizeDumpURL(rel); u != "" {
			result.ScreenshotURL = append(result.ScreenshotURL, imageutil.NormalizeDMMScreenshotURL(u))
		}
	}

	if d.TrailerURL != "" {
		result.TrailerURL = d.TrailerURL
	} else if d.SampleURL != "" {
		result.TrailerURL = d.SampleURL
	}
}

func (s *scraper) searchFromDump(ctx context.Context, id string) (*models.ScraperResult, []models.DumpMatch) {
	if s.dumpLookup == nil {
		return nil, nil
	}
	movie, err := s.dumpLookup.LookupMovie(ctx, id)
	if err != nil {
		switch {
		case errors.Is(err, models.ErrDumpMiss):
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			logging.Debugf("R18: dump lookup cancelled for %s: %v", id, err)
			return nil, nil
		default:
			logging.Warnf("R18: dump lookup error for %s, falling back to HTTP: %v", id, err)
			return nil, nil
		}

		matches, mErr := s.dumpLookup.MatchByDisplayID(ctx, id)
		if mErr != nil || len(matches) == 0 {
			switch {
			case mErr == nil || errors.Is(mErr, models.ErrDumpMiss):
				logging.Debugf("R18: dump lookup miss for %s, falling back to HTTP", id)
			case errors.Is(mErr, context.Canceled), errors.Is(mErr, context.DeadlineExceeded):
				logging.Debugf("R18: dump candidate lookup cancelled for %s: %v", id, mErr)
			default:
				logging.Warnf("R18: dump candidate lookup error for %s, falling back to HTTP: %v", id, mErr)
			}
			return nil, nil
		}
		candidates := make([]models.DumpMatch, 0, len(matches))
		for _, m := range matches {
			if m.ContentID == "" {
				continue
			}
			candidates = append(candidates, m)
		}
		if len(candidates) == 0 {
			return nil, nil
		}
		all := r18devdump.ContentIDCandidates(id)
		markerQuery := false
		if marker, _ := classifyRemaster(id); marker != "" {
			all = remasterContentIDCandidates(id)
			markerQuery = true
		}
		trusted := len(all) >= len(candidates)
		if trusted {
			for i, c := range candidates {
				if !r18devdump.ContentIDsEqualFold(c.ContentID, all[i]) && (!markerQuery || !remasterid.RawCIDEqual(c.ContentID, all[i])) {
					trusted = false
					break
				}
			}
		}
		if !trusted {
			logging.Debugf("R18: dump candidates for %s are not a canonical prefix, falling back to HTTP", id)
			return nil, nil
		}
		logging.Debugf("R18: dump candidates for %s -> %s (+%d more)", id, candidates[0].ContentID, len(candidates)-1)
		return nil, candidates
	}
	if marker, _ := classifyRemaster(id); marker != "" && movie.ContentID != strings.TrimSpace(id) && !remasterid.IsRawCIDShape(id) && movie.DVDID != "" && !remasterid.DisplayIDsMatch(movie.DVDID, id) {
		return nil, nil
	}
	logging.Debugf("R18: dump lookup resolved %s -> %s", id, movie.ContentID)
	return s.resultFromDump(movie), nil
}
