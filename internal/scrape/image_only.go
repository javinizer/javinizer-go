package scrape

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// onlyImageResults reports whether every successful result came from an
// image-only scraper, i.e. the scrape produced artwork but no metadata.
func onlyImageResults(results []*models.ScraperResult, scrapers []models.Scraper) bool {
	imageOnly := make(map[string]bool)
	for _, s := range scrapers {
		if io, ok := s.(models.ImageOnlyScraper); ok && io.ImageOnly() {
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

// buildImageOnlyError explains a scrape where only image-only scrapers
// succeeded, listing the metadata scrapers' failures when there are any.
func buildImageOnlyError(failures []models.ScraperError) string {
	msg := "No metadata from any scraper (image-only sources returned artwork only)"
	if len(failures) == 0 {
		return msg
	}
	return msg + ": " + strings.TrimPrefix(buildNoResultsError(failures), "No results from any scraper: ")
}

// classifyImageOnlyFailures classifies an image-only outcome. Without any
// metadata scraper failure the movie was simply not found by a metadata source.
func classifyImageOnlyFailures(failures []models.ScraperError) models.ScraperErrorKind {
	if len(failures) == 0 {
		return models.ScraperErrorKindNotFound
	}
	return classifyFailures(failures)
}
