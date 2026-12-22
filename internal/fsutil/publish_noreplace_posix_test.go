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

func w32FallbackStage(t *testing.T) (src, dst string) {
	t.Helper()
	dir := t.TempDir()
	src, dst = filepath.Join(dir, "staged.bin"), filepath.Join(dir, "poster.jpg")
	writeFileOS(t, src, "staged bytes", 0o644)
	return src, dst
}

func TestNoClobberProbeVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		conclusive bool
	}{
		{"capable", nil, true},
		{"eperm", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM), true},
		{"enosys", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.ENOSYS), true},
		{"eopnotsupp", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EOPNOTSUPP), true},
		{"enotsup", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.ENOTSUP), true},
		{"io", syscall.EIO, false},
		{"access", syscall.EACCES, false},
		{"untyped capability", syscall.EPERM, false},
		{"unsupported without errno", ErrPublishNoReplaceUnsupported, false},
		{"unsupported transient", fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EACCES), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, calls := t.TempDir(), 0
			stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
				calls++
				require.Equal(t, dir, filepath.Dir(s))
				require.Equal(t, dir, filepath.Dir(d))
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
			want := 1
			if !tc.conclusive {
				want = 2
			}
			require.Equal(t, want, calls)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestNoClobberProbeBypassAndPathFailure(t *testing.T) {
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
}

func TestNoClobberProbeCreationFailures(t *testing.T) {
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
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestNoClobberProbeExclusiveCollision(t *testing.T) {
	dir := t.TempDir()
	planted := filepath.Join(dir, ".nrprobe."+strconv.FormatUint(noreplaceOrdinal.Load()+1, 16))
	writeFileOS(t, planted, "foreign", 0o600)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, "foreign", mustReadOS(t, planted))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestNoClobberProbeBoundUnlink(t *testing.T) {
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
}

func TestNoClobberProbeCleanupNeverMasksVerdict(t *testing.T) {
	for _, capable := range []bool{false, true} {
		for _, sub := range []bool{false, true} {
			t.Run(fmt.Sprintf("capable=%v/substitution=%v", capable, sub), func(t *testing.T) {
				dir := t.TempDir()
				prev := noClobberProbeOps
				t.Cleanup(func() { noClobberProbeOps = prev })
				if !sub {
					noClobberProbeOps.remove = func(string) error { return syscall.EINVAL }
				}
				calls, retained := 0, ""
				refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
				stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
					calls++
					retained = s
					if capable {
						require.NoError(t, PublishNoReplace(fs, s, d))
						retained = d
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
					err := ProbeNoClobberPublish(afero.NewOsFs(), dir)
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
}

func TestNoClobberProbeSymlinkSubstitution(t *testing.T) {
	dir, source := t.TempDir(), ""
	stubNoClobberProbe(t, func(_ afero.Fs, s, _ string) error {
		source = s
		require.NoError(t, os.Rename(s, s+".saved"))
		require.NoError(t, os.Symlink(s+".saved", s))
		return fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	})
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), ErrPublishNoReplaceUnsupported)
	info, err := os.Lstat(source)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestNoClobberProbeCollisionRetry(t *testing.T) {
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
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestNoClobberProbeCollisionExhausted(t *testing.T) {
	dir, calls := t.TempDir(), 0
	stubNoClobberProbe(t, func(afero.Fs, string, string) error {
		calls++
		return fmt.Errorf("planted sibling: %w", ErrPublishCollision)
	})
	err := ProbeNoClobberPublish(afero.NewOsFs(), dir)
	require.ErrorIs(t, err, ErrPublishCollision)
	require.Contains(t, err.Error(), "still occupied")
	require.Equal(t, noClobberProbeMaxAttempts, calls)
	_ = ProbeNoClobberPublish(afero.NewOsFs(), dir)
	require.Equal(t, 2*noClobberProbeMaxAttempts, calls)
}

func TestNoClobberProbeSingleFlightAndDirectoryCount(t *testing.T) {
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
	errs := make(chan error, 32)
	for range 32 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- ProbeNoClobberPublish(afero.NewOsFs(), slow) }()
	}
	<-entered
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), other))
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 2, calls.Load())
	for range 20 {
		dir := t.TempDir()
		for range 3 {
			require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
		}
	}
	require.EqualValues(t, 22, calls.Load())
}

