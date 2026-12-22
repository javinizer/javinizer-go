//go:build !windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stubNoClobberProbe(t *testing.T, fn func(afero.Fs, string, string) error) {
	t.Helper()
	prev := publishNoClobberProbe
	publishNoClobberProbe = fn
	t.Cleanup(func() { publishNoClobberProbe = prev })
}

func stubNoClobberDirID(t *testing.T, fn func(string) string) {
	t.Helper()
	prev := noClobberProbeDirID
	noClobberProbeDirID = fn
	t.Cleanup(func() { noClobberProbeDirID = prev })
}

func stubDirIDSeq(t *testing.T, ids ...string) {
	t.Helper()
	idx := 0
	stubNoClobberDirID(t, func(string) string {
		v := ids[idx]
		if idx < len(ids)-1 {
			idx++
		}
		return v
	})
}

func stubPublishNoReplaceLink(t *testing.T, fn func(string, string) error) {
	t.Helper()
	prev := publishNoReplaceLink
	publishNoReplaceLink = fn
	t.Cleanup(func() { publishNoReplaceLink = prev })
}

func stubPublishNoReplaceRemove(t *testing.T, fn func(string) error) {
	t.Helper()
	prev := publishNoReplaceRemove
	publishNoReplaceRemove = fn
	t.Cleanup(func() { publishNoReplaceRemove = prev })
}

func stubRollbackVerify(t *testing.T, fn func(string, os.FileInfo) (bool, error)) {
	t.Helper()
	prev := publishNoReplaceRollbackVerify
	publishNoReplaceRollbackVerify = fn
	t.Cleanup(func() { publishNoReplaceRollbackVerify = prev })
}

func stubStagedVerify(t *testing.T, fn func(string, os.FileInfo) (bool, error)) {
	t.Helper()
	prev := publishNoReplaceStagedVerify
	publishNoReplaceStagedVerify = fn
	t.Cleanup(func() { publishNoReplaceStagedVerify = prev })
}

func fallbackStage(t *testing.T) (src, dst string) {
	t.Helper()
	dir := t.TempDir()
	src, dst = filepath.Join(dir, "staged.bin"), filepath.Join(dir, "poster.jpg")
	writeFileOS(t, src, "staged bytes", 0o644)
	return src, dst
}

func wedgeRemoveSrc(t *testing.T, src string, err error) {
	t.Helper()
	stubPublishNoReplaceRemove(t, func(n string) error {
		if n == src {
			return err
		}
		return os.Remove(n)
	})
}

