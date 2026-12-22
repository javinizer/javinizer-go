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

type probeTestInfo struct{ marker byte }

func (*probeTestInfo) Name() string       { return "probe" }
func (*probeTestInfo) Size() int64        { return 0 }
func (*probeTestInfo) Mode() os.FileMode  { return 0o600 }
func (*probeTestInfo) ModTime() time.Time { return time.Time{} }
func (*probeTestInfo) IsDir() bool        { return false }
func (*probeTestInfo) Sys() any           { return nil }

type w38StatProbeFile struct {
	info              os.FileInfo
	statErr, closeErr error
}

func (f w38StatProbeFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }
func (f w38StatProbeFile) Close() error               { return f.closeErr }

func bindProbeIdentity(t *testing.T) {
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

func assertSingleFlight(t *testing.T, n int, want bool, run func(string) bool, stub func(caseSensitivityProbe)) {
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
	require.Never(t, func() bool { return calls.Load() != 1 }, 100*time.Millisecond, time.Millisecond)
	close(release)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load())
	for _, r := range results {
		require.Equal(t, want, r)
	}
	require.Equal(t, want, run(root))
	require.Equal(t, int32(1), calls.Load())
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
	require.Never(t, func() bool { return calls.Load() != 1 }, 100*time.Millisecond, time.Millisecond)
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

func TestBoundProbeCleanup_Legs(t *testing.T) {
	bindProbeIdentity(t)
	created, other := &probeTestInfo{}, &probeTestInfo{}
	path := filepath.Join(t.TempDir(), ".javinizer_case_probe")
	scratch := path + probeCleanupScratchSuffix
	sentinel := errors.New("probe fault")
	found := func() (os.FileInfo, error) { return created, nil }

	for _, tc := range []struct {
		name        string
		script      []func() (os.FileInfo, error)
		renErr      error
		open        func() (caseProbeFile, error)
		wantErr     error
		wantRemoves int
	}{
		{"vanished create-path", []func() (os.FileInfo, error){func() (os.FileInfo, error) { return nil, os.ErrNotExist }}, nil, nil, nil, 0},
		{"substitute at create-path", []func() (os.FileInfo, error){func() (os.FileInfo, error) { return other, nil }}, nil, nil, ErrTakeAsideForeign, 0},
		{"take-aside rename failure", []func() (os.FileInfo, error){found}, sentinel, nil, sentinel, 0},
		{"rename-time vanish", []func() (os.FileInfo, error){found}, os.ErrNotExist, nil, nil, 0},
		{"indeterminate scratch stat", []func() (os.FileInfo, error){found, func() (os.FileInfo, error) { return nil, sentinel }}, nil, nil, sentinel, 0},
		{"scratch vanished after move", []func() (os.FileInfo, error){found, func() (os.FileInfo, error) { return nil, os.ErrNotExist }}, nil, nil, nil, 0},
		{"substitute under take-aside", []func() (os.FileInfo, error){found, func() (os.FileInfo, error) { return other, nil }}, nil, nil, ErrTakeAsideForeign, 0},
		{"bind-open ENOENT", []func() (os.FileInfo, error){found, found}, nil, func() (caseProbeFile, error) { return nil, os.ErrNotExist }, nil, 0},
		{"bind-open error", []func() (os.FileInfo, error){found, found}, nil, func() (caseProbeFile, error) { return nil, sentinel }, sentinel, 0},
		{"bind fstat error", []func() (os.FileInfo, error){found, found}, nil, func() (caseProbeFile, error) { return w40FailStatFile{sentinel}, nil }, sentinel, 0},
		{"descriptor mismatch", []func() (os.FileInfo, error){found, found}, nil, func() (caseProbeFile, error) { return w40ScratchFile{other}, nil }, ErrTakeAsideForeign, 0},
		{"bind link ENOENT", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, os.ErrNotExist }}, nil, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, nil, 0},
		{"bind link error", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, sentinel }}, nil, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, sentinel, 0},
		{"descriptor-to-link divergence", []func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return other, nil }}, nil, func() (caseProbeFile, error) { return w40ScratchFile{created}, nil }, ErrTakeAsideForeign, 0},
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
				rename: func(o, n string) error {
					require.Equal(t, path, o)
					require.Equal(t, scratch, n)
					return tc.renErr
				},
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

