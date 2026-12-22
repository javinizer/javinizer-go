package scanner

import (
	"context"
	"os"
)

// ScannerInterface defines the contract for filesystem video file discovery.
type ScannerInterface interface {
	Scan(rootPath string) (*ScanResult, error)

	ScanWithFilter(ctx context.Context, rootPath string, maxFiles int, filter string) (*ScanResult, error)

	ScanSingle(path string) (*ScanResult, error)

	ScanSingleFromHandle(dir *os.File, canonicalPath string) (*ScanResult, error)
}

var _ ScannerInterface = (*Scanner)(nil)
