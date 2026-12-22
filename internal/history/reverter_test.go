package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newW27ArmedReplacement(t *testing.T, fs afero.Fs, suffix string) (string, string) {
	t.Helper()
	dest := "/out/" + suffix + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	mustWriteFile(t, fs, backup, "old", 0o644)
	return dest, backup
}

func w27CreateArmedReplacementRow(t *testing.T, repo *p3OpRepo, dest, backup string) *models.BatchFileOperation {
	t.Helper()
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-w27", MovieID: "W27", OriginalPath: "/src/W27.mkv", NewPath: "/out/W27/W27.mkv",
		OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1}),
	})
}

func newW27RemoveFailFS(base afero.Fs, backup string, backupErr error, dest string, destErr error) *hookFS {
	backupClean, destClean := filepath.Clean(filepath.FromSlash(backup)), filepath.Clean(filepath.FromSlash(dest))
	return &hookFS{Fs: base, onRemove: func(name string) error {
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == backupClean || strings.HasPrefix(clean, backupClean+".dlq.") {
			return backupErr
		}
		if dest != "" && (clean == destClean || strings.HasPrefix(clean, destClean+backupQuarantineSuffix)) {
			return destErr
		}
		return base.Remove(name)
	}}
}

func w25StampBackupFacts(t *testing.T, fs afero.Fs, backup string) (int64, int64) {
	t.Helper()
	info, err := lstatRestoreSource(fs, backup)
	require.NoError(t, err)
	require.NotNil(t, info)
	return info.Size(), info.ModTime().Unix()
}

func w25ArmedOp(t *testing.T, fs afero.Fs, repo *p3OpRepo, movieID string, destBytes, backupBytes []byte, stampMode string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	return w25ArmedOpWithPaths(t, fs, repo, "/dst/"+movieID, "/src/"+movieID+".mkv", movieID, destBytes, backupBytes, stampMode)
}

func w25ArmedOpInDir(t *testing.T, fs afero.Fs, repo *p3OpRepo, dir, movieID string, destBytes, backupBytes []byte, stampMode string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	return w25ArmedOpWithPaths(t, fs, repo, dir, filepath.Join(dir, "src", movieID+".mkv"), movieID, destBytes, backupBytes, stampMode)
}

func w25ArmedOpWithPaths(t *testing.T, fs afero.Fs, repo *p3OpRepo, dir, originalPath, movieID string, destBytes, backupBytes []byte, stampMode string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.Join(dir, "poster.jpg")
	backup := dest + ".dlbak.aaaaaaaaaaaaaaaa"
	mustWriteFile(t, fs, dest, string(destBytes), config.FilePerm)
	mustWriteFile(t, fs, backup, string(backupBytes), config.FilePerm)
	entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}
	switch stampMode {
	case "stamped":
		entry.BackupSize, entry.BackupModUnix = w25StampBackupFacts(t, fs, backup)
	case "legacy":
	case "wrong":
		sz, mt := w25StampBackupFacts(t, fs, backup)
		entry.BackupSize, entry.BackupModUnix = sz+4096, mt+86400
	default:
		t.Fatalf("unknown stamp mode %q", stampMode)
	}
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-" + movieID, MovieID: movieID, OriginalPath: originalPath, NewPath: filepath.Join(dir, movieID+".mkv"),
		OperationType: models.OperationTypeMove, GeneratedFiles: singleRepLedger(entry), RevertStatus: models.RevertStatusApplied,
	}), dest, backup
}

func w25SweepCrashOp(t *testing.T, fs afero.Fs, repo *p3OpRepo, movieID string, backupBytes []byte, stampMode string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	op, dest, backup := w25ArmedOp(t, fs, repo, movieID, []byte("discard-me"), backupBytes, stampMode)
	return w25MarkCrashWindow(t, fs, repo, op, dest, backup)
}

func w25SweepCrashOpInDir(t *testing.T, fs afero.Fs, repo *p3OpRepo, dir, movieID string, backupBytes []byte, stampMode string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	op, dest, backup := w25ArmedOpInDir(t, fs, repo, dir, movieID, []byte("discard-me"), backupBytes, stampMode)
	return w25MarkCrashWindow(t, fs, repo, op, dest, backup)
}

func w25MarkCrashWindow(t *testing.T, fs afero.Fs, repo *p3OpRepo, op *models.BatchFileOperation, dest, backup string) (*models.BatchFileOperation, string, string) {
	t.Helper()
	require.NoError(t, fs.Remove(dest))
	row, _ := repo.FindByID(context.Background(), op.ID)
	gf, _ := models.ParseGeneratedFiles(row.GeneratedFiles)
	gf.Replacements[0].Installed = false
	row.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), row))
	return op, dest, backup
}

func newStagedWedgeHistoryFS(base afero.Fs) afero.Fs {
	return &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.Contains(name, ".rstr.") {
			return nil, errors.New("staged wedge")
		}
		return base.OpenFile(name, flag, perm)
	}}
}

type removeFailFs struct {
	afero.Fs
	victim string
}

func (f *removeFailFs) Remove(name string) error {
	norm := strings.ReplaceAll(name, "\\", "/")
	if norm == f.victim {
		return errors.New("remove wedged")
	}
	if strings.HasPrefix(norm, f.victim+backupQuarantineSuffix) {
		if info, err := f.Fs.Stat(name); err == nil && info.Size() > 0 {
			return errors.New("remove wedged")
		}
	}
	return f.Fs.Remove(name)
}

type w15BackupRaceFs struct {
	afero.Fs
	target  string
	foreign []byte
	fired   bool
}

func (f *w15BackupRaceFs) Rename(oldname, newname string) error {
	if !f.fired && filepath.Clean(newname) == filepath.Clean(f.target) {
		f.fired = true
		if err := afero.WriteFile(f.Fs, f.target, f.foreign, 0o600); err != nil {
			return err
		}
		return &os.PathError{Op: "rename", Path: newname, Err: os.ErrExist}
	}
	return f.Fs.Rename(oldname, newname)
}

type permissionContractStore struct {
	db   *database.DB
	path string
	repo *database.BatchFileOperationRepository
}

func newPermissionContractStore(t *testing.T) *permissionContractStore {
	t.Helper()
	s := &permissionContractStore{path: filepath.Join(t.TempDir(), "history.sqlite")}
	s.open(t)
	t.Cleanup(func() { require.NoError(t, s.db.Close()) })
	require.NoError(t, s.db.AutoMigrate(&models.BatchFileOperation{}, &models.Job{}))
	return s
}

func (s *permissionContractStore) open(t *testing.T) {
	t.Helper()
	var err error
	s.db, err = database.New(&database.Config{Type: "sqlite", DSN: s.path, LogLevel: "silent"})
	require.NoError(t, err)
	s.repo = database.NewBatchFileOperationRepository(s.db)
}

func (s *permissionContractStore) reopenRow(t *testing.T, id uint) *models.BatchFileOperation {
	t.Helper()
	require.NoError(t, s.db.Close())
	s.open(t)
	row, err := s.repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	return row
}

type permissionContractFS struct {
	afero.Fs
	renameFailure string
	renames       [][2]string
	removals      []string
}

func (f *permissionContractFS) Rename(oldname, newname string) error {
	f.renames = append(f.renames, [2]string{oldname, newname})
	if filepath.Clean(oldname) == f.renameFailure {
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: os.ErrPermission}
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *permissionContractFS) Remove(path string) error {
	f.removals = append(f.removals, filepath.Clean(path))
	return f.Fs.Remove(path)
}

func TestReverterACDurabilityCovW27_MissingDestinationUndoFailureUsesCompoundWarning(t *testing.T) {
	base, repo := afero.NewMemMapFs(), newP3OpRepo()
	dest, backup := newW27ArmedReplacement(t, base, "W27-UNDO-FAIL")
	removeErr, undoErr := errors.New("backup remove wedged"), errors.New("restore undo wedged")
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	logs := captureLogs(t)
	_, err := NewReverter(newW27RemoveFailFS(base, backup, removeErr, dest, undoErr), newFailUpdateRepo(repo, errors.New("marker update transient"), false)).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, removeErr)
	require.Equal(t, "old", p3ReadFile(t, base, dest))
	require.Equal(t, "old", p3ReadFile(t, base, backup))
	require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)
	absBackup, err := filepath.Abs(backup)
	require.NoError(t, err)
	requireLogPathContains(t, logs.String(), absBackup)
	require.Contains(t, logs.String(), "AND restore-undo failed")
	require.Contains(t, logs.String(), undoErr.Error())
}

func TestRestoreReplacementJournal_FactsAndSHA256Mismatch(t *testing.T) {
	t.Run("facts mismatch", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest, backup := w25ArmedOp(t, fs, repo, "W25B", []byte("new poster"), []byte("foreign occupant bytes"), "wrong")
		_, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		require.Contains(t, err.Error(), "occupant identity mismatch")
		require.Equal(t, "new poster", p3ReadFile(t, fs, dest))
		require.Equal(t, "foreign occupant bytes", p3ReadFile(t, fs, backup))
		require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)
	})
	t.Run("sha256 mismatch", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup := "/dst/W63M/poster.jpg", "/dst/W63M/poster.jpg.dlbak.aaaaaaaaaaaaaaaa"
		original, forged := []byte("AAAAAAAAAAAAAAAA"), []byte("BBBBBBBBBBBBBBBB")
		mustWriteFile(t, fs, dest, "new poster bytes!", config.FilePerm)
		mustWriteFile(t, fs, backup, string(original), config.FilePerm)
		info, err := lstatRestoreSource(fs, backup)
		require.NoError(t, err)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{
			BatchJobID: "job-W63M", MovieID: "W63M", OriginalPath: "/src/W63M.mkv", NewPath: "/dst/W63M/W63M.mkv",
			OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
			GeneratedFiles: singleRepLedger(models.ReplacementEntry{
				Destination: dest, Backup: backup, DestSeq: 1, Installed: true,
				BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: sha256HexOf(original),
			}),
		})
		require.NoError(t, afero.WriteFile(fs, backup, forged, config.FilePerm))
		require.NoError(t, fs.Chtimes(backup, info.ModTime(), info.ModTime()))
		_, err = NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		require.Contains(t, err.Error(), "backup sha256 mismatch")
		require.Equal(t, "new poster bytes!", p3ReadFile(t, fs, dest))
		require.False(t, readReplacements(t, repo, op.ID)[0].RestorePending)
	})
}

