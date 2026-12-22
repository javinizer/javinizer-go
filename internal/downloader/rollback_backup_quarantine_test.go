package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestRollbackBackupQuarantineCovW34_ReopenFailureKeepsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	backup := "/w34dl-ro/poster.jpg.dlbak.0123456789abcdef"
	w32RollbackBackup(t, base, backup, "old bytes")
	openErr := errors.New("w34 backup reopen wedged")
	fs := &w32RollbackQuarFs{Fs: base, openFn: func(name string) (afero.File, bool, error) {
		if filepath.Clean(name) == filepath.Clean(backup) {
			return nil, true, openErr
		}
		return nil, false, nil
	}}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w34 leg")
	require.Nil(t, hold)
	require.ErrorIs(t, err, openErr)
	require.Equal(t, "old bytes", string(mustReadDownloaderW7(t, base, backup)))
	require.Empty(t, w32RollbackQuarNames(t, base, "/w34dl-ro"))
}

func TestRollbackBackupQuarantineCovW34_OpenedStatFailureKeepsBackup(t *testing.T) {
	base := afero.NewMemMapFs()
	backup := "/w34dl-sf/poster.jpg.dlbak.0123456789abcdef"
	w32RollbackBackup(t, base, backup, "old bytes")
	statErr := errors.New("w34 opened handle stat wedged")
	fs := &w32RollbackQuarFs{Fs: base, openFn: func(name string) (afero.File, bool, error) {
		if filepath.Clean(name) == filepath.Clean(backup) {
			real, oerr := base.OpenFile(name, os.O_RDONLY, 0)
			if oerr != nil {
				return nil, true, oerr
			}
			return &hookFile{
				File: real,
				stat: func() (os.FileInfo, error) { return nil, statErr },
			}, true, nil
		}
		return nil, false, nil
	}}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w34 leg")
	require.Nil(t, hold)
	require.ErrorIs(t, err, statErr)
	require.Equal(t, "old bytes", string(mustReadDownloaderW7(t, base, backup)))
	require.Empty(t, w32RollbackQuarNames(t, base, "/w34dl-sf"))
}

func TestRollbackBackupQuarantineCovW34_OpenedShapelessRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	backup := "/w34dl-ns/poster.jpg.dlbak.0123456789abcdef"
	w32RollbackBackup(t, base, backup, "old bytes")
	fs := &w32RollbackQuarFs{Fs: base, openFn: func(name string) (afero.File, bool, error) {
		if filepath.Clean(name) == filepath.Clean(backup) {
			real, oerr := base.OpenFile(name, os.O_RDONLY, 0)
			if oerr != nil {
				return nil, true, oerr
			}
			return &hookFile{
				File: real,
				stat: func() (os.FileInfo, error) { return nil, nil },
			}, true, nil
		}
		return nil, false, nil
	}}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w34 leg")
	require.Nil(t, hold)
	require.ErrorContains(t, err, "opened object is not the regular file Lstat verified")
	require.Equal(t, "old bytes", string(mustReadDownloaderW7(t, base, backup)))
	require.Empty(t, w32RollbackQuarNames(t, base, "/w34dl-ns"))
}

func TestRollbackBackupQuarantineCovW34_OpenedIdentityMismatchRefuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inode identity assertions are POSIX-shaped; the virtual legs cover the posture")
	}
	osfs := afero.NewOsFs()
	dir := t.TempDir()
	backup := filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef")
	other := filepath.Join(dir, "foreign.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old bytes"), 0o644))
	require.NoError(t, os.WriteFile(other, []byte("foreign bytes"), 0o644))
	fs := &w32RollbackQuarFs{Fs: osfs, openFn: func(name string) (afero.File, bool, error) {
		if filepath.Clean(name) == filepath.Clean(backup) {
			f, oerr := os.Open(other)
			return f, true, oerr
		}
		return nil, false, nil
	}}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w34 leg")
	require.Nil(t, hold)
	require.ErrorContains(t, err, "opened object differs from the Lstat object")
	require.Equal(t, "old bytes", string(mustReadDownloaderW7(t, osfs, backup)))
	require.Empty(t, w32RollbackQuarNames(t, osfs, dir))
}

const (
	rollbackQuarantineSuffix = fsutil.BackupQuarantineSuffix
	restoreSourceNoFollow    = fsutil.OpenNoFollowFlag
)

