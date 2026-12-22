package matcher

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// URLScraperLister is the narrow interface the URL parser requires from the scraper registry.
type URLScraperLister interface {
	GetAllInstances() []models.Scraper
}

type parsedInput struct {
	ID                 string
	ScraperHint        string
	IsURL              bool
	CompatibleScrapers []string
}

func isNilInterface(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// ParseInput determines if input is a URL or ID and extracts the movie ID.
func ParseInput(input string, registry URLScraperLister) (*parsedInput, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, fmt.Errorf("input cannot be empty")
	}

	var compatibleScrapers []string
	var matchedID string
	var matchedScraper string
	var matched bool

	var claimedButFailed bool
	var firstFailedScraper string
	var firstFailedErr error

	if !isNilInterface(registry) {
		for _, scraper := range registry.GetAllInstances() {
			if scraper == nil || !scraper.IsEnabled() {
				continue
			}
			handler, ok := scraper.(models.URLHandler)
			if !ok || !handler.CanHandleURL(input) {
				continue
			}
			compatibleScrapers = append(compatibleScrapers, scraper.Name())
			if !matched {
				id, err := handler.ExtractIDFromURL(input)
				if err == nil {
					matchedID = id
					matchedScraper = scraper.Name()
					matched = true
				} else if !claimedButFailed {
					claimedButFailed = true
					firstFailedScraper = scraper.Name()
					firstFailedErr = err
				}
			}
		}
	}

	if matched {
		return &parsedInput{
			ID:                 matchedID,
			ScraperHint:        matchedScraper,
			IsURL:              true,
			CompatibleScrapers: compatibleScrapers,
		}, nil
	}

	if claimedButFailed {
		return nil, fmt.Errorf("URL matched scraper %q but extraction failed: %w",
			firstFailedScraper, firstFailedErr)
	}

	return &parsedInput{
		ID:                 input,
		ScraperHint:        "",
		IsURL:              false,
		CompatibleScrapers: nil,
	}, nil
}

func filterScrapersForURL(userScrapers []string, parsed *parsedInput) []string {
	if parsed == nil || !parsed.IsURL || len(parsed.CompatibleScrapers) == 0 {
		return userScrapers
	}

	if len(userScrapers) == 0 {
		return parsed.CompatibleScrapers
	}

	var filtered []string
	for _, userScraper := range userScrapers {
		for _, compatibleScraper := range parsed.CompatibleScrapers {
			if userScraper == compatibleScraper {
				filtered = append(filtered, userScraper)
				break
			}
		}
	}

	if len(filtered) == 0 {
		return parsed.CompatibleScrapers
	}

	return filtered
}

func reorderWithPriority(scrapers []string, priority string) []string {
	if priority == "" {
		return scrapers
	}

	if len(scrapers) == 0 {
		return []string{priority}
	}

	result := []string{priority}
	for _, s := range scrapers {
		if s != priority {
			result = append(result, s)
		}
	}
	return result
}

// CalculateOptimalScrapers determines the optimal scraper list for a given input.
func CalculateOptimalScrapers(
	requestScrapers []string,
	configPriority []string,
	parsed *parsedInput,
) []string {
	scrapersToUse := configPriority
	if len(requestScrapers) > 0 {
		scrapersToUse = requestScrapers
	}

	if parsed == nil || !parsed.IsURL || len(parsed.CompatibleScrapers) == 0 {
		return scrapersToUse
	}

	filteredScrapers := filterScrapersForURL(scrapersToUse, parsed)
	if len(filteredScrapers) > 0 {
		scrapersToUse = filteredScrapers

		if len(requestScrapers) == 0 && len(configPriority) > 0 {
			for _, prioScraper := range configPriority {
				for _, compat := range parsed.CompatibleScrapers {
					if prioScraper == compat {
						scrapersToUse = reorderWithPriority(scrapersToUse, prioScraper)
						return scrapersToUse
					}
				}
			}
		}
	}

	return scrapersToUse
}
