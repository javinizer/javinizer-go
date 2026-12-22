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

func w30SwapPlant(t *testing.T, staged string) {
	t.Helper()
	require.NoError(t, os.Rename(staged, staged+".w30-away"))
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

func w30PlantOnceWedge(t *testing.T) (func(afero.Fs, string, string) error, *int) {
	t.Helper()
	attacked := new(int)
	return func(f afero.Fs, src, dst string) error {
		if *attacked == 0 {
			w30SwapPlant(t, src)
			*attacked++
		}
		return PublishNoReplace(f, src, dst)
	}, attacked
}

func w30PublishErr(fs afero.Fs, staged string, fh afero.File, dest string, noReplace bool, pub func(afero.Fs, string, string) error) error {
	return PublishStagedBound(StagedPublish{FS: fs, Publish: pub, NoReplace: noReplace, Staged: staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(4)})
}

func w30PublishTimes(fs afero.Fs, staged string, fh afero.File, dest string, when time.Time, pub func(afero.Fs, string, string) error) (os.FileInfo, error) {
	return PublishStagedBoundInfo(StagedPublish{FS: fs, Publish: pub, NoReplace: true, Staged: staged, Handle: fh, Dest: dest, ApplyTimes: true, Atime: when, Mtime: when, Suffix: ".rstr", NextOrdinal: w30Ordinal(4)})
}

func w30NewOSStage(t *testing.T) (afero.Fs, string, string, afero.File) {
	t.Helper()
	fs, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	return fs, dest, staged, fh
}

func w30VanishOnceWedge(t *testing.T) func(afero.Fs, string, string) error {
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

func TestPublishStagedBoundRestreamW24_SeekFailurePropagates(t *testing.T) {
	seekErr := errors.New("w24 restream seek failure")
	require.ErrorIs(t, publishStagedBoundRestream(&hookFile{seek: func(int64, int) (int64, error) { return 0, seekErr }}, nil), seekErr)
}

func TestPublishStagedBoundW24_VirtualLegTimesErrorPassthrough(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/w24-virtual-times/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o644)
	require.NoError(t, fs.Remove(staged))
	published := 0
	_, err := w30PublishTimes(fs, staged, fh, dest, time.Now(), func(f afero.Fs, s, d string) error { published++; return PublishNoReplace(f, s, d) })
	var timesErr *StagingTimesError
	require.ErrorAs(t, err, &timesErr)
	require.NotErrorIs(t, err, ErrPublishStagedClose)
	require.Zero(t, published)
}

func TestPublishStagedBoundW24_VirtualLegCloseErrorWrapsTyped(t *testing.T) {
	closeErr := errors.New("w24 staged close failure")
	inner := afero.NewMemMapFs()
	fs := &hookFS{Fs: inner, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		fh, err := inner.OpenFile(name, flag, perm)
		if err != nil || !strings.Contains(name, ".rstr.") {
			return fh, err
		}
		return &hookFile{File: fh, close: func() error { _ = fh.Close(); return closeErr }}, nil
	}}
	dest := "/out/w24-virtual-close/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o644)
	published := 0
	err := w30PublishErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error { published++; return PublishNoReplace(f, s, d) })
	require.ErrorIs(t, err, ErrPublishStagedClose)
	require.ErrorIs(t, err, closeErr)
	require.Zero(t, published)
	_, serr := inner.Stat(staged)
	require.NoError(t, serr)
}

func TestPublishStagedBoundW26POSIX_PlantPreservedWhenUntriedToPrePublishEvidence(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, attacked := w30PlantOnceWedge(t)
	err := w30PublishErr(fs, staged, fh, dest, true, wedge)
	require.ErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.NotErrorIs(t, err, ErrPublishStagedExhausted)
	require.Equal(t, 1, *attacked)
	require.Equal(t, "foreign window plant", mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged+".w30-away"))
}

