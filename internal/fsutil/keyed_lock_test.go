package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type w40ScratchFile struct{ info os.FileInfo }

func (f w40ScratchFile) Stat() (os.FileInfo, error) { return f.info, nil }
func (f w40ScratchFile) Close() error               { return nil }

type w40FailStatFile struct{ err error }

func (f w40FailStatFile) Stat() (os.FileInfo, error) { return nil, f.err }
func (f w40FailStatFile) Close() error               { return nil }

type w38ProbeInfo struct{ marker byte }

func (*w38ProbeInfo) Name() string       { return "probe" }
func (*w38ProbeInfo) Size() int64        { return 0 }
func (*w38ProbeInfo) Mode() os.FileMode  { return 0o600 }
func (*w38ProbeInfo) ModTime() time.Time { return time.Time{} }
func (*w38ProbeInfo) IsDir() bool        { return false }
func (*w38ProbeInfo) Sys() any           { return nil }

type w38StatProbeFile struct {
	info              os.FileInfo
	statErr, closeErr error
}

func (f w38StatProbeFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }
func (f w38StatProbeFile) Close() error               { return f.closeErr }

func w39BindIdentity(t *testing.T) {
	t.Helper()
	prev := probeSameFile
	probeSameFile = func(a, b os.FileInfo) bool { return a == b }
	t.Cleanup(func() { probeSameFile = prev })
}

func stubCaseProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	prev := CaseSensitiveProbe
	CaseSensitiveProbe = probe
	ResetCaseSensitivityCache()
	t.Cleanup(func() { CaseSensitiveProbe = prev; ResetCaseSensitivityCache() })
}

func stubNormProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	prev := NormalizationProbe
	NormalizationProbe = probe
	ResetNormalizationCache()
	t.Cleanup(func() { NormalizationProbe = prev; ResetNormalizationCache() })
}

func stubBackslashSep(t *testing.T, v bool) {
	t.Helper()
	prev := PathBackslashesAreSeparators
	PathBackslashesAreSeparators = v
	t.Cleanup(func() { PathBackslashesAreSeparators = prev })
}

func cacheHas(mu *sync.Mutex, m map[string]bool, root string) bool {
	mu.Lock()
	defer mu.Unlock()
	_, ok := m[cleanProbeRoot(root)]
	return ok
}

func assertLockBlocks(t *testing.T, ch <-chan func(), wait time.Duration, msg string) {
	t.Helper()
	select {
	case rel := <-ch:
		rel()
		t.Fatal(msg)
	case <-time.After(wait):
	}
}

func assertLockGrants(t *testing.T, ch <-chan func()) {
	t.Helper()
	select {
	case rel := <-ch:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("lock acquisition never granted")
	}
}

func assertDoneBlocks(t *testing.T, done <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-done:
		t.Fatal(msg)
	case <-time.After(30 * time.Millisecond):
	}
}

func assertDoneWait(t *testing.T, done <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("blocked goroutine never completed")
	}
}

func assertSingleFlight(t *testing.T, n int, want bool, run func(string) bool, stub func(caseSensitivityProbe)) *atomic.Int32 {
	t.Helper()
	root := t.TempDir()
	var calls atomic.Int32
	inFlight, release := make(chan struct{}), make(chan struct{})
	stub(func(string) (bool, error) {
		if calls.Add(1) == 1 {
			close(inFlight)
		}
		<-release
		return want, nil
	})
	results := make([]bool, n)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = run(root) }(i)
	}
	<-inFlight
	require.Never(t, func() bool { return calls.Load() != 1 }, 200*time.Millisecond, time.Millisecond)
	close(release)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load())
	for _, r := range results {
		require.Equal(t, want, r)
	}
	require.Equal(t, want, run(root))
	require.Equal(t, int32(1), calls.Load())
	return &calls
}

func assertSingleFlightErrRetry(t *testing.T, probeRet, retryRet bool, run func(string) bool, stub func(caseSensitivityProbe), setProbe func(caseSensitivityProbe), cacheHasFn func(string) bool, n int) {
	t.Helper()
	root, probeErr := t.TempDir(), errors.New("blocked then failing probe")
	var calls atomic.Int32
	inFlight, release := make(chan struct{}), make(chan struct{})
	stub(func(string) (bool, error) {
		if calls.Add(1) == 1 {
			close(inFlight)
		}
		<-release
		return probeRet, probeErr
	})
	results := make([]bool, n)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = run(root) }(i)
	}
	<-inFlight
	require.Never(t, func() bool { return calls.Load() != 1 }, 200*time.Millisecond, time.Millisecond)
	close(release)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load())
	for _, r := range results {
		require.Equal(t, !probeRet, r)
	}
	require.False(t, cacheHasFn(root))
	setProbe(func(string) (bool, error) { calls.Add(1); return retryRet, nil })
	require.Equal(t, retryRet, run(root))
	require.Equal(t, int32(2), calls.Load())
	require.True(t, cacheHasFn(root))
}

