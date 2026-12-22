package history_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type pruneSnapshotRepository struct {
	database.BatchFileOperationRepositoryInterface
	candidates []models.BatchFileOperation
	calls      int
}

func (r *pruneSnapshotRepository) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	rows, err := r.BatchFileOperationRepositoryInterface.FindOperationsWithLedger(ctx)
	if err == nil {
		r.calls++
		if r.calls == 1 {
			r.candidates[1].GeneratedFiles = `{"replacements":broken`
		}
	}
	return rows, err
}

func TestPruneRejectsLaterCandidateChangedBySynchronousRepository(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "history.sqlite"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	repo := database.NewBatchFileOperationRepository(db)
	root := t.TempDir()
	candidates := make([]models.BatchFileOperation, 2)
	destinations := make([]string, 2)
	backups := make([]string, 2)
	for i := range candidates {
		destinations[i] = filepath.Join(root, fmt.Sprintf("poster-%d.jpg", i))
		backups[i] = destinations[i] + ".dlbak.0123456789abcdef"
		require.NoError(t, os.WriteFile(destinations[i], []byte("organized"), 0600))
		previous := []byte(fmt.Sprintf("owned previous poster %d", i))
		require.NoError(t, os.WriteFile(backups[i], previous, 0600))
		info, statErr := os.Stat(backups[i])
		require.NoError(t, statErr)
		digest := sha256.Sum256(previous)
		candidates[i] = models.BatchFileOperation{BatchJobID: "snapshot-prune", MovieID: fmt.Sprintf("SNAPSHOT-%d", i), OriginalPath: destinations[i], NewPath: destinations[i], OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}, Replacements: []models.ReplacementEntry{{Destination: destinations[i], Backup: backups[i], DestSeq: int64(i + 1), Installed: true, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: hex.EncodeToString(digest[:])}}})}
		require.NoError(t, repo.Create(ctx, &candidates[i]))
	}
	beforeSecond, err := repo.FindByID(ctx, candidates[1].ID)
	require.NoError(t, err)
	secondInfo, err := os.Stat(backups[1])
	require.NoError(t, err)
	adapter := &pruneSnapshotRepository{BatchFileOperationRepositoryInterface: repo, candidates: candidates}
	err = history.NewReplacementSweeper(afero.NewOsFs(), adapter).PruneOperationBackups(ctx, candidates)
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, err, &syntaxErr)
	require.ErrorContains(t, err, fmt.Sprintf("operation %d ledger parse", candidates[1].ID))
	require.Equal(t, 1, adapter.calls, "the malformed later snapshot must not reach live-ledger cleanup admission")
	require.NoFileExists(t, backups[0], "earlier admitted cleanup must finish despite later snapshot rejection")
	first, err := repo.FindByID(ctx, candidates[0].ID)
	require.NoError(t, err)
	ledger, err := models.ParseGeneratedFiles(first.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, ledger.Replacements, "successful earlier cleanup must retract its durable ownership")
	afterSecond, err := repo.FindByID(ctx, candidates[1].ID)
	require.NoError(t, err)
	require.Equal(t, beforeSecond, afterSecond, "rejected snapshot must not mutate the durable row")
	secondAfter, err := os.Stat(backups[1])
	require.NoError(t, err)
	require.True(t, os.SameFile(secondInfo, secondAfter))
	bytes, err := os.ReadFile(backups[1])
	require.NoError(t, err)
	require.Equal(t, "owned previous poster 1", string(bytes))
	for _, dest := range destinations {
		bytes, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, "organized", string(bytes))
		release, claimErr := fsutil.AcquireReplacementBusy(afero.NewOsFs(), dest)
		require.NoError(t, claimErr)
		require.NotNil(t, release)
		release()
	}
}

const crossProcessUndoDB = "JAVINIZER_TEST_UNDO_TERMINAL_DB"
const crossProcessUndoBatch = "cross-process-terminal-contract"

type terminalUndoReceipt struct {
	output          string
	pid             int
	err             error
	row             *models.BatchFileOperation
	restoredPrimary os.FileInfo
	restoredPoster  os.FileInfo
}