func TestNoClobberProbeWaiterSharesIndeterminate(t *testing.T) {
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
	_, cached := noClobberCache[key]
	noClobberCacheMu.Unlock()
	require.False(t, cached)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
}

func TestNoClobberProbeCacheInvalidatesOnDirectoryIdentityChange(t *testing.T) {
	dir, mount, calls := t.TempDir(), "mountA", 0
	stubNoClobberDirID(t, func(string) string { return mount })
	refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
		calls++
		if mount == "mountA" {
			return refusal
		}
		return PublishNoReplace(fs, s, d)
	})
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), refusal)
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), refusal)
	require.Equal(t, 1, calls)
	mount = "mountB"
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
}

func TestNoClobberProbeDirectoryIdentityDegradation(t *testing.T) {
	stubNoClobberDirID(t, func(string) string { return "" })
	dir, calls := t.TempDir(), 0
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { calls++; return PublishNoReplace(fs, s, d) })
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 1, calls)
	require.Empty(t, noClobberDirIdentity(filepath.Join(t.TempDir(), "missing")))
	require.NotEmpty(t, noClobberDirIdentity(t.TempDir()))
}

func TestNoClobberDirIdentityDegradedInputs(t *testing.T) {
	prev := noClobberProbeStat
	t.Cleanup(func() { noClobberProbeStat = prev })
	noClobberProbeStat = func(string) (os.FileInfo, error) { return nil, syscall.EIO }
	require.Empty(t, noClobberDirIdentity(t.TempDir()))
	noClobberProbeStat = func(string) (os.FileInfo, error) { return stubFileInfo{mode: os.ModeDir, sys: struct{}{}}, nil }
	require.Empty(t, noClobberDirIdentity(t.TempDir()))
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

func wedgeRemoveSrc(t *testing.T, src string, err error) {
	t.Helper()
	stubPublishNoReplaceRemove(t, func(n string) error {
		if n == src {
			return err
		}
		return os.Remove(n)
	})
}

func TestNoClobberProbeIdentityDriftForbidsCaching(t *testing.T) {
	dir, calls := t.TempDir(), 0
	stubDirIDSeq(t, "A", "B", "B", "B")
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { calls++; return PublishNoReplace(fs, s, d) })
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
}

func TestNoClobberProbePerpetualIdentityFlapReturnsIndeterminate(t *testing.T) {
	dir, idx, calls := t.TempDir(), 0, 0
	stubNoClobberDirID(t, func(string) string {
		idx++
		if idx%2 == 0 {
			return "A"
		}
		return ""
	})
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { calls++; return PublishNoReplace(fs, s, d) })
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), ErrNoClobberProbeUnstable)
	require.Equal(t, noClobberProbeMaxAttempts, calls)
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), ErrNoClobberProbeUnstable)
	require.Equal(t, 2*noClobberProbeMaxAttempts, calls)
}

func TestNoClobberProbeCachedVerdictRevalidatedAtReturn(t *testing.T) {
	dir, calls := t.TempDir(), 0
	stubDirIDSeq(t, "A", "A", "A", "B", "B", "B", "B")
	refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
		if calls++; calls == 1 {
			return refusal
		}
		return PublishNoReplace(fs, s, d)
	})
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), refusal)
	require.Equal(t, 1, calls)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
}

func TestNoClobberProbeWaiterRevalidatesOnWake(t *testing.T) {
	dir, calls := t.TempDir(), 0
	stubDirIDSeq(t, "A", "B")
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error { calls++; return PublishNoReplace(fs, s, d) })
	flight := &noClobberFlight{done: make(chan struct{}), err: fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM), id: "A"}
	noClobberCacheMu.Lock()
	noClobberInflight[dir+"|A"] = flight
	noClobberCacheMu.Unlock()
	t.Cleanup(func() { noClobberCacheMu.Lock(); delete(noClobberInflight, dir+"|A"); noClobberCacheMu.Unlock() })
	close(flight.done)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 1, calls)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 1, calls)
}

