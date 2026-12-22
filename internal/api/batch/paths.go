package batch

import (
	"context"
	"path/filepath"
	"time"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
)

const (
	minScanTimeout = 5 * time.Second
)

func isDirAllowed(fs afero.Fs, dir string, secCfg *core.SecurityNarrowConfig) bool {
	v := core.NewPathValidatorWithUNC(fs, secCfg.AllowedDirectories, secCfg.DeniedDirectories, secCfg.AllowUNC, secCfg.AllowedUNCServers)
	if !v.IsUNCAllowed(dir) {
		return false
	}
	return v.IsDirAllowed(dir)
}

func discoverSiblingPartsWithMetadata(ctx context.Context, files []string, snap *core.RuntimeSnapshot, secCfg *core.SecurityNarrowConfig, scanCfg *core.ScannerNarrowConfig) ([]string, map[string]models.FileMatchInfo) {
	if len(files) == 0 {
		return files, nil
	}

	deps := snap.RT().Deps()
	wf, wfErr := snap.BatchWorkflow("")
	if wfErr != nil {
		logging.Warnf("Failed to create workflow for sibling discovery: %v, using original files only", wfErr)
		return files, nil
	}

	seenPaths := make(map[string]bool)
	fileMatchInfo := make(map[string]models.FileMatchInfo)
	dirsToScan := make(map[string]bool)

	for _, filePath := range files {
		seenPaths[filePath] = true
		dirsToScan[filepath.Dir(filePath)] = true
	}

	fs := deps.GetFs()

	movieIDsToProcess := make(map[string]bool)

	type dirScan struct {
		dir   string
		files []models.FileMatchInfo
	}
	var dirScans []dirScan

	for dir := range dirsToScan {
		if !isDirAllowed(fs, dir, secCfg) {
			logging.Debugf("Skipping sibling discovery in disallowed directory: %s", dir)
			continue
		}

		timeout := time.Duration(scanCfg.ScanTimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = minScanTimeout
		}

		scanResult, err := wf.ScanAndMatch(ctx, workflow.ScanAndMatchCmd{
			Directory:      dir,
			Recursive:      false,
			TimeoutSeconds: int(timeout.Seconds()),
			MaxFiles:       scanCfg.MaxFilesPerScan,
		})
		if err != nil {
			logging.Debugf("Failed to scan directory %s for siblings: %v", dir, err)
			continue
		}

		dirScans = append(dirScans, dirScan{dir: dir, files: scanResult.Files})

		for _, fmi := range scanResult.Files {
			if seenPaths[fmi.Path] {
				fileMatchInfo[fmi.Path] = fmi
				if fmi.IsMultiPart && fmi.MovieID != "" {
					movieIDsToProcess[fmi.MovieID] = true
					logging.Debugf("Detected multi-part file: %s (movie ID: %s, part: %d)",
						fmi.Name, fmi.MovieID, fmi.PartNumber)
				}
			}
		}
	}

	if len(movieIDsToProcess) == 0 {
		return files, fileMatchInfo
	}

	allFiles := make([]string, 0, len(files))
	allFiles = append(allFiles, files...)

	for _, ds := range dirScans {
		for _, fmi := range ds.files {
			if fmi.MovieID != "" && movieIDsToProcess[fmi.MovieID] && fmi.IsMultiPart {
				if !seenPaths[fmi.Path] {
					parent := filepath.Dir(fmi.Path)
					if filepath.Clean(parent) != filepath.Clean(ds.dir) {
						logging.Warnf("Scanner returned file outside scanned directory: %s (expected: %s)", parent, ds.dir)
						continue
					}

					seenPaths[fmi.Path] = true
					allFiles = append(allFiles, fmi.Path)
					logging.Infof("Auto-discovered multi-part sibling: %s (movie ID: %s, part: %d)",
						fmi.Name, fmi.MovieID, fmi.PartNumber)
				}
				fileMatchInfo[fmi.Path] = fmi
			}
		}
	}

	return allFiles, fileMatchInfo
}