func TestRemoveReplacementBackupW25_InspectionLegs(t *testing.T) {
	const ctxBackup = "/w25u/backup.bin"
	runRefused := func(t *testing.T, fs afero.Fs, target string, entry *models.ReplacementEntry, copied os.FileInfo) {
		t.Helper()
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(fs, target, "w25 unit", entry, copied), &refused)
	}
	lstatFS := func(base afero.Fs, fn func(string) (os.FileInfo, bool, error)) *hookLstaterFS {
		return &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: fn}
	}
	openHook := func(t *testing.T, fn func(afero.Fs, string) (afero.File, error)) {
		t.Helper()
		prev := restoreOpenReplacementSource
		restoreOpenReplacementSource = fn
		t.Cleanup(func() { restoreOpenReplacementSource = prev })
	}
	t.Run("lstat err and nil", func(t *testing.T) {
		sentinel, base := errors.New("w25 lstat wedged"), afero.NewMemMapFs()
		mustWriteFile(t, base, ctxBackup, "x", 0o644)
		require.ErrorIs(t, quarantineAndRemoveVerifiedReplacementBackup(lstatFS(base, func(string) (os.FileInfo, bool, error) { return nil, false, sentinel }), ctxBackup, "w25", nil, nil), sentinel)
		err := quarantineAndRemoveVerifiedReplacementBackup(lstatFS(base, func(string) (os.FileInfo, bool, error) { return nil, false, nil }), ctxBackup, "w25", nil, nil)
		require.Error(t, err)
		var refused *BackupRemovalRefusedError
		require.False(t, errors.As(err, &refused))
	})
	t.Run("dir symlink facts and metadata", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll(ctxBackup, 0o755))
		runRefused(t, fs, ctxBackup, nil, nil)
		fs = afero.NewMemMapFs()
		mustWriteFile(t, fs, ctxBackup, "12345", 0o644)
		sz, mt := w25StampBackupFacts(t, fs, ctxBackup)
		runRefused(t, fs, ctxBackup, &models.ReplacementEntry{BackupSize: sz, BackupModUnix: mt + 60}, nil)
		mustWriteFile(t, fs, "/w25u/other", "123456789", 0o644)
		otherInfo, err := lstatRestoreSource(fs, "/w25u/other")
		require.NoError(t, err)
		runRefused(t, fs, ctxBackup, nil, otherInfo)
		if runtime.GOOS != "windows" {
			tmp, osfs := t.TempDir(), afero.NewOsFs()
			target, link := filepath.Join(tmp, "f.txt"), filepath.Join(tmp, "p.dlbak.aaaaaaaaaaaaaaaa")
			mustWriteFile(t, osfs, target, "foreign", 0o644)
			require.NoError(t, os.Symlink(target, link))
			runRefused(t, osfs, link, nil, nil)
			read, other := filepath.Join(tmp, "read.txt"), filepath.Join(tmp, "other.txt")
			mustWriteFile(t, osfs, read, "same-size", 0o644)
			mustWriteFile(t, osfs, other, "same-size", 0o644)
			readInfo, err := lstatRestoreSource(osfs, read)
			require.NoError(t, err)
			runRefused(t, osfs, other, nil, readInfo)
		}
	})
	t.Run("reopen and fstat legs", func(t *testing.T) {
		sentinel, base := errors.New("w25 open wedged"), afero.NewMemMapFs()
		mustWriteFile(t, base, ctxBackup, "x", 0o644)
		ofFS := func(e error) *hookFS {
			return &hookFS{Fs: base, onOpenFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if n == ctxBackup {
					return nil, e
				}
				return base.OpenFile(n, f, p)
			}}
		}
		require.ErrorIs(t, quarantineAndRemoveVerifiedReplacementBackup(ofFS(sentinel), ctxBackup, "w25", nil, nil), sentinel)
		require.NoError(t, quarantineAndRemoveVerifiedReplacementBackup(ofFS(os.ErrNotExist), ctxBackup, "w25", nil, nil))
		openHook(t, func(fsys afero.Fs, name string) (afero.File, error) {
			inner, err := fsys.Open(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{File: inner, onStat: func() (os.FileInfo, error) { return nil, errors.New("w25 fstat wedged") }}, nil
		})
		require.ErrorContains(t, quarantineAndRemoveVerifiedReplacementBackup(base, ctxBackup, "w25", nil, nil), "fstat wedged")
		openHook(t, func(fsys afero.Fs, name string) (afero.File, error) {
			inner, err := fsys.Open(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{File: inner, onStat: func() (os.FileInfo, error) { return nil, nil }}, nil
		})
		runRefused(t, base, ctxBackup, nil, nil)
		if runtime.GOOS != "windows" {
			tmp, osfs := t.TempDir(), afero.NewOsFs()
			backup, other := filepath.Join(tmp, "b.dlbak.aaaaaaaaaaaaaaaa"), filepath.Join(tmp, "other.txt")
			mustWriteFile(t, osfs, backup, "owned", 0o644)
			mustWriteFile(t, osfs, other, "other", 0o644)
			openHook(t, func(fsys afero.Fs, _ string) (afero.File, error) { return fsys.Open(other) })
			runRefused(t, osfs, backup, nil, nil)
			require.Equal(t, "owned", p3ReadFile(t, osfs, backup))
		}
	})
}

func TestReverterUnitEdges(t *testing.T) {
	t.Run("unknown movie", func(t *testing.T) {
		var findCalls int
		repo := &stubOpRepo{
			findByBatchJobID: func(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
				findCalls++
				assert.Equal(t, "batch-1", batchJobID)
				return []models.BatchFileOperation{{ID: 1, BatchJobID: "batch-1", MovieID: "ABC-001", RevertStatus: models.RevertStatusApplied}}, nil
			},
		}
		res, err := (&Reverter{batchFileOpRepo: repo}).RevertScrape(context.Background(), "batch-1", "UNKNOWN-999")
		require.Nil(t, res)
		assert.Equal(t, 1, findCalls)
		assert.ErrorIs(t, err, ErrNoOperationsFound)
		assert.EqualError(t, err, "no processable operations found for movie UNKNOWN-999 in batch batch-1")
	})
	t.Run("empty dir and ledger guards", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		cleanupEmptyDirDownwardFS(fs, "/nonexistent", "/out")
		cleanupGeneratedFilesFS(fs, &models.BatchFileOperation{}, "/dst")
		cleanupGeneratedFilesFS(fs, &models.BatchFileOperation{GeneratedFiles: "not-valid-json"}, "/dst")
		require.Nil(t, mustJournal(&models.BatchFileOperation{GeneratedFiles: "drivel"}))
		require.Empty(t, mustJournal(&models.BatchFileOperation{}))
		raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "/src/other.srt", NewPath: "/dest/other.srt"}}})
		assert.Empty(t, pendingMoveIntentAnchor(&models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "/src/movie.mp4", GeneratedFiles: raw}))
		assert.Empty(t, pendingMoveIntentAnchor(&models.BatchFileOperation{OperationType: models.OperationTypeMove, GeneratedFiles: raw}))
		assert.Empty(t, pendingMoveIntentAnchor(&models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "/src/movie.mp4", GeneratedFiles: "{broken"}))
	})
	t.Run("nfo restore fallbacks", func(t *testing.T) {
		fs, mr := afero.NewMemMapFs(), &stubOpRepo{}
		require.NoError(t, fs.MkdirAll("/src", 0777))
		w, r := restoreNFOFS(context.Background(), fs, mr, &models.BatchFileOperation{ID: 101, MovieID: "XYZ-456", OriginalPath: "/src/XYZ-456.mp4", NFOSnapshot: "<nfo>auto</nfo>"}, false)
		assert.True(t, w == "" && r == nil && p3ReadFile(t, fs, "/src/XYZ-456.nfo") == "<nfo>auto</nfo>")
		w, r = restoreNFOFS(context.Background(), fs, mr, &models.BatchFileOperation{ID: 102, OriginalPath: "/src/video.mp4", NFOSnapshot: "<nfo>orphan</nfo>"}, false)
		assert.True(t, w == "" && r == nil)
		_, r = restoreNFOFS(context.Background(), &hookFS{Fs: fs, onMkdirAll: func(string, os.FileMode) error { return errors.New("mkdir blocked") }}, newP3OpRepo(), &models.BatchFileOperation{ID: 26003, NFOSnapshot: "<original/>", NFOPath: "/w26-nfo/movie.nfo"}, true)
		require.Equal(t, models.RevertReasonNFORestoreFailed, r.Reason)
		op := &models.BatchFileOperation{ID: 2401, OriginalPath: filepath.Join(string(filepath.Separator), "w24-nfo", "title.mp4"), NFOPath: filepath.Join(string(filepath.Separator), "w24-nfo", "title.nfo"), NFOSnapshot: "<nfo>w24</nfo>"}
		prev := canonicalizeNFOPathFunc
		canonicalizeNFOPathFunc = func(string) (string, error) { return "", errors.New("w24 canonicalize") }
		t.Cleanup(func() { canonicalizeNFOPathFunc = prev })
		w, r = restoreNFOSoftFailure(fs, op, op.NFOPath)
		require.True(t, w == "" && r == nil && p3ReadFile(t, fs, op.NFOPath) == op.NFOSnapshot)
	})
	t.Run("revert guards and failures", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		statusErrs := map[uint]error{202: nil, 900: errors.New("db error")}
		mockRepo := &stubOpRepo{
			updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				assert.Equal(t, models.RevertStatusFailed, status)
				err, ok := statusErrs[id]
				require.True(t, ok, "unexpected UpdateRevertStatus(%d, %s)", id, status)
				return err
			},
		}
		require.NoError(t, fs.MkdirAll("/src/ABC-123", 0777))
		mustWriteFile(t, fs, "/src/ABC-123-renamed/ABC-123.mp4", "video", 0666)
		res, err := revertPrimaryFileFS(context.Background(), fs, mockRepo, &models.BatchFileOperation{ID: 202, MovieID: "ABC-123", OriginalPath: "/src/ABC-123/ABC-001.mp4", NewPath: "/src/ABC-123-renamed/ABC-123.mp4", OperationType: models.OperationTypeMove, InPlaceRenamed: true, OriginalDirPath: "/src/ABC-123"}, func(string, string) {})
		require.NoError(t, err)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		res, err = NewReverter(fs, mockRepo).guardDoubleRevert(context.Background(), &models.BatchFileOperation{RevertStatus: "pending", OperationType: models.OperationTypeMove})
		assert.True(t, res == nil && err != nil)
		fr := failRevert(context.Background(), mockRepo, &models.BatchFileOperation{ID: 900}, models.RevertReasonAccessDenied, "test error")
		assert.Equal(t, models.RevertOutcomeFailed, fr.Outcome)
	})
	t.Run("revertFile mock branches", func(t *testing.T) {
		fs, mockRepo, r := setupReverterTest(t)
		ops := map[uint]*models.BatchFileOperation{}
		txCalls := map[uint]int{}
		statusFn := func(uint, models.RevertStatusEnum) error { return nil }
		mockRepo.findByID = func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			op, ok := ops[id]
			require.True(t, ok, "unexpected FindByID(%d)", id)
			return op, nil
		}
		mockRepo.updateJournalInTx = func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			op, ok := ops[id]
			require.True(t, ok, "unexpected UpdateJournalInTx(%d)", id)
			txCalls[id]++
			return undoAdmissionHandler(t, op)(ctx, id, fn)
		}
		mockRepo.updateRevertStatus = func(_ context.Context, id uint, status models.RevertStatusEnum) error {
			return statusFn(id, status)
		}

		mustWriteFile(t, fs, "/dst/T601/T601.mkv", "video", 0o644)
		op := &models.BatchFileOperation{ID: 601, RevertStatus: models.RevertStatusApplied, OperationType: models.OperationTypeEnum("warp"), NewPath: "/dst/T601/T601.mkv", OriginalPath: "/src/T601.mkv"}
		ops[601] = op
		statusFn = func(id uint, status models.RevertStatusEnum) error {
			require.Equal(t, uint(601), id)
			require.Equal(t, models.RevertStatusFailed, status)
			return nil
		}
		res, err := r.revertFile(context.Background(), op)
		require.NoError(t, err)
		assert.Equal(t, 1, txCalls[601])
		assert.Contains(t, res.Error, "unknown operation type")

		mustWriteFile(t, fs, "/dst/ABC-123.mp4", "video", 0666)
		op2 := &models.BatchFileOperation{ID: 805, MovieID: "ABC-123", OriginalPath: "/src/ABC-123.mp4", NewPath: "/dst/ABC-123.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, NFOSnapshot: "<nfo/>", NFOPath: "/src/ABC-123.nfo"}
		ops[805] = op2
		statusFn = func(id uint, status models.RevertStatusEnum) error {
			require.Equal(t, uint(805), id)
			require.Equal(t, models.RevertStatusReverted, status)
			return nil
		}
		res, err = NewReverter(&hookFS{Fs: fs, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.HasSuffix(name, ".nfo") && flag&os.O_CREATE != 0 {
				return nil, errors.New("NFO blocked")
			}
			return fs.OpenFile(name, flag, perm)
		}}, mockRepo).revertFile(context.Background(), op2)
		require.NoError(t, err)
		assert.Equal(t, 1, txCalls[805])
		assert.Contains(t, res.Error, "NFO restore failed")

		mustWriteFile(t, fs, "/src/ABC-123.mp4", "video", 0666)
		op3 := &models.BatchFileOperation{ID: 807, MovieID: "ABC-123", OriginalPath: "/src/ABC-123.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "/src/ABC-123.mp4", NewPath: "/dst/lib/ABC-123.mp4"}}})}
		ops[807] = op3
		statusFn = func(id uint, status models.RevertStatusEnum) error {
			require.Equal(t, uint(807), id)
			if status == models.RevertStatusNoOp {
				return errors.New("write fails")
			}
			require.Equal(t, models.RevertStatusFailed, status)
			return nil
		}
		res, err = r.revertFile(context.Background(), op3)
		require.NoError(t, err)
		assert.Equal(t, 1, txCalls[807])
		assert.NotEqual(t, models.RevertOutcomeReverted, res.Outcome)

		createTestFile(t, fs, "/dst/file.mp4", "video")
		op4 := &models.BatchFileOperation{ID: 9070, MovieID: "ABC-123", OriginalPath: "/src/file.mp4", NewPath: "/dst/file.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		ops[9070] = op4
		statusFn = func(id uint, status models.RevertStatusEnum) error {
			require.Equal(t, uint(9070), id)
			require.Equal(t, models.RevertStatusFailed, status)
			return nil
		}
		res, err = NewReverter(&hookFS{Fs: fs, onStat: func(name string) (os.FileInfo, error) {
			if name == "/dst/file.mp4" {
				return nil, errors.New("permission denied")
			}
			return fs.Stat(name)
		}}, mockRepo).revertFile(context.Background(), op4)
		require.NoError(t, err)
		assert.Equal(t, 1, txCalls[9070])
		assert.Equal(t, models.RevertReasonAccessDenied, res.Reason)
	})
}

type cleanupLinkModeInfo struct{ os.FileInfo }

func (cleanupLinkModeInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }

func plannedDeleteOp(path, content string) *models.BatchFileOperation {
	return &models.BatchFileOperation{OperationType: models.OperationTypeMove, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: path, SHA256: sha256HexOf([]byte(content))}}})}
}