func TestProbeCaseAndNormalization_ErrorsAndSeams(t *testing.T) {
	sentinel := errors.New("probe fault")
	for _, tc := range []struct {
		name  string
		probe func(caseProbeOps, string) (bool, error)
	}{
		{"case", probeCaseSensitive},
		{"norm", probeNormalizationInsensitive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			side := filepath.Join(root, "foreign-plant")
			var opened []string
			got, err := tc.probe(caseProbeOps{
				openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
					opened = append(opened, n)
					return os.OpenFile(n, flag, perm)
				},
				stat: func(n string) (os.FileInfo, error) {
					if n == opened[0] || n == opened[0]+probeCleanupScratchSuffix {
						return os.Stat(n)
					}
					writeFileOS(t, side, "foreign sub", 0o600)
					require.NoError(t, os.Remove(opened[0]))
					require.NoError(t, os.Rename(side, opened[0]))
					return nil, os.ErrNotExist
				},
				rename: func(string, string) error { t.Fatal("no rename"); return nil },
				remove: func(string) error { t.Fatal("no unlink"); return nil },
			}, root)
			require.ErrorIs(t, err, ErrTakeAsideForeign)
			require.False(t, got)
			require.Equal(t, "foreign sub", mustReadOS(t, opened[0]))

			got, err = tc.probe(caseProbeOps{
				openFile: func(n string, _ int, _ os.FileMode) (caseProbeFile, error) {
					real, err := os.Create(n)
					if err != nil {
						return nil, err
					}
					require.NoError(t, real.Close())
					return w38StatProbeFile{statErr: sentinel}, nil
				},
				stat:   func(string) (os.FileInfo, error) { t.Fatal("unexpected stat"); return nil, nil },
				remove: func(string) error { t.Fatal("unexpected remove"); return nil },
			}, t.TempDir())
			require.ErrorIs(t, err, sentinel)
			require.False(t, got)

			got, err = tc.probe(caseProbeOps{
				openFile: func(string, int, os.FileMode) (caseProbeFile, error) {
					return w38StatProbeFile{closeErr: sentinel}, nil
				},
				remove: func(string) error { return nil },
			}, t.TempDir())
			require.ErrorIs(t, err, sentinel)
			require.False(t, got)

			r2 := t.TempDir()
			var op2 []string
			got, err = tc.probe(caseProbeOps{
				openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
					op2 = append(op2, n)
					return os.OpenFile(n, flag, perm)
				},
				stat: func(n string) (os.FileInfo, error) {
					if n == op2[0] || n == op2[0]+probeCleanupScratchSuffix {
						return os.Stat(n)
					}
					return nil, sentinel
				},
				rename: probeRenameNoReplace, remove: os.Remove,
			}, r2)
			require.ErrorIs(t, err, sentinel)
			require.False(t, got)
		})
	}

	got, err := probeCaseSensitive(caseProbeOps{openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return nil, sentinel }}, t.TempDir())
	require.ErrorIs(t, err, sentinel)
	require.False(t, got)
	got, err = probeCaseSensitive(caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return w38StatProbeFile{}, nil },
		stat:     func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		remove:   func(string) error { t.Fatal("unreachable"); return nil },
	}, t.TempDir())
	require.NoError(t, err)
	require.True(t, got)

	var opened []string
	got, err = probeCaseSensitive(caseProbeOps{
		openFile: func(n string, _ int, _ os.FileMode) (caseProbeFile, error) {
			opened = append(opened, n)
			return nil, os.ErrExist
		},
	}, t.TempDir())
	require.ErrorIs(t, err, os.ErrExist)
	require.False(t, got)
	require.Len(t, opened, caseProbeMaxAttempts)

	var normOpened []string
	got, err = probeNormalizationInsensitive(caseProbeOps{
		openFile: func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
			if flag&os.O_CREATE == 0 {
				return os.OpenFile(n, flag, perm)
			}
			if normOpened = append(normOpened, n); len(normOpened) == 1 {
				return nil, os.ErrExist
			}
			return os.OpenFile(n, flag, perm)
		},
		stat: func(n string) (os.FileInfo, error) {
			if last := normOpened[len(normOpened)-1]; n == last || n == last+probeCleanupScratchSuffix {
				return os.Stat(n)
			}
			return nil, os.ErrNotExist
		},
		rename: probeRenameNoReplace, remove: os.Remove,
	}, t.TempDir())
	require.NoError(t, err)
	require.False(t, got)
	require.Len(t, normOpened, 2)

	prevRand := caseProbeRandReader
	t.Cleanup(func() { caseProbeRandReader = prevRand })
	caseProbeRandReader = strings.NewReader("")
	fallback := caseProbeName()
	require.True(t, strings.HasPrefix(fallback, ".javinizer_case_probe_"+strconv.Itoa(os.Getpid())+"_"))
	caseProbeRandReader = nil
	require.NotEqual(t, fallback, caseProbeName())

	prevRootStat := probeRootStat
	t.Cleanup(func() { probeRootStat = prevRootStat })
	probeRootStat = func(string) (os.FileInfo, error) { return nil, errors.New("stat unavailable") }
	require.Equal(t, cleanProbeRoot("/"), destinationProbeRoot("/"))

	bindProbeIdentity(t)
	files := map[string]struct{ path, content string }{}
	var upOpened, upRemoved []string
	var userPath string
	ops := caseProbeOps{
		openFile: func(n string, flag int, _ os.FileMode) (caseProbeFile, error) {
			if flag&os.O_CREATE == 0 {
				e, ok := files[n]
				if !ok {
					return nil, os.ErrNotExist
				}
				return w38StatProbeFile{info: stubFileInfo{name: filepath.Base(e.path), mode: 0o600}}, nil
			}
			if len(upOpened) == 0 {
				userPath = filepath.Join(filepath.Dir(n), strings.ToUpper(filepath.Base(n)))
				files[userPath] = struct{ path, content string }{userPath, "user-owned probe"}
			}
			upOpened = append(upOpened, n)
			files[n] = struct{ path, content string }{path: n}
			return w38StatProbeFile{info: stubFileInfo{name: filepath.Base(n), mode: 0o600}}, nil
		},
		stat: func(n string) (os.FileInfo, error) {
			e, ok := files[n]
			if !ok {
				return nil, os.ErrNotExist
			}
			return stubFileInfo{name: filepath.Base(e.path), mode: 0o600}, nil
		},
		rename: func(o, n string) error {
			e := files[o]
			delete(files, o)
			files[n] = e
			return nil
		},
		remove: func(n string) error {
			upRemoved = append(upRemoved, n)
			delete(files, n)
			return nil
		},
	}
	got, err = probeCaseSensitive(ops, t.TempDir())
	require.NoError(t, err)
	require.True(t, got)
	require.Equal(t, []string{upOpened[0] + probeCleanupScratchSuffix}, upRemoved)
	require.Equal(t, "user-owned probe", files[userPath].content)
}