func TestNoClobberProbe_VerdictsAndCaching(t *testing.T) {
	refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	t.Run("verdicts", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			err        error
			conclusive bool
		}{
			{"capable", nil, true},
			{"eperm", refusal, true},
			{"enosys", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.ENOSYS), true},
			{"eopnotsupp", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EOPNOTSUPP), true},
			{"enotsup", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.ENOTSUP), true},
			{"io", syscall.EIO, false},
			{"access", syscall.EACCES, false},
			{"untyped", syscall.EPERM, false},
			{"unsupported without errno", ErrPublishNoReplaceUnsupported, false},
			{"unsupported transient", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EACCES), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir, calls := t.TempDir(), 0
				stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
					calls++
					if calls > 1 || tc.err == nil {
						return PublishNoReplace(fs, s, d)
					}
					return tc.err
				})
				err := ProbeNoClobberPublish(afero.NewOsFs(), dir)
				if tc.err == nil {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, tc.err)
				}
				err = ProbeNoClobberPublish(afero.NewOsFs(), filepath.Join(dir, "unused", ".."))
				if tc.conclusive && tc.err != nil {
					require.ErrorIs(t, err, tc.err)
				} else {
					require.NoError(t, err)
				}
				want := 2
				if tc.conclusive {
					want = 1
				}
				require.Equal(t, want, calls)
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				require.Empty(t, entries)
			})
		}
	})

	t.Run("bypass and path failure", func(t *testing.T) {
		stubNoClobberProbe(t, func(afero.Fs, string, string) error { t.Fatal("unexpected publish"); return nil })
		require.NoError(t, ProbeNoClobberPublish(afero.NewMemMapFs(), "/missing"))
		platform := noClobberProbePlatform
		noClobberProbePlatform = "windows"
		t.Cleanup(func() { noClobberProbePlatform = platform })
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), "/missing"))
		noClobberProbePlatform = platform
		prev := noClobberProbeAbs
		noClobberProbeAbs = func(string) (string, error) { return "", syscall.ENOENT }
		t.Cleanup(func() { noClobberProbeAbs = prev })
		require.ErrorContains(t, ProbeNoClobberPublish(afero.NewOsFs(), "."), "resolve no-clobber probe directory")
	})

	t.Run("creation and stat failures", func(t *testing.T) {
		require.ErrorContains(t, ProbeNoClobberPublish(afero.NewOsFs(), filepath.Join(t.TempDir(), "missing")), "create no-clobber probe")
		prev := createNoClobberProbe
		t.Cleanup(func() { createNoClobberProbe = prev })
		var file afero.File
		createNoClobberProbe = func(fs afero.Fs, dest, suffix string, start uint64, mode os.FileMode) (string, afero.File, error) {
			p, fh, err := prev(fs, dest, suffix, start, mode)
			require.NoError(t, err)
			file = fh
			return p, &hookFile{File: fh, stat: func() (os.FileInfo, error) { return nil, syscall.EIO }}, nil
		}
		dir := t.TempDir()
		require.ErrorContains(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), "capture no-clobber probe identity")
		_, err := file.Stat()
		require.Error(t, err)
	})

	t.Run("exclusive collision and ordinal advance", func(t *testing.T) {
		dir := t.TempDir()
		planted := filepath.Join(dir, ".nrprobe."+strconv.FormatUint(noreplaceOrdinal.Load()+1, 16))
		writeFileOS(t, planted, "foreign", 0o600)
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
		require.Equal(t, "foreign", mustReadOS(t, planted))

		dir2, base, calls := t.TempDir(), noreplaceOrdinal.Load(), 0
		for i := uint64(1); i <= 3; i++ {
			writeFileOS(t, filepath.Join(dir2, ".nrprobe."+strconv.FormatUint(base+i, 16)), "held", 0o600)
		}
		blocked := filepath.Join(dir2, ".nrprobe."+strconv.FormatUint(base+4, 16)+".published")
		writeFileOS(t, blocked, "held", 0o600)
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
			calls++
			if d == blocked {
				return fmt.Errorf("occupied sibling: %w", ErrPublishCollision)
			}
			return PublishNoReplace(fs, s, d)
		})
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir2))
		require.Equal(t, 2, calls)
	})

	t.Run("collision retry and exhausted", func(t *testing.T) {
		dir, calls := t.TempDir(), 0
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
			if calls++; calls == 1 {
				return fmt.Errorf("planted sibling: %w", ErrPublishCollision)
			}
			return PublishNoReplace(fs, s, d)
		})
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
		require.Equal(t, 2, calls)
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
		require.Equal(t, 2, calls)

		dir2, calls2 := t.TempDir(), 0
		stubNoClobberProbe(t, func(afero.Fs, string, string) error {
			calls2++
			return fmt.Errorf("planted sibling: %w", ErrPublishCollision)
		})
		err := ProbeNoClobberPublish(afero.NewOsFs(), dir2)
		require.ErrorIs(t, err, ErrPublishCollision)
		require.Equal(t, noClobberProbeMaxAttempts, calls2)
	})

	t.Run("single flight and directory identity", func(t *testing.T) {
		var calls atomic.Int32
		entered, release := make(chan struct{}), make(chan struct{})
		slow, other := t.TempDir(), t.TempDir()
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
			calls.Add(1)
			if filepath.Dir(s) == slow {
				close(entered)
				<-release
			}
			return PublishNoReplace(fs, s, d)
		})
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() { defer wg.Done(); _ = ProbeNoClobberPublish(afero.NewOsFs(), slow) }()
		}
		<-entered
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), other))
		close(release)
		wg.Wait()
		require.EqualValues(t, 2, calls.Load())

		dir, mount, mCalls := t.TempDir(), "mountA", 0
		stubNoClobberDirID(t, func(string) string { return mount })
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
			mCalls++
			if mount == "mountA" {
				return refusal
			}
			return PublishNoReplace(fs, s, d)
		})
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), refusal)
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), refusal)
		require.Equal(t, 1, mCalls)
		mount = "mountB"
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
		require.Equal(t, 2, mCalls)

		stubNoClobberDirID(t, func(string) string { return "" })
		d2, dCalls := t.TempDir(), 0
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { dCalls++; return PublishNoReplace(fs, s, d) })
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d2))
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d2))
		require.Equal(t, 1, dCalls)
		prevStat := noClobberProbeStat
		t.Cleanup(func() { noClobberProbeStat = prevStat })
		noClobberProbeStat = func(string) (os.FileInfo, error) { return nil, syscall.EIO }
		require.Empty(t, noClobberDirIdentity(t.TempDir()))
		noClobberProbeStat = func(string) (os.FileInfo, error) { return stubFileInfo{mode: os.ModeDir, sys: struct{}{}}, nil }
		require.Empty(t, noClobberDirIdentity(t.TempDir()))
		noClobberProbeStat = prevStat
		require.NotEmpty(t, noClobberDirIdentity(t.TempDir()))
	})

	t.Run("inflight waiter and drift", func(t *testing.T) {
		dir := t.TempDir()
		stubNoClobberDirID(t, func(string) string { return "w" })
		key := dir + "|w"
		flight := &noClobberFlight{done: make(chan struct{}), err: syscall.EIO, id: "w"}
		noClobberCacheMu.Lock()
		noClobberInflight[key] = flight
		noClobberCacheMu.Unlock()
		close(flight.done)
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), syscall.EIO)
		noClobberCacheMu.Lock()
		delete(noClobberInflight, key)
		noClobberCacheMu.Unlock()
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { return PublishNoReplace(fs, s, d) })
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))

		d2, c2 := t.TempDir(), 0
		stubDirIDSeq(t, "A", "B", "B", "B")
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { c2++; return PublishNoReplace(fs, s, d) })
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d2))
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d2))
		require.Equal(t, 2, c2)

		d3, idx, c3 := t.TempDir(), 0, 0
		stubNoClobberDirID(t, func(string) string {
			idx++
			if idx%2 == 0 {
				return "A"
			}
			return ""
		})
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { c3++; return PublishNoReplace(fs, s, d) })
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), d3), ErrNoClobberProbeUnstable)
		require.Equal(t, noClobberProbeMaxAttempts, c3)

		d4, c4 := t.TempDir(), 0
		stubDirIDSeq(t, "A", "A", "A", "B", "B", "B", "B")
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
			if c4++; c4 == 1 {
				return refusal
			}
			return PublishNoReplace(fs, s, d)
		})
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), d4), refusal)
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d4))
		require.Equal(t, 2, c4)

		d5, c5 := t.TempDir(), 0
		stubDirIDSeq(t, "A", "B")
		stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { c5++; return PublishNoReplace(fs, s, d) })
		f5 := &noClobberFlight{done: make(chan struct{}), err: refusal, id: "A"}
		noClobberCacheMu.Lock()
		noClobberInflight[d5+"|A"] = f5
		noClobberCacheMu.Unlock()
		t.Cleanup(func() { noClobberCacheMu.Lock(); delete(noClobberInflight, d5+"|A"); noClobberCacheMu.Unlock() })
		close(f5.done)
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d5))
		require.Equal(t, 1, c5)

		d6, sample, c6 := t.TempDir(), 0, 0
		stubNoClobberDirID(t, func(string) string { sample++; return string(rune('A' + sample/2)) })
		noClobberCacheMu.Lock()
		for _, id := range []string{"A", "B", "C"} {
			noClobberCache[d6+"|"+id] = refusal
		}
		noClobberCacheMu.Unlock()
		t.Cleanup(func() {
			noClobberCacheMu.Lock()
			for _, id := range []string{"A", "B", "C"} {
				delete(noClobberCache, d6+"|"+id)
			}
			noClobberCacheMu.Unlock()
		})
		stubNoClobberProbe(t, func(afero.Fs, string, string) error { c6++; return nil })
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), d6), ErrNoClobberProbeUnstable)
		require.Zero(t, c6)
	})

	t.Run("copy integration", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "out", "movie.mp4")
		require.NoError(t, os.Mkdir(src, 0o700))
		stubNoClobberProbe(t, func(afero.Fs, string, string) error { return refusal })
		require.ErrorIs(t, CopyFileNoReplace(afero.NewOsFs(), src, dst), refusal)

		d2 := t.TempDir()
		s2, dst2 := filepath.Join(d2, "source"), filepath.Join(d2, "out")
		writeFileOS(t, s2, "payload", 0o600)
		stubNoClobberProbe(t, PublishNoReplace)
		require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), d2))
		hookNoReplacePlantSeams(t, func() { _ = os.WriteFile(dst2, []byte("foreign"), 0o600) })
		require.ErrorIs(t, CopyFileNoReplace(afero.NewOsFs(), s2, dst2), ErrPublishCollision)
		require.Equal(t, "foreign", mustReadOS(t, dst2))
	})
}