func pinLedgerOp(typ models.OperationTypeEnum, entries ...models.DeleteEntry) *models.BatchFileOperation {
	return &models.BatchFileOperation{OperationType: typ, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: entries})}
}

func setupLinkPair(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	base, root := afero.NewOsFs(), t.TempDir()
	source, dest := filepath.Join(root, "incoming", "movie.mkv"), filepath.Join(root, "library", "movie.mkv")
	mustWriteFile(t, base, source, "video payload for link pins", 0o644)
	require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	return base, root, source, dest
}

func newVacClaimHookFS(base afero.Fs, target string, hook func()) (*hookFS, *bool) {
	done := false
	return &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if !done && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 && strings.HasPrefix(name, target+".vac.") {
			done = true
			hook()
		}
		return base.OpenFile(name, flag, perm)
	}}, &done
}

func newVacateVanishFS(base afero.Fs, target string) (*hookFS, *bool) {
	done := false
	return &hookFS{Fs: base, onRename: func(oldname, newname string) error {
		if !done && filepath.Clean(oldname) == filepath.Clean(target) {
			done = true
			if rmErr := base.Remove(oldname); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			return &os.PathError{Op: "rename", Path: oldname, Err: os.ErrNotExist}
		}
		return base.Rename(oldname, newname)
	}}, &done
}

func TestCleanupGeneratedFilesFS_ErrorAndPinLegs(t *testing.T) {
	t.Run("remove and move errors", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, "/dst/delete.err", "delete", 0666)
		mustWriteFile(t, base, "/dst/move.err", "move", 0666)
		fs := &removeFailFs{Fs: &hookFS{Fs: base, onRename: func(string, string) error { return errors.New("rename not allowed") }}, victim: "/dst/delete.err"}
		cleanupGeneratedFilesFS(fs, &models.BatchFileOperation{OperationType: models.OperationTypeMove, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Delete: []string{"/dst/delete.err"}, MoveBack: []models.FileMove{{OriginalPath: "/src/move.err", NewPath: "/dst/move.err"}},
		})}, "/dst")
		statOrMissing(t, fs, "/dst/delete.err", true)
		statOrMissing(t, fs, "/src/move.err", false)
		mustWriteFile(t, base, "/dst/LEG-200/LEG-200.srt", "installed-copy", 0666)
		mustWriteFile(t, base, "/src/LEG-200.srt", "retained-original", 0666)
		cleanupGeneratedFilesFS(&removeFailFs{Fs: base, victim: "/dst/LEG-200/LEG-200.srt"}, &models.BatchFileOperation{OperationType: models.OperationTypeCopy, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "/src/LEG-200.srt", NewPath: "/dst/LEG-200/LEG-200.srt"}}})}, "/dst")
		statOrMissing(t, base, "/dst/LEG-200/LEG-200.srt", true)
	})
	t.Run("planned delete faults", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, "/dst/probe-denied.nfo", "x", 0666)
		mustWriteFile(t, base, "/dst/remove-denied.nfo", "y", 0666)
		mustWriteFile(t, base, "/dst/x.nfo", "data", 0666)
		vacSeen := 0
		fs := &hookFS{
			Fs: base,
			onOpen: func(name string) (afero.File, error) {
				if name == "/dst/probe-denied.nfo" {
					return nil, errors.New("open denied")
				}
				fh, err := base.Open(name)
				if err == nil && name == "/dst/x.nfo" {
					return &hookFile{File: fh, onRead: func([]byte) (int, error) { return 0, errors.New("read denied") }}, nil
				}
				return fh, err
			},
			onRemove: func(name string) error {
				if strings.HasPrefix(name, "/dst/remove-denied.nfo.vac.") {
					vacSeen++
					if vacSeen > 1 {
						return errors.New("terminal remove denied")
					}
				}
				return base.Remove(name)
			},
		}
		cleanupGeneratedFilesFS(fs, &models.BatchFileOperation{GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{
			{Path: "/dst/probe-denied.nfo", SHA256: "unknown"},
			{Path: "/dst/remove-denied.nfo", SHA256: sha256HexOf([]byte("y"))},
			{Path: "/dst/x.nfo", SHA256: "deadbeef"},
		}})}, "/dst")
		statOrMissing(t, base, "/dst/probe-denied.nfo", true)
		statOrMissing(t, base, "/dst/x.nfo", true)
		require.Equal(t, "y", p3ReadFile(t, base, "/dst/remove-denied.nfo"))
	})
	t.Run("entry kinds and stat/open faults", func(t *testing.T) {
		const dst = "/dst-w161f/lib/W161F-001-tray.jpg"
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, dst, "published", 0o666)
		targetInfo, err := base.Stat(dst)
		require.NoError(t, err)
		cleanupGeneratedFilesFS(&hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == filepath.Clean(dst) {
				return cleanupLinkModeInfo{targetInfo}, true, nil
			}
			fi, e := base.Stat(name)
			return fi, false, e
		}}, plannedDeleteOp(dst, "published"), "/dst-w161f")
		assert.Equal(t, "published", p3ReadFile(t, base, dst))
		cleanupGeneratedFilesFS(&hookFS{Fs: base, onStat: func(name string) (os.FileInfo, error) {
			if name == dst {
				return nil, errors.New("probe denied")
			}
			return base.Stat(name)
		}}, plannedDeleteOp(dst, "published"), "/dst-w161f")
		cleanupGeneratedFilesFS(&hookLstaterFS{hookFS: hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(dst) {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
			}
			return base.Open(name)
		}}}, plannedDeleteOp(dst, "published"), "/dst-w161f")
		cleanupGeneratedFilesFS(&hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			fh, e := base.Open(name)
			if e == nil && filepath.Clean(name) == filepath.Clean(dst) {
				return &hookFile{File: fh, onStat: func() (os.FileInfo, error) { return nil, errors.New("stat wedged") }}, nil
			}
			return fh, e
		}}, plannedDeleteOp(dst, "published"), "/dst-w161f")
		assert.Equal(t, "published", p3ReadFile(t, base, dst))
	})
	t.Run("link and copy pins", func(t *testing.T) {
		base, root, source, dest := setupLinkPair(t)
		mustSymlink(t, source, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		_, err := os.Lstat(dest)
		assert.True(t, os.IsNotExist(err))
		mustWriteFile(t, base, dest, "video payload for link pins", 0o644)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		assert.FileExists(t, dest)
		_ = os.Remove(dest)
		foreign := filepath.Join(root, "incoming", "other.mkv")
		mustWriteFile(t, base, foreign, "other", 0o644)
		mustSymlink(t, foreign, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		got, err := os.Readlink(dest)
		require.NoError(t, err)
		assert.Equal(t, foreign, got)
		_ = os.Remove(dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		_, err = os.Lstat(dest)
		assert.True(t, os.IsNotExist(err))

		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		mustSymlink(t, source, dest)
		done := false
		cleanupGeneratedFilesFS(&hookLstaterFS{hookFS: hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if !done && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 && strings.HasPrefix(name, dest+".vac.") {
				done = true
				require.NoError(t, os.Remove(dest))
				_ = os.Symlink(foreign, dest)
			}
			return base.OpenFile(name, flag, perm)
		}}}, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		got, err = os.Readlink(dest)
		require.True(t, done && err == nil && got == foreign)
		_ = os.Remove(dest)

		mustSymlink(t, source, dest)
		cleanupGeneratedFilesFS(&hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base, onRename: func(string, string) error { return errors.New("vacate wedged") }}}}, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		got, err = os.Readlink(dest)
		require.True(t, err == nil && got == source)
		vanishDone := false
		cleanupGeneratedFilesFS(&hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if !vanishDone && filepath.Clean(oldname) == filepath.Clean(dest) {
				vanishDone = true
				_ = base.Remove(oldname)
				return &os.PathError{Op: "rename", Path: oldname, Err: os.ErrNotExist}
			}
			return base.Rename(oldname, newname)
		}}}}, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		require.True(t, vanishDone)

		srcInfo, err := os.Stat(source)
		require.NoError(t, err)
		dev, ino, ok := fsutil.BoundObjectIdentity(base, source, srcInfo)
		require.True(t, ok)
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		mustSymlink(t, source, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: dest, IdentityStrong: true, IdentityDev: dev, IdentityIno: ino, IdentitySize: srcInfo.Size(), IdentityModUnix: srcInfo.ModTime().Unix()}), root)
		got, err = os.Readlink(dest)
		require.True(t, err == nil && got == source)

		mfs := afero.NewMemMapFs()
		mustWriteFile(t, mfs, "/lib/movie.mkv", "memfs video", 0o644)
		mi, err := mfs.Stat("/lib/movie.mkv")
		require.NoError(t, err)
		weak := models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: mi.Size(), IdentityModUnix: mi.ModTime().Unix() + 3}
		cleanupGeneratedFilesFS(mfs, pinLedgerOp(models.OperationTypeHardlink, weak), "/lib")
		weak.IdentityStrong, weak.IdentityDev, weak.IdentityIno, weak.IdentityModUnix = true, 0xBEEF, 0xCAFE, mi.ModTime().Unix()
		cleanupGeneratedFilesFS(mfs, pinLedgerOp(models.OperationTypeHardlink, weak), "/lib")
		statOrMissing(t, mfs, "/lib/movie.mkv", true)

		content := make([]byte, 2*fsutil.CopyPartialDigestSpan+128)
		for i := range content {
			content[i] = byte(i * 3)
		}
		mustWriteFile(t, mfs, "/lib/copy.mkv", string(content), 0o644)
		_, wantDigest, err := fsutil.PartialCopyDigest(mfs, "/lib/copy.mkv")
		require.NoError(t, err)
		cleanupGeneratedFilesFS(mfs, pinLedgerOp(models.OperationTypeCopy, models.DeleteEntry{Path: "/lib/copy.mkv", CopySize: int64(len(content)), CopyPartialSHA256: wantDigest}), "/lib")
		cleanupGeneratedFilesFS(mfs, pinLedgerOp(models.OperationTypeCopy, models.DeleteEntry{Path: "/lib/absent.mkv", CopySize: int64(len(content)), CopyPartialSHA256: wantDigest}), "/lib")
		assert.Equal(t, content, mustRead2(t, mfs, "/lib/copy.mkv"))

		lfail := &hookLstaterFS{hookFS: hookFS{Fs: mfs}, onLstat: func(string) (os.FileInfo, bool, error) { return nil, true, errors.New("lstat refused") }}
		cleanupGeneratedFilesFS(lfail, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: "/lib/movie.mkv", LinkTarget: "/in/movie.mkv"}), "/lib")
		cleanupGeneratedFilesFS(lfail, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: 3, IdentityModUnix: 1700000000}), "/lib")
		cleanupGeneratedFilesFS(lfail, pinLedgerOp(models.OperationTypeCopy, models.DeleteEntry{Path: "/lib/movie.mkv", CopySize: 3, CopyPartialSHA256: "aa"}), "/lib")

		vdone := false
		vfs, vdonePtr := newVacateVanishFS(mfs, "/lib/movie.mkv")
		cleanupGeneratedFilesFS(vfs, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: mi.Size(), IdentityModUnix: mi.ModTime().Unix()}), "/lib")
		vdone = *vdonePtr
		assert.True(t, vdone)

		mustWriteFile(t, mfs, "/lib/swap.mkv", "vid", 0o644)
		si, err := mfs.Stat("/lib/swap.mkv")
		require.NoError(t, err)
		sfs, sdone := newVacClaimHookFS(mfs, "/lib/swap.mkv", func() {
			require.NoError(t, mfs.Rename("/lib/swap.mkv", "/lib/aside.bin"))
			require.NoError(t, afero.WriteFile(mfs, "/lib/swap.mkv", []byte("foreign swap"), 0o644))
		})
		cleanupGeneratedFilesFS(sfs, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/swap.mkv", IdentitySize: si.Size(), IdentityModUnix: si.ModTime().Unix()}), "/lib")
		require.True(t, *sdone)
		assert.Equal(t, "foreign swap", p3ReadFile(t, mfs, "/lib/swap.mkv"))
	})
	t.Run("planned delete swaps and vanish", func(t *testing.T) {
		const target, aside = "/dst-w161f/lib/w161f-ours.nfo", "/dst-w161f/lib/w161f-aside.bin"
		plant := []byte("foreign occupant")
		base := afero.NewMemMapFs()
		mustWriteFile(t, base, target, "ours", 0o666)
		fs, done := newVacClaimHookFS(base, target, func() {
			require.NoError(t, base.Rename(target, aside))
			require.NoError(t, afero.WriteFile(base, target, plant, 0o666))
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(target, "ours"), "/dst-w161f")
		require.True(t, *done)
		assert.Equal(t, string(plant), p3ReadFile(t, base, target))

		osfs, root := afero.NewOsFs(), t.TempDir()
		t1 := filepath.Join(root, "lib", "pre.nfo")
		mustWriteFile(t, osfs, t1, string(plant), 0o666)
		_, pd := newVacClaimHookFS(osfs, t1, func() { t.Error("unexpected claim") })
		cleanupGeneratedFilesFS(osfs, plannedDeleteOp(t1, "ours"), root)
		assert.False(t, *pd)

		for _, shift := range []bool{false, true} {
			t2, a2 := filepath.Join(root, "lib", fmt.Sprintf("m-%v.nfo", shift)), filepath.Join(root, "lib", fmt.Sprintf("a-%v.bin", shift))
			mustWriteFile(t, osfs, t2, "ours", 0o666)
			adm, err := osfs.Stat(t2)
			require.NoError(t, err)
			pb := plant
			if shift {
				pb = []byte("OURS")
			}
			f2, d2 := newVacClaimHookFS(osfs, t2, func() {
				require.NoError(t, osfs.Rename(t2, a2))
				require.NoError(t, afero.WriteFile(osfs, t2, pb, 0o666))
				if shift {
					sh := adm.ModTime().Add(2 * time.Hour)
					require.NoError(t, osfs.Chtimes(t2, sh, sh))
				}
			})
			cleanupGeneratedFilesFS(f2, plannedDeleteOp(t2, "ours"), root)
			require.True(t, *d2)
			assert.Equal(t, string(pb), p3ReadFile(t, osfs, t2))
		}

		t3, a3 := filepath.Join(root, "lib", "dev.nfo"), filepath.Join(root, "lib", "dev-a.bin")
		mustWriteFile(t, osfs, t3, "ours", 0o666)
		ad3, err := osfs.Stat(t3)
		require.NoError(t, err)
		if _, _, ok := restoreSourceIdentity(ad3); ok {
			var pi os.FileInfo
			f3, d3 := newVacClaimHookFS(osfs, t3, func() {
				require.NoError(t, osfs.Rename(t3, a3))
				require.NoError(t, afero.WriteFile(osfs, t3, []byte("ours"), 0o666))
				require.NoError(t, osfs.Chtimes(t3, ad3.ModTime(), ad3.ModTime()))
				pi, err = osfs.Stat(t3)
				require.NoError(t, err)
			})
			cleanupGeneratedFilesFS(f3, plannedDeleteOp(t3, "ours"), root)
			cur, _ := osfs.Stat(t3)
			assert.True(t, *d3 && os.SameFile(pi, cur))
		}

		vbase := afero.NewMemMapFs()
		mustWriteFile(t, vbase, "/dst-w161v/lib/ours.nfo", "ours", 0o666)
		vf, vd := newVacateVanishFS(vbase, "/dst-w161v/lib/ours.nfo")
		cleanupGeneratedFilesFS(vf, plannedDeleteOp("/dst-w161v/lib/ours.nfo", "ours"), "/dst-w161v")
		require.True(t, *vd)
		statOrMissing(t, vbase, "/dst-w161v/lib/ours.nfo", false)
	})
	t.Run("move back edge cases", func(t *testing.T) {
		base, root := afero.NewOsFs(), t.TempDir()
		src, dst, pinned := filepath.Join(root, "src", "cd2.mp4"), filepath.Join(root, "dst", "lib", "cd2.mp4"), filepath.Join(root, "dst", "lib", "cd2.srt")
		mustWriteFile(t, base, dst, "moved", 0o666)
		mustWriteFile(t, base, pinned, "pin", 0o666)
		require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o777))
		planted := false
		cleanupGeneratedFilesFS(&hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
			if !planted && filepath.Clean(name) == filepath.Clean(pinned) {
				planted = true
				_ = afero.WriteFile(base, src, []byte("occ"), 0o666)
			}
			return base.Open(name)
		}}, &models.BatchFileOperation{OperationType: models.OperationTypeMove, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			PlannedDeletes: []models.DeleteEntry{{Path: pinned, SHA256: sha256HexOf([]byte("pin"))}},
			MoveBack:       []models.FileMove{{OriginalPath: src, NewPath: dst}},
		})}, filepath.Join(root, "dst"))
		require.True(t, planted && p3ReadFile(t, base, src) == "occ" && p3ReadFile(t, base, dst) == "moved")

		mfs := afero.NewMemMapFs()
		mustWriteFile(t, mfs, "/src/cd2.mp4", "re-edit", 0o666)
		mustWriteFile(t, mfs, "/dst/cd2.mp4", "part2", 0o666)
		mustWriteFile(t, mfs, "/dst/cd3.mp4", "part3", 0o666)
		cleanupGeneratedFilesFS(mfs, &models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "/src/never.mp4", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{
			{OriginalPath: "", NewPath: "/dst/cd4.mp4"},
			{OriginalPath: "/src/cd2.mp4", NewPath: "/dst/cd2.mp4"},
			{OriginalPath: "/src/never.mp4", NewPath: ""},
			{OriginalPath: "/src/cd3.mp4", NewPath: "/dst/cd3.mp4"},
		}})}, "/dst")
		assert.Equal(t, "re-edit", p3ReadFile(t, mfs, "/src/cd2.mp4"))
		assert.Equal(t, "part3", p3ReadFile(t, mfs, "/src/cd3.mp4"))
	})
}

