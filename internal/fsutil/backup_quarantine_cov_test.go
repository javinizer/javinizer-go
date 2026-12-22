package fsutil

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingFile struct {
	afero.File
	statErr  error
	closeErr error
}

func (f *failingFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.File.Stat()
}

func (f *failingFile) Close() error {
	if f.closeErr != nil {
		_ = f.File.Close()
		return f.closeErr
	}
	return f.File.Close()
}

type quarantineHookFS struct {
	afero.Fs
	lstatFn    func(name string) (os.FileInfo, bool, error)
	openFileFn func(name string, flag int, perm os.FileMode) (afero.File, error)
	removeFn   func(name string) error
}

func (h *quarantineHookFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if h.lstatFn != nil {
		return h.lstatFn(name)
	}
	if lst, ok := h.Fs.(afero.Lstater); ok {
		return lst.LstatIfPossible(name)
	}
	fi, err := h.Fs.Stat(name)
	return fi, false, err
}

func (h *quarantineHookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if h.openFileFn != nil {
		return h.openFileFn(name, flag, perm)
	}
	return h.Fs.OpenFile(name, flag, perm)
}

func (h *quarantineHookFS) Remove(name string) error {
	if h.removeFn != nil {
		return h.removeFn(name)
	}
	return h.Fs.Remove(name)
}