func TestNoClobberProbeBoundUnlinkAndCleanup(t *testing.T) {
	dir := t.TempDir()
	path, foreign := filepath.Join(dir, "probe"), filepath.Join(dir, "foreign")
	fh, err := os.Create(path)
	require.NoError(t, err)
	defer fh.Close()
	created, err := fh.Stat()
	require.NoError(t, err)
	writeFileOS(t, foreign, "foreign", 0o600)
	other := stubOSStat(t, foreign)
	for _, tc := range []struct {
		name                       string
		fd                         caseProbeFile
		identity, lookup           os.FileInfo
		lookupErr, removeErr, want error
		removes                    int
	}{
		{"fstat error", w40FailStatFile{syscall.EIO}, created, created, nil, nil, syscall.EIO, 0},
		{"no identity", fh, nil, created, nil, nil, ErrTakeAsideForeign, 0},
		{"descriptor swap", w40ScratchFile{other}, created, created, nil, nil, ErrTakeAsideForeign, 0},
		{"lookup error", fh, created, nil, syscall.EACCES, nil, syscall.EACCES, 0},
		{"vanished", fh, created, nil, os.ErrNotExist, nil, os.ErrNotExist, 0},
		{"pathname swap", fh, created, other, nil, nil, ErrTakeAsideForeign, 0},
		{"unlink error", fh, created, created, nil, syscall.EPERM, syscall.EPERM, 1},
		{"unlink vanished", fh, created, created, nil, os.ErrNotExist, os.ErrNotExist, 1},
		{"success", fh, created, created, nil, nil, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed := 0
			ops := caseProbeOps{
				stat:   func(p string) (os.FileInfo, error) { require.Equal(t, path, p); return tc.lookup, tc.lookupErr },
				remove: func(p string) error { require.Equal(t, path, p); removed++; return tc.removeErr },
				rename: func(string, string) error { t.Fatal("must never vacate"); return nil },
			}
			err := unlinkNoClobberProbe(ops, path, tc.fd, tc.identity)
			if tc.want == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.want)
			}
			require.Equal(t, tc.removes, removed)
		})
	}

	for _, capable := range []bool{false, true} {
		for _, sub := range []bool{false, true} {
			t.Run(fmt.Sprintf("capable=%v/sub=%v", capable, sub), func(t *testing.T) {
				d := t.TempDir()
				prev := noClobberProbeOps
				t.Cleanup(func() { noClobberProbeOps = prev })
				if !sub {
					noClobberProbeOps.remove = func(string) error { return syscall.EINVAL }
				}
				calls, retained := 0, ""
				refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
				stubNoClobberProbe(t, func(fs afero.Fs, s, dst string) error {
					calls++
					retained = s
					if capable {
						require.NoError(t, PublishNoReplace(fs, s, dst))
						retained = dst
					}
					if sub {
						require.NoError(t, os.Rename(retained, retained+".saved"))
						writeFileOS(t, retained, "foreign", 0o600)
					}
					if capable {
						return nil
					}
					return refusal
				})
				for range 2 {
					err := ProbeNoClobberPublish(afero.NewOsFs(), d)
					if capable {
						require.NoError(t, err)
					} else {
						require.ErrorIs(t, err, refusal)
						require.NotErrorIs(t, err, syscall.EINVAL)
					}
				}
				require.Equal(t, 1, calls)
				if sub {
					require.Equal(t, "foreign", mustReadOS(t, retained))
				}
			})
		}
	}

	t.Run("symlink substitution", func(t *testing.T) {
		d, source := t.TempDir(), ""
		stubNoClobberProbe(t, func(_ afero.Fs, s, _ string) error {
			source = s
			require.NoError(t, os.Rename(s, s+".saved"))
			require.NoError(t, os.Symlink(s+".saved", s))
			return fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
		})
		require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), d), ErrPublishNoReplaceUnsupported)
		info, err := os.Lstat(source)
		require.NoError(t, err)
		require.NotZero(t, info.Mode()&os.ModeSymlink)
	})
}