func TestNoClobberProbeSustainedCacheDriftExitsIndeterminate(t *testing.T) {
	dir, sample, calls := t.TempDir(), 0, 0
	stubNoClobberDirID(t, func(string) string { sample++; return string(rune('A' + sample/2)) })
	refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	noClobberCacheMu.Lock()
	for _, id := range []string{"A", "B", "C"} {
		noClobberCache[dir+"|"+id] = refusal
	}
	noClobberCacheMu.Unlock()
	t.Cleanup(func() {
		noClobberCacheMu.Lock()
		for _, id := range []string{"A", "B", "C"} {
			delete(noClobberCache, dir+"|"+id)
		}
		noClobberCacheMu.Unlock()
	})
	stubNoClobberProbe(t, func(afero.Fs, string, string) error { calls++; return nil })
	require.ErrorIs(t, ProbeNoClobberPublish(afero.NewOsFs(), dir), ErrNoClobberProbeUnstable)
	require.Zero(t, calls)
}

func TestNoClobberProbeCollisionAdvancesPastSelectedOrdinal(t *testing.T) {
	dir, base, calls := t.TempDir(), noreplaceOrdinal.Load(), 0
	for i := uint64(1); i <= 3; i++ {
		writeFileOS(t, filepath.Join(dir, ".nrprobe."+strconv.FormatUint(base+i, 16)), "held", 0o600)
	}
	blocked := filepath.Join(dir, ".nrprobe."+strconv.FormatUint(base+4, 16)+".published")
	writeFileOS(t, blocked, "held", 0o600)
	collision := fmt.Errorf("occupied sibling: %w", ErrPublishCollision)
	stubNoClobberProbe(t, func(fs afero.Fs, s, d string) error {
		calls++
		if d == blocked {
			return collision
		}
		return PublishNoReplace(fs, s, d)
	})
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	require.Equal(t, 2, calls)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 4)
}

func TestNoClobberProbeCopyRefusesBeforeOpeningSource(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "out", "movie.mp4")
	require.NoError(t, os.Mkdir(src, 0o700))
	refusal := fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	stubNoClobberProbe(t, func(afero.Fs, string, string) error { return refusal })
	require.ErrorIs(t, CopyFileNoReplace(afero.NewOsFs(), src, dst), refusal)
	entries, err := os.ReadDir(filepath.Dir(dst))
	require.NoError(t, err)
	require.Empty(t, entries)
	_, err = os.Stat(src)
	require.NoError(t, err)
}

func TestNoClobberProbePositiveCacheStillPublishes(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "out")
	writeFileOS(t, src, "payload", 0o600)
	require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
	hookNoReplacePlantSeams(t, func() { _ = os.WriteFile(dst, []byte("foreign"), 0o600) })
	require.ErrorIs(t, CopyFileNoReplace(afero.NewOsFs(), src, dst), ErrPublishCollision)
	require.Equal(t, "foreign", mustReadOS(t, dst))
}

func TestPublishNoReplaceRemoveBoundW62_Legs(t *testing.T) {
	errStaged, errLink := errors.New("w62 staged stat wedged"), errors.New("w62 link wedged")
	for _, tc := range []struct {
		name string
		fn   func(int) (bool, error)
		want error
	}{
		{"first proof indeterminate surfaces verbatim", func(int) (bool, error) { return false, errStaged }, errStaged},
		{"first proof mismatch refuses (foreign preserved)", func(int) (bool, error) { return false, nil }, ErrTakeAsideForeign},
		{"second proof indeterminate surfaces verbatim", func(c int) (bool, error) {
			if c == 2 {
				return false, errLink
			}
			return true, nil
		}, errLink},
		{"second proof divergence refuses", func(c int) (bool, error) { return c == 1, nil }, ErrTakeAsideForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			stubStagedVerify(t, func(string, os.FileInfo) (bool, error) { calls++; return tc.fn(calls) })
			require.ErrorIs(t, publishNoReplaceRemoveBound("/src-w62", nil), tc.want)
		})
	}
	t.Run("both proofs pass unlinks", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "staged")
		writeFileOS(t, f, "staged-bytes", 0o644)
		info, err := os.Lstat(f)
		require.NoError(t, err)
		require.NoError(t, publishNoReplaceRemoveBound(f, info))
		_, lerr := os.Lstat(f)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})
}

