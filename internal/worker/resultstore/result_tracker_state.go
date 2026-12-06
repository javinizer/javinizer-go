package resultstore

import (
	"strings"

	"github.com/google/uuid"
	"github.com/javinizer/javinizer-go/internal/models"
)

func movieIDsForResult(r *MovieResult) []string {
	if r == nil {
		return nil
	}
	seen := make(map[string]bool)
	var ids []string
	if r.Movie != nil && r.Movie.ID != "" {
		key := indexKey(r.Movie.ID)
		ids = append(ids, r.Movie.ID)
		seen[key] = true
	}
	if r.FileMatchInfo.MovieID != "" {
		fmiKey := indexKey(r.FileMatchInfo.MovieID)
		if !seen[fmiKey] {
			ids = append(ids, r.FileMatchInfo.MovieID)
			seen[fmiKey] = true
		}
	}
	return ids
}

func indexKey(movieID string) string {
	return strings.ToLower(movieID)
}

func (rt *ResultTracker) addToMovieIDIndexLocked(movieID string, filePath string) {
	key := indexKey(movieID)
	rt.movieIDIndex[key] = append(rt.movieIDIndex[key], filePath)
}

func (rt *ResultTracker) removeFromMovieIDIndexLocked(movieID string, filePath string) {
	key := indexKey(movieID)
	paths := rt.movieIDIndex[key]
	for i, p := range paths {
		if p == filePath {
			rt.movieIDIndex[key] = append(paths[:i], paths[i+1:]...)
			if len(rt.movieIDIndex[key]) == 0 {
				delete(rt.movieIDIndex, key)
			}
			return
		}
	}
}

func (rt *ResultTracker) reindexFilePathLocked(filePath string, oldResult, newResult *MovieResult) {
	if oldResult != nil {
		for _, oldID := range movieIDsForResult(oldResult) {
			rt.removeFromMovieIDIndexLocked(oldID, filePath)
		}
		if oldResult.ResultID != "" {
			delete(rt.resultIDIndex, oldResult.ResultID)
		}
	}
	if newResult != nil {
		for _, newID := range movieIDsForResult(newResult) {
			rt.addToMovieIDIndexLocked(newID, filePath)
		}
		if newResult.ResultID != "" {
			if rt.resultIDIndex == nil {
				rt.resultIDIndex = make(map[string]string)
			}
			rt.resultIDIndex[newResult.ResultID] = filePath
		}
	}
}

func (rt *ResultTracker) rebuildIndexesLocked() {
	rt.movieIDIndex = make(map[string][]string, len(rt.Results))
	rt.resultIDIndex = make(map[string]string, len(rt.Results))
	for filePath, result := range rt.Results {
		if result == nil {
			continue
		}
		if result.ResultID == "" {
			result.ResultID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(filePath)).String()
		}
		for _, id := range movieIDsForResult(result) {
			rt.addToMovieIDIndexLocked(id, filePath)
		}
		rt.resultIDIndex[result.ResultID] = filePath
	}
}

func (rt *ResultTracker) updateProgressFromCountersLocked() {
	if rt.TotalFiles == 0 {
		rt.Progress = 100
	} else {
		rt.Progress = float64(rt.Completed+rt.Failed) / float64(rt.TotalFiles) * 100
	}
}

func (rt *ResultTracker) applyResultCountersLocked(filePath string, oldResult, newResult *MovieResult) {
	if !rt.Excluded[filePath] {
		if oldResult != nil {
			switch oldResult.Status {
			case models.JobStatusCompleted:
				rt.Completed--
			case models.JobStatusFailed:
				rt.Failed--
			}
		}
		switch newResult.Status {
		case models.JobStatusCompleted:
			rt.Completed++
		case models.JobStatusFailed:
			rt.Failed++
		}
	}
	if rt.Excluded[filePath] {
		rt.recalculateProgressLocked()
	} else {
		rt.updateProgressFromCountersLocked()
	}
}

func (rt *ResultTracker) recalculateProgressLocked() {
	completed := 0
	failed := 0
	excluded := 0
	for _, isExcluded := range rt.Excluded {
		if isExcluded {
			excluded++
		}
	}
	for filePath, r := range rt.Results {
		if r == nil || rt.Excluded[filePath] {
			continue
		}
		switch r.Status {
		case models.JobStatusCompleted:
			completed++
		case models.JobStatusFailed:
			failed++
		}
	}
	rt.Completed = completed
	rt.Failed = failed
	activeTotal := rt.TotalFiles - excluded
	if activeTotal <= 0 {
		rt.Progress = 100
	} else {
		rt.Progress = float64(completed+failed) / float64(activeTotal) * 100
	}
}

func (rt *ResultTracker) lookupFilePathsForMovieIDLocked(movieID string) []string {
	key := indexKey(movieID)
	return rt.movieIDIndex[key]
}

func (rt *ResultTracker) lookupFilePathForResultIDLocked(resultID string) (string, bool) {
	if rt.resultIDIndex == nil {
		return "", false
	}
	fp, ok := rt.resultIDIndex[resultID]
	return fp, ok
}

func (rt *ResultTracker) cloneResultsLocked() map[string]*MovieResult {
	clone := make(map[string]*MovieResult, len(rt.Results))
	for k, v := range rt.Results {
		if v == nil {
			continue
		}
		clone[k] = v.Clone()
	}
	return clone
}

func (rt *ResultTracker) cloneFileMatchInfoLocked() map[string]models.FileMatchInfo {
	clone := make(map[string]models.FileMatchInfo, len(rt.FileMatchInfo))
	for k, v := range rt.FileMatchInfo {
		clone[k] = v
	}
	return clone
}
