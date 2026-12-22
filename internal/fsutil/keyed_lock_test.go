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

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type w40ScratchFile struct{ info os.FileInfo }

func (f w40ScratchFile) Stat() (os.FileInfo, error) { return f.info, nil }
func (f w40ScratchFile) Close() error               { return nil }

type w40FailStatFile struct{ err error }

func (f w40FailStatFile) Stat() (os.FileInfo, error) { return nil, f.err }
func (f w40FailStatFile) Close() error               { return nil }

type w40SeqAnswers struct {
	stats  []func() (os.FileInfo, error)
	openAt int
	open   func() (caseProbeFile, error)
	stat   []func() (os.FileInfo, error)
}

func (s *w40SeqAnswers) nextStat() (os.FileInfo, error) {
	if len(s.stat) == 0 {
		return nil, errors.New("w40: stat called past its script")
	}
	ans := s.stat[0]
	s.stat = s.stat[1:]
	return ans()
}

func TestBindScratchForUnlinkW40_Legs(t *testing.T) {
	w39BindIdentity(t)
	created := &w38ProbeInfo{}
	other := &w38ProbeInfo{}
	path := filepath.Join(t.TempDir(), ".javinizer_case_probe_w40")
	openErr := errors.New("w40 open wedged")
	fstatErr := errors.New("w40 fstat wedged")
	linkErr := errors.New("w40 linkstat wedged")

	mk := func(script []func() (os.FileInfo, error), open func() (caseProbeFile, error), removedGracefully *int) caseProbeOps {
		seq := &w40SeqAnswers{stat: script, open: open}
		return caseProbeOps{
			stat:     func(string) (os.FileInfo, error) { return seq.nextStat() },
			rename:   func(string, string) error { return nil },
			openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return open() },
			remove: func(string) error {
				if removedGracefully != nil {
					*removedGracefully++
				}
				return nil
			},
		}
	}

	found := func() (os.FileInfo, error) { return created, nil }

	t.Run("bind-open ENOENT completes silently without remove", func(t *testing.T) {
		removed := 0
		ops := mk([]func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return nil, os.ErrNotExist }, &removed)
		require.NoError(t, boundProbeCleanup(ops, path, created))
		require.Zero(t, removed)
	})

	t.Run("bind-open error surfaces", func(t *testing.T) {
		ops := mk([]func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return nil, openErr }, nil)
		require.ErrorIs(t, boundProbeCleanup(ops, path, created), openErr)
	})

	t.Run("bind fstat error surfaces", func(t *testing.T) {
		ops := mk([]func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return w40FailStatFile{err: fstatErr}, nil }, nil)
		require.ErrorIs(t, boundProbeCleanup(ops, path, created), fstatErr)
	})

	t.Run("descriptor identity mismatch refuses without remove", func(t *testing.T) {
		removed := 0
		ops := mk([]func() (os.FileInfo, error){found, found}, func() (caseProbeFile, error) { return w40ScratchFile{info: other}, nil }, &removed)
		err := boundProbeCleanup(ops, path, created)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Zero(t, removed)
	})

	t.Run("bind link ENOENT completes silently without remove", func(t *testing.T) {
		removed := 0
		ops := mk([]func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, os.ErrNotExist }},
			func() (caseProbeFile, error) { return w40ScratchFile{info: created}, nil }, &removed)
		require.NoError(t, boundProbeCleanup(ops, path, created))
		require.Zero(t, removed)
	})

	t.Run("bind link error surfaces", func(t *testing.T) {
		ops := mk([]func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return nil, linkErr }},
			func() (caseProbeFile, error) { return w40ScratchFile{info: created}, nil }, nil)
		require.ErrorIs(t, boundProbeCleanup(ops, path, created), linkErr)
	})

	t.Run("descriptor-to-link divergence refuses without remove", func(t *testing.T) {
		removed := 0
		ops := mk([]func() (os.FileInfo, error){found, found, func() (os.FileInfo, error) { return other, nil }},
			func() (caseProbeFile, error) { return w40ScratchFile{info: created}, nil }, &removed)
		err := boundProbeCleanup(ops, path, created)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Zero(t, removed)
	})

}

func w39BindIdentity(t *testing.T) {
	t.Helper()
	prev := probeSameFile
	probeSameFile = func(a, b os.FileInfo) bool { return a == b }
	t.Cleanup(func() { probeSameFile = prev })
}

func TestBoundProbeCleanupW39_Legs(t *testing.T) {
	w39BindIdentity(t)
	created := &w38ProbeInfo{}
	other := &w38ProbeInfo{}
	path := filepath.Join(t.TempDir(), ".javinizer_case_probe_x")
	scratch := path + probeCleanupScratchSuffix

	unusedRename := func(string, string) error { t.Fatal("unused rename"); return nil }
	unusedRemove := func(string) error { t.Fatal("unused remove"); return nil }

	t.Run("vanished create-path completes the cleanup itself", func(t *testing.T) {
		ops := caseProbeOps{
			stat:   func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			rename: unusedRename,
			remove: unusedRemove,
		}
		require.NoError(t, boundProbeCleanup(ops, path, created))
	})

	t.Run("substitute at the create-path is left entirely alone", func(t *testing.T) {
		removed := 0
		ops := caseProbeOps{
			stat:   func(string) (os.FileInfo, error) { return other, nil },
			rename: unusedRename,
			remove: func(string) error { removed++; return nil },
		}
		err := boundProbeCleanup(ops, path, created)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Zero(t, removed, "a substitute is never unlinked by the probe's bare create-path")
	})

	t.Run("take-aside rename failure surfaces wrapped", func(t *testing.T) {
		sentinel := errors.New("w39 rename wedged")
		ops := caseProbeOps{
			stat:   func(name string) (os.FileInfo, error) { require.Equal(t, path, name); return created, nil },
			rename: func(string, string) error { return sentinel },
			remove: unusedRemove,
		}
		err := boundProbeCleanup(ops, path, created)
		require.ErrorIs(t, err, sentinel)
	})

	t.Run("rename-time vanish answers completed", func(t *testing.T) {
		ops := caseProbeOps{
			stat:   func(string) (os.FileInfo, error) { return created, nil },
			rename: func(string, string) error { return os.ErrNotExist },
			remove: unusedRemove,
		}
		require.NoError(t, boundProbeCleanup(ops, path, created))
	})

	t.Run("indeterminate scratch stat fails closed", func(t *testing.T) {
		sentinel := errors.New("w39 scratch stat wedged")
		ops := caseProbeOps{
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					return nil, sentinel
				}
				return created, nil
			},
			rename: func(string, string) error { return nil },
			remove: unusedRemove,
		}
		require.ErrorIs(t, boundProbeCleanup(ops, path, created), sentinel)
	})

	t.Run("scratch vanished after the move completes the cleanup", func(t *testing.T) {
		ops := caseProbeOps{
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					return nil, os.ErrNotExist
				}
				return created, nil
			},
			rename: func(string, string) error { return nil },
			remove: unusedRemove,
		}
		require.NoError(t, boundProbeCleanup(ops, path, created))
	})

	t.Run("substitute under the take-aside is left alone at the scratch", func(t *testing.T) {
		removed := 0
		ops := caseProbeOps{
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					return other, nil
				}
				return created, nil
			},
			rename: func(string, string) error { return nil },
			remove: func(string) error { removed++; return nil },
		}
		err := boundProbeCleanup(ops, path, created)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Zero(t, removed, "the swapped scratch occupant is never unlinked")
	})

}

