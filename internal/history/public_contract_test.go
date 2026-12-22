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

func openContractDB(t *testing.T, dsn string) (*database.DB, *database.BatchFileOperationRepository) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return db, database.NewBatchFileOperationRepository(db)
}

func contractReplacementEntry(t *testing.T, dest, backup string, body []byte, seq int64) models.ReplacementEntry {
	t.Helper()
	require.NoError(t, os.WriteFile(backup, body, 0600))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	sum := sha256.Sum256(body)
	return models.ReplacementEntry{Destination: dest, Backup: backup, DestSeq: seq, BackupSize: info.Size(), BackupModUnix: info.ModTime().Unix(), BackupSHA256: hex.EncodeToString(sum[:])}
}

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
	ctx, root := t.Context(), t.TempDir()
	_, repo := openContractDB(t, filepath.Join(t.TempDir(), "history.sqlite"))
	candidates, destinations, backups := make([]models.BatchFileOperation, 2), make([]string, 2), make([]string, 2)
	for i := range candidates {
		destinations[i] = filepath.Join(root, fmt.Sprintf("poster-%d.jpg", i))
		backups[i] = destinations[i] + ".dlbak.0123456789abcdef"
		require.NoError(t, os.WriteFile(destinations[i], []byte("organized"), 0600))
		entry := contractReplacementEntry(t, destinations[i], backups[i], []byte(fmt.Sprintf("owned previous poster %d", i)), int64(i+1))
		entry.Installed = true
		candidates[i] = models.BatchFileOperation{BatchJobID: "snapshot-prune", MovieID: fmt.Sprintf("SNAPSHOT-%d", i), OriginalPath: destinations[i], NewPath: destinations[i], OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}, Replacements: []models.ReplacementEntry{entry}})}
		require.NoError(t, repo.Create(ctx, &candidates[i]))
	}
	beforeSecond, err := repo.FindByID(ctx, candidates[1].ID)
	require.NoError(t, err)
	secondInfo, err := os.Stat(backups[1])
	require.NoError(t, err)
	adapter := &pruneSnapshotRepository{BatchFileOperationRepositoryInterface: repo, candidates: candidates}
	var syntaxErr *json.SyntaxError
	err = history.NewReplacementSweeper(afero.NewOsFs(), adapter).PruneOperationBackups(ctx, candidates)
	require.ErrorAs(t, err, &syntaxErr)
	require.ErrorContains(t, err, fmt.Sprintf("operation %d ledger parse", candidates[1].ID))
	require.Equal(t, 1, adapter.calls)
	require.NoFileExists(t, backups[0])
	first, err := repo.FindByID(ctx, candidates[0].ID)
	require.NoError(t, err)
	ledger, err := models.ParseGeneratedFiles(first.GeneratedFiles)
	require.NoError(t, err)
	require.Empty(t, ledger.Replacements)
	afterSecond, err := repo.FindByID(ctx, candidates[1].ID)
	require.NoError(t, err)
	require.Equal(t, beforeSecond, afterSecond)
	secondAfter, err := os.Stat(backups[1])
	require.NoError(t, err)
	require.True(t, os.SameFile(secondInfo, secondAfter))
	for _, dest := range destinations {
		got, readErr := os.ReadFile(dest)
		require.NoError(t, readErr)
		require.Equal(t, "organized", string(got))
		release, claimErr := fsutil.AcquireReplacementBusy(afero.NewOsFs(), dest)
		require.NoError(t, claimErr)
		release()
	}
}

const (
	crossProcessUndoDB    = "JAVINIZER_TEST_UNDO_TERMINAL_DB"
	crossProcessUndoBatch = "cross-process-terminal-contract"
)

type terminalUndoReceipt struct {
	output                          string
	pid                             int
	err                             error
	row                             *models.BatchFileOperation
	restoredPrimary, restoredPoster os.FileInfo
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
	require.True(t, result.Succeeded == 1 && result.Failed == 0 && result.Skipped == 0)
	t.Logf("independent Undo winner pid=%d succeeded=%d", os.Getpid(), result.Succeeded)
}