func TestPublishNoReplaceFallbackW16_HappyLinkPublishes(t *testing.T) {
	src, dst := w32FallbackStage(t)
	require.NoError(t, publishNoReplaceFallback(src, dst))
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
	_, err := os.Stat(src)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPublishNoReplaceFallbackW16_OccupiedDestinationCollides(t *testing.T) {
	src, dst := w32FallbackStage(t)
	writeFileOS(t, dst, "racer", 0o644)
	require.ErrorIs(t, publishNoReplaceFallback(src, dst), ErrPublishCollision)
	require.Equal(t, "racer", mustReadOS(t, dst))
}

func TestPublishNoReplaceFallbackW16_LinkErrorRefusesTyped(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "never-staged.tmp"), filepath.Join(dir, "poster.jpg")
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishNoReplaceLinkFailed)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotErrorIs(t, err, ErrPublishCollision)
	_, serr := os.Stat(dst)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishNoReplaceFallbackW16_StagedCleanupFailureRollsDestinationBack(t *testing.T) {
	src, dst := w32FallbackStage(t)
	prev, unlinkErr := publishNoReplaceRemove, errors.New("w16 staged unlink wedged")
	stubPublishNoReplaceRemove(t, func(name string) error {
		if name == src {
			return unlinkErr
		}
		return prev(name)
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, unlinkErr)
	require.Contains(t, err.Error(), "staged cleanup failed")
	require.NotContains(t, err.Error(), "AND publish rollback failed")
	_, serr := os.Stat(dst)
	require.ErrorIs(t, serr, os.ErrNotExist)
	require.Equal(t, "staged bytes", mustReadOS(t, src))
}

func TestPublishNoReplaceFallbackW16_StagedCleanupAndRollbackBothFail(t *testing.T) {
	src, dst := w32FallbackStage(t)
	unlinkErr, rollbackErr := errors.New("w16 staged unlink wedged"), errors.New("w16 rollback unlink wedged")
	stubPublishNoReplaceRemove(t, func(name string) error {
		if name == src {
			return unlinkErr
		}
		return rollbackErr
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, rollbackErr)
	require.Contains(t, err.Error(), unlinkErr.Error())
	require.Contains(t, err.Error(), "AND publish rollback failed")
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
	require.Equal(t, "staged bytes", mustReadOS(t, src))
}

func TestPublishNoReplaceW32_RollbackVerifiedRemovesLinkedDest(t *testing.T) {
	src, dst := w32FallbackStage(t)
	sentinel := errors.New("w32 staged remove wedged")
	wedgeRemoveSrc(t, src, sentinel)
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	_, serr := os.Stat(dst)
	require.ErrorIs(t, serr, os.ErrNotExist)
	_, rerr := os.Stat(src)
	require.NoError(t, rerr)
}

func TestPublishNoReplaceW32_RollbackForeignOccupantRefused(t *testing.T) {
	src, dst := w32FallbackStage(t)
	sentinel := errors.New("w32 staged remove wedged")
	wedgeRemoveSrc(t, src, sentinel)
	stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, nil })
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, sentinel)
	require.ErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
}

func TestPublishNoReplaceW32_RollbackIndeterminateReverifyRefused(t *testing.T) {
	src, dst := w32FallbackStage(t)
	sentinel, reverifyErr := errors.New("w32 staged remove wedged"), errors.New("w32 reverify wedged")
	wedgeRemoveSrc(t, src, sentinel)
	stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, reverifyErr })
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, sentinel)
	require.ErrorIs(t, err, reverifyErr)
	require.ErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
}

func TestPublishNoReplaceW32_RollbackDestVanishedKeepsPlainError(t *testing.T) {
	src, dst := w32FallbackStage(t)
	sentinel := errors.New("w32 staged remove wedged")
	wedgeRemoveSrc(t, src, sentinel)
	stubRollbackVerify(t, func(string, os.FileInfo) (bool, error) { return false, os.ErrNotExist })
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
	require.NotErrorIs(t, err, ErrPublishCompleted)
}