func TestPublishStagedBoundW26POSIX_LegitimateOccupantAfterPublishIsNeverUnlinked(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	legit := filepath.Join(filepath.Dir(dest), "legit-writer.jpg")
	const legitBytes = "a legitimate writer created me after the publish"
	writeFileOS(t, legit, legitBytes, 0o644)
	wedge, _ := w30PlantOnceWedge(t)
	lookups := 0
	stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if name == dest {
			if lookups++; lookups == 2 {
				require.NoError(t, os.Rename(legit, dest))
			}
		}
		return prev(name)
	})
	err := w30PublishErr(fs, staged, fh, dest, true, wedge)
	require.ErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.NotErrorIs(t, err, ErrPublishStagedExhausted)
	require.Equal(t, 2, lookups)
	require.Equal(t, legitBytes, mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged+".w30-away"))
}

func TestPublishStagedBoundW26POSIX_BindingLookupIndeterminateRefuses(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, _ := w30PlantOnceWedge(t)
	lookupDenied, lookups := errors.New("w26 binding lookup indeterminate"), 0
	stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if name == dest {
			if lookups++; lookups == 2 {
				return nil, lookupDenied
			}
		}
		return prev(name)
	})
	err := w30PublishErr(fs, staged, fh, dest, true, wedge)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.ErrorIs(t, err, lookupDenied)
	require.NotErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.NotErrorIs(t, err, ErrPublishStagedExhausted)
	require.Equal(t, "foreign window plant", mustReadOS(t, dest))
}

func TestPublishStagedBoundW26POSIX_PlantVanishedBeforeBindingRestages(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, _ := w30PlantOnceWedge(t)
	lookups := 0
	stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if name == dest {
			if lookups++; lookups == 2 {
				require.NoError(t, os.Remove(dest))
			}
		}
		return prev(name)
	})
	require.NoError(t, w30PublishErr(fs, staged, fh, dest, true, wedge))
	require.Equal(t, 3, lookups)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged+".w30-away"))
}

func TestPublishStagedBoundW30POSIX_PreVerifyPlantRefusesUntouched(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	victim := filepath.Join(filepath.Dir(dest), "victim.txt")
	writeFileOS(t, victim, "victim", 0o600)
	require.NoError(t, os.Rename(staged, staged+".w30-away"))
	require.NoError(t, os.Symlink(victim, staged))
	published := 0
	err := w30PublishErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error { published++; return PublishNoReplace(f, s, d) })
	require.ErrorIs(t, err, ErrPublishStagedVerify)
	require.ErrorIs(t, err, ErrStagedIdentityMismatch)
	require.Zero(t, published)
	linkInfo, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	_, derr := os.Lstat(dest)
	require.ErrorIs(t, derr, os.ErrNotExist)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged+".w30-away"))
}

func TestPublishStagedBoundW30POSIX_PreVerifyMissingNameRefuses(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	require.NoError(t, os.Rename(staged, staged+".w30-away"))
	err := w30PublishErr(fs, staged, fh, dest, true, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishStagedVerify)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotErrorIs(t, err, ErrStagedIdentityMismatch)
}

func TestVerifyStagedIdentityW30_ClosedHandleStatFails(t *testing.T) {
	fs, _, staged, fh := w30NewOSStage(t)
	require.NoError(t, fh.Close())
	err := VerifyStagedIdentity(fs, staged, fh)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrStagedIdentityMismatch)
	require.Contains(t, err.Error(), "staged identity proof")
}

func TestPublishStagedBoundW30POSIX_MismatchPreservesOccupantTypedRefusal(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, attacked := w30PlantOnceWedge(t)
	err := w30PublishErr(fs, staged, fh, dest, true, wedge)
	require.ErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Equal(t, 1, *attacked)
	require.Equal(t, "foreign window plant", mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged+".w30-away"))
}

