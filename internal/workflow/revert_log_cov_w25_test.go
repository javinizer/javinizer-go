package workflow

// POSTER-WRITE-HARDENING codex PR#215 wave-25 coverage —
//
//   - RecordReplacement stamp contract (finding 2): the downloader's
//     set-aside identity facts (size + mtime seconds) land atomically in the
//     same journal write as the entry itself; absent variadic args leave the
//     entry unstamped (legacy shape, byte-identical blobs).
//   - Completion-side error legs: payload resolution and journal failures in
//     the combined transaction must surface and preserve the complete row.

import (
	"context"
	"errors"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func failAtomicCompletion(ctx context.Context, injected error) context.Context {
	return database.WithJournalCompletionColumns(ctx, func() (*database.JournalCompletionColumns, error) {
		columns, err := database.ResolveJournalCompletionColumns(ctx)
		if err != nil || columns == nil {
			return columns, err
		}
		return nil, injected
	})
}

func newW25FailNonJournalRepo(repo database.BatchFileOperationRepositoryInterface, err error) database.BatchFileOperationRepositoryInterface {
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdateNonJournalFields: func(context.Context, *models.BatchFileOperation) error {
			return err
		},
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			return repo.UpdateJournalInTx(failAtomicCompletion(ctx, err), id, fn)
		},
	}
}

func newW25FailJournalRepo(repo database.BatchFileOperationRepositoryInterface, err error) database.BatchFileOperationRepositoryInterface {
	return &hookJournalRepo{
		BatchFileOperationRepositoryInterface: repo,
		onUpdateNonJournalFields: func(context.Context, *models.BatchFileOperation) error {
			return err
		},
		onUpdateJournalInTx: func(context.Context, uint, database.JournalUpdateFn) error {
			return err
		},
	}
}

// Finding 2: the stamped facts land IN the same journal write and read back
// verbatim — history's removal gate consumes exactly these numbers.
func TestRevertLogW25_RecordReplacementStampsBackupFacts(t *testing.T) {
	db, repo, rl := newP3RecorderHarness(t, ":memory:")
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	opID := beginP3Op(t, rl, "W25STAMP-1")
	dest := "/dst/W25STAMP-1/poster.jpg"
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, dest+".b",
		models.ReplacementBackupFacts{Size: 4321, ModUnix: 1_700_000_007}))

	gf := p3Ledger(t, repo, opID)
	require.Len(t, gf.Replacements, 1)
	require.Equal(t, int64(4321), gf.Replacements[0].BackupSize,
		"the size stamp round-trips through the persisted journal")
	require.Equal(t, int64(1_700_000_007), gf.Replacements[0].BackupModUnix,
		"the mtime stamp round-trips through the persisted journal")
	require.True(t, gf.Replacements[0].BackupFactsStamped())

	// The omission contract: no facts argument leaves the entry unstamped —
	// pre-wave-25 blobs stay byte-identical (both fields omitempty).
	require.NoError(t, rl.RecordReplacement(ctx, opID, dest, dest+".c"))
	gf = p3Ledger(t, repo, opID)
	require.Len(t, gf.Replacements, 2)
	require.False(t, gf.Replacements[1].BackupFactsStamped(), "variadic omission records a legacy-shape entry")
	legacyBlob := models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{gf.Replacements[1]}})
	require.NotContains(t, legacyBlob, "backup_size",
		"unstamped entries serialize without the backup_size key")
	require.NotContains(t, legacyBlob, "backup_mod_unix",
		"unstamped entries serialize without the backup_mod_unix key")
}

func TestRevertLogW25_PersistFailureSurfaces(t *testing.T) {
	cases := []struct {
		name     string
		movieID  string
		sentinel string
		wrapRepo func(database.BatchFileOperationRepositoryInterface, error) database.BatchFileOperationRepositoryInterface
		invoke   func(RevertLog, context.Context, OperationID) error
		wantMsg  string
	}{
		{
			name:     "complete_nil_result",
			movieID:  "W25CNF-1",
			sentinel: "w25 column store wedged",
			wrapRepo: newW25FailNonJournalRepo,
			invoke:   func(rl RevertLog, ctx context.Context, id OperationID) error { return rl.Complete(ctx, id, nil) },
			wantMsg:  "w25 column store wedged",
		},
		{
			name:     "complete_post_apply",
			movieID:  "W25CPA-1",
			sentinel: "w25 column store wedged",
			wrapRepo: newW25FailNonJournalRepo,
			invoke: func(rl RevertLog, ctx context.Context, id OperationID) error {
				return rl.Complete(ctx, id, &ApplyResult{Movie: &models.Movie{ID: "W25CPA-1"}})
			},
			wantMsg: "w25 column store wedged",
		},
		{
			name:     "complete_failed_nil_result",
			movieID:  "W25CFN-1",
			sentinel: "w25 column store wedged",
			wrapRepo: newW25FailNonJournalRepo,
			invoke:   func(rl RevertLog, ctx context.Context, id OperationID) error { return rl.CompleteFailed(ctx, id, nil) },
			wantMsg:  "w25 column store wedged",
		},
		{
			name:     "complete_failed_journal_merge",
			movieID:  "W25CFJ-1",
			sentinel: "w25 journal store wedged",
			wrapRepo: newW25FailJournalRepo,
			invoke: func(rl RevertLog, ctx context.Context, id OperationID) error {
				return rl.CompleteFailed(ctx, id, &ApplyResult{Movie: &models.Movie{ID: "W25CFJ-1"}})
			},
			wantMsg: "persist journal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, repo, _ := newP3RecorderHarness(t, ":memory:")
			defer func() { _ = db.Close() }()
			ctx := context.Background()

			opID := beginP3Op(t, newP3RecorderLog(t, repo), tc.movieID)
			sentinel := errors.New(tc.sentinel)
			broken := NewDBRevertLog(tc.wrapRepo(repo, sentinel),
				NewRevertLogConfig(true, nil), "job-w25", afero.NewMemMapFs(), nil, nil)
			before, readErr := repo.FindByID(ctx, uintFromOpID(t, opID))
			require.NoError(t, readErr)
			err := tc.invoke(broken, ctx, opID)
			require.ErrorIs(t, err, sentinel)
			after, readErr := repo.FindByID(ctx, uintFromOpID(t, opID))
			require.NoError(t, readErr)
			require.Equal(t, before, after, "failed atomic completion preserves journal, metadata and timestamps")
			require.Contains(t, err.Error(), tc.wantMsg)
		})
	}
}

// newP3RecorderLog builds a healthy dbRevertLog on the handed repo so a test
// can Begin a row before swapping in a failing wrapper.
func newP3RecorderLog(t *testing.T, repo *database.BatchFileOperationRepository) RevertLog {
	t.Helper()
	return NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "job-w25", afero.NewMemMapFs(), nil, nil)
}