func newW30ReservationSwapFs(base afero.Fs, swap func(name string)) (*hookFS, *bool) {
	fired := false
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err == nil && swap != nil && !fired && flag&os.O_EXCL != 0 && strings.Contains(name, rollbackQuarantineSuffix) {
				fired = true
				return &hookFile{
					File: file,
					close: func() error {
						cerr := file.Close()
						if cerr == nil {
							swap(name)
						}
						return cerr
					},
				}, nil
			}
			return file, err
		},
	}, &fired
}

func TestRollbackBackupQuarantineW30_ForeignReservationSwapRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w30s/poster.jpg.dlbak.abcd"
	w32RollbackBackup(t, base, backup, "old")
	fs, fired := newW30ReservationSwapFs(base, func(name string) {
		require.NoError(t, base.Remove(name))
		require.NoError(t, afero.WriteFile(base, name, []byte("foreign reservation occupant"), 0o600))
	})

	err := quarantineAndRemoveVerifiedRollbackBackup(fs, backup, nil, "w30 unit")
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a reservation proven foreign is the typed collision class")
	require.Contains(t, err.Error(), "no longer names the claimed empty placeholder")
	require.True(t, *fired)
	require.Equal(t, "old", string(readW31(t, base, backup)),
		"the journaled backup never moved — the refusal pre-empts the rename")
	names := w32RollbackQuarNames(t, base, "/w30s")
	require.Len(t, names, 1, "the foreign occupant keeps the .dlq. name byte-intact")
	require.Equal(t, "foreign reservation occupant", string(readW31(t, base, "/w30s/"+names[0])))
}

type w30MarkFailLedger struct {
	*w25ConfirmRollbackLedger
	markErr error
}

func (l *w30MarkFailLedger) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	return l.markErr
}

func TestInstallOverwritingW30_MoveBackFailureMarkFailureLogsBothCauses(t *testing.T) {
	logs := w16CaptureLogging(t)
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	staged, dest := w25InstallFixture(t, fs, old)

	markErr := errors.New("w30 marker store wedged")
	recorder := &w30MarkFailLedger{
		w25ConfirmRollbackLedger: &w25ConfirmRollbackLedger{
			armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w30 confirmation failed"),
		},
		markErr: markErr,
	}
	calls := 0
	w31StubRestoredDestRecheck(t, func(fsys afero.Fs, _ string, _ installedDestIdentity) bool {
		calls++
		if calls == 2 {
			require.NoError(t, afero.WriteFile(fsys, recorder.get()[0].backupPath, []byte("foreign claimant"), 0o644))
		}
		return calls == 1
	})

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w30-moveback-markfail", recorder: recorder,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "verified move-back failed")

	require.Len(t, recorder.get(), 1, "without a durable marker the entry keeps its armed posture")
	require.Empty(t, recorder.getPendings())
	require.Zero(t, recorder.releaseCalls)
	require.Contains(t, logs.String(), "rearm-refused restore-pending marking failed",
		"the both-cause warn names the marker outage")
	require.Contains(t, logs.String(), markErr.Error(), "the warn carries the marker failure")
	require.Len(t, w32RollbackQuarNames(t, fs, filepath.Dir(dest)), 1,
		"the restored bytes stay recoverable at the quarantine name")
}

func TestInstallOverwritingW30_UnlinkFailureWithRefusedMoveBackMarksRearmRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	claimant := []byte("foreign claimant at the journaled name")
	unlinkErr := errors.New("w30 quarantine unlink wedged")
	fs := &hookFS{
		Fs: base,
		remove: func(name string) error {
			if strings.Contains(name, rollbackQuarantineSuffix) {
				if info, serr := base.Stat(name); serr == nil && info.Size() > 0 {
					backup := strings.SplitN(name, rollbackQuarantineSuffix, 2)[0]
					_ = afero.WriteFile(base, backup, claimant, 0o644)
					return unlinkErr
				}
			}
			return base.Remove(name)
		},
	}
	old := []byte("old bytes on disk")
	staged, dest := w25InstallFixture(t, fs, old)

	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w30 confirmation failed"),
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w30-unlink-moveback", recorder: recorder,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, errRollbackQuarantineRestoreFailed,
		"the joined move-back classification surfaces through the pipeline error")
	require.Contains(t, err.Error(), "backup cleanup failed")
	require.Contains(t, err.Error(), "rearm-refused")

	records := recorder.get()
	require.Len(t, records, 1, "the journal entry was NOT released")
	require.Zero(t, recorder.releaseCalls)
	pendings := recorder.getPendings()
	require.Len(t, pendings, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, pendings[0].kind)
	require.Equal(t, claimant, readW31(t, base, records[0].backupPath),
		"the claimant keeps the journaled name byte-intact")
	require.Equal(t, old, readW31(t, base, dest), "the restored destination is untouched")
	quar := w32RollbackQuarNames(t, base, filepath.Dir(dest))
	require.Len(t, quar, 1, "the restored bytes stay recoverable at the quarantine name")
	require.Equal(t, old, readW31(t, base, filepath.Join(filepath.Dir(dest), quar[0])))
}

