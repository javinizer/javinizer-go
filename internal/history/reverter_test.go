package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func setupReverterTest(t *testing.T) (afero.Fs, *mocks.MockBatchFileOperationRepositoryInterface, *Reverter) {
	t.Helper()
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	reverter := NewReverter(fs, mockRepo)
	return fs, mockRepo, reverter
}

func createTestFile(t *testing.T, fs afero.Fs, path, content string) {
	t.Helper()
	dir := filepath.Dir(path)
	require.NoError(t, fs.MkdirAll(dir, 0777))
	require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0666))
}

func expectMockUndoAdmission(t *testing.T, repo *mocks.MockBatchFileOperationRepositoryInterface, stored *models.BatchFileOperation) *mock.Call {
	t.Helper()
	return repo.On("UpdateJournalInTx", mock.Anything, stored.ID, mock.Anything).Return(func(_ context.Context, _ uint, fn database.JournalUpdateFn) error {
		current := &models.BatchFileOperation{ID: stored.ID, GeneratedFiles: stored.GeneratedFiles, RevertStatus: stored.RevertStatus}
		before, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		require.NoError(t, err)
		next, persist, err := fn(current)
		if err != nil {
			return err
		}
		require.Equal(t, !before.UndoStarted, persist, "Undo admission must persist once and remain monotonic on retry")
		before.UndoStarted = true
		require.Equal(t, before, next, "admission must retain the complete inverse journal")
		if persist {
			stored.GeneratedFiles = models.MarshalLedgerJSON(next)
		}
		return nil
	}).Once()
}

func requireOnlyUndoAdmissionChanged(t *testing.T, before, after string) {
	t.Helper()
	want, err := models.ParseGeneratedFiles(before)
	require.NoError(t, err)
	want.UndoStarted = true
	require.JSONEq(t, models.MarshalLedgerJSON(want), after)
}

func TestReverterACDurabilityCovW27_MissingDestinationUndoFailureUsesCompoundWarning(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, backup := newW27ArmedReplacement(t, base, "W27-UNDO-FAIL")
	removeErr := errors.New("backup remove wedged")
	undoErr := errors.New("restore undo wedged")
	fs, _ := newW27RemoveFailFS(base, backup, removeErr, dest, undoErr)
	repo := newP3OpRepo()
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	markerErr := errors.New("marker update transient")
	failingRepo := &failingUpdateRepo{p3OpRepo: repo, updateErr: markerErr}

	var logs bytes.Buffer
	restoreLogOutput := logging.SetOutput(&logs)
	defer restoreLogOutput()

	_, err := NewReverter(fs, failingRepo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, removeErr)
	require.Equal(t, "old", string(mustRead2(t, base, dest)), "a failed undo leaves the restored bytes in place")
	require.Equal(t, "old", string(mustRead2(t, base, backup)))

	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1)
	require.False(t, gf.Replacements[0].RestorePending, "the failed marker update remains best-effort armed")
	absoluteBackup, err := filepath.Abs(backup)
	require.NoError(t, err)
	requireLogPathContains(t, logs.String(), absoluteBackup)
	require.Contains(t, logs.String(), "AND restore-undo failed")
	require.Contains(t, logs.String(), undoErr.Error())
}

func newW27ArmedReplacement(t *testing.T, fs afero.Fs, suffix string) (string, string) {
	t.Helper()
	dest := "/out/" + suffix + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), 0o644))
	return dest, backup
}

func w27CreateArmedReplacementRow(t *testing.T, repo *p3OpRepo, dest, backup string) *models.BatchFileOperation {
	t.Helper()
	op := &models.BatchFileOperation{
		BatchJobID:    "job-w27",
		MovieID:       "W27",
		OriginalPath:  "/src/W27.mkv",
		NewPath:       "/out/W27/W27.mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination: dest,
				Backup:      backup,
				DestSeq:     1,
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op
}

func newW27RemoveFailFS(base afero.Fs, backup string, backupErr error, dest string, destErr error) (*hookFS, *bool) {
	failBackup := true
	failDest := dest != ""
	backupClean := filepath.Clean(filepath.FromSlash(backup))
	destClean := filepath.Clean(filepath.FromSlash(dest))
	return &hookFS{
		Fs: base,
		onRemove: func(name string) error {
			clean := filepath.Clean(filepath.FromSlash(name))
			if failBackup && (clean == backupClean || strings.HasPrefix(clean, backupClean+".dlq.")) {
				return backupErr
			}
			if failDest && (clean == destClean || strings.HasPrefix(clean, destClean+backupQuarantineSuffix)) {
				return destErr
			}
			return base.Remove(name)
		},
	}, &failBackup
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
	require.NoError(t, fs.MkdirAll(dir, config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, destBytes, config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backup, backupBytes, config.FilePerm))

	entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}
	switch stampMode {
	case "stamped":
		entry.BackupSize, entry.BackupModUnix = w25StampBackupFacts(t, fs, backup)
	case "legacy":
	case "wrong":
		size, modUnix := w25StampBackupFacts(t, fs, backup)
		entry.BackupSize = size + 4096
		entry.BackupModUnix = modUnix + 86400
	default:
		t.Fatalf("unknown stamp mode %q", stampMode)
	}
	op := &models.BatchFileOperation{
		BatchJobID:    "job-" + movieID,
		MovieID:       movieID,
		OriginalPath:  originalPath,
		NewPath:       filepath.Join(dir, movieID+".mkv"),
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{entry},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op, dest, backup
}

func w25JournalEntries(t *testing.T, repo *p3OpRepo, id uint) []models.ReplacementEntry {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, row)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return gf.Replacements
}

func TestRestoreReplacementJournalW25_FactsMismatchRefusesUnlinkRetainsEntry(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dest, backup := w25ArmedOp(t, fs, repo, "W25B", []byte("new poster"), []byte("foreign occupant bytes"), "wrong")

	_, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRestoreSourceRefused, "the pre-copy gate refuses the substituted backup")
	require.Contains(t, err.Error(), "failed to restore")
	require.Contains(t, err.Error(), "occupant identity mismatch")

	require.Equal(t, "new poster", string(mustRead2(t, fs, dest)),
		"dest stays untouched — the substituted backup's bytes never landed")
	require.Equal(t, "foreign occupant bytes", string(mustRead2(t, fs, backup)),
		"the foreign occupant at the backup name was NOT deleted or copied")
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1, "the journal entry stays live")
	require.False(t, entries[0].RestorePending, "no copy ran — no cleanup marker is warranted")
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
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1)
	row, _ := repo.FindByID(context.Background(), op.ID)
	gf, _ := models.ParseGeneratedFiles(row.GeneratedFiles)
	gf.Replacements[0].Installed = false
	row.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), row))
	return op, dest, backup
}

func TestRemoveReplacementBackupW25_InspectionLegs(t *testing.T) {
	ctxBackup := "/w25u/backup.bin"

	t.Run("lstat failure retains the entry", func(t *testing.T) {
		sentinel := errors.New("w25 lstat wedged")
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, ctxBackup, []byte("x"), 0o644))
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(name string) (os.FileInfo, bool, error) {
			if name == ctxBackup {
				return nil, false, sentinel
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		}}
		err := quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, nil)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "x", string(mustRead2(t, base, ctxBackup)), "nothing was removed")
	})

	t.Run("lstat nil answer retains the entry", func(t *testing.T) {
		fs := &hookLstaterFS{hookFS: hookFS{Fs: afero.NewMemMapFs()}, onLstat: func(string) (os.FileInfo, bool, error) { return nil, false, nil }}
		err := quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, nil)
		require.Error(t, err)
		var refused *BackupRemovalRefusedError
		require.False(t, errors.As(err, &refused), "an indeterminate read is a keep-error, not a foreign-occupant refusal")
	})

	t.Run("directory occupant refused", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll(ctxBackup, 0o755))
		err := quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, nil)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, err, &refused)
	})

	t.Run("symlink occupant refused", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation needs elevated privilege on Windows")
		}
		tmp := t.TempDir()
		base := afero.NewOsFs()
		target := filepath.Join(tmp, "foreign.txt")
		link := filepath.Join(tmp, "poster.jpg.dlbak.aaaaaaaaaaaaaaaa")
		require.NoError(t, os.WriteFile(target, []byte("foreign"), 0o644))
		require.NoError(t, os.Symlink(target, link))
		err := quarantineAndRemoveVerifiedReplacementBackup(base, link, "w25 unit", nil, nil)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, err, &refused, "a symlink at the backup name is never unlinked by this gate")
		st, lerr := os.Lstat(link)
		require.NoError(t, lerr)
		require.NotZero(t, st.Mode()&os.ModeSymlink, "the link object survived")
	})

	t.Run("journaled facts mtime mismatch refused", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, ctxBackup, []byte("12345"), 0o644))
		size, modUnix := w25StampBackupFacts(t, fs, ctxBackup)
		entry := &models.ReplacementEntry{BackupSize: size, BackupModUnix: modUnix + 60}
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", entry, nil), &refused)
	})

	t.Run("stale re-arm substitute mismatches the restore-read identity", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("dev/inode identity requires POSIX restoreSourceIdentity")
		}
		tmp := t.TempDir()
		base := afero.NewOsFs()
		read := filepath.Join(tmp, "read.txt")
		other := filepath.Join(tmp, "other.txt")
		require.NoError(t, os.WriteFile(read, []byte("same-size"), 0o644))
		require.NoError(t, os.WriteFile(other, []byte("same-size"), 0o644))
		readInfo, err := lstatRestoreSource(base, read)
		require.NoError(t, err)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(base, other, "w25 unit", nil, readInfo), &refused,
			"dev/inode binding catches a same-size same-mtime substitute")
		require.Equal(t, "same-size", string(mustRead2(t, base, other)))
	})

	t.Run("copiedFrom metadata mismatch refused", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, ctxBackup, []byte("12345"), 0o644))
		require.NoError(t, afero.WriteFile(fs, "/w25u/other", []byte("123456789"), 0o644))
		otherInfo, err := lstatRestoreSource(fs, "/w25u/other")
		require.NoError(t, err)
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, otherInfo), &refused,
			"size/mtime binding independent of dev/inode availability")
	})

	t.Run("reopen failure retains the entry", func(t *testing.T) {
		sentinel := errors.New("w25 open wedged")
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, ctxBackup, []byte("x"), 0o644))
		fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if name == ctxBackup {
				return nil, sentinel
			}
			return base.OpenFile(name, flag, perm)
		}}
		err := quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, nil)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "x", string(mustRead2(t, base, ctxBackup)))
	})

	t.Run("reopen vanished is removed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, ctxBackup, []byte("x"), 0o644))
		fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if name == ctxBackup {
				return nil, os.ErrNotExist
			}
			return base.OpenFile(name, flag, perm)
		}}
		require.NoError(t, quarantineAndRemoveVerifiedReplacementBackup(fs, ctxBackup, "w25 unit", nil, nil))
	})

	t.Run("opened fstat failure retains the entry", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, ctxBackup, []byte("x"), 0o644))
		prev := restoreOpenReplacementSource
		restoreOpenReplacementSource = func(fsys afero.Fs, name string) (afero.File, error) {
			inner, err := fsys.Open(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{File: inner, onStat: func() (os.FileInfo, error) { return nil, errors.New("w25 fstat wedged") }}, nil
		}
		defer func() { restoreOpenReplacementSource = prev }()
		err := quarantineAndRemoveVerifiedReplacementBackup(base, ctxBackup, "w25 unit", nil, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "fstat wedged")
		require.Equal(t, "x", string(mustRead2(t, base, ctxBackup)))
	})

	t.Run("opened nil stat refused", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, ctxBackup, []byte("x"), 0o644))
		prev := restoreOpenReplacementSource
		restoreOpenReplacementSource = func(fsys afero.Fs, name string) (afero.File, error) {
			inner, err := fsys.Open(name)
			if err != nil {
				return nil, err
			}
			return &hookFile{File: inner, onStat: func() (os.FileInfo, error) { return nil, nil }}, nil
		}
		defer func() { restoreOpenReplacementSource = prev }()
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(base, ctxBackup, "w25 unit", nil, nil), &refused)
	})

	t.Run("opened object differs from the Lstat object", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("dev/inode identity requires POSIX restoreSourceIdentity")
		}
		tmp := t.TempDir()
		base := afero.NewOsFs()
		backup := filepath.Join(tmp, "poster.jpg.dlbak.aaaaaaaaaaaaaaaa")
		other := filepath.Join(tmp, "other.txt")
		require.NoError(t, os.WriteFile(backup, []byte("owned"), 0o644))
		require.NoError(t, os.WriteFile(other, []byte("other"), 0o644))
		prev := restoreOpenReplacementSource
		restoreOpenReplacementSource = func(fsys afero.Fs, _ string) (afero.File, error) {
			return fsys.Open(other)
		}
		defer func() { restoreOpenReplacementSource = prev }()
		var refused *BackupRemovalRefusedError
		require.ErrorAs(t, quarantineAndRemoveVerifiedReplacementBackup(base, backup, "w25 unit", nil, nil), &refused)
		require.Equal(t, "owned", string(mustRead2(t, base, backup)), "the verified object survived")
	})

}

func w63ShaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func w63ArmedOp(t *testing.T, fs afero.Fs, repo *p3OpRepo, movieID string, destBytes, backupBytes []byte) (*models.BatchFileOperation, string, string) {
	t.Helper()
	return w63ArmedOpWithPaths(t, fs, repo, "/dst/"+movieID, "/src/"+movieID+".mkv", movieID, destBytes, backupBytes)
}

func w63ArmedOpWithPaths(t *testing.T, fs afero.Fs, repo *p3OpRepo, dir, originalPath, movieID string, destBytes, backupBytes []byte) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dest := filepath.Join(dir, "poster.jpg")
	backup := dest + ".dlbak.aaaaaaaaaaaaaaaa"
	require.NoError(t, fs.MkdirAll(dir, config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, destBytes, config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backup, backupBytes, config.FilePerm))
	info, err := lstatRestoreSource(fs, backup)
	require.NoError(t, err)
	op := &models.BatchFileOperation{
		BatchJobID:    "job-" + movieID,
		MovieID:       movieID,
		OriginalPath:  originalPath,
		NewPath:       filepath.Join(dir, movieID+".mkv"),
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{
				Destination:   dest,
				Backup:        backup,
				DestSeq:       1,
				Installed:     true,
				BackupSize:    info.Size(),
				BackupModUnix: info.ModTime().Unix(),
				BackupSHA256:  w63ShaHex(backupBytes),
			}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op, dest, backup
}

func TestRestoreReplacementJournalW63_SHA256MismatchRefuses(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	original := []byte("AAAAAAAAAAAAAAAA")
	forged := []byte("BBBBBBBBBBBBBBBB")
	op, dest, backup := w63ArmedOp(t, fs, repo, "W63M", []byte("new poster bytes!"), original)

	info, err := lstatRestoreSource(fs, backup)
	require.NoError(t, err)
	mtime := info.ModTime()
	require.NoError(t, afero.WriteFile(fs, backup, forged, config.FilePerm))
	require.NoError(t, fs.Chtimes(backup, mtime, mtime))

	_, err = NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRestoreSourceRefused, "the sha256 mismatch refuses the substituted backup before publish")
	require.Contains(t, err.Error(), "backup sha256 mismatch")

	require.Equal(t, "new poster bytes!", string(mustRead2(t, fs, dest)),
		"dest stays untouched — the substituted bytes never landed")
	require.Equal(t, "BBBBBBBBBBBBBBBB", string(mustRead2(t, fs, backup)),
		"the foreign occupant at the backup name is preserved byte-intact")
	entries := w25JournalEntries(t, repo, op.ID)
	require.Len(t, entries, 1, "the journal entry stays live")
	require.False(t, entries[0].RestorePending, "no copy published — no cleanup marker is warranted")
}

func TestRevertScrape_UnknownMovieUnwrapsToErrNoOperationsFound(t *testing.T) {
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	repo.On("FindByBatchJobID", mock.Anything, "batch-1").Return([]models.BatchFileOperation{
		{ID: 1, BatchJobID: "batch-1", MovieID: "ABC-001", RevertStatus: models.RevertStatusApplied},
	}, nil).Once()

	r := &Reverter{batchFileOpRepo: repo}
	res, err := r.RevertScrape(context.Background(), "batch-1", "UNKNOWN-999")
	require.Nil(t, res)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNoOperationsFound)
	assert.EqualError(t, err, "no processable operations found for movie UNKNOWN-999 in batch batch-1")
}

func TestCleanupEmptyDirDownwardFS_NonExistentDir(t *testing.T) {
	fs := afero.NewMemMapFs()
	cleanupEmptyDirDownwardFS(fs, "/nonexistent", "/out")
}

func TestCleanupGeneratedFilesFS_EmptyGeneratedFiles(t *testing.T) {
	fs := afero.NewMemMapFs()
	op := &models.BatchFileOperation{GeneratedFiles: ""}
	cleanupGeneratedFilesFS(fs, op, "/dst")
}

func TestCleanupGeneratedFilesFS_InvalidJSON(t *testing.T) {
	fs := afero.NewMemMapFs()
	op := &models.BatchFileOperation{GeneratedFiles: "not-valid-json"}
	cleanupGeneratedFilesFS(fs, op, "/dst")
}

func TestCleanupGeneratedFilesFS_LogsRemoveAndMoveBackErrors(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/dst", 0777))
	require.NoError(t, afero.WriteFile(base, "/dst/delete.err", []byte("delete"), 0666))
	require.NoError(t, afero.WriteFile(base, "/dst/move.err", []byte("move"), 0666))

	fs := &removeFailFs{
		Fs:     newRenameErrorFS(base),
		victim: "/dst/delete.err",
	}
	gf := models.GeneratedFilesJSON{
		Delete:   []string{"/dst/delete.err"},
		MoveBack: []models.FileMove{{OriginalPath: "/src/move.err", NewPath: "/dst/move.err"}},
	}
	gfJSON, err := json.Marshal(gf)
	require.NoError(t, err)

	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, GeneratedFiles: string(gfJSON)}
	cleanupGeneratedFilesFS(fs, op, "/dst")

	_, err = fs.Stat("/dst/delete.err")
	require.NoError(t, err, "remove failure should leave the delete path in place")
	_, err = fs.Stat("/dst/move.err")
	require.NoError(t, err, "rename failure should leave the move-back source in place")
	_, err = fs.Stat("/src/move.err")
	require.Error(t, err, "rename failure should not create the move-back destination")
}

func TestRestoreNFOFS_NoNFOPath_UsesMovieID(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	require.NoError(t, fs.MkdirAll("/src", 0777))

	op := &models.BatchFileOperation{
		ID:           101,
		MovieID:      "XYZ-456",
		OriginalPath: "/src/XYZ-456.mp4",
		NFOPath:      "",
		NFOSnapshot:  "<nfo>auto</nfo>",
	}
	warning, result := restoreNFOFS(context.Background(), fs, mockRepo, op, false)
	assert.Empty(t, warning)
	assert.Nil(t, result)

	content, err := afero.ReadFile(fs, "/src/XYZ-456.nfo")
	require.NoError(t, err)
	assert.Equal(t, "<nfo>auto</nfo>", string(content))
}

func TestRestoreNFOFS_NoNFOPath_NoMovieID(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)

	op := &models.BatchFileOperation{
		ID:           102,
		MovieID:      "",
		OriginalPath: "/src/video.mp4",
		NFOPath:      "",
		NFOSnapshot:  "<nfo>orphan</nfo>",
	}
	warning, result := restoreNFOFS(context.Background(), fs, mockRepo, op, false)
	assert.Empty(t, warning)
	assert.Nil(t, result)
}