func TestRootPosture_SingleFlightCachingAndResolver(t *testing.T) {
	t.Run("failure retries and nil fallback", func(t *testing.T) {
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
		CaseSensitiveProbe = nil
		ResetCaseSensitivityCache()
		require.False(t, IsCaseSensitiveRoot(t.TempDir()))
		require.False(t, IsCaseSensitiveRoot(""))
		stubNormProbe(t, nil)
		require.True(t, IsNormalizationInsensitiveRoot(t.TempDir()))
	})

	t.Run("slow probe does not serialize other roots", func(t *testing.T) {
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
		require.False(t, <-freeDone)
		close(release)
		require.True(t, <-blockedDone)
	})

	t.Run("single flight success and error retry", func(t *testing.T) {
		assertSingleFlight(t, 3, true, IsCaseSensitiveRoot, func(p caseSensitivityProbe) { stubCaseProbe(t, p) })
		assertSingleFlight(t, 4, false, IsCaseSensitiveRoot, func(p caseSensitivityProbe) { stubCaseProbe(t, p) })
		assertSingleFlight(t, 2, true, IsNormalizationInsensitiveRoot, func(p caseSensitivityProbe) { stubNormProbe(t, p) })
		assertSingleFlightErrRetry(t, false, false, IsCaseSensitiveRoot,
			func(p caseSensitivityProbe) { stubCaseProbe(t, p) },
			func(p caseSensitivityProbe) { CaseSensitiveProbe = p },
			func(r string) bool { return cacheHas(&caseSensitivityCacheMu, caseSensitivityCache, r) }, 3)
		assertSingleFlightErrRetry(t, true, false, IsNormalizationInsensitiveRoot,
			func(p caseSensitivityProbe) { stubNormProbe(t, p) },
			func(p caseSensitivityProbe) { NormalizationProbe = p },
			func(r string) bool { return cacheHas(&normalizationCacheMu, normalizationCache, r) }, 2)
	})

	t.Run("resolver non-probing and frozen", func(t *testing.T) {
		cc, nc := 0, 0
		stubCaseProbe(t, func(string) (bool, error) { cc++; return false, nil })
		stubNormProbe(t, func(string) (bool, error) { nc++; return true, nil })
		dir, r := t.TempDir(), NewDestKeyResolver()
		assert.NotEqual(t, r.KeyNonProbing(filepath.Join(dir, "Movie.mkv")), r.KeyNonProbing(filepath.Join(dir, "movie.mkv")))
		assert.NotEqual(t, r.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv")), r.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv")))
		assert.Zero(t, cc+nc)
		IsCaseSensitiveRoot(dir)
		IsNormalizationInsensitiveRoot(dir)
		r2 := NewDestKeyResolver()
		key := r2.KeyNonProbing(filepath.Join(dir, "Movie.mkv"))
		assert.Equal(t, key, r2.KeyNonProbing(filepath.Join(dir, "movie.mkv")))
		assert.Equal(t, r2.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv")), r2.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv")))
		assert.Equal(t, key, r2.Key(filepath.Join(dir, "MOVIE.mkv")))
		assert.Equal(t, 1, cc)
		assert.Equal(t, 1, nc)
	})
}