type terminalUndoBoundaryRepo struct {
	database.BatchFileOperationRepositoryInterface
	id                 uint
	fired              atomic.Bool
	finishOtherProcess func(context.Context) terminalUndoReceipt
	receipt            chan terminalUndoReceipt
}

func (r *terminalUndoBoundaryRepo) FindOperationsByDestination(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	rows, err := r.BatchFileOperationRepositoryInterface.FindOperationsByDestination(ctx, destination)
	if err != nil {
		return nil, err
	}
	current, err := r.BatchFileOperationRepositoryInterface.FindByID(ctx, r.id)
	if err != nil {
		return nil, err
	}
	ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
	if err != nil {
		return nil, err
	}
	if current.RevertStatus == models.RevertStatusApplied && ledger.UndoStarted && len(ledger.Replacements) > 0 && r.fired.CompareAndSwap(false, true) {
		receipt := r.finishOtherProcess(ctx)
		r.receipt <- receipt
		if receipt.err != nil {
			return nil, fmt.Errorf("independent Undo process failed: %w; output: %s", receipt.err, receipt.output)
		}
	}
	return rows, nil
}

func TestUndoCrossProcessTerminalHelper(t *testing.T) {
	path := os.Getenv(crossProcessUndoDB)
	if path == "" {
		t.Skip("subprocess helper")
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	result, err := history.NewReverter(afero.NewOsFs(), database.NewBatchFileOperationRepository(db)).RevertBatch(t.Context(), crossProcessUndoBatch)
	require.NoError(t, err)
	require.Equal(t, 1, result.Succeeded)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Skipped)
	t.Logf("independent Undo winner pid=%d succeeded=%d", os.Getpid(), result.Succeeded)
}

