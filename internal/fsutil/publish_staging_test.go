package fsutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaimBackupQuarantineNameDefaultReaderAndOpenNoFollow(t *testing.T) {
	fs, bk := afero.NewMemMapFs(), "/bk/poster.jpg.dlbak"
	require.NoError(t, fs.MkdirAll("/bk", 0o755))
	require.NoError(t, afero.WriteFile(fs, bk, []byte("orig"), 0o600))
	name, claim, err := ClaimBackupQuarantineName(fs, bk, nil, "")
	require.NoError(t, err)
	require.True(t, IsBackupQuarantineName(name))
	require.Equal(t, bk, OriginalBackupFromQuarantine(name))
	require.NotNil(t, claim)
	ReleaseBackupQuarantineReservation(fs, name, claim, "")
	_, err = fs.Stat(name)
	require.True(t, os.IsNotExist(err))
	f, err := OpenReadOnlyNoFollow(fs, bk)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	realFile := filepath.Join(t.TempDir(), "file.bin")
	writeFileOS(t, realFile, "data", 0o600)
	_, _, _ = StatIdentity(stubOSStat(t, realFile))
}

func TestDurableStagingBindsHandleAndFlushesMetadata(t *testing.T) {
	fs, root := afero.NewOsFs(), t.TempDir()
	src, stage := filepath.Join(root, "source"), filepath.Join(root, "stage")
	writeFileOS(t, src, "synthetic", 0o600)
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(src, stamp, stamp))
	srcInfo := stubOSStat(t, src)
	file, err := fs.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer file.Close()
	_, err = file.Write([]byte("synthetic"))
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	dev, ino, strong := BoundObjectIdentity(fs, stage, info)
	require.True(t, strong)
	require.NoError(t, SyncStagedMetadata(fs, file, srcInfo))
	info, err = file.Stat()
	require.NoError(t, err)
	d2, i2, strong := BoundObjectIdentity(fs, stage, info)
	require.True(t, strong)
	require.Equal(t, [2]uint64{dev, ino}, [2]uint64{d2, i2})
	require.Equal(t, srcInfo.ModTime(), info.ModTime())
	require.Equal(t, srcInfo.Mode().Perm(), info.Mode().Perm())
	mem := afero.NewMemMapFs()
	mf, err := mem.Create("stage")
	require.NoError(t, err)
	defer mf.Close()
	require.Error(t, SyncStagedMetadata(mem, mf, srcInfo))
	old := stagedHandleChtimes
	t.Cleanup(func() { stagedHandleChtimes = old })
	stagedHandleChtimes = func(uintptr, time.Time, time.Time) error { return errors.New("timestamp refusal") }
	require.ErrorContains(t, SyncStagedMetadata(fs, file, srcInfo), "timestamp refusal")
	stagedHandleChtimes = old
	require.NoError(t, file.Close())
	require.Error(t, SyncStagedMetadata(fs, file, srcInfo))
}

func TestPublishNativeDirectoryNoReplace(t *testing.T) {
	for _, occ := range []string{"absent", "file", "directory"} {
		t.Run(occ, func(t *testing.T) {
			fs, parent := afero.NewOsFs(), t.TempDir()
			src, dst := filepath.Join(parent, "source"), filepath.Join(parent, "target")
			require.NoError(t, fs.MkdirAll(filepath.Join(src, "nested"), 0o755))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(src, "nested", "keep.txt"), []byte("source content"), 0o644))
			before, err := fs.Stat(src)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, before))
			switch occ {
			case "file":
				require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign content"), 0o644))
			case "directory":
				require.NoError(t, fs.MkdirAll(dst, 0o755))
				require.NoError(t, afero.WriteFile(fs, filepath.Join(dst, "keep.txt"), []byte("foreign content"), 0o644))
			}
			err = PublishNoReplace(fs, src, dst)
			if occ == "absent" {
				require.NoError(t, err)
				require.NoDirExists(t, src)
				after, aerr := fs.Stat(dst)
				require.NoError(t, aerr)
				require.True(t, os.SameFile(before, after))
				require.FileExists(t, filepath.Join(dst, "nested", "keep.txt"))
			} else {
				require.Error(t, err)
				require.FileExists(t, filepath.Join(src, "nested", "keep.txt"))
				foreign := dst
				if occ == "directory" {
					foreign = filepath.Join(dst, "keep.txt")
				}
				require.Equal(t, []byte("foreign content"), mustReadBytes(t, fs, foreign))
			}
		})
	}
}