func TestUndoCrossProcessTerminalWinnerStopsStalePrimaryReplay(t *testing.T) {
	ctx, dbPath, root := t.Context(), filepath.Join(t.TempDir(), "history.sqlite"), t.TempDir()
	_, repo := openContractDB(t, dbPath)
	source, installed := filepath.Join(root, "incoming", "movie.mp4"), filepath.Join(root, "library", "movie", "movie.mp4")
	poster := filepath.Join(filepath.Dir(installed), "poster.jpg")
	backup := poster + ".dlbak.0123456789abcdef"
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0700))
	require.NoError(t, os.MkdirAll(filepath.Dir(installed), 0700))
	primaryBytes, posterBytes := []byte("owned primary bytes to restore"), []byte("owned previous poster bytes")
	require.NoError(t, os.WriteFile(installed, primaryBytes, 0600))
	require.NoError(t, os.WriteFile(poster, []byte("replacement poster bytes"), 0600))
	entry := contractReplacementEntry(t, poster, backup, posterBytes, 1)
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(backup, stamp, stamp))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	entry.Installed, entry.BackupModUnix = true, info.ModTime().Unix()
	retain := true
	op := &models.BatchFileOperation{BatchJobID: crossProcessUndoBatch, MovieID: "TERMINAL-001", OriginalPath: source, NewPath: installed, OriginalDirPath: filepath.Dir(source), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{filepath.Dir(installed)}, UndoRetention: &retain, Replacements: []models.ReplacementEntry{entry}})}
	require.NoError(t, repo.Create(ctx, op))
	childCoverage := t.TempDir()
	gated := &terminalUndoBoundaryRepo{BatchFileOperationRepositoryInterface: repo, id: op.ID, receipt: make(chan terminalUndoReceipt, 1)}
	gated.finishOtherProcess = func(parent context.Context) terminalUndoReceipt {
		childCtx, cancel := context.WithTimeout(parent, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestUndoCrossProcessTerminalHelper$", "-test.v", "-test.timeout=20s")
		var env []string
		for _, e := range os.Environ() {
			if !strings.HasPrefix(e, crossProcessUndoDB+"=") && !strings.HasPrefix(e, "GOCOVERDIR=") {
				env = append(env, e)
			}
		}
		cmd.Env = append(env, crossProcessUndoDB+"="+dbPath, "GOCOVERDIR="+childCoverage)
		output, err := cmd.CombinedOutput()
		receipt := terminalUndoReceipt{output: string(output), err: err}
		if cmd.Process != nil {
			receipt.pid = cmd.Process.Pid
		}
		if err == nil {
			receipt.row, receipt.err = repo.FindByID(parent, op.ID)
		}
		if receipt.err == nil {
			receipt.restoredPrimary, receipt.err = os.Stat(source)
		}
		if receipt.err == nil {
			receipt.restoredPoster, receipt.err = os.Stat(poster)
		}
		return receipt
	}
	result, err := history.NewReverter(afero.NewOsFs(), gated).RevertBatch(ctx, op.BatchJobID)
	require.NoError(t, err)
	require.True(t, gated.fired.Load())
	receipt := <-gated.receipt
	require.NoError(t, receipt.err)
	require.NotEqual(t, os.Getpid(), receipt.pid)
	require.Contains(t, receipt.output, "independent Undo winner")
	require.True(t, result.Total == 1 && result.Succeeded == 0 && result.Failed == 1 && result.Skipped == 0)
	require.Equal(t, history.ErrBatchAlreadyReverted.Error(), result.Outcomes[0].Error)
	row, err := repo.FindByID(ctx, op.ID)
	require.NoError(t, err)
	require.Equal(t, receipt.row, row)
	require.True(t, row.RevertStatus == models.RevertStatusReverted && row.RevertedAt != nil)
	for path, want := range map[string][]byte{source: primaryBytes, poster: posterBytes} {
		got, err := os.ReadFile(path)
		require.True(t, err == nil && bytes.Equal(want, got))
	}
	primaryInfo, err := os.Stat(source)
	require.NoError(t, err)
	posterInfo, err := os.Stat(poster)
	require.NoError(t, err)
	require.True(t, os.SameFile(receipt.restoredPrimary, primaryInfo) && os.SameFile(receipt.restoredPoster, posterInfo))
	for _, path := range []string{installed, backup} {
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	retry, err := history.NewReverter(afero.NewOsFs(), repo).RevertBatch(ctx, op.BatchJobID)
	require.True(t, retry == nil && errors.Is(err, history.ErrBatchAlreadyReverted))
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
	_, repository := openContractDB(t, filepath.Join(t.TempDir(), "history.sqlite"))
	base, root := &afero.OsFs{}, filepath.Join(t.TempDir(), "owned-compensation")
	primary, destination := filepath.Join(root, "movie.mp4"), filepath.Join(root, "poster.jpg")
	backup := destination + ".dlbak.0123456789abcdef"
	require.NoError(t, base.MkdirAll(root, 0700))
	require.NoError(t, afero.WriteFile(base, primary, []byte("original primary bytes"), 0600))
	oldBytes := []byte("previous poster bytes")
	entry := contractReplacementEntry(t, destination, backup, oldBytes, 1)
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, base.Chtimes(backup, stamp, stamp))
	info, err := base.Stat(backup)
	require.NoError(t, err)
	entry.BackupModUnix = info.ModTime().Unix()
	retain := true
	op := &models.BatchFileOperation{BatchJobID: "compensation-contract", MovieID: "SYNTH-001", OriginalPath: primary, OriginalDirPath: root, OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Roots: []string{root}, UndoRetention: &retain, Replacements: []models.ReplacementEntry{entry}})}
	require.NoError(t, repository.Create(ctx, op))
	repo := &consumptionFailureRepository{BatchFileOperationRepositoryInterface: repository, backup: backup, fault: errors.New("journal storage write unavailable")}
	fs := &undoQuarantineFailureFS{OsFs: base, destination: destination, deny: true}
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))

	healed, err := history.NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.True(t, err == nil && healed == 0 && repo.failures == 1 && fs.failures == 1)
	require.Equal(t, destination, fs.failedRename[0])
	require.Contains(t, filepath.Base(fs.failedRename[1]), "poster.jpg.dlq.")
	require.Contains(t, logs.String(), "consumption failed AND restore-undo failed")
	for _, path := range []string{destination, backup} {
		got, err := afero.ReadFile(base, path)
		require.True(t, err == nil && bytes.Equal(oldBytes, got))
	}
	row, err := repository.FindByID(ctx, op.ID)
	require.NoError(t, err)
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.True(t, err == nil && len(ledger.Replacements) == 1 && row.RevertStatus == models.RevertStatusApplied)

	repo.fault, fs.deny = nil, false
	healed, err = history.NewReplacementSweeper(fs, repo).Sweep(ctx)
	require.True(t, err == nil && healed == 0)
	retained, err := repository.FindByID(ctx, op.ID)
	require.True(t, err == nil && retained.GeneratedFiles == row.GeneratedFiles)

	result, err := history.NewReverter(fs, repository).RevertBatch(ctx, op.BatchJobID)
	require.True(t, err == nil && result.Succeeded == 1 && result.Failed == 0)
	row, err = repository.FindByID(ctx, op.ID)
	require.NoError(t, err)
	ledger, err = models.ParseGeneratedFiles(row.GeneratedFiles)
	require.True(t, err == nil && row.RevertStatus == models.RevertStatusReverted && len(ledger.Replacements) == 0)
	_, err = base.Stat(backup)
	require.ErrorIs(t, err, os.ErrNotExist)
	got, err := afero.ReadFile(base, destination)
	require.True(t, err == nil && bytes.Equal(oldBytes, got))
}