func TestRevertPrimaryFileFS_InPlaceRenamed_DirAlreadyExists(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(202), models.RevertStatusFailed).Return(nil)

	require.NoError(t, fs.MkdirAll("/src/ABC-123", 0777))
	require.NoError(t, fs.MkdirAll("/src/ABC-123-renamed", 0777))
	require.NoError(t, afero.WriteFile(fs, "/src/ABC-123-renamed/ABC-123.mp4", []byte("video"), 0666))

	op := &models.BatchFileOperation{
		ID:              202,
		MovieID:         "ABC-123",
		OriginalPath:    "/src/ABC-123/ABC-001.mp4",
		NewPath:         "/src/ABC-123-renamed/ABC-123.mp4",
		OperationType:   models.OperationTypeMove,
		InPlaceRenamed:  true,
		OriginalDirPath: "/src/ABC-123",
	}

	result, err := revertPrimaryFileFS(context.Background(), fs, mockRepo, op, func(dirPath, stopAt string) {})
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	assert.Equal(t, models.RevertReasonDestinationConflict, result.Reason)
	mockRepo.AssertExpectations(t)
}

func newRenameErrorFS(base afero.Fs) afero.Fs {
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			return fmt.Errorf("rename not allowed")
		},
	}
}

func TestGuardDoubleRevert_UnexpectedStatus(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	r := NewReverter(fs, mockRepo)

	op := &models.BatchFileOperation{
		RevertStatus:  "pending",
		OperationType: models.OperationTypeMove,
	}
	result, err := r.guardDoubleRevert(context.Background(), op)
	assert.Nil(t, result)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected revert status")
}

func TestRevertFile_UnknownOperationTypeStillRejected(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(601), models.RevertStatusFailed).Return(nil)
	r := NewReverter(fs, mockRepo)

	require.NoError(t, fs.MkdirAll("/dst/T601", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/dst/T601/T601.mkv", []byte("video"), 0o644))
	op := &models.BatchFileOperation{
		ID:            601,
		RevertStatus:  models.RevertStatusApplied,
		OperationType: models.OperationTypeEnum("warp"),
		NewPath:       "/dst/T601/T601.mkv",
		OriginalPath:  "/src/T601.mkv",
	}
	mockRepo.On("FindByID", mock.Anything, uint(601)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op)
	result, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	assert.Equal(t, models.RevertReasonUnexpectedPathState, result.Reason)
	assert.Contains(t, result.Error, "unknown operation type")
	mockRepo.AssertExpectations(t)
}

func TestRevertFile_WithNFOWarning(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)

	require.NoError(t, fs.MkdirAll("/dst", 0777))
	require.NoError(t, afero.WriteFile(fs, "/dst/ABC-123.mp4", []byte("video"), 0666))

	op := &models.BatchFileOperation{
		ID:            805,
		MovieID:       "ABC-123",
		OriginalPath:  "/src/ABC-123.mp4",
		NewPath:       "/dst/ABC-123.mp4",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusApplied,
		NFOSnapshot:   "<nfo/>",
		NFOPath:       "/src/ABC-123.nfo",
	}
	mockRepo.On("FindByID", mock.Anything, uint(805)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(805), models.RevertStatusReverted).Return(nil)

	errorFs := newNFOWriteErrorFS(fs)
	r := NewReverter(errorFs, mockRepo)
	result, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	assert.Equal(t, models.RevertOutcomeReverted, result.Outcome)
	assert.Contains(t, result.Error, "NFO restore failed")
	mockRepo.AssertExpectations(t)
}

func TestFailRevert_DBUpdateFails(t *testing.T) {
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(900), models.RevertStatusFailed).Return(errors.New("db error"))

	op := &models.BatchFileOperation{
		ID:           900,
		MovieID:      "ABC-123",
		OriginalPath: "/src/ABC-123.mp4",
		NewPath:      "/dst/ABC-123.mp4",
	}
	result := failRevert(context.Background(), mockRepo, op, models.RevertReasonAccessDenied, "test error")
	assert.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	assert.Equal(t, models.RevertReasonAccessDenied, result.Reason)
	assert.Equal(t, "test error", result.Error)
	mockRepo.AssertExpectations(t)
}

func TestPendingMoveIntentAnchor_MismatchedSource(t *testing.T) {
	gf := models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "/src/other.srt", NewPath: "/dest/other.srt"}}}
	gfJSON, _ := json.Marshal(gf)
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "/src/movie.mp4", GeneratedFiles: string(gfJSON)}
	assert.Empty(t, pendingMoveIntentAnchor(op))
	assert.Empty(t, op.NewPath)
	op2 := &models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "", GeneratedFiles: string(gfJSON)}
	assert.Empty(t, pendingMoveIntentAnchor(op2))
	op3 := &models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: "/src/movie.mp4", GeneratedFiles: "{broken"}
	assert.Empty(t, pendingMoveIntentAnchor(op3))
}

func TestCleanupGeneratedFilesFS_PlannedDeletesRetainDenyAndRemoveFaults(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/dst", 0777))
	require.NoError(t, afero.WriteFile(base, "/dst/probe-denied.nfo", []byte("x"), 0666))
	require.NoError(t, afero.WriteFile(base, "/dst/remove-denied.nfo", []byte("y"), 0666))
	ySum := sha256.Sum256([]byte("y"))
	gf := models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{
		{Path: "/dst/probe-denied.nfo", SHA256: "unknown"},
		{Path: "/dst/remove-denied.nfo", SHA256: hex.EncodeToString(ySum[:])},
	}}
	gfJSON, _ := json.Marshal(gf)
	op := &models.BatchFileOperation{GeneratedFiles: string(gfJSON)}

	vacSeen := 0
	fs := &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if name == "/dst/probe-denied.nfo" {
				return nil, errors.New("open denied")
			}
			return base.Open(name)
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
	cleanupGeneratedFilesFS(fs, op, "/dst")

	if _, err := base.Stat("/dst/probe-denied.nfo"); err != nil {
		t.Fatalf("open-denied pending delete stays: %v", err)
	}
	got, err := afero.ReadFile(base, "/dst/remove-denied.nfo")
	if err != nil {
		t.Fatalf("terminal-remove-wedged pending delete stays: %v", err)
	}
	if string(got) != "y" {
		t.Fatalf("the wedged verified unlink rewound the object byte-intact, got %q", got)
	}
}

var errDigestRead = errors.New("read denied")

func TestCleanupGeneratedFilesFS_PlannedDeletesDigestReadFaultRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/dst", 0777))
	require.NoError(t, afero.WriteFile(base, "/dst/x.nfo", []byte("data"), 0666))
	gf := models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: "/dst/x.nfo", SHA256: "deadbeef"}}}
	gfJSON, _ := json.Marshal(gf)
	op := &models.BatchFileOperation{GeneratedFiles: string(gfJSON)}
	fs := &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			fh, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			if name == "/dst/x.nfo" {
				return &hookFile{
					File:   fh,
					onRead: func([]byte) (int, error) { return 0, errDigestRead },
				}, nil
			}
			return fh, nil
		},
	}
	cleanupGeneratedFilesFS(fs, op, "/dst")
	if _, err := base.Stat("/dst/x.nfo"); err != nil {
		t.Fatalf("digest read fault retains the target: %v", err)
	}
}

func TestRevertFile_UnexecutedIntentSettleFailurePropagates(t *testing.T) {
	fs := afero.NewMemMapFs()
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	require.NoError(t, fs.MkdirAll("/src", 0777))
	require.NoError(t, afero.WriteFile(fs, "/src/ABC-123.mp4", []byte("video"), 0666))
	gf := models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "/src/ABC-123.mp4", NewPath: "/dst/lib/ABC-123.mp4"}}}
	gfJSON, _ := json.Marshal(gf)
	op := &models.BatchFileOperation{
		ID:             807,
		MovieID:        "ABC-123",
		OriginalPath:   "/src/ABC-123.mp4",
		NewPath:        "",
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: string(gfJSON),
	}
	mockRepo.On("FindByID", mock.Anything, uint(807)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(807), models.RevertStatusNoOp).Return(errors.New("write fails"))
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(807), models.RevertStatusFailed).Return(nil)

	r := NewReverter(fs, mockRepo)
	result, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.NotEqual(t, models.RevertOutcomeReverted, result.Outcome)
}

type cleanupLinkModeInfo struct{ os.FileInfo }

func (cleanupLinkModeInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }

func newCleanupLinkEntryLstatFS(base afero.Fs, linkPath string, info os.FileInfo) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == filepath.Clean(linkPath) {
				return cleanupLinkModeInfo{info}, true, nil
			}
			if lst, ok := base.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			fi, err := base.Stat(name)
			return fi, false, err
		},
	}
}

func TestCleanupGeneratedFilesFS_PlannedDeleteEntryKinds(t *testing.T) {
	const dst = "/dst-w161f/lib/W161F-001-tray.jpg"
	newOp := func(pin string) *models.BatchFileOperation {
		return &models.BatchFileOperation{
			OperationType:  models.OperationTypeMove,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: dst, SHA256: pin}}}),
		}
	}
	seed := func(t *testing.T, fs afero.Fs, bytes []byte) {
		require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o777))
		require.NoError(t, afero.WriteFile(fs, dst, bytes, 0o666))
	}

	t.Run("symlink occupant with pinned target bytes is retained", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seed(t, base, []byte("published"))
		targetInfo, err := base.Stat(dst)
		require.NoError(t, err)
		fs := newCleanupLinkEntryLstatFS(base, dst, targetInfo)
		cleanupGeneratedFilesFS(fs, newOp(sha256HexOf([]byte("published"))), "/dst-w161f")
		link, lerr := lstatRestoreSource(fs, dst)
		require.NoError(t, lerr)
		assert.NotZero(t, link.Mode()&os.ModeSymlink,
			"the foreign link is never unlinked — a following open would have matched the pin and removed it")
		got, err := afero.ReadFile(base, dst)
		require.NoError(t, err)
		assert.Equal(t, "published", string(got))
	})

	t.Run("unprovable destination is retained fail-closed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seed(t, base, []byte("published"))
		fs := newStatDenyFS(base, dst, errors.New("probe denied"))
		cleanupGeneratedFilesFS(fs, newOp(sha256HexOf([]byte("published"))), "/dst-w161f")
		got, err := afero.ReadFile(base, dst)
		require.NoError(t, err)
		assert.Equal(t, "published", string(got), "an unprovable destination is never deleted, pin or not")
	})
}

func TestRevertCleanupNoFollowRealSymlinks(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst", "lib", "W161G-001")
	require.NoError(t, os.MkdirAll(srcDir, 0o777))
	require.NoError(t, os.MkdirAll(dstDir, 0o777))
	videoSource := filepath.Join(srcDir, "W161G-001.mkv")
	videoTarget := filepath.Join(dstDir, "W161G-001.mkv")
	siblingSource := filepath.Join(srcDir, "W161G-001-cd2.mp4")
	siblingTarget := filepath.Join(dstDir, "W161G-001-cd2.mp4")
	require.NoError(t, os.WriteFile(videoTarget, []byte("video"), 0o666))
	require.NoError(t, os.WriteFile(siblingTarget, []byte("part two"), 0o666))
	danglingTarget := filepath.Join(srcDir, "gone.mp4")
	if err := os.Symlink(danglingTarget, siblingSource); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	stray := filepath.Join(dstDir, "W161G-001-stray.nfo")
	strayVictim := filepath.Join(root, "stray-victim.nfo")
	require.NoError(t, os.WriteFile(strayVictim, []byte("stray"), 0o666))
	if err := os.Symlink(strayVictim, stray); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	op := &models.BatchFileOperation{
		BatchJobID:    "job-w161g-nofollow",
		MovieID:       "W161G-001",
		OriginalPath:  videoSource,
		NewPath:       videoTarget,
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			PlannedDeletes: []models.DeleteEntry{
				{Path: siblingTarget, SHA256: sha256HexOf([]byte("part two"))},
				{Path: stray, SHA256: sha256HexOf([]byte("stray"))},
			},
			MoveBack: []models.FileMove{{OriginalPath: siblingSource, NewPath: siblingTarget}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	res, err := NewReverter(fs, repo).RevertBatch(ctx, "job-w161g-nofollow")
	require.NoError(t, err)
	require.Equal(t, 1, res.Succeeded)

	linkDest, err := os.Readlink(siblingSource)
	require.NoError(t, err)
	assert.Equal(t, danglingTarget, linkDest, "the foreign dangling symlink survives byte-for-byte — the rename back never ran")
	siblingBytes, siblingErr := os.ReadFile(siblingTarget)
	require.NoError(t, siblingErr, "the armed pinned target is retained — neither renamed over the link nor deleted by its pin")
	assert.Equal(t, "part two", string(siblingBytes))

	linkDest, err = os.Readlink(stray)
	require.NoError(t, err)
	assert.Equal(t, strayVictim, linkDest, "the hash pin never unlinked the foreign symlink")
	got, err := os.ReadFile(strayVictim)
	require.NoError(t, err)
	assert.Equal(t, "stray", string(got), "the link target's pinned bytes are intact")

	got, err = os.ReadFile(videoSource)
	require.NoError(t, err)
	assert.Equal(t, "video", string(got), "the ordinary column-driven primary still reverted")
}

func newOpenVanishFS(base afero.Fs, path string, info os.FileInfo) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onOpen: func(name string) (afero.File, error) {
				if filepath.Clean(name) == filepath.Clean(path) {
					return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
				}
				return base.Open(name)
			},
		},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == filepath.Clean(path) && info != nil {
				return info, true, nil
			}
			if lst, ok := base.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			fi, err := base.Stat(name)
			return fi, false, err
		},
	}
}

func TestCleanupGeneratedFilesFS_PlannedDeleteOpenVanishes(t *testing.T) {
	const dst = "/dst-w161h/lib/W161H-001-tray.jpg"
	newOp := func() *models.BatchFileOperation {
		return &models.BatchFileOperation{
			OperationType:  models.OperationTypeMove,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: dst, SHA256: sha256HexOf([]byte("published"))}}}),
		}
	}

	t.Run("pinned bytes under a failing open are never removed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o777))
		require.NoError(t, afero.WriteFile(base, dst, []byte("published"), 0o666))
		fs := newOpenVanishFS(base, dst, nil)
		cleanupGeneratedFilesFS(fs, newOp(), "/dst-w161h")
		got, err := afero.ReadFile(base, dst)
		require.NoError(t, err)
		assert.Equal(t, "published", string(got),
			"the open-vanish leg consumed the entry before the hash-and-remove arm — a matching pin alone never deletes")
		info, err := base.Stat(filepath.Dir(dst))
		require.NoError(t, err, "the still-occupied parent is never pruned")
		assert.True(t, info.IsDir())
	})
}

func TestRestoreNFOSoftFailureW24_CanonicalizeFallback(t *testing.T) {
	fs := afero.NewMemMapFs()
	op := &models.BatchFileOperation{
		ID:           2401,
		OriginalPath: filepath.Join(string(filepath.Separator), "w24-nfo", "title.mp4"),
		NFOPath:      filepath.Join(string(filepath.Separator), "w24-nfo", "title.nfo"),
		NFOSnapshot:  "<nfo>w24</nfo>",
	}
	canonicalizeErr := errors.New("w24 canonicalize failure")
	previousCanonicalizer := canonicalizeNFOPathFunc
	var gotDir string
	canonicalizeNFOPathFunc = func(dir string) (string, error) {
		gotDir = dir
		return "", canonicalizeErr
	}
	t.Cleanup(func() { canonicalizeNFOPathFunc = previousCanonicalizer })

	warning, result := restoreNFOSoftFailure(fs, op, op.NFOPath)

	require.Empty(t, warning, "the cleaned fallback directory should still permit the soft restore")
	require.Nil(t, result)
	require.Equal(t, filepath.Dir(op.OriginalPath), gotDir, "the injected failure must be the canonicalize call for the NFO directory")
	content, err := afero.ReadFile(fs, op.NFOPath)
	require.NoError(t, err)
	require.Equal(t, op.NFOSnapshot, string(content))
}

func TestCleanupEmptyDirDownwardFSW24_RemoveFailureStopsWalk(t *testing.T) {
	base := afero.NewMemMapFs()
	leaf := filepath.Join(string(filepath.Separator), "w24-remove-failure", "parent", "leaf")
	parent := filepath.Dir(leaf)
	require.NoError(t, base.MkdirAll(leaf, 0o755))

	fs, removed := newW24RemoveProbeFS(base, parent)
	cleanupEmptyDirDownwardFS(fs, leaf, filepath.Join(string(filepath.Separator), "w24-remove-failure"))

	require.Equal(t, []string{filepath.Clean(leaf), filepath.Clean(parent)}, *removed)
	_, err := base.Stat(leaf)
	require.True(t, os.IsNotExist(err), "the child remove should succeed before the parent remove fails")
	_, err = base.Stat(parent)
	require.NoError(t, err, "the directory whose Remove failed must remain")
}

func TestCleanupEmptyDirDownwardFSW24_RootBoundary(t *testing.T) {
	base := afero.NewMemMapFs()
	top := filepath.Join(string(filepath.Separator), "w24-root-boundary")
	leaf := filepath.Join(top, "a", "b")
	require.NoError(t, base.MkdirAll(leaf, 0o755))

	fs, removed := newW24RemoveProbeFS(base, "")
	cleanupEmptyDirDownwardFS(fs, leaf, "")

	require.Equal(t, []string{
		filepath.Clean(leaf),
		filepath.Clean(filepath.Dir(leaf)),
		filepath.Clean(top),
	}, *removed, "the walk must remove empty levels and stop when the parent is the filesystem root")
	for _, path := range []string{leaf, filepath.Dir(leaf), top} {
		_, err := base.Stat(path)
		require.True(t, os.IsNotExist(err), "%s should be removed", path)
	}
	require.NotContains(t, *removed, filepath.Clean(string(filepath.Separator)), "the root itself must not be removed")
}

func newW24RemoveProbeFS(base afero.Fs, failPath string) (*hookFS, *[]string) {
	var removed []string
	return &hookFS{
		Fs: base,
		onRemove: func(name string) error {
			clean := filepath.Clean(name)
			removed = append(removed, clean)
			if failPath != "" && clean == filepath.Clean(failPath) {
				return errors.New("w24 remove failure")
			}
			return base.Remove(name)
		},
	}, &removed
}

func TestRestoreReplacementJournalW15_MarkerClaimErrorFailsClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	fixture := &p3Fixture{fs: base, repo: repo}
	op, dest := fixture.addAppliedOp(t, "job-w15", "W15-ERROR", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	markerErr := errors.New("w15 marker claim wedged")
	fs := &hookFS{Fs: base, onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if strings.HasSuffix(filepath.ToSlash(name), fsutil.ReplacementBusySuffix) {
			return nil, markerErr
		}
		return base.OpenFile(name, flag, perm)
	}}

	restored, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, markerErr)
	require.Empty(t, restored)
	require.Equal(t, "new", p3ReadFile(t, base, dest), "marker arbitration failure must not install bytes")
	_, err = base.Stat(dest + ".dlbak.a")
	require.NoError(t, err, "marker arbitration failure must retain the backup")
	_, err = base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist, "a failed claim must not leave a marker")
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "marker arbitration failure must not consume the journal")
}

