package scrape

import (
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
)

func isImageOnly(sc models.Scraper) bool {
	io, ok := sc.(models.ImageOnlyScraper)
	return ok && io.ImageOnly()
}

func allImageOnly(scrapers []models.Scraper) bool {
	for _, sc := range scrapers {
		if !isImageOnly(sc) {
			return false
		}
	}
	return len(scrapers) > 0
}

func noMetadataSourceResult(movieID string, scrapers []models.Scraper, startTime time.Time) *ScrapeResult {
	names := make([]string, 0, len(scrapers))
	for _, sc := range scrapers {
		names = append(names, sc.Name())
	}
	msg := fmt.Sprintf("No metadata scraper selected (artwork-only scrapers: %s)", strings.Join(names, ", "))
	return failedResult(movieID, msg, models.ScraperErrorKindNoMetadataSource, names, startTime)
}

// onlyImageResults reports whether every successful result came from an
// image-only scraper, i.e. the scrape produced artwork but no metadata.
func onlyImageResults(results []*models.ScraperResult, scrapers []models.Scraper) bool {
	imageOnly := make(map[string]bool)
	for _, s := range scrapers {
		if isImageOnly(s) {
			imageOnly[s.Name()] = true
		}
	}
	if len(imageOnly) == 0 {
		return false
	}
	for _, r := range results {
		if !imageOnly[r.Source] {
			return false
		}
	}
	return true
}

func imageOnlyFailedResult(movieID string, failures []models.ScraperError, scrapers []models.Scraper, startTime time.Time) *ScrapeResult {
	imageOnly := make(map[string]bool)
	var metadataScrapers []string
	for _, sc := range scrapers {
		if isImageOnly(sc) {
			imageOnly[sc.Name()] = true
		} else {
			metadataScrapers = append(metadataScrapers, sc.Name())
		}
	}
	var metadataFailures []models.ScraperError
	for _, f := range failures {
		if !imageOnly[f.Scraper] {
			metadataFailures = append(metadataFailures, f)
		}
	}
	msg := buildImageOnlyError(metadataFailures)
	if len(metadataFailures) == 0 {
		return failedResult(movieID, msg, models.ScraperErrorKindNotFound, metadataScrapers, startTime)
	}
	kind := classifyFailures(metadataFailures)
	return failedResult(movieID, msg, kind, failingScrapersForKind(metadataFailures, kind), startTime)
}

// buildImageOnlyError explains a scrape where only image-only scrapers
// succeeded, listing the metadata scrapers' failures when there are any.
func buildImageOnlyError(failures []models.ScraperError) string {
	msg := "No metadata from any scraper (image-only sources returned artwork only)"
	if len(failures) == 0 {
		return msg
	}
	return msg + ": " + strings.TrimPrefix(buildNoResultsError(failures), "No results from any scraper: ")
}