func TestBindScratchForUnlinkW40_Legs(t *testing.T) {
	w39BindIdentity(t)
	created, other := &w38ProbeInfo{}, &w38ProbeInfo{}
	path := filepath.Join(t.TempDir(), ".javinizer_case_probe_w40")
	openErr, fstatErr, linkErr := errors.New("w40 open wedged"), errors.New("w40 fstat wedged"), errors.New("w40 linkstat wedged")
	found := func() (os.FileInfo, error) { return created, nil }
	for _, tc := range []struct {
		name        string
		script      []func() (os.FileInfo, error)
		open        func() (caseProbeFile, error)
		wantErr     error
		wantRemoves int
	}{
		{"bind-open ENOENT completes silently without remove", []func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return nil, os.ErrNotExist }, nil, 0},
		{"bind-open error surfaces", []func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return nil, openErr }, openErr, 0},
		{"bind fstat error surfaces", []func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return w40FailStatFile{fstatErr}, nil }, fstatErr, 0},
		{"descriptor identity mismatch refuses without remove", []func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return w40ScratchFile{other}, nil }, ErrTakeAsideForeign, 0},
		{"bind link ENOENT completes silently without remove", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, os.ErrNotExist }}, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, nil, 0},
		{"bind link error surfaces", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, linkErr }}, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, linkErr, 0},
		{"descriptor-to-link divergence refuses without remove", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return other, nil }}, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, ErrTakeAsideForeign, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx, removed := 0, 0
			ops := caseProbeOps{
				stat: func(string) (os.FileInfo, error) {
					if idx >= len(tc.script) {
						return nil, errors.New("stat past script")
					}
					fn := tc.script[idx]
					idx++
					return fn()
				},
				rename:   func(string, string) error { return nil },
				openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return tc.open() },
				remove:   func(string) error { removed++; return nil },
			}
			err := boundProbeCleanup(ops, path, created)
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.wantErr)
			}
			require.Equal(t, tc.wantRemoves, removed)
		})
	}
}

func TestBoundProbeCleanupW39_Legs(t *testing.T) {
	w39BindIdentity(t)
	created, other := &w38ProbeInfo{}, &w38ProbeInfo{}
	path := filepath.Join(t.TempDir(), ".javinizer_case_probe_x")
	scratch := path + probeCleanupScratchSuffix
	noRen := func(string, string) error { t.Fatal("unused rename"); return nil }
	noRm := func(string) error { t.Fatal("unused remove"); return nil }
	renErr, statErr := errors.New("w39 rename wedged"), errors.New("w39 scratch stat wedged")
	t.Run("vanished create-path completes the cleanup itself", func(t *testing.T) {
		require.NoError(t, boundProbeCleanup(caseProbeOps{stat: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }, rename: noRen, remove: noRm}, path, created))
	})
	t.Run("substitute at the create-path is left entirely alone", func(t *testing.T) {
		removed := 0
		require.ErrorIs(t, boundProbeCleanup(caseProbeOps{stat: func(string) (os.FileInfo, error) { return other, nil }, rename: noRen, remove: func(string) error { removed++; return nil }}, path, created), ErrTakeAsideForeign)
		require.Zero(t, removed)
	})
	t.Run("take-aside rename failure surfaces wrapped", func(t *testing.T) {
		require.ErrorIs(t, boundProbeCleanup(caseProbeOps{stat: func(n string) (os.FileInfo, error) { require.Equal(t, path, n); return created, nil }, rename: func(string, string) error { return renErr }, remove: noRm}, path, created), renErr)
	})
	t.Run("rename-time vanish answers completed", func(t *testing.T) {
		require.NoError(t, boundProbeCleanup(caseProbeOps{stat: func(string) (os.FileInfo, error) { return created, nil }, rename: func(string, string) error { return os.ErrNotExist }, remove: noRm}, path, created))
	})
	t.Run("indeterminate scratch stat fails closed", func(t *testing.T) {
		require.ErrorIs(t, boundProbeCleanup(caseProbeOps{stat: func(n string) (os.FileInfo, error) {
			if n == scratch {
				return nil, statErr
			}
			return created, nil
		}, rename: func(string, string) error { return nil }, remove: noRm}, path, created), statErr)
	})
	t.Run("scratch vanished after the move completes the cleanup", func(t *testing.T) {
		require.NoError(t, boundProbeCleanup(caseProbeOps{stat: func(n string) (os.FileInfo, error) {
			if n == scratch {
				return nil, os.ErrNotExist
			}
			return created, nil
		}, rename: func(string, string) error { return nil }, remove: noRm}, path, created))
	})
	t.Run("substitute under the take-aside is left alone at the scratch", func(t *testing.T) {
		removed := 0
		require.ErrorIs(t, boundProbeCleanup(caseProbeOps{stat: func(n string) (os.FileInfo, error) {
			if n == scratch {
				return other, nil
			}
			return created, nil
		}, rename: func(string, string) error { return nil }, remove: func(string) error { removed++; return nil }}, path, created), ErrTakeAsideForeign)
		require.Zero(t, removed)
	})
}

