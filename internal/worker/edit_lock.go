package worker

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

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

func (r *keyedMutexRegistry) AcquirePair(a, b string) func() {
	return r.AcquireMany([]string{a, b})
}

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

type familyLocker interface {
	AcquireMany(keys []string) (release func())
}

type movieFamily struct {
	store          resultstore.Store
	locker         familyLocker
	fs             afero.Fs
	tempDir        string
	jobID          string
	promoteWitness func(posterID string) bool
}

func newMovieFamily(store resultstore.Store, locker familyLocker, fs afero.Fs, tempDir, jobID string) *movieFamily {
	return &movieFamily{
		store:   store,
		locker:  locker,
		fs:      fs,
		tempDir: tempDir,
		jobID:   jobID,
	}
}

type familyIdentity struct {
	keys       []string
	witnessIDs []string
	keySeen    map[string]struct{}
	idSeen     map[string]struct{}
}

func newFamilyIdentity() *familyIdentity {
	return &familyIdentity{
		keySeen: make(map[string]struct{}),
		idSeen:  make(map[string]struct{}),
	}
}

func (fi *familyIdentity) addKey(k string) {
	k = strings.TrimSpace(k)
	if k == "" {
		return
	}
	fk := foldLockKey(k)
	if _, dup := fi.keySeen[fk]; dup {
		return
	}
	fi.keySeen[fk] = struct{}{}
	fi.keys = append(fi.keys, k)
}

func (fi *familyIdentity) addWitnessID(id string) {
	id = strings.TrimSpace(id)
	if id == "" || strings.HasPrefix(strings.ToLower(id), "cid:") {
		return
	}
	fk := foldLockKey(id)
	if _, dup := fi.idSeen[fk]; dup {
		return
	}
	fi.idSeen[fk] = struct{}{}
	fi.witnessIDs = append(fi.witnessIDs, id)
}

func (fi *familyIdentity) addAlias(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	fi.addKey(id)
	fi.addWitnessID(id)
}

func (fi *familyIdentity) addMovie(m *models.Movie) {
	if m == nil {
		return
	}
	if id := strings.TrimSpace(m.ID); id != "" {
		fi.addKey(id)
		fi.addWitnessID(id)
	}
	if cid := strings.TrimSpace(m.ContentID); cid != "" {
		fi.addKey("cid:" + cid)
	}
}

func (fi *familyIdentity) addResult(r *resultstore.MovieResult) {
	if r == nil {
		return
	}
	fi.addAlias(r.FileMatchInfo.MovieID)
	fi.addMovie(r.Movie)
}

func (f *movieFamily) identityForMovieID(movieID string, incoming *models.Movie) *familyIdentity {
	fi := newFamilyIdentity()
	fi.addAlias(movieID)
	fi.addMovie(incoming)
	if f != nil && f.store != nil && strings.TrimSpace(movieID) != "" {
		if res, err := f.store.FindMovieResultForMovieID(movieID); err == nil {
			fi.addResult(res)
		}
	}
	return fi
}

func (f *movieFamily) identityForIDs(ids []string, incoming *models.Movie) *familyIdentity {
	fi := newFamilyIdentity()
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		fi.addKey(trimmed)
		if strings.HasPrefix(strings.ToLower(trimmed), "cid:") {
			continue
		}
		fi.addWitnessID(trimmed)
		if f != nil && f.store != nil {
			if res, err := f.store.FindMovieResultForMovieID(trimmed); err == nil {
				fi.addResult(res)
			}
		}
	}
	fi.addMovie(incoming)
	return fi
}

func (f *movieFamily) identityForFile(fi *familyIdentity, filePath string, incoming *models.Movie) {
	if f != nil && f.store != nil && filePath != "" {
		fi.addAlias(f.store.GetCurrentMovieID(filePath))
		if fm, ok := f.store.GetFileMatchInfo(filePath); ok {
			fi.addAlias(fm.MovieID)
		}
		if cur, err := f.store.GetMovieResult(filePath); err == nil {
			fi.addResult(cur)
		}
	}
	fi.addMovie(incoming)
}

func (f *movieFamily) acquire(keys []string) func() {
	if f == nil || f.locker == nil || len(keys) == 0 {
		return func() {}
	}
	return f.locker.AcquireMany(keys)
}

func (f *movieFamily) checkCoreWitness(ids []string) error {
	if f == nil || f.fs == nil || f.tempDir == "" || f.jobID == "" {
		return nil
	}
	for _, id := range ids {
		if err := posterWitnessConflictCore(f.fs, f.tempDir, f.jobID, id); err != nil {
			return err
		}
	}
	return nil
}