func TestProbeCaseSensitiveW39_IndeterminateAlternateStatFailsClosed(t *testing.T) {
	statErr := errors.New("w39 indeterminate alternate lookup")
	root := t.TempDir()
	var opened []string
	ops := caseProbeOps{
		openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
			opened = append(opened, name)
			return os.OpenFile(name, flag, perm)
		},
		stat: func(name string) (os.FileInfo, error) {
			if name == opened[0] || name == opened[0]+probeCleanupScratchSuffix {
				return os.Stat(name)
			}
			return nil, statErr
		},
		rename: probeRenameNoReplace,
		remove: os.Remove,
	}
	got, err := probeCaseSensitive(ops, root)
	require.ErrorIs(t, err, statErr)
	require.False(t, got, "indeterminate is undecidable — never a folded verdict")
	entries, rdErr := os.ReadDir(root)
	require.NoError(t, rdErr)
	require.Empty(t, entries, "the bound cleanup still reaps the created probe on the error leg")
}

func TestProbeCaseSensitiveW39_SubstituteAtCreatePathRefusesUnlink(t *testing.T) {
	root := t.TempDir()
	side := filepath.Join(root, "w39-foreign-plant")
	var opened []string
	ops := caseProbeOps{
		openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
			opened = append(opened, name)
			return os.OpenFile(name, flag, perm)
		},
		stat: func(name string) (os.FileInfo, error) {
			if name == opened[0] || name == opened[0]+probeCleanupScratchSuffix {
				return os.Stat(name)
			}
			require.NoError(t, os.WriteFile(side, []byte("w39 foreign substitute"), 0o600))
			require.NoError(t, os.Remove(opened[0]))
			require.NoError(t, os.Rename(side, opened[0]))
			return nil, os.ErrNotExist
		},
		rename: func(string, string) error { t.Fatal("no rename runs for a substitute"); return nil },
		remove: func(string) error { t.Fatal("a substitute is never unlinked"); return nil },
	}
	got, err := probeCaseSensitive(ops, root)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.False(t, got)
	body, rerr := os.ReadFile(opened[0])
	require.NoError(t, rerr)
	require.Equal(t, "w39 foreign substitute", string(body), "the substitute stays byte-intact at the create-path")
}

func TestProbeNormalizationInsensitiveW39_SubstituteAtCreatePathRefusesUnlink(t *testing.T) {
	root := t.TempDir()
	side := filepath.Join(root, "w39-foreign-plant")
	var opened []string
	ops := caseProbeOps{
		openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
			opened = append(opened, name)
			return os.OpenFile(name, flag, perm)
		},
		stat: func(name string) (os.FileInfo, error) {
			if name == opened[0] || name == opened[0]+probeCleanupScratchSuffix {
				return os.Stat(name)
			}
			require.NoError(t, os.WriteFile(side, []byte("w39 foreign substitute"), 0o600))
			require.NoError(t, os.Remove(opened[0]))
			require.NoError(t, os.Rename(side, opened[0]))
			return nil, os.ErrNotExist
		},
		rename: func(string, string) error { t.Fatal("no rename runs for a substitute"); return nil },
		remove: func(string) error { t.Fatal("a substitute is never unlinked"); return nil },
	}
	got, err := probeNormalizationInsensitive(ops, root)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.False(t, got)
	body, rerr := os.ReadFile(opened[0])
	require.NoError(t, rerr)
	require.Equal(t, "w39 foreign substitute", string(body), "the substitute stays byte-intact at the create-path")
}

func k4SetSeams(t *testing.T, separators, caseSensitive bool) {
	t.Helper()
	previousSeparators := PathBackslashesAreSeparators
	previousProbe := CaseSensitiveProbe
	PathBackslashesAreSeparators = separators
	CaseSensitiveProbe = func(string) (bool, error) { return caseSensitive, nil }
	ResetCaseSensitivityCache()
	t.Cleanup(func() {
		PathBackslashesAreSeparators = previousSeparators
		CaseSensitiveProbe = previousProbe
		ResetCaseSensitivityCache()
	})
}

func TestWhitespace_K4TakeoverSweepAndGroupingStayDisjoint(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/k4-whitespace"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	destA := dir + "/poster.jpg"
	destB := destA + " "

	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})

	for _, tc := range []struct {
		name          string
		separators    bool
		caseSensitive bool
	}{
		{"posix-sensitive", false, true},
		{"posix-insensitive", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k4SetSeams(t, tc.separators, tc.caseSensitive)

			groups := make(map[string][]string)
			for _, d := range []string{destA, destA, destB} {
				key := DestKey(d)
				groups[key] = append(groups[key], d)
			}
			require.Len(t, groups, 2, "poster.jpg and 'poster.jpg ' form disjoint journal chains")
			require.Len(t, groups[DestKey(destA)], 2)
			require.Len(t, groups[DestKey(destB)], 1)
		})
	}

	t.Run("locks", func(t *testing.T) {
		registry := NewKeyedLockRegistry()
		releaseA := registry.Acquire(destA)

		acquiredB := make(chan func(), 1)
		go func() { acquiredB <- registry.Acquire(destB) }()
		select {
		case releaseB := <-acquiredB:
			releaseB()
		case <-time.After(2 * time.Second):
			t.Fatal("the whitespace sibling must not wait on the plain name's mutex")
		}

		var folded atomic.Bool
		done := make(chan struct{})
		go func() {
			registry.Acquire(strings.ToUpper(destA))()
			folded.Store(true)
			close(done)
		}()
		time.Sleep(30 * time.Millisecond)
		require.False(t, folded.Load(), "case-variant of the held name still contends (fold preserved)")
		releaseA()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("case-variant acquisition never unblocked")
		}
	})

}

type w10ProbeFile struct {
	err error
}

func (f w10ProbeFile) Close() error { return f.err }

func (w10ProbeFile) Stat() (os.FileInfo, error) { return nil, nil }