func TestPublishNoReplaceW15_VirtualRacerAtRenameCollides(t *testing.T) {
	base, dst := afero.NewMemMapFs(), "/out/W15-VR/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/W15-VR", 0o755))
	require.NoError(t, afero.WriteFile(base, "/out/W15-VR/staged.tmp", []byte("staged"), 0o644))
	landed := false
	fs := &hookFS{Fs: base, rename: func(o, n string) error {
		if !landed && filepath.Clean(n) == filepath.Clean(dst) {
			landed = true
			if err := afero.WriteFile(base, dst, []byte("racer-bytes"), 0o644); err != nil {
				return err
			}
			return &os.PathError{Op: "rename", Path: n, Err: os.ErrExist}
		}
		return base.Rename(o, n)
	}}
	require.ErrorIs(t, PublishNoReplace(fs, "/out/W15-VR/staged.tmp", dst), ErrPublishCollision)
	require.True(t, landed)
	require.Equal(t, []byte("racer-bytes"), mustReadBytes(t, base, dst))
	require.Equal(t, []byte("staged"), mustReadBytes(t, base, "/out/W15-VR/staged.tmp"))
}

func TestPublishNoReplaceW15_VirtualClassifyWedgeFailsClosed(t *testing.T) {
	base, wedge := afero.NewMemMapFs(), errors.New("w15 classify wedged")
	require.NoError(t, afero.WriteFile(base, "/out/W15-VW/staged.tmp", []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/out/W15-VW/poster.jpg", []byte("old"), 0o644))
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(string) (os.FileInfo, bool, error) { return nil, false, wedge }}
	err := PublishNoReplace(fs, "/out/W15-VW/staged.tmp", "/out/W15-VW/poster.jpg")
	require.ErrorIs(t, err, wedge)
	require.NotErrorIs(t, err, ErrPublishCollision)
	require.Contains(t, err.Error(), "classify no-replace publish destination")
	require.Equal(t, []byte("old"), mustReadBytes(t, base, "/out/W15-VW/poster.jpg"))
}

func TestPublishStagedBoundW30_HappyPathNoReplace(t *testing.T) {
	fs, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	require.NoError(t, PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	}))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
	_, lerr := os.Lstat(staged)
	require.ErrorIs(t, lerr, os.ErrNotExist)
}

func TestPublishStagedBoundW30_HappyPathReplaceOverOccupied(t *testing.T) {
	fs, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	writeFileOS(t, dest, "current bytes", 0o644)
	staged, fh := w30Stage(t, fs, dest, ".dlrstr", 0o600)
	require.NoError(t, PublishStagedBound(StagedPublish{
		FS: fs, Publish: ReplaceFile,
		Staged: staged, Handle: fh, Dest: dest, Suffix: ".dlrstr", NextOrdinal: w30Ordinal(4),
	}))
	require.Equal(t, "genuine staged bytes", mustReadOS(t, dest))
}

func TestPublishStagedBoundW30_HappyPathTimesLand(t *testing.T) {
	fs, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	at, mt := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC), time.Date(2002, 3, 4, 5, 6, 7, 0, time.UTC)
	require.NoError(t, PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest, Atime: at, Mtime: mt, ApplyTimes: true, Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	}))
	require.WithinDuration(t, mt, stubOSStat(t, dest).ModTime(), 2*time.Second)
}

