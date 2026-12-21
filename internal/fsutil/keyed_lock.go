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
// Keys are case-folded by default so case variants contend on the same lock.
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

// NewKeyedLockRegistryWithNormalizer returns an empty registry using fold to
// normalize keys and, when skipEmpty is true, ignoring empty folded keys in AcquireMany.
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

// PathBackslashesAreSeparators is the path-separator seam used by destination
// keys and keyed locks. It defaults to the runtime platform behavior, while
// tests may select either platform's spelling rules on one host.
var PathBackslashesAreSeparators = runtime.GOOS == "windows"

// caseSensitivityProbe is intentionally injectable so filesystem semantics can
// be forced by tests without changing the journal format.
type caseSensitivityProbe func(root string) (bool, error)

// CaseSensitiveProbe is the process-wide probe seam. A probe error is
// undecidable, so IsCaseSensitiveRoot keeps case distinctions for that root
// (conservative distinct-key posture) rather than folding on a guess.
var CaseSensitiveProbe caseSensitivityProbe = defaultCaseSensitiveProbe

const caseProbeMaxAttempts = 8

// probeFlight deduplicates concurrent first-time probes for a single root.
// Only definitive outcomes are cached; done is closed under the cache mutex
// after result is set.
type probeFlight struct {
	done   chan struct{}
	result bool
}

var (
	caseSensitivityCacheMu  sync.Mutex
	caseSensitivityCache    = make(map[string]bool)
	caseSensitivityInflight = make(map[string]*probeFlight)
	caseProbeOrdinal        atomic.Uint64
	// caseProbeRandReader is a test seam for entropy failure injection.
	caseProbeRandReader io.Reader = cryptorand.Reader
)

// ResetCaseSensitivityCache clears the cached case-sensitivity probes and
// in-flight slots (primarily for tests). Existing waiters still receive their
// flight's result.
func ResetCaseSensitivityCache() {
	caseSensitivityCacheMu.Lock()
	caseSensitivityCache = make(map[string]bool)
	caseSensitivityInflight = make(map[string]*probeFlight)
	caseSensitivityCacheMu.Unlock()
}

// IsCaseSensitiveRoot reports the cached case behavior for root using a
// single-flight probe per root with no mutex-held IO. Probe errors are never
// cached and fail closed to case-preserving so distinct files never alias; a
// nil CaseSensitiveProbe is a cached forced-insensitive test posture.
func IsCaseSensitiveRoot(root string) bool {
	root = cleanProbeRoot(root)
	caseSensitivityCacheMu.Lock()
	if result, ok := caseSensitivityCache[root]; ok {
		caseSensitivityCacheMu.Unlock()
		return result
	}
	if flight, ok := caseSensitivityInflight[root]; ok {
		caseSensitivityCacheMu.Unlock()
		<-flight.done
		return flight.result
	}
	flight := &probeFlight{done: make(chan struct{})}
	caseSensitivityInflight[root] = flight
	caseSensitivityCacheMu.Unlock()

	probe := CaseSensitiveProbe
	result := false
	definitive := false
	if probe == nil {
		result = false
		definitive = true
	} else if probed, err := probe(root); err != nil {
		// Fail closed to case-preserving without caching transient probe errors.
		result = true
	} else {
		result = probed
		definitive = true
	}

	caseSensitivityCacheMu.Lock()
	defer caseSensitivityCacheMu.Unlock()
	if definitive {
		if _, ok := caseSensitivityCache[root]; !ok {
			caseSensitivityCache[root] = result
		}
	}
	// Clear only our own slot so a concurrent Reset cannot be overwritten.
	if caseSensitivityInflight[root] == flight {
		delete(caseSensitivityInflight, root)
	}
	flight.result = result
	close(flight.done)
	return result
}

