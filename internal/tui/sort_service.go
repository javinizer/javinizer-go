package tui

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

// SortService is the narrow seam between the TUI and the worker/workflow layer.
type SortService interface {
	ProcessFiles(ctx context.Context, files []fileItem, matches map[string]models.FileMatchInfo, opts ProcessorOptions) error

	Wait() error

	Stop()

	SetOptions(opts ProcessorOptions)
	LoadOptions() ProcessorOptions

	SetConfig(cfg TUIProcessorConfig)

	Registry() scrape.ScraperInstanceResolver
}

// ScanService is the narrow seam for directory scanning operations.
type ScanService interface {
	ScanAndMatch(ctx context.Context, directory string, recursive bool) (*ScanResult, error)
}

// ScanResult holds the result of a scan-and-match operation.
type ScanResult struct {
	Files   []models.FileMatchInfo
	Skipped int
}
