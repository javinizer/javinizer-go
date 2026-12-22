//go:build !windows

package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func swapPlant(t *testing.T, staged string) {
	t.Helper()
	require.NoError(t, os.Rename(staged, staged+".away"))
	require.NoError(t, os.WriteFile(staged, []byte("foreign window plant"), 0o644))
}

func stubDestLstat(t *testing.T, fn func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error)) {
	t.Helper()
	prev := publishStagedBoundDestLstat
	publishStagedBoundDestLstat = func(name string) (os.FileInfo, error) { return fn(prev, name) }
	t.Cleanup(func() { publishStagedBoundDestLstat = prev })
}

func stubHandleChtimes(t *testing.T, fn func(uintptr, time.Time, time.Time) error) {
	t.Helper()
	prev := stagedHandleChtimes
	stagedHandleChtimes = fn
	t.Cleanup(func() { stagedHandleChtimes = prev })
}

func plantOnceWedge(t *testing.T) (func(afero.Fs, string, string) error, *int) {
	t.Helper()
	attacked := new(int)
	return func(f afero.Fs, src, dst string) error {
		if *attacked == 0 {
			swapPlant(t, src)
			*attacked++
		}
		return PublishNoReplace(f, src, dst)
	}, attacked
}

func pubStagedErr(fs afero.Fs, staged string, fh afero.File, dest string, noReplace bool, pub func(afero.Fs, string, string) error) error {
	return PublishStagedBound(StagedPublish{FS: fs, Publish: pub, NoReplace: noReplace, Staged: staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(4)})
}

func pubStagedTimes(fs afero.Fs, staged string, fh afero.File, dest string, when time.Time, pub func(afero.Fs, string, string) error) (os.FileInfo, error) {
	return PublishStagedBoundInfo(StagedPublish{FS: fs, Publish: pub, NoReplace: true, Staged: staged, Handle: fh, Dest: dest, ApplyTimes: true, Atime: when, Mtime: when, Suffix: ".rstr", NextOrdinal: w30Ordinal(4)})
}

func newOSStage(t *testing.T) (afero.Fs, string, string, afero.File) {
	t.Helper()
	fs, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	return fs, dest, staged, fh
}

func vanishOnceWedge(t *testing.T) func(afero.Fs, string, string) error {
	t.Helper()
	n := 0
	return func(f afero.Fs, s, d string) error {
		if n == 0 {
			n++
			if err := PublishNoReplace(f, s, d); err != nil {
				return err
			}
			require.NoError(t, os.Remove(d))
			return nil
		}
		return PublishNoReplace(f, s, d)
	}
}

func stubStagingChmodErr(t *testing.T, err syscall.Errno) *int {
	t.Helper()
	calls := new(int)
	prev := stagedHandleChmod
	stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
		*calls++
		return &os.PathError{Op: "chmod", Path: f.Name(), Err: err}
	}
	t.Cleanup(func() { stagedHandleChmod = prev })
	return calls
}

func stubStagingUmask(t *testing.T, proc int, storeZero bool) {
	t.Helper()
	prevProc := syscall.Umask(proc)
	t.Cleanup(func() { syscall.Umask(prevProc) })
	if storeZero {
		prevMask := config.UmaskValue()
		config.StoreUmask(0)
		t.Cleanup(func() { config.StoreUmask(prevMask) })
	}
}

