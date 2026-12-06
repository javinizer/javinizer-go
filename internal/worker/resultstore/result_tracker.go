package resultstore

import (
	"sync"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ResultTracker manages the shared mutable state for result tracking.
// It satisfies the Store interface (and all narrow sub-interfaces) defined in
// store.go.
type ResultTracker struct {
	mu            sync.RWMutex
	Results       map[string]*MovieResult
	Provenance    map[string]*ProvenanceData
	FileMatchInfo map[string]models.FileMatchInfo
	Completed     int
	Failed        int
	TotalFiles    int
	Progress      float64
	Files         []string
	Excluded      map[string]bool
	movieIDIndex  map[string][]string
	resultIDIndex map[string]string
	goneChecker   func() bool
}

// New creates a fully-wired Store with empty result maps, a movie-ID index, a
// result-ID index, and zero progress.
func New(totalFiles int, files []string) Store {
	return &ResultTracker{
		TotalFiles:    totalFiles,
		Files:         files,
		Results:       make(map[string]*MovieResult),
		Provenance:    make(map[string]*ProvenanceData),
		FileMatchInfo: make(map[string]models.FileMatchInfo),
		Excluded:      make(map[string]bool),
		movieIDIndex:  make(map[string][]string),
	}
}

// NewFromSnapshot constructs a Store pre-populated with all persisted fields
// and rebuilds the movie-ID and result-ID indexes from the provided results.
func NewFromSnapshot(
	totalFiles int,
	files []string,
	results map[string]*MovieResult,
	provenance map[string]*ProvenanceData,
	fileMatchInfo map[string]models.FileMatchInfo,
	excluded map[string]bool,
	completed int,
	failed int,
	progress float64,
) Store {
	if results == nil {
		results = make(map[string]*MovieResult)
	}
	ownedProvenance := make(map[string]*ProvenanceData, len(provenance))
	for path, prov := range provenance {
		ownedProvenance[path] = prov.Clone()
	}
	provenance = ownedProvenance
	if fileMatchInfo == nil {
		fileMatchInfo = make(map[string]models.FileMatchInfo)
	}
	if excluded == nil {
		excluded = make(map[string]bool)
	}
	rt := &ResultTracker{
		TotalFiles:    totalFiles,
		Files:         files,
		Results:       results,
		Provenance:    provenance,
		FileMatchInfo: fileMatchInfo,
		Excluded:      excluded,
		Completed:     completed,
		Failed:        failed,
		Progress:      progress,
		movieIDIndex:  make(map[string][]string),
	}
	rt.rebuildIndexesLocked()
	return rt
}

// SetGoneChecker installs the callback consulted by IsGone. Store-only.
func (rt *ResultTracker) SetGoneChecker(fn func() bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.goneChecker = fn
}

// ForceCompleteProgress recalculates progress and, if below 100%, sets it to
// 100%. Store-only.
func (rt *ResultTracker) ForceCompleteProgress() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.recalculateProgressLocked()
	if rt.Progress < 100 {
		rt.Progress = 100
	}
}

// ReplaceResultRaw directly replaces a file's result without recalculating
// progress counters or incrementing revisions, rebuilding both indexes.
func (rt *ResultTracker) ReplaceResultRaw(filePath string, result *MovieResult) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.Results[filePath] = result
	rt.rebuildIndexesLocked()
}

// RawResults returns the internal results map without cloning.
func (rt *ResultTracker) RawResults() map[string]*MovieResult {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.Results
}

// RebuildIndexes performs a full rebuild of both movieIDIndex and resultIDIndex
// from the current Results map. Store-only.
func (rt *ResultTracker) RebuildIndexes() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.rebuildIndexesLocked()
}

// RecalculateProgress recalculates progress counters from the Results map
// without forcing to 100%. Store-only.
func (rt *ResultTracker) RecalculateProgress() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.recalculateProgressLocked()
}

// LoadResultsRaw bulk-replaces the results map and file match info map without
// cloning, recalculating progress, or incrementing revisions. Store-only.
func (rt *ResultTracker) LoadResultsRaw(results map[string]*MovieResult, fileMatchInfo map[string]models.FileMatchInfo) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if results == nil {
		results = make(map[string]*MovieResult)
	}
	if fileMatchInfo == nil {
		fileMatchInfo = make(map[string]models.FileMatchInfo)
	}
	rt.Results = results
	rt.FileMatchInfo = fileMatchInfo
}