func TestPublishStagedBoundW30_VirtualFsPassthrough(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), "/out/W30/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/W30", 0o755))
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	at := time.Date(2003, 4, 5, 6, 7, 8, 0, time.UTC)
	require.NoError(t, PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest, Atime: at, Mtime: at, ApplyTimes: true, Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	}))
	require.Equal(t, []byte("genuine staged bytes"), mustReadBytes(t, fs, dest))
	info, err := fs.Stat(dest)
	require.NoError(t, err)
	require.WithinDuration(t, at, info.ModTime(), 2*time.Second)
	_, err = fs.Stat(staged)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPublishStagedBoundW30_PublishErrorPassthrough(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), "/out/W30P/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/W30P", 0o755))
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	err := PublishStagedBound(StagedPublish{
		FS: fs, NoReplace: true,
		Publish: func(afero.Fs, string, string) error { return os.ErrPermission },
		Staged:  staged, Handle: fh, Dest: dest, Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	})
	require.ErrorIs(t, err, os.ErrPermission)
	require.NotErrorIs(t, err, ErrPublishStagedIdentityBreak)
	_, lerr := fs.Stat(staged)
	require.NoError(t, lerr)
}

func TestReplaceFileW13_VirtualFallbackKeepsBothErrorsUnwrappable(t *testing.T) {
	wedge := errors.New("restore rename wedged")
	fs := &hookFS{Fs: afero.NewMemMapFs(), rename: func(string, string) error { return wedge }}
	err := replaceFileVirtualFallback(fs, "/out/staged.rstr.3", "/out/poster.jpg.dlbusy")
	require.ErrorIs(t, err, wedge)
	require.ErrorIs(t, err, ErrReplaceUnsupported)
	require.Equal(t, "replace existing destination unsupported: restore rename wedged", err.Error())
}

func TestReplaceFileW13_VirtualFallbackSuccessReplacesDestination(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/out/staged.rstr.3", []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/out/poster.jpg", []byte("old"), 0o644))
	require.NoError(t, replaceFileVirtualFallback(fs, "/out/staged.rstr.3", "/out/poster.jpg"))
	require.Equal(t, []byte("staged"), mustReadBytes(t, fs, "/out/poster.jpg"))
	_, err := fs.Stat("/out/staged.rstr.3")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestStagingIdentity_DefensiveLegs(t *testing.T) {
	assert.Nil(t, stagingIdentity(nil))
	assert.Nil(t, stagingIdentity(newStatFailFile(nil, errors.New("simulated stat failure"))))
}

func TestDiscardBound_NilIdentityKeepsBoth(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0o644))
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", nil, errors.New("boom"))
	assert.Equal(t, []byte("staged"), mustReadBytes(t, fs, "/out/a.mp4.nrstg.9"))
}

func TestDiscardBound_VacateSwapPreservesSubstitution(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &hookFS{Fs: base, rename: func(o, n string) error {
		if filepath.Clean(o) == filepath.Clean("/out/a.mp4.nrstg.9") {
			_ = base.Remove(o)
			_ = afero.WriteFile(base, o, []byte("substitute"), 0o644)
		}
		return base.Rename(o, n)
	}}
	require.NoError(t, base.MkdirAll("/out", 0o777))
	require.NoError(t, afero.WriteFile(base, "/out/a.mp4.nrstg.9", []byte("staged"), 0o644))
	info, err := fs.Stat("/out/a.mp4.nrstg.9")
	require.NoError(t, err)
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, errors.New("publish failed"))
	assert.Equal(t, []byte("substitute"), mustReadBytes(t, base, "/out/a.mp4.nrstg.9"))
	entries, err := afero.ReadDir(base, "/out")
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".vac.")
	}
}

func TestDiscardBound_AbortLegsKeepStaged(t *testing.T) {
	t.Run("claim-fail", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0o644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)
		prev := takeAsideVacRandReader
		takeAsideVacRandReader = errReader{err: errors.New("rand reader disabled")}
		t.Cleanup(func() { takeAsideVacRandReader = prev })
		discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, errors.New("pub failed"))
		assert.Equal(t, []byte("staged"), mustReadBytes(t, fs, "/out/a.mp4.nrstg.9"))
	})
	t.Run("release-refuses-remove-vac-fails", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0o644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)
		wrap := &hookFS{Fs: fs, remove: func(n string) error {
			if strings.Contains(n, ".vac.") {
				return errors.New("simulated release refusal")
			}
			return fs.Remove(n)
		}}
		discardStagedAfterFailedPublish(wrap, "/out/a.mp4.nrstg.9", info, errors.New("pub failed"))
		assert.Equal(t, []byte("staged"), mustReadBytes(t, fs, "/out/a.mp4.nrstg.9"))
	})
}