func TestPublishNoReplaceW32_RollbackFailureAfterVerifiedStillCompletedClass(t *testing.T) {
	src, dst := w32FallbackStage(t)
	stagedErr, rollbackErr := errors.New("w32 staged remove wedged"), errors.New("w32 rollback remove wedged")
	stubPublishNoReplaceRemove(t, func(name string) error {
		if name == src {
			return stagedErr
		}
		if name == dst {
			return rollbackErr
		}
		return os.Remove(name)
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, rollbackErr)
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
}

func TestPublishNoReplaceRollbackVerifyW32_RealClosureLegs(t *testing.T) {
	src, dst := w32FallbackStage(t)
	srcInfo, err := os.Lstat(src)
	require.NoError(t, err)
	ok, err := publishNoReplaceRollbackVerify(dst, nil)
	require.False(t, ok)
	require.ErrorIs(t, err, os.ErrInvalid)
	ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
	require.False(t, ok)
	require.ErrorIs(t, err, os.ErrNotExist)
	writeFileOS(t, dst, "foreign occupant", 0o644)
	ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, os.Remove(dst))
	require.NoError(t, os.Link(src, dst))
	ok, err = publishNoReplaceRollbackVerify(dst, srcInfo)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestPublishNoReplaceW33_StagedCleanupUnlinksOwnSource(t *testing.T) {
	src, dst := w32FallbackStage(t)
	require.NoError(t, publishNoReplaceFallback(src, dst))
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
	_, serr := os.Lstat(src)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishNoReplaceW33_StagedSwapMidWindowKeepsForeignBytes(t *testing.T) {
	src, dst := w32FallbackStage(t)
	foreign := filepath.Join(filepath.Dir(src), "foreign.bin")
	writeFileOS(t, foreign, "FOREIGN swap-victim bytes — never ours", 0o644)
	stubPublishNoReplaceLink(t, func(s, d string) error {
		if err := os.Link(s, d); err != nil {
			return err
		}
		return os.Rename(foreign, s)
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishNoReplaceStagedUnverified)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishCollision)
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
	require.Equal(t, "FOREIGN swap-victim bytes — never ours", mustReadOS(t, src))
}

func TestPublishNoReplaceW33_StagedIndeterminateReverifyRefused(t *testing.T) {
	src, dst := w32FallbackStage(t)
	reverifyErr := errors.New("w33 staged reverify wedged")
	stubStagedVerify(t, func(string, os.FileInfo) (bool, error) { return false, reverifyErr })
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, reverifyErr)
	require.ErrorIs(t, err, ErrPublishNoReplaceStagedUnverified)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.Equal(t, "staged bytes", mustReadOS(t, src))
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
}

func TestPublishNoReplaceW33_StagedVanishedMidWindowSucceeds(t *testing.T) {
	src, dst := w32FallbackStage(t)
	stubPublishNoReplaceLink(t, func(s, d string) error {
		if err := os.Link(s, d); err != nil {
			return err
		}
		return os.Remove(s)
	})
	require.NoError(t, publishNoReplaceFallback(src, dst))
	require.Equal(t, "staged bytes", mustReadOS(t, dst))
	_, serr := os.Lstat(src)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishNoReplaceW33_MissingStagedSourceRefusedBeforeLink(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "never-staged.bin"), filepath.Join(dir, "poster.jpg")
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishNoReplaceLinkFailed)
	require.NotErrorIs(t, err, ErrPublishCollision)
	_, derr := os.Lstat(dst)
	require.ErrorIs(t, derr, os.ErrNotExist)
}

func TestPublishNoReplaceStagedVerifyW33_RealClosureLegs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "staged.bin")
	writeFileOS(t, src, "staged bytes", 0o644)
	before, err := os.Lstat(src)
	require.NoError(t, err)
	ok, err := publishNoReplaceStagedVerify(src, before)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = publishNoReplaceStagedVerify(filepath.Join(dir, "missing.bin"), before)
	require.False(t, ok)
	require.ErrorIs(t, err, os.ErrNotExist)
	occ := filepath.Join(dir, "occupant.bin")
	writeFileOS(t, occ, "occupant", 0o644)
	ok, err = publishNoReplaceStagedVerify(occ, before)
	require.NoError(t, err)
	require.False(t, ok)
	rs := filepath.Join(dir, "restamped.bin")
	writeFileOS(t, rs, "stamped", 0o644)
	rBefore, err := os.Lstat(rs)
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(rs, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)))
	ok, err = publishNoReplaceStagedVerify(rs, rBefore)
	require.NoError(t, err)
	require.False(t, ok)
	rz := filepath.Join(dir, "resized.bin")
	writeFileOS(t, rz, "a", 0o644)
	zBefore, err := os.Lstat(rz)
	require.NoError(t, err)
	writeFileOS(t, rz, "grown-bytes", 0o644)
	require.NoError(t, os.Chtimes(rz, zBefore.ModTime(), zBefore.ModTime()))
	ok, err = publishNoReplaceStagedVerify(rz, zBefore)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestPublishNoReplaceFallbackW17T_UnsupportedLinkClassesRefuseTyped(t *testing.T) {
	for _, errno := range []error{syscall.EPERM, syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.ENOTSUP} {
		t.Run(errno.Error(), func(t *testing.T) {
			stubPublishNoReplaceLink(t, func(string, string) error { return errno })
			src, dst := w32FallbackStage(t)
			err := publishNoReplaceFallback(src, dst)
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.ErrorIs(t, err, errno)
			require.NotErrorIs(t, err, ErrPublishCollision)
			require.Equal(t, "staged bytes", mustReadOS(t, src))
			_, serr := os.Stat(dst)
			require.ErrorIs(t, serr, os.ErrNotExist)
		})
	}
}