// DestKey canonicalizes p according to its destination root's filesystem
// semantics. Case and NFC normalization fold only after positive insensitivity
// determinations; whitespace is never folded because it is part of the filename.
func DestKey(p string) string {
	return DestKeyForRoot(destinationProbeRoot(p), p)
}

// destKeyInsensitive uses per-rune unicode.ToUpper: strings.ToLower leaves
// Greek final sigma (ς) distinct from σ, while full cases.Fold expands ß→"ss"
// and ligatures (ﬃ→"ffi") that NTFS/APFS treat as distinct filenames.
func destKeyInsensitive(s string) string {
	return strings.Map(unicode.ToUpper, s)
}

// DestKeyForRoot is DestKey with an explicit root. On insensitive roots it
// applies per-rune uppercase before NFC so post-uppercase compositions match
// precomposed spellings.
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
	if p.caseSensitive {
		if p.normInsensitive {
			return norm.NFC.String(s)
		}
		return s
	}
	s = destKeyInsensitive(s)
	if p.normInsensitive {
		s = norm.NFC.String(s)
	}
	return s
}

// DestKeyResolver freezes per-root fold postures for a single pass so
// transient probe errors cannot split one destination's spellings across buckets.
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

// KeyNonProbing derives p's key without filesystem writes, reading definitive
// process caches and falling back to case-/normalization-sensitive. The
// resolved posture freezes in r for the pass but fallbacks are never published
// to process-wide caches.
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

// cachedCaseSensitivity reads the case-sensitivity cache without probing,
// defaulting to case-sensitive (definitive=false) when uncached.
func cachedCaseSensitivity(root string) (sensitive, definitive bool) {
	caseSensitivityCacheMu.Lock()
	defer caseSensitivityCacheMu.Unlock()
	result, ok := caseSensitivityCache[root]
	if !ok {
		return true, false
	}
	return result, true
}

// cachedNormalizationInsensitivity reads the normalization cache without probing,
// defaulting to normalization-sensitive (definitive=false) when uncached.
func cachedNormalizationInsensitivity(root string) (insensitive, definitive bool) {
	normalizationCacheMu.Lock()
	defer normalizationCacheMu.Unlock()
	result, ok := normalizationCache[root]
	if !ok {
		return false, false
	}
	return result, true
}

// NormalizationProbe is the process-wide Unicode-normalization probe seam.
// Probe errors fail closed to normalization-sensitive; nil forces insensitive.
var NormalizationProbe caseSensitivityProbe = defaultNormalizationInsensitiveProbe

var (
	normalizationCacheMu  sync.Mutex
	normalizationCache    = make(map[string]bool)
	normalizationInflight = make(map[string]*probeFlight)
)

// ResetNormalizationCache clears the cached normalization probes and in-flight
// slots (primarily for tests).
func ResetNormalizationCache() {
	normalizationCacheMu.Lock()
	normalizationCache = make(map[string]bool)
	normalizationInflight = make(map[string]*probeFlight)
	normalizationCacheMu.Unlock()
}

// IsNormalizationInsensitiveRoot reports whether root aliases NFD and NFC
// spellings, using the same single-flight, uncached-error caching contract as
// IsCaseSensitiveRoot.
func IsNormalizationInsensitiveRoot(root string) bool {
	root = cleanProbeRoot(root)
	normalizationCacheMu.Lock()
	if result, ok := normalizationCache[root]; ok {
		normalizationCacheMu.Unlock()
		return result
	}
	if flight, ok := normalizationInflight[root]; ok {
		normalizationCacheMu.Unlock()
		<-flight.done
		return flight.result
	}
	flight := &probeFlight{done: make(chan struct{})}
	normalizationInflight[root] = flight
	normalizationCacheMu.Unlock()

	probe := NormalizationProbe
	result := false
	definitive := false
	if probe == nil {
		result = true
		definitive = true
	} else if probed, err := probe(root); err != nil {
		result = false
	} else {
		result = probed
		definitive = true
	}

	normalizationCacheMu.Lock()
	defer normalizationCacheMu.Unlock()
	if definitive {
		if _, ok := normalizationCache[root]; !ok {
			normalizationCache[root] = result
		}
	}
	if normalizationInflight[root] == flight {
		delete(normalizationInflight, root)
	}
	flight.result = result
	close(flight.done)
	return result
}