func TestPublishStagedBoundW30POSIX_MismatchRepublishesGenuineReplace(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	writeFileOS(t, dest, "current bytes", 0o644)
	attacked := 0
	require.NoError(t, w30PublishErr(fs, staged, fh, dest, false, func(f afero.Fs, s, d string) error {
		if attacked == 0 {
			w30SwapPlant(t, s)
			attacked++
		}
		return ReplaceFile(f, s, d)
	}))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundW30POSIX_PrePublishCollisionRefusesVerbatim(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	attacks := 0
	err := w30PublishErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error {
		writeFileOS(t, d, "foreign window plant", 0o644)
		attacks++
		return PublishNoReplace(f, s, d)
	})
	require.ErrorIs(t, err, ErrPublishCollision)
	require.NotErrorIs(t, err, ErrPublishStagedExhausted)
	require.NotErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Equal(t, 1, attacks)
	require.Equal(t, "foreign window plant", mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged))
}

func TestPublishStagedBoundW30POSIX_DestVanishedAfterPublish(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	require.NoError(t, w30PublishErr(fs, staged, fh, dest, true, w30VanishOnceWedge(t)))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundW30POSIX_ReverifyIndeterminateRefuses(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	lookupDenied := errors.New("post-publish destination lookup indeterminate")
	stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if name == dest {
			return nil, lookupDenied
		}
		return prev(name)
	})
	err := w30PublishErr(fs, staged, fh, dest, true, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.ErrorIs(t, err, lookupDenied)
	require.NotErrorIs(t, err, ErrPublishStagedExhausted)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
	_, lerr := os.Lstat(staged)
	require.ErrorIs(t, lerr, os.ErrNotExist)
}

func TestPublishStagedBoundW30POSIX_TimesENOSYSSkippedCompletedNoTimesLand(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
	fs, dest, staged, fh := w30NewOSStage(t)
	preInfo, err := fh.Stat()
	require.NoError(t, err)
	mt := time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC)
	_, err = w30PublishTimes(fs, staged, fh, dest, mt, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, syscall.ENOSYS)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
	info := stubOSStat(t, dest)
	require.True(t, info.ModTime().Equal(preInfo.ModTime()))
	require.False(t, info.ModTime().Equal(mt))
}

func TestPublishStagedBoundW30POSIX_TimesErrorRefusesBeforePublish(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.EPERM })
	fs, dest, staged, fh := w30NewOSStage(t)
	published := 0
	_, err := w30PublishTimes(fs, staged, fh, dest, time.Now(), func(f afero.Fs, s, d string) error { published++; return PublishNoReplace(f, s, d) })
	var timesErr *StagingTimesError
	require.ErrorAs(t, err, &timesErr)
	require.Zero(t, published)
	_, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
	_, derr := os.Lstat(dest)
	require.ErrorIs(t, derr, os.ErrNotExist)
}

func TestPublishStagedBoundW30POSIX_PublishErrorPassthrough(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	sentinel := fmt.Errorf("disk full: %w", syscall.ENOSPC)
	require.ErrorIs(t, w30PublishErr(fs, staged, fh, dest, true, func(afero.Fs, string, string) error { return sentinel }), sentinel)
	_, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
}

func TestPublishStagedBoundW30POSIX_RestageNamesExhausted(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	for i := 4; i < 68; i++ {
		writeFileOS(t, dest+".rstr."+strconv.FormatUint(uint64(i), 16), "x", 0o644)
	}
	err := PublishStagedBound(StagedPublish{FS: fs, Publish: w30VanishOnceWedge(t), NoReplace: true, Staged: staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(3)})
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Contains(t, err.Error(), "re-stage substituted staged file")
}

func TestPublishStagedBoundW30POSIX_RestreamFailure(t *testing.T) {
	prev := publishStagedBoundRestream
	publishStagedBoundRestream = func(afero.File, io.Writer) error { return errors.New("replayed restream failure") }
	t.Cleanup(func() { publishStagedBoundRestream = prev })
	fs, dest, staged, fh := w30NewOSStage(t)
	err := w30PublishErr(fs, staged, fh, dest, true, w30VanishOnceWedge(t))
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Contains(t, err.Error(), "replayed restream failure")
	_, derr := os.Lstat(dest)
	require.ErrorIs(t, derr, os.ErrNotExist)
}