func TestKeyedLockAndReplacementBusy_CoverageEdges(t *testing.T) {
	assert.Equal(t, "/tmp/\u00e9", destKeyPosture{caseSensitive: true, normInsensitive: true}.key("/tmp/e\u0301"))
	assert.False(t, ReplacementBusyMarkerIsOurs(afero.NewMemMapFs(), "/missing/file.jpg", "tok"))
	dir, ops := t.TempDir(), osCaseProbeOps
	var createdPath string
	var createdInfo os.FileInfo
	ops.openFile = func(n string, flag int, perm os.FileMode) (caseProbeFile, error) {
		f, err := osCaseProbeOps.openFile(n, flag, perm)
		if err == nil && flag&os.O_CREATE != 0 {
			createdPath = n
			createdInfo, _ = f.Stat()
		}
		return f, err
	}
	ops.stat = func(p string) (os.FileInfo, error) {
		fi, err := osCaseProbeOps.stat(p)
		if os.IsNotExist(err) && createdInfo != nil && p != createdPath && !strings.HasSuffix(p, probeCleanupScratchSuffix) {
			return createdInfo, nil
		}
		return fi, err
	}
	insensitive, err := probeNormalizationInsensitive(ops, dir)
	require.NoError(t, err)
	assert.True(t, insensitive)
}