func TestKeyedLockAndReplacementBusy_CoverageEdges(t *testing.T) {
	assert.Equal(t, "/tmp/\u00e9", destKeyPosture{caseSensitive: true, normInsensitive: true}.key("/tmp/e\u0301"))

	fs := afero.NewMemMapFs()
	assert.False(t, ReplacementBusyMarkerIsOurs(fs, "/missing/file.jpg", "tok"))

	dir := t.TempDir()
	ops := osCaseProbeOps
	var createdPath string
	var createdInfo os.FileInfo
	ops.openFile = func(name string, flag int, perm os.FileMode) (caseProbeFile, error) {
		f, err := osCaseProbeOps.openFile(name, flag, perm)
		if err == nil && flag&os.O_CREATE != 0 {
			createdPath = name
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

	t.Run("claim branches", func(t *testing.T) {
		base := afero.NewMemMapFs()
		backup := "/d/poster.jpg.bak"
		tok1 := bytes.Repeat([]byte{0x11}, 16)
		tok2 := bytes.Repeat([]byte{0x22}, 16)
		prePath := backup + BackupQuarantineSuffix + strings.Repeat("11", 16)
		require.NoError(t, afero.WriteFile(base, prePath, nil, 0o600))

		q, info, err := ClaimBackupQuarantineName(base, backup, bytes.NewReader(append(tok1, tok2...)), "")
		require.NoError(t, err)
		require.NotNil(t, info)
		assert.NotEqual(t, prePath, q)

		h1 := &quarantineHookFS{Fs: base, lstatFn: func(string) (os.FileInfo, bool, error) { return nil, false, boom }}
		_, _, err = ClaimBackupQuarantineName(h1, backup, bytes.NewReader(tok1), "")
		require.ErrorIs(t, err, boom)

		h2 := &quarantineHookFS{
			Fs: base,
			openFileFn: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				return &failingFile{File: f, statErr: boom}, nil
			},
		}
		_, _, err = ClaimBackupQuarantineName(h2, backup, bytes.NewReader(bytes.Repeat([]byte{0x33}, 16)), "")
		require.ErrorIs(t, err, boom)

		h3 := &quarantineHookFS{
			Fs: base,
			openFileFn: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				return &failingFile{File: f, closeErr: boom}, nil
			},
		}
		_, _, err = ClaimBackupQuarantineName(h3, backup, bytes.NewReader(bytes.Repeat([]byte{0x44}, 16)), "")
		require.ErrorIs(t, err, boom)

		h4 := &quarantineHookFS{
			Fs:         base,
			openFileFn: func(string, int, os.FileMode) (afero.File, error) { return nil, boom },
		}
		_, _, err = ClaimBackupQuarantineName(h4, backup, bytes.NewReader(bytes.Repeat([]byte{0x55}, 16)), "")
		require.ErrorIs(t, err, boom)

		h5 := &quarantineHookFS{
			Fs:         base,
			openFileFn: func(string, int, os.FileMode) (afero.File, error) { return nil, os.ErrExist },
		}
		_, _, err = ClaimBackupQuarantineName(h5, backup, bytes.NewReader(bytes.Repeat([]byte{0x66}, 16*(BackupQuarantineClaimTries+1))), "")
		require.Error(t, err)
	})

	t.Run("reservation still ours and release branches", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.Error(t, BackupQuarantineReservationStillOurs(base, "/d/missing", nil))

		ReleaseBackupQuarantineReservation(base, "/d/missing", nil, "")
		hErr := &quarantineHookFS{Fs: base, lstatFn: func(string) (os.FileInfo, bool, error) { return nil, false, boom }}
		ReleaseBackupQuarantineReservation(hErr, "/d/q", nil, "")

		require.NoError(t, afero.WriteFile(base, "/d/q1", nil, 0o600))
		claim, err := base.Stat("/d/q1")
		require.NoError(t, err)

		calls := 0
		hVanish := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				calls++
				if calls == 2 {
					return nil, false, os.ErrNotExist
				}
				fi, err := base.Stat(name)
				return fi, false, err
			},
		}
		ReleaseBackupQuarantineReservation(hVanish, "/d/q1", claim, "")

		calls = 0
		hSecondErr := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				calls++
				if calls == 2 {
					return nil, false, boom
				}
				fi, err := base.Stat(name)
				return fi, false, err
			},
		}
		ReleaseBackupQuarantineReservation(hSecondErr, "/d/q1", claim, "")

		if runtime.GOOS != "windows" {
			osfs := afero.NewOsFs()
			dir := t.TempDir()
			q := filepath.Join(dir, "q")
			other := filepath.Join(dir, "other")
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
		base := afero.NewMemMapFs()
		backup := "/d/b.bak"
		require.NoError(t, afero.WriteFile(base, backup, []byte("payload"), 0o600))
		q, res, err := ClaimBackupQuarantineName(base, backup, nil, "")
		require.NoError(t, err)

		err = MoveVerifiedBackupToQuarantine(base, backup, q, res, nil, bytes.NewReader(nil), "")
		require.Error(t, err)

		q, res, err = ClaimBackupQuarantineName(base, backup, nil, "")
		require.NoError(t, err)
		reoccSeen := false
		hReocc := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				if name == q && !reoccSeen {
					fi, serr := base.Stat(name)
					if os.IsNotExist(serr) {
						reoccSeen = true
						return res, false, nil
					}
					return fi, false, serr
				}
				fi, serr := base.Stat(name)
				return fi, false, serr
			},
		}
		require.ErrorIs(t, MoveVerifiedBackupToQuarantine(hReocc, backup, q, res, nil, nil, ""), ErrPublishCollision)

		q, res, err = ClaimBackupQuarantineName(base, backup, nil, "")
		require.NoError(t, err)
		indetSeen := false
		hIndet := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				if name == q && !indetSeen {
					fi, serr := base.Stat(name)
					if os.IsNotExist(serr) {
						indetSeen = true
						return nil, false, boom
					}
					return fi, false, serr
				}
				fi, serr := base.Stat(name)
				return fi, false, serr
			},
		}
		require.ErrorIs(t, MoveVerifiedBackupToQuarantine(hIndet, backup, q, res, nil, nil, ""), boom)

		q, res, err = ClaimBackupQuarantineName(base, backup, nil, "")
		require.NoError(t, err)
		f, err := base.Open(backup)
		require.NoError(t, err)
		origSep := PathBackslashesAreSeparators
		PathBackslashesAreSeparators = true
		t.Cleanup(func() { PathBackslashesAreSeparators = origSep })
		vacRemoves := 0
		hUnlinkErr := &quarantineHookFS{
			Fs: base,
			removeFn: func(name string) error {
				if strings.Contains(name, ".vac.") {
					vacRemoves++
					if vacRemoves >= 2 {
						return boom
					}
				}
				return base.Remove(name)
			},
		}
		require.NoError(t, MoveVerifiedBackupToQuarantine(hUnlinkErr, backup, q, res, f, nil, ""))
		PathBackslashesAreSeparators = origSep

		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{
			FS:         base,
			Backup:     "/d/missing.bak",
			Phase:      "test",
			RandReader: bytes.NewReader(nil),
			Refuse:     func(_, _, reason string) error { return errors.New(reason) },
		})
		require.Error(t, err)

		require.NoError(t, afero.WriteFile(base, "/d/v.bak", []byte("ok"), 0o600))
		vInfo, err := base.Stat("/d/v.bak")
		require.NoError(t, err)
		vanishCalls := 0
		hVanishPost := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				if strings.Contains(name, BackupQuarantineSuffix) {
					fi, serr := base.Stat(name)
					if serr == nil && fi.Size() == int64(len("ok")) {
						vanishCalls++
						return nil, false, os.ErrNotExist
					}
					return fi, false, serr
				}
				fi, serr := base.Stat(name)
				return fi, false, serr
			},
		}
		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{
			FS:       hVanishPost,
			Backup:   "/d/v.bak",
			Phase:    "test",
			Verified: vInfo,
			Refuse:   func(_, _, reason string) error { return errors.New(reason) },
		})
		require.ErrorIs(t, err, ErrQuarantineVanished)
		assert.Equal(t, 1, vanishCalls)

		require.NoError(t, afero.WriteFile(base, "/d/d.bak", []byte("ok"), 0o600))
		dInfo, err := base.Stat("/d/d.bak")
		require.NoError(t, err)
		require.NoError(t, base.MkdirAll("/d/fake-dir", 0o755))
		dirInfo, err := base.Stat("/d/fake-dir")
		require.NoError(t, err)
		hNonReg := &quarantineHookFS{
			Fs: base,
			lstatFn: func(name string) (os.FileInfo, bool, error) {
				fi, serr := base.Stat(name)
				if serr == nil && strings.Contains(name, BackupQuarantineSuffix) && fi.Size() == int64(len("ok")) {
					return dirInfo, false, nil
				}
				return fi, false, serr
			},
		}
		_, err = QuarantineVerifiedBackup(BackupQuarantineSpec{
			FS:       hNonReg,
			Backup:   "/d/d.bak",
			Phase:    "test",
			Verified: dInfo,
			Refuse:   func(_, _, reason string) error { return errors.New(reason) },
		})
		require.Error(t, err)

		holdVanish := &BackupQuarantineHold{fs: base, backup: "/d/x.bak", quarantine: "/d/does-not-exist", moved: true}
		require.ErrorIs(t, holdVanish.RemoveVerified(), ErrQuarantineVanished)

		holdLstatErr := &BackupQuarantineHold{
			fs:         &quarantineHookFS{Fs: base, lstatFn: func(string) (os.FileInfo, bool, error) { return nil, false, boom }},
			backup:     "/d/x.bak",
			quarantine: "/d/q",
			moved:      true,
		}
		require.ErrorIs(t, holdLstatErr.RemoveVerified(), boom)

		if runtime.GOOS != "windows" {
			osfs := afero.NewOsFs()
			dir := t.TempDir()
			qPath := filepath.Join(dir, "q")
			other := filepath.Join(dir, "other")
			require.NoError(t, os.WriteFile(qPath, []byte("ab"), 0o600))
			qInfo, err := os.Lstat(qPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(other, []byte("cd"), 0o600))
			require.NoError(t, os.Chtimes(other, qInfo.ModTime(), qInfo.ModTime()))
			require.NoError(t, os.Rename(other, qPath))
			holdDev := &BackupQuarantineHold{
				fs:         osfs,
				backup:     filepath.Join(dir, "b.bak"),
				quarantine: qPath,
				quar:       qInfo,
				moved:      true,
				refuse:     func(_, _, reason string) error { return errors.New(reason) },
			}
			err = holdDev.RemoveVerified()
			require.Error(t, err)
			require.Contains(t, err.Error(), "dev/inode mismatch")
		}
	})
}

var _ io.Reader = (*bytes.Reader)(nil)