func TestPublishStagedBoundInfoW31POSIX_ReturnsPublishedDestIdentity(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	info, err := w30PublishTimes(fs, staged, fh, dest, time.Date(2020, 3, 4, 5, 6, 7, 0, time.UTC), PublishNoReplace)
	require.NoError(t, err)
	require.NotNil(t, info)
	cur, err := os.Lstat(dest)
	require.NoError(t, err)
	require.True(t, os.SameFile(info, cur))
	require.Equal(t, int64(len("genuine staged bytes")), info.Size())
	require.True(t, info.ModTime().Equal(cur.ModTime()))
	require.False(t, info.IsDir())
}

func TestPublishStagedBoundInfoW31POSIX_ENOSYSLegSkipsTimesNoIdentity(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
	fs, dest, staged, fh := w30NewOSStage(t)
	preInfo, err := fh.Stat()
	require.NoError(t, err)
	when := time.Date(2019, 7, 8, 9, 10, 11, 0, time.UTC)
	info, err := w30PublishTimes(fs, staged, fh, dest, when, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, syscall.ENOSYS)
	require.NotNil(t, info)
	cur, err := os.Lstat(dest)
	require.NoError(t, err)
	require.True(t, cur.ModTime().Equal(preInfo.ModTime()))
	require.False(t, cur.ModTime().Equal(when))
}

func TestPublishStagedBoundInfoW31POSIX_ENOSYSLegNeverRelookupsDest(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
	sentinel, calls := errors.New("w31 relookup wedged"), 0
	stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if calls++; calls == 1 {
			return os.Lstat(name)
		}
		return nil, sentinel
	})
	fs, dest, staged, fh := w30NewOSStage(t)
	info, err := w30PublishTimes(fs, staged, fh, dest, time.Now(), PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrPublishStagedIdentityIndeterminate)
	require.NotNil(t, info)
	require.Equal(t, 1, calls)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundInfoW31_ClassicWrapperDiscardsIdentity(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	require.NoError(t, w30PublishErr(fs, staged, fh, dest, true, PublishNoReplace))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundW32POSIX_PlantReplacedByDirectoryPreserved(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, _ := w30PlantOnceWedge(t)
	lookups := 0
	stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if lookups++; lookups == 2 {
			require.NoError(t, os.Remove(dest))
			require.NoError(t, os.Mkdir(dest, 0o755))
			writeFileOS(t, filepath.Join(dest, "foreign"), "x", 0o644)
		}
		return os.Lstat(name)
	})
	err := w30PublishErr(fs, staged, fh, dest, true, wedge)
	require.ErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	entries, derr := os.ReadDir(dest)
	require.NoError(t, derr)
	require.Len(t, entries, 1)
	require.Equal(t, 2, lookups)
}

func TestPublishStagedBoundW32POSIX_PlantVanishedAtUnlinkRestages(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	wedge, _ := w30PlantOnceWedge(t)
	lookups := 0
	stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if lookups++; lookups == 2 {
			require.NoError(t, os.Remove(dest))
		}
		return os.Lstat(name)
	})
	require.NoError(t, w30PublishErr(fs, staged, fh, dest, true, wedge))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundW38POSIX_CollisionSurfacesVerbatimPlantPreserved(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	attacked := 0
	err := w30PublishErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error {
		if attacked == 0 {
			attacked++
			writeFileOS(t, d, "foreign window plant", 0o644)
		}
		return PublishNoReplace(f, s, d)
	})
	require.ErrorIs(t, err, ErrPublishCollision)
	require.NotErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.NotErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.Equal(t, 1, attacked)
	require.Equal(t, "foreign window plant", mustReadOS(t, dest))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged))
	_, cerr := fh.Stat()
	require.Error(t, cerr)
}

func TestPublishStagedBoundW38POSIX_PersistentVanishExhaustsRestageBudget(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	publishes := 0
	err := w30PublishErr(fs, staged, fh, dest, true, func(f afero.Fs, s, d string) error {
		publishes++
		if err := PublishNoReplace(f, s, d); err != nil {
			return err
		}
		require.NoError(t, os.Remove(d))
		return nil
	})
	require.ErrorIs(t, err, ErrPublishStagedExhausted)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Equal(t, PublishStagedBoundAttempts, publishes)
	_, lerr := os.Lstat(dest)
	require.ErrorIs(t, lerr, os.ErrNotExist)
}

