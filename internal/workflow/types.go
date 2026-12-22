package workflow

import "errors"

// Sentinel errors for the Compare workflow.
var (
	ErrInvalidPreset = errors.New("invalid preset")

	ErrNFOParseFailed = errors.New("failed to parse NFO")

	ErrScrapeFailed = errors.New("scrape failed")

	ErrScrapeNoResult = errors.New("scrape returned no result")

	ErrScrapeUnavailable = errors.New("scrape sources unavailable")

	ErrMergeFailed = errors.New("merge failed")
)