func TestBackupQuarantine_CoverageEdges(t *testing.T) {
	boom := errors.New("injected")
	refuse := func(_, _, reason string) error { return errors.New(reason) }
	rep := func(b byte, n int) *bytes.Reader { return bytes.NewReader(bytes.Repeat([]byte{b}, n)) }
	t.Run("claim branches", func(t *testing.T) {
		base, bk := afero.NewMemMapFs(), "/d/poster.jpg.bak"
		tok1, tok2 := bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 16)
		prePath := bk + BackupQuarantineSuffix + strings.Repeat("11", 16)
		require.NoError(t, afero.WriteFile(base, prePath, nil, 0o600))
		q, info, err := ClaimBackupQuarantineName(base, bk, bytes.NewReader(append(tok1, tok2...)), "")
		require.NoError(t, err)
		require.NotNil(t, info)
		assert.NotEqual(t, prePath, q)
		_, _, err = ClaimBackupQuarantineName(&hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(string) (os.FileInfo, bool, error) { return nil, false, boom }}, bk, bytes.NewReader(tok1), "")
		require.ErrorIs(t, err, boom)
		for _, tc := range []struct {
			tok  byte
			open func(string, int, os.FileMode) (afero.File, error)
		}{
			{0x33, func(n string, fl int, m os.FileMode) (afero.File, error) {
				f, e := base.OpenFile(n, fl, m)
				if e != nil {
					return nil, e
				}
				return newStatFailFile(f, boom), nil
			}},
			{0x44, func(n string, fl int, m os.FileMode) (afero.File, error) {
				f, e := base.OpenFile(n, fl, m)
				if e != nil {
					return nil, e
				}
				return &hookFile{File: f, close: func() error { _ = f.Close(); return boom }}, nil
			}},
			{0x55, func(string, int, os.FileMode) (afero.File, error) { return nil, boom }},
		} {
			_, _, err = ClaimBackupQuarantineName(&hookLstaterFS{hookFS: hookFS{Fs: base, openFile: tc.open}}, bk, rep(tc.tok, 16), "")
			require.ErrorIs(t, err, boom)
		}
		_, _, err = ClaimBackupQuarantineName(&hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(string, int, os.FileMode) (afero.File, error) { return nil, os.ErrExist }}}, bk, rep(0x66, 16*(BackupQuarantineClaimTries+1)), "")
		require.Error(t, err)
	})
	t.Run("reservation still ours and release branches", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.Error(t, BackupQuarantineReservationStillOurs(base, "/d/missing", nil))
		ReleaseBackupQuarantineReservation(base, "/d/missing", nil, "")
		ReleaseBackupQuarantineReservation(&hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(string) (os.FileInfo, bool, error) { return nil, false, boom }}, "/d/q", nil, "")
		require.NoError(t, afero.WriteFile(base, "/d/q1", nil, 0o600))
		claim, err := base.Stat("/d/q1")
		require.NoError(t, err)
		for _, retErr := range []error{os.ErrNotExist, boom} {
			calls := 0
			h := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
				if calls++; calls == 2 {
					return nil, false, retErr
				}
				fi, serr := base.Stat(n)
				return fi, false, serr
			}}
			ReleaseBackupQuarantineReservation(h, "/d/q1", claim, "")
		}
		if runtime.GOOS != "windows" {
			osfs, dir := afero.NewOsFs(), t.TempDir()
			q, other := filepath.Join(dir, "q"), filepath.Join(dir, "other")
			require.NoError(t, os.WriteFile(q, nil, 0o600))
			cInfo, err := os.Lstat(q)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(other, nil, 0o600))
			require.NoError(t, os.Chtimes(other, cInfo.ModTime(), cInfo.ModTime()))
			require.NoError(t, os.Rename(other, q))
			require.ErrorIs(t, BackupQuarantineReservationStillOurs(osfs, q, cInfo), ErrPublishCollision)
		}
	})
	t.Run("move and quarantine hold branches", func(t *testing.T) {
		base, bk := afero.NewMemMapFs(), "/d/b.bak"
		require.NoError(t, afero.WriteFile(base, bk, []byte("payload"), 0o600))
		q, res, err := ClaimBackupQuarantineName(base, bk, nil, "")
		require.NoError(t, err)
		require.Error(t, MoveVerifiedBackupToQuarantine(base, bk, q, res, nil, bytes.NewReader(nil), ""))
		for _, tc := range []struct {
			useRes bool
			retErr error
			want   error
		}{{true, nil, ErrPublishCollision}, {false, boom, boom}} {
			q, res, err = ClaimBackupQuarantineName(base, bk, nil, "")
			require.NoError(t, err)
			seen := false
			h := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
				if fi, serr := base.Stat(n); n == q && !seen && os.IsNotExist(serr) {
					seen = true
					if tc.useRes {
						return res, false, tc.retErr
					}
					return nil, false, tc.retErr
				} else {
					return fi, false, serr
				}
			}}
			require.ErrorIs(t, MoveVerifiedBackupToQuarantine(h, bk, q, res, nil, nil, ""), tc.want)
		}
		q, res, err = ClaimBackupQuarantineName(base, bk, nil, "")
		require.NoError(t, err)
		f, err := base.Open(bk)
		require.NoError(t, err)
		origSep := PathBackslashesAreSeparators
		PathBackslashesAreSeparators = true
		t.Cleanup(func() { PathBackslashesAreSeparators = origSep })
		vacRemoves := 0
		hUnlinkErr := &hookLstaterFS{hookFS: hookFS{Fs: base, remove: func(n string) error {
			if strings.Contains(n, ".vac.") && func() bool { vacRemoves++; return vacRemoves >= 2 }() {
				return boom
			}
			return base.Remove(n)
		}}}
		require.NoError(t, MoveVerifiedBackupToQuarantine(hUnlinkErr, bk, q, res, f, nil, ""))
		PathBackslashesAreSeparators = origSep
		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{FS: base, Backup: "/d/missing.bak", Phase: "test", RandReader: bytes.NewReader(nil), Refuse: refuse})
		require.Error(t, err)
		require.NoError(t, afero.WriteFile(base, "/d/v.bak", []byte("ok"), 0o600))
		vInfo, err := base.Stat("/d/v.bak")
		require.NoError(t, err)
		vanishCalls := 0
		hVanishPost := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
			fi, serr := base.Stat(n)
			if serr == nil && strings.Contains(n, BackupQuarantineSuffix) && fi.Size() == 2 {
				vanishCalls++
				return nil, false, os.ErrNotExist
			}
			return fi, false, serr
		}}
		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{FS: hVanishPost, Backup: "/d/v.bak", Phase: "test", Verified: vInfo, Refuse: refuse})
		require.ErrorIs(t, err, ErrQuarantineVanished)
		assert.Equal(t, 1, vanishCalls)
		require.NoError(t, afero.WriteFile(base, "/d/d.bak", []byte("ok"), 0o600))
		dInfo, err := base.Stat("/d/d.bak")
		require.NoError(t, err)
		require.NoError(t, base.MkdirAll("/d/fake-dir", 0o755))
		dirInfo, err := base.Stat("/d/fake-dir")
		require.NoError(t, err)
		hNonReg := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
			fi, serr := base.Stat(n)
			if serr == nil && strings.Contains(n, BackupQuarantineSuffix) && fi.Size() == 2 {
				return dirInfo, false, nil
			}
			return fi, false, serr
		}}
		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{FS: hNonReg, Backup: "/d/d.bak", Phase: "test", Verified: dInfo, Refuse: refuse})
		require.Error(t, err)
		require.ErrorIs(t, (&BackupQuarantineHold{fs: base, backup: "/d/x.bak", quarantine: "/d/does-not-exist", moved: true}).RemoveVerified(), ErrQuarantineVanished)
		require.ErrorIs(t, (&BackupQuarantineHold{fs: &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(string) (os.FileInfo, bool, error) { return nil, false, boom }}, backup: "/d/x.bak", quarantine: "/d/q", moved: true}).RemoveVerified(), boom)
		if runtime.GOOS != "windows" {
			osfs, dir := afero.NewOsFs(), t.TempDir()
			qPath, other := filepath.Join(dir, "q"), filepath.Join(dir, "other")
			writeFileOS(t, qPath, "ab", 0o600)
			qInfo, err := os.Lstat(qPath)
			require.NoError(t, err)
			writeFileOS(t, other, "cd", 0o600)
			require.NoError(t, os.Chtimes(other, qInfo.ModTime(), qInfo.ModTime()))
			require.NoError(t, os.Rename(other, qPath))
			require.ErrorContains(t, (&BackupQuarantineHold{fs: osfs, backup: filepath.Join(dir, "b.bak"), quarantine: qPath, quar: qInfo, moved: true, refuse: refuse}).RemoveVerified(), "dev/inode mismatch")
		}
	})
}