func TestProbeCaseSensitiveW39_IndeterminateAlternateStatFailsClosed(t *testing.T) {
	statErr, root := errors.New("w39 indeterminate alternate lookup"), t.TempDir()
	var opened []string
	got, err := probeCaseSensitive(caseProbeOps{
		openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
			opened = append(opened, n)
			return os.OpenFile(n, flag, perm)
		},
		stat: func(n string) (os.FileInfo, error) {
			if n == opened[0] || n == opened[0]+probeCleanupScratchSuffix {
				return os.Stat(n)
			}
			return nil, statErr
		},
		rename: probeRenameNoReplace, remove: os.Remove,
	}, root)
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func runSubstituteAtCreatePath(t *testing.T, probe func(caseProbeOps, string) (bool, error)) {
	t.Helper()
	root := t.TempDir()
	side := filepath.Join(root, "w39-foreign-plant")
	var opened []string
	got, err := probe(caseProbeOps{
		openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
			opened = append(opened, n)
			return os.OpenFile(n, flag, perm)
		},
		stat: func(n string) (os.FileInfo, error) {
			if n == opened[0] || n == opened[0]+probeCleanupScratchSuffix {
				return os.Stat(n)
			}
			writeFileOS(t, side, "w39 foreign substitute", 0o600)
			require.NoError(t, os.Remove(opened[0]))
			require.NoError(t, os.Rename(side, opened[0]))
			return nil, os.ErrNotExist
		},
		rename: func(string, string) error { t.Fatal("no rename"); return nil },
		remove: func(string) error { t.Fatal("no unlink"); return nil },
	}, root)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.False(t, got)
	require.Equal(t, "w39 foreign substitute", mustReadOS(t, opened[0]))
}

func TestProbeCaseSensitiveW39_SubstituteAtCreatePathRefusesUnlink(t *testing.T) {
	runSubstituteAtCreatePath(t, probeCaseSensitive)
}

func TestProbeNormalizationInsensitiveW39_SubstituteAtCreatePathRefusesUnlink(t *testing.T) {
	runSubstituteAtCreatePath(t, probeNormalizationInsensitive)
}

func TestWhitespace_K4TakeoverSweepAndGroupingStayDisjoint(t *testing.T) {
	dir := "/out/k4-whitespace"
	destA, destB := dir+"/poster.jpg", dir+"/poster.jpg "
	stubBackslashSep(t, false)
	for _, tc := range []struct {
		name          string
		caseSensitive bool
	}{{"posix-sensitive", true}, {"posix-insensitive", false}} {
		t.Run(tc.name, func(t *testing.T) {
			stubCaseProbe(t, func(string) (bool, error) { return tc.caseSensitive, nil })
			groups := make(map[string][]string)
			for _, d := range []string{destA, destA, destB} {
				groups[DestKey(d)] = append(groups[DestKey(d)], d)
			}
			require.Len(t, groups, 2)
			require.Len(t, groups[DestKey(destA)], 2)
			require.Len(t, groups[DestKey(destB)], 1)
		})
	}
	t.Run("locks", func(t *testing.T) {
		r := NewKeyedLockRegistry()
		relA := r.Acquire(destA)
		acqB := make(chan func(), 1)
		go func() { acqB <- r.Acquire(destB) }()
		assertLockGrants(t, acqB)
		var folded atomic.Bool
		done := make(chan struct{})
		go func() { r.Acquire(strings.ToUpper(destA))(); folded.Store(true); close(done) }()
		time.Sleep(30 * time.Millisecond)
		require.False(t, folded.Load())
		relA()
		assertDoneWait(t, done, 2*time.Second)
	})
}

func TestIsCaseSensitiveRoot_ProbeFailureRetriesAndNilFallbackCaches(t *testing.T) {
	root, calls, probeErr := t.TempDir(), 0, errors.New("unwritable")
	stubCaseProbe(t, func(string) (bool, error) { calls++; return true, probeErr })
	require.True(t, IsCaseSensitiveRoot(root))
	require.True(t, IsCaseSensitiveRoot(root))
	require.Equal(t, 2, calls)
	upper, lower := filepath.Join(root, "A", "x.jpg"), filepath.Join(root, "a", "x.jpg")
	require.NotEqual(t, DestKeyForRoot(root, upper), DestKeyForRoot(root, lower))
	CaseSensitiveProbe = func(string) (bool, error) { calls++; return false, nil }
	require.False(t, IsCaseSensitiveRoot(root))
	require.Equal(t, DestKeyForRoot(root, upper), DestKeyForRoot(root, lower))
	require.False(t, IsCaseSensitiveRoot(root))
	require.Equal(t, 5, calls)
	CaseSensitiveProbe = nil
	ResetCaseSensitivityCache()
	require.False(t, IsCaseSensitiveRoot(t.TempDir()))
	require.False(t, IsCaseSensitiveRoot(""))
}

func TestDestinationProbeRoot_StopsAtUnstatableFilesystemRoot(t *testing.T) {
	prev := probeRootStat
	t.Cleanup(func() { probeRootStat = prev })
	probeRootStat = func(string) (os.FileInfo, error) { return nil, errors.New("stat unavailable") }
	require.Equal(t, cleanProbeRoot("/"), destinationProbeRoot("/"))
}

