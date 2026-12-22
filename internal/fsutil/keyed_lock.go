package fsutil

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/spf13/afero"
	"golang.org/x/text/unicode/norm"
)

// KeyedLockRegistry provides per-key RWMutexes with reference-counted eviction.
type KeyedLockRegistry struct {
	mu        sync.Mutex
	locks     map[string]*keyedLock
	fold      func(string) string
	skipEmpty bool
}

type keyedLock struct {
	mu   sync.RWMutex
	refs int
}

// NewKeyedLockRegistry returns an empty registry.
func NewKeyedLockRegistry() *KeyedLockRegistry {
	return &KeyedLockRegistry{locks: make(map[string]*keyedLock)}
}

// NewKeyedLockRegistryWithNormalizer returns an empty registry using fold to normalize keys and, when skipEmpty is true, ignoring empty folded keys in AcquireMany.
func NewKeyedLockRegistryWithNormalizer(fold func(string) string, skipEmpty bool) *KeyedLockRegistry {
	return &KeyedLockRegistry{
		locks:     make(map[string]*keyedLock),
		fold:      fold,
		skipEmpty: skipEmpty,
	}
}

func (r *KeyedLockRegistry) foldKey(s string) string {
	if r.fold != nil {
		return r.fold(s)
	}
	return foldKeyedLock(s)
}

func foldKeyedLock(s string) string {
	return norm.NFC.String(strings.ToUpper(strings.ToLower(normalizeDestPath(s))))
}

// PathBackslashesAreSeparators is the path-separator seam used by destination keys and keyed locks.
var PathBackslashesAreSeparators = runtime.GOOS == "windows"

type caseSensitivityProbe func(root string) (bool, error)

// CaseSensitiveProbe is the process-wide probe seam.
var CaseSensitiveProbe caseSensitivityProbe = defaultCaseSensitiveProbe

const caseProbeMaxAttempts = 8

type probeFlight struct {
	done   chan struct{}
	result bool
}

var (
	caseSensitivityCacheMu  sync.Mutex
	caseSensitivityCache    = make(map[string]bool)
	caseSensitivityInflight = make(map[string]*probeFlight)
	caseProbeOrdinal        atomic.Uint64
	caseProbeRandReader     io.Reader = cryptorand.Reader
)

func resetProbeCache(mu *sync.Mutex, cache *map[string]bool, inflight *map[string]*probeFlight) {
	mu.Lock()
	*cache = make(map[string]bool)
	*inflight = make(map[string]*probeFlight)
	mu.Unlock()
}

func singleFlightProbe(mu *sync.Mutex, cache map[string]bool, inflight map[string]*probeFlight, root string, probe caseSensitivityProbe, nilDefault, errDefault bool) bool {
	root = cleanProbeRoot(root)
	mu.Lock()
	if result, ok := cache[root]; ok {
		mu.Unlock()
		return result
	}
	if flight, ok := inflight[root]; ok {
		mu.Unlock()
		<-flight.done
		return flight.result
	}
	flight := &probeFlight{done: make(chan struct{})}
	inflight[root] = flight
	mu.Unlock()

	result := errDefault
	definitive := false
	if probe == nil {
		result = nilDefault
		definitive = true
	} else if probed, err := probe(root); err == nil {
		result = probed
		definitive = true
	}

	mu.Lock()
	defer mu.Unlock()
	if definitive {
		if _, ok := cache[root]; !ok {
			cache[root] = result
		}
	}
	if inflight[root] == flight {
		delete(inflight, root)
	}
	flight.result = result
	close(flight.done)
	return result
}

func cachedProbeResult(mu *sync.Mutex, cache map[string]bool, root string, missDefault bool) (bool, bool) {
	mu.Lock()
	defer mu.Unlock()
	if result, ok := cache[root]; ok {
		return result, true
	}
	return missDefault, false
}

// ResetCaseSensitivityCache clears the cached case-sensitivity probes and in-flight slots (primarily for tests).
func ResetCaseSensitivityCache() {
	resetProbeCache(&caseSensitivityCacheMu, &caseSensitivityCache, &caseSensitivityInflight)
}

// IsCaseSensitiveRoot reports the cached case behavior for root using a single-flight probe per root with no mutex-held IO.
func IsCaseSensitiveRoot(root string) bool {
	return singleFlightProbe(&caseSensitivityCacheMu, caseSensitivityCache, caseSensitivityInflight, root, CaseSensitiveProbe, false, true)
}

// DestKey canonicalizes p according to its destination root's filesystem semantics.
func DestKey(p string) string {
	return DestKeyForRoot(destinationProbeRoot(p), p)
}