// normProbeName returns a unique NFD probe name (decomposed a + U+0308).
func normProbeName() string {
	return ".javinizer_norm_probe_" + caseProbeToken() + "_a\u0308"
}

// defaultNormalizationInsensitiveProbe creates a unique NFD file and checks
// whether its NFC spelling resolves to the same object.
func defaultNormalizationInsensitiveProbe(root string) (bool, error) {
	return probeNormalizationInsensitive(osCaseProbeOps, root)
}

// probeSameFile compares probe file identities (os.SameFile in production;
// test seam for virtual FileInfos).
var probeSameFile = os.SameFile

func probeNormalizationInsensitive(ops caseProbeOps, root string) (bool, error) {
	for attempt := 0; ; attempt++ {
		name := normProbeName()
		path := filepath.Join(root, name)
		file, err := ops.openFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) && attempt+1 < caseProbeMaxAttempts {
				continue
			}
			return false, err
		}
		// Never clean up alternatePath; it may belong to the user.
		alternatePath := filepath.Join(root, norm.NFC.String(name))
		// Capture identity from the open handle before close to avoid post-close substitution.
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

		insensitive := false
		if altInfo, statErr := ops.stat(alternatePath); statErr == nil {
			// Require identity match so a racer's file cannot masquerade as our probe.
			if probeSameFile(created, altInfo) {
				insensitive = true
			}
		} else if !os.IsNotExist(statErr) {
			_ = cleanup()
			return false, statErr
		}
		if err := cleanup(); err != nil {
			return false, err
		}
		return insensitive, nil
	}
}

func normalizeDestPath(p string) string {
	// Never trim whitespace (legal filename chars); normalize backslashes before Clean
	// so POSIX literal backslashes survive when PathBackslashesAreSeparators is false.
	s := p
	if PathBackslashesAreSeparators {
		s = strings.ReplaceAll(s, "\\", "/")
	}
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(s)))
}

var probeRootStat = os.Stat

// destinationProbeRoot walks stat-only up to the nearest existing directory
// so probes run alongside the destination without modifying it.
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
	// Do not trim whitespace; distinct whitespace-padded roots must not alias.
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

// caseProbeFile represents an O_EXCL-created probe handle; Stat supplies the
// identity before Close so post-close swaps cannot spoof probe results.
type caseProbeFile interface {
	Stat() (os.FileInfo, error)
	Close() error
}

type caseProbeOps struct {
	openFile func(string, int, os.FileMode) (caseProbeFile, error)
	stat     func(string) (os.FileInfo, error)
	// rename must be no-replace (PublishNoReplace in production).
	rename func(oldPath, newPath string) error
	remove func(string) error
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

// boundProbeCleanup removes a created probe file through a no-replace take-aside
// bound to the handle-captured created identity. A nil created retains the path
// rather than risking removal of an unproven object.
func boundProbeCleanup(ops caseProbeOps, path string, created os.FileInfo) error {
	if created == nil {
		// No captured identity to verify against; retain rather than risk unlinking a foreign file.
		return nil
	}
	cur, statErr := ops.stat(path)
	switch {
	case os.IsNotExist(statErr):
		return nil
	case statErr != nil:
		return statErr
	case !probeSameFile(created, cur):
		return fmt.Errorf("case/normalization probe path %s no longer names the created probe (foreign substitution) — foreign bytes preserved: %w", path, ErrTakeAsideForeign)
	}
	scratch := path + probeCleanupScratchSuffix
	if err := ops.rename(path, scratch); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("move probe %s onto cleanup scratch %s: %w", path, scratch, err)
	}
	moved, statErr := ops.stat(scratch)
	switch {
	case os.IsNotExist(statErr):
		return nil
	case statErr != nil:
		return statErr
	case !probeSameFile(created, moved):
		return fmt.Errorf("probe cleanup scratch %s no longer names the created probe (foreign substitution under the take-aside) — foreign bytes preserved: %w", scratch, ErrTakeAsideForeign)
	}
	// Re-bind via fd fstat and pathname stat before unlink (residual POSIX pathname-unlink limit).
	proceed, ferr := bindScratchForUnlink(ops, scratch, created)
	if ferr != nil {
		return ferr
	}
	if !proceed {
		return nil
	}
	if err := ops.remove(scratch); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove probe cleanup scratch %s (verified): %w", scratch, err)
	}
	return nil
}