func TestIsCaseSensitiveRoot_ProbeFailureRetriesAndNilFallbackCaches(t *testing.T) {
	previous := CaseSensitiveProbe
	t.Cleanup(func() {
		CaseSensitiveProbe = previous
		ResetCaseSensitivityCache()
	})

	root := t.TempDir()
	calls := 0
	probeErr := errors.New("unwritable")
	CaseSensitiveProbe = func(string) (bool, error) {
		calls++
		return true, probeErr
	}
	ResetCaseSensitivityCache()
	require.True(t, IsCaseSensitiveRoot(root), "probe failure preserves case distinctions")
	require.True(t, IsCaseSensitiveRoot(root), "an uncached failure keeps the conservative posture per call")
	require.Equal(t, 2, calls, "probe failure is not cached — the second derivation re-probes")

	upper := filepath.Join(root, "A", "x.jpg")
	lower := filepath.Join(root, "a", "x.jpg")
	require.NotEqual(t, DestKeyForRoot(root, upper), DestKeyForRoot(root, lower),
		"first-probe-error keeps spellings distinct only while the root stays undecidable")
	CaseSensitiveProbe = func(string) (bool, error) { calls++; return false, nil }
	require.False(t, IsCaseSensitiveRoot(root), "the retried probe folds after the transient failure clears")
	require.Equal(t, DestKeyForRoot(root, upper), DestKeyForRoot(root, lower),
		"first-probe-error → second derivation re-probes and folds correctly afterward")
	require.False(t, IsCaseSensitiveRoot(root), "the recovered definitive outcome IS cached")
	require.Equal(t, 5, calls, "every undecidable derivation re-probed (two direct + one per DestKeyForRoot); the recovered definitive publish is then served from cache")

	CaseSensitiveProbe = nil
	ResetCaseSensitivityCache()
	require.False(t, IsCaseSensitiveRoot(t.TempDir()), "the nil probe seam is a deliberate forced-insensitive test posture, not a probe failure")
	require.False(t, IsCaseSensitiveRoot(""), "an empty root is normalized before probing")
}

func TestDestinationProbeRoot_StopsAtUnstatableFilesystemRoot(t *testing.T) {
	previous := probeRootStat
	t.Cleanup(func() { probeRootStat = previous })
	probeRootStat = func(string) (os.FileInfo, error) { return nil, errors.New("stat unavailable") }
	require.Equal(t, cleanProbeRoot("/"), destinationProbeRoot("/"))
}

func TestProbeCaseSensitive_CoversOpenCloseAndCleanupFailures(t *testing.T) {
	root := t.TempDir()
	openErr := errors.New("open failed")
	ops := caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return nil, openErr },
	}
	got, err := probeCaseSensitive(ops, root)
	require.ErrorIs(t, err, openErr)
	require.False(t, got)

	closeErr := errors.New("close failed")
	ops = caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return w10ProbeFile{err: closeErr}, nil },
		remove:   func(string) error { return nil },
	}
	got, err = probeCaseSensitive(ops, root)
	require.ErrorIs(t, err, closeErr)
	require.False(t, got)

	_ = errors.New("cleanup failed")
	ops = caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return w10ProbeFile{}, nil },
		stat:     func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		remove:   func(string) error { t.Fatal("unreachable: w58 never removes an unproven claim"); return nil },
	}
	got, err = probeCaseSensitive(ops, root)
	require.NoError(t, err)
	require.True(t, got, "the alternate was never found at the path — case-sensitive verdict stands")
}

func w13SetProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	previous := CaseSensitiveProbe
	CaseSensitiveProbe = probe
	ResetCaseSensitivityCache()
	t.Cleanup(func() {
		CaseSensitiveProbe = previous
		ResetCaseSensitivityCache()
	})
}

func TestIsCaseSensitiveRootW13_SlowProbeDoesNotSerializeOtherRoots(t *testing.T) {
	blockedRoot := t.TempDir()
	freeRoot := t.TempDir()
	release := make(chan struct{})
	var blockedCalls atomic.Int32
	w13SetProbe(t, func(root string) (bool, error) {
		if root == cleanProbeRoot(blockedRoot) {
			blockedCalls.Add(1)
			<-release
			return true, nil
		}
		return false, nil
	})

	blockedDone := make(chan bool, 1)
	go func() { blockedDone <- IsCaseSensitiveRoot(blockedRoot) }()
	require.Eventually(t, func() bool { return blockedCalls.Load() == 1 },
		2*time.Second, time.Millisecond, "the blocked root's probe must be in flight")

	freeDone := make(chan bool, 1)
	go func() { freeDone <- IsCaseSensitiveRoot(freeRoot) }()
	select {
	case got := <-freeDone:
		require.False(t, got)
	case <-time.After(2 * time.Second):
		t.Fatal("a second root serialized behind another root's in-flight probe (mutex held across filesystem IO)")
	}

	close(release)
	select {
	case got := <-blockedDone:
		require.True(t, got)
	case <-time.After(2 * time.Second):
		t.Fatal("the blocked probe never finished after release")
	}
}

func TestIsCaseSensitiveRootW13_ConcurrentFirstProbesPublishOnePosture(t *testing.T) {
	root := t.TempDir()
	var entered atomic.Int32
	probeInFlight := make(chan struct{})
	releaseProbe := make(chan struct{})
	w13SetProbe(t, func(string) (bool, error) {
		if entered.Add(1) == 1 {
			close(probeInFlight)
		}
		<-releaseProbe
		return true, nil
	})

	var wg sync.WaitGroup
	results := make([]bool, 3)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = IsCaseSensitiveRoot(root)
	}()
	require.Eventually(t, func() bool { return entered.Load() == 1 },
		2*time.Second, time.Millisecond, "the racing flight leader must be probing")
	for i := 1; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = IsCaseSensitiveRoot(root)
		}(i)
	}
	require.Never(t, func() bool { return entered.Load() != 1 },
		200*time.Millisecond, time.Millisecond, "no second probe while the first is in flight")
	close(releaseProbe)
	wg.Wait()
	require.Equal(t, int32(1), entered.Load(),
		"three racing first-time callers share ONE probe (single-flight)")
	require.True(t, results[0])
	require.True(t, results[1])
	require.True(t, results[2], "flight sharers converge on the leader's posture")
	require.True(t, IsCaseSensitiveRoot(root),
		"the definitive outcome is adopted from cache afterwards")
	require.Equal(t, int32(1), entered.Load(), "a cached root is not re-probed after publication")
}

func TestProbeCaseSensitiveW17B_SensitiveRootPreservesUppercaseUserFile(t *testing.T) {
	root := t.TempDir()
	ops := &w17BProbeFS{
		caseSensitive: true,
		seedAlternate: true,
		files:         make(map[string]w17BProbeEntry),
	}
	prev := probeSameFile
	probeSameFile = func(a, b os.FileInfo) bool { return a == b }
	t.Cleanup(func() { probeSameFile = prev })

	got, err := probeCaseSensitive(ops.ops(), root)
	require.NoError(t, err)
	require.True(t, got, "a distinct user-owned alternate spelling must not downgrade the root to insensitive")
	require.Len(t, ops.opened, 1)
	require.Len(t, ops.removed, 1, "cleanup unlinks once, through the take-aside scratch name")
	require.Equal(t, ops.opened[0]+probeCleanupScratchSuffix, ops.removed[0],
		"the ONLY unlink targets the verified object's scratch name (wave-39 bound cleanup)")
	require.NotEqual(t, ops.userPath, ops.removed[0])
	require.Equal(t, "user-owned probe", ops.files[ops.key(ops.userPath)].content)
}

type w17BProbeFS struct {
	caseSensitive bool
	seedAlternate bool
	files         map[string]w17BProbeEntry
	opened        []string
	removed       []string
	userPath      string
}

type w17BProbeEntry struct {
	path    string
	content string
}

func (f *w17BProbeFS) ops() caseProbeOps {
	return caseProbeOps{
		openFile: f.openFile,
		stat:     f.stat,
		rename:   f.rename,
		remove:   f.remove,
	}
}