func destKeyInsensitive(s string) string {
	return strings.Map(unicode.ToUpper, s)
}

// DestKeyForRoot is DestKey with an explicit root.
func DestKeyForRoot(root, p string) string {
	posture := destKeyPosture{normInsensitive: IsNormalizationInsensitiveRoot(root)}
	posture.caseSensitive = IsCaseSensitiveRoot(root)
	return posture.key(p)
}

type destKeyPosture struct {
	caseSensitive   bool
	normInsensitive bool
}

func (p destKeyPosture) key(s string) string {
	s = normalizeDestPath(s)
	if !p.caseSensitive {
		s = destKeyInsensitive(s)
	}
	if p.normInsensitive {
		s = norm.NFC.String(s)
	}
	return s
}

// DestKeyResolver freezes per-root fold postures for a single pass so transient probe errors cannot split one destination's spellings across buckets.
type DestKeyResolver struct {
	postures map[string]destKeyPosture
}

// NewDestKeyResolver returns an empty resolver.
func NewDestKeyResolver() *DestKeyResolver {
	return &DestKeyResolver{postures: make(map[string]destKeyPosture)}
}

// Key canonicalizes p like DestKey, caching the root's posture in r.
func (r *DestKeyResolver) Key(p string) string {
	root := destinationProbeRoot(p)
	posture, ok := r.postures[root]
	if !ok {
		posture = destKeyPosture{normInsensitive: IsNormalizationInsensitiveRoot(root)}
		posture.caseSensitive = IsCaseSensitiveRoot(root)
		r.postures[root] = posture
	}
	return posture.key(p)
}

// KeyNonProbing derives p's key without filesystem writes, reading definitive process caches and falling back to case-/normalization-sensitive.
func (r *DestKeyResolver) KeyNonProbing(p string) string {
	root := destinationProbeRoot(p)
	if posture, ok := r.postures[root]; ok {
		return posture.key(p)
	}
	caseSensitive, _ := cachedCaseSensitivity(root)
	normInsensitive, _ := cachedNormalizationInsensitivity(root)
	posture := destKeyPosture{caseSensitive: caseSensitive, normInsensitive: normInsensitive}
	r.postures[root] = posture
	return posture.key(p)
}

func cachedCaseSensitivity(root string) (sensitive, definitive bool) {
	return cachedProbeResult(&caseSensitivityCacheMu, caseSensitivityCache, root, true)
}

func cachedNormalizationInsensitivity(root string) (insensitive, definitive bool) {
	return cachedProbeResult(&normalizationCacheMu, normalizationCache, root, false)
}

// NormalizationProbe is the process-wide Unicode-normalization probe seam.
var NormalizationProbe caseSensitivityProbe = defaultNormalizationInsensitiveProbe

var (
	normalizationCacheMu  sync.Mutex
	normalizationCache    = make(map[string]bool)
	normalizationInflight = make(map[string]*probeFlight)
)

// ResetNormalizationCache clears the cached normalization probes and in-flight slots (primarily for tests).
func ResetNormalizationCache() {
	resetProbeCache(&normalizationCacheMu, &normalizationCache, &normalizationInflight)
}

// IsNormalizationInsensitiveRoot reports whether root aliases NFD and NFC spellings, using the same single-flight, uncached-error caching contract as IsCaseSensitiveRoot.
func IsNormalizationInsensitiveRoot(root string) bool {
	return singleFlightProbe(&normalizationCacheMu, normalizationCache, normalizationInflight, root, NormalizationProbe, true, false)
}

func normProbeName() string {
	return ".javinizer_norm_probe_" + caseProbeToken() + "_a\u0308"
}

func defaultNormalizationInsensitiveProbe(root string) (bool, error) {
	return probeNormalizationInsensitive(osCaseProbeOps, root)
}

var probeSameFile = os.SameFile

func runAlternateNameProbe(ops caseProbeOps, root string, makeName func() string, altName func(string) string, expectSame bool) (bool, error) {
	for attempt := 0; ; attempt++ {
		name := makeName()
		path := filepath.Join(root, name)
		file, err := ops.openFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) && attempt+1 < caseProbeMaxAttempts {
				continue
			}
			return false, err
		}
		alternatePath := filepath.Join(root, altName(name))
		created, sErr := file.Stat()
		closeErr := file.Close()
		cleanup := func() error { return boundProbeCleanup(ops, path, created) }
		if closeErr != nil {
			_ = cleanup()
			return false, closeErr
		}
		if sErr != nil {
			_ = cleanup()
			return false, sErr
		}

		matched := false
		if altInfo, statErr := ops.stat(alternatePath); statErr == nil {
			matched = probeSameFile(created, altInfo)
		} else if !os.IsNotExist(statErr) {
			_ = cleanup()
			return false, statErr
		}
		if err := cleanup(); err != nil {
			return false, err
		}
		return matched == expectSame, nil
	}
}