func TestRevertW23B_SerializesOperationAndRunsPrimaryOnce(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dests := newW23BMultiDestinationOp(t, base, repo)
	fs := &w23bRestoreGateFs{
		Fs:              base,
		firstBackupOpen: make(chan struct{}),
		releaseFirst:    make(chan struct{}),
		primarySource:   op.NewPath,
		primaryTarget:   op.OriginalPath,
	}
	first := *op
	second := *op
	r1 := NewReverter(fs, repo)
	r2 := NewReverter(fs, repo)

	var wg sync.WaitGroup
	results := make([]*RevertFileResult, 2)
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0], errs[0] = r1.revertFile(context.Background(), &first)
	}()

	select {
	case <-fs.firstBackupOpen:
	case <-time.After(time.Second):
		t.Fatal("first revert did not reach the restore gate")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1], errs[1] = r2.revertFile(context.Background(), &second)
	}()
	waitForW23BRevertWaiter(t, op.ID)
	close(fs.releaseFirst)
	wg.Wait()

	require.NoError(t, errs[0])
	require.NotNil(t, results[0])
	require.Equal(t, models.RevertOutcomeReverted, results[0].Outcome)
	require.ErrorIs(t, errs[1], ErrBatchAlreadyReverted)
	require.Nil(t, results[1])
	require.Equal(t, 1, fs.primaryMoveCount())
	require.Equal(t, 4, fs.backupOpenCount(),
		"the winner opens each backup exactly twice: the no-follow restore read + the pre-unlink identity verify open (quarantine-reservation draws ride along and are excluded)")

	for _, dest := range dests {
		rowBytes, err := afero.ReadFile(base, dest)
		require.NoError(t, err)
		if strings.HasSuffix(dest, "poster.jpg") {
			require.Equal(t, "old-poster", string(rowBytes))
		} else {
			require.Equal(t, "old-fanart", string(rowBytes))
		}
	}
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, gf.Replacements)
}

func TestRevertW23B_LateFreshStatusSkipsPrimary(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, dests := newW23BSingleDestinationOp(t, base, repo)
	dest := dests[0]
	backup := dest + ".dlbak.3333333333333333"
	stale := *op

	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), config.FilePerm))
	require.NoError(t, base.Remove(backup))
	fresh, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(fresh.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements = nil
	fresh.GeneratedFiles = models.MarshalLedgerJSON(gf)
	fresh.RevertStatus = models.RevertStatusReverted
	require.NoError(t, repo.Update(context.Background(), fresh))

	fs := &w23bRestoreGateFs{
		Fs:              base,
		firstBackupOpen: make(chan struct{}),
		releaseFirst:    make(chan struct{}),
		primarySource:   stale.NewPath,
		primaryTarget:   stale.OriginalPath,
	}
	result, err := NewReverter(fs, repo).revertFile(context.Background(), &stale)
	require.ErrorIs(t, err, ErrBatchAlreadyReverted)
	require.Nil(t, result)
	require.Equal(t, 0, fs.primaryMoveCount())
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
}

func TestRestoreReplacementJournalW23B_HoldsBusyAndJournalLocksThroughConsumption(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	op, dests := newW23BSingleDestinationOp(t, base, baseRepo)
	repo := &w23bBlockingUpdateRepo{
		p3OpRepo: baseRepo,
		fs:       base,
		dest:     dests[0],
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
	}

	done := make(chan error, 1)
	go func() {
		_, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		done <- err
	}()

	select {
	case <-repo.entered:
	case <-time.After(time.Second):
		t.Fatal("restore did not reach journal persistence")
	}
	require.True(t, repo.busyHeld)
	acquired := make(chan struct{})
	go func() {
		release := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID))
		close(acquired)
		release()
	}()
	select {
	case <-acquired:
		t.Fatal("journal lock was released before consumption update completed")
	case <-time.After(50 * time.Millisecond):
	}
	close(repo.release)

	require.NoError(t, <-done)
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("journal lock waiter did not proceed after consumption")
	}
	_, err := base.Stat(fsutil.ReplacementBusyPath(dests[0]))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRestoreReplacementJournalW23B_FreshRowFailures(t *testing.T) {
	t.Run("find error", func(t *testing.T) {
		base := afero.NewMemMapFs()
		baseRepo := newP3OpRepo()
		op, _ := newW23BSingleDestinationOp(t, base, baseRepo)
		sentinel := errors.New("fresh row unavailable")
		repo := &hookJournalRepo{
			BatchFileOperationRepositoryInterface: baseRepo,
			onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) {
				return nil, sentinel
			},
		}
		_, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		require.ErrorIs(t, err, sentinel)
	})

	t.Run("nil row", func(t *testing.T) {
		base := afero.NewMemMapFs()
		baseRepo := newP3OpRepo()
		op, _ := newW23BSingleDestinationOp(t, base, baseRepo)
		repo := &hookJournalRepo{
			BatchFileOperationRepositoryInterface: baseRepo,
			onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) {
				return nil, nil
			},
		}
		_, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		require.Error(t, err)
		require.Contains(t, err.Error(), "row not found")
	})

	t.Run("malformed row", func(t *testing.T) {
		base := afero.NewMemMapFs()
		baseRepo := newP3OpRepo()
		op, _ := newW23BSingleDestinationOp(t, base, baseRepo)
		repo := &hookJournalRepo{
			BatchFileOperationRepositoryInterface: baseRepo,
			onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
				row, err := baseRepo.FindByID(ctx, id)
				if err != nil {
					return row, err
				}
				row.GeneratedFiles = `{"replacements":broken`
				return row, nil
			},
		}
		_, err := NewReverter(base, repo).restoreReplacementJournal(context.Background(), op)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to re-parse journal")
	})
}

func TestConsumeReplacementEntryW23B_AlreadyConsumedIsNoop(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op, _ := newW23BSingleDestinationOp(t, base, repo)
	fresh, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(fresh.GeneratedFiles)
	require.NoError(t, err)
	entry := gf.Replacements[0]
	gf.Replacements = nil
	fresh.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), fresh))

	stale := *op
	require.NoError(t, NewReverter(base, repo).consumeReplacementEntry(context.Background(), &stale, entry))
	require.Empty(t, mustJournal(&stale))
}

func TestRevertW23B_WaiterRefreshFailures(t *testing.T) {
	cases := []struct {
		name string
		repo database.BatchFileOperationRepositoryInterface
		want string
	}{
		{name: "find error", repo: &hookJournalRepo{
			BatchFileOperationRepositoryInterface: newP3OpRepo(),
			onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) {
				return nil, errors.New("waiter row unavailable")
			},
		}, want: "after acquiring revert lock"},
		{name: "nil row", repo: &hookJournalRepo{
			BatchFileOperationRepositoryInterface: newP3OpRepo(),
			onFindByID: func(context.Context, uint) (*models.BatchFileOperation, error) {
				return nil, nil
			},
		}, want: "row not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldLocks := revertOperationLocks
			revertOperationLocks = newOperationRevertLockRegistry()
			defer func() { revertOperationLocks = oldLocks }()
			op := &models.BatchFileOperation{ID: 23000 + uint(len(tc.name)), RevertStatus: models.RevertStatusApplied}
			key := fmt.Sprintf("rev-op:%d", op.ID)
			release, _ := revertOperationLocks.acquire(key)
			released := false
			defer func() {
				if !released {
					release()
				}
			}()
			done := make(chan error, 1)
			go func() {
				_, err := NewReverter(afero.NewMemMapFs(), tc.repo).revertFile(context.Background(), op)
				done <- err
			}()
			waitForW23BRevertWaiter(t, op.ID)
			release()
			released = true
			err := <-done
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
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

func newW23BMultiDestinationOp(t *testing.T, fs afero.Fs, repo *p3OpRepo) (*models.BatchFileOperation, []string) {
	t.Helper()
	newPath := "/dst/W23B/W23B.mkv"
	originalPath := "/src/W23B.mkv"
	dests := []string{"/dst/W23B/poster.jpg", "/dst/W23B/fanart.jpg"}
	backups := []string{dests[0] + ".dlbak.1111111111111111", dests[1] + ".dlbak.2222222222222222"}
	require.NoError(t, fs.MkdirAll(filepath.Dir(newPath), config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, newPath, []byte("video"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dests[0], []byte("new-poster"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dests[1], []byte("new-fanart"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backups[0], []byte("old-poster"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backups[1], []byte("old-fanart"), config.FilePerm))
	op := &models.BatchFileOperation{
		BatchJobID:    "job-w23b",
		MovieID:       "W23B",
		OriginalPath:  originalPath,
		NewPath:       newPath,
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{
				{Destination: dests[0], Backup: backups[0], DestSeq: 1, Installed: true},
				{Destination: dests[1], Backup: backups[1], DestSeq: 1, Installed: true},
			},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op, dests
}

func newW23BSingleDestinationOp(t *testing.T, fs afero.Fs, repo *p3OpRepo) (*models.BatchFileOperation, []string) {
	t.Helper()
	newPath := "/dst/W23B-SINGLE/W23B-SINGLE.mkv"
	originalPath := "/src/W23B-SINGLE.mkv"
	dest := "/dst/W23B-SINGLE/poster.jpg"
	backup := dest + ".dlbak.3333333333333333"
	require.NoError(t, fs.MkdirAll(filepath.Dir(newPath), config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, newPath, []byte("video"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("new"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		BatchJobID:    "job-w23b-single",
		MovieID:       "W23B-SINGLE",
		OriginalPath:  originalPath,
		NewPath:       newPath,
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op, []string{dest}
}

type w23bRestoreGateFs struct {
	afero.Fs
	firstBackupOpen chan struct{}
	releaseFirst    chan struct{}
	primarySource   string
	primaryTarget   string
	mu              sync.Mutex
	blocked         bool
	backupOpens     int
	primaryMoves    int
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

func (f *w23bRestoreGateFs) backupOpenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.backupOpens
}

func (f *w23bRestoreGateFs) primaryMoveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.primaryMoves
}

type w23bBlockingUpdateRepo struct {
	*p3OpRepo
	fs       afero.Fs
	dest     string
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
	busyHeld bool
}

func (r *w23bBlockingUpdateRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	r.once.Do(func() {
		_, err := r.fs.Stat(fsutil.ReplacementBusyPath(r.dest))
		r.busyHeld = err == nil
		close(r.entered)
		<-r.release
	})
	return r.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestRevertW26_PreemptAfterIncrementRefreshesBeforeAbort(t *testing.T) {
	base := afero.NewMemMapFs()
	repo := newP3OpRepo()
	op := newW26UpdateOp(t, base, repo, 26001)
	calls := &w26RevertCalls{}

	locks := newOperationRevertLockRegistry()
	firstIncremented := make(chan struct{})
	releaseFirst := make(chan struct{})
	acquired := make(chan bool, 2)
	var firstGap atomic.Bool
	var releaseGap sync.Once
	locks.afterActiveIncrement = func(string) {
		if firstGap.CompareAndSwap(false, true) {
			close(firstIncremented)
			<-releaseFirst
		}
	}
	locks.afterAcquire = func(_ string, waited bool) {
		acquired <- waited
	}

	oldLocks := revertOperationLocks
	revertOperationLocks = locks
	t.Cleanup(func() {
		revertOperationLocks = oldLocks
		releaseGap.Do(func() { close(releaseFirst) })
	})

	r1 := NewReverter(base, repo)
	r2 := NewReverter(base, repo)
	r1.fsReverter = calls
	r2.fsReverter = calls
	first := *op
	second := *op
	type revertCall struct {
		result *RevertFileResult
		err    error
	}
	firstDone := make(chan revertCall, 1)
	secondDone := make(chan revertCall, 1)

	go func() {
		result, err := r1.revertFile(context.Background(), &first)
		firstDone <- revertCall{result: result, err: err}
	}()
	waitForW26(t, firstIncremented, "first revert did not reach the post-increment gap")

	go func() {
		result, err := r2.revertFile(context.Background(), &second)
		secondDone <- revertCall{result: result, err: err}
	}()

	select {
	case waited := <-acquired:
		require.True(t, waited, "the waiter classification must remain true even when it acquires first")
	case <-time.After(time.Second):
		t.Fatal("waiter did not acquire the keyed operation lock first")
	}

	select {
	case got := <-secondDone:
		require.NoError(t, got.err)
		require.NotNil(t, got.result)
		require.Equal(t, models.RevertOutcomeReverted, got.result.Outcome)
	case <-time.After(time.Second):
		t.Fatal("waiter did not complete the revert")
	}

	releaseGap.Do(func() { close(releaseFirst) })
	select {
	case waited := <-acquired:
		require.False(t, waited, "the preempted primary still acquired with waited=false")
	case <-time.After(time.Second):
		t.Fatal("preempted revert did not acquire the keyed operation lock")
	}
	select {
	case got := <-firstDone:
		require.ErrorIs(t, got.err, ErrBatchAlreadyReverted)
		require.Nil(t, got.result)
	case <-time.After(time.Second):
		t.Fatal("preempted revert did not finish after the waiter")
	}

	require.Equal(t, 1, calls.cleanupGeneratedCount())
	require.Equal(t, 1, calls.restoreNFOCount())
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	require.Equal(t, models.RevertStatusReverted, first.RevertStatus,
		"the preempted caller must resume from the fresh terminal row")
}

func TestRevertW26_FreshJournalStatusAbortsBeforePrimary(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	dest := "/dst/W26-FRESH/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	newPath := "/dst/W26-FRESH/W26-FRESH.mkv"
	require.NoError(t, base.MkdirAll(filepath.Dir(newPath), config.DirPerm))
	require.NoError(t, afero.WriteFile(base, newPath, []byte("video"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, dest, []byte("new"), config.FilePerm))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), config.FilePerm))
	op := &models.BatchFileOperation{
		BatchJobID:    "job-w26-fresh",
		MovieID:       "W26-FRESH",
		OriginalPath:  "/src/W26-FRESH.mkv",
		NewPath:       newPath,
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Replacements: []models.ReplacementEntry{{Destination: dest, Backup: backup, DestSeq: 1, Installed: true}},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, baseRepo.Create(context.Background(), op))
	var mu sync.Mutex
	callsCount := 0
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: baseRepo,
		onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
			mu.Lock()
			callsCount++
			call := callsCount
			mu.Unlock()
			row, err := baseRepo.FindByID(ctx, id)
			if err != nil {
				return row, err
			}
			if call >= 2 {
				row.GeneratedFiles = ""
				row.RevertStatus = models.RevertStatusReverted
			}
			return row, nil
		},
	}
	calls := &w26RevertCalls{}
	r := NewReverter(base, repo)
	r.fsReverter = calls
	stale := *op

	result, err := r.revertFile(context.Background(), &stale)
	require.ErrorIs(t, err, ErrBatchAlreadyReverted)
	require.Nil(t, result)
	require.Equal(t, 0, calls.primaryCount())
	require.Equal(t, 0, calls.cleanupGeneratedCount())
	require.Equal(t, 0, calls.restoreNFOCount())
	require.Equal(t, models.RevertStatusReverted, stale.RevertStatus)
}

func TestRestoreNFOHardFailureW26_MkdirError(t *testing.T) {
	repo := newP3OpRepo()
	op := &models.BatchFileOperation{ID: 26003, NFOSnapshot: "<original/>", NFOPath: "/w26-nfo/movie.nfo"}
	fs := &hookFS{Fs: afero.NewMemMapFs(), onMkdirAll: func(string, os.FileMode) error { return errors.New("mkdir blocked") }}

	warning, result := restoreNFOFS(context.Background(), fs, repo, op, true)
	require.Empty(t, warning)
	require.NotNil(t, result)
	require.Equal(t, models.RevertReasonNFORestoreFailed, result.Reason)
}

type w26RevertCalls struct {
	mu      sync.Mutex
	primary int
	cleanup int
	nfo     int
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

func (c *w26RevertCalls) primaryCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.primary
}

func (c *w26RevertCalls) cleanupGeneratedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cleanup
}

func (c *w26RevertCalls) restoreNFOCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nfo
}

func newW26UpdateOp(t *testing.T, fs afero.Fs, repo *p3OpRepo, id uint) *models.BatchFileOperation {
	t.Helper()
	anchor := fmt.Sprintf("/src/W26-%d/W26-%d.mkv", id, id)
	require.NoError(t, fs.MkdirAll(filepath.Dir(anchor), config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, anchor, []byte("video"), config.FilePerm))
	op := &models.BatchFileOperation{
		ID:            id,
		BatchJobID:    fmt.Sprintf("job-w26-%d", id),
		MovieID:       fmt.Sprintf("W26-%d", id),
		OriginalPath:  anchor,
		NewPath:       anchor,
		OperationType: models.OperationTypeUpdate,
		NFOSnapshot:   "<original/>",
		NFOPath:       fmt.Sprintf("/src/W26-%d/W26-%d.nfo", id, id),
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			Delete: []string{fmt.Sprintf("/src/W26-%d/generated.jpg", id)},
		}),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	return op
}

func waitForW26(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal(message)
	}
}

func TestReverterCoverageW2D_MalformedReplacementJournal(t *testing.T) {
	r := &Reverter{fs: afero.NewMemMapFs(), batchFileOpRepo: newP3OpRepo()}
	op := &models.BatchFileOperation{ID: 101, GeneratedFiles: `{"replacements":broken`}

	restored, err := r.restoreReplacementJournal(context.Background(), op)
	require.Error(t, err)
	require.Empty(t, restored)
	require.Contains(t, err.Error(), "failed to parse replacement journal")
}

func TestReverterCoverageW2D_PhaseTwoBlocking(t *testing.T) {
	ctx := context.Background()
	dest := "/out/W2D-PHASE/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"

	op := &models.BatchFileOperation{
		ID:             201,
		GeneratedFiles: covW2DJournal(t, dest, backup, 1),
	}
	blocker := models.BatchFileOperation{
		ID:           202,
		MovieID:      "W2D-BLOCKER",
		RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: covW2DJournal(t, dest,
			dest+".dlbak.fedcba9876543210", 2),
	}
	baseRepo := newP3OpRepo()
	calls := 0
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: baseRepo,
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			calls++
			if calls == 1 {
				return nil, nil
			}
			return []models.BatchFileOperation{blocker}, nil
		},
	}
	r := &Reverter{fs: afero.NewMemMapFs(), batchFileOpRepo: repo}

	restored, err := r.restoreReplacementJournal(ctx, op)
	require.Error(t, err)
	var newer *NewerAppliedDestError
	require.ErrorAs(t, err, &newer)
	require.Empty(t, restored)
	require.Equal(t, 2, calls, "preflight and lock-gated checks must both run")
}

func TestReverterCoverageW2D_SweepJournaledDestinations(t *testing.T) {
	ctx := context.Background()

	t.Run("nil sweeper", func(t *testing.T) {
		(&Reverter{}).sweepJournaledDestinations(ctx, nil)
	})

	t.Run("malformed ledger is skipped", func(t *testing.T) {
		r := &Reverter{sweeper: &ReplacementSweeper{}}
		r.sweepJournaledDestinations(ctx, []models.BatchFileOperation{
			{GeneratedFiles: `{"replacements":broken`},
		})
	})

	t.Run("sweeper error is best effort", func(t *testing.T) {
		broken := newCovW2DErrorIndexRepo(newP3OpRepo(), errors.New("index unavailable"))
		r := &Reverter{
			sweeper: NewReplacementSweeper(afero.NewMemMapFs(), broken),
		}
		r.sweepJournaledDestinations(ctx, []models.BatchFileOperation{{
			GeneratedFiles: covW2DJournal(t,
				"/out/W2D-SWEEP/poster.jpg",
				"/out/W2D-SWEEP/poster.jpg.dlbak.0123456789abcdef", 1),
		}})
	})
}

func TestReverterCoverageW2D_CheckDestBlockingMalformedRow(t *testing.T) {
	ctx := context.Background()
	dest := "/out/W2D-MALFORMED/poster.jpg"
	rows := []models.BatchFileOperation{{
		ID:             402,
		MovieID:        "W2D-MALFORMED",
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: `{"replacements":broken`,
	}}
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: newP3OpRepo(),
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return rows, nil
		},
	}
	r := &Reverter{batchFileOpRepo: repo}
	self := &models.BatchFileOperation{ID: 401, RevertStatus: models.RevertStatusApplied}

	require.NoError(t, r.checkDestBlocking(ctx, self, dest, 1))
}

func TestReverterCoverageW2D_MaxJournalSeqMalformed(t *testing.T) {
	op := &models.BatchFileOperation{GeneratedFiles: `{"replacements":broken`}
	require.Zero(t, maxJournalSeq(op))
}

