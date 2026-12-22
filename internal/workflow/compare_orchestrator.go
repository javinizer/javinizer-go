package workflow

import (
	"context"
	"errors"
	"fmt"
	"github.com/javinizer/javinizer-go/internal/models"
	"os"
	"path/filepath"
	"slices"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/spf13/afero"
)

type compareOrchestrator interface {
	Execute(ctx context.Context, cmd CompareCmd) (*CompareResult, error)
}

type compareOrchImpl struct {
	fs      afero.Fs
	scraper scrape.ScraperInterface
	logger  logging.Logger
}

var _ compareOrchestrator = (*compareOrchImpl)(nil)

func newCompareOrchestrator(fs afero.Fs, scraper scrape.ScraperInterface, logger logging.Logger) compareOrchestrator {
	return &compareOrchImpl{
		fs:      fs,
		scraper: scraper,
		logger:  logger,
	}
}

func (o *compareOrchImpl) Execute(ctx context.Context, cmd CompareCmd) (*CompareResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if cmd.MovieID == "" {
		return nil, fmt.Errorf("movie_id is required for comparison")
	}
	if cmd.NFOPath == "" {
		return nil, fmt.Errorf("nfo_path is required for comparison")
	}

	result := &CompareResult{}

	if o.fs == nil {
		return nil, fmt.Errorf("filesystem not configured")
	}
	parseResult, parseErr := nfo.ParseNFO(o.fs, cmd.NFOPath)
	if parseErr != nil {
		if errors.Is(parseErr, os.ErrNotExist) {
			resolveLogger(o.logger).Debugf("[workflow] Compare: NFO not found at %s", cmd.NFOPath)
			result.NFOExists = false
		} else {
			return nil, fmt.Errorf("%w: %s", ErrNFOParseFailed, parseErr.Error())
		}
	} else {
		result.NFOExists = true
		result.NFOData = parseResult.Movie
		result.NFOPath = filepath.Base(cmd.NFOPath)
	}

	if o.scraper == nil {
		return nil, fmt.Errorf("workflow scraper not configured (scraper was nil at construction)")
	}
	scrapeResult, scrapeErr := o.scraper.Scrape(ctx, scrape.ScrapeCmd{
		MovieID:          cmd.MovieID,
		SelectedScrapers: cmd.SelectedScrapers,
		ForceRefresh:     true,
	})
	if scrapeErr != nil {
		return nil, fmt.Errorf("%w for %s: %s", ErrScrapeFailed, cmd.MovieID, scrapeErr.Error())
	}
	if scrapeResult == nil || scrapeResult.Movie == nil {
		if scrapeResult != nil && scrapeResult.FailureKind == models.ScraperErrorKindUnavailable {
			return nil, fmt.Errorf("%w for %s", ErrScrapeUnavailable, cmd.MovieID)
		}
		return nil, fmt.Errorf("%w for %s", ErrScrapeNoResult, cmd.MovieID)
	}
	result.ScrapedData = scrapeResult.Movie

	if !result.NFOExists || result.NFOData == nil {
		result.Movie = result.ScrapedData
		return result, nil
	}

	scalarStrategy := cmd.ScalarStrategy
	mergeArrays := cmd.ArrayStrategy

	nfoForMerge := *result.NFOData
	links, _ := nfoForMerge.NFOActorLinks()
	if slices.ContainsFunc(links, func(row []models.ActorPresentationLink) bool { return len(row) > 0 }) {
		resolveLogger(o.logger).Warnf("[workflow] Compare shows NFO presentation without validating credit links; Apply will validate the authoritative cast before publication")
	}
	nfoForMerge.SetNFOActorLinks(nil)
	nfo.RemapParsedNFOTitleForMerge(&nfoForMerge, result.ScrapedData.Title)
	mergeResult, mergeErr := nfo.MergeMovieMetadataWithOptions(result.ScrapedData, &nfoForMerge, scalarStrategy, mergeArrays)
	if mergeErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrMergeFailed, mergeErr)
	}

	result.Movie = mergeResult.Merged
	result.MergeStats = &mergeResult.Stats

	result.Differences = identifyDifferences(result.NFOData, result.ScrapedData, result.Movie)

	return result, nil
}

type noOpCompareOrchestrator struct{}

var _ compareOrchestrator = (*noOpCompareOrchestrator)(nil)

func (noOpCompareOrchestrator) Execute(_ context.Context, _ CompareCmd) (*CompareResult, error) {
	return nil, fmt.Errorf("compare not configured")
}