func TestPublishStagedBound_VirtualAndRestreamErrors(t *testing.T) {
	seekErr, closeErr := errors.New("seek fail"), errors.New("close fail")
	require.ErrorIs(t, publishStagedBoundRestream(&hookFile{seek: func(int64, int) (int64, error) { return 0, seekErr }}, nil), seekErr)

	fs := afero.NewMemMapFs()
	dest := "/out/vt/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o644)
	require.NoError(t, fs.Remove(staged))
	_, err := pubStagedTimes(fs, staged, fh, dest, time.Now(), PublishNoReplace)
	var timesErr *StagingTimesError
	require.ErrorAs(t, err, &timesErr)
	require.NotErrorIs(t, err, ErrPublishStagedClose)

	inner := afero.NewMemMapFs()
	cfs := &hookFS{Fs: inner, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		f, err := inner.OpenFile(name, flag, perm)
		if err != nil || !strings.Contains(name, ".rstr.") {
			return f, err
		}
		return &hookFile{File: f, close: func() error { _ = f.Close(); return closeErr }}, nil
	}}
	s2, fh2 := w30Stage(t, cfs, "/out/vc/poster.jpg", ".rstr", 0o644)
	err = pubStagedErr(cfs, s2, fh2, "/out/vc/poster.jpg", true, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishStagedClose)
	require.ErrorIs(t, err, closeErr)
}