func TestRevertCleanupNoFollowRealSymlinks(t *testing.T) {
	root, fs, repo := t.TempDir(), afero.NewOsFs(), newP3OpRepo()
	srcDir, dstDir := filepath.Join(root, "src"), filepath.Join(root, "dst", "lib", "W161G-001")
	videoSource, videoTarget := filepath.Join(srcDir, "W161G-001.mkv"), filepath.Join(dstDir, "W161G-001.mkv")
	siblingSource, siblingTarget := filepath.Join(srcDir, "W161G-001-cd2.mp4"), filepath.Join(dstDir, "W161G-001-cd2.mp4")
	mustWriteFile(t, fs, videoTarget, "video", 0o666)
	mustWriteFile(t, fs, siblingTarget, "part two", 0o666)
	require.NoError(t, os.MkdirAll(srcDir, 0o777))
	mustSymlink(t, filepath.Join(srcDir, "gone.mp4"), siblingSource)
	stray, strayVictim := filepath.Join(dstDir, "stray.nfo"), filepath.Join(root, "victim.nfo")
	mustWriteFile(t, fs, strayVictim, "stray", 0o666)
	mustSymlink(t, strayVictim, stray)
	op := mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-w161g", MovieID: "W161G-001", OriginalPath: videoSource, NewPath: videoTarget,
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			PlannedDeletes: []models.DeleteEntry{{Path: siblingTarget, SHA256: sha256HexOf([]byte("part two"))}, {Path: stray, SHA256: sha256HexOf([]byte("stray"))}},
			MoveBack:       []models.FileMove{{OriginalPath: siblingSource, NewPath: siblingTarget}},
		}),
	})
	res, err := NewReverter(fs, repo).RevertBatch(context.Background(), op.BatchJobID)
	require.True(t, err == nil && res.Succeeded == 1)
	assert.Equal(t, "part two", mustReadOSFile(t, siblingTarget))
	assert.Equal(t, "stray", mustReadOSFile(t, strayVictim))
	assert.Equal(t, "video", mustReadOSFile(t, videoSource))
}

func TestCleanupEmptyDirDownwardFSW24(t *testing.T) {
	probe := func(base afero.Fs, failPath string) (*hookFS, *[]string) {
		var removed []string
		return &hookFS{Fs: base, onRemove: func(name string) error {
			clean := filepath.Clean(name)
			removed = append(removed, clean)
			if failPath != "" && clean == filepath.Clean(failPath) {
				return errors.New("w24 remove failure")
			}
			return base.Remove(name)
		}}, &removed
	}
	base := afero.NewMemMapFs()
	leaf := filepath.Join(string(filepath.Separator), "w24-rm", "parent", "leaf")
	require.NoError(t, base.MkdirAll(leaf, 0o755))
	fs, removed := probe(base, filepath.Dir(leaf))
	cleanupEmptyDirDownwardFS(fs, leaf, filepath.Join(string(filepath.Separator), "w24-rm"))
	require.Equal(t, []string{filepath.Clean(leaf), filepath.Clean(filepath.Dir(leaf))}, *removed)
	top := filepath.Join(string(filepath.Separator), "w24-root")
	l2 := filepath.Join(top, "a", "b")
	require.NoError(t, base.MkdirAll(l2, 0o755))
	fs2, rem2 := probe(base, "")
	cleanupEmptyDirDownwardFS(fs2, l2, "")
	require.Equal(t, []string{filepath.Clean(l2), filepath.Clean(filepath.Dir(l2)), filepath.Clean(top)}, *rem2)
}

func TestRestoreReplacementJournalW15_MarkerClaimErrorFailsClosed(t *testing.T) {
	base, repo := afero.NewMemMapFs(), newP3OpRepo()
	op, dest := (&p3Fixture{fs: base, repo: repo}).addAppliedOp(t, "job-w15", "W15-ERROR", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	markerErr := errors.New("w15 marker claim wedged")
	_, err := NewReverter(&hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.HasSuffix(filepath.ToSlash(name), fsutil.ReplacementBusySuffix) {
			return nil, markerErr
		}
		return base.OpenFile(name, flag, perm)
	}}, repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, markerErr)
	require.Equal(t, "new", p3ReadFile(t, base, dest))
	statOrMissing(t, base, dest+".dlbak.a", true)
}

type w23bRestoreGateFs struct {
	afero.Fs
	firstBackupOpen, releaseFirst chan struct{}
	primarySource, primaryTarget  string
	mu                            sync.Mutex
	blocked                       bool
	backupOpens, primaryMoves     int
}

func (f *w23bRestoreGateFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if strings.Contains(filepath.ToSlash(name), ".dlbak.") && !strings.Contains(filepath.ToSlash(name), backupQuarantineSuffix) {
		f.mu.Lock()
		f.backupOpens++
		block := !f.blocked
		if block {
			f.blocked = true
			close(f.firstBackupOpen)
		}
		f.mu.Unlock()
		if block {
			<-f.releaseFirst
		}
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *w23bRestoreGateFs) Rename(oldpath, newpath string) error {
	f.mu.Lock()
	if oldpath == f.primarySource && newpath == f.primaryTarget {
		f.primaryMoves++
	}
	f.mu.Unlock()
	return f.Fs.Rename(oldpath, newpath)
}

func waitForW23BRevertWaiter(t *testing.T, id uint) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	key := fmt.Sprintf("rev-op:%d", id)
	for {
		revertOperationLocks.mu.Lock()
		active := revertOperationLocks.active[key]
		revertOperationLocks.mu.Unlock()
		if active >= 2 {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("second revert did not wait on the operation lock")
		default:
			runtime.Gosched()
		}
	}
}

func waitForW26(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal(msg)
	}
}

func newW23BSingleDestinationOp(t *testing.T, fs afero.Fs, repo *p3OpRepo) (*models.BatchFileOperation, string) {
	t.Helper()
	newPath, dest := "/dst/W23B-SINGLE/W23B-SINGLE.mkv", "/dst/W23B-SINGLE/poster.jpg"
	backup := dest + ".dlbak.3333333333333333"
	mustWriteFile(t, fs, newPath, "video", config.FilePerm)
	mustWriteFile(t, fs, dest, "new", config.FilePerm)
	mustWriteFile(t, fs, backup, "old", config.FilePerm)
	return mustCreateOp(t, repo, &models.BatchFileOperation{
		BatchJobID: "job-w23b-single", MovieID: "W23B-SINGLE", OriginalPath: "/src/W23B-SINGLE.mkv", NewPath: newPath,
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}),
	}), dest
}