func probeNormalizationInsensitive(ops caseProbeOps, root string) (bool, error) {
	return runAlternateNameProbe(ops, root, normProbeName, norm.NFC.String, true)
}

func normalizeDestPath(p string) string {
	s := p
	if PathBackslashesAreSeparators {
		s = strings.ReplaceAll(s, "\\", "/")
	}
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(s)))
}

var probeRootStat = os.Stat

func destinationProbeRoot(p string) string {
	root := filepath.Dir(filepath.FromSlash(normalizeDestPath(p)))
	for {
		if info, err := probeRootStat(root); err == nil && info.IsDir() {
			return cleanProbeRoot(root)
		}
		parent := filepath.Dir(root)
		if parent == root {
			return cleanProbeRoot(root)
		}
		root = parent
	}
}

func cleanProbeRoot(root string) string {
	if PathBackslashesAreSeparators {
		root = strings.ReplaceAll(root, "\\", "/")
	}
	if root == "" {
		root = "."
	}
	root = filepath.Clean(filepath.FromSlash(root))
	absolute, _ := filepath.Abs(root)
	return filepath.Clean(absolute)
}

type caseProbeFile interface {
	Stat() (os.FileInfo, error)
	Close() error
}

type caseProbeOps struct {
	openFile func(string, int, os.FileMode) (caseProbeFile, error)
	stat     func(string) (os.FileInfo, error)
	rename   func(oldPath, newPath string) error
	remove   func(string) error
}

var osCaseProbeOps = caseProbeOps{
	openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
		return os.OpenFile(name, flag, perm)
	},
	stat:   os.Stat,
	rename: probeRenameNoReplace,
	remove: os.Remove,
}

func probeRenameNoReplace(oldPath, newPath string) error {
	return PublishNoReplace(afero.NewOsFs(), oldPath, newPath)
}

const probeCleanupScratchSuffix = ".cleanup"

func checkProbePathMatches(ops caseProbeOps, path string, created os.FileInfo, foreignMsg string) (bool, error) {
	cur, statErr := ops.stat(path)
	switch {
	case os.IsNotExist(statErr):
		return false, nil
	case statErr != nil:
		return false, statErr
	case !probeSameFile(created, cur):
		return false, fmt.Errorf(foreignMsg, path, ErrTakeAsideForeign)
	}
	return true, nil
}

func boundProbeCleanup(ops caseProbeOps, path string, created os.FileInfo) error {
	if created == nil {
		return nil
	}
	ok, err := checkProbePathMatches(ops, path, created, "case/normalization probe path %s no longer names the created probe (foreign substitution) — foreign bytes preserved: %w")
	if err != nil || !ok {
		return err
	}
	scratch := path + probeCleanupScratchSuffix
	if err := ops.rename(path, scratch); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("move probe %s onto cleanup scratch %s: %w", path, scratch, err)
	}
	ok, err = checkProbePathMatches(ops, scratch, created, "probe cleanup scratch %s no longer names the created probe (foreign substitution under the take-aside) — foreign bytes preserved: %w")
	if err != nil || !ok {
		return err
	}
	proceed, ferr := bindScratchForUnlink(ops, scratch, created)
	if ferr != nil || !proceed {
		return ferr
	}
	if err := ops.remove(scratch); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove probe cleanup scratch %s (verified): %w", scratch, err)
	}
	return nil
}

func verifyBoundProbeHandle(ops caseProbeOps, path string, fh caseProbeFile, created os.FileInfo, label string, ignoreNotExist bool) (bool, error) {
	fdStat, serr := fh.Stat()
	if serr != nil {
		return false, fmt.Errorf("fstat %s %s: %w", label, path, serr)
	}
	if created == nil || !probeSameFile(created, fdStat) {
		return false, fmt.Errorf("%s %s fails descriptor identity — foreign bytes preserved: %w", label, path, ErrTakeAsideForeign)
	}
	linkStat, lerr := ops.stat(path)
	if lerr != nil {
		if ignoreNotExist && os.IsNotExist(lerr) {
			return false, nil
		}
		return false, fmt.Errorf("stat %s %s during binding: %w", label, path, lerr)
	}
	if !probeSameFile(fdStat, linkStat) {
		return false, fmt.Errorf("%s %s pathname identity diverged while bound — foreign bytes preserved: %w", label, path, ErrTakeAsideForeign)
	}
	return true, nil
}