type w32RollbackQuarFs struct {
	afero.Fs
	armed    bool
	quarName string
	lookups  int
	lstat    func(call int, name string) (os.FileInfo, error)
	removeFn func(name string) error
	openFn   func(name string) (afero.File, bool, error)
}

func (f *w32RollbackQuarFs) Rename(oldname, newname string) error {
	err := f.Fs.Rename(oldname, newname)
	if err == nil && strings.Contains(newname, rollbackQuarantineSuffix) && !strings.Contains(oldname, rollbackQuarantineSuffix) {
		f.armed = true
		f.quarName = newname
	}
	return err
}

func (f *w32RollbackQuarFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.armed && name == f.quarName {
		f.lookups++
		if f.lstat != nil {
			info, err := f.lstat(f.lookups, name)
			return info, false, err
		}
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func (f *w32RollbackQuarFs) Remove(name string) error {
	if f.armed && f.removeFn != nil && strings.Contains(name, rollbackQuarantineSuffix) {
		if info, err := f.Fs.Stat(name); err == nil && info.Size() > 0 {
			return f.removeFn(name)
		}
	}
	return f.Fs.Remove(name)
}

func (f *w32RollbackQuarFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.openFn != nil {
		if file, handled, err := f.openFn(name); handled {
			return file, err
		}
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func w32RollbackBackup(t *testing.T, fs afero.Fs, backup, content string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(backup), 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte(content), 0o644))
}

func w32RollbackQuarNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), rollbackQuarantineSuffix) {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestRollbackBackupQuarantineW32_LifecycleClaimMoveReverify(t *testing.T) {
	const backup = "/w32dl/poster.jpg.dlbak.abcd"

	t.Run("absent-at-gate hold is an inert success", func(t *testing.T) {
		base := afero.NewMemMapFs()
		hold, err := quarantineRollbackBackupForRemoval(base, "/w32dl/never", nil, "w32 unit")
		require.NoError(t, err)
		require.NoError(t, hold.RemoveVerified())
		hold.Restore()
	})

	t.Run("open vanished under the gate is an inert success", func(t *testing.T) {
		base := afero.NewMemMapFs()
		w32RollbackBackup(t, base, backup, "old")
		fs := &w32RollbackQuarFs{Fs: base}
		fs.openFn = func(name string) (afero.File, bool, error) {
			if name == backup {
				return nil, true, os.ErrNotExist
			}
			return nil, false, nil
		}
		hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w32 unit")
		require.NoError(t, err)
		require.NoError(t, hold.RemoveVerified())
		hold.Restore()
	})

}

func quarantineAndRemoveVerifiedRollbackBackup(fs afero.Fs, backup string, copiedFrom os.FileInfo, phase string) error {
	hold, err := quarantineRollbackBackupForRemoval(fs, backup, copiedFrom, phase)
	if err != nil {
		return err
	}
	return hold.RemoveVerified()
}

func TestInstallOverwritingW32_ConfirmRollbackPostQuarantineDivergenceRestoresBackup(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	staged, dest := w25InstallFixture(t, fs, old)

	calls := 0
	w31StubRestoredDestRecheck(t, func(fsys afero.Fs, target string, id installedDestIdentity) bool {
		calls++
		return calls == 1
	})

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w32 confirmation failed"),
	}

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w32-post-quarantine-divergence", recorder: recorder,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "diverged after the backup was quarantined")
	require.False(t, skipped)
	require.True(t, replaced)
	require.Equal(t, 2, calls)

	records := recorder.get()
	require.Len(t, records, 1, "the journal entry is still armed")
	require.Equal(t, old, readW31(t, fs, records[0].backupPath),
		"the verified object moved back onto the journaled name")
	require.Equal(t, old, readW31(t, fs, dest), "the restored destination is untouched")
	require.Zero(t, recorder.releaseCalls)
	require.Empty(t, recorder.getPendings(), "the armed entry arbitates recovery, not a pending marker")
	requireNoDownloaderBackupW32Quar(t, fs, filepath.Dir(dest))
}

func requireNoDownloaderBackupW32Quar(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	require.Empty(t, w32RollbackQuarNames(t, fs, dir), "no quarantine debris remains")
}