func TestReverterCoverageW2D_OperationsRetrySystemError(t *testing.T) {
	ctx := context.Background()
	op := models.BatchFileOperation{ID: 501, MovieID: "W2D-RETRY"}
	calls := 0

	outcomes := (&Reverter{}).revertOperations(ctx, []models.BatchFileOperation{op},
		func(_ context.Context, got *models.BatchFileOperation) (*RevertFileResult, error) {
			calls++
			if calls == 1 {
				return (&RevertFileResult{OperationID: got.ID}).withRetryable(&NewerAppliedDestError{}), nil
			}
			return nil, errors.New("retry system failure")
		})

	require.Equal(t, 2, calls)
	require.Len(t, outcomes, 1)
	require.Equal(t, models.RevertOutcomeFailed, outcomes[0].Outcome)
	require.Equal(t, "retry system failure", outcomes[0].Error)
}

func TestReverterCoverageW2D_StartupSweepError(t *testing.T) {
	broken := newCovW2DErrorIndexRepo(newP3OpRepo(), errors.New("startup index unavailable"))
	SweepOnStartup(afero.NewMemMapFs(), broken)
}

func covW2DJournal(t *testing.T, dest, backup string, seq int64) string {
	t.Helper()
	raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{
		Destination: dest,
		Backup:      backup,
		DestSeq:     seq,
	}}})
	require.NoError(t, err)
	return string(raw)
}

func newCovW2DErrorIndexRepo(base *p3OpRepo, err error) *hookJournalRepo {
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: base,
		onFindOperationsWithReplacements: func(context.Context) ([]models.BatchFileOperation, error) {
			return nil, err
		},
	}
}

func newCovW7HistoryRenameFS(base afero.Fs, dest string) (*hookFS, *string) {
	var renamedFrom string
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) {
				renamedFrom = oldname
			}
			return base.Rename(oldname, newname)
		},
	}, &renamedFrom
}

func resetHistoryRestoreCounterForW7(t *testing.T) {
	t.Helper()
	previous := restoreCopyNonce.Load()
	restoreCopyNonce.Store(0)
	t.Cleanup(func() { restoreCopyNonce.Store(previous) })
}

func TestReverterCoverageW7_RestoreStageSymlinkRetry(t *testing.T) {
	baseDir := t.TempDir()
	dest := filepath.Join(baseDir, "poster.jpg")
	backup := dest + ".dlbak.0123456789abcdef"
	victim := filepath.Join(baseDir, "victim.bin")
	link := dest + ".rstr.1"
	if err := os.WriteFile(victim, []byte("victim-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("restored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	resetHistoryRestoreCounterForW7(t)

	fs, renamedFrom := newCovW7HistoryRenameFS(afero.NewOsFs(), dest)
	require.NoError(t, copyRestoreBytes(fs, backup, dest))
	require.Equal(t, dest+".rstr.2", *renamedFrom, "symlink slot must be skipped")
	require.Equal(t, "victim-bytes", string(mustRead2(t, fs, victim)))
	require.Equal(t, "restored", string(mustRead2(t, fs, dest)))
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the colliding symlink must remain a symlink")
}

func TestRecoverInPlaceMoveAnchorOnlyUsesConsumedSourceIntents(t *testing.T) {
	for _, state := range []string{"directory-landed", "scratch-live", "source-retained", "invalid-ledger", "no-live-intent"} {
		t.Run(state, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			root := t.TempDir()
			original := filepath.Join(root, "incoming", "video.mkv")
			scratch := filepath.Join(root, "scratch", "video.mkv")
			landed := filepath.Join(root, "renamed", "video.mkv")
			for _, dir := range []string{filepath.Dir(original), filepath.Dir(scratch), filepath.Dir(landed)} {
				require.NoError(t, fs.MkdirAll(dir, 0o755))
			}
			ledger := models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: "unrelated", NewPath: landed}, {OriginalPath: original}, {OriginalPath: original, NewPath: filepath.Dir(landed)}, {OriginalPath: original, NewPath: landed}}}
			op := &models.BatchFileOperation{OriginalPath: original, NewPath: scratch, OriginalDirPath: filepath.Dir(original), InPlaceRenamed: true, OperationType: models.OperationTypeMove, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
			switch state {
			case "directory-landed":
				require.NoError(t, afero.WriteFile(fs, landed, []byte("owned"), 0o644))
			case "scratch-live":
				require.NoError(t, afero.WriteFile(fs, scratch, []byte("owned"), 0o644))
			case "source-retained":
				require.NoError(t, afero.WriteFile(fs, original, []byte("retained"), 0o644))
				require.NoError(t, afero.WriteFile(fs, landed, []byte("unexecuted destination"), 0o644))
			case "invalid-ledger":
				op.GeneratedFiles = "{"
			}
			NewReverter(fs, nil).recoverInPlaceMoveAnchor(op)
			if state == "directory-landed" {
				require.Equal(t, landed, op.NewPath)
			} else {
				require.Equal(t, scratch, op.NewPath)
			}
		})
	}
}

func TestCleanupInPlaceGeneratedPathsFollowRestoredDirectory(t *testing.T) {
	fs := afero.NewMemMapFs()
	root := t.TempDir()
	current, original := filepath.Join(root, "renamed"), filepath.Join(root, "incoming")
	require.NoError(t, fs.MkdirAll(original, 0o755))
	outside := filepath.Join(root, "outside.nfo")
	for path, body := range map[string]string{filepath.Join(original, "video-original.mkv"): "video", filepath.Join(original, "video.nfo"): "generated", filepath.Join(original, "pinned.jpg"): "pinned", filepath.Join(original, "video.en.srt"): "subtitle", outside: "outside generated"} {
		require.NoError(t, afero.WriteFile(fs, path, []byte(body), 0o644))
	}
	digest := sha256.Sum256([]byte("pinned"))
	ledger := models.GeneratedFilesJSON{
		Delete:         []string{"", filepath.Join(current, "video.nfo"), outside},
		PlannedDeletes: []models.DeleteEntry{{Path: filepath.Join(current, "pinned.jpg"), SHA256: hex.EncodeToString(digest[:])}},
		MoveBack:       []models.FileMove{{OriginalPath: filepath.Join(original, "video-original.en.srt"), NewPath: filepath.Join(current, "video.en.srt")}},
	}
	op := &models.BatchFileOperation{OperationType: models.OperationTypeMove, OriginalPath: filepath.Join(original, "video-original.mkv"), NewPath: filepath.Join(current, "video.mkv"), OriginalDirPath: original, InPlaceRenamed: true, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	cleanupGeneratedFilesFS(fs, op, root)
	for _, path := range []string{filepath.Join(original, "video.nfo"), filepath.Join(original, "pinned.jpg"), filepath.Join(original, "video.en.srt"), outside} {
		exists, err := afero.Exists(fs, path)
		require.NoError(t, err)
		require.False(t, exists, path)
	}
	for _, path := range []string{op.OriginalPath, filepath.Join(original, "video-original.en.srt")} {
		exists, err := afero.Exists(fs, path)
		require.NoError(t, err)
		require.True(t, exists, path)
	}
}

func TestCleanupGeneratedFilesFS_LegacyMoveBackDeleteFailureIsBestEffort(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/dst/LEG-200", 0777))
	require.NoError(t, afero.WriteFile(base, "/dst/LEG-200/LEG-200.srt", []byte("installed-copy"), 0666))
	require.NoError(t, base.MkdirAll("/src", 0777))
	require.NoError(t, afero.WriteFile(base, "/src/LEG-200.srt", []byte("retained-original"), 0666))

	fs := &removeFailFs{Fs: base, victim: "/dst/LEG-200/LEG-200.srt"}
	op := &models.BatchFileOperation{
		OperationType: models.OperationTypeCopy,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			MoveBack: []models.FileMove{{OriginalPath: "/src/LEG-200.srt", NewPath: "/dst/LEG-200/LEG-200.srt"}},
		}),
	}
	cleanupGeneratedFilesFS(fs, op, "/dst")

	exists, err := afero.Exists(base, "/dst/LEG-200/LEG-200.srt")
	require.NoError(t, err)
	assert.True(t, exists, "best-effort remove failure leaves the installed copy in place")
	orig, err := afero.ReadFile(base, "/src/LEG-200.srt")
	require.NoError(t, err)
	assert.Equal(t, []byte("retained-original"), orig,
		"original never overwritten — not even as a fallback for the failed delete")
}

func newNFOWriteErrorFS(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if len(name) >= 4 && name[len(name)-4:] == ".nfo" && flag&os.O_CREATE != 0 {
				return nil, fmt.Errorf("write error: NFO file blocked")
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

func TestMiss_CheckAnchor_AccessDenied(t *testing.T) {
	fs, mockRepo, _ := setupReverterTest(t)

	createTestFile(t, fs, "/dst/file.mp4", "video")

	errorFs := &hookFS{Fs: fs, onStat: func(name string) (os.FileInfo, error) {
		if name == "/dst/file.mp4" {
			return nil, fmt.Errorf("permission denied")
		}
		return fs.Stat(name)
	}}
	errorReverter := NewReverter(errorFs, mockRepo)

	op := &models.BatchFileOperation{
		ID:            9070,
		BatchJobID:    "batch-miss",
		MovieID:       "ABC-123",
		OriginalPath:  "/src/file.mp4",
		NewPath:       "/dst/file.mp4",
		OperationType: models.OperationTypeMove,
		RevertStatus:  models.RevertStatusApplied,
	}

	mockRepo.On("FindByID", mock.Anything, uint(9070)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(9070), models.RevertStatusFailed).Return(nil)

	res, err := errorReverter.revertFile(context.Background(), op)
	require.NoError(t, err)
	assert.Equal(t, models.RevertOutcomeFailed, res.Outcome)
	assert.Equal(t, models.RevertReasonAccessDenied, res.Reason)

	mockRepo.AssertExpectations(t)
}

func newMoveBackLatePlantFS(base afero.Fs, trigger, plant string, data []byte) (*hookFS, *bool) {
	planted := false
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			if !planted && filepath.Clean(name) == filepath.Clean(trigger) {
				if err := afero.WriteFile(base, plant, data, 0o666); err != nil {
					return nil, err
				}
				planted = true
			}
			return base.Open(name)
		},
	}, &planted
}

func moveBackLateOp(src, dst, pinned string, pinBytes []byte) *models.BatchFileOperation {
	return &models.BatchFileOperation{
		OperationType: models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
			PlannedDeletes: []models.DeleteEntry{{Path: pinned, SHA256: sha256HexOf(pinBytes)}},
			MoveBack:       []models.FileMove{{OriginalPath: src, NewPath: dst}},
		}),
	}
}

func TestCleanupGeneratedFilesFS_MoveBackLateOccupantInProbeGapRetainedNoReplace(t *testing.T) {
	pinBytes := []byte("pinned subtitle bytes streaming through the hash leg")
	moved := []byte("moved sibling payload")
	occupant := []byte("foreign late occupant — recreated after the vacancy probe")

	t.Run("osfs", func(t *testing.T) {
		base := afero.NewOsFs()
		root := t.TempDir()
		src := filepath.Join(root, "src", "W161N-001-cd2.mp4")
		dst := filepath.Join(root, "dst", "lib", "W161N-001-cd2.mp4")
		pinned := filepath.Join(root, "dst", "lib", "W161N-001-cd2.srt")
		require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o777))
		require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o777))
		require.NoError(t, afero.WriteFile(base, dst, moved, 0o666))
		require.NoError(t, afero.WriteFile(base, pinned, pinBytes, 0o666))
		fs, planted := newMoveBackLatePlantFS(base, pinned, src, occupant)

		cleanupGeneratedFilesFS(fs, moveBackLateOp(src, dst, pinned, pinBytes), filepath.Join(root, "dst"))

		require.True(t, *planted, "the occupant genuinely landed inside the probe→rename gap")
		got, err := afero.ReadFile(base, src)
		require.NoError(t, err)
		assert.Equal(t, occupant, got, "the late occupant is never replaced by the move-back")
		got, err = afero.ReadFile(base, dst)
		require.NoError(t, err, "recovery suppressed — the moved sibling stays put alongside the occupant")
		assert.Equal(t, moved, got)
	})
}

func newStatDenyFS(base afero.Fs, path string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		onStat: func(name string) (os.FileInfo, error) {
			if name == path {
				return nil, err
			}
			return base.Stat(name)
		},
	}
}

func sha256HexOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestCleanupGeneratedFilesFS_MoveBackMalformedRowsLeaveRemainingRowsAlone(t *testing.T) {
	const (
		src            = "/src/ABC-123-cd2.mp4"
		dst            = "/dst/lib/ABC-123-cd2.mp4"
		consumedSrc    = "/src/ABC-123-cd3.mp4"
		consumedDst    = "/dst/lib/ABC-123-cd3.mp4"
		orphanTarget   = "/dst/lib/ABC-123-cd4.mp4"
		headlessSource = "/src/never-targeted.mp4"
	)
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/src", 0o777))
	require.NoError(t, fs.MkdirAll("/dst/lib", 0o777))
	require.NoError(t, afero.WriteFile(fs, src, []byte("user re-edit"), 0o666))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("part two"), 0o666))
	require.NoError(t, afero.WriteFile(fs, consumedDst, []byte("part three"), 0o666))

	op := &models.BatchFileOperation{
		OperationType: models.OperationTypeMove,
		OriginalPath:  headlessSource,
		NewPath:       "",
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{MoveBack: []models.FileMove{
			{OriginalPath: "", NewPath: orphanTarget},
			{OriginalPath: src, NewPath: dst},
			{OriginalPath: headlessSource, NewPath: ""},
			{OriginalPath: consumedSrc, NewPath: consumedDst},
		}}),
	}
	cleanupGeneratedFilesFS(fs, op, "/dst")

	for _, p := range []string{orphanTarget, headlessSource} {
		if _, err := fs.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("malformed MoveBack rows executed nothing, but %s appeared: %v", p, err)
		}
	}
	srcBytes, err := afero.ReadFile(fs, src)
	require.NoError(t, err, "the probe reached the present-source row behind the first continue")
	assert.Equal(t, "user re-edit", string(srcBytes), "suppression held — the source was never renamed over")
	dstBytes, err := afero.ReadFile(fs, dst)
	require.NoError(t, err)
	assert.Equal(t, "part two", string(dstBytes), "the suppressed destination was retained unpinned")
	restored, err := afero.ReadFile(fs, consumedSrc)
	require.NoError(t, err, "the consumed row behind the second continue still renamed back")
	assert.Equal(t, "part three", string(restored))
	if _, err := fs.Stat(consumedDst); !os.IsNotExist(err) {
		t.Fatalf("the consumed row vacated its destination: %v", err)
	}
}

func w19PendingReplacement(t *testing.T, fixture *p3Fixture, movieID, pendingKind string, destBytes, backupBytes []byte) (*models.BatchFileOperation, string, string) {
	t.Helper()
	dir := "/dst/" + movieID
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, fixture.fs.MkdirAll(dir, config.DirPerm))
	require.NoError(t, afero.WriteFile(fixture.fs, dir+"/"+movieID+".mkv", []byte("video-"+movieID), config.FilePerm))
	if destBytes != nil {
		require.NoError(t, afero.WriteFile(fixture.fs, dest, destBytes, config.FilePerm))
	}
	if backupBytes != nil {
		require.NoError(t, afero.WriteFile(fixture.fs, backup, backupBytes, config.FilePerm))
	}

	entry := models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: 1}
	require.True(t, entry.SetRestorePending(pendingKind))
	raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{entry}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-w19k", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv",
		NewPath:       dir + "/" + movieID + ".mkv",
		OperationType: models.OperationTypeMove, GeneratedFiles: raw,
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, fixture.repo.Create(context.Background(), op))
	return op, dest, backup
}

func w19Journal(t *testing.T, repo *p3OpRepo, id uint) models.GeneratedFilesJSON {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return gf
}

func TestReverterPendingKindW19_RearmRefusedOccupantConsumedWithoutPathOps(t *testing.T) {
	fixture := newP3Fixture()
	op, dest, backup := w19PendingReplacement(t, fixture, "W19K-OCC", models.RestorePendingKindRearmRefused,
		[]byte("old"), []byte("foreign-bytes"))

	restored, err := NewReverter(fixture.fs, fixture.repo).restoreReplacementJournal(context.Background(), op)
	require.NoError(t, err)
	require.True(t, restored[dest], "the marker-certified destination stays in the delete-subtraction set")
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest), "the certified destination is never re-restored from the occupant")
	require.Equal(t, "foreign-bytes", p3ReadFile(t, fixture.fs, backup), "the foreign occupant is never removed")
	require.Empty(t, w19Journal(t, fixture.repo, op.ID).Replacements, "the journal entry consumed")
}

func TestReverterPendingKindW19_RearmRefusedDestMissingRefusesConsumption(t *testing.T) {
	fixture := newP3Fixture()
	op, _, backup := w19PendingReplacement(t, fixture, "W19K-NODEST", models.RestorePendingKindRearmRefused,
		nil, []byte("foreign-bytes"))

	_, err := NewReverter(fixture.fs, fixture.repo).restoreReplacementJournal(context.Background(), op)
	require.Error(t, err, "a missing certified destination must refuse consumption, not erase the record")
	require.Contains(t, err.Error(), "rearm-refused pending entry")
	require.Contains(t, err.Error(), "destination unreadable")

	gf := w19Journal(t, fixture.repo, op.ID)
	require.Len(t, gf.Replacements, 1, "the entry is retained")
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind())
	require.Equal(t, "foreign-bytes", p3ReadFile(t, fixture.fs, backup), "the occupant stays untouched")
}

func TestReverterPendingKindW19_RearmRefusedConsumptionFailureKeepsMarker(t *testing.T) {
	fixture := newP3Fixture()
	op, dest, backup := w19PendingReplacement(t, fixture, "W19K-CFAIL", models.RestorePendingKindRearmRefused,
		[]byte("old"), []byte("foreign-bytes"))

	consumeErr := errors.New("w19k consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: fixture.repo, fail: map[int]error{1: consumeErr}}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	_, err := NewReverter(fixture.fs, repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, consumeErr)
	require.Contains(t, logs.String(), "consumption of a rearm-refused pending entry failed")
	require.Equal(t, 1, repo.calls, "exactly the consumption transaction ran — no re-arm, no marker rewrite")

	gf := w19Journal(t, fixture.repo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind(),
		"the durable marker + kind survive the failed consumption")
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest))
	require.Equal(t, "foreign-bytes", p3ReadFile(t, fixture.fs, backup))
	for _, name := range w15DirListing(t, fixture.fs, filepath.Dir(dest)) {
		require.NotContains(t, name, rearmStagingSuffix+".", "no staged re-arm copy: consumption failure needs no compensation")
	}
}

func TestReverterPendingKindW19_RefusedRearmMarksRearmRefusedPayload(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w19k", "W19K-MARK", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	backup := dest + ".dlbak.a"

	consumeErr := errors.New("w19k consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: fixture.repo, fail: map[int]error{1: consumeErr}}
	fs := &w15BackupRaceFs{Fs: fixture.fs, target: backup, foreign: []byte("foreign-bytes")}

	_, err := NewReverter(fs, repo).restoreReplacementJournal(context.Background(), op)
	require.ErrorIs(t, err, consumeErr)
	require.True(t, fs.fired, "the foreign claim raced the re-arm publish")

	gf := w19Journal(t, fixture.repo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].RestorePendingKind,
		"the refused re-arm persists the rearm-refused kind, not the bare wave-18 bit")

	row, ferr := fixture.repo.FindByID(context.Background(), op.ID)
	require.NoError(t, ferr)
	require.Contains(t, row.GeneratedFiles, `"restore_pending":true,"restore_pending_kind":"rearm_refused"`,
		"payload shape: kind field exactly after restore_pending")

	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest))
	require.Equal(t, "foreign-bytes", p3ReadFile(t, fixture.fs, backup), "the occupant is untouched")
}