func TestPublishNoReplaceFallbackW29_UnsafeLinkFailuresRefuseTyped(t *testing.T) {
	for _, errno := range []error{syscall.EMLINK, syscall.EACCES, syscall.EIO} {
		t.Run(errno.Error(), func(t *testing.T) {
			stubPublishNoReplaceLink(t, func(string, string) error { return errno })
			src, dst := w32FallbackStage(t)
			err := publishNoReplaceFallback(src, dst)
			require.ErrorIs(t, err, ErrPublishNoReplaceLinkFailed)
			require.ErrorIs(t, err, errno)
			require.NotErrorIs(t, err, ErrPublishCollision)
			require.NotErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.NotErrorIs(t, err, ErrPublishCompleted)
			require.False(t, PublishRefusal(err))
			require.False(t, PublishCompleted(err))
			require.Equal(t, "staged bytes", mustReadOS(t, src))
			_, serr := os.Stat(dst)
			require.ErrorIs(t, serr, os.ErrNotExist)
		})
	}
	t.Run("an occupied destination is untouched by the typed refusal", func(t *testing.T) {
		stubPublishNoReplaceLink(t, func(string, string) error { return syscall.EMLINK })
		src, dst := w32FallbackStage(t)
		writeFileOS(t, dst, "racer", 0o644)
		require.ErrorIs(t, publishNoReplaceFallback(src, dst), ErrPublishNoReplaceLinkFailed)
		require.Equal(t, "racer", mustReadOS(t, dst))
	})
}

func TestPublishCompletedW21_ClassifierTruthTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"sentinel", ErrPublishCompleted, true},
		{"wrapped", fmt.Errorf("no-replace publish /a -> /b: %w", ErrPublishCompleted), true},
		{"double-wrapped", fmt.Errorf("swap rollback: %w", fmt.Errorf("outer: %w", ErrPublishCompleted)), true},
		{"collision", ErrPublishCollision, false},
		{"unsupported", ErrPublishNoReplaceUnsupported, false},
		{"plain failure", errors.New("staged cleanup failed"), false},
		{"nil", nil, false},
	} {
		require.Equal(t, tc.want, PublishCompleted(tc.err), tc.name)
	}
}