type w42RollbackHandoffFs struct {
	afero.Fs
	taken          bool
	quar           string
	takenName      string
	claims         int
	onTakeBefore   func(oldname, newname string)
	onTakeAfter    func(oldname, newname string)
	proofScript    func() (os.FileInfo, error)
	afterProof     func()
	beforeLookup2  func()
	publishErr     error
	onPublishAfter func()
	lookups        int
}

func (f *w42RollbackHandoffFs) realLstat(name string) (os.FileInfo, bool, error) {
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func (f *w42RollbackHandoffFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&os.O_EXCL != 0 && strings.Contains(name, rollbackQuarantineSuffix) && !strings.Contains(name, ".vac.") {
		f.claims++
		switch f.claims {
		case 1:
			f.quar = name
		case 2:
			f.takenName = name
		}
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w42RollbackHandoffFs) Rename(oldname, newname string) error {
	switch {
	case oldname == f.quar && newname == f.takenName && !f.taken:
		if f.onTakeBefore != nil {
			f.onTakeBefore(oldname, newname)
		}
		err := f.Fs.Rename(oldname, newname)
		if err == nil {
			f.taken = true
			if f.onTakeAfter != nil {
				f.onTakeAfter(oldname, newname)
			}
		}
		return err
	case newname == f.quar && !strings.Contains(oldname, rollbackQuarantineSuffix):
		if f.publishErr != nil {
			return f.publishErr
		}
		err := f.Fs.Rename(oldname, newname)
		if err == nil && f.onPublishAfter != nil {
			f.onPublishAfter()
		}
		return err
	default:
		return f.Fs.Rename(oldname, newname)
	}
}

func (f *w42RollbackHandoffFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.taken && name == f.quar {
		f.lookups++
		switch f.lookups {
		case 1:
			if f.proofScript != nil {
				info, err := f.proofScript()
				return info, false, err
			}
			info, b, err := f.realLstat(name)
			if f.afterProof != nil {
				f.afterProof()
			}
			return info, b, err
		case 2:
			if f.beforeLookup2 != nil {
				f.beforeLookup2()
			}
		}
	}
	return f.realLstat(name)
}

func TestRollbackBackupQuarantineW42_PlantAtReservationBetweenVerifyAndMoveRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42dh/poster.jpg.dlbak.abcd"
	w32RollbackBackup(t, base, backup, "old")
	plant := []byte("foreign plant swapped onto the reservation")
	fs := &w42RollbackHandoffFs{Fs: base}
	fs.onTakeBefore = func(oldname, _ string) {
		require.NoError(t, base.Remove(oldname))
		require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
	}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w42 unit")
	require.Nil(t, hold)
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a plant at the reservation name is the typed collision class")
	require.Contains(t, err.Error(), "not the claimed reservation placeholder")
	require.Contains(t, err.Error(), "take-aside of the quarantine reservation")
	require.True(t, fs.taken, "the take-aside rename ran over the plant")
	require.Equal(t, "old", string(readW31(t, base, backup)),
		"the journaled backup never moved — src and entry are unchanged")
	names := w32RollbackQuarNames(t, base, "/w42dh")
	require.Len(t, names, 1,
		"no stale taken names remain — the plant keeps the reservation name byte-intact")
	require.Equal(t, plant, mustReadDownloaderW7(t, base, "/w42dh/"+names[0]),
		"the foreign plant survives: where the pre-wave-42 ReplaceFile destroyed it, the wave-42 handoff preserves it")
	require.Equal(t, fs.quar, "/w42dh/"+names[0])
}

func TestRollbackBackupQuarantineW42_ReoccupiedAfterTakePreservesPlant(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42dr/poster.jpg.dlbak.abcd"
	w32RollbackBackup(t, base, backup, "old")
	plant := []byte("racer reclaimed the freed reservation name")
	fs := &w42RollbackHandoffFs{Fs: base}
	fs.onTakeAfter = func(oldname, _ string) {
		require.NoError(t, afero.WriteFile(base, oldname, plant, 0o600))
	}

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w42 unit")
	require.Nil(t, hold)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the re-occupancy is the typed collision class")
	require.ErrorIs(t, err, fsutil.ErrTakeAsideRestoreFailed,
		"the no-replace restore refused to clobber the racer's claimant")
	require.Contains(t, err.Error(), "re-occupied between the take-aside and the source-freedom proof")
	require.Equal(t, "old", string(readW31(t, base, backup)), "src untouched — never moved")
	require.Equal(t, plant, mustReadDownloaderW7(t, base, fs.quar), "the racer's plant is preserved byte-intact")
	names := w32RollbackQuarNames(t, base, "/w42dr")
	require.Len(t, names, 2, "the plant at the reservation name AND our stranded placeholder at the taken name")
	info, serr := base.Stat(fs.takenName)
	require.NoError(t, serr)
	require.Zero(t, info.Size(), "the stranded taken name holds only our 0-byte reservation placeholder")
}

func TestRollbackBackupQuarantineW42_ScratchReservationSwapRefusedForeignPreserved(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w42ds/poster.jpg.dlbak.abcd"
	w32RollbackBackup(t, base, backup, "old")
	foreign := []byte("foreign occupant of the taken name")
	var takenName string
	fs := newW42RollbackOnCloseClaimFs(base, 2, nil, func(name string) {
		takenName = name
		require.NoError(t, base.Remove(name))
		require.NoError(t, afero.WriteFile(base, name, foreign, 0o600))
	})

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w42 unit")
	require.Nil(t, hold)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign,
		"the taken-name scratch is re-proven before the move — a foreign swap refuses typed")
	require.NotErrorIs(t, err, fsutil.ErrPublishCollision)
	require.Equal(t, "old", string(readW31(t, base, backup)))
	require.Equal(t, foreign, mustReadDownloaderW7(t, base, takenName),
		"the foreign occupant of the taken name keeps its bytes byte-intact")
	names := w32RollbackQuarNames(t, base, "/w42ds")
	require.Len(t, names, 1, "only the preserved foreign occupant remains — our placeholder was released")
	require.Equal(t, takenName, "/w42ds/"+names[0])
}