func pendingMoveIntentOp(t *testing.T, id uint, movieID, src, dst string) *models.BatchFileOperation {
	t.Helper()
	gf := models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: src, NewPath: dst}}}
	gfJSON, err := json.Marshal(gf)
	require.NoError(t, err)
	return &models.BatchFileOperation{
		ID:             id,
		MovieID:        movieID,
		OriginalPath:   src,
		NewPath:        "",
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: string(gfJSON),
	}
}

func TestRevertFile_PendingMoveDanglingSymlinkSourceConflictsRetainsBoth(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	require.NoError(t, os.MkdirAll(srcDir, 0o777))
	src := filepath.Join(srcDir, "ABC-123.mp4")
	dst := filepath.Join(dir, "dst", "lib", "ABC-123.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o777))
	require.NoError(t, os.WriteFile(dst, []byte("moved bytes"), 0o666), "the deferred publish landed")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), src), "the source pathname is occupied by a dangling symlink")

	op := pendingMoveIntentOp(t, 811, "ABC-123", src, dst)
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	mockRepo.On("FindByID", mock.Anything, uint(811)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op).Twice()
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(811), models.RevertStatusFailed).Return(nil)

	r := NewReverter(fs, mockRepo)
	result, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	assert.Equal(t, models.RevertReasonDestinationConflict, result.Reason)

	moved, readErr := os.ReadFile(dst)
	require.NoError(t, readErr, "the conflict retains the moved bytes at the destination")
	assert.Equal(t, "moved bytes", string(moved))
	linkInfo, lerr := os.Lstat(src)
	require.NoError(t, lerr, "the dangling symlink entry survives — the rename-back never replaced it")
	assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink)

	require.NoError(t, os.Remove(src))
	op.NewPath = ""
	op.RevertStatus = models.RevertStatusApplied
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(811), models.RevertStatusReverted).Return(nil)
	retry, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	require.NotNil(t, retry)
	assert.Equal(t, models.RevertOutcomeReverted, retry.Outcome)
	restored, readErr := os.ReadFile(src)
	require.NoError(t, readErr, "the cleared occupant lets the move-back land")
	assert.Equal(t, "moved bytes", string(restored))
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Fatalf("the move-back vacated the destination: %v", statErr)
	}
}

func pendingReplacementOperation(t *testing.T, fs afero.Fs, repo *p3OpRepo, withBackup bool) (*models.BatchFileOperation, string, string) {
	t.Helper()
	src := "/src/ABC-123.mp4"
	dst := "/dst/lib/ABC-123.mp4"
	backup := dst + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/src", config.DirPerm))
	require.NoError(t, fs.MkdirAll("/dst/lib", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, src, []byte("video"), config.FilePerm))
	if withBackup {
		require.NoError(t, afero.WriteFile(fs, backup, []byte("prior-dest-bytes"), config.FilePerm))
	}
	gf := models.GeneratedFilesJSON{
		MoveBack:     []models.FileMove{{OriginalPath: src, NewPath: dst}},
		Replacements: []models.ReplacementEntry{{Destination: dst, Backup: backup, DestSeq: 1}},
	}
	op := &models.BatchFileOperation{
		BatchJobID:     "pending-replacement",
		MovieID:        "ABC-123",
		OriginalPath:   src,
		NewPath:        "",
		OperationType:  models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(gf),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(t.Context(), op))
	return op, dst, backup
}

func TestRevertFile_UnexecutedMoveIntentPrimaryRestoreRetainsWhileDestinationBusy(t *testing.T) {
	fs, repo := afero.NewMemMapFs(), newP3OpRepo()
	op, dst, backup := pendingReplacementOperation(t, fs, repo, true)

	release, busyErr := fsutil.AcquireReplacementBusy(fs, dst)
	require.NoError(t, busyErr)

	result, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, models.RevertOutcomeFailed, result.Outcome)
	assert.Contains(t, result.Error, "busy")
	assert.Equal(t, "prior-dest-bytes", p3ReadFile(t, fs, backup), "the locked destination keeps its armed backup")
	if exists, _ := afero.Exists(fs, dst); exists {
		t.Fatal("the busy destination stays absent")
	}
	stored, findErr := repo.FindByID(t.Context(), op.ID)
	require.NoError(t, findErr)
	assert.Equal(t, models.RevertStatusApplied, stored.RevertStatus, "busy retains the row for retry")

	release()

	retry, err := NewReverter(fs, repo).revertFile(t.Context(), op)
	require.NoError(t, err)
	require.NotNil(t, retry)
	assert.Equal(t, models.RevertOutcomeSkipped, retry.Outcome)
	assert.Equal(t, "prior-dest-bytes", p3ReadFile(t, fs, dst), "the retry restores the stranded bytes once the destination frees")
	stored, findErr = repo.FindByID(t.Context(), op.ID)
	require.NoError(t, findErr)
	assert.Equal(t, models.RevertStatusNoOp, stored.RevertStatus)
}

func TestRevertFile_UnexecutedMoveIntentDanglingSymlinkSourceSettlesNoOp(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	require.NoError(t, os.MkdirAll(srcDir, 0o777))
	src := filepath.Join(srcDir, "ABC-123.mp4")
	dst := filepath.Join(dir, "dst", "lib", "ABC-123.mp4")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), src), "source occupied by a dangling symlink")

	gf := models.GeneratedFilesJSON{MoveBack: []models.FileMove{{OriginalPath: src, NewPath: dst}}}
	gfJSON, _ := json.Marshal(gf)
	op := &models.BatchFileOperation{
		ID:             810,
		MovieID:        "ABC-123",
		OriginalPath:   src,
		NewPath:        "",
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: string(gfJSON),
	}
	mockRepo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	mockRepo.On("FindByID", mock.Anything, uint(810)).Return(op, nil)
	expectMockUndoAdmission(t, mockRepo, op)
	mockRepo.On("UpdateRevertStatus", mock.Anything, uint(810), models.RevertStatusNoOp).Return(nil)

	r := NewReverter(fs, mockRepo)
	result, err := r.revertFile(context.Background(), op)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, models.RevertOutcomeSkipped, result.Outcome)
	assert.Equal(t, models.RevertReasonAnchorMissing, result.Reason)
	assert.Equal(t, models.RevertStatusNoOp, op.RevertStatus, "the dangling-symlink source settles as an unexecuted move")

	_, lerr := os.Lstat(src)
	assert.NoError(t, lerr, "the settle leaves the directory entry untouched")

	_, err = r.revertFile(context.Background(), op)
	assert.ErrorIs(t, err, ErrBatchAlreadyReverted, "settled rows terminate retries")
}

func newSymlinkVacClaimHookFS(base afero.Fs, target string, hook func()) (*hookLstaterFS, *bool) {
	done := false
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if !done && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 && strings.HasPrefix(name, target+".vac.") {
					done = true
					hook()
				}
				return base.OpenFile(name, flag, perm)
			},
		},
	}, &done
}

func pinLedgerOp(typ models.OperationTypeEnum, entries ...models.DeleteEntry) *models.BatchFileOperation {
	return &models.BatchFileOperation{
		OperationType:  typ,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: entries}),
	}
}

func setupLinkPair(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	base := afero.NewOsFs()
	root := t.TempDir()
	source := filepath.Join(root, "incoming", "movie.mkv")
	dest := filepath.Join(root, "library", "movie.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, os.WriteFile(source, []byte("video payload for link pins"), 0o644))
	return base, root, source, dest
}

func resetDest(t *testing.T, source, dest string) {
	t.Helper()
	_ = os.Remove(dest)
	require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	_ = source
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unsupported here: %v", err)
	}
}

func TestCleanupGeneratedFilesFS_SoftLinkPinFiresOnThePinnedLink(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)
	mustSymlink(t, source, dest)

	cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)

	_, statErr := os.Lstat(dest)
	assert.True(t, os.IsNotExist(statErr), "the pinned link object is consumed by the revert")
	assert.FileExists(t, source, "the link TARGET is never this pin's removal subject")
}

func TestCleanupGeneratedFilesFS_SoftLinkPinRetainsNonLinkOccupants(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)

	t.Run("regular file with the target's own bytes", func(t *testing.T) {
		resetDest(t, source, dest)
		require.NoError(t, os.WriteFile(dest, []byte("video payload for link pins"), 0o644))
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		got, err := os.ReadFile(dest)
		require.NoError(t, err, "a regular occupant is foreign to the link install shape — retained, bytes or not")
		assert.Equal(t, "video payload for link pins", string(got))
	})

	t.Run("foreign-target link", func(t *testing.T) {
		resetDest(t, source, dest)
		foreign := filepath.Join(root, "incoming", "other.mkv")
		require.NoError(t, os.WriteFile(foreign, []byte("other"), 0o644))
		mustSymlink(t, foreign, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		got, err := os.Readlink(dest)
		require.NoError(t, err, "a link naming another object is foreign — retained")
		assert.Equal(t, foreign, got)
	})

	t.Run("absent destination consumes", func(t *testing.T) {
		resetDest(t, source, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
		_, err := os.Lstat(dest)
		assert.True(t, os.IsNotExist(err), "nothing to consume — nothing to create")
	})
}

func TestCleanupGeneratedFilesFS_SoftLinkPinSwapInsideWindowRewinds(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)
	mustSymlink(t, source, dest)
	foreign := filepath.Join(root, "incoming", "foreign.mkv")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))

	fs, done := newSymlinkVacClaimHookFS(base, dest, func() {
		require.NoError(t, os.Remove(dest))
		if err := os.Symlink(foreign, dest); err != nil {
			panic(err)
		}
	})
	cleanupGeneratedFilesFS(fs, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
	require.True(t, *done, "the swap actually fired inside the window")
	got, err := os.Readlink(dest)
	require.NoError(t, err, "the swapped-in foreign link is retained byte-intact")
	assert.Equal(t, foreign, got)
	entries, readErr := os.ReadDir(filepath.Dir(dest))
	require.NoError(t, readErr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".vac.", "no terminal litter remains after the rewind")
	}
}

func TestCleanupGeneratedFilesFS_HardLinkIdentityPin(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)
	srcInfo, err := os.Stat(source)
	require.NoError(t, err)
	dev, ino, identityOK := fsutil.BoundObjectIdentity(base, source, srcInfo)
	require.True(t, identityOK, "OsFs exposes a kernel identity — the strong-pin leg is the test subject")

	entryFor := func(dest string) models.DeleteEntry {
		return models.DeleteEntry{
			Path:            dest,
			IdentityStrong:  true,
			IdentityDev:     dev,
			IdentityIno:     ino,
			IdentitySize:    srcInfo.Size(),
			IdentityModUnix: srcInfo.ModTime().Unix(),
		}
	}

	t.Run("retains a symlink occupant even to the pinned target", func(t *testing.T) {
		resetDest(t, source, dest)
		mustSymlink(t, source, dest)
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeHardlink, entryFor(dest)), root)
		got, err := os.Readlink(dest)
		require.NoError(t, err, "the nonregular-retain rule holds for the identity pin: a link is never this shape's subject")
		assert.Equal(t, source, got)
	})

}

func TestCleanupGeneratedFilesFS_HardLinkIdentityWeakLegs(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/lib", 0o755))
	content := []byte("memfs video")
	require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", content, 0o644))
	info, err := base.Stat("/lib/movie.mkv")
	require.NoError(t, err)
	weak := models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}

	t.Run("weak pin with mtime drift retains", func(t *testing.T) {
		require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", content, 0o644))
		drifted := weak
		drifted.IdentityModUnix = info.ModTime().Unix() + 3
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeHardlink, drifted), "/lib")
		exists, _ := afero.Exists(base, "/lib/movie.mkv")
		assert.True(t, exists)
	})

	t.Run("strong pin on an identity-free probe never degrades", func(t *testing.T) {
		strong := weak
		strong.IdentityStrong = true
		strong.IdentityDev, strong.IdentityIno = 0xBEEF, 0xCAFE
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeHardlink, strong), "/lib")
		exists, _ := afero.Exists(base, "/lib/movie.mkv")
		assert.True(t, exists, "memfs exposes no kernel identity — a strong pin retains rather than trusting metadata alone")
	})
}

func TestCleanupGeneratedFilesFS_InterimCopyPinRetainsUnsealed(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/lib", 0o755))
	content := make([]byte, 2*fsutil.CopyPartialDigestSpan+128)
	for i := range content {
		content[i] = byte(i * 3)
	}
	require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", content, 0o644))
	_, wantDigest, err := fsutil.PartialCopyDigest(base, "/lib/movie.mkv")
	require.NoError(t, err)
	pinFor := func(path string) models.DeleteEntry {
		return models.DeleteEntry{Path: path, CopySize: int64(len(content)), CopyPartialSHA256: wantDigest}
	}

	t.Run("the byte-identical published copy retains", func(t *testing.T) {
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeCopy, pinFor("/lib/movie.mkv")), "/lib")
		got, readErr := afero.ReadFile(base, "/lib/movie.mkv")
		require.NoError(t, readErr, "even an exact interim match is intent, not removal power")
		assert.Equal(t, content, got)
	})

	t.Run("absent destination consumes", func(t *testing.T) {
		cleanupGeneratedFilesFS(base, pinLedgerOp(models.OperationTypeCopy, pinFor("/lib/absent.mkv")), "/lib")
		exists, _ := afero.Exists(base, "/lib/absent.mkv")
		assert.False(t, exists)
	})
}

func TestCleanupGeneratedFilesFS_PinProbeFailureRetains(t *testing.T) {
	sentinel := errors.New("lstat refused")
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/lib", 0o755))
	require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", []byte("vid"), 0o644))
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(string) (os.FileInfo, bool, error) { return nil, true, sentinel }}
	for _, shape := range []struct {
		name  string
		typ   models.OperationTypeEnum
		entry models.DeleteEntry
	}{
		{"symlink pin", models.OperationTypeSymlink, models.DeleteEntry{Path: "/lib/movie.mkv", LinkTarget: "/in/movie.mkv"}},
		{"identity pin", models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: 3, IdentityModUnix: 1700000000}},
		{"partial pin", models.OperationTypeCopy, models.DeleteEntry{Path: "/lib/movie.mkv", CopySize: 3, CopyPartialSHA256: "aa"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			cleanupGeneratedFilesFS(fs, pinLedgerOp(shape.typ, shape.entry), "/lib")
			exists, existsErr := afero.Exists(base, "/lib/movie.mkv")
			require.NoError(t, existsErr)
			assert.True(t, exists, "an indeterminate probe retains the occupant")
		})
	}
}

func TestCleanupGeneratedFilesFS_SoftLinkPinVacateRefusalRetains(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)
	mustSymlink(t, source, dest)
	sentinel := errors.New("vacate wedged")
	fs := &hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base, onRename: func(string, string) error { return sentinel }}}}

	cleanupGeneratedFilesFS(fs, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
	got, err := os.Readlink(dest)
	require.NoError(t, err, "a refused vacate retains the occupant — no recovery-only deletion strides past the proof")
	assert.Equal(t, source, got)
}

func TestCleanupGeneratedFilesFS_VanishLegsConsume(t *testing.T) {
	t.Run("identity pin vanished under the unlink", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib", 0o755))
		require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", []byte("vid"), 0o644))
		info, statErr := base.Stat("/lib/movie.mkv")
		require.NoError(t, statErr)
		fs, done := newVacateVanishFS(base, "/lib/movie.mkv")
		cleanupGeneratedFilesFS(fs, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}), "/lib")
		assert.True(t, *done, "the vacate hook ran — else the leg proves nothing")
	})

}

func TestCleanupGeneratedFilesFS_PinWindowSwapRewinds(t *testing.T) {
	t.Run("identity pin", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib", 0o755))
		require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", []byte("vid"), 0o644))
		info, statErr := base.Stat("/lib/movie.mkv")
		require.NoError(t, statErr)
		plant := []byte("a foreign occupant swapped inside the window")
		fs, done := newVacClaimHookFS(base, "/lib/movie.mkv", func() {
			require.NoError(t, base.Rename("/lib/movie.mkv", "/lib/aside.bin"))
			require.NoError(t, afero.WriteFile(base, "/lib/movie.mkv", plant, 0o644))
		})
		cleanupGeneratedFilesFS(fs, pinLedgerOp(models.OperationTypeHardlink, models.DeleteEntry{Path: "/lib/movie.mkv", IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix()}), "/lib")
		require.True(t, *done)
		got, readErr := afero.ReadFile(base, "/lib/movie.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, plant, got, "the foreign occupant rides back byte-intact")
	})

}

func TestCleanupGeneratedFilesFS_SoftLinkPinVanishedUnderUnlinkConsumes(t *testing.T) {
	base, root, source, dest := setupLinkPair(t)
	mustSymlink(t, source, dest)
	done := false
	fs := &hookLinkReaderFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if !done && filepath.Clean(oldname) == filepath.Clean(dest) {
				done = true
				if rmErr := base.Remove(oldname); rmErr != nil && !os.IsNotExist(rmErr) {
					return rmErr
				}
				return &os.PathError{Op: "rename", Path: oldname, Err: os.ErrNotExist}
			}
			return base.Rename(oldname, newname)
		},
	}}}

	cleanupGeneratedFilesFS(fs, pinLedgerOp(models.OperationTypeSymlink, models.DeleteEntry{Path: dest, LinkTarget: source}), root)
	require.True(t, done, "the vanish actually fired at the vacate")
	assert.FileExists(t, source, "the target object was never involved")
}

func newVacClaimHookFS(base afero.Fs, target string, hook func()) (*hookFS, *bool) {
	done := false
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if !done && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 && strings.HasPrefix(name, target+".vac.") {
				done = true
				hook()
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &done
}

func newVacateVanishFS(base afero.Fs, target string) (*hookFS, *bool) {
	done := false
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if !done && filepath.Clean(oldname) == filepath.Clean(target) {
				done = true
				if rmErr := base.Remove(oldname); rmErr != nil && !os.IsNotExist(rmErr) {
					return rmErr
				}
				return &os.PathError{Op: "rename", Path: oldname, Err: os.ErrNotExist}
			}
			return base.Rename(oldname, newname)
		},
	}, &done
}

func plannedDeleteOp(t *testing.T, path, content string) *models.BatchFileOperation {
	t.Helper()
	return &models.BatchFileOperation{
		OperationType:  models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: path, SHA256: sha256HexOf([]byte(content))}}}),
	}
}