func TestPublishNoReplaceRemoveBound_Legs(t *testing.T) {
	errStaged, errLink := errors.New("staged stat wedged"), errors.New("link wedged")
	for _, tc := range []struct {
		name string
		fn   func(int) (bool, error)
		want error
	}{
		{"first indeterminate", func(int) (bool, error) { return false, errStaged }, errStaged},
		{"first mismatch", func(int) (bool, error) { return false, nil }, ErrTakeAsideForeign},
		{"second indeterminate", func(c int) (bool, error) {
			if c == 2 {
				return false, errLink
			}
			return true, nil
		}, errLink},
		{"second divergence", func(c int) (bool, error) { return c == 1, nil }, ErrTakeAsideForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			stubStagedVerify(t, func(string, os.FileInfo) (bool, error) { calls++; return tc.fn(calls) })
			require.ErrorIs(t, publishNoReplaceRemoveBound("/src", nil), tc.want)
		})
	}
	f := filepath.Join(t.TempDir(), "staged")
	writeFileOS(t, f, "staged-bytes", 0o644)
	info, err := os.Lstat(f)
	require.NoError(t, err)
	require.NoError(t, publishNoReplaceRemoveBound(f, info))
	_, lerr := os.Lstat(f)
	require.ErrorIs(t, lerr, os.ErrNotExist)
}