func TestRestoreSourceRefusedErrorAndLstat(t *testing.T) {
	err := &RestoreSourceRefusedError{Backup: "/b", Reason: "symlink"}
	assert.ErrorIs(t, err, ErrRestoreSourceRefused)
	assert.Equal(t, "restore source /b refused: symlink", err.Error())
	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/f.txt", []byte("hi"), 0o644))
	for _, fs := range []afero.Fs{mem, &hookLstaterFS{hookFS: hookFS{Fs: mem}}, struct{ afero.Fs }{Fs: mem}} {
		info, lerr := LstatIfPossible(fs, "/f.txt")
		require.NoError(t, lerr)
		assert.Equal(t, int64(2), info.Size())
	}
	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }
	f, oerr := OpenRestoreSourceNoFollow(mem, "/f.txt", refuse)
	require.NoError(t, oerr)
	_ = f.Close()
}

func TestOpenVerifiedRegularFileBranches(t *testing.T) {
	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }
	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/ok.txt", []byte("payload"), 0o644))
	require.NoError(t, mem.MkdirAll("/dir", 0o755))
	lstatFS := func(fn func(string) (os.FileInfo, error)) afero.Fs {
		return &hookLstaterFS{hookFS: hookFS{Fs: mem}, lstat: func(n string) (os.FileInfo, bool, error) { i, e := fn(n); return i, true, e }}
	}
	calls := 0
	for _, tc := range []struct {
		name    string
		path    string
		fs      afero.Fs
		openFn  func(afero.Fs, string) (afero.File, error)
		recheck bool
		wantIs  error
		wantSub string
	}{
		{"missing file", "/missing", mem, nil, false, nil, "open backup"},
		{"nil file info refused", "/ok.txt", lstatFS(func(string) (os.FileInfo, error) { return nil, nil }), nil, false, ErrRestoreSourceRefused, ""},
		{"symlink refused", "/ok.txt", lstatFS(func(string) (os.FileInfo, error) { return stubFileInfo{mode: os.ModeSymlink}, nil }), nil, false, ErrRestoreSourceRefused, "backup is a symlink"},
		{"non-regular refused", "/dir", mem, nil, false, ErrRestoreSourceRefused, ""},
		{"open error with symlink recheck", "/ok.txt", lstatFS(func(string) (os.FileInfo, error) {
			if calls++; calls == 1 {
				return stubFileInfo{mode: 0o644}, nil
			}
			return stubFileInfo{mode: os.ModeSymlink}, nil
		}), func(afero.Fs, string) (afero.File, error) { return nil, errors.New("eloop") }, true, ErrRestoreSourceRefused, "became a symlink"},
		{"open error plain", "/ok.txt", mem, func(afero.Fs, string) (afero.File, error) { return nil, errors.New("denied") }, false, nil, "denied"},
		{"opened stat error", "/ok.txt", mem, func(f afero.Fs, p string) (afero.File, error) {
			r, e := f.Open(p)
			return newStatFailFile(r, errors.New("fstat boom")), e
		}, false, nil, "fstat boom"},
		{"opened non-regular refused", "/ok.txt", mem, func(f afero.Fs, p string) (afero.File, error) {
			r, e := f.Open(p)
			return &hookFile{File: r, stat: func() (os.FileInfo, error) { return stubFileInfo{mode: os.ModeDir}, nil }}, e
		}, false, ErrRestoreSourceRefused, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := OpenVerifiedRegularFileSpec{
				FS: tc.fs, Path: tc.path, OpenFn: func(f afero.Fs, q string) (afero.File, error) { return f.Open(q) },
				KindLabel: "backup", OpenErrPrefix: "open backup", StatErrPrefix: "stat backup", Refuse: refuse, RecheckSymlinkOnErr: tc.recheck,
			}
			if tc.openFn != nil {
				spec.OpenFn = tc.openFn
			}
			_, _, _, err := OpenVerifiedRegularFile(spec)
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			}
			if tc.wantSub != "" {
				require.ErrorContains(t, err, tc.wantSub)
			}
		})
	}
	f, s, o, err := OpenVerifiedRegularFile(OpenVerifiedRegularFileSpec{
		FS: mem, Path: "/ok.txt", OpenFn: func(f afero.Fs, q string) (afero.File, error) { return f.Open(q) },
		KindLabel: "backup", OpenErrPrefix: "open backup", StatErrPrefix: "stat backup", Refuse: refuse,
	})
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	assert.Equal(t, int64(7), s.Size())
	assert.Equal(t, int64(7), o.Size())
}

