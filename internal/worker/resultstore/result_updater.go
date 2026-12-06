package resultstore

import (
	"fmt"
	"reflect"

	"github.com/javinizer/javinizer-go/internal/models"
)

// UpdateFileResult records a result for a file path, adjusting progress counters.
func (rt *ResultTracker) UpdateFileResult(filePath string, result *MovieResult) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.updateFileResultLocked(filePath, result)
}

// MarkPersistedMovie records repository provenance without publishing a result or advancing its revision.
func (rt *ResultTracker) MarkPersistedMovie(filePath, resultID string, revision uint64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if current := rt.Results[filePath]; current != nil && current.ResultID == resultID && current.Revision == revision {
		current.PersistedMovie = true
	}
}

// UpsertFileResultWithProvenance publishes a result and its provenance under
// one lock acquisition.
func (rt *ResultTracker) UpsertFileResultWithProvenance(filePath string, result *MovieResult, prov *ProvenanceData) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.updateFileResultLocked(filePath, result)
	if prov != nil {
		if rt.Provenance == nil {
			rt.Provenance = make(map[string]*ProvenanceData)
		}
		rt.Provenance[filePath] = prov.Clone()
	}
}

func (rt *ResultTracker) updateFileResultLocked(filePath string, result *MovieResult) {
	existing := rt.Results[filePath]
	if existing != nil {
		result.Revision = existing.Revision + 1
		if existing.ResultID != "" {
			result.ResultID = existing.ResultID
		}
	} else {
		result.Revision = 1
	}
	rt.reindexFilePathLocked(filePath, existing, result)
	rt.Results[filePath] = result.Clone()
	rt.applyResultCountersLocked(filePath, existing, result)
}

// SetProvenance records provenance metadata for a file path.
func (rt *ResultTracker) SetProvenance(filePath string, prov *ProvenanceData) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.Provenance == nil {
		rt.Provenance = make(map[string]*ProvenanceData)
	}
	rt.Provenance[filePath] = prov.Clone()
}

// AtomicUpdateFileResult performs a locked read-modify-write on a file result.
func (rt *ResultTracker) AtomicUpdateFileResult(filePath string, updateFn func(*MovieResult) (*MovieResult, error)) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	current, exists := rt.Results[filePath]
	if !exists || current == nil {
		return fmt.Errorf("file result not found: %s", filePath)
	}
	copied := current.Clone()
	updated, err := updateFn(copied)
	if err != nil {
		return err
	}

	updated.Revision = current.Revision + 1
	rt.reindexFilePathLocked(filePath, current, updated)
	rt.Results[filePath] = updated
	rt.applyResultCountersLocked(filePath, current, updated)
	return nil
}

// AtomicUpdateFileResultWithProvenance performs a locked read-modify-write on
// a file result and its provenance in one acquisition.
func (rt *ResultTracker) AtomicUpdateFileResultWithProvenance(filePath string, updateFn func(*MovieResult, *ProvenanceData) (*MovieResult, *ProvenanceData, error)) error {
	return rt.AtomicUpdateFileResultWithProvenanceAfter(filePath, func(prepare func() error) error {
		return prepare()
	}, updateFn)
}

// AtomicUpdateFileResultWithProvenanceAfter stages the update inside transaction
// and publishes only after transaction succeeds.
func (rt *ResultTracker) AtomicUpdateFileResultWithProvenanceAfter(filePath string, transaction func(prepare func() error) error, updateFn func(*MovieResult, *ProvenanceData) (*MovieResult, *ProvenanceData, error)) error {
	var current, curArg, updated *MovieResult
	var provCopy, newProv *ProvenanceData
	var prepareErr error
	called, locked := false, false
	defer func() {
		if locked {
			rt.mu.Unlock()
		}
	}()
	err := transaction(func() error {
		if called {
			prepareErr = fmt.Errorf("file result update prepared more than once: %s", filePath)
			return prepareErr
		}
		called = true
		rt.mu.Lock()
		locked = true
		current = rt.Results[filePath]
		if current == nil {
			prepareErr = fmt.Errorf("file result not found: %s", filePath)
			return prepareErr
		}
		if p := rt.Provenance[filePath]; p != nil {
			provCopy = p.Clone()
		}
		curArg = current.Clone()
		updated, newProv, prepareErr = updateFn(curArg, provCopy)
		return prepareErr
	})
	if err != nil {
		return err
	}
	if prepareErr != nil {
		return prepareErr
	}
	if !called {
		return nil
	}
	if updated == curArg && newProv == provCopy &&
		reflect.DeepEqual(curArg, current) &&
		reflect.DeepEqual(provCopy, rt.Provenance[filePath]) {
		return nil
	}

	updated.Revision = current.Revision + 1
	rt.reindexFilePathLocked(filePath, current, updated)
	rt.Results[filePath] = updated
	rt.applyResultCountersLocked(filePath, current, updated)
	if newProv != nil {
		if rt.Provenance == nil {
			rt.Provenance = make(map[string]*ProvenanceData)
		}
		rt.Provenance[filePath] = newProv.Clone()
	}
	return nil
}

// UpdateMovie atomically updates the movie for a file result.
func (rt *ResultTracker) UpdateMovie(filePath string, movie *models.Movie) error {
	return rt.AtomicUpdateFileResult(filePath, func(current *MovieResult) (*MovieResult, error) {
		current.Movie = movie.Clone()
		current.FileMatchInfo.MovieID = movie.ID
		return current, nil
	})
}

// MarkExcluded marks a file as excluded and adjusts progress counters.
func (rt *ResultTracker) MarkExcluded(filePath string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if existing, ok := rt.Results[filePath]; ok && existing != nil && !rt.Excluded[filePath] {
		switch existing.Status {
		case models.JobStatusCompleted:
			rt.Completed--
		case models.JobStatusFailed:
			rt.Failed--
		case models.JobStatusRunning:
			existing.Status = models.JobStatusCancelled
		}
	}
	rt.Excluded[filePath] = true
	rt.recalculateProgressLocked()
}

// SetFileResultRevision sets the revision counter for a file result.
func (rt *ResultTracker) SetFileResultRevision(filePath string, revision uint64) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	r, ok := rt.Results[filePath]
	if !ok {
		return fmt.Errorf("SetFileResultRevision: file result not found: %s", filePath)
	}
	r.Revision = revision
	return nil
}

// SetFileMatchInfo records match metadata for a single file path.
func (rt *ResultTracker) SetFileMatchInfo(path string, info models.FileMatchInfo) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.FileMatchInfo[path] = info
}

// SetFileMatchInfoMap records match metadata for multiple file paths.
func (rt *ResultTracker) SetFileMatchInfoMap(info map[string]models.FileMatchInfo) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for k, v := range info {
		rt.FileMatchInfo[k] = v
	}
}

// CommitResult atomically writes a result and recalculates progress.
func (rt *ResultTracker) CommitResult(filePath string, result *MovieResult, expectedRevision uint64) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	current := rt.Results[filePath]
	currentRevision := uint64(0)
	if current != nil {
		currentRevision = current.Revision
	}
	if currentRevision != expectedRevision {
		return fmt.Errorf("conflict: expected revision %d, got %d", expectedRevision, currentRevision)
	}
	if info, ok := rt.FileMatchInfo[filePath]; ok {
		result.FileMatchInfo = info
	}
	result.Revision = expectedRevision + 1
	if current != nil && current.ResultID != "" {
		result.ResultID = current.ResultID
	}
	rt.reindexFilePathLocked(filePath, current, result)
	rt.Results[filePath] = result
	rt.recalculateProgressLocked()
	return nil
}