func TestPublishStagedBound_POSIXMatrix(t *testing.T) {
	lookupDenied := errors.New("lookup denied")
	sentinel := fmt.Errorf("disk full: %w", syscall.ENOSPC)

	t.Run("plant, binding, and restage cases", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			noReplace bool
			run       func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error
			wantOK    bool
			wantIs    []error
			wantNotIs []error
			wantSub   string
			wantDst   string
		}{
			{"plant preserved untried", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				wedge, _ := plantOnceWedge(t)
				return pubStagedErr(fs, staged, fh, dest, true, wedge)
			}, false, []error{ErrPublishStagedForeignOccupant, ErrPublishStagedIdentityBreak}, []error{ErrPublishStagedExhausted}, "", "foreign window plant"},
			{"legit occupant after publish preserved", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				legit := filepath.Join(filepath.Dir(dest), "legit.jpg")
				writeFileOS(t, legit, "legit bytes", 0o644)
				wedge, _ := plantOnceWedge(t)
				lookups := 0
				stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
					if name == dest && func() bool { lookups++; return lookups == 2 }() {
						require.NoError(t, os.Rename(legit, dest))
					}
					return prev(name)
				})
				return pubStagedErr(fs, staged, fh, dest, true, wedge)
			}, false, []error{ErrPublishStagedForeignOccupant, ErrPublishStagedIdentityBreak}, []error{ErrPublishStagedExhausted}, "", "legit bytes"},
			{"binding lookup indeterminate", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				wedge, _ := plantOnceWedge(t)
				lookups := 0
				stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
					if name == dest && func() bool { lookups++; return lookups == 2 }() {
						return nil, lookupDenied
					}
					return prev(name)
				})
				return pubStagedErr(fs, staged, fh, dest, true, wedge)
			}, false, []error{ErrPublishStagedIdentityBreak, lookupDenied}, []error{ErrPublishStagedForeignOccupant, ErrPublishStagedExhausted}, "", "foreign window plant"},
			{"plant vanished before binding restages", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				wedge, _ := plantOnceWedge(t)
				lookups := 0
				stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
					if name == dest && func() bool { lookups++; return lookups == 2 }() {
						require.NoError(t, os.Remove(dest))
					}
					return prev(name)
				})
				return pubStagedErr(fs, staged, fh, dest, true, wedge)
			}, true, nil, nil, "", "genuine staged bytes"},
			{"plant replaced by dir preserved", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				wedge, _ := plantOnceWedge(t)
				lookups := 0
				stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
					if lookups++; lookups == 2 {
						require.NoError(t, os.Remove(dest))
						require.NoError(t, os.Mkdir(dest, 0o755))
						writeFileOS(t, filepath.Join(dest, "foreign"), "x", 0o644)
					}
					return os.Lstat(name)
				})
				return pubStagedErr(fs, staged, fh, dest, true, wedge)
			}, false, []error{ErrPublishStagedForeignOccupant, ErrPublishStagedIdentityBreak}, nil, "", ""},
			{"pre-verify symlink plant refused", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				victim := filepath.Join(filepath.Dir(dest), "victim.txt")
				writeFileOS(t, victim, "victim", 0o600)
				require.NoError(t, os.Rename(staged, staged+".away"))
				require.NoError(t, os.Symlink(victim, staged))
				return pubStagedErr(fs, staged, fh, dest, true, PublishNoReplace)
			}, false, []error{ErrPublishStagedVerify, ErrStagedIdentityMismatch}, nil, "", ""},
			{"pre-verify missing name refused", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				require.NoError(t, os.Rename(staged, staged+".away"))
				return pubStagedErr(fs, staged, fh, dest, true, PublishNoReplace)
			}, false, []error{ErrPublishStagedVerify, os.ErrNotExist}, []error{ErrStagedIdentityMismatch}, "", ""},
			{"mismatch republishes replace", false, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				writeFileOS(t, dest, "current bytes", 0o644)
				attacked := 0
				return pubStagedErr(fs, staged, fh, dest, false, func(f afero.Fs, s, d string) error {
					if attacked == 0 {
						swapPlant(t, s)
						attacked++
					}
					return ReplaceFile(f, s, d)
				})
			}, true, nil, nil, "", "genuine staged bytes"},
			{"pre-publish collision verbatim", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				return pubStagedErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error {
					writeFileOS(t, d, "foreign window plant", 0o644)
					return PublishNoReplace(f, s, d)
				})
			}, false, []error{ErrPublishCollision}, []error{ErrPublishStagedExhausted, ErrPublishStagedIdentityBreak}, "", "foreign window plant"},
			{"dest vanished after publish restages", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				return pubStagedErr(fs, staged, fh, dest, true, vanishOnceWedge(t))
			}, true, nil, nil, "", "genuine staged bytes"},
			{"reverify indeterminate refused", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
					if name == dest {
						return nil, lookupDenied
					}
					return prev(name)
				})
				return pubStagedErr(fs, staged, fh, dest, true, PublishNoReplace)
			}, false, []error{ErrPublishStagedIdentityBreak, lookupDenied}, []error{ErrPublishStagedExhausted}, "", "genuine staged bytes"},
			{"publish error passthrough", true, func(_ *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				return pubStagedErr(fs, staged, fh, dest, true, func(afero.Fs, string, string) error { return sentinel })
			}, false, []error{sentinel}, nil, "", ""},
			{"restage names exhausted", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				for i := 4; i < 68; i++ {
					writeFileOS(t, dest+".rstr."+strconv.FormatUint(uint64(i), 16), "x", 0o644)
				}
				return PublishStagedBound(StagedPublish{FS: fs, Publish: vanishOnceWedge(t), NoReplace: true, Staged: staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(3)})
			}, false, []error{ErrPublishStagedIdentityBreak}, nil, "re-stage substituted staged file", ""},
			{"restream failure", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				prev := publishStagedBoundRestream
				publishStagedBoundRestream = func(afero.File, io.Writer) error { return errors.New("replayed restream failure") }
				t.Cleanup(func() { publishStagedBoundRestream = prev })
				return pubStagedErr(fs, staged, fh, dest, true, vanishOnceWedge(t))
			}, false, []error{ErrPublishStagedIdentityBreak}, nil, "replayed restream failure", ""},
			{"persistent vanish exhausts budget", true, func(t *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				return pubStagedErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error {
					if err := PublishNoReplace(f, s, d); err != nil {
						return err
					}
					require.NoError(t, os.Remove(d))
					return nil
				})
			}, false, []error{ErrPublishStagedExhausted, ErrPublishStagedIdentityBreak}, nil, "", ""},
			{"replace collision passthrough", false, func(_ *testing.T, fs afero.Fs, dest, staged string, fh afero.File) error {
				return pubStagedErr(fs, staged, fh, dest, false, func(afero.Fs, string, string) error { return publishCollision(dest) })
			}, false, []error{ErrPublishCollision}, nil, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs, dest, staged, fh := newOSStage(t)
				err := tc.run(t, fs, dest, staged, fh)
				if tc.wantOK {
					require.NoError(t, err)
				} else {
					for _, w := range tc.wantIs {
						require.ErrorIs(t, err, w)
					}
					for _, w := range tc.wantNotIs {
						require.NotErrorIs(t, err, w)
					}
					if tc.wantSub != "" {
						require.ErrorContains(t, err, tc.wantSub)
					}
				}
				if tc.wantDst != "" {
					require.Equal(t, tc.wantDst, mustReadOS(t, dest))
				}
			})
		}
	})

	t.Run("closed handle stat fails", func(t *testing.T) {
		fs, _, staged, fh := newOSStage(t)
		require.NoError(t, fh.Close())
		err := VerifyStagedIdentity(fs, staged, fh)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrStagedIdentityMismatch)
	})

	t.Run("times ENOSYS and error legs", func(t *testing.T) {
		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.EPERM })
		fs, dest, staged, fh := newOSStage(t)
		_, err := pubStagedTimes(fs, staged, fh, dest, time.Now(), PublishNoReplace)
		var timesErr *StagingTimesError
		require.ErrorAs(t, err, &timesErr)

		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
		relookupErr := errors.New("relookup wedged")
		calls := 0
		stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
			if calls++; calls == 1 {
				return os.Lstat(name)
			}
			return nil, relookupErr
		})
		fs2, dest2, staged2, fh2 := newOSStage(t)
		info, err := pubStagedTimes(fs2, staged2, fh2, dest2, time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC), PublishNoReplace)
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.ErrorIs(t, err, syscall.ENOSYS)
		require.NotErrorIs(t, err, relookupErr)
		require.NotNil(t, info)
		require.Equal(t, 1, calls)

		fs3, dest3, staged3, fh3 := newOSStage(t)
		canary := filepath.Join(filepath.Dir(dest3), "canary.jpg")
		writeFileOS(t, canary, "foreign canary", 0o644)
		canaryMtime := time.Date(2010, 1, 2, 3, 4, 5, 0, time.UTC)
		require.NoError(t, os.Chtimes(canary, canaryMtime, canaryMtime))
		stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
			fi, lerr := os.Lstat(name)
			require.NoError(t, os.Remove(dest3))
			require.NoError(t, os.Symlink(canary, dest3))
			return fi, lerr
		})
		info, err = pubStagedTimes(fs3, staged3, fh3, dest3, time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC), PublishNoReplace)
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.NotErrorIs(t, err, ErrPublishStagedForeignOccupant)
		require.NotNil(t, info)
		require.True(t, stubOSStat(t, canary).ModTime().Equal(canaryMtime))

		stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) { return os.Lstat(name) })
		stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return nil })
		fs4, dest4, staged4, fh4 := newOSStage(t)
		info, err = pubStagedTimes(fs4, staged4, fh4, dest4, time.Date(2020, 3, 4, 5, 6, 7, 0, time.UTC), PublishNoReplace)
		require.NoError(t, err)
		require.True(t, os.SameFile(info, stubOSStat(t, dest4)))
	})
}