func TestStreamVerifiedStagedBranches(t *testing.T) {
	var seq atomic.Uint64
	nextOrd := func() uint64 { return seq.Add(1) }
	labels := StagedStreamErrorLabels{StageOpen: "stage open", Copy: "stage copy", Identity: "stage identity", Times: "stage times", Close: "stage close", Swap: "stage swap", LogPrefix: "test: "}
	t.Run("buffered sha256 success with metadata", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		payload := []byte("verified restore bytes")
		wantSum := sha256.Sum256(payload)
		wantHex, owned := hex.EncodeToString(wantSum[:]), false
		_, gotSum, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS: mem, Src: bytes.NewReader(payload), Dest: "/out/target.jpg", Suffix: ".rstr", Mode: 0o644,
			NextOrdinal: nextOrd, BufferSize: 1024, ComputeSHA256: true,
			VerifySHA256:       func(h string) error { assert.Equal(t, wantHex, h); return nil },
			ApplyMetadataFrom:  stubFileInfo{mode: 0o644, modTime: time.Now()},
			RestoreOwnershipFn: func(afero.Fs, afero.File, os.FileInfo) { owned = true },
			Publish:            ReplaceFile, Labels: labels,
		})
		require.NoError(t, err)
		assert.Equal(t, wantSum, gotSum)
		assert.True(t, owned)
		assert.Equal(t, payload, mustReadBytes(t, mem, "/out/target.jpg"))
	})
	t.Run("unbuffered copy and sha mismatch", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS: mem, Src: bytes.NewReader([]byte("abc")), Dest: "/out/target.jpg", Suffix: ".rstr", Mode: 0o644,
			NextOrdinal: nextOrd, ComputeSHA256: true, VerifySHA256: func(string) error { return ErrTakeAsideForeign },
			Publish: ReplaceFile, Labels: labels,
		})
		require.ErrorIs(t, err, ErrTakeAsideForeign)
	})
	t.Run("copy read error", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS: mem, Src: errReader{err: errors.New("read fail")}, Dest: "/out/target.jpg", Suffix: ".rstr", Mode: 0o644,
			NextOrdinal: nextOrd, Publish: ReplaceFile, Labels: labels,
		})
		require.ErrorContains(t, err, "stage copy")
	})
	t.Run("stage open error on readonly fs", func(t *testing.T) {
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS: afero.NewReadOnlyFs(afero.NewMemMapFs()), Src: bytes.NewReader([]byte("x")), Dest: "/out/target.jpg", Suffix: ".rstr", Mode: 0o644,
			NextOrdinal: nextOrd, Publish: ReplaceFile, Labels: labels,
		})
		require.ErrorContains(t, err, "stage open")
	})
	t.Run("publish error branches", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			pubInfo    os.FileInfo
			pubErr     error
			acceptComp bool
			wantErrSub string
			wantNoErr  bool
		}{
			{"verify", nil, ErrPublishStagedVerify, false, "stage identity", false},
			{"times", nil, &StagingTimesError{Err: errors.New("utime")}, false, "stage times", false},
			{"close", nil, ErrPublishStagedClose, false, "stage close", false},
			{"completed with info", stubFileInfo{size: 3}, ErrPublishCompleted, true, "", true},
			{"completed without info", nil, ErrPublishCompleted, true, "stage swap", false},
			{"plain publish error", nil, errors.New("rename fail"), false, "stage swap", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mem := afero.NewMemMapFs()
				require.NoError(t, mem.MkdirAll("/out", 0o755))
				pub, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
					FS: mem, Src: bytes.NewReader([]byte("xyz")), Dest: "/out/target.jpg", Suffix: ".rstr", Mode: 0o644,
					NextOrdinal: nextOrd, AcceptCompletedWithInfo: tc.acceptComp,
					PublishBoundInfoFn: func(sp StagedPublish) (os.FileInfo, error) { _ = sp.Handle.Close(); return tc.pubInfo, tc.pubErr },
					Labels:             labels,
				})
				if tc.wantNoErr {
					require.NoError(t, err)
					require.NotNil(t, pub)
				} else {
					require.ErrorContains(t, err, tc.wantErrSub)
				}
			})
		}
	})
}

func TestOpenVerifiedRegularFile_OsFsSymlinkAndDevIno(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	writeFileOS(t, a, "a", 0o644)
	writeFileOS(t, b, "b", 0o644)
	osfs := afero.NewOsFs()
	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }
	f, _, _, err := OpenVerifiedRegularFile(OpenVerifiedRegularFileSpec{
		FS: osfs, Path: a, OpenFn: func(f afero.Fs, _ string) (afero.File, error) { return f.Open(b) },
		KindLabel: "backup", OpenErrPrefix: "open backup", StatErrPrefix: "stat backup", Refuse: refuse,
	})
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	if _, _, ok := StatIdentity(stubOSStat(t, a)); ok {
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		assert.Contains(t, err.Error(), "differs from the Lstat object")
	}
	_, oerr := OpenRestoreSourceNoFollow(&hookFS{Fs: osfs, openFile: func(string, int, os.FileMode) (afero.File, error) { return nil, ErrOpenNoFollowSymlink }}, a, refuse)
	require.ErrorIs(t, oerr, ErrRestoreSourceRefused)
}
