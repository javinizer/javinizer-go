package r18dev

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type candidateMovieLookup interface {
	LookupMovieByContentID(context.Context, string) (*models.DumpMovie, error)
}

func (s *scraper) localCandidate(ctx context.Context, id string, candidate models.DumpMatch) (*models.ScraperResult, error) {
	lookup, ok := s.dumpLookup.(candidateMovieLookup)
	if !ok {
		return nil, nil
	}
	movie, err := lookup.LookupMovieByContentID(ctx, candidate.ContentID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if !errors.Is(err, models.ErrDumpMiss) {
			logging.Warnf("R18: dump movie lookup for %s failed, trying HTTP: %v", candidate.ContentID, err)
		}
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if movie == nil || movie.ContentID != candidate.ContentID ||
		(candidate.DVDID != "" && candidate.DVDID != movie.DVDID) ||
		(candidate.ServiceCode != "" && candidate.ServiceCode != movie.ServiceCode) {
		return nil, nil
	}
	result := s.resultFromDump(movie)
	if result.ID == "" || (movie.ContentID != id && !remasterid.IsRawCIDShape(id) && !scraperutil.SameMovieID(result.ID, id)) {
		return nil, nil
	}
	guarded, err := guardRemasterResultWithIdentity(id, result, movie.ContentID == id || remasterid.IsRawCIDShape(id))
	if err == nil && s.preferDump(ctx, guarded) {
		return guarded, nil
	}
	return nil, nil
}

func (s *scraper) preferDump(ctx context.Context, result *models.ScraperResult) bool {
	if s.legacyDump {
		return s.dumpFresh(ctx)
	}
	for _, translation := range result.Translations {
		if translation.Language == s.language && translation.Title != "" {
			return s.hasRequiredFields(result) && s.dumpFresh(ctx)
		}
	}
	return false
}

func (s *scraper) dumpFresh(ctx context.Context) bool {
	if s.dumpMaxAgeDays == 0 {
		return true
	}
	date := s.dumpSourceDate.Load()
	if date == nil {
		stats, err := s.dumpLookup.Stats(ctx)
		if err != nil {
			return false
		}
		parsed, err := time.Parse(time.DateOnly, stats.SourceDate)
		if err != nil {
			parsed = time.Time{}
		}
		s.dumpSourceDate.Store(&parsed)
		date = &parsed
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	return !date.IsZero() && !date.After(today) && int(today.Sub(*date)/(24*time.Hour)) <= s.dumpMaxAgeDays
}

func (s *scraper) hasRequiredFields(r *models.ScraperResult) bool {
	for _, key := range s.requiredFields {
		var missing bool
		switch strings.ToLower(key) {
		case "id":
			missing = r.ID == ""
		case "contentid", "content_id":
			missing = r.ContentID == ""
		case "originaltitle", "original_title":
			missing = r.OriginalTitle == ""
		case "description", "plot":
			missing = r.Description == ""
		case "director":
			missing = r.Director == ""
		case "maker", "studio":
			missing = r.Maker == ""
		case "label":
			missing = r.Label == ""
		case "series", "set":
			missing = r.Series == ""
		case "releasedate", "release_date", "premiered":
			missing = r.ReleaseDate == nil
		case "runtime":
			missing = r.Runtime <= 0
		case "coverurl", "cover_url", "cover":
			missing = r.CoverURL == ""
		case "posterurl", "poster_url", "poster":
			missing = r.PosterURL == ""
		case "trailerurl", "trailer_url", "trailer":
			missing = r.TrailerURL == ""
		case "screenshots", "screenshot_url", "screenshoturl":
			missing = len(r.ScreenshotURL) == 0
		case "actresses", "actress":
			missing = len(r.Actresses) == 0
		case "genres", "genre":
			missing = len(r.Genres) == 0
		}
		if missing {
			return false
		}
	}
	return true
}