func TestPublishNoReplaceFallback_Matrix(t *testing.T) {
	unlinkErr, rollbackErr, reverifyErr := errors.New("staged unlink wedged"), errors.New("rollback unlink wedged"), errors.New("reverify wedged")

	t.Run("happy and occupied", func(t *testing.T) {
		src, dst := fallbackStage(t)
		require.NoError(t, publishNoReplaceFallback(src, dst))
		require.Equal(t, "staged bytes", mustReadOS(t, dst))
		_, err := os.Stat(src)
		require.ErrorIs(t, err, os.ErrNotExist)

		s2, d2 := fallbackStage(t)
		writeFileOS(t, d2, "racer", 0o644)
		err = publishNoReplaceFallback(s2, d2)
		require.ErrorIs(t, err, ErrPublishCollision)
		require.True(t, PublishRefusal(err))
		require.NotErrorIs(t, err, ErrPublishCompleted)
		require.Equal(t, "racer", mustReadOS(t, d2))

		dir := t.TempDir()
		err = publishNoReplaceFallback(filepath.Join(dir, "missing.tmp"), filepath.Join(dir, "poster.jpg"))
		require.ErrorIs(t, err, ErrPublishNoReplaceLinkFailed)
		require.NotErrorIs(t, err, ErrPublishCollision)
	})

	t.Run("rollback and staged verify legs", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			setup     func(*testing.T, string, string)
			wantIs    []error
			wantNotIs []error
			wantSub   string
			wantDst   string
			wantSrc   string
		}{
			{"clean rollback", func(t *testing.T, s, _ string) { wedgeRemoveSrc(t, s, unlinkErr) }, []error{unlinkErr}, []error{ErrPublishNoReplaceRollbackUnverified, ErrPublishCompleted}, "staged cleanup failed", "", "staged bytes"},
			{"both fail", func(t *testing.T, s, _ string) {
				stubPublishNoReplaceRemove(t, func(n string) error {
					if n == s {
						return unlinkErr
					}
					return rollbackErr
				})
			}, []error{rollbackErr, ErrPublishCompleted}, nil, "AND publish rollback failed", "staged bytes", "staged bytes"},
			{"rollback foreign refused", func(t *testing.T, s, _ string) {
				wedgeRemoveSrc(t, s, unlinkErr)
				stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, nil })
			}, []error{unlinkErr, ErrPublishNoReplaceRollbackUnverified}, []error{ErrPublishCompleted}, "", "staged bytes", ""},
			{"rollback indeterminate refused", func(t *testing.T, s, _ string) {
				wedgeRemoveSrc(t, s, unlinkErr)
				stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, reverifyErr })
			}, []error{unlinkErr, reverifyErr, ErrPublishNoReplaceRollbackUnverified}, []error{ErrPublishCompleted}, "", "staged bytes", ""},
			{"rollback dst vanished", func(t *testing.T, s, _ string) {
				wedgeRemoveSrc(t, s, unlinkErr)
				stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, os.ErrNotExist })
			}, []error{unlinkErr}, []error{ErrPublishNoReplaceRollbackUnverified, ErrPublishCompleted}, "", "", ""},
			{"staged swap keeps foreign", func(t *testing.T, s, _ string) {
				foreign := filepath.Join(filepath.Dir(s), "foreign.bin")
				writeFileOS(t, foreign, "FOREIGN", 0o644)
				stubPublishNoReplaceLink(t, func(a, b string) error {
					if err := os.Link(a, b); err != nil {
						return err
					}
					return os.Rename(foreign, a)
				})
			}, []error{ErrPublishNoReplaceStagedUnverified, ErrPublishCompleted}, []error{ErrPublishCollision}, "", "staged bytes", "FOREIGN"},
			{"staged indeterminate refused", func(t *testing.T, _, _ string) {
				stubStagedVerify(t, func(string, os.FileInfo) (bool, error) { return false, reverifyErr })
			}, []error{reverifyErr, ErrPublishNoReplaceStagedUnverified, ErrPublishCompleted}, nil, "", "staged bytes", "staged bytes"},
			{"symlink swap on src does not delete foreign dst", func(t *testing.T, _, d string) {
				prev := publishNoReplaceRemoveBound
				t.Cleanup(func() { publishNoReplaceRemoveBound = prev })
				publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error {
					require.NoError(t, os.Remove(d))
					writeFileOS(t, d, "foreign occupant", 0o644)
					require.NoError(t, os.Remove(s))
					require.NoError(t, os.Symlink(d, s))
					return unlinkErr
				}
			}, []error{unlinkErr, ErrPublishNoReplaceRollbackUnverified}, []error{ErrPublishCompleted}, "", "foreign occupant", ""},
			{"vanished live src still verifies pre-link id", func(t *testing.T, _, d string) {
				prev := publishNoReplaceRemoveBound
				t.Cleanup(func() { publishNoReplaceRemoveBound = prev })
				publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error { require.NoError(t, os.Remove(s)); return unlinkErr }
				stubPublishNoReplaceRemove(t, func(n string) error {
					if n == d {
						return rollbackErr
					}
					return os.Remove(n)
				})
			}, []error{ErrPublishCompleted, rollbackErr}, nil, "", "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				src, dst := fallbackStage(t)
				tc.setup(t, src, dst)
				err := publishNoReplaceFallback(src, dst)
				for _, w := range tc.wantIs {
					require.ErrorIs(t, err, w)
				}
				for _, w := range tc.wantNotIs {
					require.NotErrorIs(t, err, w)
				}
				if tc.wantSub != "" {
					require.Contains(t, err.Error(), tc.wantSub)
				}
				if tc.wantDst != "" {
					require.Equal(t, tc.wantDst, mustReadOS(t, dst))
				}
				if tc.wantSrc != "" {
					require.Equal(t, tc.wantSrc, mustReadOS(t, src))
				}
			})
		}
	})

	t.Run("staged vanished mid-window succeeds", func(t *testing.T) {
		src, dst := fallbackStage(t)
		stubPublishNoReplaceLink(t, func(s, d string) error {
			if err := os.Link(s, d); err != nil {
				return err
			}
			return os.Remove(s)
		})
		require.NoError(t, publishNoReplaceFallback(src, dst))
		require.Equal(t, "staged bytes", mustReadOS(t, dst))
	})

	t.Run("real verify closures", func(t *testing.T) {
		src, dst := fallbackStage(t)
		srcInfo, err := os.Lstat(src)
		require.NoError(t, err)
		ok, err := publishNoReplaceRollbackVerify(dst, nil)
		require.False(t, ok)
		require.ErrorIs(t, err, os.ErrInvalid)
		ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
		require.False(t, ok)
		require.ErrorIs(t, err, os.ErrNotExist)
		writeFileOS(t, dst, "foreign", 0o644)
		ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
		require.NoError(t, err)
		require.False(t, ok)
		require.NoError(t, os.Remove(dst))
		require.NoError(t, os.Link(src, dst))
		ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
		require.NoError(t, err)
		require.True(t, ok)

		ok, err = publishNoReplaceStagedVerify(src, srcInfo)
		require.NoError(t, err)
		require.True(t, ok)
		ok, err = publishNoReplaceStagedVerify(filepath.Join(filepath.Dir(src), "missing"), srcInfo)
		require.False(t, ok)
		require.ErrorIs(t, err, os.ErrNotExist)
		occ := filepath.Join(filepath.Dir(src), "occ")
		writeFileOS(t, occ, "occ", 0o644)
		ok, err = publishNoReplaceStagedVerify(occ, srcInfo)
		require.NoError(t, err)
		require.False(t, ok)
		rs := filepath.Join(filepath.Dir(src), "rs")
		writeFileOS(t, rs, "stamped", 0o644)
		rBefore, _ := os.Lstat(rs)
		require.NoError(t, os.Chtimes(rs, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)))
		ok, err = publishNoReplaceStagedVerify(rs, rBefore)
		require.NoError(t, err)
		require.False(t, ok)
		rz := filepath.Join(filepath.Dir(src), "rz")
		writeFileOS(t, rz, "a", 0o644)
		zBefore, _ := os.Lstat(rz)
		writeFileOS(t, rz, "grown-bytes", 0o644)
		require.NoError(t, os.Chtimes(rz, zBefore.ModTime(), zBefore.ModTime()))
		ok, err = publishNoReplaceStagedVerify(rz, zBefore)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("link errno classification", func(t *testing.T) {
		for _, errno := range []error{syscall.EPERM, syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.ENOTSUP} {
			stubPublishNoReplaceLink(t, func(string, string) error { return errno })
			src, dst := fallbackStage(t)
			err := publishNoReplaceFallback(src, dst)
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.ErrorIs(t, err, errno)
			require.NotErrorIs(t, err, ErrPublishCollision)
		}
		for _, errno := range []error{syscall.EMLINK, syscall.EACCES, syscall.EIO} {
			stubPublishNoReplaceLink(t, func(string, string) error { return errno })
			src, dst := fallbackStage(t)
			err := publishNoReplaceFallback(src, dst)
			require.ErrorIs(t, err, ErrPublishNoReplaceLinkFailed)
			require.ErrorIs(t, err, errno)
			require.False(t, PublishRefusal(err))
			require.False(t, PublishCompleted(err))
		}
	})

	for _, tc := range []struct {
		err  error
		want bool
	}{
		{ErrPublishCompleted, true},
		{fmt.Errorf("wrap: %w", ErrPublishCompleted), true},
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", ErrPublishCompleted)), true},
		{ErrPublishCollision, false},
		{ErrPublishNoReplaceUnsupported, false},
		{errors.New("plain"), false},
		{nil, false},
	} {
		require.Equal(t, tc.want, PublishCompleted(tc.err))
	}
}

