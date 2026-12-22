package tui

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
)

// RescanResult holds the structured output of a rescan operation.
type RescanResult struct {
	Files map[string]models.FileMatchInfo

	FileRefs []models.FileMatchInfo

	FileItems []fileItem

	TotalFiles int

	MatchedCount int

	Skipped int

	Err error
}

type rescanController struct {
	scanSvc   ScanService
	recursive bool
}

func newRescanController(svc ScanService, recursive bool) *rescanController {
	return &rescanController{scanSvc: svc, recursive: recursive}
}

func (c *rescanController) Run(path string) RescanResult {
	if c.scanSvc == nil {
		return RescanResult{Err: fmt.Errorf("scan service not initialized")}
	}

	scanResult, err := c.scanSvc.ScanAndMatch(context.Background(), path, c.recursive)
	if err != nil {
		return RescanResult{Err: fmt.Errorf("scan failed: %w", err)}
	}

	return buildScanSummary(path, scanResult)
}

func buildScanSummary(path string, scanResult *ScanResult) RescanResult {
	matchMap, fileRefs := BuildMatchMapFromScanResult(scanResult)

	matchedCount := 0
	for _, mr := range matchMap {
		if mr.MovieID != "" {
			matchedCount++
		}
	}

	return RescanResult{
		Files:        matchMap,
		FileRefs:     fileRefs,
		FileItems:    BuildFileTree(path, fileRefs, matchMap),
		TotalFiles:   len(scanResult.Files),
		MatchedCount: matchedCount,
		Skipped:      scanResult.Skipped,
	}
}