func TestCleanupGeneratedFilesFS_PlannedDeleteVerifyUnlinkSwapRetainsForeign(t *testing.T) {
	const target = "/dst-w161f/lib/w161f-ours.nfo"
	const aside = "/dst-w161f/lib/w161f-aside.bin"
	plant := []byte("a foreign occupant swapped onto the pinned name")

	t.Run("memfs swap (size/window leg)", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
		require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
		fs, done := newVacClaimHookFS(base, target, func() {
			require.NoError(t, base.Rename(target, aside))
			require.NoError(t, afero.WriteFile(base, target, plant, 0o666))
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161f")
		require.True(t, *done, "the swap actually fired inside the hash→unlink window")

		got, err := afero.ReadFile(base, target)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.Equal(t, string(plant), string(got), "foreign bytes survive byte-intact after the rewind")
		kept, err := afero.ReadFile(base, aside)
		require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
		assert.Equal(t, "ours", string(kept), "the hashed object was never the removal target")
		entries, readErr := afero.ReadDir(base, filepath.Dir(target))
		require.NoError(t, readErr)
		for _, e := range entries {
			assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
		}
	})

	t.Run("osfs hash leg: pre-window foreign bytes refused before any claim (all platforms)", func(t *testing.T) {
		base := afero.NewOsFs()
		root := t.TempDir()
		targetOS := filepath.Join(root, "lib", "w161h-ours.nfo")
		require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
		require.NoError(t, afero.WriteFile(base, targetOS, plant, 0o666))
		fs, done := newVacClaimHookFS(base, targetOS, func() {
			t.Error("the digest must refuse before the verified unlink claims a terminal")
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
		assert.False(t, *done, "the pinned digest never matched the foreign occupant — no claim ran")

		got, err := afero.ReadFile(base, targetOS)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.Equal(t, string(plant), string(got), "foreign bytes survive byte-intact")
		entries, readErr := afero.ReadDir(base, filepath.Dir(targetOS))
		require.NoError(t, readErr)
		for _, e := range entries {
			assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
		}
	})

	t.Run("osfs size/mtime legs pin the in-window swap (all platforms)", func(t *testing.T) {
		for _, arm := range []struct {
			name       string
			plantBytes []byte
			shiftMtime bool
		}{
			{name: "different size", plantBytes: plant},
			{name: "same size, shifted mtime", plantBytes: []byte("OURS"), shiftMtime: true},
		} {
			t.Run(arm.name, func(t *testing.T) {
				base := afero.NewOsFs()
				root := t.TempDir()
				targetOS := filepath.Join(root, "lib", "w161m-ours.nfo")
				asideOS := filepath.Join(root, "lib", "w161m-aside.bin")
				require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
				require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
				admitted, statErr := base.Stat(targetOS)
				require.NoError(t, statErr)

				fs, done := newVacClaimHookFS(base, targetOS, func() {
					require.NoError(t, base.Rename(targetOS, asideOS))
					require.NoError(t, afero.WriteFile(base, targetOS, arm.plantBytes, 0o666))
					if arm.shiftMtime {
						shifted := admitted.ModTime().Add(2 * time.Hour)
						require.NoError(t, base.Chtimes(targetOS, shifted, shifted))
					}
					plantInfo, err := base.Stat(targetOS)
					require.NoError(t, err)
					if arm.shiftMtime {
						require.Equal(t, admitted.Size(), plantInfo.Size(), "the fixture keeps the admitted size — only the mtime leg can observe the swap")
						require.False(t, admitted.ModTime().Equal(plantInfo.ModTime()), "the fixture shifts the mtime")
					} else {
						require.NotEqual(t, admitted.Size(), plantInfo.Size(), "the fixture changes the size — the size leg observes the swap even where no dev/inode exists")
					}
				})
				cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
				require.True(t, *done, "the swap actually fired inside the hash→unlink window")

				got, err := afero.ReadFile(base, targetOS)
				require.NoError(t, err, "the foreign occupant is retained, never unlinked")
				assert.Equal(t, string(arm.plantBytes), string(got), "foreign bytes survive byte-intact after the terminal rewind")
				kept, err := afero.ReadFile(base, asideOS)
				require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
				assert.Equal(t, "ours", string(kept), "the hashed object was never the removal target")
				entries, readErr := afero.ReadDir(base, filepath.Dir(targetOS))
				require.NoError(t, readErr)
				for _, e := range entries {
					assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
				}
			})
		}
	})

	t.Run("osfs dev/ino leg pins the swap even at identical size and mtime (POSIX)", func(t *testing.T) {
		base := afero.NewOsFs()
		root := t.TempDir()
		targetOS := filepath.Join(root, "lib", "w161f-ours.nfo")
		asideOS := filepath.Join(root, "lib", "w161f-aside.bin")
		require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
		require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
		admitted, statErr := base.Stat(targetOS)
		require.NoError(t, statErr)
		if _, _, ok := restoreSourceIdentity(admitted); !ok {
			t.Skip("platform exposes no dev/inode identity: a same-size, same-mtime, same-bytes swap is indistinguishable from the admitted object there — the size/mtime legs carry that platform's coverage")
		}

		var plantInfo os.FileInfo
		fs, done := newVacClaimHookFS(base, targetOS, func() {
			require.NoError(t, base.Rename(targetOS, asideOS))
			require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
			require.NoError(t, base.Chtimes(targetOS, admitted.ModTime(), admitted.ModTime()))
			var err error
			plantInfo, err = base.Stat(targetOS)
			require.NoError(t, err)
			require.False(t, os.SameFile(admitted, plantInfo), "the swap fixture must name a different inode")
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
		require.True(t, *done, "the swap actually fired inside the hash→unlink window")

		cur, err := base.Stat(targetOS)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.True(t, os.SameFile(plantInfo, cur), "the name still names the foreign inode — the hashed inode was never unlinked")
		survivor, err := base.Stat(asideOS)
		require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
		assert.True(t, os.SameFile(admitted, survivor), "the hashed inode was never removed")
	})
}

func TestCleanupGeneratedFilesFS_PlannedDeleteUnlinkVanishConsumes(t *testing.T) {
	const target = "/dst-w161v/lib/w161v-ours.nfo"
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
	require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
	fs, done := newVacateVanishFS(base, target)
	cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161v")
	require.True(t, *done, "the vanish actually fired at the vacate")

	if _, err := base.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the vanished entry stays gone: %v", err)
	}
	if _, err := base.Stat(filepath.Dir(target)); !os.IsNotExist(err) {
		t.Fatalf("the consumed entry's empty parent was pruned: %v", err)
	}
	info, err := base.Stat("/dst-w161v")
	require.NoError(t, err, "the stopAt boundary itself is retained")
	assert.True(t, info.IsDir())
}

func TestCleanupGeneratedFilesFS_PlannedDeletePinnedStatFaultRetains(t *testing.T) {
	const target = "/dst-w161s/w161s-ours.nfo"
	sentinel := errors.New("pinned stat wedged")
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
	require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
	fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
		fh, err := base.Open(name)
		if err != nil {
			return nil, err
		}
		if filepath.Clean(name) == filepath.Clean(target) {
			return &hookFile{File: fh, onStat: func() (os.FileInfo, error) { return nil, sentinel }}, nil
		}
		return fh, nil
	}}
	cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161s")
	got, err := afero.ReadFile(base, target)
	require.NoError(t, err, "an unprovable identity retains the entry — never a blind pathname remove")
	assert.Equal(t, "ours", string(got))
}

type permissionContractFS struct {
	afero.Fs
	renameFailure string
	removeFailure string
	renames       [][2]string
	removals      []string
	trace         []string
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
	f.trace = append(f.trace, "remove "+filepath.Clean(path))
	if filepath.Clean(path) == f.removeFailure {
		return &os.PathError{Op: "remove", Path: path, Err: os.ErrPermission}
	}
	return f.Fs.Remove(path)
}

func (f *permissionContractFS) Open(path string) (afero.File, error) {
	f.trace = append(f.trace, "open "+filepath.Clean(path))
	return f.Fs.Open(path)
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

func TestRevertBatchPermissionFailurePreservesLastValidLocation(t *testing.T) {
	for _, stage := range []string{"directory rename", "file within renamed directory", "ordinary move"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			base := afero.NewMemMapFs()
			store := newPermissionContractStore(t)
			root := string(filepath.Separator)
			currentDir := filepath.Join(root, "library", "organized")
			originalDir := filepath.Join(root, "library", "original")
			if stage == "ordinary move" {
				originalDir = filepath.Join(root, "incoming", "original")
			}

			op := &models.BatchFileOperation{
				BatchJobID:     "permission-contract",
				MovieID:        "SYNTH-001",
				OriginalPath:   filepath.Join(originalDir, "original.mkv"),
				NewPath:        filepath.Join(currentDir, "organized.mkv"),
				OperationType:  models.OperationTypeMove,
				InPlaceRenamed: stage != "ordinary move",
				RevertStatus:   models.RevertStatusApplied,
			}
			if op.InPlaceRenamed {
				op.OriginalDirPath = originalDir
			}
			generatedPath := filepath.Join(currentDir, "generated.nfo")
			op.GeneratedFiles = models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{generatedPath}})
			createTestFile(t, base, op.NewPath, "synthetic primary bytes")
			createTestFile(t, base, generatedPath, "synthetic generated bytes")
			unrelated := filepath.Join(root, "unrelated", "keep.txt")
			createTestFile(t, base, unrelated, "unrelated bytes")
			require.NoError(t, base.MkdirAll(filepath.Dir(originalDir), 0o755))
			require.NoError(t, store.repo.Create(ctx, op))

			lastPrimary := op.NewPath
			lastGenerated := generatedPath
			fault := currentDir
			wantRenames := [][2]string{{currentDir, originalDir}}
			wantError := "failed to rename directory back"
			switch stage {
			case "file within renamed directory":
				movedPrimary := filepath.Join(originalDir, filepath.Base(op.NewPath))
				fault = movedPrimary
				wantRenames = append(wantRenames, [2]string{movedPrimary, op.OriginalPath}, [2]string{originalDir, currentDir})
				wantError = "failed to rename file within directory"
			case "ordinary move":
				fault = op.NewPath
				wantRenames = [][2]string{{op.NewPath, op.OriginalPath}}
				wantError = "failed to revert move"
			}
			fs := &permissionContractFS{Fs: base, renameFailure: filepath.Clean(fault)}

			result, err := NewReverter(fs, store.repo).RevertBatch(ctx, op.BatchJobID)

			require.NoError(t, err)
			require.Equal(t, 1, result.Total)
			require.Equal(t, 1, result.Failed)
			require.Zero(t, result.Succeeded)
			require.Zero(t, result.Skipped)
			require.Len(t, result.Outcomes, 1)
			require.Equal(t, op.ID, result.Outcomes[0].OperationID)
			require.Equal(t, models.RevertOutcomeFailed, result.Outcomes[0].Outcome)
			require.Equal(t, models.RevertReasonAccessDenied, result.Outcomes[0].Reason)
			require.Contains(t, result.Outcomes[0].Error, wantError)
			require.Equal(t, wantRenames, fs.renames)
			require.Empty(t, fs.removals, "failed primary Undo must not clean up generated files or ancestors")
			require.Equal(t, "synthetic primary bytes", string(mustRead2(t, base, lastPrimary)))
			require.Equal(t, "synthetic generated bytes", string(mustRead2(t, base, lastGenerated)))
			require.Equal(t, "unrelated bytes", string(mustRead2(t, base, unrelated)))
			_, err = base.Stat(op.OriginalPath)
			require.ErrorIs(t, err, os.ErrNotExist, "the requested restoration never completed")
			if stage == "file within renamed directory" {
				_, err = base.Stat(originalDir)
				require.ErrorIs(t, err, os.ErrNotExist)
			}

			row := store.reopenRow(t, op.ID)
			require.Equal(t, models.RevertStatusFailed, row.RevertStatus)
			require.Nil(t, row.RevertedAt)
			requireOnlyUndoAdmissionChanged(t, op.GeneratedFiles, row.GeneratedFiles)
		})
	}
}

func TestReverterRearmCollisionW18C_MarkerFailureOnTopKeepsEverything(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w18c", "W18C-TRIPLE", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	backup := dest + ".dlbak.a"

	consumeErr := errors.New("w18c consumption transaction wedged")
	markerErr := errors.New("w18c marker transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: fixture.repo, fail: map[int]error{1: consumeErr, 2: markerErr}}
	fs := &w15BackupRaceFs{Fs: fixture.fs, target: backup, foreign: []byte("foreign-bytes")}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	ctx := context.Background()
	restored, err := NewReverter(fs, repo).restoreReplacementJournal(ctx, op)
	require.ErrorIs(t, err, consumeErr, "the returned state carries the consumption failure, like the neighboring legs")
	require.NotErrorIs(t, err, markerErr, "the marker outcome is logged via the logger seam, not returned")
	require.True(t, restored[dest])
	require.True(t, fs.fired)

	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest), "the restored destination is retained")
	require.Equal(t, "foreign-bytes", p3ReadFile(t, fixture.fs, backup), "the foreign occupant is untouched")

	row, ferr := fixture.repo.FindByID(ctx, op.ID)
	require.NoError(t, ferr)
	gf, perr := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, perr)
	require.Len(t, gf.Replacements, 1, "the entry stays journaled")
	require.False(t, gf.Replacements[0].RestorePending, "the failed marker merge persisted nothing")
	require.Equal(t, 2, repo.calls, "consumption attempt + marker attempt, nothing else")

	out := logs.String()
	require.Contains(t, out, consumeErr.Error())
	require.Contains(t, out, fsutil.ErrPublishCollision.Error())
	require.Contains(t, out, markerErr.Error())
	require.Contains(t, out, "restore-pending persistence failed")
	require.Contains(t, out, "backup occupant untouched")
}

func newW17AChtimesFailFS(base afero.Fs) (*hookFS, *bool) {
	fired := false
	return &hookFS{
		Fs: base,
		onChtimes: func(name string, atime, mtime time.Time) error {
			if strings.Contains(name, rearmStagingSuffix+".") {
				fired = true
				return errors.New("re-arm chtimes wedged")
			}
			return base.Chtimes(name, atime, mtime)
		},
	}, &fired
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

func w15DirListing(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestRearmPendingKindW20_ClassifierLegs(t *testing.T) {
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(errors.New("re-arm temp open wedged")),
		"a pre-publish staging outage proves nothing about the name — refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm source /d: %w", os.ErrNotExist)),
		"a re-arm SOURCE open failure (destination unreadable) publishes nothing — refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm install backup /b: %w", fsutil.ErrPublishCollision)),
		"the occupied-name refusal stays refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm install backup /b: %w", fsutil.ErrPublishNoReplaceUnsupported)),
		"the volume-cannot-publish refusal stays refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm install backup /b: %w", fsutil.ErrPublishNoReplaceLinkFailed)),
		"wave-29: a fail-closed hard-link error (EMLINK & friends) never installed anything — refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm stage backup identity /b: %w", fsutil.ErrStagedIdentityMismatch)),
		"wave-29: a swapped staged name proves nothing about the name — refused")
	require.Equal(t, models.RestorePendingKindRearmRefused,
		rearmPendingKind(fmt.Errorf("re-arm stage backup times /b: %w", errors.New("re-arm chtimes wedged"))),
		"wave-21: a PRE-publish metadata failure (staged-name Chtimes) publishes nothing — refused")
	require.Equal(t, models.RestorePendingKindClean,
		rearmPendingKind(fmt.Errorf("re-arm install backup /b: %w", fsutil.ErrPublishCompleted)),
		"fsutil's completed-despite-error publish leaves the staged copy at the name — clean")

	verify := map[error]bool{
		fmt.Errorf("install: %w", fsutil.ErrPublishCompleted):            false,
		fmt.Errorf("install: %w", fsutil.ErrPublishCollision):            true,
		fmt.Errorf("install: %w", fsutil.ErrPublishNoReplaceUnsupported): true,
		fmt.Errorf("install: %w", fsutil.ErrPublishNoReplaceLinkFailed):  false,
		fmt.Errorf("identity: %w", fsutil.ErrStagedIdentityMismatch):     false,
		errors.New("staging write wedged"):                               false,
		fmt.Errorf("no-replace publish /s -> /d: staged cleanup failed"): false,
	}
	for err, occupied := range verify {
		require.Equal(t, occupied, rearmOccupiedClass(err), "refusal classifier disjointness for %v", err)
		if occupied {
			require.Equal(t, models.RestorePendingKindRearmRefused, rearmPendingKind(err))
		}
	}
	for err := range verify {
		require.Equal(t, fsutil.PublishCompleted(err),
			rearmPendingKind(err) == models.RestorePendingKindClean,
			"clean kind ⇔ fsutil.PublishCompleted for %v", err)
	}
}

func TestReverterRearmPendingW20_PrePublishChtimesFailureMarksRearmRefused(t *testing.T) {
	fixture := newP3Fixture()
	op, dest := fixture.addAppliedOp(t, "job-w20", "W20-CTIMES", false, "new", p3Replacement{seq: 1, backupBytes: "old"})
	backup := dest + ".dlbak.a"

	consumeErr := errors.New("w20 consumption transaction wedged")
	repo := &w18TxFailRepo{p3OpRepo: fixture.repo, fail: map[int]error{1: consumeErr}}
	fs, _ := newW17AChtimesFailFS(fixture.fs)

	ctx := context.Background()
	_, err := NewReverter(fs, repo).restoreReplacementJournal(ctx, op)
	require.ErrorIs(t, err, consumeErr)
	require.Equal(t, "old", p3ReadFile(t, fixture.fs, dest), "the restored destination is retained")
	_, serr := fixture.fs.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist,
		"wave-21: a pre-publish Chtimes failure never publishes — the name stays absent")

	gf := w19Journal(t, fixture.repo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind(),
		"a pre-publish metadata failure leaves the name unproven/absent — rearm_refused")
}

func TestReplacementSweepPendingW20_RetryPendingPlainRearmFailurePersistsRearmRefused(t *testing.T) {
	base := afero.NewMemMapFs()
	baseRepo := newP3OpRepo()
	ctx := context.Background()
	dir := "/out/W20-RPR"
	dest := dir + "/poster.jpg"
	backup := dest + ".dlbak." + p3HexA
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, backup, []byte("old"), 0o644))
	op := w19PendingSweepRow(t, baseRepo, "W20-RPR", dest, backup, true, models.RestorePendingKindClean)

	consumeErr := errors.New("w20 pending cleanup consumption wedged")
	repo := &w18TxFailRepo{p3OpRepo: baseRepo, fail: map[int]error{2: consumeErr}}
	fs := newW8RearmFailFS(base)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	defer restoreLog()

	sweeper := NewReplacementSweeper(fs, repo)
	require.False(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))

	require.Equal(t, "old", string(mustRead2(t, base, dest)), "the restored destination is retained")
	_, serr := base.Stat(backup)
	require.ErrorIs(t, serr, os.ErrNotExist, "the failed re-arm published nothing — the name is absent")

	gf := w19Journal(t, baseRepo, op.ID)
	require.Len(t, gf.Replacements, 1)
	require.True(t, gf.Replacements[0].RestorePending)
	require.Equal(t, models.RestorePendingKindRearmRefused, gf.Replacements[0].PendingKind(),
		"wave-20: a pre-publish re-arm failure upgrades the durable marker to rearm-refused")
	fallbackKind, ok := sweeper.pendingRemovalKind(sweepSlash(backup))
	require.True(t, ok)
	require.Equal(t, models.RestorePendingKindRearmRefused, fallbackKind,
		"the in-process fallback records the same kind")
	require.Contains(t, logs.String(), "restore-pending")

	repo.fail = nil
	require.True(t, sweeper.retryPendingRemoval(ctx, op.ID, backup, dest, sweepSlash(backup)))
	require.Equal(t, "old", string(mustRead2(t, base, dest)))
	require.Empty(t, w19Journal(t, baseRepo, op.ID).Replacements)
}

type p3OpRepo struct {
	mu     sync.Mutex
	ops    map[uint]*models.BatchFileOperation
	nextID uint
}

func newP3OpRepo() *p3OpRepo {
	return &p3OpRepo{ops: map[uint]*models.BatchFileOperation{}, nextID: 1}
}

func (m *p3OpRepo) Create(_ context.Context, op *models.BatchFileOperation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op.ID = m.nextID
	m.nextID++
	cp := *op
	m.ops[op.ID] = &cp
	return nil
}

func (m *p3OpRepo) CreateBatch(ctx context.Context, ops []*models.BatchFileOperation) error {
	for _, op := range ops {
		if err := m.Create(ctx, op); err != nil {
			return err
		}
	}
	return nil
}

func (m *p3OpRepo) FindByID(_ context.Context, id uint) (*models.BatchFileOperation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if op, ok := m.ops[id]; ok {
		cp := *op
		return &cp, nil
	}
	return nil, database.ErrNotFound
}

