package resultstore

import (
	"fmt"
	"sort"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ResultSnapshot is a point-in-time clone of all result data.
type ResultSnapshot struct {
	Results       map[string]*MovieResult
	Files         []string
	Excluded      map[string]bool
	FileMatchInfo map[string]models.FileMatchInfo
	Provenance    map[string]*ProvenanceData
	ResultIDIndex map[string]string
}

// ProgressSnapshot holds the progress counters from ResultTracker.
type ProgressSnapshot struct {
	TotalFiles int
	Completed  int
	Failed     int
	Progress   float64
}

// IsGone returns true if the job is deleted or transitioned to a terminal state.
func (rt *ResultTracker) IsGone() bool {
	rt.mu.RLock()
	fn := rt.goneChecker
	rt.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return false
}

// GetFileMatchInfo returns match metadata for a file.
func (rt *ResultTracker) GetFileMatchInfo(filePath string) (models.FileMatchInfo, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	info, ok := rt.FileMatchInfo[filePath]
	return info, ok
}

// GetCurrentMovieID returns the movie ID for a file's current result.
func (rt *ResultTracker) GetCurrentMovieID(filePath string) string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if r := rt.Results[filePath]; r != nil {
		if r.Movie != nil && r.Movie.ID != "" {
			return r.Movie.ID
		}
		return r.FileMatchInfo.MovieID
	}
	return ""
}

// OtherResultUsesMovieID checks if any result OTHER than excludePath uses the given movieID.
func (rt *ResultTracker) OtherResultUsesMovieID(excludePath string, movieID string) bool {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePaths := rt.lookupFilePathsForMovieIDLocked(movieID)
	for _, fp := range filePaths {
		if fp != excludePath {
			return true
		}
	}
	return false
}

// GetMovieResult returns a clone of the MovieResult for a file path.
func (rt *ResultTracker) GetMovieResult(filePath string) (*MovieResult, error) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	result, ok := rt.Results[filePath]
	if !ok || result == nil {
		return nil, fmt.Errorf("file result not found: %s", filePath)
	}
	return result.Clone(), nil
}

// GetProvenance returns provenance metadata for a file path.
func (rt *ResultTracker) GetProvenance(filePath string) *ProvenanceData {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.Provenance == nil {
		return nil
	}
	if p := rt.Provenance[filePath]; p != nil {
		return p.Clone()
	}
	return nil
}

// GetResults returns a flat slice of all non-nil MovieResult clones.
func (rt *ResultTracker) GetResults() []MovieResult {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	results := make([]MovieResult, 0, len(rt.Results))
	for _, v := range rt.Results {
		if v != nil {
			copied := v.Clone()
			results = append(results, *copied)
		}
	}
	return results
}

// GetFiles returns a clone of the file list.
func (rt *ResultTracker) GetFiles() []string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	files := make([]string, len(rt.Files))
	copy(files, rt.Files)
	return files
}

// CloneResults returns a deep clone of the Results map.
func (rt *ResultTracker) CloneResults() map[string]*MovieResult {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.cloneResultsLocked()
}

// CloneFileMatchInfo returns a shallow clone of the FileMatchInfo map.
func (rt *ResultTracker) CloneFileMatchInfo() map[string]models.FileMatchInfo {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.cloneFileMatchInfoLocked()
}

// IsAllExcluded returns true if all files in the result set are excluded.
func (rt *ResultTracker) IsAllExcluded() bool {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.allFilesExcludedLocked()
}

func (rt *ResultTracker) allFilesExcludedLocked() bool {
	if len(rt.Results) == 0 {
		return len(rt.Files) > 0 && len(rt.Excluded) >= len(rt.Files)
	}
	for filePath := range rt.Results {
		if !rt.Excluded[filePath] {
			return false
		}
	}
	return true
}

// FindFileForMovieID resolves a movie ID to its primary file path and revision.
func (rt *ResultTracker) FindFileForMovieID(movieID string) (*FileLookupResult, error) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePaths := rt.lookupFilePathsForMovieIDLocked(movieID)
	if len(filePaths) == 0 {
		return nil, fmt.Errorf("movie ID %q not found in results", movieID)
	}
	sorted := make([]string, len(filePaths))
	copy(sorted, filePaths)
	sort.Strings(sorted)
	foundFilePath := sorted[0]
	result, ok := rt.Results[foundFilePath]
	if !ok || result == nil {
		return nil, fmt.Errorf("result not found for movie ID %q at path %q", movieID, foundFilePath)
	}
	var oldMovieID string
	if result.Movie != nil {
		oldMovieID = result.Movie.ID
	} else {
		oldMovieID = result.FileMatchInfo.MovieID
	}
	return &FileLookupResult{
		FilePath:         foundFilePath,
		OldMovieID:       oldMovieID,
		CapturedRevision: result.Revision,
	}, nil
}