func newW42RollbackOnCloseClaimFs(base afero.Fs, target int, openErr error, onClose func(name string)) *hookFS {
	seen := 0
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.Contains(name, rollbackQuarantineSuffix) {
				seen++
				if seen == target {
					if openErr != nil {
						return nil, openErr
					}
					file, err := base.OpenFile(name, flag, perm)
					if err != nil {
						return nil, err
					}
					return &hookFile{
						File: file,
						close: func() error {
							err := file.Close()
							if err == nil && onClose != nil {
								onClose(name)
							}
							return err
						},
					}, nil
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

func newW44RollbackPublishCompletedFs(base afero.Fs, onPublish func(quar string)) (*hookFS, *string) {
	var quar string
	var claims int
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.Contains(name, rollbackQuarantineSuffix) && !strings.Contains(name, ".vac.") {
				claims++
				if claims == 1 {
					quar = name
				}
			}
			return base.OpenFile(name, flag, perm)
		},
		rename: func(oldname, newname string) error {
			if newname == quar && !strings.Contains(oldname, rollbackQuarantineSuffix) {
				if err := base.Rename(oldname, newname); err != nil {
					return err
				}
				if onPublish != nil {
					onPublish(quar)
				}
				return fmt.Errorf("no-replace publish %s -> %s: staged source no longer names the just-linked object — staged name left untouched: %w: %w",
					oldname, newname, fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
			}
			return base.Rename(oldname, newname)
		},
	}, &quar
}

func TestRollbackBackupQuarantineW44_PublishCompletedSubstitutedReverifyStillRefuses(t *testing.T) {
	base := afero.NewMemMapFs()
	const backup = "/w44ds/poster.jpg.dlbak.abcd"
	w32RollbackBackup(t, base, backup, "old")
	plant := []byte("foreign substitution at the quarantine name")
	fs, _ := newW44RollbackPublishCompletedFs(base, func(quar string) {
		require.NoError(t, base.Remove(quar))
		require.NoError(t, afero.WriteFile(base, quar, plant, 0o600))
	})

	hold, err := quarantineRollbackBackupForRemoval(fs, backup, nil, "w44 unit")
	require.Nil(t, hold)
	require.ErrorContains(t, err, "refused", "the substituted quarantined object keeps the proven-foreign refusal path")
	require.NotErrorIs(t, err, errRollbackQuarantineRestoreFailed,
		"the journaled name was free — the plant rode back onto it no-replace")
	require.Equal(t, plant, mustReadDownloaderW7(t, base, backup),
		"the foreign substitution is preserved byte-intact at the journaled name — never unlinked")
	require.Empty(t, w32RollbackQuarNames(t, base, "/w44ds"), "no .dlq. residue after the refusal rewind")
}

type w64FrozenFileInfo struct {
	os.FileInfo
	size    int64
	modTime time.Time
}

func (f w64FrozenFileInfo) Size() int64        { return f.size }
func (f w64FrozenFileInfo) ModTime() time.Time { return f.modTime }