func (m *p3OpRepo) byPred(pred func(*models.BatchFileOperation) bool) []models.BatchFileOperation {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]models.BatchFileOperation, 0, len(m.ops))
	for _, op := range m.ops {
		if pred(op) {
			out = append(out, *op)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *p3OpRepo) FindByBatchJobID(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
	return m.byPred(func(op *models.BatchFileOperation) bool { return op.BatchJobID == batchJobID }), nil
}

func (m *p3OpRepo) FindByBatchJobIDAndRevertStatus(_ context.Context, batchJobID string, status models.RevertStatusEnum) ([]models.BatchFileOperation, error) {
	return m.byPred(func(op *models.BatchFileOperation) bool {
		return op.BatchJobID == batchJobID && op.RevertStatus == status
	}), nil
}

func (m *p3OpRepo) Update(_ context.Context, op *models.BatchFileOperation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *op
	m.ops[op.ID] = &cp
	return nil
}

func (m *p3OpRepo) UpdateNonJournalFields(_ context.Context, op *models.BatchFileOperation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *op
	if stored, ok := m.ops[op.ID]; ok {
		cp.GeneratedFiles = stored.GeneratedFiles
		if stored.RevertStatus == models.RevertStatusReverted && op.RevertStatus != models.RevertStatusReverted {
			cp.RevertStatus = stored.RevertStatus
			cp.RevertedAt = stored.RevertedAt
			m.ops[op.ID] = &cp
			return fmt.Errorf("w15 mirror: %w: batch file operation %d", database.ErrOperationRowReverted, op.ID)
		}
	}
	m.ops[op.ID] = &cp
	return nil
}

func (m *p3OpRepo) UpdateJournalInTx(_ context.Context, id uint, fn database.JournalUpdateFn) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.ops[id]
	if !ok {
		return fmt.Errorf("update journal tx row %d: %w", id, database.ErrNotFound)
	}
	current := &models.BatchFileOperation{
		ID:             stored.ID,
		GeneratedFiles: stored.GeneratedFiles,
		RevertStatus:   stored.RevertStatus,
	}
	next, persist, err := fn(current)
	if err != nil {
		return err
	}
	if persist {
		cp := *stored
		cp.GeneratedFiles = models.MarshalLedgerJSON(next)
		m.ops[id] = &cp
	}
	return nil
}

func (m *p3OpRepo) UpdateRevertStatus(_ context.Context, id uint, status models.RevertStatusEnum) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if op, ok := m.ops[id]; ok {
		op.RevertStatus = status
	}
	return nil
}

func (m *p3OpRepo) CountByBatchJobID(context.Context, string) (int64, error) { return 0, nil }
func (m *p3OpRepo) CountByBatchJobIDAndRevertStatus(context.Context, string, models.RevertStatusEnum) (int64, error) {
	return 0, nil
}
func (m *p3OpRepo) CountByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return nil, nil
}
func (m *p3OpRepo) CountRevertedByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return nil, nil
}
func (m *p3OpRepo) CountNoOpByBatchJobIDs(context.Context, []string) (map[string]int64, error) {
	return nil, nil
}

func (m *p3OpRepo) FindOperationsWithLedger(_ context.Context) ([]models.BatchFileOperation, error) {
	return m.byPred(func(op *models.BatchFileOperation) bool { return op.GeneratedFiles != "" }), nil
}

func (m *p3OpRepo) FindOperationsWithReplacements(_ context.Context) ([]models.BatchFileOperation, error) {
	return m.byPred(func(op *models.BatchFileOperation) bool {
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		return err == nil && len(gf.Replacements) > 0
	}), nil
}

func (m *p3OpRepo) FindOperationsByDestination(_ context.Context, destination string) ([]models.BatchFileOperation, error) {
	want := sweepSlash2Test(destination)
	return m.byPred(func(op *models.BatchFileOperation) bool {
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		if err != nil {
			return false
		}
		for _, rep := range gf.Replacements {
			if sweepSlash2Test(rep.Destination) == want {
				return true
			}
		}
		return false
	}), nil
}

func sweepSlash2Test(p string) string { return sweepSlash(p) }

type p3Fixture struct {
	fs   afero.Fs
	repo *p3OpRepo
}

func newP3Fixture() *p3Fixture {
	return &p3Fixture{fs: afero.NewMemMapFs(), repo: newP3OpRepo()}
}

type p3Replacement struct {
	seq         int64
	backupBytes string
}

func (f *p3Fixture) addAppliedOp(t *testing.T, jobID, movieID string, includesDest bool, currentBytes string, replacements ...p3Replacement) (*models.BatchFileOperation, string) {
	t.Helper()
	newPath := "/dst/" + movieID + "/" + movieID + ".mkv"
	origPath := "/src/" + movieID + ".mkv"
	dest := "/dst/" + movieID + "/poster.jpg"

	require.NoError(t, f.fs.MkdirAll("/dst/"+movieID, config.DirPerm))
	require.NoError(t, afero.WriteFile(f.fs, newPath, []byte("video-"+movieID), config.FilePerm))
	require.NoError(t, afero.WriteFile(f.fs, dest, []byte(currentBytes), config.FilePerm))

	gf := models.GeneratedFilesJSON{}
	if includesDest {
		gf.Delete = []string{dest, "/dst/" + movieID + "/extra-info.txt"}
	} else {
		gf.Delete = []string{"/dst/" + movieID + "/extra-info.txt"}
	}
	require.NoError(t, afero.WriteFile(f.fs, "/dst/"+movieID+"/extra-info.txt", []byte("noise"), config.FilePerm))

	for _, rep := range replacements {
		backup := dest + ".dlbak." + string(rune('a'+rep.seq-1))
		require.NoError(t, afero.WriteFile(f.fs, backup, []byte(rep.backupBytes), config.FilePerm))
		gf.Replacements = append(gf.Replacements, models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: rep.seq})
	}
	raw, err := json.Marshal(gf)
	require.NoError(t, err)

	op := &models.BatchFileOperation{
		BatchJobID: jobID, MovieID: movieID, OriginalPath: origPath, NewPath: newPath,
		OperationType: models.OperationTypeMove, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, f.repo.Create(context.Background(), op))
	return op, dest
}

func p3ReadFile(t *testing.T, fs afero.Fs, path string) string {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return string(data)
}

func TestRevert_TwoStackedOverwrites_RestoresReverseChronological(t *testing.T) {
	f := newP3Fixture()
	_, dest := f.addAppliedOp(t, "job-1", "STK-001", false, "newest",
		p3Replacement{seq: 1, backupBytes: "original"},
		p3Replacement{seq: 2, backupBytes: "intermediate"})

	r := NewReverter(f.fs, f.repo)
	res, err := r.RevertBatch(context.Background(), "job-1")
	require.NoError(t, err)
	require.Equal(t, 1, res.Succeeded)
	require.Equal(t, "original", p3ReadFile(t, f.fs, dest),
		"stacked replaces must unwind in true reverse sequence, landing on the oldest bytes")
}

func TestReverterRestorePresenceW12_DanglingSymlinkDestCompensationRetainsRestore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	osfs := afero.NewOsFs()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	linkTarget := filepath.Join(root, "purged-original.bin")
	require.NoError(t, os.Symlink(linkTarget, dest))
	require.NoError(t, os.WriteFile(backup, []byte("pre-replace-bytes"), 0o640))

	presentViaStat, existsErr := afero.Exists(osfs, dest)
	require.NoError(t, existsErr)
	require.False(t, presentViaStat, "pre-fix classifier read: Stat follows the dangling link to ENOENT")

	repo := newP3OpRepo()
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	row.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), row))
	op.GeneratedFiles = row.GeneratedFiles

	removeErr := errors.New("backup remove wedged")
	fs := newW12PresenceFS(osfs, backup, removeErr, "", nil)
	markerErr := errors.New("marker update transient")
	failingRepo := &failingUpdateRepo{p3OpRepo: repo, updateErr: markerErr}

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	ctx := context.Background()
	restored, err := NewReverter(fs, failingRepo).restoreReplacementJournal(ctx, op)
	require.ErrorIs(t, err, removeErr)
	require.True(t, restored[dest])
	require.Contains(t, logs.String(), "restored destination retained for retry",
		"the retention leg, not the undo leg, must handle a destination whose entry predated the restore")

	destInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr, "compensation must not vacuum a destination whose entry predated the restore")
	require.True(t, destInfo.Mode().IsRegular(), "the restore landed the backup bytes as a regular file")
	require.Equal(t, "pre-replace-bytes", string(mustRead2(t, osfs, dest)),
		"restored content survives failed retention bookkeeping — presence-aware retention")
	_, rlErr := os.Readlink(dest)
	require.Error(t, rlErr, "the operator-driven restore superseded the link object wholesale")
	_, terr := os.Stat(linkTarget)
	require.ErrorIs(t, terr, os.ErrNotExist, "the restore replaced the link — it never wrote THROUGH it")
	require.Equal(t, "pre-replace-bytes", string(mustRead2(t, osfs, backup)),
		"the failed backup removal keeps the backup bytes in place for retry")

	row, err = repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err = models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "the failed cleanup leaves the entry armed")
	require.True(t, gf.Replacements[0].Installed)
	require.False(t, gf.Replacements[0].RestorePending, "the failed marker update cannot set RestorePending")
}

func newW12PresenceFS(base afero.Fs, backup string, backupErr error, lstatDest string, lstatErr error) *hookLstaterFS {
	ls := base.(afero.Lstater)
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onRemove: func(name string) error {
				if filepath.Clean(name) == filepath.Clean(backup) ||
					strings.HasPrefix(filepath.Clean(name), filepath.Clean(backup)+backupQuarantineSuffix) {
					return backupErr
				}
				return base.Remove(name)
			},
		},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if lstatErr != nil && filepath.Clean(name) == filepath.Clean(lstatDest) {
				return nil, false, lstatErr
			}
			return ls.LstatIfPossible(name)
		},
	}
}

func TestReverterRestorePresenceW12_HappyPathRevertSupersedesDanglingSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	osfs := afero.NewOsFs()
	dest := filepath.Join(root, "poster.jpg")
	backup := dest + ".dlbak." + p3HexA
	linkTarget := filepath.Join(root, "purged-original.bin")
	require.NoError(t, os.Symlink(linkTarget, dest))
	require.NoError(t, os.WriteFile(backup, []byte("pre-replace-bytes"), 0o640))

	repo := newP3OpRepo()
	op := w27CreateArmedReplacementRow(t, repo, dest, backup)
	row, err := repo.FindByID(context.Background(), op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	gf.Replacements[0].Installed = true
	row.GeneratedFiles = models.MarshalLedgerJSON(gf)
	require.NoError(t, repo.Update(context.Background(), row))
	op.GeneratedFiles = row.GeneratedFiles

	ctx := context.Background()
	restored, err := NewReverter(osfs, repo).restoreReplacementJournal(ctx, op)
	require.NoError(t, err)
	require.True(t, restored[dest])
	require.Equal(t, "pre-replace-bytes", string(mustRead2(t, osfs, dest)), "backup bytes restored onto the destination")
	destInfo, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.True(t, destInfo.Mode().IsRegular(), "the restored destination is a regular file")
	_, terr := os.Stat(linkTarget)
	require.ErrorIs(t, terr, os.ErrNotExist, "nothing materialized behind the superseded link")
	_, berr := os.Lstat(backup)
	require.ErrorIs(t, berr, os.ErrNotExist, "consumed backup removed after the restore")

	row, err = repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err = models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, gf.Replacements, "journal entry consumed")
}

type failingUpdateRepo struct {
	*p3OpRepo
	updateErr      error
	allowAdmission bool
}

func (m *failingUpdateRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if m.updateErr != nil {
		if m.allowAdmission {
			m.allowAdmission = false
			return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
		}
		return m.updateErr
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func backdate(t *testing.T, fs afero.Fs, path string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(path, old, old))
}

var _ = assert.NoError

func TestRevert_InterleavedChain_RejectedSafely(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/dst/INT/poster.jpg"
	require.NoError(t, fs.MkdirAll("/dst/INT", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("A-final"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dest+".dlbak.1", []byte("original"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dest+".dlbak.2", []byte("post-A1"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, dest+".dlbak.3", []byte("post-B2"), config.FilePerm))

	mkOp := func(movieID string, seqs ...int64) *models.BatchFileOperation {
		newPath := "/dst/" + movieID + "/" + movieID + ".mkv"
		require.NoError(t, fs.MkdirAll("/dst/"+movieID, config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, newPath, []byte("video"), config.FilePerm))
		gf := models.GeneratedFilesJSON{}
		for _, s := range seqs {
			gf.Replacements = append(gf.Replacements, models.ReplacementEntry{
				Destination: dest, Backup: dest + ".dlbak." + []string{"zero", "1", "2", "3"}[s], DestSeq: s,
			})
		}
		raw, err := json.Marshal(gf)
		require.NoError(t, err)
		op := &models.BatchFileOperation{
			BatchJobID: "job-1", MovieID: movieID,
			OriginalPath: "/src/" + movieID + ".mkv", NewPath: newPath,
			OperationType: models.OperationTypeMove, GeneratedFiles: string(raw),
			RevertStatus: models.RevertStatusApplied,
		}
		require.NoError(t, repo.Create(ctx, op))
		return op
	}
	opA := mkOp("INT-AAA", 1, 3)
	opB := mkOp("INT-BBB", 2)

	r := NewReverter(fs, repo)
	res, err := r.RevertBatch(ctx, "job-1")
	require.NoError(t, err)
	require.Equal(t, 2, res.Failed, "interleaved chains refuse op-granular unwind")

	require.Equal(t, "A-final", string(mustRead2(t, fs, dest)), "destination bytes untouched")
	for _, op := range []*models.BatchFileOperation{opA, opB} {
		row, err := repo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.Equal(t, models.RevertStatusApplied, row.RevertStatus)
	}
	for _, n := range []string{"1", "2", "3"} {
		exists, _ := afero.Exists(fs, dest+".dlbak."+n)
		require.True(t, exists, "backup %s retained for a later ordered resolution", n)
	}
}

func TestSweep_ConfirmedInstall_MissingDest_NotResurrected(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/out/DEL/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/DEL", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(backup, old, old))

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest, Backup: backup, DestSeq: 1, Installed: true},
	}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "DEL-001", OriginalPath: "/src/del.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed, "no crash window after a confirmed install")
	exists, _ := afero.Exists(fs, dest)
	require.False(t, exists, "deleted-afterwards media stays deleted")
	exists, _ = afero.Exists(fs, backup)
	require.True(t, exists, "journaled backup retained for an explicit revert")
}

func TestSweep_OrphanFreshRecheckUnderLock_KeepsJustJournaledBackup(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/out/FRESH/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/FRESH", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("new"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(backup, old, old))

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest, Backup: backup, DestSeq: 1},
	}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "FRESH-1", OriginalPath: "/src/f.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	sweeper := NewReplacementSweeper(fs, repo)
	staleIdx := &replacementLedgerIndex{
		journaled: map[string]*models.BatchFileOperation{},
		dirs:      map[string]bool{"/out/FRESH": true},
	}
	info, err := fs.Stat(backup)
	require.NoError(t, err)
	got := sweeper.sweepOne(ctx, staleIdx, "/out/FRESH", info)
	require.Equal(t, 0, got, "freshly journaled backup survives the orphan branch")
	exists, _ := afero.Exists(fs, backup)
	require.True(t, exists)
}

func TestSweep_NestedRoot_BackupDiscoveredViaLeafSeed(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/out/base/Deep (1)/Sub/Movie (2020)/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/base/Deep (1)/Sub/Movie (2020)", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("nested-old"), config.FilePerm))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(backup, old, old))

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Roots: []string{"/out/base", "/out/base/Deep (1)/Sub/Movie (2020)"}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "NST-001", OriginalPath: "/src/nst.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	require.Equal(t, "nested-old", string(mustRead2(t, fs, dest)))
}

func TestSweep_OrphanRestoreByteExact_AndIndeterminateKeeps(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/out/IND/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/IND", config.DirPerm))
	payload := make([]byte, 1<<20)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	require.NoError(t, afero.WriteFile(fs, backup, payload, config.FilePerm))
	backdate(t, fs, backup)

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Roots: []string{"/out/IND"}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "IND-001", OriginalPath: "/src/ind.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, healed)
	got, err := afero.ReadFile(fs, dest)
	require.NoError(t, err)
	require.Equal(t, payload, got, "restore is byte-exact")
	exists, _ := afero.Exists(fs, backup)
	require.True(t, exists, "unjournaled marker backup remains after a successful streamed restore")

	base2 := afero.NewMemMapFs()
	fs2 := &hookFS{
		Fs: base2,
		onStat: func(name string) (os.FileInfo, error) {
			if strings.Contains(name, "poster.jpg") && !strings.Contains(name, ".dlbak.") {
				return nil, pathErrPermission(name)
			}
			return base2.Stat(name)
		},
	}
	require.NoError(t, fs2.MkdirAll("/out/IND", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs2, backup, payload, config.FilePerm))
	backdate(t, fs2, backup)
	healed, err = NewReplacementSweeper(fs2, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed, "indeterminate destination — backup kept")
	exists, _ = afero.Exists(fs2, backup)
	require.True(t, exists)
}

type pathErrPermission string

func (e pathErrPermission) Error() string { return "permission denied: " + string(e) }

type flakySweepRepo struct {
	*p3OpRepo
	fail  bool
	calls int
}

func (m *flakySweepRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	m.calls++
	if m.fail && m.calls > 1 {
		return errors.New("transient outage")
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestSweep_ConsumeFromLiveRow_PreservesConcurrentEntry(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest1 := "/out/DRF/poster.jpg"
	dest2 := "/out/DRF/fanart.jpg"
	backup1 := dest1 + ".dlbak.0123456789abcdef"
	backup2 := dest2 + ".dlbak.fedcba9876543210"
	require.NoError(t, fs.MkdirAll("/out/DRF", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup1, []byte("old-1"), config.FilePerm))
	backdate(t, fs, backup1)

	mk := func(entries ...models.ReplacementEntry) string {
		raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: entries})
		require.NoError(t, err)
		return string(raw)
	}
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "DRF-001", OriginalPath: "/src/drf.mkv",
		OperationType: models.OperationTypeUpdate,
		GeneratedFiles: mk(
			models.ReplacementEntry{Destination: dest1, Backup: backup1, DestSeq: 1},
			models.ReplacementEntry{Destination: dest2, Backup: backup2, DestSeq: 1},
		),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))
	stale := *op
	stale.GeneratedFiles = mk(models.ReplacementEntry{Destination: dest1, Backup: backup1, DestSeq: 1})

	s := NewReplacementSweeper(fs, repo)
	staleIdx := &replacementLedgerIndex{
		journaled: map[string]*models.BatchFileOperation{sweepSlash(backup1): &stale},
		dirs:      map[string]bool{"/out/DRF": true},
	}
	info, err := fs.Stat(backup1)
	require.NoError(t, err)
	got := s.sweepOne(ctx, staleIdx, "/out/DRF", info)
	require.Equal(t, 1, got, "crash-window restore completes (armed + dest-missing)")

	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	gf, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Len(t, gf.Replacements, 1, "concurrent entry survived the consumption update")
	require.Equal(t, dest2, gf.Replacements[0].Destination)
}

func TestSweepOne_LiveRowGone_RestoreUndone(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	dest := "/out/LGD/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/LGD", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	backdate(t, fs, backup)

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest, Backup: backup, DestSeq: 1},
	}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "LGD-001", OriginalPath: "/src/lgd.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	goneRepo := &rowGoneRepo{p3OpRepo: repo, goneID: op.ID}
	s := NewReplacementSweeper(fs, goneRepo)
	staleIdx := &replacementLedgerIndex{
		journaled: map[string]*models.BatchFileOperation{sweepSlash(backup): op},
		dirs:      map[string]bool{"/out/LGD": true},
	}
	info, err := fs.Stat(backup)
	require.NoError(t, err)
	got := s.sweepOne(ctx, staleIdx, "/out/LGD", info)
	require.Equal(t, 0, got)
	exists, _ := afero.Exists(fs, backup)
	require.True(t, exists, "row gone = backup kept for a later sweep")
	exists, _ = afero.Exists(fs, dest)
	require.False(t, exists, "restore undone when the live row is unreadable")
}