func TestCopyAndMoveBoundIdentity_POSIXEdges(t *testing.T) {
	t.Run("copy install restage binds published inode", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		src, dst := filepath.Join(dir, "in.srt"), filepath.Join(dir, "out.srt")
		writeFileOS(t, src, "admitted", 0o644)
		removed := false
		stubDestLstat(t, func(prev func(string) (os.FileInfo, error), dest string) (os.FileInfo, error) {
			if !removed {
				removed = true
				require.NoError(t, os.Remove(dest))
				return nil, os.ErrNotExist
			}
			return prev(dest)
		})
		id, err := CopyFileNoReplaceVerifiedInstall(fs, src, dst, admitAll)
		require.NoError(t, err)
		require.True(t, removed)
		sys, ok := stubOSStat(t, dst).Sys().(*syscall.Stat_t)
		require.True(t, ok)
		dev, ino, strong := id.strongIdentity()
		require.True(t, strong)
		assert.Equal(t, [2]uint64{dev, ino}, [2]uint64{uint64(sys.Dev), sys.Ino})
	})

	t.Run("post-publish identity break keeps displacement evidence", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "in", "src.txt"), filepath.Join(dir, "out", "dst.txt")
		writeFileOS(t, src, "winner-bytes", 0o644)
		writeFileOS(t, dst, "resident-bytes", 0o644)
		var armed atomic.Int64
		armed.Store(1)
		stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
			if filepath.Clean(name) == filepath.Clean(dst) && armed.CompareAndSwap(1, 0) {
				return nil, &os.PathError{Op: "lstat", Path: name, Err: syscall.EIO}
			}
			return prev(name)
		})
		replaced, err := CopyFileFsDestReplaced(afero.NewOsFs(), src, dst)
		require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
		assert.True(t, replaced)
		assert.Equal(t, "winner-bytes", mustReadOS(t, dst))
	})

	t.Run("EXDEV copy leg prepublish failure answers no displacement", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner-bytes"), 0o644))
		require.NoError(t, afero.WriteFile(base, "/out/dst.txt", []byte("resident-bytes"), 0o644))
		wedge := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if filepath.Clean(oldname) == filepath.Clean("/in/src.txt") && filepath.Clean(newname) == filepath.Clean("/out/dst.txt") {
					return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
				}
				return base.Rename(oldname, newname)
			},
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(filepath.Base(name), ".mvstg") && flag&os.O_CREATE != 0 {
					return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EACCES}
				}
				return base.OpenFile(name, flag, perm)
			},
		}
		replaced, err := MoveFileFsDestReplaced(wedge, "/in/src.txt", "/out/dst.txt")
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrPublishCompleted))
		assert.False(t, replaced)
		assert.Equal(t, []byte("resident-bytes"), mustReadBytes(t, base, "/out/dst.txt"))
	})

	t.Run("verified composites publish explicit staging mode", func(t *testing.T) {
		fs, content := afero.NewOsFs(), []byte("admitting source bytes")
		newSrc := func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "source.mp4")
			require.NoError(t, os.WriteFile(p, content, 0o600))
			require.NoError(t, os.Chmod(p, 0o640))
			return p
		}
		permOf := func(t *testing.T, p string) os.FileMode { return stubOSStat(t, p).Mode().Perm() }
		sameObj := func(t *testing.T, id *BoundInstallIdentity, p string) {
			require.NotNil(t, id)
			assert.True(t, os.SameFile(id.FileInfo(), stubOSStat(t, p)))
		}
		dst := filepath.Join(t.TempDir(), "out.mp4")
		id, err := CopyFileNoReplaceVerifiedMode(fs, newSrc(t), dst, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), permOf(t, dst))
		sameObj(t, id, dst)

		sum := sha256.Sum256(content)
		d2 := filepath.Join(t.TempDir(), "out2.mp4")
		d, id2, err := CopyFileNoReplaceVerifiedDigestMode(fs, newSrc(t), d2, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, hex.EncodeToString(sum[:]), d)
		assert.Equal(t, os.FileMode(0o640), permOf(t, d2))
		sameObj(t, id2, d2)

		m1, m2 := filepath.Join(t.TempDir(), "m1.mp4"), filepath.Join(t.TempDir(), "m2.mp4")
		require.NoError(t, MoveFileNoReplaceVerified(fs, newSrc(t), m1, admitAll))
		assert.Equal(t, os.FileMode(0o640), permOf(t, m1))
		mid, err := MoveFileNoReplaceVerifiedMode(fs, newSrc(t), m2, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), permOf(t, m2))
		sameObj(t, mid, m2)

		lsrc, ldst := newSrc(t), filepath.Join(t.TempDir(), "linked.mp4")
		lid, err := LinkFileNoReplaceVerifiedInstall(fs, lsrc, ldst, os.Link, admitAll)
		require.NoError(t, err)
		sameObj(t, lid, ldst)
		sameObj(t, lid, lsrc)

		mem := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(mem, "/in/source.srt", content, 0o644))
		md, mId, err := CopyFileNoReplaceVerifiedDigestMode(mem, "/in/source.srt", "/out/source.srt", admitAll, 0o644)
		require.NoError(t, err)
		assert.NotEmpty(t, md)
		require.NotNil(t, mId)
		_, _, err = CopyFileNoReplaceVerifiedDigestMode(newLstatIndeterminateOnDestCreateFs(mem, "/out/indet.srt"), "/in/source.srt", "/out/indet.srt", admitAll, 0o644)
		require.ErrorIs(t, err, ErrPublishCompleted)

		ns := newSrc(t)
		n1, n2, n3 := filepath.Join(t.TempDir(), "n1"), filepath.Join(t.TempDir(), "n2"), filepath.Join(t.TempDir(), "n3")
		nid1, err := CopyFileNoReplaceVerifiedMode(fs, ns, n1, nil, 0o640)
		require.NoError(t, err)
		assert.Nil(t, nid1)
		assert.Equal(t, StagingFileMode(), permOf(t, n1))
		_, nid2, err := CopyFileNoReplaceVerifiedDigestMode(fs, ns, n2, nil, 0o640)
		require.NoError(t, err)
		assert.Nil(t, nid2)
		nid3, err := MoveFileNoReplaceVerifiedMode(fs, ns, n3, nil, 0o640)
		require.NoError(t, err)
		assert.Nil(t, nid3)
		assert.Equal(t, config.FilePerm&^os.FileMode(config.UmaskValue()), StagingFileMode())
	})
}