func TestUndoCrossProcessTerminalWinnerStopsStalePrimaryReplay(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "history.sqlite")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	repo := database.NewBatchFileOperationRepository(db)
	root := t.TempDir()
	source := filepath.Join(root, "incoming", "movie.mp4")
	installed := filepath.Join(root, "library", "movie", "movie.mp4")
	poster := filepath.Join(filepath.Dir(installed), "poster.jpg")
	backup := poster + ".dlbak.0123456789abcdef"
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0700))
	require.NoError(t, os.MkdirAll(filepath.Dir(installed), 0700))
	primaryBytes := []byte("owned primary bytes to restore")
	posterBytes := []byte("owned previous poster bytes")
	require.NoError(t, os.WriteFile(installed, primaryBytes, 0600))
	require.NoError(t, os.WriteFile(poster, []byte("replacement poster bytes"), 0600))
	require.NoError(t, os.WriteFile(backup, posterBytes, 0600))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(backup, stamp, stamp))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	digest := sha256.Sum256(posterBytes)
	retain := true
	op := &models.BatchFileOperation{BatchJobID: crossProcessUndoBatch, MovieID: "TERMINAL-001", OriginalPath: source, NewPath: installed, OriginalDirPath: filepath.Dir(source), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(installed)}, UndoRetention: &retain, Replacements: []models.ReplacementEntry{{Destination: poster, Backup: backup, DestSeq: 1, Installed: true, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: hex.EncodeToString(digest[:])}}})}
	require.NoError(t, repo.Create(ctx, op))
	childCoverage := t.TempDir()
	gated := &terminalUndoBoundaryRepo{BatchFileOperationRepositoryInterface: repo, id: op.ID, receipt: make(chan terminalUndoReceipt, 1)}
	gated.finishOtherProcess = func(parent context.Context) terminalUndoReceipt {
		childCtx, cancel := context.WithTimeout(parent, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestUndoCrossProcessTerminalHelper$", "-test.v", "-test.timeout=20s")
		env := make([]string, 0, len(os.Environ())+2)
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, crossProcessUndoDB+"=") && !strings.HasPrefix(entry, "GOCOVERDIR=") {
				env = append(env, entry)
			}
		}
		cmd.Env = append(env, crossProcessUndoDB+"="+dbPath, "GOCOVERDIR="+childCoverage)
		output, err := cmd.CombinedOutput()
		receipt := terminalUndoReceipt{output: string(output), err: err}
		if cmd.Process != nil {
			receipt.pid = cmd.Process.Pid
		}
		if err != nil {
			return receipt
		}
		receipt.row, receipt.err = repo.FindByID(parent, op.ID)
		if receipt.err != nil {
			return receipt
		}
		receipt.restoredPrimary, receipt.err = os.Stat(source)
		if receipt.err != nil {
			return receipt
		}
		receipt.restoredPoster, receipt.err = os.Stat(poster)
		return receipt
	}
	result, err := history.NewReverter(afero.NewOsFs(), gated).RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err, "selected-operation errors remain in the public per-file outcomes")
	require.True(t, gated.fired.Load(), "another process must finish after durable Undo admission")
	receipt := <-gated.receipt
	t.Logf("independent process receipt:\n%s", receipt.output)
	require.NoError(t, receipt.err)
	require.NotEqual(t, os.Getpid(), receipt.pid)
	require.Contains(t, receipt.output, "independent Undo winner")
	require.Equal(t, 1, result.Total)
	require.Zero(t, result.Succeeded, "the stale caller must not report a second Undo")
	require.Equal(t, 1, result.Failed)
	require.Zero(t, result.Skipped)
	require.Len(t, result.Outcomes, 1)
	require.Equal(t, op.ID, result.Outcomes[0].OperationID)
	require.Equal(t, history.ErrBatchAlreadyReverted.Error(), result.Outcomes[0].Error)
	require.Equal(t, models.RevertOutcomeFailed, result.Outcomes[0].Outcome)
	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, receipt.row, row, "stale replay must not downgrade or rewrite the winner's durable terminal row")
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	require.NotNil(t, row.RevertedAt)
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, ledger.Replacements)
	for path, want := range map[string][]byte{source: primaryBytes, poster: posterBytes} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	primaryInfo, err := os.Stat(source)
	require.NoError(t, err)
	posterInfo, err := os.Stat(poster)
	require.NoError(t, err)
	require.True(t, os.SameFile(receipt.restoredPrimary, primaryInfo), "parent must not replace the restored primary object")
	require.True(t, os.SameFile(receipt.restoredPoster, posterInfo), "parent must not replace the restored poster object")
	for _, path := range []string{installed, backup} {
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	retry, err := history.NewReverter(afero.NewOsFs(), repo).RevertBatch(ctx, op.BatchJobID)
	require.Nil(t, retry)
	require.ErrorIs(t, err, history.ErrBatchAlreadyReverted, "a fresh public retry retains the typed terminal verdict")
}

type consumptionFailureRepository struct {
	database.BatchFileOperationRepositoryInterface
	backup   string
	fault    error
	failures int
}

func (r *consumptionFailureRepository) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		next, changed, err := fn(current)
		if err != nil || !changed || r.fault == nil {
			return next, changed, err
		}
		before, parseErr := models.ParseGeneratedFiles(current.GeneratedFiles)
		if parseErr != nil {
			return next, changed, parseErr
		}
		had, kept := false, false
		for _, entry := range before.Replacements {
			had = had || entry.Backup == r.backup
		}
		for _, entry := range next.Replacements {
			kept = kept || entry.Backup == r.backup
		}
		if had && !kept {
			r.failures++
			return next, false, r.fault
		}
		return next, changed, nil
	})
}

type undoQuarantineFailureFS struct {
	failedRename [2]string
	*afero.OsFs
	destination string
	deny        bool
	failures    int
}

func (f *undoQuarantineFailureFS) Rename(oldname, newname string) error {
	if f.deny && filepath.Clean(oldname) == f.destination {
		f.failures++
		f.failedRename = [2]string{oldname, newname}
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: os.ErrPermission}
	}
	return f.OsFs.Rename(oldname, newname)
}