func bindScratchForUnlink(ops caseProbeOps, scratch string, created os.FileInfo) (bool, error) {
	fh, err := ops.openFile(scratch, os.O_RDONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("open probe cleanup scratch %s for binding: %w", scratch, err)
	}
	defer func() { _ = fh.Close() }()
	return verifyBoundProbeHandle(ops, scratch, fh, created, "probe cleanup scratch", true)
}

func caseProbeToken() string {
	ordinal := caseProbeOrdinal.Add(1)
	mid := strconv.FormatInt(time.Now().UnixNano(), 10)
	if caseProbeRandReader != nil {
		entropy := make([]byte, 8)
		if _, err := io.ReadFull(caseProbeRandReader, entropy); err == nil {
			mid = hex.EncodeToString(entropy)
		}
	}
	return strconv.Itoa(os.Getpid()) + "_" + mid + "_" + strconv.FormatUint(ordinal, 10)
}

func caseProbeName() string {
	return ".javinizer_case_probe_" + caseProbeToken()
}

func defaultCaseSensitiveProbe(root string) (bool, error) {
	return probeCaseSensitive(osCaseProbeOps, root)
}

func probeCaseSensitive(ops caseProbeOps, root string) (bool, error) {
	return runAlternateNameProbe(ops, root, caseProbeName, strings.ToUpper, false)
}

// Acquire blocks until the mutex for key is held and returns a release function.
func (r *KeyedLockRegistry) Acquire(key string) func() {
	return r.acquireFolded(r.foldKey(key))
}

func (r *KeyedLockRegistry) acquireFolded(folded string) func() {
	return r.acquireLock(folded, false)
}

func (r *KeyedLockRegistry) acquireLock(folded string, shared bool) func() {
	r.mu.Lock()
	kl, ok := r.locks[folded]
	if !ok {
		kl = &keyedLock{}
		r.locks[folded] = kl
	}
	kl.refs++
	r.mu.Unlock()

	if shared {
		kl.mu.RLock()
	} else {
		kl.mu.Lock()
	}

	return func() {
		if shared {
			kl.mu.RUnlock()
		} else {
			kl.mu.Unlock()
		}
		r.mu.Lock()
		kl.refs--
		if kl.refs == 0 {
			delete(r.locks, folded)
		}
		r.mu.Unlock()
	}
}

// AcquirePair acquires two keys atomically in lexical (folded) order to avoid AB-BA deadlock for cross-key operations.
func (r *KeyedLockRegistry) AcquirePair(a, b string) func() {
	return r.AcquireMany([]string{a, b})
}

// AcquireMany acquires an arbitrary key set atomically: globally sorted (folded) order, deduped — THE total order for multi-key operations.
func (r *KeyedLockRegistry) AcquireMany(keys []string) func() {
	folded := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		fk := r.foldKey(k)
		if r.skipEmpty && fk == "" {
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
		releases = append(releases, r.acquireFolded(k))
	}
	return func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
}

// AcquireShared blocks until the key is held in shared (read) mode and returns a release function.
func (r *KeyedLockRegistry) AcquireShared(key string) func() {
	return r.acquireLock(r.foldKey(key), true)
}

const dirLockTierSuffix = "\x00dir"

func dirTierKey(dir string) string { return normalizeDestPath(dir) + dirLockTierSuffix }

// AcquireDirExclusive acquires an exclusive directory-tier hold (e.g. for directory rename/install draining child writes).
func (r *KeyedLockRegistry) AcquireDirExclusive(dir string) func() {
	return r.Acquire(dirTierKey(dir))
}

// AcquireDirShared acquires a shared directory-tier hold (e.g. for child writes).
func (r *KeyedLockRegistry) AcquireDirShared(dir string) func() {
	return r.AcquireShared(dirTierKey(dir))
}

var sharedJournalLocks = NewKeyedLockRegistry()

// SharedJournalLocks returns the process-wide per-operation-row journal registry.
func SharedJournalLocks() *KeyedLockRegistry { return sharedJournalLocks }

var sharedDestLocks = NewKeyedLockRegistry()

// SharedDestLocks returns the process-wide destination lock registry with separate file-tier (Acquire/AcquireShared) and directory-tier (AcquireDirShared/AcquireDirExclusive) namespaces.
func SharedDestLocks() *KeyedLockRegistry { return sharedDestLocks }