func TestPublishStagedBoundW38POSIX_ReplaceSemanticsCollisionPassthrough(t *testing.T) {
	fs, dest, staged, fh := w30NewOSStage(t)
	require.ErrorIs(t, w30PublishErr(fs, staged, fh, dest, false, func(afero.Fs, string, string) error { return publishCollision(dest) }), ErrPublishCollision)
	_, lerr := os.Lstat(dest)
	require.ErrorIs(t, lerr, os.ErrNotExist)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, staged))
}

func TestPublishStagedBoundW60POSIX_ENOSYSLegSkipsTimesSurfacesCompleted(t *testing.T) {
	fdCalls := 0
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { fdCalls++; return syscall.ENOSYS })
	var lookups []string
	stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		lookups = append(lookups, name)
		return os.Lstat(name)
	})
	fs, dest, staged, fh := w30NewOSStage(t)
	preInfo, err := fh.Stat()
	require.NoError(t, err)
	when := time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC)
	info, err := w30PublishTimes(fs, staged, fh, dest, when, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, syscall.ENOSYS)
	var timesErr *StagingTimesError
	require.False(t, errors.As(err, &timesErr))
	require.NotErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.NotNil(t, info)
	require.Equal(t, 1, fdCalls)
	require.Equal(t, []string{dest}, lookups)
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
	cur, err := os.Lstat(dest)
	require.NoError(t, err)
	require.True(t, cur.ModTime().Equal(preInfo.ModTime()))
	require.False(t, cur.ModTime().Equal(when))
	_, serr := os.Lstat(staged)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishStagedBoundW60POSIX_ENOSYSLegSubstituteAfterReverifyUntouched(t *testing.T) {
	stubHandleChtimes(t, func(uintptr, time.Time, time.Time) error { return syscall.ENOSYS })
	fs, dest, staged, fh := w30NewOSStage(t)
	canary := filepath.Join(filepath.Dir(dest), "canary.jpg")
	writeFileOS(t, canary, "foreign canary", 0o644)
	canaryMtime := time.Date(2010, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, os.Chtimes(canary, canaryMtime, canaryMtime))
	lookups := 0
	stubDestLstat(t, func(_ func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		lookups++
		info, lerr := os.Lstat(name)
		require.NoError(t, os.Remove(dest))
		require.NoError(t, os.Symlink(canary, dest))
		return info, lerr
	})
	when := time.Date(2004, 5, 6, 7, 8, 9, 0, time.UTC)
	info, err := w30PublishTimes(fs, staged, fh, dest, when, PublishNoReplace)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, err, syscall.ENOSYS)
	require.NotErrorIs(t, err, ErrPublishStagedForeignOccupant)
	require.NotNil(t, info)
	require.Equal(t, 1, lookups)
	linkInfo, err := os.Lstat(dest)
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	require.Equal(t, "foreign canary", mustReadOS(t, canary))
	canaryInfo, err := os.Lstat(canary)
	require.NoError(t, err)
	require.True(t, canaryInfo.ModTime().Equal(canaryMtime))
	require.False(t, canaryInfo.ModTime().Equal(when))
}

func TestCopyInstallRestageBindsPublishedInode(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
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
	dstat, err := os.Lstat(dst)
	require.NoError(t, err)
	sys, ok := dstat.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	dev, ino, strongOK := id.strongIdentity()
	require.True(t, strongOK)
	assert.Equal(t, dev, uint64(sys.Dev))
	assert.Equal(t, ino, sys.Ino)
}