func TestProbeCaseSensitive_CoversOpenCloseAndCleanupFailures(t *testing.T) {
	root, openErr, closeErr := t.TempDir(), errors.New("open failed"), errors.New("close failed")
	got, err := probeCaseSensitive(caseProbeOps{openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return nil, openErr }}, root)
	require.ErrorIs(t, err, openErr)
	require.False(t, got)
	got, err = probeCaseSensitive(caseProbeOps{openFile: func(string, int, os.FileMode) (caseProbeFile, error) {
		return w38StatProbeFile{closeErr: closeErr}, nil
	}, remove: func(string) error { return nil }}, root)
	require.ErrorIs(t, err, closeErr)
	require.False(t, got)
	got, err = probeCaseSensitive(caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return w38StatProbeFile{}, nil },
		stat:     func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		remove:   func(string) error { t.Fatal("unreachable"); return nil },
	}, root)
	require.NoError(t, err)
	require.True(t, got)
}

func TestIsCaseSensitiveRootW13_SlowProbeDoesNotSerializeOtherRoots(t *testing.T) {
	blockedRoot, freeRoot := t.TempDir(), t.TempDir()
	release := make(chan struct{})
	var blockedCalls atomic.Int32
	stubCaseProbe(t, func(root string) (bool, error) {
		if root == cleanProbeRoot(blockedRoot) {
			blockedCalls.Add(1)
			<-release
			return true, nil
		}
		return false, nil
	})
	blockedDone, freeDone := make(chan bool, 1), make(chan bool, 1)
	go func() { blockedDone <- IsCaseSensitiveRoot(blockedRoot) }()
	require.Eventually(t, func() bool { return blockedCalls.Load() == 1 }, 2*time.Second, time.Millisecond)
	go func() { freeDone <- IsCaseSensitiveRoot(freeRoot) }()
	select {
	case got := <-freeDone:
		require.False(t, got)
	case <-time.After(2 * time.Second):
		t.Fatal("serialized across roots")
	}
	close(release)
	select {
	case got := <-blockedDone:
		require.True(t, got)
	case <-time.After(2 * time.Second):
		t.Fatal("blocked probe hung")
	}
}

func TestIsCaseSensitiveRootW13_ConcurrentFirstProbesPublishOnePosture(t *testing.T) {
	assertSingleFlight(t, 3, true, IsCaseSensitiveRoot, func(p caseSensitivityProbe) { stubCaseProbe(t, p) })
}

type w17BProbeFS struct {
	caseSensitive, seedAlternate bool
	files                        map[string]struct{ path, content string }
	opened, removed              []string
	userPath                     string
}

func (f *w17BProbeFS) key(n string) string {
	if f.caseSensitive {
		return n
	}
	return strings.ToLower(n)
}
func (f *w17BProbeFS) ops() caseProbeOps {
	return caseProbeOps{
		openFile: func(n string, flag int, _ os.FileMode) (caseProbeFile, error) {
			if flag&os.O_CREATE == 0 {
				e, ok := f.files[f.key(n)]
				if !ok {
					return nil, os.ErrNotExist
				}
				return w38StatProbeFile{info: stubFileInfo{name: filepath.Base(e.path), mode: 0o600}}, nil
			}
			if f.seedAlternate && len(f.opened) == 0 {
				f.userPath = filepath.Join(filepath.Dir(n), strings.ToUpper(filepath.Base(n)))
				f.files[f.key(f.userPath)] = struct{ path, content string }{f.userPath, "user-owned probe"}
			}
			f.opened = append(f.opened, n)
			if _, ok := f.files[f.key(n)]; ok {
				return nil, os.ErrExist
			}
			f.files[f.key(n)] = struct{ path, content string }{path: n}
			return w38StatProbeFile{info: stubFileInfo{name: filepath.Base(n), mode: 0o600}}, nil
		},
		stat: func(n string) (os.FileInfo, error) {
			e, ok := f.files[f.key(n)]
			if !ok {
				return nil, os.ErrNotExist
			}
			return stubFileInfo{name: filepath.Base(e.path), mode: 0o600}, nil
		},
		rename: func(o, n string) error {
			e, ok := f.files[f.key(o)]
			if !ok {
				return os.ErrNotExist
			}
			if _, occ := f.files[f.key(n)]; occ {
				return os.ErrExist
			}
			delete(f.files, f.key(o))
			f.files[f.key(n)] = e
			return nil
		},
		remove: func(n string) error {
			f.removed = append(f.removed, n)
			if _, ok := f.files[f.key(n)]; !ok {
				return os.ErrNotExist
			}
			delete(f.files, f.key(n))
			return nil
		},
	}
}

func TestProbeCaseSensitiveW17B_SensitiveRootPreservesUppercaseUserFile(t *testing.T) {
	w39BindIdentity(t)
	ops := &w17BProbeFS{caseSensitive: true, seedAlternate: true, files: map[string]struct{ path, content string }{}}
	got, err := probeCaseSensitive(ops.ops(), t.TempDir())
	require.NoError(t, err)
	require.True(t, got)
	require.Len(t, ops.opened, 1)
	require.Equal(t, []string{ops.opened[0] + probeCleanupScratchSuffix}, ops.removed)
	require.NotEqual(t, ops.userPath, ops.removed[0])
	require.Equal(t, "user-owned probe", ops.files[ops.key(ops.userPath)].content)
}