type rowGoneRepo struct {
	*p3OpRepo
	goneID uint
}

func (m *rowGoneRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	if id == m.goneID {
		return nil, errors.New("not found")
	}
	return m.p3OpRepo.FindByID(ctx, id)
}

func (m *rowGoneRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if id == m.goneID {
		return errors.New("not found")
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestSweep_LedgerScanError_Surfaces(t *testing.T) {
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: newP3OpRepo(),
		onFindOperationsWithLedger: func(context.Context) ([]models.BatchFileOperation, error) {
			return nil, errors.New("ledger wedged")
		},
	}
	_, err := NewReplacementSweeper(afero.NewMemMapFs(), repo).Sweep(context.Background())
	require.Error(t, err)
	_, err = NewReplacementSweeper(afero.NewMemMapFs(), repo).SweepDestinations(context.Background(), []string{"/x/y.jpg"})
	require.Error(t, err)
}

func TestSweepOnStartup(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()

	healthy := NewReplacementSweeper(fs, repo)
	SweepOnStartup(fs, repo)
	_ = healthy

	dest := "/out/SOS/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/SOS", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	backdate(t, fs, backup)
	op := &models.BatchFileOperation{
		BatchJobID: "job-sos", MovieID: "SOS-001", OriginalPath: "/src/s.mkv",
		OperationType:  models.OperationTypeUpdate,
		GeneratedFiles: mustJSONMarshall(t, []string{backup}, []string{dest}),
		RevertStatus:   models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(context.Background(), op))
	SweepOnStartup(fs, repo)
	require.Equal(t, "old", string(mustRead2(t, fs, dest)))

	op.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(context.Background(), op))
	SweepOnStartup(fs, repo)
}

func mustJSONMarshall(t *testing.T, backups []string, dests []string) string {
	t.Helper()
	gf := models.GeneratedFilesJSON{}
	for i := range backups {
		gf.Replacements = append(gf.Replacements, models.ReplacementEntry{
			Destination: dests[i], Backup: backups[i], DestSeq: int64(i + 1),
		})
	}
	raw, err := json.Marshal(gf)
	require.NoError(t, err)
	return string(raw)
}

func TestRevert_DependencyBlockedRetriesAfterBlockerConsumed(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	poster := "/dst/BLK/poster.jpg"
	cover := "/dst/BLK/cover.jpg"
	require.NoError(t, fs.MkdirAll("/dst/BLK", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, poster, []byte("poster-newest"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, cover, []byte("cover-newest"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, poster+".dlbak.1", []byte("poster-old"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, poster+".dlbak.2", []byte("poster-mid"), config.FilePerm))
	require.NoError(t, afero.WriteFile(fs, cover+".dlbak.10", []byte("cover-old"), config.FilePerm))

	mkOp := func(movieID string, entries []models.ReplacementEntry) *models.BatchFileOperation {
		newPath := "/dst/" + movieID + "/" + movieID + ".mkv"
		require.NoError(t, fs.MkdirAll("/dst/"+movieID, config.DirPerm))
		require.NoError(t, afero.WriteFile(fs, newPath, []byte("video"), config.FilePerm))
		raw, err := json.Marshal(models.GeneratedFilesJSON{Replacements: entries})
		require.NoError(t, err)
		op := &models.BatchFileOperation{
			BatchJobID: "job-1", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv", NewPath: newPath,
			OperationType: models.OperationTypeMove, GeneratedFiles: string(raw),
			RevertStatus: models.RevertStatusApplied,
		}
		require.NoError(t, repo.Create(ctx, op))
		return op
	}
	older := mkOp("BLK-OLD", []models.ReplacementEntry{
		{Destination: poster, Backup: poster + ".dlbak.1", DestSeq: 1},
		{Destination: cover, Backup: cover + ".dlbak.10", DestSeq: 10},
	})
	newer := mkOp("BLK-NEW", []models.ReplacementEntry{
		{Destination: poster, Backup: poster + ".dlbak.2", DestSeq: 2},
	})

	r := NewReverter(fs, repo)
	res, err := r.RevertBatch(ctx, "job-1")
	require.NoError(t, err)
	require.Equal(t, 2, res.Succeeded,
		"dependency-rejected op retried after its blocker's journal was consumed")
	require.Equal(t, "poster-old", string(mustRead2(t, fs, poster)),
		"full unwind: poster ends at the oldest bytes")
	require.Equal(t, "cover-old", string(mustRead2(t, fs, cover)))
	for _, op := range []*models.BatchFileOperation{older, newer} {
		row, err := repo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	}
}

func TestRevert_AnchorMissing_StillRestoresReplacementJournal(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	f := &p3Fixture{fs: fs, repo: repo}
	op, dest := f.addAppliedOp(t, "job-1", "ANC-001", false, "new-poster", p3Replacement{seq: 1, backupBytes: "original-poster"})
	require.NoError(t, fs.Remove(op.NewPath))

	r := NewReverter(fs, repo)
	res, err := r.RevertBatch(ctx, "job-1")
	require.NoError(t, err)
	require.Equal(t, 1, res.Skipped, "anchor-missing still skips the row-level revert")
	require.Equal(t, "original-poster", string(mustRead2(t, fs, dest)),
		"the media journal restored anyway — never stranded by the anchor")
	exists, _ := afero.Exists(fs, dest+".dlbak.a")
	require.False(t, exists, "backup consumed")
}

func TestCheckDestBlocking_ScanError(t *testing.T) {
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: newP3OpRepo(),
		onFindOperationsByDestination: func(context.Context, string) ([]models.BatchFileOperation, error) {
			return nil, errors.New("scan wedged")
		},
	}
	r := NewReverter(afero.NewMemMapFs(), repo)
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "SCN-001", OriginalPath: "/src/s.mkv",
		OperationType: models.OperationTypeUpdate,
		RevertStatus:  models.RevertStatusApplied,
	}
	err := r.checkDestBlocking(context.Background(), op, "/dst/s/poster.jpg", 1)
	require.Error(t, err)
	require.Contains(t, err.Error(), "destination journal")
}

func TestConsumeReplacementEntry_ErrorLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()
	op, _ := (&p3Fixture{fs: fs, repo: repo}).addAppliedOp(t, "job-1", "CER-001", false, "x", p3Replacement{seq: 1, backupBytes: "y"})

	r := NewReverter(fs, repo)
	entry := models.ReplacementEntry{Destination: "/dst/CER-001/poster.jpg", Backup: "b", DestSeq: 1}

	goneRepo := &rowGoneRepo2{p3OpRepo: repo, goneID: op.ID}
	r2 := NewReverter(fs, goneRepo)
	require.Error(t, r2.consumeReplacementEntry(ctx, op, entry), "unreadable row surfaces")

	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	row.GeneratedFiles = `{"replacements":broken`
	require.NoError(t, repo.Update(ctx, row))
	require.Error(t, r.consumeReplacementEntry(ctx, op, entry), "malformed ledger surfaces")
}

type rowGoneRepo2 struct {
	*p3OpRepo
	goneID uint
}

func (m *rowGoneRepo2) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	if id == m.goneID {
		return nil, errors.New("office vacated")
	}
	return m.p3OpRepo.FindByID(ctx, id)
}

func (m *rowGoneRepo2) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if id == m.goneID {
		return fmt.Errorf("update journal tx row %d: %w", id, database.ErrNotFound)
	}
	return m.p3OpRepo.UpdateJournalInTx(ctx, id, fn)
}

func TestSweepJournaled_IndeterminateDest_KeepsBackup(t *testing.T) {
	fs := newIndeterminateStatFS(afero.NewMemMapFs(), "/out/IVD/poster.jpg")
	repo := newP3OpRepo()
	ctx := context.Background()
	dest := "/out/IVD/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"
	require.NoError(t, fs.MkdirAll("/out/IVD", config.DirPerm))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("old"), config.FilePerm))
	backdate(t, fs, backup)

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: dest, Backup: backup, DestSeq: 1},
	}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "IVD-001", OriginalPath: "/src/ivd.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	healed, err := NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, healed, "indeterminate journaled destination = keep")
	exists, _ := afero.Exists(fs, backup)
	require.True(t, exists)
	row, _ := repo.FindByID(ctx, op.ID)
	gf, _ := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.Len(t, gf.Replacements, 1, "no consumption happened")
}

func newIndeterminateStatFS(base afero.Fs, failPath string) afero.Fs {
	return &hookFS{
		Fs: base,
		onStat: func(name string) (os.FileInfo, error) {
			if strings.ReplaceAll(name, "\\", "/") == failPath {
				return nil, errors.New("permission denied")
			}
			return base.Stat(name)
		},
	}
}

func newStagedWedgeHistoryFS(base afero.Fs) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".rstr.") {
				return nil, errors.New("staged wedge")
			}
			return base.OpenFile(name, flag, perm)
		},
	}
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
		if info, serr := f.Fs.Stat(name); serr == nil && info.Size() > 0 {
			return errors.New("remove wedged")
		}
	}
	return f.Fs.Remove(name)
}

func TestMustJournal_ToleratesGarbage(t *testing.T) {
	require.Nil(t, mustJournal(&models.BatchFileOperation{GeneratedFiles: "drivel"}))
	require.Empty(t, mustJournal(&models.BatchFileOperation{}))
}

func TestSweepOne_RestoreFailureLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	repo := newP3OpRepo()
	ctx := context.Background()

	raw, _ := json.Marshal(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{
		{Destination: "/dst/NCG/fanart.jpg", Backup: "/dst/NCG/fanart.jpg.dlbak.feed", DestSeq: 1},
	}})
	op := &models.BatchFileOperation{
		BatchJobID: "job-1", MovieID: "NCG-001", OriginalPath: "/src/n.mkv",
		OperationType: models.OperationTypeUpdate, GeneratedFiles: string(raw),
		RevertStatus: models.RevertStatusApplied,
	}
	require.NoError(t, repo.Create(ctx, op))

	healed, err := NewReplacementSweeper(fs, repo).SweepDestinations(ctx, []string{"/dst/NCG/fanart.jpg"})
	require.NoError(t, err)
	require.Equal(t, 0, healed)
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

func TestSelectedRevert_EmptySelectionContracts(t *testing.T) {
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
		{name: "fetch failure", fetchErr: fetchErr, batchErr: fetchErr, scrapeErr: "failed to fetch batch operations: selection unavailable"},
		{name: "no rows", batchErr: ErrNoOperationsFound, scrapeErr: ErrNoOperationsFound.Error()},
		{name: "noop", statuses: []models.RevertStatusEnum{models.RevertStatusNoOp}},
		{name: "reverted", statuses: []models.RevertStatusEnum{models.RevertStatusReverted}, batchErr: ErrBatchAlreadyReverted, scrapeTerminalErr: ErrBatchAlreadyReverted},
		{name: "noop and reverted", statuses: []models.RevertStatusEnum{models.RevertStatusNoOp, models.RevertStatusReverted}, batchErr: ErrBatchAlreadyReverted},
		{name: "unknown status", statuses: []models.RevertStatusEnum{"unexpected"}, batchErr: ErrNoOperationsFound, scrapeErr: "no processable operations found for movie MOVIE in batch requested-batch"},
		{name: "unrelated noop", statuses: []models.RevertStatusEnum{models.RevertStatusNoOp}, movie: "OTHER", scrapeErr: "no processable operations found for movie MOVIE in batch requested-batch"},
		{name: "unrelated revert", statuses: []models.RevertStatusEnum{models.RevertStatusReverted}, movie: "OTHER", batchErr: ErrBatchAlreadyReverted, scrapeErr: "no processable operations found for movie MOVIE in batch requested-batch"},
		{name: "reverted and unknown status", statuses: []models.RevertStatusEnum{models.RevertStatusReverted, "unexpected"}, batchErr: ErrBatchAlreadyReverted, scrapeErr: "no processable operations found for movie MOVIE in batch requested-batch"},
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
				repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
				repo.On("FindByBatchJobID", mock.Anything, "requested-batch").Return(rows, tc.fetchErr).Once()
				r := &Reverter{batchFileOpRepo: repo}
				result, err := entry.run(r)
				switch {
				case entry.name == "batch" && tc.batchErr != nil:
					require.ErrorIs(t, err, tc.batchErr)
					require.Nil(t, result)
				case entry.name == "scrape" && tc.scrapeTerminalErr != nil:
					require.ErrorIs(t, err, tc.scrapeTerminalErr)
					require.Nil(t, result)
				case entry.name == "scrape" && tc.scrapeErr != "":
					require.EqualError(t, err, tc.scrapeErr)
					require.Nil(t, result)
				default:
					require.NoError(t, err)
					require.Equal(t, &RevertBatchResult{}, result)
				}
			})
		}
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

func TestSelectedRevert_AncestorCleanupUsesRefreshedSelectionSnapshot(t *testing.T) {
	for _, entry := range selectedRevertEntryPoints() {
		t.Run(entry.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			initialRoot := filepath.FromSlash("/output/initial")
			refreshedRoot := filepath.FromSlash("/output/refreshed")
			admittedRoot := filepath.FromSlash("/output/admitted")
			for _, root := range []string{initialRoot, refreshedRoot, admittedRoot} {
				require.NoError(t, fs.MkdirAll(root, 0755))
			}
			initial := models.BatchFileOperation{
				ID: 42, BatchJobID: "requested-batch", MovieID: "MOVIE", RevertStatus: models.RevertStatusApplied,
				OperationType: models.OperationTypeCopy, OriginalPath: "/source/video.mp4", NewPath: filepath.Join(initialRoot, "movie", "video.mp4"),
			}
			refreshed := initial
			refreshed.NewPath = filepath.Join(refreshedRoot, "movie", "video.mp4")
			admitted := initial
			admitted.NewPath = filepath.Join(admittedRoot, "movie", "video.mp4")

			repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
			repo.On("FindByBatchJobID", mock.Anything, "requested-batch").Return([]models.BatchFileOperation{initial}, nil).Once()
			repo.On("FindByBatchJobID", mock.Anything, "requested-batch").Return([]models.BatchFileOperation{refreshed}, nil).Once()
			repo.On("FindByID", mock.Anything, admitted.ID).Return(&admitted, nil).Twice()
			expectMockUndoAdmission(t, repo, &admitted)
			repo.On("UpdateRevertStatus", mock.Anything, admitted.ID, models.RevertStatusReverted).Return(nil).Once()
			r := NewReverter(fs, repo)
			recorder := &selectedRevertCleanupRecorder{fileSystemReverter: r.fsReverter}
			r.fsReverter = recorder
			result, err := entry.run(r)
			require.NoError(t, err)
			require.Equal(t, &RevertBatchResult{Total: 1, Succeeded: 1, Outcomes: []RevertFileResult{{
				OperationID: admitted.ID, MovieID: admitted.MovieID, OriginalPath: admitted.OriginalPath,
				NewPath: admitted.NewPath, Outcome: models.RevertOutcomeReverted,
			}}}, result)
			require.Equal(t, []string{refreshedRoot}, recorder.ancestorCalls)
			for _, root := range []string{initialRoot, refreshedRoot, admittedRoot} {
				exists, statErr := afero.DirExists(fs, root)
				require.NoError(t, statErr)
				require.Equal(t, root != refreshedRoot, exists, root)
			}
		})
	}
}

func w24SwapReverterSweep(t *testing.T, sweep func(context.Context, *ReplacementSweeper, []string) (int, error), timeout time.Duration) {
	t.Helper()
	t.Cleanup(SwapReverterSweepForTest(sweep, timeout))
}

func TestReverterSweepW24_StuckInnerSweepReleasesAtBudget(t *testing.T) {
	dest := "/out/W24-STUCK/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"

	entered := make(chan struct{})
	unblock := make(chan struct{})
	unblocked := make(chan struct{})
	var gotDests []string
	var gotDeadline time.Time
	var gotDeadlineOK bool
	var enteredOnce, unblockedOnce sync.Once
	w24SwapReverterSweep(t, func(ctx context.Context, _ *ReplacementSweeper, dests []string) (int, error) {
		gotDests = append([]string(nil), dests...)
		gotDeadline, gotDeadlineOK = ctx.Deadline()
		enteredOnce.Do(func() { close(entered) })
		<-unblock
		unblockedOnce.Do(func() { close(unblocked) })
		return 0, nil
	}, 75*time.Millisecond)

	var logBuf bytes.Buffer
	restoreLog := logging.SetOutput(&logBuf)
	defer restoreLog()

	r := &Reverter{sweeper: &ReplacementSweeper{}}
	ops := []models.BatchFileOperation{{GeneratedFiles: covW2DJournal(t, dest, backup, 1)}}

	start := time.Now()
	r.sweepJournaledDestinations(context.Background(), ops)
	elapsed := time.Since(start)

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the sweep seam never engaged")
	}
	require.GreaterOrEqual(t, elapsed, 75*time.Millisecond,
		"the caller waits out the (shortened) budget before giving up on the sweep")
	require.Less(t, elapsed, 3*time.Second,
		"the caller stops waiting at the deadline instead of parking on the wedged sweep")

	require.Equal(t, []string{dest}, gotDests, "the seam receives the journaled destinations")
	require.True(t, gotDeadlineOK, "the sweep runs under a derived deadline")
	require.LessOrEqual(t, time.Until(gotDeadline), 75*time.Millisecond,
		"the derived deadline matches the sweep budget, not an unbounded parent")

	logText := logBuf.String()
	require.Contains(t, logText, "exceeded 75ms budget", "the deadline overrun is logged via the logger seam")
	require.Contains(t, logText, "continuing with revert")

	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("the abandoned sweep goroutine must unblock once the filesystem answers")
	}
	require.Contains(t, logBuf.String(), "exceeded 75ms budget",
		"no late failure log overrides the deadline classification")
}

func TestReverterSweepW24_RevertBatchProceedsPastWedgedSweep(t *testing.T) {
	dest := "/out/W24-BATCH/poster.jpg"
	backup := dest + ".dlbak.0123456789abcdef"

	repo := newP3OpRepo()
	require.NoError(t, repo.Create(context.Background(), &models.BatchFileOperation{
		BatchJobID:     "job-w24-wedged",
		MovieID:        "W24-001",
		OriginalPath:   "/src/w24/w24-001.mp4",
		NewPath:        "/out/W24-BATCH/w24-001/w24-001.mp4",
		OperationType:  models.OperationTypeMove,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: covW2DJournal(t, dest, backup, 1),
	}))

	entered := make(chan struct{})
	unblock := make(chan struct{})
	unblocked := make(chan struct{})
	var enteredOnce, unblockedOnce sync.Once
	w24SwapReverterSweep(t, func(context.Context, *ReplacementSweeper, []string) (int, error) {
		enteredOnce.Do(func() { close(entered) })
		<-unblock
		unblockedOnce.Do(func() { close(unblocked) })
		return 0, nil
	}, 75*time.Millisecond)

	r := NewReverter(afero.NewMemMapFs(), repo)
	start := time.Now()
	result, err := r.RevertBatch(context.Background(), "job-w24-wedged")
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.GreaterOrEqual(t, elapsed, 75*time.Millisecond,
		"the budget is observed before abandon")
	require.Less(t, elapsed, 3*time.Second,
		"the batch revert proceeds within the budget instead of hanging on the wedged sweep")
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the inner sweep must have engaged before the deadline released the revert")
	}

	close(unblock)
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("the abandoned sweep goroutine must drain once the filesystem answers")
	}
}
