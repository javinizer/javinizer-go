package poster

import (
	"context"
	"fmt"
	"net/url"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

func posterLogSource(rawURL string) string {
	if parsed, err := url.Parse(rawURL); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return "unknown-host"
}

// PosterGenerator generates a poster for a movie during a scrape job.
type PosterGenerator interface {
	GeneratePoster(ctx context.Context, jobID string, movie *models.Movie) error
}

// ScrapePosterGenerator is a domain adapter that sits between the scrape pipeline and the low-level PosterManager.
type ScrapePosterGenerator struct {
	manager   PosterManagerInterface
	userAgent string
	referer   string
	ssrfCheck ssrfCheckFunc
}

// NewScrapePosterGenerator creates a ScrapePosterGenerator backed by the given PosterManager.
func NewScrapePosterGenerator(manager PosterManagerInterface, userAgent string, referer string) *ScrapePosterGenerator {
	return &ScrapePosterGenerator{
		manager:   manager,
		userAgent: userAgent,
		referer:   referer,
	}
}

// WithSSRFCheck returns a copy of the generator that validates download URLs against the given SSRF check.
func (g *ScrapePosterGenerator) WithSSRFCheck(fn ssrfCheckFunc) *ScrapePosterGenerator {
	cp := *g
	cp.ssrfCheck = fn
	return &cp
}

func (g *ScrapePosterGenerator) checkURL(rawURL string) error {
	if g.ssrfCheck == nil {
		return nil
	}
	return g.ssrfCheck(rawURL)
}

// GeneratePoster downloads and stores a poster for the movie, falling back to the cover URL when no poster URL is set.
func (g *ScrapePosterGenerator) GeneratePoster(ctx context.Context, jobID string, movie *models.Movie) error {
	if g.manager == nil || movie == nil {
		return nil
	}

	posterURL := movie.Poster.PosterURL
	if posterURL == "" {
		posterURL = movie.Poster.CoverURL
	}
	if posterURL == "" {
		return fmt.Errorf("no poster or cover URL available")
	}

	fellBackToCover := false
	var result *cropResult
	err := g.checkURL(posterURL)
	if err == nil {
		result, err = g.manager.DownloadFromURL(ctx, jobID, movie.ID, posterURL, g.userAgent, g.referer)
	}
	if err != nil && ctx.Err() == nil && movie.Poster.PosterURL != "" && movie.Poster.CoverURL != "" && movie.Poster.CoverURL != posterURL {
		logging.Warnf("[scrape] Failed to create temp poster for %s (%s): %s, falling back to cover", movie.ID, posterLogSource(posterURL), stripSensitivePaths(err))
		posterURL = movie.Poster.CoverURL
		fellBackToCover = true
		err = g.checkURL(posterURL)
		if err == nil {
			result, err = g.manager.DownloadFromURL(ctx, jobID, movie.ID, posterURL, g.userAgent, g.referer)
		}
	}
	if err != nil {
		sanitizedErr := sanitizedErrorFrom(err)
		logging.Warnf("[scrape] Failed to create temp poster for %s (%s): %s (continuing anyway)", movie.ID, posterLogSource(posterURL), stripSensitivePaths(err))
		return sanitizedErr
	}

	if fellBackToCover {
		movie.Poster.PosterURL = ""
		movie.Poster.ShouldCropPoster = true
	}

	movie.Poster.CroppedPosterURL = result.CroppedURL
	return nil
}

// StagingPosterGenerator splits poster generation into an unlocked network stage and an in-lock promote/commit (POSTER-WRITE-HARDENING P2): the edit lock window never covers a network fetch.
type StagingPosterGenerator interface {
	StagePoster(ctx context.Context, jobID string, movie *models.Movie) (*StagedPoster, error)
	CommitStagedPoster(movie *models.Movie, staged *StagedPoster) error
	DiscardStaged(staged *StagedPoster)
}

// StagePoster resolves the poster URL (poster→cover fallback) and stages the download under a unique identity.
func (g *ScrapePosterGenerator) StagePoster(ctx context.Context, jobID string, movie *models.Movie) (*StagedPoster, error) {
	if g.manager == nil || movie == nil {
		return nil, nil
	}
	posterURL := movie.Poster.PosterURL
	if posterURL == "" {
		posterURL = movie.Poster.CoverURL
	}
	if posterURL == "" {
		return nil, fmt.Errorf("no poster or cover URL available")
	}
	fellBackToCover := false
	var staged *StagedPoster
	err := g.checkURL(posterURL)
	if err == nil {
		staged, err = g.manager.StagePosterDownload(ctx, StagePosterRequest{
			JobID: jobID, PosterID: movie.ID, URL: posterURL,
			UserAgent: g.userAgent, Referer: g.referer,
		})
	}
	if err != nil && ctx.Err() == nil && movie.Poster.PosterURL != "" && movie.Poster.CoverURL != "" && movie.Poster.CoverURL != posterURL {
		logging.Warnf("[scrape] Failed to stage temp poster for %s (%s): %s, falling back to cover", movie.ID, posterLogSource(posterURL), stripSensitivePaths(err))
		posterURL = movie.Poster.CoverURL
		fellBackToCover = true
		err = g.checkURL(posterURL)
		if err == nil {
			staged, err = g.manager.StagePosterDownload(ctx, StagePosterRequest{
				JobID: jobID, PosterID: movie.ID, URL: posterURL,
				UserAgent: g.userAgent, Referer: g.referer,
			})
		}
	}
	if err != nil {
		logging.Warnf("[scrape] Failed to stage temp poster for %s (%s): %s (continuing anyway)", movie.ID, posterLogSource(posterURL), stripSensitivePaths(err))
		return nil, sanitizedErrorFrom(err)
	}
	staged.fellBackToCover = fellBackToCover
	return staged, nil
}

// CommitStagedPoster promotes the staged pair under canonical names and sets the movie's preview pointer.
func (g *ScrapePosterGenerator) CommitStagedPoster(movie *models.Movie, staged *StagedPoster) error {
	if g.manager == nil || movie == nil || staged == nil {
		return nil
	}
	res, err := g.manager.PromoteStagedPoster(staged)
	if err != nil {
		sanitizedErr := sanitizedErrorFrom(err)
		logging.Warnf("[scrape] Failed to promote temp poster for %s: %s (continuing anyway)", movie.ID, stripSensitivePaths(err))
		return sanitizedErr
	}
	if staged.fellBackToCover {
		movie.Poster.PosterURL = ""
		movie.Poster.ShouldCropPoster = true
	}
	movie.Poster.CroppedPosterURL = res.CroppedURL
	return nil
}

// DiscardStaged removes staged residue (declines/cancel paths).
func (g *ScrapePosterGenerator) DiscardStaged(staged *StagedPoster) {
	if g.manager == nil {
		return
	}
	g.manager.DiscardStagedPoster(staged)
}

var _ StagingPosterGenerator = (*ScrapePosterGenerator)(nil)

var _ PosterGenerator = (*ScrapePosterGenerator)(nil)