func TestCaseProbeNameW21_EntropyFailureUsesNonSensitiveFallback(t *testing.T) {
	prev := caseProbeRandReader
	t.Cleanup(func() { caseProbeRandReader = prev })
	caseProbeRandReader = strings.NewReader("")
	fallback := caseProbeName()
	require.True(t, strings.HasPrefix(fallback, ".javinizer_case_probe_"+strconv.Itoa(os.Getpid())+"_"))
	caseProbeRandReader = nil
	require.NotEqual(t, fallback, caseProbeName())
}

func TestProbeCaseSensitiveW21_ExistRetryIsBounded(t *testing.T) {
	var opened []string
	got, err := probeCaseSensitive(caseProbeOps{
		openFile: func(n string, _ int, _ os.FileMode) (caseProbeFile, error) {
			opened = append(opened, n)
			return nil, os.ErrExist
		},
		stat:   func(string) (os.FileInfo, error) { t.Fatal("unexpected stat"); return nil, nil },
		remove: func(string) error { t.Fatal("unexpected remove"); return nil },
	}, t.TempDir())
	require.ErrorIs(t, err, os.ErrExist)
	require.False(t, got)
	require.Len(t, opened, caseProbeMaxAttempts)
	for i := 1; i < len(opened); i++ {
		require.NotEqual(t, opened[i-1], opened[i])
	}
}