func TestKeyedLock_NormalizationAndRegistry(t *testing.T) {
	stubBackslashSep(t, true)
	require.Equal(t, foldKeyedLock("/DST/a/Poster.JPG"), foldKeyedLock("/dst/a/poster.jpg"))
	require.Equal(t, foldKeyedLock("/dst/A/poster.jpg"), foldKeyedLock("\\dst\\A\\poster.jpg"))
	require.Equal(t, DestKey("/dst/A/poster.jpg"), DestKey("\\dst\\A\\poster.jpg"))
	require.NotEqual(t, foldKeyedLock("/dst/a/poster.jpg"), foldKeyedLock("/dst/b/poster.jpg"))

	stubBackslashSep(t, false)
	for _, cs := range []bool{true, false} {
		stubCaseProbe(t, func(string) (bool, error) { return cs, nil })
		groups := make(map[string][]string)
		destA, destB := "/out/ws/poster.jpg", "/out/ws/poster.jpg "
		for _, d := range []string{destA, destA, destB} {
			groups[DestKey(d)] = append(groups[DestKey(d)], d)
		}
		require.Len(t, groups, 2)
	}

	r := NewKeyedLockRegistry()
	rel := r.AcquireMany([]string{""})
	done := make(chan struct{})
	go func() { r.Acquire(".")(); close(done) }()
	assertDoneBlocks(t, done, "empty key must contend with '.'")
	rel()
	assertDoneWait(t, done, time.Second)
	NewKeyedLockRegistryWithNormalizer(nil, false).AcquireMany([]string{""})()

	var calls atomic.Int32
	custom := NewKeyedLockRegistryWithNormalizer(func(s string) string { calls.Add(1); return strings.ToUpper(strings.TrimSpace(s)) }, true)
	custom.AcquireMany([]string{"", "   "})()
	custom.mu.Lock()
	require.Empty(t, custom.locks)
	custom.mu.Unlock()
	custom.Acquire("")()
	calls.Store(0)
	relC := custom.AcquireMany([]string{"abc", " ABC ", ""})
	require.Equal(t, int32(3), calls.Load())
	d2 := make(chan struct{})
	go func() { custom.AcquireShared(" abc ")(); close(d2) }()
	assertDoneBlocks(t, d2, "AcquireShared must block")
	relC()
	assertDoneWait(t, d2, time.Second)

	jl, dl := SharedJournalLocks(), SharedDestLocks()
	require.NotNil(t, jl)
	require.NotNil(t, dl)
	rj := jl.Acquire("journal-op-cover")
	d3 := make(chan struct{})
	go func() { dl.Acquire("dest-cover")(); close(d3) }()
	assertDoneWait(t, d3, 2*time.Second)
	rj()

	relPair := r.AcquirePair("/b", "/a")
	d4 := make(chan struct{})
	go func() { r.Acquire("/a")(); close(d4) }()
	assertDoneBlocks(t, d4, "key /a must be held")
	relPair()
	assertDoneWait(t, d4, time.Second)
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

func TestKeyedLock_DirTierAndSharedDiscipline(t *testing.T) {
	stubBackslashSep(t, true)
	for _, spelling := range []string{"/beta/dst", "/beta/dst/", "/beta//dst//", "/beta/dst/.", "/beta/dst/./", "/beta/other/../dst", "/beta/dst/x/..", "/BETA/DsT", `\beta\dst\`} {
		t.Run(spelling, func(t *testing.T) {
			r := NewKeyedLockRegistry()
			child := r.AcquireDirShared(spelling)
			ch := make(chan func(), 1)
			go func() { ch <- r.AcquireDirExclusive("/beta/dst") }()
			assertLockBlocks(t, ch, 20*time.Millisecond, "exclusive must block behind shared")
			child()
			assertLockGrants(t, ch)

			rename := r.AcquireDirExclusive("/beta/dst")
			ch2 := make(chan func(), 1)
			go func() { ch2 <- r.AcquireDirShared(spelling) }()
			assertLockBlocks(t, ch2, 20*time.Millisecond, "shared must block behind exclusive")
			rename()
			assertLockGrants(t, ch2)
		})
	}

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

	hold := r.AcquireShared("/prio")
	excl, late := make(chan func(), 1), make(chan func(), 1)
	go func() { excl <- r.Acquire("/prio") }()
	time.Sleep(30 * time.Millisecond)
	go func() { late <- r.AcquireShared("/prio") }()
	assertLockBlocks(t, late, 30*time.Millisecond, "late reader bypassed queued exclusive")
	hold()
	assertLockGrants(t, excl)
	assertLockGrants(t, late)

	pin := r.AcquireShared("/waiter-pin")
	done := make(chan func(), 1)
	go func() { done <- r.Acquire("/waiter-pin") }()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.locks[foldKeyedLock("/waiter-pin")].refs == 2
	}, 2*time.Second, 2*time.Millisecond)
	pin()
	r.mu.Lock()
	_, present := r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.True(t, present)
	(<-done)()
	r.mu.Lock()
	_, present = r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.False(t, present)

	dh := r.AcquireDirExclusive("/same/name")
	fg := make(chan func(), 1)
	go func() { fg <- r.Acquire("/same/name") }()
	assertLockGrants(t, fg)
	dh()

	h2 := r.AcquireShared("/DST/Sub")
	ch3 := make(chan func(), 1)
	go func() { ch3 <- r.Acquire("\\dst\\sub") }()
	assertLockBlocks(t, ch3, 20*time.Millisecond, "must contend")
	h2()
	assertLockGrants(t, ch3)

	var churnWG sync.WaitGroup
	const keyCount = 25
	var inFlight, maxExcl [keyCount]atomic.Int32
	for i := range 50 {
		churnWG.Add(1)
		go func(i int) {
			defer churnWG.Done()
			for j := range 60 {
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
	churnWG.Wait()
	for ki := range keyCount {
		require.Equal(t, int32(1), maxExcl[ki].Load())
	}

	const dir, file = "/nest", "/nest/movie.mkv"
	var nestWG sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		nestWG.Add(2)
		go func() {
			defer nestWG.Done()
			<-start
			d, f := r.AcquireDirShared(dir), r.Acquire(file)
			f()
			d()
		}()
		go func() {
			defer nestWG.Done()
			<-start
			d, f := r.AcquireDirExclusive(dir), r.Acquire(file)
			f()
			d()
		}()
	}
	close(start)
	ndone := make(chan struct{})
	go func() { nestWG.Wait(); close(ndone) }()
	assertDoneWait(t, ndone, 10*time.Second)
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
}