func TestW23BSerializationAndRefresh(t *testing.T) {
	t.Run("serializes operation", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		newPath, dests := "/dst/W23B/W23B.mkv", []string{"/dst/W23B/poster.jpg", "/dst/W23B/fanart.jpg"}
		backups := []string{dests[0] + ".dlbak.1111111111111111", dests[1] + ".dlbak.2222222222222222"}
		mustWriteFile(t, base, newPath, "video", config.FilePerm)
		for i, d := range dests {
			mustWriteFile(t, base, d, "new", config.FilePerm)
			mustWriteFile(t, base, backups[i], "old", config.FilePerm)
		}
		op := mustCreateOp(t, repo, &models.BatchFileOperation{
			BatchJobID: "job-w23b", MovieID: "W23B", OriginalPath: "/src/W23B.mkv", NewPath: newPath,
			OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
				{Destination: dests[0], Backup: backups[0], DestSeq: 1, Installed: true},
				{Destination: dests[1], Backup: backups[1], DestSeq: 1, Installed: true},
			}}),
		})
		fs := &w23bRestoreGateFs{Fs: base, firstBackupOpen: make(chan struct{}), releaseFirst: make(chan struct{}), primarySource: op.NewPath, primaryTarget: op.OriginalPath}
		first, second := *op, *op
		var wg sync.WaitGroup
		results, errs := make([]*RevertFileResult, 2), make([]error, 2)
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[0], errs[0] = NewReverter(fs, repo).revertFile(context.Background(), &first)
		}()
		waitForW26(t, fs.firstBackupOpen, "first revert gate")
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[1], errs[1] = NewReverter(fs, repo).revertFile(context.Background(), &second)
		}()
		waitForW23BRevertWaiter(t, op.ID)
		close(fs.releaseFirst)
		wg.Wait()
		require.NoError(t, errs[0])
		require.Equal(t, models.RevertOutcomeReverted, results[0].Outcome)
		require.ErrorIs(t, errs[1], ErrBatchAlreadyReverted)
		fs.mu.Lock()
		require.True(t, fs.primaryMoves == 1 && fs.backupOpens == 4)
		fs.mu.Unlock()
	})
	t.Run("late fresh status and already consumed", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest := newW23BSingleDestinationOp(t, base, repo)
		stale := *op
		require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
		require.NoError(t, base.Remove(dest+".dlbak.3333333333333333"))
		fresh, _ := repo.FindByID(context.Background(), op.ID)
		gf, _ := models.ParseGeneratedFiles(fresh.GeneratedFiles)
		entry := gf.Replacements[0]
		gf.Replacements, fresh.RevertStatus = nil, models.RevertStatusReverted
		fresh.GeneratedFiles = models.MarshalLedgerJSON(gf)
		require.NoError(t, repo.Update(context.Background(), fresh))
		fs := &w23bRestoreGateFs{Fs: base, firstBackupOpen: make(chan struct{}), releaseFirst: make(chan struct{}), primarySource: stale.NewPath, primaryTarget: stale.OriginalPath}
		res, err := NewReverter(fs, repo).revertFile(context.Background(), &stale)
		require.True(t, errors.Is(err, ErrBatchAlreadyReverted) && res == nil && fs.primaryMoves == 0)
		require.NoError(t, NewReverter(base, repo).consumeReplacementEntry(context.Background(), &stale, entry))
	})
	t.Run("holds busy and journal locks", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		op, dest := newW23BSingleDestinationOp(t, base, baseRepo)
		entered, release, busyHeld := make(chan struct{}), make(chan struct{}), false
		var once sync.Once
		repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			once.Do(func() {
				_, err := base.Stat(fsutil.ReplacementBusyPath(dest))
				busyHeld = err == nil
				close(entered)
				<-release
			})
			return baseRepo.UpdateJournalInTx(ctx, id, fn)
		}}
		done := make(chan error, 1)
		go func() {
			_, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
			done <- err
		}()
		waitForW26(t, entered, "restore journal persistence")
		require.True(t, busyHeld)
		acquired := make(chan struct{})
		go func() { rel := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID)); close(acquired); rel() }()
		select {
		case <-acquired:
			t.Fatal("journal lock released early")
		case <-time.After(40 * time.Millisecond):
		}
		close(release)
		require.NoError(t, <-done)
		waitForW26(t, acquired, "journal lock waiter")
	})
	t.Run("fresh row and waiter refresh failures", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fn   func(*p3OpRepo, context.Context, uint) (*models.BatchFileOperation, error)
			want string
		}{
			{"find error", func(*p3OpRepo, context.Context, uint) (*models.BatchFileOperation, error) {
				return nil, errors.New("fresh unavailable")
			}, "fresh unavailable"},
			{"nil row", func(*p3OpRepo, context.Context, uint) (*models.BatchFileOperation, error) { return nil, nil }, "row not found"},
			{"malformed row", func(b *p3OpRepo, ctx context.Context, id uint) (*models.BatchFileOperation, error) {
				row, err := b.FindByID(ctx, id)
				if err == nil {
					row.GeneratedFiles = `{"replacements":broken`
				}
				return row, err
			}, "failed to re-parse journal"},
		} {
			base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
			op, _ := newW23BSingleDestinationOp(t, base, baseRepo)
			_, err := NewReverter(base, &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
				return tc.fn(baseRepo, ctx, id)
			}}).restoreReplacementJournal(context.Background(), op)
			require.ErrorContains(t, err, tc.want)
		}
		for _, tc := range []struct {
			name string
			err  error
			want string
		}{
			{"find", errors.New("waiter unavailable"), "after acquiring revert lock"},
			{"nil", nil, "row not found"},
		} {
			oldLocks := revertOperationLocks
			revertOperationLocks = newOperationRevertLockRegistry()
			op := &models.BatchFileOperation{ID: 23000 + uint(len(tc.name)), RevertStatus: models.RevertStatusApplied}
			release, _ := revertOperationLocks.acquire(fmt.Sprintf("rev-op:%d", op.ID))
			done := make(chan error, 1)
			go func() {
				_, err := NewReverter(afero.NewMemMapFs(), &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) { return nil, tc.err }}).revertFile(context.Background(), op)
				done <- err
			}()
			waitForW23BRevertWaiter(t, op.ID)
			release()
			revertOperationLocks = oldLocks
			require.ErrorContains(t, <-done, tc.want)
		}
	})
}

type w26RevertCalls struct {
	mu                    sync.Mutex
	primary, cleanup, nfo int
}

func (c *w26RevertCalls) revertPrimaryFile(context.Context, *models.BatchFileOperation) (*RevertFileResult, error) {
	c.mu.Lock()
	c.primary++
	c.mu.Unlock()
	return nil, nil
}
func (c *w26RevertCalls) cleanupGeneratedFiles(*models.BatchFileOperation, string) {
	c.mu.Lock()
	c.cleanup++
	c.mu.Unlock()
}
func (c *w26RevertCalls) cleanupEmptyDir(string, string) {}
func (c *w26RevertCalls) restoreNFO(context.Context, *models.BatchFileOperation, bool) (string, *RevertFileResult) {
	c.mu.Lock()
	c.nfo++
	c.mu.Unlock()
	return "", nil
}

func TestRevertW26_PreemptAndFreshJournal(t *testing.T) {
	t.Run("preempt after increment", func(t *testing.T) {
		base, repo := afero.NewMemMapFs(), newP3OpRepo()
		anchor := "/src/W26-26001/W26-26001.mkv"
		mustWriteFile(t, base, anchor, "video", config.FilePerm)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{
			ID: 26001, BatchJobID: "job-w26", MovieID: "W26", OriginalPath: anchor, NewPath: anchor,
			OperationType: models.OperationTypeUpdate, NFOSnapshot: "<original/>", NFOPath: "/src/W26-26001/W26-26001.nfo",
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{"/src/W26-26001/g.jpg"}}), RevertStatus: models.RevertStatusApplied,
		})
		calls, locks := &w26RevertCalls{}, newOperationRevertLockRegistry()
		firstInc, relFirst, acquired := make(chan struct{}), make(chan struct{}), make(chan bool, 2)
		var firstGap atomic.Bool
		var relOnce sync.Once
		locks.afterActiveIncrement = func(string) {
			if firstGap.CompareAndSwap(false, true) {
				close(firstInc)
				<-relFirst
			}
		}
		locks.afterAcquire = func(_ string, waited bool) { acquired <- waited }
		oldLocks := revertOperationLocks
		revertOperationLocks = locks
		t.Cleanup(func() { revertOperationLocks = oldLocks; relOnce.Do(func() { close(relFirst) }) })
		r1, r2 := NewReverter(base, repo), NewReverter(base, repo)
		r1.fsReverter, r2.fsReverter = calls, calls
		first, second := *op, *op
		type rc struct {
			r *RevertFileResult
			e error
		}
		d1, d2 := make(chan rc, 1), make(chan rc, 1)
		go func() { r, e := r1.revertFile(context.Background(), &first); d1 <- rc{r, e} }()
		waitForW26(t, firstInc, "gap")
		go func() { r, e := r2.revertFile(context.Background(), &second); d2 <- rc{r, e} }()
		require.True(t, <-acquired)
		require.NoError(t, (<-d2).e)
		relOnce.Do(func() { close(relFirst) })
		require.False(t, <-acquired)
		require.ErrorIs(t, (<-d1).e, ErrBatchAlreadyReverted)
		require.Equal(t, 1, calls.cleanup)
		require.Equal(t, 1, calls.nfo)
	})
	t.Run("fresh journal aborts", func(t *testing.T) {
		base, baseRepo := afero.NewMemMapFs(), newP3OpRepo()
		dest, backup, newPath := "/dst/W26-FRESH/poster.jpg", "/dst/W26-FRESH/poster.jpg.dlbak.0123456789abcdef", "/dst/W26-FRESH/W26-FRESH.mkv"
		mustWriteFile(t, base, newPath, "video", config.FilePerm)
		mustWriteFile(t, base, dest, "new", config.FilePerm)
		mustWriteFile(t, base, backup, "old", config.FilePerm)
		op := mustCreateOp(t, baseRepo, &models.BatchFileOperation{
			BatchJobID: "job-w26-fresh", MovieID: "W26-FRESH", OriginalPath: "/src/W26-FRESH.mkv", NewPath: newPath,
			OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
			GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}),
		})
		var mu sync.Mutex
		count := 0
		calls := &w26RevertCalls{}
		r := NewReverter(base, &hookJournalRepo{BatchFileOperationRepositoryInterface: baseRepo, onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
			mu.Lock()
			count++
			c := count
			mu.Unlock()
			row, err := baseRepo.FindByID(ctx, id)
			if err == nil && c >= 2 {
				row.GeneratedFiles, row.RevertStatus = "", models.RevertStatusReverted
			}
			return row, err
		}})
		r.fsReverter = calls
		stale := *op
		res, err := r.revertFile(context.Background(), &stale)
		require.True(t, errors.Is(err, ErrBatchAlreadyReverted) && res == nil && calls.primary+calls.cleanup+calls.nfo == 0)
	})
}

