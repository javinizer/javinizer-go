package worker

import (
	"sort"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// keyedMutexRegistry provides per-key mutexes with reference-counted eviction
// (POSTER-WRITE-HARDENING D1). Keys are case-folded so an ID's case variants
// contend on the same mutex. Locks are evicted from the map once the last
// holder releases, keeping the registry bounded.
type keyedMutexRegistry struct {
	mu    sync.Mutex
	locks map[string]*keyedMutex
}

type keyedMutex struct {
	mu   sync.Mutex
	refs int
}

func newKeyedMutexRegistry() *keyedMutexRegistry {
	return &keyedMutexRegistry{locks: make(map[string]*keyedMutex)}
}

func foldLockKey(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// Acquire blocks until the mutex for key is held and returns a release
// function. The release function MUST be called exactly once.
func (r *keyedMutexRegistry) Acquire(key string) func() {
	folded := foldLockKey(key)
	r.mu.Lock()
	km, ok := r.locks[folded]
	if !ok {
		km = &keyedMutex{}
		r.locks[folded] = km
	}
	km.refs++
	r.mu.Unlock()

	km.mu.Lock()

	return func() {
		km.mu.Unlock()
		r.mu.Lock()
		km.refs--
		if km.refs == 0 {
			delete(r.locks, folded)
		}
		r.mu.Unlock()
	}
}

// AcquirePair acquires two keys atomically in lexical (folded) order to avoid
// AB-BA deadlock for cross-key operations such as renames (D1 dual-key rule).
// Identical folded keys acquire once.
func (r *keyedMutexRegistry) AcquirePair(a, b string) func() {
	return r.AcquireMany([]string{a, b})
}

// AcquireMany acquires an arbitrary key set atomically: globally sorted
// (folded) order, deduped. This is THE total-order for multi-entity edits —
// family rekeys fold movie-ID + content-ID surfaces onto ONE lock section
// (codex r13: cross-job rows contend on the same registry).
func (r *keyedMutexRegistry) AcquireMany(keys []string) func() {
	folded := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		fk := foldLockKey(k)
		if fk == "" {
			continue
		}
		if _, ok := seen[fk]; ok {
			continue
		}
		seen[fk] = struct{}{}
		folded = append(folded, fk)
	}
	sort.Strings(folded)
	if len(folded) == 0 {
		return func() {}
	}
	releases := make([]func(), 0, len(folded))
	for _, k := range folded {
		releases = append(releases, r.Acquire(k))
	}
	return func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
}

type familyKeyedResultMap struct {
	resultstore.Store
	registry *keyedMutexRegistry
	fs       afero.Fs
	tempDir  string
	jobID    string
}

func (w *familyKeyedResultMap) commitKeys(filePath string, result *resultstore.MovieResult) []string {
	key := w.GetCurrentMovieID(filePath)
	pair := []string{key}
	if fm, ok := w.GetFileMatchInfo(filePath); ok && fm.MovieID != "" && !strings.EqualFold(strings.TrimSpace(fm.MovieID), strings.TrimSpace(key)) {
		pair = append(pair, fm.MovieID)
	}
	if cur, err := w.GetMovieResult(filePath); err == nil && cur != nil && cur.Movie != nil && cur.Movie.ID != "" && !strings.EqualFold(strings.TrimSpace(cur.Movie.ID), strings.TrimSpace(key)) {
		pair = append(pair, cur.Movie.ID)
	}
	if result != nil && result.Movie != nil && result.Movie.ID != "" && !strings.EqualFold(strings.TrimSpace(result.Movie.ID), strings.TrimSpace(key)) {
		pair = append(pair, result.Movie.ID)
	}
	if cur, err := w.GetMovieResult(filePath); err == nil && cur != nil && cur.Movie != nil {
		if cid := strings.TrimSpace(cur.Movie.ContentID); cid != "" {
			pair = append(pair, "cid:"+cid)
		}
	}
	return pair
}

func (w *familyKeyedResultMap) CommitResult(filePath string, result *resultstore.MovieResult, expectedRevision uint64) error {
	_, err := w.CommitRescrape(filePath, result, expectedRevision, nil, nil, nil)
	return err
}

func (w *familyKeyedResultMap) CommitResultAndProvenance(filePath string, result *resultstore.MovieResult, expectedRevision uint64, prov *resultstore.ProvenanceData) error {
	_, err := w.CommitRescrape(filePath, result, expectedRevision, nil, prov, nil)
	return err
}

func (w *familyKeyedResultMap) CommitFamilyAndProvenance(filePath string, result *resultstore.MovieResult, expectedRevision uint64, siblings map[string]uint64, prov *resultstore.ProvenanceData, beforeCommit func()) error {
	_, err := w.CommitRescrape(filePath, result, expectedRevision, siblings, prov, beforeCommit)
	return err
}

func (w *familyKeyedResultMap) CommitRescrape(filePath string, result *resultstore.MovieResult, expectedRevision uint64, siblings map[string]uint64, prov *resultstore.ProvenanceData, beforeCommit func()) (map[string]uint64, error) {
	keys := w.commitKeys(filePath, result)
	for fp := range siblings {
		keys = append(keys, w.commitKeys(fp, nil)...)
	}
	release := w.registry.AcquireMany(keys)
	defer release()
	if w.fs != nil {
		seen := map[string]struct{}{}
		var storedID string
		if cur, err := w.GetMovieResult(filePath); err == nil && cur != nil && cur.Movie != nil {
			storedID = strings.TrimSpace(cur.Movie.ID)
		}
		var newID string
		if result != nil && result.Movie != nil {
			newID = strings.TrimSpace(result.Movie.ID)
		}
		for _, pid := range []string{storedID, newID} {
			if pid == "" {
				continue
			}
			if _, dup := seen[strings.ToLower(pid)]; dup {
				continue
			}
			seen[strings.ToLower(pid)] = struct{}{}
			if err := posterWitnessConflictCore(w.fs, w.tempDir, w.jobID, pid); err != nil {
				return nil, err
			}
		}
	}
	if err := commitRescrapeFamily(w.Store, filePath, result, expectedRevision, siblings, prov, beforeCommit); err != nil {
		return nil, err
	}
	return familyRevisionSnapshotFromResultMap(w.Store, filePath), nil
}

func familyRevisionSnapshotFromResultMap(rm resultstore.Store, filePath string) map[string]uint64 {
	if rm == nil {
		return nil
	}
	targetID := strings.TrimSpace(rm.GetCurrentMovieID(filePath))
	if targetID == "" {
		return nil
	}
	snapshot := rm.SnapshotData()
	revisions := make(map[string]uint64)
	for _, result := range snapshot.Results {
		if result == nil || result.ResultID == "" {
			continue
		}
		canonicalID := ""
		if result.Movie != nil {
			canonicalID = strings.TrimSpace(result.Movie.ID)
		}
		aliasID := strings.TrimSpace(result.FileMatchInfo.MovieID)
		if !strings.EqualFold(canonicalID, targetID) && !strings.EqualFold(aliasID, targetID) {
			continue
		}
		revisions[result.ResultID] = result.Revision
	}
	return revisions
}