func (f *w17BProbeFS) openFile(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
	if flag&os.O_CREATE == 0 {
		entry, ok := f.files[f.key(name)]
		if !ok {
			return nil, os.ErrNotExist
		}
		return w17BProbeFile{info: w17BProbeInfo{path: entry.path}}, nil
	}
	if f.seedAlternate && len(f.opened) == 0 {
		f.userPath = filepath.Join(filepath.Dir(name), strings.ToUpper(filepath.Base(name)))
		f.files[f.key(f.userPath)] = w17BProbeEntry{path: f.userPath, content: "user-owned probe"}
	}
	f.opened = append(f.opened, name)
	key := f.key(name)
	if _, exists := f.files[key]; exists {
		return nil, os.ErrExist
	}
	f.files[key] = w17BProbeEntry{path: name}
	return w17BProbeFile{info: w17BProbeInfo{path: name}}, nil
}

func (f *w17BProbeFS) stat(name string) (os.FileInfo, error) {
	entry, ok := f.files[f.key(name)]
	if !ok {
		return nil, os.ErrNotExist
	}
	return w17BProbeInfo{path: entry.path}, nil
}

func (f *w17BProbeFS) rename(oldPath, newPath string) error {
	oldKey, newKey := f.key(oldPath), f.key(newPath)
	entry, ok := f.files[oldKey]
	if !ok {
		return os.ErrNotExist
	}
	if _, occupied := f.files[newKey]; occupied {
		return os.ErrExist
	}
	delete(f.files, oldKey)
	f.files[newKey] = entry
	return nil
}

func (f *w17BProbeFS) remove(name string) error {
	f.removed = append(f.removed, name)
	key := f.key(name)
	if _, ok := f.files[key]; !ok {
		return os.ErrNotExist
	}
	delete(f.files, key)
	return nil
}

func (f *w17BProbeFS) key(name string) string {
	if f.caseSensitive {
		return name
	}
	return strings.ToLower(name)
}

type w17BProbeFile struct {
	info os.FileInfo
}

func (w17BProbeFile) Close() error { return nil }

func (f w17BProbeFile) Stat() (os.FileInfo, error) { return f.info, nil }

type w17BProbeInfo struct{ path string }

func (i w17BProbeInfo) Name() string     { return filepath.Base(i.path) }
func (w17BProbeInfo) Size() int64        { return 0 }
func (w17BProbeInfo) Mode() os.FileMode  { return 0o600 }
func (w17BProbeInfo) ModTime() time.Time { return time.Time{} }
func (w17BProbeInfo) IsDir() bool        { return false }
func (w17BProbeInfo) Sys() any           { return nil }

func TestCaseProbeNameW21_EntropyFailureUsesNonSensitiveFallback(t *testing.T) {
	previous := caseProbeRandReader
	t.Cleanup(func() { caseProbeRandReader = previous })

	caseProbeRandReader = strings.NewReader("")
	fallbackName := caseProbeName()
	require.True(t, strings.HasPrefix(fallbackName, ".javinizer_case_probe_"+strconv.Itoa(os.Getpid())+"_"))

	caseProbeRandReader = nil
	nilReaderName := caseProbeName()
	require.NotEqual(t, fallbackName, nilReaderName)
}

func TestProbeCaseSensitiveW21_ExistRetryIsBounded(t *testing.T) {
	var opened []string
	ops := caseProbeOps{
		openFile: func(name string, _ int, _ os.FileMode) (caseProbeFile, error) {
			opened = append(opened, name)
			return nil, os.ErrExist
		},
		stat: func(string) (os.FileInfo, error) {
			t.Fatal("stat must not run when no probe was created")
			return nil, nil
		},
		remove: func(string) error {
			t.Fatal("cleanup must not remove a path that was never created")
			return nil
		},
	}

	got, err := probeCaseSensitive(ops, t.TempDir())
	require.ErrorIs(t, err, os.ErrExist)
	require.False(t, got, "exhausted collisions fail closed")
	require.Len(t, opened, caseProbeMaxAttempts)
	for i := 1; i < len(opened); i++ {
		require.NotEqual(t, opened[i-1], opened[i], "each collision retry must use fresh entropy")
	}
}