func TestReverterCoverageW2D_AndW7(t *testing.T) {
	ctx := context.Background()
	t.Run("malformed and phase two", func(t *testing.T) {
		_, err := (&Reverter{fs: afero.NewMemMapFs(), batchFileOpRepo: newP3OpRepo()}).restoreReplacementJournal(ctx, &models.BatchFileOperation{ID: 101, GeneratedFiles: `{"replacements":broken`})
		require.ErrorContains(t, err, "failed to parse replacement journal")
		dest := "/out/W2D-PHASE/poster.jpg"
		blocker := models.BatchFileOperation{ID: 202, MovieID: "W2D-BLOCKER", RevertStatus: models.RevertStatusApplied, GeneratedFiles: covW2DJournal(t, dest, dest+".dlbak.fedcba9876543210", 2)}
		calls := 0
		repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			calls++
			if calls == 1 {
				return nil, nil
			}
			return []models.BatchFileOperation{blocker}, nil
		}}
		var newer *NewerAppliedDestError
		_, err = (&Reverter{fs: afero.NewMemMapFs(), batchFileOpRepo: repo}).restoreReplacementJournal(ctx, &models.BatchFileOperation{ID: 201, GeneratedFiles: covW2DJournal(t, dest, dest+".dlbak.0123456789abcdef", 1)})
		require.ErrorAs(t, err, &newer)
		require.Equal(t, 2, calls)
	})
	t.Run("sweep malformed retry and startup", func(t *testing.T) {
		(&Reverter{}).sweepJournaledDestinations(ctx, nil)
		(&Reverter{sweeper: &ReplacementSweeper{}}).sweepJournaledDestinations(ctx, []models.BatchFileOperation{{GeneratedFiles: `{"replacements":broken`}})
		broken := &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindOperationsWithReplacements: func(context.Context) ([]models.BatchFileOperation, error) { return nil, errors.New("idx unavailable") }}
		(&Reverter{sweeper: NewReplacementSweeper(afero.NewMemMapFs(), broken)}).sweepJournaledDestinations(ctx, []models.BatchFileOperation{{GeneratedFiles: covW2DJournal(t, "/out/W2D/p.jpg", "/out/W2D/p.jpg.dlbak.0123456789abcdef", 1)}})
		SweepOnStartup(afero.NewMemMapFs(), broken)
		require.NoError(t, (&Reverter{batchFileOpRepo: &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return []models.BatchFileOperation{{ID: 402, RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{"replacements":broken`}}, nil
		}}}).checkDestBlocking(ctx, &models.BatchFileOperation{ID: 401, RevertStatus: models.RevertStatusApplied}, "/out/W2D/p.jpg", 1))
		require.Zero(t, maxJournalSeq(&models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}))
		calls := 0
		outcomes := (&Reverter{}).revertOperations(ctx, []models.BatchFileOperation{{ID: 501}}, func(_ context.Context, got *models.BatchFileOperation) (*RevertFileResult, error) {
			calls++
			if calls == 1 {
				return (&RevertFileResult{OperationID: got.ID}).withRetryable(&NewerAppliedDestError{}), nil
			}
			return nil, errors.New("retry system failure")
		})
		require.True(t, calls == 2 && outcomes[0].Error == "retry system failure")
	})
	t.Run("w7 restore stage symlink retry", func(t *testing.T) {
		dir, base := t.TempDir(), afero.NewOsFs()
		dest, backup, victim, link := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.0123456789abcdef"), filepath.Join(dir, "victim.bin"), filepath.Join(dir, "poster.jpg.rstr.1")
		mustWriteFile(t, base, victim, "victim-bytes", 0o644)
		mustWriteFile(t, base, dest, "current", 0o644)
		mustWriteFile(t, base, backup, "restored", 0o644)
		mustSymlink(t, victim, link)
		prev := restoreCopyNonce.Load()
		restoreCopyNonce.Store(0)
		t.Cleanup(func() { restoreCopyNonce.Store(prev) })
		var renamedFrom string
		require.NoError(t, copyRestoreBytes(&hookFS{Fs: base, onRename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) {
				renamedFrom = oldname
			}
			return base.Rename(oldname, newname)
		}}, backup, dest))
		require.Equal(t, dest+".rstr.2", renamedFrom)
		require.Equal(t, "victim-bytes", p3ReadFile(t, base, victim))
		require.Equal(t, "restored", p3ReadFile(t, base, dest))
	})
}

func TestRecoverInPlaceMoveAnchorAndCleanup(t *testing.T) {
	for _, state := range []string{"directory-landed", "scratch-live", "source-retained", "invalid-ledger", "no-live-intent"} {
		fs, root := afero.NewMemMapFs(), t.TempDir()
		original, scratch, landed := filepath.Join(root, "incoming", "video.mkv"), filepath.Join(root, "scratch", "video.mkv"), filepath.Join(root, "renamed", "video.mkv")
		for _, d := range []string{filepath.Dir(original), filepath.Dir(scratch), filepath.Dir(landed)} {
			require.NoError(t, fs.MkdirAll(d, 0o755))
		}
		op := &models.BatchFileOperation{
			OriginalPath: original, NewPath: scratch, OriginalDirPath: filepath.Dir(original), InPlaceRenamed: true, OperationType: models.OperationTypeMove,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "unrelated", NewPath: landed}, {OriginalPath: original}, {OriginalPath: original, NewPath: filepath.Dir(landed)}, {OriginalPath: original, NewPath: landed}}}),
		}
		switch state {
		case "directory-landed":
			mustWriteFile(t, fs, landed, "owned", 0o644)
		case "scratch-live":
			mustWriteFile(t, fs, scratch, "owned", 0o644)
		case "source-retained":
			mustWriteFile(t, fs, original, "retained", 0o644)
			mustWriteFile(t, fs, landed, "unexecuted", 0o644)
		case "invalid-ledger":
			op.GeneratedFiles = "{"
		}
		NewReverter(fs, nil).recoverInPlaceMoveAnchor(op)
		want := scratch
		if state == "directory-landed" {
			want = landed
		}
		require.Equal(t, want, op.NewPath, state)
	}
	fs, root := afero.NewMemMapFs(), t.TempDir()
	current, original, outside := filepath.Join(root, "renamed"), filepath.Join(root, "incoming"), filepath.Join(root, "outside.nfo")
	for p, body := range map[string]string{filepath.Join(original, "video-original.mkv"): "video", filepath.Join(original, "video.nfo"): "gen", filepath.Join(original, "pinned.jpg"): "pin", filepath.Join(original, "video.en.srt"): "sub", outside: "out"} {
		mustWriteFile(t, fs, p, body, 0o644)
	}
	cleanupGeneratedFilesFS(fs, &models.BatchFileOperation{
		OperationType: models.OperationTypeMove, OriginalPath: filepath.Join(original, "video-original.mkv"), NewPath: filepath.Join(current, "video.mkv"), OriginalDirPath: original, InPlaceRenamed: true,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Delete: []string{"", filepath.Join(current, "video.nfo"), outside}, PlannedDeletes: []models.DeleteEntry{{Path: filepath.Join(current, "pinned.jpg"), SHA256: sha256HexOf([]byte("pin"))}},
			MoveBack: []models.FileMove{{OriginalPath: filepath.Join(original, "video-original.en.srt"), NewPath: filepath.Join(current, "video.en.srt")}},
		}),
	}, root)
	for _, p := range []string{filepath.Join(original, "video.nfo"), filepath.Join(original, "pinned.jpg"), filepath.Join(original, "video.en.srt"), outside} {
		statOrMissing(t, fs, p, false)
	}
	statOrMissing(t, fs, filepath.Join(original, "video-original.en.srt"), true)
}

func TestRevertBatchPermissionFailurePreservesLastValidLocation(t *testing.T) {
	for _, stage := range []string{"directory rename", "file within renamed directory", "ordinary move"} {
		t.Run(stage, func(t *testing.T) {
			ctx, base, store := context.Background(), afero.NewMemMapFs(), newPermissionContractStore(t)
			root := string(filepath.Separator)
			currentDir, originalDir := filepath.Join(root, "library", "organized"), filepath.Join(root, "library", "original")
			if stage == "ordinary move" {
				originalDir = filepath.Join(root, "incoming", "original")
			}
			generatedPath := filepath.Join(currentDir, "generated.nfo")
			op := &models.BatchFileOperation{
				BatchJobID: "permission-contract", MovieID: "SYNTH-001", OriginalPath: filepath.Join(originalDir, "original.mkv"), NewPath: filepath.Join(currentDir, "organized.mkv"),
				OperationType: models.OperationTypeMove, InPlaceRenamed: stage != "ordinary move", RevertStatus: models.RevertStatusApplied,
				GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{generatedPath}}),
			}
			if op.InPlaceRenamed {
				op.OriginalDirPath = originalDir
			}
			createTestFile(t, base, op.NewPath, "bytes")
			createTestFile(t, base, generatedPath, "gen")
			require.NoError(t, base.MkdirAll(filepath.Dir(originalDir), 0o755))
			require.NoError(t, store.repo.Create(ctx, op))
			fault, wantRenames := currentDir, [][2]string{{currentDir, originalDir}}
			if stage == "file within renamed directory" {
				moved := filepath.Join(originalDir, filepath.Base(op.NewPath))
				fault, wantRenames = moved, append(wantRenames, [2]string{moved, op.OriginalPath}, [2]string{originalDir, currentDir})
			} else if stage == "ordinary move" {
				fault, wantRenames = op.NewPath, [][2]string{{op.NewPath, op.OriginalPath}}
			}
			fs := &permissionContractFS{Fs: base, renameFailure: filepath.Clean(fault)}
			result, err := NewReverter(fs, store.repo).RevertBatch(ctx, op.BatchJobID)
			require.True(t, err == nil && result.Failed == 1 && result.Outcomes[0].Reason == models.RevertReasonAccessDenied)
			require.Equal(t, wantRenames, fs.renames)
			require.Empty(t, fs.removals)
			row := store.reopenRow(t, op.ID)
			require.True(t, row.RevertStatus == models.RevertStatusFailed && row.RevertedAt == nil)
			requireOnlyUndoAdmissionChanged(t, op.GeneratedFiles, row.GeneratedFiles)
		})
	}
}

func TestReverterPendingAndRearmLegs(t *testing.T) {
	mk := func(t *testing.T, f *p3Fixture, id, kind string, destB, backupB []byte) (*models.BatchFileOperation, string, string) {
		dir := "/dst/" + id
		dest, backup := dir+"/poster.jpg", dir+"/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, f.fs, dir+"/"+id+".mkv", "v", config.FilePerm)
		if destB != nil {
			mustWriteFile(t, f.fs, dest, string(destB), config.FilePerm)
		}
		if backupB != nil {
			mustWriteFile(t, f.fs, backup, string(backupB), config.FilePerm)
		}
		entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1}
		require.True(t, entry.SetRestorePending(kind))
		return mustCreateOp(t, f.repo, &models.BatchFileOperation{BatchJobID: "job-w19k", MovieID: id, OriginalPath: "/src/" + id + ".mkv", NewPath: dir + "/" + id + ".mkv", OperationType: models.OperationTypeMove, GeneratedFiles: singleRepLedger(entry), RevertStatus: models.RevertStatusApplied}), dest, backup
	}
	t.Run("w19 pending kinds", func(t *testing.T) {
		f := newP3Fixture()
		op, dest, backup := mk(t, f, "OCC", models.RestorePendingKindRearmRefused, []byte("old"), []byte("foreign"))
		restored, err := NewReverter(f.fs, f.repo).restoreReplacementJournal(context.Background(), op)
		require.True(t, err == nil && restored[dest] && len(readReplacements(t, f.repo, op.ID)) == 0 && p3ReadFile(t, f.fs, backup) == "foreign")
		op2, _, _ := mk(t, f, "NODEST", models.RestorePendingKindRearmRefused, nil, []byte("foreign"))
		_, err = NewReverter(f.fs, f.repo).restoreReplacementJournal(context.Background(), op2)
		require.ErrorContains(t, err, "destination unreadable")
		op3, _, _ := mk(t, f, "CFAIL", models.RestorePendingKindRearmRefused, []byte("old"), []byte("foreign"))
		ce := errors.New("w19k wedged")
		_, err = NewReverter(f.fs, &w18TxFailRepo{p3OpRepo: f.repo, fail: map[int]error{1: ce}}).restoreReplacementJournal(context.Background(), op3)
		require.ErrorIs(t, err, ce)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, f.repo, op3.ID)[0].PendingKind())
		op4, d4 := f.addAppliedOp(t, "job-w19k", "MARK", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		_, err = NewReverter(&w15BackupRaceFs{Fs: f.fs, target: d4 + ".dlbak.a", foreign: []byte("foreign")}, &w18TxFailRepo{p3OpRepo: f.repo, fail: map[int]error{1: ce}}).restoreReplacementJournal(context.Background(), op4)
		require.ErrorIs(t, err, ce)
		require.Equal(t, models.RestorePendingKindRearmRefused, readReplacements(t, f.repo, op4.ID)[0].RestorePendingKind)
	})
	t.Run("w18c w20 classifier and sweep pending", func(t *testing.T) {
		f := newP3Fixture()
		op, dest := f.addAppliedOp(t, "job-w18c", "W18C", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		ce, me := errors.New("consume wedged"), errors.New("marker wedged")
		repo := &w18TxFailRepo{p3OpRepo: f.repo, fail: map[int]error{1: ce, 2: me}}
		logs := captureLogs(t)
		_, err := NewReverter(&w15BackupRaceFs{Fs: f.fs, target: dest + ".dlbak.a", foreign: []byte("foreign")}, repo).restoreReplacementJournal(context.Background(), op)
		require.True(t, errors.Is(err, ce) && !errors.Is(err, me) && strings.Contains(logs.String(), "restore-pending persistence failed"))
		for _, e := range []error{errors.New("open"), fmt.Errorf("s: %w", os.ErrNotExist), fmt.Errorf("i: %w", fsutil.ErrPublishCollision), fmt.Errorf("u: %w", fsutil.ErrPublishNoReplaceUnsupported), fmt.Errorf("l: %w", fsutil.ErrPublishNoReplaceLinkFailed), fmt.Errorf("m: %w", fsutil.ErrStagedIdentityMismatch), errors.New("chtimes")} {
			require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(e))
		}
		require.Equal(t, models.RestorePendingKindClean, rearmPendingKind(fmt.Errorf("i: %w", fsutil.ErrPublishCompleted)))
		require.True(t, rearmOccupiedClass(fmt.Errorf("i: %w", fsutil.ErrPublishCollision)))
		require.False(t, rearmOccupiedClass(fmt.Errorf("i: %w", fsutil.ErrPublishCompleted)))
		op2, _ := f.addAppliedOp(t, "job-w20", "W20-CT", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
		_, err = NewReverter(&hookFS{Fs: f.fs, onChtimes: func(name string, a, m time.Time) error {
			if strings.Contains(name, rearmStagingSuffix+".") {
				return errors.New("re-arm chtimes wedged")
			}
			return f.fs.Chtimes(name, a, m)
		}}, &w18TxFailRepo{p3OpRepo: f.repo, fail: map[int]error{1: ce}}).restoreReplacementJournal(context.Background(), op2)
		require.True(t, errors.Is(err, ce) && readReplacements(t, f.repo, op2.ID)[0].PendingKind() == models.RestorePendingKindRearmRefused)
		base, baseRepo, ctx := afero.NewMemMapFs(), newP3OpRepo(), context.Background()
		sd, sb := "/out/W20-RPR/poster.jpg", "/out/W20-RPR/poster.jpg.dlbak."+p3HexA
		mustWriteFile(t, base, sd, "old", 0o644)
		mustWriteFile(t, base, sb, "old", 0o644)
		sop := w19PendingSweepRow(t, baseRepo, "W20-RPR", sd, sb, true, models.RestorePendingKindClean)
		srepo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: errors.New("cleanup wedged")}}
		sw := NewReplacementSweeper(newW8RearmFailFS(base), srepo)
		require.False(t, sw.retryPendingRemoval(ctx, sop.ID, sb, sd, sweepSlash(sb)))
		k, ok := sw.pendingRemovalKind(sweepSlash(sb))
		require.True(t, ok && k == models.RestorePendingKindRearmRefused)
		srepo.fail = nil
		require.True(t, sw.retryPendingRemoval(ctx, sop.ID, sb, sd, sweepSlash(sb)))
	})
}

func TestRevertPendingMoveIntentAndSymlinkPresence(t *testing.T) {
	t.Run("dangling symlink source conflict and noop", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		src, dst := filepath.Join(dir, "src", "ABC-123.mp4"), filepath.Join(dir, "dst", "lib", "ABC-123.mp4")
		require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o777))
		mustWriteFile(t, fs, dst, "moved bytes", 0o666)
		require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), src))
		op := &models.BatchFileOperation{ID: 811, MovieID: "ABC-123", OriginalPath: src, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: src, NewPath: dst}}})}
		ops := map[uint]*models.BatchFileOperation{811: op}
		txCalls := map[uint]int{}
		var statusCalls []string
		mr := &stubOpRepo{
			findByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
				row, ok := ops[id]
				require.True(t, ok, "unexpected FindByID(%d)", id)
				return row, nil
			},
			updateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
				row, ok := ops[id]
				require.True(t, ok, "unexpected UpdateJournalInTx(%d)", id)
				txCalls[id]++
				return undoAdmissionHandler(t, row)(ctx, id, fn)
			},
			updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				statusCalls = append(statusCalls, fmt.Sprintf("%d:%s", id, status))
				return nil
			},
		}
		r := NewReverter(fs, mr)
		res, err := r.revertFile(context.Background(), op)
		require.True(t, err == nil && res.Reason == models.RevertReasonDestinationConflict)
		require.NoError(t, os.Remove(src))
		op.NewPath, op.RevertStatus = "", models.RevertStatusApplied
		res, err = r.revertFile(context.Background(), op)
		require.True(t, err == nil && res.Outcome == models.RevertOutcomeReverted)

		s2 := filepath.Join(dir, "src", "NOOP.mp4")
		require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), s2))
		op2 := &models.BatchFileOperation{ID: 810, MovieID: "NOOP", OriginalPath: s2, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: s2, NewPath: dst}}})}
		ops[810] = op2
		res, err = r.revertFile(context.Background(), op2)
		require.True(t, err == nil && res.Reason == models.RevertReasonAnchorMissing)
		_, err = r.revertFile(context.Background(), op2)
		assert.ErrorIs(t, err, ErrBatchAlreadyReverted)
		assert.Equal(t, map[uint]int{811: 2, 810: 1}, txCalls)
		assert.Equal(t, []string{"811:failed", "811:reverted", "810:noop"}, statusCalls)
	})
	t.Run("busy destination retains then retries", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		src, dst, backup := "/src/ABC-123.mp4", "/dst/lib/ABC-123.mp4", "/dst/lib/ABC-123.mp4.dlbak.0123456789abcdef"
		mustWriteFile(t, fs, src, "video", config.FilePerm)
		mustWriteFile(t, fs, backup, "prior", config.FilePerm)
		op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "pending-rep", MovieID: "ABC-123", OriginalPath: src, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: src, NewPath: dst}}, Replacements: []models.ReplacementEntry{{Destination: dst, Backup: backup, DestSeq: 1}}})})
		release, err := fsutil.AcquireReplacementBusy(fs, dst)
		require.NoError(t, err)
		res, err := NewReverter(fs, repo).revertFile(t.Context(), op)
		require.True(t, err == nil && res.Outcome == models.RevertOutcomeFailed && strings.Contains(res.Error, "busy"))
		release()
		res, err = NewReverter(fs, repo).revertFile(t.Context(), op)
		require.True(t, err == nil && res.Outcome == models.RevertOutcomeSkipped && p3ReadFile(t, fs, dst) == "prior")
	})
	t.Run("w12 dangling symlink dest", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink privilege")
		}
		for _, failRemove := range []bool{true, false} {
			root, osfs, repo := t.TempDir(), afero.NewOsFs(), newP3OpRepo()
			dest, backup := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.jpg.dlbak."+p3HexA)
			require.NoError(t, os.Symlink(filepath.Join(root, "purged.bin"), dest))
			mustWriteFile(t, osfs, backup, "pre-replace-bytes", 0o640)
			op := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "job-w27", MovieID: "W27", OriginalPath: "/src/W27.mkv", NewPath: "/out/W27/W27.mkv", OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true})})
			if failRemove {
				rmErr := errors.New("backup remove wedged")
				fs := &hookLstaterFS{hookFS: hookFS{Fs: osfs, onRemove: func(name string) error {
					if filepath.Clean(name) == filepath.Clean(backup) || strings.HasPrefix(filepath.Clean(name), filepath.Clean(backup)+backupQuarantineSuffix) {
						return rmErr
					}
					return osfs.Remove(name)
				}}}
				_, err := NewReverter(fs, newFailUpdateRepo(repo, errors.New("transient"), false)).restoreReplacementJournal(context.Background(), op)
				require.ErrorIs(t, err, rmErr)
				require.Equal(t, "pre-replace-bytes", p3ReadFile(t, osfs, dest))
			} else {
				restored, err := NewReverter(osfs, repo).restoreReplacementJournal(context.Background(), op)
				require.True(t, err == nil && restored[dest] && len(readReplacements(t, repo, op.ID)) == 0)
			}
		}
	})
}

func TestRevertStackedChainsAndSweepCore(t *testing.T) {
	ctx := context.Background()
	t.Run("stacked and interleaved and blocked", func(t *testing.T) {
		f := newP3Fixture()
		_, d := f.addAppliedOp(t, "job-1", "STK-001", false, "newest", p3Replacement{seq: 1, backupBytes: "original"}, p3Replacement{seq: 2, backupBytes: "mid"})
		res, err := NewReverter(f.fs, f.repo).RevertBatch(ctx, "job-1")
		require.True(t, err == nil && res.Succeeded == 1 && p3ReadFile(t, f.fs, d) == "original")

		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		dest := "/dst/INT/poster.jpg"
		mustWriteFile(t, fs, dest, "A-final", config.FilePerm)
		for _, s := range []string{"1", "2", "3"} {
			mustWriteFile(t, fs, dest+".dlbak."+s, "b"+s, config.FilePerm)
		}
		mkOp := func(job, id string, entries []models.ReplacementEntry) *models.BatchFileOperation {
			np := "/dst/" + id + "/" + id + ".mkv"
			mustWriteFile(t, fs, np, "video", config.FilePerm)
			raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: entries})
			return mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: job, MovieID: id, OriginalPath: "/src/" + id + ".mkv", NewPath: np, OperationType: models.OperationTypeMove, GeneratedFiles: string(raw), RevertStatus: models.RevertStatusApplied})
		}
		mkOp("job-int", "INT-AAA", []models.ReplacementEntry{{Destination: dest, Backup: dest + ".dlbak.1", DestSeq: 1}, {Destination: dest, Backup: dest + ".dlbak.3", DestSeq: 3}})
		mkOp("job-int", "INT-BBB", []models.ReplacementEntry{{Destination: dest, Backup: dest + ".dlbak.2", DestSeq: 2}})
		res, err = NewReverter(fs, repo).RevertBatch(ctx, "job-int")
		require.True(t, err == nil && res.Failed == 2 && p3ReadFile(t, fs, dest) == "A-final")

		poster, cover := "/dst/BLK/poster.jpg", "/dst/BLK/cover.jpg"
		mustWriteFile(t, fs, poster, "pn", config.FilePerm)
		mustWriteFile(t, fs, cover, "cn", config.FilePerm)
		mustWriteFile(t, fs, poster+".dlbak.1", "po", config.FilePerm)
		mustWriteFile(t, fs, poster+".dlbak.2", "pm", config.FilePerm)
		mustWriteFile(t, fs, cover+".dlbak.10", "co", config.FilePerm)
		mkOp("job-blk", "BLK-OLD", []models.ReplacementEntry{{Destination: poster, Backup: poster + ".dlbak.1", DestSeq: 1}, {Destination: cover, Backup: cover + ".dlbak.10", DestSeq: 10}})
		mkOp("job-blk", "BLK-NEW", []models.ReplacementEntry{{Destination: poster, Backup: poster + ".dlbak.2", DestSeq: 2}})
		res, err = NewReverter(fs, repo).RevertBatch(ctx, "job-blk")
		require.True(t, err == nil && res.Succeeded == 2 && p3ReadFile(t, fs, poster) == "po")

		f2 := newP3Fixture()
		aop, ad := f2.addAppliedOp(t, "job-anc", "ANC-001", false, "new", p3Replacement{seq: 1, backupBytes: "orig"})
		require.NoError(t, f2.fs.Remove(aop.NewPath))
		res, err = NewReverter(f2.fs, f2.repo).RevertBatch(ctx, "job-anc")
		require.True(t, err == nil && res.Skipped == 1 && p3ReadFile(t, f2.fs, ad) == "orig")
	})
	t.Run("sweep core and error legs", func(t *testing.T) {
		fs, repo := afero.NewMemMapFs(), newP3OpRepo()
		d1, b1 := "/out/DEL/poster.jpg", "/out/DEL/poster.jpg.dlbak.0123456789abcdef"
		mustWriteFile(t, fs, b1, "old", config.FilePerm)
		backdate(t, fs, b1)
		mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "j", MovieID: "DEL", OriginalPath: "/src/d.mkv", OperationType: models.OperationTypeUpdate, GeneratedFiles: singleRepLedger(models.ReplacementEntry{Destination: d1, Backup: b1, DestSeq: 1, Installed: true}), RevertStatus: models.RevertStatusApplied})
		h, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.True(t, err == nil && h == 0)
		statOrMissing(t, fs, d1, false)

		d2, b2 := "/out/FRESH/poster.jpg", "/out/FRESH/poster.jpg.dlbak.0123456789abcdef"
		mustWriteFile(t, fs, d2, "new", config.FilePerm)
		mustWriteFile(t, fs, b2, "old", config.FilePerm)
		backdate(t, fs, b2)
		journalRow(t, repo, "j", "FRESH", d2, b2, 1, models.RevertStatusApplied)
		i2, _ := fs.Stat(b2)
		require.Zero(t, NewReplacementSweeper(fs, repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{}, dirs: map[string]bool{"/out/FRESH": true}}, "/out/FRESH", i2))

		nd := "/out/base/Deep/Movie/poster.jpg"
		nb := nd + ".dlbak.0123456789abcdef"
		mustWriteFile(t, fs, nb, "nested-old", config.FilePerm)
		backdate(t, fs, nb)
		mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "j", MovieID: "NST", OriginalPath: "/src/n.mkv", OperationType: models.OperationTypeUpdate, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/base", filepath.Dir(nd)}}), RevertStatus: models.RevertStatusApplied})
		h, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.True(t, err == nil && h == 1 && p3ReadFile(t, fs, nd) == "nested-old")

		id, ib := "/out/IND/poster.jpg", "/out/IND/poster.jpg.dlbak.0123456789abcdef"
		payload := make([]byte, 1<<20)
		payload[0] = 7
		mustWriteFile(t, fs, ib, string(payload), config.FilePerm)
		backdate(t, fs, ib)
		mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "j", MovieID: "IND", OriginalPath: "/src/i.mkv", OperationType: models.OperationTypeUpdate, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{"/out/IND"}}), RevertStatus: models.RevertStatusApplied})
		h, err = NewReplacementSweeper(fs, repo).Sweep(ctx)
		require.True(t, err == nil && h == 1 && len(mustRead2(t, fs, id)) == len(payload))

		b2fs := afero.NewMemMapFs()
		mustWriteFile(t, b2fs, ib, "x", config.FilePerm)
		backdate(t, b2fs, ib)
		h, err = NewReplacementSweeper(&hookFS{Fs: b2fs, onStat: func(name string) (os.FileInfo, error) {
			if strings.Contains(name, "poster.jpg") && !strings.Contains(name, ".dlbak.") {
				return nil, errors.New("denied")
			}
			return b2fs.Stat(name)
		}}, repo).Sweep(ctx)
		require.True(t, err == nil && h == 0)

		dd1, dd2 := "/out/DRF/poster.jpg", "/out/DRF/fanart.jpg"
		db1, db2 := dd1+".dlbak.0123456789abcdef", dd2+".dlbak.fedcba9876543210"
		mustWriteFile(t, fs, db1, "old-1", config.FilePerm)
		backdate(t, fs, db1)
		dop := mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "j", MovieID: "DRF", OriginalPath: "/src/drf.mkv", OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: dd1, Backup: db1, DestSeq: 1}, {Destination: dd2, Backup: db2, DestSeq: 1}}})})
		stale := *dop
		stale.GeneratedFiles = singleRepLedger(models.ReplacementEntry{Destination: dd1, Backup: db1, DestSeq: 1})
		di, _ := fs.Stat(db1)
		require.Equal(t, 1, NewReplacementSweeper(fs, repo).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(db1): &stale}, dirs: map[string]bool{"/out/DRF": true}}, "/out/DRF", di))
		require.Len(t, readReplacements(t, repo, dop.ID), 1)

		ld, lb := "/out/LGD/poster.jpg", "/out/LGD/poster.jpg.dlbak.0123456789abcdef"
		mustWriteFile(t, fs, lb, "old", config.FilePerm)
		backdate(t, fs, lb)
		lop := journalRow(t, repo, "j", "LGD", ld, lb, 1, models.RevertStatusApplied)
		li, _ := fs.Stat(lb)
		require.Zero(t, NewReplacementSweeper(fs, newGoneRepo(repo, lop.ID, errors.New("gone"), errors.New("gone"))).sweepOne(ctx, &replacementLedgerIndex{journaled: map[string]*models.BatchFileOperation{sweepSlash(lb): lop}, dirs: map[string]bool{"/out/LGD": true}}, "/out/LGD", li))

		wedged := &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindOperationsWithLedger: func(context.Context) ([]models.BatchFileOperation, error) { return nil, errors.New("wedged") }}
		_, err = NewReplacementSweeper(fs, wedged).Sweep(ctx)
		require.Error(t, err)
		_, err = NewReplacementSweeper(fs, wedged).SweepDestinations(ctx, []string{"/x/y.jpg"})
		require.Error(t, err)

		sfs, srepo := afero.NewMemMapFs(), newP3OpRepo()
		SweepOnStartup(sfs, srepo)
		sd, sb := "/out/SOS/poster.jpg", "/out/SOS/poster.jpg.dlbak.0123456789abcdef"
		mustWriteFile(t, sfs, sb, "old", config.FilePerm)
		backdate(t, sfs, sb)
		sop := journalRow(t, srepo, "j", "SOS", sd, sb, 1, models.RevertStatusApplied)
		SweepOnStartup(sfs, srepo)
		require.Equal(t, "old", p3ReadFile(t, sfs, sd))
		sop.GeneratedFiles = `{"replacements":broken`
		require.NoError(t, srepo.Update(ctx, sop))
		SweepOnStartup(sfs, srepo)

		require.ErrorContains(t, NewReverter(fs, &hookJournalRepo{BatchFileOperationRepositoryInterface: newP3OpRepo(), onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("scan wedged")
		}}).checkDestBlocking(ctx, &models.BatchFileOperation{RevertStatus: models.RevertStatusApplied}, "/dst/s/poster.jpg", 1), "destination journal")

		f := newP3Fixture()
		cop, _ := f.addAppliedOp(t, "j", "CER", false, "x", p3Replacement{seq: 1, backupBytes: "y"})
		entry := models.ReplacementEntry{Destination: "/dst/CER/poster.jpg", Backup: "b", DestSeq: 1}
		require.Error(t, NewReverter(f.fs, newGoneRepo(f.repo, cop.ID, errors.New("gone"), fmt.Errorf("tx: %w", database.ErrNotFound))).consumeReplacementEntry(ctx, cop, entry))
		crow, _ := f.repo.FindByID(ctx, cop.ID)
		crow.GeneratedFiles = `{"replacements":broken`
		require.NoError(t, f.repo.Update(ctx, crow))
		require.Error(t, NewReverter(f.fs, f.repo).consumeReplacementEntry(ctx, cop, entry))

		jfs, jrepo := afero.NewMemMapFs(), newP3OpRepo()
		jd, jb := "/out/IVD/poster.jpg", "/out/IVD/poster.jpg.dlbak.0123456789abcdef"
		mustWriteFile(t, jfs, jb, "old", config.FilePerm)
		backdate(t, jfs, jb)
		journalRow(t, jrepo, "j", "IVD", jd, jb, 1, models.RevertStatusApplied)
		h, err = NewReplacementSweeper(&hookFS{Fs: jfs, onStat: func(name string) (os.FileInfo, error) {
			if strings.ReplaceAll(name, "\\", "/") == jd {
				return nil, errors.New("permission denied")
			}
			return jfs.Stat(name)
		}}, jrepo).Sweep(ctx)
		require.True(t, err == nil && h == 0)

		journalRow(t, jrepo, "j", "NCG", "/dst/NCG/fanart.jpg", "/dst/NCG/fanart.jpg.dlbak.feed", 1, models.RevertStatusApplied)
		h, err = NewReplacementSweeper(jfs, jrepo).SweepDestinations(ctx, []string{"/dst/NCG/fanart.jpg"})
		require.True(t, err == nil && h == 0)
	})
}

type selectedRevertEntryPoint struct {
	name string
	run  func(*Reverter) (*RevertBatchResult, error)
}

func selectedRevertEntryPoints() []selectedRevertEntryPoint {
	return []selectedRevertEntryPoint{
		{"batch", func(r *Reverter) (*RevertBatchResult, error) {
			return r.RevertBatch(context.Background(), "requested-batch")
		}},
		{"scrape", func(r *Reverter) (*RevertBatchResult, error) {
			return r.RevertScrape(context.Background(), "requested-batch", "MOVIE")
		}},
	}
}

type selectedRevertCleanupRecorder struct {
	fileSystemReverter
	ancestorCalls []string
}

func (r *selectedRevertCleanupRecorder) cleanupEmptyDir(dirPath, stopAt string) {
	if stopAt == "" {
		r.ancestorCalls = append(r.ancestorCalls, dirPath)
	}
	r.fileSystemReverter.cleanupEmptyDir(dirPath, stopAt)
}

func TestSelectedRevertContracts(t *testing.T) {
	fetchErr := errors.New("selection unavailable")
	for _, tc := range []struct {
		name              string
		statuses          []models.RevertStatusEnum
		movie             string
		fetchErr          error
		batchErr          error
		scrapeErr         string
		scrapeTerminalErr error
	}{
		{"fetch failure", nil, "", fetchErr, fetchErr, "failed to fetch batch operations: selection unavailable", nil},
		{"no rows", nil, "", nil, ErrNoOperationsFound, ErrNoOperationsFound.Error(), nil},
		{"noop", []models.RevertStatusEnum{models.RevertStatusNoOp}, "", nil, nil, "", nil},
		{"reverted", []models.RevertStatusEnum{models.RevertStatusReverted}, "", nil, ErrBatchAlreadyReverted, "", ErrBatchAlreadyReverted},
		{"noop and reverted", []models.RevertStatusEnum{models.RevertStatusNoOp, models.RevertStatusReverted}, "", nil, ErrBatchAlreadyReverted, "", nil},
		{"unknown status", []models.RevertStatusEnum{"unexpected"}, "", nil, ErrNoOperationsFound, "no processable operations found for movie MOVIE in batch requested-batch", nil},
		{"unrelated noop", []models.RevertStatusEnum{models.RevertStatusNoOp}, "OTHER", nil, nil, "no processable operations found for movie MOVIE in batch requested-batch", nil},
		{"unrelated revert", []models.RevertStatusEnum{models.RevertStatusReverted}, "OTHER", nil, ErrBatchAlreadyReverted, "no processable operations found for movie MOVIE in batch requested-batch", nil},
		{"reverted and unknown status", []models.RevertStatusEnum{models.RevertStatusReverted, "unexpected"}, "", nil, ErrBatchAlreadyReverted, "no processable operations found for movie MOVIE in batch requested-batch", nil},
	} {
		for _, entry := range selectedRevertEntryPoints() {
			t.Run(tc.name+"/"+entry.name, func(t *testing.T) {
				movie := tc.movie
				if movie == "" {
					movie = "MOVIE"
				}
				var rows []models.BatchFileOperation
				for i, status := range tc.statuses {
					rows = append(rows, models.BatchFileOperation{ID: uint(i + 1), MovieID: movie, RevertStatus: status})
				}
				var findBatchCalls int
				repo := &stubOpRepo{
					findByBatchJobID: func(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
						findBatchCalls++
						require.Equal(t, "requested-batch", batchJobID)
						return rows, tc.fetchErr
					},
				}
				result, err := entry.run(&Reverter{batchFileOpRepo: repo})
				require.Equal(t, 1, findBatchCalls)
				switch {
				case entry.name == "batch" && tc.batchErr != nil:
					require.ErrorIs(t, err, tc.batchErr)
				case entry.name == "scrape" && tc.scrapeTerminalErr != nil:
					require.ErrorIs(t, err, tc.scrapeTerminalErr)
				case entry.name == "scrape" && tc.scrapeErr != "":
					require.EqualError(t, err, tc.scrapeErr)
				default:
					require.NoError(t, err)
					require.Equal(t, &RevertBatchResult{}, result)
				}
			})
		}
	}
	for _, entry := range selectedRevertEntryPoints() {
		t.Run("ancestor/"+entry.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			initialRoot, refreshedRoot, admittedRoot := filepath.FromSlash("/output/initial"), filepath.FromSlash("/output/refreshed"), filepath.FromSlash("/output/admitted")
			for _, root := range []string{initialRoot, refreshedRoot, admittedRoot} {
				require.NoError(t, fs.MkdirAll(root, 0755))
			}
			initial := models.BatchFileOperation{ID: 42, BatchJobID: "requested-batch", MovieID: "MOVIE", RevertStatus: models.RevertStatusApplied, OperationType: models.OperationTypeCopy, OriginalPath: "/source/video.mp4", NewPath: filepath.Join(initialRoot, "movie", "video.mp4")}
			refreshed, admitted := initial, initial
			refreshed.NewPath, admitted.NewPath = filepath.Join(refreshedRoot, "movie", "video.mp4"), filepath.Join(admittedRoot, "movie", "video.mp4")
			var findBatchCalls, findByIDCalls, txCalls, statusCalls int
			repo := &stubOpRepo{
				findByBatchJobID: func(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
					findBatchCalls++
					require.Equal(t, "requested-batch", batchJobID)
					if findBatchCalls == 1 {
						return []models.BatchFileOperation{initial}, nil
					}
					return []models.BatchFileOperation{refreshed}, nil
				},
				findByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
					findByIDCalls++
					require.Equal(t, admitted.ID, id)
					return &admitted, nil
				},
				updateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
					txCalls++
					return undoAdmissionHandler(t, &admitted)(ctx, id, fn)
				},
				updateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
					statusCalls++
					require.Equal(t, admitted.ID, id)
					require.Equal(t, models.RevertStatusReverted, status)
					return nil
				},
			}
			r := NewReverter(fs, repo)
			recorder := &selectedRevertCleanupRecorder{fileSystemReverter: r.fsReverter}
			r.fsReverter = recorder
			res, err := entry.run(r)
			require.True(t, err == nil && res.Succeeded == 1)
			require.Equal(t, []string{refreshedRoot}, recorder.ancestorCalls)
			require.Equal(t, [4]int{2, 2, 1, 1}, [4]int{findBatchCalls, findByIDCalls, txCalls, statusCalls})
		})
	}
}

func TestReverterSweepW24_Budget(t *testing.T) {
	for _, batch := range []bool{false, true} {
		dest := "/out/W24/poster.jpg"
		entered, unblock, unblocked := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var enteredOnce, unblockedOnce sync.Once
		t.Cleanup(SwapReverterSweepForTest(func(context.Context, *ReplacementSweeper, []string) (int, error) {
			enteredOnce.Do(func() { close(entered) })
			<-unblock
			unblockedOnce.Do(func() { close(unblocked) })
			return 0, nil
		}, 75*time.Millisecond))
		start := time.Now()
		if batch {
			repo := newP3OpRepo()
			mustCreateOp(t, repo, &models.BatchFileOperation{BatchJobID: "job-w24", MovieID: "W24", OriginalPath: "/src/w24.mp4", NewPath: "/out/W24/w24.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: covW2DJournal(t, dest, dest+".dlbak.0123456789abcdef", 1)})
			res, err := NewReverter(afero.NewMemMapFs(), repo).RevertBatch(context.Background(), "job-w24")
			require.True(t, err == nil && res != nil)
		} else {
			logs := captureLogs(t)
			(&Reverter{sweeper: &ReplacementSweeper{}}).sweepJournaledDestinations(context.Background(), []models.BatchFileOperation{{GeneratedFiles: covW2DJournal(t, dest, dest+".dlbak.0123456789abcdef", 1)}})
			require.Contains(t, logs.String(), "exceeded 75ms budget")
		}
		require.GreaterOrEqual(t, time.Since(start), 75*time.Millisecond)
		waitForW26(t, entered, "sweep seam")
		close(unblock)
		waitForW26(t, unblocked, "sweep drain")
	}
}