func TestPublishCompletedW20_RollbackFailureCarriesSentinel(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	writeFileOS(t, src, "staged", 0o644)
	unlinkErr, rollbackErr := errors.New("w20 staged unlink wedged"), errors.New("w20 rollback unlink wedged")
	stubPublishNoReplaceRemove(t, func(name string) error {
		if name == src {
			return unlinkErr
		}
		return rollbackErr
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, rollbackErr)
	require.Contains(t, err.Error(), unlinkErr.Error())
	require.Contains(t, err.Error(), "AND publish rollback failed")
	require.False(t, PublishRefusal(err))
	require.Equal(t, "staged", mustReadOS(t, dst))
}

func TestPublishCompletedW20_CleanRollbackDoesNotCarrySentinel(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	writeFileOS(t, src, "staged", 0o644)
	prev, unlinkErr := publishNoReplaceRemove, errors.New("w20 staged unlink wedged")
	stubPublishNoReplaceRemove(t, func(name string) error {
		if name == src {
			return unlinkErr
		}
		return prev(name)
	})
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, unlinkErr)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	_, serr := os.Stat(dst)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishCompletedW20_RefusalClassesStayDisjoint(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	writeFileOS(t, src, "staged", 0o644)
	writeFileOS(t, dst, "racer", 0o644)
	err := publishNoReplaceFallback(src, dst)
	require.ErrorIs(t, err, ErrPublishCollision)
	require.True(t, PublishRefusal(err))
	require.NotErrorIs(t, err, ErrPublishCompleted)
	require.Equal(t, "racer", mustReadOS(t, dst))
	dst2 := filepath.Join(dir, "poster.jpg.dlbak.fedcba9876543210")
	require.NoError(t, publishNoReplaceFallback(src, dst2))
	require.Equal(t, "staged", mustReadOS(t, dst2))
}

func TestPublishNoReplaceFallback_RollbackComparesLstatDstToSrcIdentity(t *testing.T) {
	t.Run("symlink swap on live src pointing at foreign dst does not delete foreign dst", func(t *testing.T) {
		src, dst := w32FallbackStage(t)
		sentinel := errors.New("staged remove failed")
		prev := publishNoReplaceRemoveBound
		t.Cleanup(func() { publishNoReplaceRemoveBound = prev })
		publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error {
			require.NoError(t, os.Remove(dst))
			writeFileOS(t, dst, "foreign occupant", 0o644)
			require.NoError(t, os.Remove(s))
			require.NoError(t, os.Symlink(dst, s))
			return sentinel
		}
		err := publishNoReplaceFallback(src, dst)
		require.ErrorIs(t, err, sentinel)
		require.ErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
		require.NotErrorIs(t, err, ErrPublishCompleted)
		assert.Equal(t, "foreign occupant", mustReadOS(t, dst))
	})
	t.Run("vanished live src still verifies dst against pre-link srcIdentity", func(t *testing.T) {
		src, dst := w32FallbackStage(t)
		sentinel, rollbackSentinel := errors.New("staged remove failed"), errors.New("dst remove failed")
		prev := publishNoReplaceRemoveBound
		t.Cleanup(func() { publishNoReplaceRemoveBound = prev })
		publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error { require.NoError(t, os.Remove(s)); return sentinel }
		stubPublishNoReplaceRemove(t, func(name string) error {
			if name == dst {
				return rollbackSentinel
			}
			return os.Remove(name)
		})
		err := publishNoReplaceFallback(src, dst)
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.ErrorIs(t, err, rollbackSentinel)
	})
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

func TestReplacementProbePIDAliveAwareW19_SignalOutcomes(t *testing.T) {
	oldFind, oldSig := replacementFindProcess, replacementSignalZero
	t.Cleanup(func() { replacementFindProcess, replacementSignalZero = oldFind, oldSig })
	for _, tc := range []struct {
		name string
		err  error
		want replacementPIDLiveness
	}{
		{"signal succeeds", nil, replacementPIDAlive},
		{"permission denied", syscall.EPERM, replacementPIDAlive},
		{"signal is undecidable", errors.New("signal wedged"), replacementPIDUnprobeable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replacementSignalZero = func(*os.Process) error { return tc.err }
			require.Equal(t, tc.want, replacementProbePIDAliveAwarePlatform(os.Getpid()))
		})
	}
	t.Run("find process fails", func(t *testing.T) {
		replacementFindProcess = func(int) (*os.Process, error) { return nil, errors.New("find process wedged") }
		require.Equal(t, replacementPIDUnprobeable, replacementProbePIDAliveAwarePlatform(os.Getpid()))
	})
}

func TestReplacementProbePIDAliveAwareW23_POSIXClassifiesProbeFailures(t *testing.T) {
	oldFind, oldSig := replacementFindProcess, replacementSignalZero
	t.Cleanup(func() { replacementFindProcess, replacementSignalZero = oldFind, oldSig })
	replacementFindProcess = func(int) (*os.Process, error) { return nil, errors.New("find process wedged") }
	require.Equal(t, replacementPIDUnprobeable, replacementProbePIDAliveAwarePlatform(os.Getpid()))
	replacementFindProcess = func(int) (*os.Process, error) { return &os.Process{}, nil }
	for _, tc := range []struct {
		name string
		err  error
		want replacementPIDLiveness
	}{
		{"missing process", syscall.ESRCH, replacementPIDDead},
		{"process already finished", os.ErrProcessDone, replacementPIDDead},
		{"signal undecidable", errors.New("signal wedged"), replacementPIDUnprobeable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replacementSignalZero = func(*os.Process) error { return tc.err }
			require.Equal(t, tc.want, replacementProbePIDAliveAwarePlatform(os.Getpid()))
		})
	}
}