var dirTierEquivalentSpellings = []struct {
	name     string
	spelling string
}{
	{"canonical", "/beta/dst"},
	{"trailing slash", "/beta/dst/"},
	{"double slash", "/beta//dst//"},
	{"terminal dot", "/beta/dst/."},
	{"terminal dot then slash", "/beta/dst/./"},
	{"interior dotdot", "/beta/other/../dst"},
	{"terminal dotdot", "/beta/dst/x/.."},
	{"terminal dotdot with slash", "/beta/dst/x/../"},
	{"case variant", "/BETA/DsT"},
	{"backslash spelling", `\beta\dst\`},
}

func TestKeyedLock_DirTier_EquivalentSpellingsSerialize(t *testing.T) {
	previous := PathBackslashesAreSeparators
	PathBackslashesAreSeparators = true
	t.Cleanup(func() { PathBackslashesAreSeparators = previous })

	for _, tc := range dirTierEquivalentSpellings {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("rename waits for child write", func(t *testing.T) {
				r := NewKeyedLockRegistry()
				child := r.AcquireDirShared(tc.spelling)
				rename := make(chan func(), 1)
				go func() { rename <- r.AcquireDirExclusive("/beta/dst") }()
				select {
				case rel := <-rename:
					rel()
					t.Fatalf("exclusive hold must block behind a shared hold on equivalent spelling %q", tc.spelling)
				case <-time.After(50 * time.Millisecond):
				}
				child()
				select {
				case rel := <-rename:
					rel()
				case <-time.After(2 * time.Second):
					t.Fatal("exclusive acquisition never granted after shared release")
				}
			})
			t.Run("child write waits for rename", func(t *testing.T) {
				r := NewKeyedLockRegistry()
				rename := r.AcquireDirExclusive("/beta/dst")
				child := make(chan func(), 1)
				go func() { child <- r.AcquireDirShared(tc.spelling) }()
				select {
				case rel := <-child:
					rel()
					t.Fatalf("shared hold on equivalent spelling %q must block behind an exclusive hold", tc.spelling)
				case <-time.After(50 * time.Millisecond):
				}
				rename()
				select {
				case rel := <-child:
					rel()
				case <-time.After(2 * time.Second):
					t.Fatal("shared acquisition never granted after exclusive release")
				}
			})
		})
	}
}

func countingProbeSeams(t *testing.T, caseSensitive, normInsensitive bool) (caseCalls, normCalls *int) {
	t.Helper()
	ResetCaseSensitivityCache()
	ResetNormalizationCache()
	cc, nc := 0, 0
	prevCase, prevNorm := CaseSensitiveProbe, NormalizationProbe
	CaseSensitiveProbe = func(string) (bool, error) { cc++; return caseSensitive, nil }
	NormalizationProbe = func(string) (bool, error) { nc++; return normInsensitive, nil }
	t.Cleanup(func() {
		CaseSensitiveProbe = prevCase
		NormalizationProbe = prevNorm
		ResetCaseSensitivityCache()
		ResetNormalizationCache()
	})
	return &cc, &nc
}

func TestDestKeyResolver_KeyNonProbing(t *testing.T) {
	t.Run("uncached roots fall back to the conservative posture without probing", func(t *testing.T) {
		caseCalls, normCalls := countingProbeSeams(t, false, true)
		dir := t.TempDir()
		r := NewDestKeyResolver()
		upper := r.KeyNonProbing(filepath.Join(dir, "Movie.mkv"))
		lower := r.KeyNonProbing(filepath.Join(dir, "movie.mkv"))
		assert.NotEqual(t, upper, lower, "unknown case posture preserves case distinctions")
		nfc := r.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv"))
		nfd := r.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv"))
		assert.NotEqual(t, nfc, nfd, "unknown normalization posture preserves normalization distinctions")
		assert.Equal(t, 0, *caseCalls, "no case probe")
		assert.Equal(t, 0, *normCalls, "no normalization probe")
	})

	t.Run("fully cached roots derive the definitive posture with zero probes and freeze it", func(t *testing.T) {
		caseCalls, normCalls := countingProbeSeams(t, false, true)
		dir := t.TempDir()
		IsCaseSensitiveRoot(dir)
		IsNormalizationInsensitiveRoot(dir)
		require.Equal(t, 1, *caseCalls)
		require.Equal(t, 1, *normCalls)

		r := NewDestKeyResolver()
		key := r.KeyNonProbing(filepath.Join(dir, "Movie.mkv"))
		assert.Equal(t, 1, *caseCalls, "no new case probe")
		assert.Equal(t, 1, *normCalls, "no new normalization probe")
		assert.Equal(t, r.KeyNonProbing(filepath.Join(dir, "movie.mkv")), key,
			"cached-insensitive postures fold case variants")
		assert.Equal(t, r.KeyNonProbing(filepath.Join(dir, "caf\u00e9.mkv")), r.KeyNonProbing(filepath.Join(dir, "cafe\u0301.mkv")),
			"cached normalization-insensitivity folds NFC/NFD variants")
		assert.Equal(t, r.Key(filepath.Join(dir, "MOVIE.mkv")), key, "frozen posture matches Key derivation")
		assert.Equal(t, 1, *caseCalls)
		assert.Equal(t, 1, *normCalls)
	})

}

func w24SetNormProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	previous := NormalizationProbe
	NormalizationProbe = probe
	ResetNormalizationCache()
	t.Cleanup(func() {
		NormalizationProbe = previous
		ResetNormalizationCache()
	})
}

func TestIsNormalizationInsensitiveRootW24_NilProbeForcesInsensitive(t *testing.T) {
	w24SetNormProbe(t, nil)
	require.True(t, IsNormalizationInsensitiveRoot(t.TempDir()),
		"nil probe seam = deliberate forced-insensitive posture")
}

func TestIsNormalizationInsensitiveRootW24_ConcurrentFirstProbesPublishOnePosture(t *testing.T) {
	root := t.TempDir()
	var entered atomic.Int32
	probeInFlight := make(chan struct{})
	releaseProbe := make(chan struct{})
	w24SetNormProbe(t, func(string) (bool, error) {
		if entered.Add(1) == 1 {
			close(probeInFlight)
		}
		<-releaseProbe
		return true, nil
	})

	var wg sync.WaitGroup
	results := make([]bool, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = IsNormalizationInsensitiveRoot(root)
	}()
	require.Eventually(t, func() bool { return entered.Load() == 1 },
		2*time.Second, time.Millisecond, "the flight leader must be probing")
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1] = IsNormalizationInsensitiveRoot(root)
	}()
	require.Never(t, func() bool { return entered.Load() != 1 },
		200*time.Millisecond, time.Millisecond, "no second probe while the first is in flight")
	close(releaseProbe)
	wg.Wait()
	require.Equal(t, int32(1), entered.Load(),
		"racing first-time callers share ONE probe (single-flight)")
	require.True(t, results[0])
	require.True(t, results[1], "the flight sharer converges on the leader's posture")
	require.True(t, IsNormalizationInsensitiveRoot(root),
		"the definitive outcome is adopted from cache afterwards")
	require.Equal(t, int32(1), entered.Load(), "a cached root is not re-probed after publication")
}

func TestProbeNormalizationInsensitiveW24_IndeterminateStatFailsClosed(t *testing.T) {
	statErr := errors.New("w24 indeterminate stat")
	removed := 0
	ops := caseProbeOps{
		openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
			return os.OpenFile(name, flag, perm)
		},
		stat: func(string) (os.FileInfo, error) { return nil, statErr },
		remove: func(name string) error {
			removed++
			return os.Remove(name)
		},
	}
	got, err := probeNormalizationInsensitive(ops, t.TempDir())
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	require.Zero(t, removed, "wave-39: with the lookup indeterminate the bound cleanup has no identity proof to unlink against — the probe is left for the next retry rather than unlinked by a bare pathname")
}

func TestProbeNormalizationInsensitiveW24_CollisionRetriesWithFreshName(t *testing.T) {
	root := t.TempDir()
	var opened []string
	ops := caseProbeOps{
		openFile: func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
			if flag&os.O_CREATE == 0 {
				return os.OpenFile(name, flag, perm)
			}
			opened = append(opened, name)
			if len(opened) == 1 {
				return nil, os.ErrExist
			}
			return os.OpenFile(name, flag, perm)
		},
		stat: func(name string) (os.FileInfo, error) {
			if name == opened[len(opened)-1] || name == opened[len(opened)-1]+probeCleanupScratchSuffix {
				return os.Stat(name)
			}
			return nil, os.ErrNotExist
		},
		rename: probeRenameNoReplace,
		remove: os.Remove,
	}
	got, err := probeNormalizationInsensitive(ops, root)
	require.NoError(t, err)
	require.False(t, got)
	require.Len(t, opened, 2)
	require.NotEqual(t, opened[0], opened[1], "EEXIST retry draws a fresh process-unique name")
}

type w24CloseErrProbeFile struct{ err error }

func (f w24CloseErrProbeFile) Close() error { return f.err }

func (w24CloseErrProbeFile) Stat() (os.FileInfo, error) { return nil, nil }

func TestProbeNormalizationInsensitiveW24_CloseErrorPropagates(t *testing.T) {
	closeErr := errors.New("w24 close failure")
	removed := 0
	ops := caseProbeOps{
		openFile: func(string, int, os.FileMode) (caseProbeFile, error) { return w24CloseErrProbeFile{closeErr}, nil },
		stat:     func(string) (os.FileInfo, error) { t.Fatal("unused on the close-failure leg"); return nil, nil },
		remove:   func(string) error { removed++; return nil },
	}
	got, err := probeNormalizationInsensitive(ops, t.TempDir())
	require.ErrorIs(t, err, closeErr)
	require.False(t, got)
	require.Zero(t, removed, "unproven identity never pathname-unlinks")
}

func TestKeyedLockRegistry_DefaultFoldAndKeepsEmpty(t *testing.T) {
	r := NewKeyedLockRegistry()

	rel := r.AcquireMany([]string{""})
	r.mu.Lock()
	_, hasEmpty := r.locks[foldKeyedLock("")]
	lockCount := len(r.locks)
	r.mu.Unlock()
	require.True(t, hasEmpty)
	require.Equal(t, 1, lockCount)

	done := make(chan struct{})
	go func() {
		r.Acquire(".")()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("default registry must keep empty key folded to '.' and contend with Acquire('.')")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked Acquire('.') never released")
	}

	relPath := r.Acquire("a//b")
	pathDone := make(chan struct{})
	go func() {
		r.Acquire("A/B")()
		close(pathDone)
	}()
	select {
	case <-pathDone:
		t.Fatal("default registry must normalize path separators and case-fold")
	case <-time.After(30 * time.Millisecond):
	}
	relPath()
	select {
	case <-pathDone:
	case <-time.After(time.Second):
		t.Fatal("blocked Acquire('A/B') never released")
	}

	nilNorm := NewKeyedLockRegistryWithNormalizer(nil, false)
	relNil := nilNorm.AcquireMany([]string{""})
	nilNorm.mu.Lock()
	_, nilHasEmpty := nilNorm.locks[foldKeyedLock("")]
	nilNorm.mu.Unlock()
	require.True(t, nilHasEmpty)
	relNil()
}

func TestKeyedLockRegistry_CustomNormalizerAndSkipEmpty(t *testing.T) {
	var calls atomic.Int32
	fold := func(s string) string {
		calls.Add(1)
		return strings.ToUpper(strings.TrimSpace(s))
	}
	r := NewKeyedLockRegistryWithNormalizer(fold, true)

	relEmpty := r.AcquireMany([]string{"", "   "})
	r.mu.Lock()
	require.Empty(t, r.locks)
	r.mu.Unlock()
	relEmpty()

	relSingleEmpty := r.Acquire("")
	r.mu.Lock()
	_, hasRawEmpty := r.locks[""]
	r.mu.Unlock()
	require.True(t, hasRawEmpty)
	relSingleEmpty()

	calls.Store(0)
	rel := r.AcquireMany([]string{"abc", " ABC ", ""})
	require.Equal(t, int32(3), calls.Load())
	r.mu.Lock()
	require.Len(t, r.locks, 1)
	_, hasABC := r.locks["ABC"]
	r.mu.Unlock()
	require.True(t, hasABC)

	done := make(chan struct{})
	go func() {
		r.AcquireShared(" abc ")()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("AcquireShared must use custom normalizer and block behind exclusive hold")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked AcquireShared never released")
	}

	relNoPath := r.Acquire("a/b")
	relDoubleSlash := r.Acquire("a//b")
	relDoubleSlash()
	relNoPath()
}

func TestFoldKeyedLock_NormalizesSeparatorsAndCase(t *testing.T) {
	previous := PathBackslashesAreSeparators
	PathBackslashesAreSeparators = true
	t.Cleanup(func() { PathBackslashesAreSeparators = previous })

	require.Equal(t, foldKeyedLock("/DST/a/Poster.JPG"), foldKeyedLock("/dst/a/poster.jpg"))
	require.Equal(t, foldKeyedLock("/dst/A/poster.jpg"), foldKeyedLock("\\dst\\A\\poster.jpg"))
	require.Equal(t, DestKey("/dst/A/poster.jpg"), DestKey("\\dst\\A\\poster.jpg"))
	require.NotEqual(t, foldKeyedLock("/dst/a/poster.jpg"), foldKeyedLock("/dst/b/poster.jpg"))

	r := NewKeyedLockRegistry()
	releaseA := r.Acquire("/dst/X/poster.jpg")
	acquired := make(chan func(), 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		acquired <- r.Acquire("\\dst\\x\\poster.JPG")
	}()
	select {
	case releaseB := <-acquired:
		releaseB()
		t.Fatal("differently-spelled key must contend on the same lock")
	default:
	}
	releaseA()
	releaseB := <-acquired
	releaseB()
	wg.Wait()
}

func TestSharedRegistries_HandLocksBack(t *testing.T) {
	jl := SharedJournalLocks()
	dl := SharedDestLocks()
	require.NotNil(t, jl)
	require.NotNil(t, dl)

	rel := jl.Acquire("journal-op-cover")
	done := make(chan struct{})
	go func() { dl.Acquire("dest-cover")(); close(done) }()
	time.Sleep(25 * time.Millisecond)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("acquire on fresh key must proceed")
	}
	rel()
}

func TestKeyedLock_AcquirePair_DedupAndOrder(t *testing.T) {
	r := NewKeyedLockRegistry()
	rel := r.AcquirePair("/b", "/a")
	done := make(chan struct{})
	go func() { r.Acquire("/a")(); close(done) }()
	select {
	case <-done:
		t.Fatal("key /a must be held")
	case <-time.After(30 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked acquire never released")
	}

	rel2 := r.AcquirePair("/x", "x")
	rel2()

	rel3 := r.AcquirePair("", " ")
	rel3()

	var hits atomic.Int32
	many := r.AcquireMany([]string{"/c", "/b", "/a", "/a"})
	go func() {
		r.Acquire("/b")()
		hits.Add(1)
	}()
	time.Sleep(30 * time.Millisecond)
	require.Equal(t, int32(0), hits.Load(), "held by Many")
	many()
	deadline := time.Now().Add(time.Second)
	for hits.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	require.Equal(t, int32(1), hits.Load())
}

type w38ProbeInfo struct{ marker byte }

func (*w38ProbeInfo) Name() string       { return "probe" }
func (*w38ProbeInfo) Size() int64        { return 0 }
func (*w38ProbeInfo) Mode() os.FileMode  { return 0o600 }
func (*w38ProbeInfo) ModTime() time.Time { return time.Time{} }
func (*w38ProbeInfo) IsDir() bool        { return false }
func (*w38ProbeInfo) Sys() any           { return nil }

type w38StatProbeFile struct {
	info     os.FileInfo
	statErr  error
	closeErr error
}

func (f w38StatProbeFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }
func (f w38StatProbeFile) Close() error               { return f.closeErr }

func TestProbeCaseSensitiveW38_HandleStatFailureFailsClosed(t *testing.T) {
	statErr := errors.New("w38 handle stat wedged")
	removed := 0
	ops := caseProbeOps{
		openFile: func(name string, _ int, _ os.FileMode) (caseProbeFile, error) {
			real, err := os.Create(name)
			if err != nil {
				return nil, err
			}
			if err := real.Close(); err != nil {
				return nil, err
			}
			return w38StatProbeFile{statErr: statErr}, nil
		},
		stat: func(string) (os.FileInfo, error) {
			t.Fatal("no verdict runs on a failed identity capture")
			return nil, nil
		},
		remove: func(name string) error {
			removed++
			return os.Remove(name)
		},
	}
	got, err := probeCaseSensitive(ops, t.TempDir())
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	require.Zero(t, removed, "w58: unproven identity never pathname-unlinks — the O_EXCL claim may now be foreign")
}

func TestProbeNormalizationInsensitiveW38_HandleStatFailureFailsClosed(t *testing.T) {
	statErr := errors.New("w38 handle stat wedged")
	removed := 0
	ops := caseProbeOps{
		openFile: func(name string, _ int, _ os.FileMode) (caseProbeFile, error) {
			real, err := os.Create(name)
			if err != nil {
				return nil, err
			}
			withClosedW39(t, real)
			return w38StatProbeFile{statErr: statErr}, nil
		},
		stat: func(string) (os.FileInfo, error) {
			t.Fatal("no verdict runs on a failed identity capture")
			return nil, nil
		},
		remove: func(name string) error {
			removed++
			return os.Remove(name)
		},
	}
	got, err := probeNormalizationInsensitive(ops, t.TempDir())
	require.ErrorIs(t, err, statErr)
	require.False(t, got)
	require.Zero(t, removed, "w58: unproven identity never pathname-unlinks")
}

func withClosedW39(t *testing.T, f *os.File) {
	t.Helper()
	require.NoError(t, f.Close())
}

func w25CaseCacheHas(root string) bool {
	caseSensitivityCacheMu.Lock()
	defer caseSensitivityCacheMu.Unlock()
	_, ok := caseSensitivityCache[cleanProbeRoot(root)]
	return ok
}

func w25NormCacheHas(root string) bool {
	normalizationCacheMu.Lock()
	defer normalizationCacheMu.Unlock()
	_, ok := normalizationCache[cleanProbeRoot(root)]
	return ok
}

func w25SetCaseProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	previous := CaseSensitiveProbe
	CaseSensitiveProbe = probe
	ResetCaseSensitivityCache()
	t.Cleanup(func() {
		CaseSensitiveProbe = previous
		ResetCaseSensitivityCache()
	})
}

func w25SetNormProbe(t *testing.T, probe caseSensitivityProbe) {
	t.Helper()
	previous := NormalizationProbe
	NormalizationProbe = probe
	ResetNormalizationCache()
	t.Cleanup(func() {
		NormalizationProbe = previous
		ResetNormalizationCache()
	})
}

func TestIsCaseSensitiveRootW25_SingleFlightErrorSharedThenRetry(t *testing.T) {
	root := t.TempDir()
	probeErr := errors.New("w25 blocked then failing probe")
	var calls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	w25SetCaseProbe(t, func(string) (bool, error) {
		if calls.Add(1) == 1 {
			close(inFlight)
		}
		<-release
		return false, probeErr
	})

	const sharers = 3
	results := make([]bool, sharers)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = IsCaseSensitiveRoot(root)
	}()
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("the flight leader never entered the probe")
	}
	for i := 1; i < sharers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = IsCaseSensitiveRoot(root)
		}(i)
	}
	require.Never(t, func() bool { return calls.Load() != 1 },
		200*time.Millisecond, time.Millisecond, "joiners share the in-flight probe instead of re-probing")
	close(release)
	wg.Wait()

	require.Equal(t, int32(1), calls.Load(), "one probe served every concurrent caller")
	for i, got := range results {
		require.True(t, got, "sharer %d gets the conservative error posture", i)
	}
	require.False(t, w25CaseCacheHas(root), "the failed flight leaves the cache EMPTY")

	CaseSensitiveProbe = func(string) (bool, error) { calls.Add(1); return false, nil }
	require.False(t, IsCaseSensitiveRoot(root), "the retry folds once the probe recovers")
	require.Equal(t, int32(2), calls.Load(), "exactly one retry probe; its definitive publish caches")
	require.True(t, w25CaseCacheHas(root))
}

func TestIsNormalizationInsensitiveRootW25_SingleFlightErrorSharedThenRetry(t *testing.T) {
	root := t.TempDir()
	probeErr := errors.New("w25 blocked then failing norm probe")
	var calls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	w25SetNormProbe(t, func(string) (bool, error) {
		if calls.Add(1) == 1 {
			close(inFlight)
		}
		<-release
		return true, probeErr
	})

	results := make([]bool, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = IsNormalizationInsensitiveRoot(root)
	}()
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("the flight leader never entered the probe")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1] = IsNormalizationInsensitiveRoot(root)
	}()
	require.Never(t, func() bool { return calls.Load() != 1 },
		200*time.Millisecond, time.Millisecond, "the joiner shares the in-flight probe")
	close(release)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load(), "one probe served the racing callers")
	require.False(t, results[0])
	require.False(t, results[1], "the sharer also gets the conservative error posture")
	require.False(t, w25NormCacheHas(root), "the failed flight leaves the cache EMPTY")

	NormalizationProbe = func(string) (bool, error) { calls.Add(1); return false, nil }
	require.False(t, IsNormalizationInsensitiveRoot(root), "the retry gets the definitive sensitive answer")
	require.Equal(t, int32(2), calls.Load())
	require.True(t, w25NormCacheHas(root), "definitive answers cache even after a failed flight")
}

func TestIsCaseSensitiveRootW25_SingleFlightSuccessShared(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	w25SetCaseProbe(t, func(string) (bool, error) {
		if calls.Add(1) == 1 {
			close(inFlight)
		}
		<-release
		return false, nil
	})

	const sharers = 4
	results := make([]bool, sharers)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = IsCaseSensitiveRoot(root)
		}(i)
	}
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("no probe entered")
	}
	require.Never(t, func() bool { return calls.Load() != 1 },
		200*time.Millisecond, time.Millisecond)
	close(release)
	wg.Wait()
	require.Equal(t, int32(1), calls.Load(), "all callers shared ONE probe")
	for i, got := range results {
		require.False(t, got, "sharer %d converged on the definitive insensitive answer", i)
	}
	require.True(t, w25CaseCacheHas(root), "the definitive outcome published once")
	require.False(t, IsCaseSensitiveRoot(root), "post-publication reads hit the cache")
	require.Equal(t, int32(1), calls.Load())
}

func TestKeyedLock_AcquireShared_ConcurrentHoldersOverlap(t *testing.T) {
	r := NewKeyedLockRegistry()
	entered := make(chan struct{}, 2)
	releaseEnter := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel := r.AcquireShared("/shared/dir")
			entered <- struct{}{}
			<-releaseEnter
			rel()
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(time.Until(deadline)):
			t.Fatal("second shared holder must overlap the first")
		}
	}
	close(releaseEnter)
	wg.Wait()
}

func TestKeyedLock_AcquireShared_ExclusiveExcludesBothWays(t *testing.T) {
	t.Run("exclusive waits for shared drain", func(t *testing.T) {
		r := NewKeyedLockRegistry()
		hold := r.AcquireShared("/rw/dir")
		granted := make(chan func(), 1)
		go func() { granted <- r.Acquire("/rw/dir") }()
		select {
		case rel := <-granted:
			rel()
			t.Fatal("exclusive acquisition proceeded while a shared hold was live")
		case <-time.After(50 * time.Millisecond):
		}
		hold()
		select {
		case rel := <-granted:
			rel()
		case <-time.After(2 * time.Second):
			t.Fatal("exclusive acquisition never granted after shared drain")
		}
	})
	t.Run("shared waits behind exclusive", func(t *testing.T) {
		r := NewKeyedLockRegistry()
		hold := r.Acquire("/rw/dir2")
		granted := make(chan func(), 1)
		go func() { granted <- r.AcquireShared("/rw/dir2") }()
		select {
		case rel := <-granted:
			rel()
			t.Fatal("shared acquisition proceeded while an exclusive hold was live")
		case <-time.After(50 * time.Millisecond):
		}
		hold()
		select {
		case rel := <-granted:
			rel()
		case <-time.After(2 * time.Second):
			t.Fatal("shared acquisition never granted after exclusive release")
		}
	})
}

func TestKeyedLock_AcquireShared_QueuedExclusiveWinsOverLateReaders(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/prio")
	excl := make(chan func(), 1)
	go func() { excl <- r.Acquire("/prio") }()
	time.Sleep(50 * time.Millisecond)
	late := make(chan func(), 1)
	go func() { late <- r.AcquireShared("/prio") }()
	time.Sleep(50 * time.Millisecond)
	select {
	case rel := <-late:
		rel()
		t.Fatal("late shared hold must queue behind the already-waiting exclusive acquisition")
	default:
	}
	hold()
	select {
	case rel := <-excl:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("queued exclusive acquisition never granted")
	}
	select {
	case rel := <-late:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("late shared hold never granted after the exclusive released")
	}
}

func TestKeyedLock_SharedReleaseKeepsEntryWhileExclusiveWaits(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/waiter-pin")
	done := make(chan func(), 1)
	go func() { done <- r.Acquire("/waiter-pin") }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		refs := r.locks[foldKeyedLock("/waiter-pin")].refs
		r.mu.Unlock()
		if refs == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exclusive waiter never registered on the entry")
		}
		time.Sleep(2 * time.Millisecond)
	}
	hold()
	r.mu.Lock()
	_, present := r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.True(t, present, "entry must survive while an exclusive waiter is queued on it")
	rel := <-done
	rel()
	r.mu.Lock()
	_, present = r.locks[foldKeyedLock("/waiter-pin")]
	r.mu.Unlock()
	require.False(t, present, "entry evicted once the final waiter releases")
}

func TestKeyedLock_SharedExclusiveChurn_Bounded(t *testing.T) {
	r := NewKeyedLockRegistry()
	var wg sync.WaitGroup
	const keyCount = 25
	var inFlight [keyCount]atomic.Int32
	var maxExclusive [keyCount]atomic.Int32
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				ki := j % keyCount
				key := fmt.Sprintf("/churn-%d", ki)
				if i%2 == 0 {
					rel := r.Acquire(key)
					cur := inFlight[ki].Add(1)
					for {
						m := maxExclusive[ki].Load()
						if cur <= m || maxExclusive[ki].CompareAndSwap(m, cur) {
							break
						}
					}
					time.Sleep(time.Millisecond)
					inFlight[ki].Add(-1)
					rel()
				} else {
					rel := r.AcquireShared(key)
					rel()
				}
			}
		}(i)
	}
	wg.Wait()
	for ki := 0; ki < keyCount; ki++ {
		require.Equal(t, int32(1), maxExclusive[ki].Load(), "exclusive holders of one key must never overlap, under shared traffic too (key /churn-%d)", ki)
	}
	r.mu.Lock()
	size := len(r.locks)
	r.mu.Unlock()
	require.Equal(t, 0, size, "mixed shared/exclusive churn must leave the registry empty (bounded)")
}

func TestKeyedLock_AcquireShared_FoldsLikeExclusive(t *testing.T) {
	previous := PathBackslashesAreSeparators
	PathBackslashesAreSeparators = true
	t.Cleanup(func() { PathBackslashesAreSeparators = previous })

	r := NewKeyedLockRegistry()
	hold := r.AcquireShared("/DST/Sub")
	granted := make(chan func(), 1)
	go func() { granted <- r.Acquire("\\dst\\sub") }()
	select {
	case rel := <-granted:
		rel()
		t.Fatal("differently-spelled key must contend with the shared hold")
	case <-time.After(50 * time.Millisecond):
	}
	hold()
	select {
	case rel := <-granted:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("folded exclusive acquisition never granted after shared release")
	}
}

func TestKeyedLock_DirTier_RWDiscipline(t *testing.T) {
	r := NewKeyedLockRegistry()
	a := r.AcquireDirShared("/tier/dir")
	b := r.AcquireDirShared("/tier/dir")
	excl := make(chan func(), 1)
	go func() { excl <- r.AcquireDirExclusive("/tier/dir") }()
	select {
	case rel := <-excl:
		rel()
		t.Fatal("exclusive dir hold must wait for shared dir holds to drain")
	case <-time.After(50 * time.Millisecond):
	}
	a()
	b()
	select {
	case rel := <-excl:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("exclusive dir hold never granted after shared drain")
	}

	hold := r.AcquireDirExclusive("/tier/dir2")
	sh := make(chan func(), 1)
	go func() { sh <- r.AcquireDirShared("/tier/dir2") }()
	select {
	case rel := <-sh:
		rel()
		t.Fatal("shared dir hold entered under a live exclusive dir hold")
	case <-time.After(50 * time.Millisecond):
	}
	hold()
	select {
	case rel := <-sh:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("shared dir hold never granted after exclusive release")
	}
}

func TestKeyedLock_DirTier_NeverAliasesFileTier(t *testing.T) {
	r := NewKeyedLockRegistry()
	dirHold := r.AcquireDirExclusive("/same/name")
	fileGranted := make(chan func(), 1)
	go func() { fileGranted <- r.Acquire("/same/name") }()
	select {
	case rel := <-fileGranted:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("file-tier acquisition must not contend with the directory tier")
	}
	dirHold()

	fileHold := r.Acquire("/same/name2")
	dirGranted := make(chan func(), 1)
	go func() { dirGranted <- r.AcquireDirExclusive("/same/name2") }()
	select {
	case rel := <-dirGranted:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("directory-tier acquisition must not contend with the file tier")
	}
	fileHold()
}

func TestKeyedLock_DirTier_DotDotSpellingContends(t *testing.T) {
	r := NewKeyedLockRegistry()
	hold := r.AcquireDirExclusive("/x/../tiered")
	blocked := make(chan func(), 1)
	go func() { blocked <- r.AcquireDirShared("/tiered") }()
	select {
	case rel := <-blocked:
		rel()
		t.Fatal("dotdot-cleaned spelling of one directory must contend on one tier key")
	case <-time.After(50 * time.Millisecond):
	}
	hold()
	select {
	case rel := <-blocked:
		rel()
	case <-time.After(2 * time.Second):
		t.Fatal("tier acquisition never granted after release")
	}
}

func TestKeyedLock_NestedDirThenFileDistinctKeys_NoDeadlock(t *testing.T) {
	r := NewKeyedLockRegistry()
	const dir = "/nest"
	file := dir + "/movie.mkv"
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			relDir := r.AcquireDirShared(dir)
			relFile := r.Acquire(file)
			relFile()
			relDir()
		}()
		go func() {
			defer wg.Done()
			<-start
			relDir := r.AcquireDirExclusive(dir)
			relFile := r.Acquire(file)
			relFile()
			relDir()
		}()
	}
	close(start)
	waitCh := make(chan struct{})
	go func() { wg.Wait(); close(waitCh) }()
	select {
	case <-waitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("nested dir-then-file acquisitions deadlocked")
	}
	r.mu.Lock()
	size := len(r.locks)
	r.mu.Unlock()
	require.Equal(t, 0, size)
}