func TestCopyFileFsDestReplaced_PostPublishIdentityBreak_KeepsDisplacementEvidence(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "in", "src.txt"), filepath.Join(dir, "out", "dst.txt")
	writeFileOS(t, src, "winner-bytes", 0o644)
	writeFileOS(t, dst, "resident-bytes", 0o644)
	var armed atomic.Int64
	var lookups atomic.Int64
	armed.Store(1)
	stubDestLstat(t, func(prev func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		if filepath.Clean(name) == filepath.Clean(dst) && armed.CompareAndSwap(1, 0) {
			lookups.Add(1)
			return nil, &os.PathError{Op: "lstat", Path: name, Err: syscall.EIO}
		}
		return prev(name)
	})
	replaced, err := CopyFileFsDestReplaced(afero.NewOsFs(), src, dst)
	require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
	require.Equal(t, int64(1), lookups.Load())
	assert.True(t, replaced)
	assert.Equal(t, "winner-bytes", mustReadOS(t, dst))
	assert.Equal(t, "winner-bytes", mustReadOS(t, src))
}

func TestMoveFileFsDestReplaced_EXDEVCopyLegPrepublishFailure_AnswersNoDisplacement(t *testing.T) {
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
	assert.Equal(t, []byte("winner-bytes"), mustReadBytes(t, base, "/in/src.txt"))
}

func TestVerifiedCompositesPublishExplicitStagingMode(t *testing.T) {
	fs := afero.NewOsFs()
	content := []byte("admitting source bytes")
	newSrc := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "source.mp4")
		require.NoError(t, os.WriteFile(p, content, 0o600))
		require.NoError(t, os.Chmod(p, 0o640))
		return p
	}
	permOf := func(t *testing.T, p string) os.FileMode {
		t.Helper()
		info, err := os.Lstat(p)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	sameObj := func(t *testing.T, id *BoundInstallIdentity, p string) {
		t.Helper()
		require.NotNil(t, id)
		info, err := os.Lstat(p)
		require.NoError(t, err)
		assert.True(t, os.SameFile(id.FileInfo(), info))
	}
	t.Run("copy twin applies the explicit mode", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "out.mp4")
		id, err := CopyFileNoReplaceVerifiedMode(fs, newSrc(t), dst, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), permOf(t, dst))
		sameObj(t, id, dst)
		assert.Equal(t, string(content), mustReadOS(t, dst))
	})
	t.Run("copy digest twin applies the explicit mode", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "out.mp4")
		sum := sha256.Sum256(content)
		d, id, err := CopyFileNoReplaceVerifiedDigestMode(fs, newSrc(t), dst, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, hex.EncodeToString(sum[:]), d)
		assert.Equal(t, os.FileMode(0o640), permOf(t, dst))
		sameObj(t, id, dst)
	})
	t.Run("move twins keep the consumed object's bits", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "moved.mp4")
		require.NoError(t, MoveFileNoReplaceVerified(fs, newSrc(t), dst, admitAll))
		assert.Equal(t, os.FileMode(0o640), permOf(t, dst))
		dst2 := filepath.Join(t.TempDir(), "moved-mode.mp4")
		id, err := MoveFileNoReplaceVerifiedMode(fs, newSrc(t), dst2, admitAll, 0o640)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), permOf(t, dst2))
		sameObj(t, id, dst2)
	})
	t.Run("hard-link install twin hands back the linked entry", func(t *testing.T) {
		src, dst := newSrc(t), filepath.Join(t.TempDir(), "linked.mp4")
		id, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, admitAll)
		require.NoError(t, err)
		sameObj(t, id, dst)
		sameObj(t, id, src)
	})
	t.Run("virtual leg resolves the installed identity by lookup", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(mem, "/in/source.srt", content, 0o644))
		d, id, err := CopyFileNoReplaceVerifiedDigestMode(mem, "/in/source.srt", "/out/source.srt", admitAll, 0o644)
		require.NoError(t, err)
		assert.NotEmpty(t, d)
		require.NotNil(t, id)
	})
	t.Run("virtual leg surfaces an indeterminate identity lookup", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(mem, "/in/source.srt", content, 0o644))
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		wrapped := newLstatIndeterminateOnDestCreateFs(mem, "/out/source.srt")
		_, _, err := CopyFileNoReplaceVerifiedDigestMode(wrapped, "/in/source.srt", "/out/source.srt", admitAll, 0o644)
		require.ErrorIs(t, err, ErrPublishCompleted)
		assert.Contains(t, err.Error(), "indeterminate")
	})
	t.Run("default wrappers keep the umask-masked staging mode", func(t *testing.T) {
		src := newSrc(t)
		dst, dst2 := filepath.Join(t.TempDir(), "default.mp4"), filepath.Join(t.TempDir(), "default-digest.mp4")
		require.NoError(t, CopyFileNoReplaceVerified(fs, src, dst, admitAll))
		assert.Equal(t, StagingFileMode(), permOf(t, dst))
		d, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, src, dst2, admitAll, stagingFileMode())
		require.NoError(t, err)
		assert.NotEmpty(t, d)
		assert.Equal(t, StagingFileMode(), permOf(t, dst2))
	})
	t.Run("nil proof keeps the by-name leg and the default staging mode", func(t *testing.T) {
		src := newSrc(t)
		dst, dst2, dst3 := filepath.Join(t.TempDir(), "nil-proof.mp4"), filepath.Join(t.TempDir(), "nil-proof-digest.mp4"), filepath.Join(t.TempDir(), "nil-proof-move.mp4")
		id, err := CopyFileNoReplaceVerifiedMode(fs, src, dst, nil, 0o640)
		require.NoError(t, err)
		assert.Nil(t, id)
		assert.Equal(t, StagingFileMode(), permOf(t, dst))
		d, id2, err := CopyFileNoReplaceVerifiedDigestMode(fs, src, dst2, nil, 0o640)
		require.NoError(t, err)
		assert.NotEmpty(t, d)
		assert.Nil(t, id2)
		assert.Equal(t, StagingFileMode(), permOf(t, dst2))
		id3, err := MoveFileNoReplaceVerifiedMode(fs, src, dst3, nil, 0o640)
		require.NoError(t, err)
		assert.Nil(t, id3)
	})
	t.Run("StagingFileMode mirrors the umask-masked default", func(t *testing.T) {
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

func TestMediaStaging_ChmodRefusedStillSucceeds(t *testing.T) {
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
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				for _, e := range entries {
					require.Contains(t, []string{"src.mp4", "dst.mp4"}, e.Name())
				}
			})
		}
	}
}