func TestSweepCompensationFailureRetainsBytesUntilExplicitUndo(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "history.sqlite"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	repository := database.NewBatchFileOperationRepository(db)
	base := &afero.OsFs{}
	root := filepath.Join(t.TempDir(), "owned-compensation")
	primary := filepath.Join(root, "movie.mp4")
	destination := filepath.Join(root, "poster.jpg")
	backup := destination + ".dlbak.0123456789abcdef"
	require.NoError(t, base.MkdirAll(root, 0700))
	require.NoError(t, afero.WriteFile(base, primary, []byte("original primary bytes"), 0600))
	oldBytes := []byte("previous poster bytes")
	require.NoError(t, afero.WriteFile(base, backup, oldBytes, 0600))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, base.Chtimes(backup, stamp, stamp))
	backupInfo, err := base.Stat(backup)
	require.NoError(t, err)
	sum := sha256.Sum256(oldBytes)
	entry := models.ReplacementEntry{Destination: destination, Backup: backup, DestSeq: 1, BackupSize: backupInfo.Size(), BackupModUnix: backupInfo.ModTime().Unix(), BackupSHA256: hex.EncodeToString(sum[:])}
	retain := true
	op := &models.BatchFileOperation{BatchJobID: "compensation-contract", MovieID: "SYNTH-001", OriginalPath: primary, OriginalDirPath: root, OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}, UndoRetention: &retain, Replacements: []models.ReplacementEntry{entry}})}
	require.NoError(t, repository.Create(ctx, op))
	transactionFault := errors.New("journal storage write unavailable")
	repo := &consumptionFailureRepository{BatchFileOperationRepositoryInterface: repository, backup: backup, fault: transactionFault}
	fs := &undoQuarantineFailureFS{OsFs: base, destination: destination, deny: true}
	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	healed, err := history.NewReplacementSweeper(fs, repo).Sweep(ctx)
	t.Logf("sweep diagnostics: %s", logs.String())
	require.NoError(t, err, "individual recovery failure is reported by no heal and diagnostic")
	require.Zero(t, healed)
	require.Equal(t, 1, repo.failures, "the real transaction attempted journal consumption")
	require.Equal(t, 1, fs.failures, "restore undo reached the filesystem rename boundary")
	require.Equal(t, destination, fs.failedRename[0])
	require.Contains(t, filepath.Base(fs.failedRename[1]), "poster.jpg.dlq.")
	require.Contains(t, logs.String(), "consumption failed AND restore-undo failed")
	primaryAfterFailure, err := afero.ReadFile(base, primary)
	require.NoError(t, err)
	require.Equal(t, "original primary bytes", string(primaryAfterFailure))
	names, err := afero.ReadDir(base, root)
	require.NoError(t, err)
	actualNames := make([]string, 0, len(names))
	for _, name := range names {
		actualNames = append(actualNames, name.Name())
	}
	require.ElementsMatch(t, []string{filepath.Base(primary), filepath.Base(destination), filepath.Base(backup)}, actualNames)
	for _, path := range []string{destination, backup} {
		got, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, oldBytes, got, path)
	}
	row, err := repository.FindByID(ctx, op.ID)
	require.NoError(t, err)
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Equal(t, []models.ReplacementEntry{entry}, ledger.Replacements)
	require.Equal(t, models.RevertStatusApplied, row.RevertStatus)

	repo.fault = nil
	fs.deny = false
	healed, err = history.NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.NoError(t, err)
	require.Zero(t, healed)
	for _, path := range []string{destination, backup} {
		got, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, oldBytes, got)
	}

	retained, err := repository.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, row.GeneratedFiles, retained.GeneratedFiles)
	require.Equal(t, row.RevertStatus, retained.RevertStatus)

	result, err := history.NewReverter(fs, repository).RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err)
	require.Equal(t, 1, result.Succeeded)
	require.Zero(t, result.Failed)
	row, err = repository.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, models.RevertStatusReverted, row.RevertStatus)
	ledger, err = models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, ledger.Replacements)
	_, err = base.Stat(backup)
	require.ErrorIs(t, err, os.ErrNotExist)
	got, err := afero.ReadFile(base, destination)
	require.NoError(t, err)
	require.Equal(t, oldBytes, got)
	got, err = afero.ReadFile(base, primary)
	require.NoError(t, err)
	require.Equal(t, "original primary bytes", string(got))
}