// GetRevision returns the current revision for a file's result.
func (rt *ResultTracker) GetRevision(filePath string) uint64 {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if r := rt.Results[filePath]; r != nil {
		return r.Revision
	}
	return 0
}

// FindFilePathsForMovieID returns all file paths associated with a movie ID.
func (rt *ResultTracker) FindFilePathsForMovieID(movieID string) []string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	paths := rt.lookupFilePathsForMovieIDLocked(movieID)
	if len(paths) == 0 {
		return nil
	}
	cp := make([]string, len(paths))
	copy(cp, paths)
	return cp
}

// FindMovieResultForMovieID returns the MovieResult for the primary file path
// associated with a movie ID.
func (rt *ResultTracker) FindMovieResultForMovieID(movieID string) (*MovieResult, error) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePaths := rt.lookupFilePathsForMovieIDLocked(movieID)
	if len(filePaths) == 0 {
		return nil, fmt.Errorf("movie ID %q not found in results", movieID)
	}
	sorted := make([]string, len(filePaths))
	copy(sorted, filePaths)
	sort.Strings(sorted)
	if r := rt.Results[sorted[0]]; r != nil {
		if r.Movie == nil {
			return nil, fmt.Errorf("no movie result found for movie ID %q at path %q", movieID, sorted[0])
		}
		return r.Clone(), nil
	}
	return nil, fmt.Errorf("no result for movie ID %q at path %q", movieID, sorted[0])
}

// GetMovieResultsForMovieID returns all MovieResults for a given movie ID.
func (rt *ResultTracker) GetMovieResultsForMovieID(movieID string) []*MovieResult {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePaths := rt.lookupFilePathsForMovieIDLocked(movieID)
	results := make([]*MovieResult, 0, len(filePaths))
	for _, fp := range filePaths {
		if r := rt.Results[fp]; r != nil {
			cloned := r.Clone()
			results = append(results, cloned)
		}
	}
	return results
}

// GetFileMatchInfosForMovieID returns FileMatchInfo for all files associated
// with a movie ID.
func (rt *ResultTracker) GetFileMatchInfosForMovieID(movieID string) []models.FileMatchInfo {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePaths := rt.lookupFilePathsForMovieIDLocked(movieID)
	var infos []models.FileMatchInfo
	for _, filePath := range filePaths {
		result := rt.Results[filePath]
		if result != nil {
			infos = append(infos, result.FileMatchInfo)
		}
	}
	return infos
}

// GetFileResultByResultID returns the MovieResult and its file path for
// a given stable ResultID (thread-safe).
func (rt *ResultTracker) GetFileResultByResultID(resultID string) (*MovieResult, string, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	filePath, found := rt.lookupFilePathForResultIDLocked(resultID)
	if !found {
		return nil, "", false
	}
	if r := rt.Results[filePath]; r != nil {
		return r.Clone(), filePath, true
	}
	return nil, "", false
}

// SnapshotForStatus returns a point-in-time snapshot of result data alongside
// progress counters.
func (rt *ResultTracker) SnapshotForStatus() (ResultSnapshot, ProgressSnapshot) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.snapshotDataLocked(), rt.progressSnapshotLocked()
}

// ProgressSnapshot returns only the progress counters without cloning results.
func (rt *ResultTracker) ProgressSnapshot() ProgressSnapshot {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.progressSnapshotLocked()
}

func (rt *ResultTracker) progressSnapshotLocked() ProgressSnapshot {
	return ProgressSnapshot{
		TotalFiles: rt.TotalFiles,
		Completed:  rt.Completed,
		Failed:     rt.Failed,
		Progress:   rt.Progress,
	}
}

// SnapshotData returns a point-in-time clone of all result data.
func (rt *ResultTracker) SnapshotData() ResultSnapshot {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.snapshotDataLocked()
}

func (rt *ResultTracker) snapshotDataLocked() ResultSnapshot {
	return ResultSnapshot{
		Results: rt.cloneResultsLocked(),
		Files: func() []string {
			clone := make([]string, len(rt.Files))
			copy(clone, rt.Files)
			return clone
		}(),
		Excluded: func() map[string]bool {
			clone := make(map[string]bool, len(rt.Excluded))
			for k, v := range rt.Excluded {
				clone[k] = v
			}
			return clone
		}(),
		FileMatchInfo: rt.cloneFileMatchInfoLocked(),
		Provenance: func() map[string]*ProvenanceData {
			clone := make(map[string]*ProvenanceData, len(rt.Provenance))
			for k, v := range rt.Provenance {
				clone[k] = v.Clone()
			}
			return clone
		}(),
		ResultIDIndex: func() map[string]string {
			if rt.resultIDIndex == nil {
				return nil
			}
			clone := make(map[string]string, len(rt.resultIDIndex))
			for k, v := range rt.resultIDIndex {
				clone[k] = v
			}
			return clone
		}(),
	}
}