func TestMoveFileNoReplaceVerifiedTakeCompletedClassStripped(t *testing.T) {
	forceVerifiedTakeFallbackLeg(t)
	orig := publishNoReplaceRemove
	publishNoReplaceRemove = func(string) error { return errors.New("simulated unlink refusal") }
	t.Cleanup(func() { publishNoReplaceRemove = orig })
	assertVerifiedTakeCompletedClassStripped(t)
}

func TestMediaStaging_ChmodPolicyAndRestage(t *testing.T) {
	wantSum := sha256.Sum256([]byte("video"))
	wantDigest := hex.EncodeToString(wantSum[:])
	cases := []struct {
		name string
		run  func(t *testing.T, src, dst string)
	}{
		{"CopyFileFs", func(t *testing.T, s, d string) { require.NoError(t, CopyFileFs(afero.NewOsFs(), s, d)) }},
		{"CopyFileNoReplace", func(t *testing.T, s, d string) { require.NoError(t, CopyFileNoReplace(afero.NewOsFs(), s, d)) }},
		{"CopyFileNoReplaceVerifiedInstall", func(t *testing.T, s, d string) {
			id, err := CopyFileNoReplaceVerifiedInstall(afero.NewOsFs(), s, d, admitAll)
			require.NoError(t, err)
			require.NotNil(t, id)
		}},
		{"CopyFileNoReplaceVerifiedMode", func(t *testing.T, s, d string) {
			id, err := CopyFileNoReplaceVerifiedMode(afero.NewOsFs(), s, d, admitAll, 0o644)
			require.NoError(t, err)
			require.NotNil(t, id)
		}},
		{"CopyFileNoReplaceVerifiedDigestMode", func(t *testing.T, s, d string) {
			dgt, id, err := CopyFileNoReplaceVerifiedDigestMode(afero.NewOsFs(), s, d, admitAll, 0o644)
			require.NoError(t, err)
			require.Equal(t, wantDigest, dgt)
			require.NotNil(t, id)
		}},
	}
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		for _, tc := range cases {
			t.Run(errno.Error()+"/"+tc.name, func(t *testing.T) {
				calls := stubStagingChmodErr(t, errno)
				stubStagingUmask(t, 0o077, true)
				dir := t.TempDir()
				src, dst := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "dst.mp4")
				writeFileOS(t, src, "video", 0o600)
				tc.run(t, src, dst)
				require.GreaterOrEqual(t, *calls, 1)
				require.Equal(t, "video", mustReadOS(t, dst))
			})
		}
		t.Run(errno.Error()+"/ProbeNoClobberPublish", func(t *testing.T) {
			calls := stubStagingChmodErr(t, errno)
			dir := t.TempDir()
			stubStagingUmask(t, 0o277, false)
			require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
			require.GreaterOrEqual(t, *calls, 1)
		})
	}

	for _, tc := range []struct {
		name  string
		umask int
		run   func(dir, src, dst string) error
	}{
		{"CopyFileFs", 0o077, func(_, s, d string) error { return CopyFileFs(afero.NewOsFs(), s, d) }},
		{"CopyFileNoReplace", 0o077, func(_, s, d string) error { return CopyFileNoReplace(afero.NewOsFs(), s, d) }},
		{"CopyFileNoReplaceVerifiedInstall", 0o077, func(_, s, d string) error {
			_, err := CopyFileNoReplaceVerifiedInstall(afero.NewOsFs(), s, d, admitAll)
			return err
		}},
		{"ProbeNoClobberPublish", 0o277, func(dir, _, _ string) error { return ProbeNoClobberPublish(afero.NewOsFs(), dir) }},
	} {
		t.Run("EIO/"+tc.name, func(t *testing.T) {
			calls := stubStagingChmodErr(t, syscall.EIO)
			dir := t.TempDir()
			stubStagingUmask(t, tc.umask, true)
			src, dst := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "dst.mp4")
			if tc.name != "ProbeNoClobberPublish" {
				writeFileOS(t, src, "video", 0o600)
			}
			require.ErrorIs(t, tc.run(dir, src, dst), syscall.EIO)
			require.GreaterOrEqual(t, *calls, 1)
		})
	}

	for _, modeBestEffort := range []bool{true, false} {
		t.Run(fmt.Sprintf("restage/bestEffort=%v", modeBestEffort), func(t *testing.T) {
			fs, dir := afero.NewOsFs(), t.TempDir()
			dest := filepath.Join(dir, "video.mp4")
			prevProc := syscall.Umask(0o022)
			staged, fh, err := CreateExclusiveStagingFile(fs, dest, ".mvstg", 1, 0o644)
			syscall.Umask(prevProc)
			require.NoError(t, err)
			_, err = fh.Write([]byte("genuine staged bytes"))
			require.NoError(t, err)
			prevUmask := syscall.Umask(0o077)
			t.Cleanup(func() { syscall.Umask(prevUmask) })
			chmodCalls := stubStagingChmodErr(t, syscall.EPERM)
			publishCalls := 0
			err = PublishStagedBound(StagedPublish{
				FS: fs,
				Publish: func(pfs afero.Fs, stagedName, target string) error {
					if publishCalls++; publishCalls == 1 {
						plant := filepath.Join(dir, "plant.tmp")
						require.NoError(t, os.WriteFile(plant, []byte("foreign plant"), 0o600))
						require.NoError(t, os.Rename(plant, stagedName))
					}
					return ReplaceFile(pfs, stagedName, target)
				},
				Staged: staged, Handle: fh, Dest: dest, Suffix: ".mvstg", NextOrdinal: w30Ordinal(10), ModeBestEffort: modeBestEffort,
			})
			require.Equal(t, 1, *chmodCalls)
			if modeBestEffort {
				require.NoError(t, err)
				require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
			} else {
				require.ErrorIs(t, err, syscall.EPERM)
				require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
			}
		})
	}
}