func TestKeyedLock_DirTier_EquivalentSpellingsSerialize(t *testing.T) {
	stubBackslashSep(t, true)
	for _, tc := range []struct{ name, spelling string }{
		{"canonical", "/beta/dst"}, {"trailing slash", "/beta/dst/"}, {"double slash", "/beta//dst//"},
		{"terminal dot", "/beta/dst/."}, {"terminal dot then slash", "/beta/dst/./"}, {"interior dotdot", "/beta/other/../dst"},
		{"terminal dotdot", "/beta/dst/x/.."}, {"terminal dotdot with slash", "/beta/dst/x/../"}, {"case variant", "/BETA/DsT"}, {"backslash spelling", `\beta\dst\`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("rename waits for child write", func(t *testing.T) {
				r := NewKeyedLockRegistry()
				child := r.AcquireDirShared(tc.spelling)
				ch := make(chan func(), 1)
				go func() { ch <- r.AcquireDirExclusive("/beta/dst") }()
				assertLockBlocks(t, ch, 50*time.Millisecond, "exclusive must block behind shared")
				child()
				assertLockGrants(t, ch)
			})
			t.Run("child write waits for rename", func(t *testing.T) {
				r := NewKeyedLockRegistry()
				rename := r.AcquireDirExclusive("/beta/dst")
				ch := make(chan func(), 1)
				go func() { ch <- r.AcquireDirShared(tc.spelling) }()
				assertLockBlocks(t, ch, 50*time.Millisecond, "shared must block behind exclusive")
				rename()
				assertLockGrants(t, ch)
			})
		})
	}
}

func TestDestKeyResolver_KeyNonProbing(t *testing.T) {
	setup := func(t *testing.T) (*int, *int) {
		cc, nc := 0, 0
		stubCaseProbe(t, func(string) (bool, error) { cc++; return false, nil })
		stubNormProbe(t, func(string) (bool, error) { nc++; return true, nil })
		return &cc, &nc
	}
	t.Run("uncached roots fall back to the conservative posture without probing", func(t *testing.T) {
		cc, nc := setup(t)
		dir, r := t.TempDir(), NewDestKeyResolver()
		assert.NotEqual(t, r.KeyNonProbing(filepath.Join(dir, "Movie.mkv")), r.KeyNonProbing(filepath.Join(dir, "movie.mkv")))
		assert.NotEqual(t, r.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv")), r.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv")))
		assert.Zero(t, *cc)
		assert.Zero(t, *nc)
	})
	t.Run("fully cached roots derive the definitive posture with zero probes and freeze it", func(t *testing.T) {
		cc, nc := setup(t)
		dir := t.TempDir()
		IsCaseSensitiveRoot(dir)
		IsNormalizationInsensitiveRoot(dir)
		r := NewDestKeyResolver()
		key := r.KeyNonProbing(filepath.Join(dir, "Movie.mkv"))
		assert.Equal(t, 1, *cc)
		assert.Equal(t, 1, *nc)
		assert.Equal(t, key, r.KeyNonProbing(filepath.Join(dir, "movie.mkv")))
		assert.Equal(t, r.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv")), r.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv")))
		assert.Equal(t, key, r.Key(filepath.Join(dir, "MOVIE.mkv")))
		assert.Equal(t, 1, *cc)
		assert.Equal(t, 1, *nc)
	})
}

func TestIsNormalizationInsensitiveRootW24_NilProbeForcesInsensitive(t *testing.T) {
	stubNormProbe(t, nil)
	require.True(t, IsNormalizationInsensitiveRoot(t.TempDir()))
}

func TestIsNormalizationInsensitiveRootW24_ConcurrentFirstProbesPublishOnePosture(t *testing.T) {
	assertSingleFlight(t, 2, true, IsNormalizationInsensitiveRoot, func(p caseSensitivityProbe) { stubNormProbe(t, p) })
}

func TestProbeNormalizationInsensitiveW24_IndeterminateStatFailsClosed(t *testing.T) {
	statErr, removed := errors.New("w24 indeterminate stat"), 0
	got, err := probeNormalizationInsensitive(caseProbeOps{
		openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) { return os.OpenFile(n, flag, perm) },
		stat:     func(string) (os.FileInfo, error) { return nil, statErr },
		remove:   func(n string) error { removed++; return os.Remove(n) },
	}, t.TempDir())
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	require.Zero(t, removed)
}

func TestProbeNormalizationInsensitiveW24_CollisionRetriesWithFreshName(t *testing.T) {
	root := t.TempDir()
	var opened []string
	got, err := probeNormalizationInsensitive(caseProbeOps{
		openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
			if flag&os.O_CREATE == 0 {
				return os.OpenFile(n, flag, perm)
			}
			if opened = append(opened, n); len(opened) == 1 {
				return nil, os.ErrExist
			}
			return os.OpenFile(n, flag, perm)
		},
		stat: func(n string) (os.FileInfo, error) {
			if last := opened[len(opened)-1]; n == last || n == last+probeCleanupScratchSuffix {
				return os.Stat(n)
			}
			return nil, os.ErrNotExist
		},
		rename: probeRenameNoReplace, remove: os.Remove,
	}, root)
	require.NoError(t, err)
	require.False(t, got)
	require.Len(t, opened, 2)
	require.NotEqual(t, opened[0], opened[1])
}

func TestProbeNormalizationInsensitiveW24_CloseErrorPropagates(t *testing.T) {
	closeErr, removed := errors.New("w24 close failure"), 0
	got, err := probeNormalizationInsensitive(caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) {
			return w38StatProbeFile{closeErr: closeErr}, nil
		},
		stat:   func(string) (os.FileInfo, error) { t.Fatal("unexpected stat"); return nil, nil },
		remove: func(string) error { removed++; return nil },
	}, t.TempDir())
	require.ErrorIs(t, err, closeErr)
	require.False(t, got)
	require.Zero(t, removed)
}

func TestKeyedLockRegistry_DefaultFoldAndKeepsEmpty(t *testing.T) {
	r := NewKeyedLockRegistry()
	rel := r.AcquireMany([]string{""})
	r.mu.Lock()
	_, hasEmpty := r.locks[foldKeyedLock("")]
	n := len(r.locks)
	r.mu.Unlock()
	require.True(t, hasEmpty)
	require.Equal(t, 1, n)
	done := make(chan struct{})
	go func() { r.Acquire(".")(); close(done) }()
	assertDoneBlocks(t, done, "empty key must contend with '.'")
	rel()
	assertDoneWait(t, done, time.Second)
	relPath := r.Acquire("a//b")
	pathDone := make(chan struct{})
	go func() { r.Acquire("A/B")(); close(pathDone) }()
	assertDoneBlocks(t, pathDone, "normalized paths must contend")
	relPath()
	assertDoneWait(t, pathDone, time.Second)
	nilNorm := NewKeyedLockRegistryWithNormalizer(nil, false)
	relNil := nilNorm.AcquireMany([]string{""})
	nilNorm.mu.Lock()
	_, ok := nilNorm.locks[foldKeyedLock("")]
	nilNorm.mu.Unlock()
	require.True(t, ok)
	relNil()
}

func TestKeyedLockRegistry_CustomNormalizerAndSkipEmpty(t *testing.T) {
	var calls atomic.Int32
	r := NewKeyedLockRegistryWithNormalizer(func(s string) string { calls.Add(1); return strings.ToUpper(strings.TrimSpace(s)) }, true)
	relEmpty := r.AcquireMany([]string{"", "   "})
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
	relEmpty()
	relSingle := r.Acquire("")
	r.mu.Lock()
	_, hasRaw := r.locks[""]
	r.mu.Unlock()
	require.True(t, hasRaw)
	relSingle()
	calls.Store(0)
	rel := r.AcquireMany([]string{"abc", " ABC ", ""})
	require.Equal(t, int32(3), calls.Load())
	r.mu.Lock()
	require.Len(t, r.locks, 1)
	_, hasABC := r.locks["ABC"]
	r.mu.Unlock()
	require.True(t, hasABC)
	done := make(chan struct{})
	go func() { r.AcquireShared(" abc ")(); close(done) }()
	assertDoneBlocks(t, done, "AcquireShared must block")
	rel()
	assertDoneWait(t, done, time.Second)
	a, b := r.Acquire("a/b"), r.Acquire("a//b")
	b()
	a()
}

func TestFoldKeyedLock_NormalizesSeparatorsAndCase(t *testing.T) {
	stubBackslashSep(t, true)
	require.Equal(t, foldKeyedLock("/DST/a/Poster.JPG"), foldKeyedLock("/dst/a/poster.jpg"))
	require.Equal(t, foldKeyedLock("/dst/A/poster.jpg"), foldKeyedLock("\\dst\\A\\poster.jpg"))
	require.Equal(t, DestKey("/dst/A/poster.jpg"), DestKey("\\dst\\A\\poster.jpg"))
	require.NotEqual(t, foldKeyedLock("/dst/a/poster.jpg"), foldKeyedLock("/dst/b/poster.jpg"))
	r := NewKeyedLockRegistry()
	relA := r.Acquire("/dst/X/poster.jpg")
	acq := make(chan func(), 1)
	go func() { acq <- r.Acquire("\\dst\\x\\poster.JPG") }()
	assertLockBlocks(t, acq, 10*time.Millisecond, "must contend")
	relA()
	assertLockGrants(t, acq)
}

func TestSharedRegistries_HandLocksBack(t *testing.T) {
	jl, dl := SharedJournalLocks(), SharedDestLocks()
	require.NotNil(t, jl)
	require.NotNil(t, dl)
	rel := jl.Acquire("journal-op-cover")
	done := make(chan struct{})
	go func() { dl.Acquire("dest-cover")(); close(done) }()
	assertDoneWait(t, done, 2*time.Second)
	rel()
}

func TestKeyedLock_AcquirePair_DedupAndOrder(t *testing.T) {
	r := NewKeyedLockRegistry()
	rel := r.AcquirePair("/b", "/a")
	done := make(chan struct{})
	go func() { r.Acquire("/a")(); close(done) }()
	assertDoneBlocks(t, done, "key /a must be held")
	rel()
	assertDoneWait(t, done, time.Second)
	r.AcquirePair("/x", "x")()
	r.AcquirePair("", " ")()
	var hits atomic.Int32
	many := r.AcquireMany([]string{"/c", "/b", "/a", "/a"})
	go func() { r.Acquire("/b")(); hits.Add(1) }()
	time.Sleep(30 * time.Millisecond)
	require.Zero(t, hits.Load())
	many()
	require.Eventually(t, func() bool { return hits.Load() == 1 }, time.Second, 5*time.Millisecond)
}

func runHandleStatFailure(t *testing.T, probe func(caseProbeOps, string) (bool, error)) {
	t.Helper()
	statErr, removed := errors.New("w38 handle stat wedged"), 0
	got, err := probe(caseProbeOps{
		openFile: func(n string, _ int, _ os.FileMode) (caseProbeFile, error) {
			real, err := os.Create(n)
			if err != nil {
				return nil, err
			}
			require.NoError(t, real.Close())
			return w38StatProbeFile{statErr: statErr}, nil
		},
		stat:   func(string) (os.FileInfo, error) { t.Fatal("unexpected stat"); return nil, nil },
		remove: func(n string) error { removed++; return os.Remove(n) },
	}, t.TempDir())
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	require.Zero(t, removed)
}

func TestProbeCaseSensitiveW38_HandleStatFailureFailsClosed(t *testing.T) {
	runHandleStatFailure(t, probeCaseSensitive)
}

func TestProbeNormalizationInsensitiveW38_HandleStatFailureFailsClosed(t *testing.T) {
	runHandleStatFailure(t, probeNormalizationInsensitive)
}

func TestIsCaseSensitiveRootW25_SingleFlightErrorSharedThenRetry(t *testing.T) {
	assertSingleFlightErrRetry(t, false, false, IsCaseSensitiveRoot,
		func(p caseSensitivityProbe) { stubCaseProbe(t, p) },
		func(p caseSensitivityProbe) { CaseSensitiveProbe = p },
		func(r string) bool { return cacheHas(&caseSensitivityCacheMu, caseSensitivityCache, r) }, 3)
}

func TestIsNormalizationInsensitiveRootW25_SingleFlightErrorSharedThenRetry(t *testing.T) {
	assertSingleFlightErrRetry(t, true, false, IsNormalizationInsensitiveRoot,
		func(p caseSensitivityProbe) { stubNormProbe(t, p) },
		func(p caseSensitivityProbe) { NormalizationProbe = p },
		func(r string) bool { return cacheHas(&normalizationCacheMu, normalizationCache, r) }, 2)
}

func TestIsCaseSensitiveRootW25_SingleFlightSuccessShared(t *testing.T) {
	assertSingleFlight(t, 4, false, IsCaseSensitiveRoot, func(p caseSensitivityProbe) { stubCaseProbe(t, p) })
}

func TestKeyedLock_AcquireShared_ConcurrentHoldersOverlap(t *testing.T) {
	r := NewKeyedLockRegistry()
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel := r.AcquireShared("/shared/dir")
			entered <- struct{}{}
			<-release
			rel()
		}()
	}
	for range 2 {
		assertDoneWait(t, entered, 2*time.Second)
	}
	close(release)
	wg.Wait()
}

func TestKeyedLock_AcquireShared_ExclusiveExcludesBothWays(t *testing.T) {
	t.Run("exclusive waits for shared drain", func(t *testing.T) {
		r := NewKeyedLockRegistry()
		hold := r.AcquireShared("/rw/dir")
		ch := make(chan func(), 1)
		go func() { ch <- r.Acquire("/rw/dir") }()
		assertLockBlocks(t, ch, 50*time.Millisecond, "exclusive proceeded under shared hold")
		hold()
		assertLockGrants(t, ch)
	})
	t.Run("shared waits behind exclusive", func(t *testing.T) {
		r := NewKeyedLockRegistry()
		hold := r.Acquire("/rw/dir2")
		ch := make(chan func(), 1)
		go func() { ch <- r.AcquireShared("/rw/dir2") }()
		assertLockBlocks(t, ch, 50*time.Millisecond, "shared proceeded under exclusive hold")
		hold()
		assertLockGrants(t, ch)
	})
}

func TestKeyedLock_AcquireShared_QueuedExclusiveWinsOverLateReaders(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/prio")
	excl, late := make(chan func(), 1), make(chan func(), 1)
	go func() { excl <- r.Acquire("/prio") }()
	time.Sleep(50 * time.Millisecond)
	go func() { late <- r.AcquireShared("/prio") }()
	assertLockBlocks(t, late, 50*time.Millisecond, "late reader bypassed queued exclusive")
	hold()
	assertLockGrants(t, excl)
	assertLockGrants(t, late)
}

func TestKeyedLock_SharedReleaseKeepsEntryWhileExclusiveWaits(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/waiter-pin")
	done := make(chan func(), 1)
	go func() { done <- r.Acquire("/waiter-pin") }()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.locks[foldKeyedLock("/waiter-pin")].refs == 2
	}, 2*time.Second, 2*time.Millisecond)
	hold()
	r.mu.Lock()
	_, present := r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.True(t, present)
	(<-done)()
	r.mu.Lock()
	_, present = r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.False(t, present)
}

func TestKeyedLock_SharedExclusiveChurn_Bounded(t *testing.T) {
	r := NewKeyedLockRegistry()
	var wg sync.WaitGroup
	const keyCount = 25
	var inFlight, maxExcl [keyCount]atomic.Int32
	for i := range 50 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 100 {
				ki := j % keyCount
				key := fmt.Sprintf("/churn-%d", ki)
				if i%2 == 0 {
					rel := r.Acquire(key)
					cur := inFlight[ki].Add(1)
					for {
						m := maxExcl[ki].Load()
						if cur <= m || maxExcl[ki].CompareAndSwap(m, cur) {
							break
						}
					}
					time.Sleep(time.Millisecond)
					inFlight[ki].Add(-1)
					rel()
				} else {
					r.AcquireShared(key)()
				}
			}
		}(i)
	}
	wg.Wait()
	for ki := range keyCount {
		require.Equal(t, int32(1), maxExcl[ki].Load())
	}
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
}

func TestKeyedLock_AcquireShared_FoldsLikeExclusive(t *testing.T) {
	stubBackslashSep(t, true)
	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/DST/Sub")
	ch := make(chan func(), 1)
	go func() { ch <- r.Acquire("\\dst\\sub") }()
	assertLockBlocks(t, ch, 50*time.Millisecond, "must contend")
	hold()
	assertLockGrants(t, ch)
}

func TestKeyedLock_DirTier_RWDiscipline(t *testing.T) {
	r := NewKeyedLockRegistry()
	a, b := r.AcquireDirShared("/tier/dir"), r.AcquireDirShared("/tier/dir")
	excl := make(chan func(), 1)
	go func() { excl <- r.AcquireDirExclusive("/tier/dir") }()
	assertLockBlocks(t, excl, 50*time.Millisecond, "exclusive must wait")
	a()
	b()
	assertLockGrants(t, excl)
	hold := r.AcquireDirExclusive("/tier/dir2")
	sh := make(chan func(), 1)
	go func() { sh <- r.AcquireDirShared("/tier/dir2") }()
	assertLockBlocks(t, sh, 50*time.Millisecond, "shared must wait")
	hold()
	assertLockGrants(t, sh)
}

func TestKeyedLock_DirTier_NeverAliasesFileTier(t *testing.T) {
	r := NewKeyedLockRegistry()
	dh := r.AcquireDirExclusive("/same/name")
	fg := make(chan func(), 1)
	go func() { fg <- r.Acquire("/same/name") }()
	assertLockGrants(t, fg)
	dh()
	fh := r.Acquire("/same/name2")
	dg := make(chan func(), 1)
	go func() { dg <- r.AcquireDirExclusive("/same/name2") }()
	assertLockGrants(t, dg)
	fh()
}

func TestKeyedLock_DirTier_DotDotSpellingContends(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireDirExclusive("/x/../tiered")
	ch := make(chan func(), 1)
	go func() { ch <- r.AcquireDirShared("/tiered") }()
	assertLockBlocks(t, ch, 50*time.Millisecond, "dotdot must contend")
	hold()
	assertLockGrants(t, ch)
}

func TestKeyedLock_NestedDirThenFileDistinctKeys_NoDeadlock(t *testing.T) {
	r := NewKeyedLockRegistry()
	const dir, file = "/nest", "/nest/movie.mkv"
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			d, f := r.AcquireDirShared(dir), r.Acquire(file)
			f()
			d()
		}()
		go func() {
			defer wg.Done()
			<-start
			d, f := r.AcquireDirExclusive(dir), r.Acquire(file)
			f()
			d()
		}()
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	assertDoneWait(t, done, 10*time.Second)
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
}