func TestProbeNoClobberPublish_ChmodRefusedStillSucceeds(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			calls := stubStagingChmodErr(t, errno)
			dir := t.TempDir()
			stubStagingUmask(t, 0o277, false)
			require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
			require.GreaterOrEqual(t, *calls, 1)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestMediaStaging_NonRefusalChmodErrorStillFailsClosed(t *testing.T) {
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
		t.Run(tc.name, func(t *testing.T) {
			calls := stubStagingChmodErr(t, syscall.EIO)
			dir := t.TempDir()
			stubStagingUmask(t, tc.umask, true)
			src, dst := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "dst.mp4")
			if tc.name != "ProbeNoClobberPublish" {
				writeFileOS(t, src, "video", 0o600)
			}
			require.ErrorIs(t, tc.run(dir, src, dst), syscall.EIO)
			require.GreaterOrEqual(t, *calls, 1)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			for _, e := range entries {
				require.Equal(t, "src.mp4", e.Name())
			}
		})
	}
}

func TestPublishStagedBound_RestageRespectsModeBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name           string
		modeBestEffort bool
		wantErr        bool
	}{{"best_effort_succeeds", true, false}, {"strict_fails_closed", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewOsFs()
			dir := t.TempDir()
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
						if werr := os.WriteFile(plant, []byte("foreign plant"), 0o600); werr != nil {
							return werr
						}
						if rerr := os.Rename(plant, stagedName); rerr != nil {
							return rerr
						}
					}
					return ReplaceFile(pfs, stagedName, target)
				},
				Staged: staged, Handle: fh, Dest: dest, Suffix: ".mvstg", NextOrdinal: w30Ordinal(10), ModeBestEffort: tc.modeBestEffort,
			})
			require.Equal(t, 1, *chmodCalls)
			if tc.wantErr {
				require.ErrorIs(t, err, syscall.EPERM)
				require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, publishCalls)
			require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
		})
	}
}