func (f *movieFamily) isPromoteWitnessUnresolved(posterID string) bool {
	if f == nil || posterID == "" {
		return false
	}
	if f.promoteWitness != nil {
		return f.promoteWitness(posterID)
	}
	if f.fs == nil || f.tempDir == "" || f.jobID == "" {
		return false
	}
	err := posterWitnessConflict(f.fs, f.tempDir, f.jobID, posterID)
	if err == nil {
		return false
	}
	var cfe *EditAdmissionConflictError
	if !errors.As(err, &cfe) {
		logging.Warnf("poster witness probe failed for %s (%v) — fencing write-back conservatively", posterID, err)
	}
	return true
}

func (f *movieFamily) WithFamily(movieID string, incoming *models.Movie, fn func() error) error {
	fi := f.identityForMovieID(movieID, incoming)
	release := f.acquire(fi.keys)
	defer release()
	return fn()
}

func (f *movieFamily) WithIDs(ids []string, incoming *models.Movie, checkWitness bool, fn func() error) error {
	fi := f.identityForIDs(ids, incoming)
	release := f.acquire(fi.keys)
	defer release()
	if checkWitness {
		if err := f.checkCoreWitness(fi.witnessIDs); err != nil {
			return err
		}
	}
	return fn()
}

func (f *movieFamily) WithOverride(resultID, movieID string, fn func(key string) error) (map[string]uint64, error) {
	key := strings.TrimSpace(movieID)
	if key == "" {
		key = resultID
	}
	for attempt := 0; attempt < 3; attempt++ {
		fi := f.identityForMovieID(key, nil)
		if f != nil && f.store != nil && resultID != "" {
			if res, _, found := f.store.GetFileResultByResultID(resultID); found {
				fi.addResult(res)
			}
		}
		release := f.acquire(fi.keys)
		var revisions map[string]uint64
		err := func() error {
			defer release()
			if e := fn(key); e != nil {
				return e
			}
			revisions = f.Snapshot(key)
			return nil
		}()
		if !errors.Is(err, ErrFamilyRekeyed) {
			return revisions, err
		}
		if f != nil && f.store != nil {
			if res, _, found := f.store.GetFileResultByResultID(resultID); found && res != nil && res.FileMatchInfo.MovieID != "" {
				key = res.FileMatchInfo.MovieID
				continue
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrMovieFamilyEmpty, resultID)
	}
	return nil, fmt.Errorf("%w (retry budget exhausted): %s", ErrFamilyRekeyed, resultID)
}

func (f *movieFamily) WithWriteback(filePath string, incoming *models.Movie, extraIDs []string, fn func() error) error {
	if f == nil || (f.locker == nil && f.promoteWitness == nil && f.fs == nil) {
		return fn()
	}
	fi := newFamilyIdentity()
	f.identityForFile(fi, filePath, incoming)
	for _, id := range extraIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		fi.addKey(trimmed)
		if strings.HasPrefix(strings.ToLower(trimmed), "cid:") {
			continue
		}
		fi.addWitnessID(trimmed)
		if f != nil && f.store != nil {
			if res, err := f.store.FindMovieResultForMovieID(trimmed); err == nil {
				fi.addResult(res)
			}
		}
	}
	release := f.acquire(fi.keys)
	defer release()
	for _, id := range fi.witnessIDs {
		if f.isPromoteWitnessUnresolved(id) {
			return fmt.Errorf("promote witness for %s unresolved", id)
		}
	}
	return fn()
}

func (f *movieFamily) CommitRescrape(
	filePath string,
	result *resultstore.MovieResult,
	expectedRevision uint64,
	siblings map[string]uint64,
	prov *resultstore.ProvenanceData,
	beforeCommit func(),
) (map[string]uint64, error) {
	if f == nil || f.store == nil {
		return nil, fmt.Errorf("movie family store not configured")
	}
	fi := newFamilyIdentity()
	var incoming *models.Movie
	if result != nil {
		incoming = result.Movie
	}
	f.identityForFile(fi, filePath, incoming)
	witnessIDs := newFamilyIdentity()
	if cur, err := f.store.GetMovieResult(filePath); err == nil && cur != nil && cur.Movie != nil {
		witnessIDs.addWitnessID(cur.Movie.ID)
	}
	if incoming != nil {
		witnessIDs.addWitnessID(incoming.ID)
	}
	for fp := range siblings {
		f.identityForFile(fi, fp, nil)
	}
	release := f.acquire(fi.keys)
	defer release()
	if err := f.checkCoreWitness(witnessIDs.witnessIDs); err != nil {
		return nil, err
	}
	if err := commitRescrapeFamily(f.store, filePath, result, expectedRevision, siblings, prov, beforeCommit); err != nil {
		return nil, err
	}
	return f.Snapshot(f.store.GetCurrentMovieID(filePath)), nil
}

func (f *movieFamily) Snapshot(targetID string) map[string]uint64 {
	if f == nil || f.store == nil {
		return nil
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return nil
	}
	snapshot := f.store.SnapshotData()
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