// bindScratchForUnlink verifies scratch matches created by both fstat and
// pathname stat before unlinking.
func bindScratchForUnlink(ops caseProbeOps, scratch string, created os.FileInfo) (bool, error) {
	fh, err := ops.openFile(scratch, os.O_RDONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("open probe cleanup scratch %s for binding: %w", scratch, err)
	}
	defer func() { _ = fh.Close() }()
	fdStat, serr := fh.Stat()
	if serr != nil {
		return false, fmt.Errorf("fstat probe cleanup scratch %s: %w", scratch, serr)
	}
	if !probeSameFile(created, fdStat) {
		return false, fmt.Errorf("probe cleanup scratch %s fails descriptor identity — foreign bytes preserved: %w", scratch, ErrTakeAsideForeign)
	}
	linkStat, lerr := ops.stat(scratch)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return false, nil
		}
		return false, fmt.Errorf("stat probe cleanup scratch %s during binding: %w", scratch, lerr)
	}
	if !probeSameFile(fdStat, linkStat) {
		return false, fmt.Errorf("probe cleanup scratch %s pathname identity diverged while bound — foreign bytes preserved: %w", scratch, ErrTakeAsideForeign)
	}
	return true, nil
}

func caseProbeToken() string {
	ordinal := caseProbeOrdinal.Add(1)
	if caseProbeRandReader != nil {
		entropy := make([]byte, 8)
		if _, err := io.ReadFull(caseProbeRandReader, entropy); err == nil {
			return strings.Join([]string{
				strconv.Itoa(os.Getpid()),
				hex.EncodeToString(entropy),
				strconv.FormatUint(ordinal, 10),
			}, "_")
		}
	}
	return strings.Join([]string{
		strconv.Itoa(os.Getpid()),
		strconv.FormatInt(time.Now().UnixNano(), 10),
		strconv.FormatUint(ordinal, 10),
	}, "_")
}

func caseProbeName() string {
	return ".javinizer_case_probe_" + caseProbeToken()
}

// defaultCaseSensitiveProbe creates a unique file and stats its uppercased
// spelling, cleaning up only the created path via boundProbeCleanup.
func defaultCaseSensitiveProbe(root string) (bool, error) {
	return probeCaseSensitive(osCaseProbeOps, root)
}

func probeCaseSensitive(ops caseProbeOps, root string) (bool, error) {
	for attempt := 0; ; attempt++ {
		name := caseProbeName()
		path := filepath.Join(root, name)
		file, err := ops.openFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) && attempt+1 < caseProbeMaxAttempts {
				continue
			}
			return false, err
		}
		// Never clean up alternatePath; it may belong to the user.
		alternatePath := filepath.Join(root, strings.ToUpper(name))
		// Capture identity from the open handle before close to avoid post-close substitution.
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

		caseSensitive := false
		if altInfo, statErr := ops.stat(alternatePath); statErr == nil {
			// Require identity match so a racer's uppercased file cannot spoof insensitivity.
			if !probeSameFile(created, altInfo) {
				caseSensitive = true
			}
		} else if os.IsNotExist(statErr) {
			caseSensitive = true
		} else {
			// Fail closed without ReadDir fallback; errors remain uncached.
			_ = cleanup()
			return false, statErr
		}
		if err := cleanup(); err != nil {
			return false, err
		}
		return caseSensitive, nil
	}
}