func TestFoldKeyedLock_NormalizesNFCAndNFD(t *testing.T) {
	nfc, nfd := "/library/caf\u00e9/movie.mp4", "/library/cafe\u0301/movie.mp4"
	assert.Equal(t, foldKeyedLock(nfc), foldKeyedLock(nfd))
	reg := NewKeyedLockRegistry()
	rel := reg.Acquire(nfc)
	done := make(chan struct{})
	go func() { r2 := reg.Acquire(nfd); close(done); r2() }()
	select {
	case <-done:
		t.Fatal("NFD path should block while NFC path holds lock")
	default:
	}
	rel()
	<-done
}

func TestReplacementProbePIDAliveAware_POSIXOutcomes(t *testing.T) {
	oldFind, oldSig := replacementFindProcess, replacementSignalZero
	t.Cleanup(func() { replacementFindProcess, replacementSignalZero = oldFind, oldSig })
	replacementFindProcess = func(int) (*os.Process, error) { return nil, errors.New("find wedged") }
	require.Equal(t, replacementPIDUnprobeable, replacementProbePIDAliveAwarePlatform(os.Getpid()))
	replacementFindProcess = func(int) (*os.Process, error) { return &os.Process{}, nil }
	for _, tc := range []struct {
		err  error
		want replacementPIDLiveness
	}{
		{nil, replacementPIDAlive},
		{syscall.EPERM, replacementPIDAlive},
		{syscall.ESRCH, replacementPIDDead},
		{os.ErrProcessDone, replacementPIDDead},
		{errors.New("signal wedged"), replacementPIDUnprobeable},
	} {
		replacementSignalZero = func(*os.Process) error { return tc.err }
		require.Equal(t, tc.want, replacementProbePIDAliveAwarePlatform(os.Getpid()))
	}
}