// Acquire blocks until the mutex for key is held and returns a release
// function. The release function MUST be called exactly once.
func (r *KeyedLockRegistry) Acquire(key string) func() {
	return r.acquireFolded(r.foldKey(key))
}

func (r *KeyedLockRegistry) acquireFolded(folded string) func() {
	r.mu.Lock()
	kl, ok := r.locks[folded]
	if !ok {
		kl = &keyedLock{}
		r.locks[folded] = kl
	}
	kl.refs++
	r.mu.Unlock()

	kl.mu.Lock()

	return func() {
		kl.mu.Unlock()
		r.mu.Lock()
		kl.refs--
		if kl.refs == 0 {
			delete(r.locks, folded)
		}
		r.mu.Unlock()
	}
}

// AcquirePair acquires two keys atomically in lexical (folded) order to avoid
// AB-BA deadlock for cross-key operations. Identical folded keys acquire once.
func (r *KeyedLockRegistry) AcquirePair(a, b string) func() {
	return r.AcquireMany([]string{a, b})
}

// AcquireMany acquires an arbitrary key set atomically: globally sorted
// (folded) order, deduped — THE total order for multi-key operations.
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

// AcquireShared blocks until the key is held in shared (read) mode and
// returns a release function. Concurrent shared holds overlap; an exclusive
// Acquire excludes them. A goroutine holding a shared (or exclusive) hold
// must NEVER acquire the same folded key again: sync.RWMutex has no
// re-entrancy, and writer preference deadlocks even read-read recursion once
// a writer queues. The release function MUST be called exactly once.
func (r *KeyedLockRegistry) AcquireShared(key string) func() {
	folded := r.foldKey(key)
	r.mu.Lock()
	kl, ok := r.locks[folded]
	if !ok {
		kl = &keyedLock{}
		r.locks[folded] = kl
	}
	kl.refs++
	r.mu.Unlock()

	kl.mu.RLock()

	return func() {
		kl.mu.RUnlock()
		r.mu.Lock()
		kl.refs--
		if kl.refs == 0 {
			delete(r.locks, folded)
		}
		r.mu.Unlock()
	}
}

// dirLockTierSuffix namespaces directory locks inside the same registry as file
// locks; NUL cannot appear in paths, and keeping it as a suffix prevents
// filepath.Clean from stripping it.
const dirLockTierSuffix = "\x00dir"

// dirTierKey normalizes before appending the suffix so '/dst' and '/dst/' match.
func dirTierKey(dir string) string { return normalizeDestPath(dir) + dirLockTierSuffix }

// AcquireDirExclusive acquires an exclusive directory-tier hold (e.g. for
// directory rename/install draining child writes).
func (r *KeyedLockRegistry) AcquireDirExclusive(dir string) func() {
	return r.Acquire(dirTierKey(dir))
}

// AcquireDirShared acquires a shared directory-tier hold (e.g. for child writes).
func (r *KeyedLockRegistry) AcquireDirShared(dir string) func() {
	return r.AcquireShared(dirTierKey(dir))
}

// sharedJournalLocks serializes read-modify-write updates per journal row.
var sharedJournalLocks = NewKeyedLockRegistry()

// SharedJournalLocks returns the process-wide per-operation-row journal registry.
func SharedJournalLocks() *KeyedLockRegistry { return sharedJournalLocks }

var sharedDestLocks = NewKeyedLockRegistry()

// SharedDestLocks returns the process-wide destination lock registry with
// separate file-tier (Acquire/AcquireShared) and directory-tier
// (AcquireDirShared/AcquireDirExclusive) namespaces.
func SharedDestLocks() *KeyedLockRegistry { return sharedDestLocks }
