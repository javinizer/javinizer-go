package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

var errDurableJournalTest = errors.New("synthetic pragma failure")
var errW15BOracle = errors.New("w15b injected query failure")

func seedJob(t *testing.T, db *DB, id string, status models.JobStatus, started time.Time) *models.Job {
	t.Helper()
	j := &models.Job{ID: id, Status: status, Files: "[]", Results: "initial", StartedAt: started}
	if status == models.JobStatusOrganized {
		j.OrganizedAt = &started
	}
	require.NoError(t, NewJobRepository(db).Create(t.Context(), j))
	return j
}

func seedJournalRow(t *testing.T, repo *BatchFileOperationRepository, gf models.GeneratedFilesJSON) *models.BatchFileOperation {
	t.Helper()
	op := &models.BatchFileOperation{BatchJobID: "job-journal-tx", MovieID: "TX-001", OriginalPath: "/src/tx.mkv", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(gf)}
	require.NoError(t, repo.Create(t.Context(), op))
	return op
}

func seedDestRow(t *testing.T, repo *BatchFileOperationRepository, movieID, dest string, seq int64) uint {
	t.Helper()
	op := &models.BatchFileOperation{
		BatchJobID: "job-w8-sep", MovieID: movieID, OriginalPath: "/src/" + movieID + ".mkv", NewPath: "/lib/" + movieID + ".mkv",
		OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: dest, Backup: dest + ".dlbak.0123456789abcdef", DestSeq: seq}}}),
	}
	require.NoError(t, repo.Create(t.Context(), op))
	return op.ID
}

func seedBackupCandidate(t *testing.T, repo *BatchFileOperationRepository, raw string) uint {
	t.Helper()
	op := &models.BatchFileOperation{BatchJobID: "candidate-test", OriginalPath: "/source", NewPath: "/unrelated/video", NFOSnapshot: strings.Repeat("large nfo snapshot ", 256), GeneratedFiles: raw}
	require.NoError(t, repo.Create(t.Context(), op))
	return op.ID
}

func backupCandidateJSON(backup string) string {
	return models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Backup: backup, Destination: "/unrelated/destination"}}})
}

func TestJobRepository_VersionedSaveEnvelopeAndPruneFence(t *testing.T) {
	ctx := context.Background()
	t.Run("versioned upsert and nil validation", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		require.Error(t, repo.Update(ctx, nil))
		require.Error(t, repo.Upsert(ctx, nil))
		job := &models.Job{ID: "versioned-upsert", Status: models.JobStatusOrganized, Files: "[]", StartedAt: time.Now().UTC()}
		require.NoError(t, repo.Upsert(ctx, job))
		require.Zero(t, job.PruneVersion)
		loaded, err := repo.FindByID(ctx, job.ID)
		require.NoError(t, err)
		require.NoError(t, repo.Upsert(ctx, loaded))
		require.Equal(t, uint64(1), loaded.PruneVersion)
		cCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		fired := false
		registerTableCallbackAt(t, db, "update", "jobs", true, func(*gorm.DB) {
			if !fired {
				fired = true
				cancel()
			}
		})
		loaded, err = repo.FindByID(ctx, job.ID)
		require.NoError(t, err)
		require.Error(t, repo.Upsert(cCtx, loaded))
	})
	t.Run("stale envelope and generation CAS", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		job := seedJob(t, db, "p6-versioned-save-stale", models.JobStatusRunning, time.Now().UTC())
		preserveDurableEnvelopeColumns(&models.Job{}, &models.Job{})
		applyPlan, now := `{"phase":"apply"}`, time.Now().UTC()
		require.NoError(t, db.Model(&models.Job{}).Where("id = ?", job.ID).Updates(map[string]any{"apply_plan": applyPlan, "completed_at": now, "organized_at": now, "reverted_at": now}).Error)
		acc := *job
		acc.Results = "accepted-envelope"
		gen, err := repo.CommitEnvelope(ctx, &acc, 0)
		require.NoError(t, err)
		require.Equal(t, uint64(1), gen)
		stale := *job
		stale.Status, stale.Completed, stale.Results = models.JobStatusReverted, 99, "stale"
		require.ErrorIs(t, repo.Update(ctx, &stale), ErrStaleEnvelopeGeneration)
		require.ErrorIs(t, repo.Upsert(ctx, &stale), ErrStaleEnvelopeGeneration)
		_, err = repo.CommitEnvelope(ctx, &stale, 0)
		require.ErrorIs(t, err, ErrStaleEnvelopeGeneration)
		_, err = repo.CommitEnvelope(ctx, &stale, 99)
		require.ErrorIs(t, err, ErrStaleEnvelopeGeneration)
		loaded, err := repo.FindByID(ctx, job.ID)
		require.NoError(t, err)
		require.Equal(t, uint64(1), loaded.EnvelopeGeneration)
		require.Equal(t, "accepted-envelope", loaded.Results)
		valid := *loaded
		valid.Status, valid.Completed, valid.Results = models.JobStatusReverted, 7, "ignored"
		require.NoError(t, repo.Update(ctx, &valid))
		loaded, _ = repo.FindByID(ctx, job.ID)
		require.Equal(t, uint64(2), loaded.EnvelopeGeneration)
		require.Equal(t, "accepted-envelope", loaded.Results)
		require.Equal(t, models.JobStatusReverted, loaded.Status)
		same := *loaded
		same.Status, same.Results = models.JobStatusRunning, "ignored2"
		require.NoError(t, repo.Upsert(ctx, &same))
		loaded, _ = repo.FindByID(ctx, job.ID)
		require.Equal(t, uint64(3), loaded.EnvelopeGeneration)
		require.Equal(t, "accepted-envelope", loaded.Results)
	})
	t.Run("save and commit envelope error branches", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		job := seedJob(t, db, "p6-save-fail", models.JobStatusRunning, time.Now().UTC())
		updates := 0
		rem := registerTableCallback(t, db, "update", "jobs", func(tx *gorm.DB) {
			if updates++; updates == 2 {
				_ = tx.AddError(context.Canceled)
			}
		})
		cand := *job
		cand.Status = models.JobStatusCompleted
		require.ErrorIs(t, repo.Update(ctx, &cand), context.Canceled)
		rem()
		require.Zero(t, cand.EnvelopeGeneration)
		remCreate := registerTableCallback(t, db, "create", "jobs", func(tx *gorm.DB) { _ = tx.AddError(context.Canceled) })
		require.ErrorIs(t, repo.Update(ctx, &models.Job{ID: "missing-create", Status: models.JobStatusRunning}), context.Canceled)
		remCreate()
		_, err := repo.CommitEnvelope(ctx, nil, 0)
		require.Error(t, err)
		require.NoError(t, db.Model(&models.Job{}).Where("id = ?", job.ID).Update("status", "pruning").Error)
		_, err = repo.CommitEnvelope(ctx, &cand, 0)
		require.ErrorIs(t, err, ErrJobPruning)
		require.NoError(t, repo.Delete(ctx, job.ID))
		_, err = repo.CommitEnvelope(ctx, job, 99)
		require.ErrorIs(t, err, ErrNotFound)
		for _, expected := range []uint64{99, 0} {
			db2 := openTestDB(t)
			r2 := NewJobRepository(db2)
			j2 := seedJob(t, db2, fmt.Sprintf("cancel-%d", expected), models.JobStatusRunning, time.Now().UTC())
			cCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			fired := false
			registerTableCallbackAt(t, db2, "update", "jobs", true, func(*gorm.DB) {
				if !fired {
					fired = true
					cancel()
				}
			})
			_, err = r2.CommitEnvelope(cCtx, j2, expected)
			require.ErrorIs(t, err, context.Canceled)
		}
		db3 := openTestDB(t)
		r3 := NewJobRepository(db3)
		j3 := seedJob(t, db3, "status-err", models.JobStatusRunning, time.Now().UTC())
		cCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		registerTableCallback(t, db3, "query", "jobs", func(*gorm.DB) { cancel() })
		j3.EnvelopeGeneration = 99
		require.ErrorIs(t, r3.Update(cCtx, j3), context.Canceled)
		db4 := openTestDB(t)
		r4 := NewJobRepository(db4)
		j4 := seedJob(t, db4, "result-err", models.JobStatusRunning, time.Now().UTC())
		dropTable(t, db4, "jobs")
		_, err = r4.CommitEnvelope(ctx, j4, 0)
		require.Error(t, err)
	})
	t.Run("list by status and phase", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		now := time.Now()
		for _, j := range []*models.Job{
			{ID: "lbp-apply", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{},"current_phase":"apply"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now},
			{ID: "lbp-scrape", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{},"current_phase":"scrape"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-time.Minute)},
			{ID: "lbp-legacy", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{}}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-2 * time.Minute)},
			{ID: "lbp-empty", Status: models.JobStatusRunning, Files: "[]", Results: "", Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-3 * time.Minute)},
			{ID: "lbp-corrupt", Status: models.JobStatusRunning, Files: "[]", Results: "not-json{", Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-4 * time.Minute)},
			{ID: "lbp-org", Status: models.JobStatusOrganized, Files: "[]", Results: `{"domain":{},"current_phase":"scrape"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(time.Minute)},
		} {
			require.NoError(t, repo.Create(ctx, j))
		}
		got, err := repo.ListByStatus(ctx, "running", 1)
		require.NoError(t, err)
		require.Len(t, got, 1)
		got, _ = repo.ListByStatus(ctx, "running", 0)
		assert.Len(t, got, 5)
		got, _ = repo.ListByStatusAndPhase(ctx, "running", "scrape", 1)
		require.Len(t, got, 1)
		assert.Equal(t, "lbp-scrape", got[0].ID)
		got, _ = repo.ListByStatusAndPhase(ctx, "running", "scrape", 0)
		assert.Len(t, got, 4)
		got, _ = repo.ListByStatusAndPhase(ctx, "running", "", 0)
		assert.Len(t, got, 5)
		got, _ = repo.ListByStatusAndPhase(ctx, "", "scrape", 0)
		assert.Len(t, got, 5)
		got, _ = repo.ListByStatusAndPhase(ctx, "", "apply", 0)
		assert.Len(t, got, 1)
		cCtx := canceledCtx(t)
		_, err = repo.ListByStatusAndPhase(cCtx, "running", "scrape", 0)
		require.ErrorContains(t, err, "jobs by status and phase")
		_, err = repo.ListByStatus(cCtx, "running", 0)
		require.ErrorContains(t, err, "jobs by status")
	})
}

func TestJobRepository_DeleteOrganizedOlderThanAndRetention(t *testing.T) {
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	t.Run("error paths", func(t *testing.T) {
		require.NoError(t, NewJobRepository(openTestDB(t)).DeleteOrganizedOlderThan(ctx, time.Now().UTC()))
		db := openTestDB(t)
		jr, or := NewJobRepository(db), NewBatchFileOperationRepository(db)
		j := seedJob(t, db, "org-trig-fail", models.JobStatusOrganized, old)
		op := &models.BatchFileOperation{BatchJobID: j.ID, OriginalPath: "/t/s", NewPath: "/t/d", OperationType: models.OperationTypeMove}
		require.NoError(t, or.Create(ctx, op))
		failTrigger(t, db, "fail_org_job_del", "BEFORE DELETE", "jobs")
		require.ErrorContains(t, jr.DeleteOrganizedOlderThan(ctx, cutoff), "delete organized jobs")
		_, err := or.FindByID(ctx, op.ID)
		require.NoError(t, err)
		db2 := openTestDB(t)
		jr2 := NewJobRepository(db2)
		seedJob(t, db2, "org-op-lookup", models.JobStatusOrganized, old)
		dropTable(t, db2, "batch_file_operations")
		require.ErrorContains(t, jr2.DeleteOrganizedOlderThan(ctx, time.Now().UTC()), "find organized job operations")
		db3 := openTestDB(t)
		jr3, or3 := NewJobRepository(db3), NewBatchFileOperationRepository(db3)
		seedJob(t, db3, "org-op-del", models.JobStatusOrganized, old)
		require.NoError(t, or3.Create(ctx, &models.BatchFileOperation{BatchJobID: "org-op-del", OriginalPath: "/s", NewPath: "/d"}))
		failTrigger(t, db3, "fail_op_del", "BEFORE DELETE", "batch_file_operations")
		require.ErrorContains(t, jr3.DeleteOrganizedOlderThan(ctx, cutoff), "delete organized job operations")
		db4 := openTestDB(t)
		jr4, or4 := NewJobRepository(db4), NewBatchFileOperationRepository(db4)
		seedJob(t, db4, "org-hook-req", models.JobStatusOrganized, old)
		require.NoError(t, or4.Create(ctx, &models.BatchFileOperation{BatchJobID: "org-hook-req", GeneratedFiles: backupCandidateJSON("/hr/d.dlbak.a")}))
		require.ErrorContains(t, jr4.DeleteOrganizedOlderThan(ctx, cutoff), "cleanup hook is not configured")
		assert.True(t, hasReplacementLedger([]models.BatchFileOperation{{GeneratedFiles: `{"Replacements":[{"backup":"/x"}]}`}}))
		assert.True(t, hasReplacementLedger([]models.BatchFileOperation{{GeneratedFiles: "not-json"}}))
		db5 := openTestDB(t)
		seedJob(t, db5, "org-claim-query", models.JobStatusOrganized, old)
		injectDBError(t, db5, "query", "jobs", 1)
		require.ErrorContains(t, NewJobRepository(db5).DeleteOrganizedOlderThan(ctx, cutoff), "find organized jobs")
	})
	t.Run("version fence diagnostics and batching", func(t *testing.T) {
		db := openTestDB(t)
		jr, or := NewJobRepository(db), NewBatchFileOperationRepository(db)
		j := seedJob(t, db, "org-fence", models.JobStatusOrganized, old)
		op := &models.BatchFileOperation{BatchJobID: j.ID, OriginalPath: "/f/s", NewPath: "/f/d"}
		require.NoError(t, or.Create(ctx, op))
		jr.SetOrganizedJobPruneHook(func(hCtx context.Context, _ []models.BatchFileOperation) error {
			curJ, _ := jr.FindByID(hCtx, j.ID)
			curOp, _ := or.FindByID(hCtx, op.ID)
			curOp.NewPath = "/concurrent"
			errs := []error{
				jr.Update(hCtx, curJ), or.Update(ctx, curOp),
				or.Create(ctx, &models.BatchFileOperation{BatchJobID: j.ID, OriginalPath: "/c", NewPath: "/cd"}),
				or.CreateBatch(ctx, []*models.BatchFileOperation{{BatchJobID: j.ID, OriginalPath: "/n", NewPath: "/nd"}}),
				or.UpdateJournalInTx(ctx, op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
					return models.GeneratedFilesJSON{}, true, nil
				}),
				or.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted), or.UpdateNonJournalFields(ctx, curOp),
			}
			for _, e := range errs {
				require.ErrorIs(t, e, ErrJobPruning)
			}
			return errors.Join(errs...)
		})
		require.ErrorIs(t, jr.DeleteOrganizedOlderThan(ctx, cutoff), ErrJobPruning)
		gotJ, _ := jr.FindByID(ctx, j.ID)
		require.Equal(t, pruningJobStatus, gotJ.Status)
		mustExec(t, db, "UPDATE jobs SET status = ? WHERE id = ?", models.JobStatusOrganized, j.ID)
		require.NoError(t, ensureOperationWritable(db.DB, 99999))
		mustExec(t, db, "UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, j.ID)
		require.ErrorIs(t, ensureOperationWritable(db.DB, op.ID), ErrJobPruning)
		dropTable(t, db, "batch_file_operations")
		require.Error(t, ensureOperationWritable(db.DB, op.ID))
		dropTable(t, db, "jobs")
		require.Error(t, ensureJobWritable(db.DB, j.ID))
		db2 := openTestDB(t)
		jr2 := NewJobRepository(db2)
		for i := 0; i < 401; i++ {
			seedJob(t, db2, fmt.Sprintf("batch-%03d", i), models.JobStatusOrganized, old)
		}
		require.NoError(t, jr2.DeleteOrganizedOlderThan(ctx, cutoff))
		left, err := jr2.List(ctx)
		require.NoError(t, err)
		require.Empty(t, left)
	})
	t.Run("primary undo retention and release fault", func(t *testing.T) {
		db := openTestDB(t)
		jr, or := NewJobRepository(db), NewBatchFileOperationRepository(db)
		for i := 0; i < 202; i++ {
			id := fmt.Sprintf("retention-%d", i)
			seedJob(t, db, id, models.JobStatusOrganized, old)
			raw := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})
			if i == 0 {
				raw = `{"primary_undo":`
			} else if i == 201 {
				raw = ""
			}
			mustCreate(t, db, &models.BatchFileOperation{BatchJobID: id, OperationType: models.OperationTypeMove, GeneratedFiles: raw, RevertStatus: models.RevertStatusApplied}, &models.BatchFileOperation{BatchJobID: id, OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusApplied})
		}
		require.NoError(t, jr.DeleteOrganizedOlderThan(ctx, cutoff))
		require.EqualValues(t, 201, mustCount(t, db, &models.Job{}))
		require.EqualValues(t, 402, mustCount(t, db, &models.BatchFileOperation{}))
		require.Zero(t, mustCount(t, db, &models.Job{}, "status != ?", models.JobStatusOrganized))
		db2 := openTestDB(t)
		j := seedJob(t, db2, "release-fault", models.JobStatusOrganized, old)
		op := &models.BatchFileOperation{BatchJobID: j.ID, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})}
		require.NoError(t, NewBatchFileOperationRepository(db2).Create(ctx, op))
		failTrigger(t, db2, "undo_release_fault", "BEFORE UPDATE OF status", "jobs", "synthetic release failure")
		require.ErrorContains(t, NewJobRepository(db2).DeleteOrganizedOlderThan(ctx, cutoff), "synthetic release failure")
		found, err := NewJobRepository(db2).FindByID(ctx, j.ID)
		require.NoError(t, err)
		require.Equal(t, models.JobStatusOrganized, found.Status)
		_ = or
	})
}

func TestBatchFileOperationRepository_QueriesDestinationsAndCandidates(t *testing.T) {
	ctx := context.Background()
	t.Run("basic queries and malformed ledgers", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewBatchFileOperationRepository(db)
		ops := []*models.BatchFileOperation{
			{BatchJobID: "batch-1", MovieID: "ABC-010", OriginalPath: "/orig/1.mp4", NewPath: "/new/1.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied},
			{BatchJobID: "batch-1", MovieID: "ABC-011", OriginalPath: "/orig/2.mp4", NewPath: "/new/2.mp4", OperationType: models.OperationTypeCopy, RevertStatus: models.RevertStatusApplied},
			{BatchJobID: "batch-1", MovieID: "ABC-012", OriginalPath: "/orig/3.mp4", NewPath: "/new/3.mp4", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusReverted},
		}
		require.NoError(t, repo.CreateBatch(ctx, ops))
		all, _ := repo.FindByBatchJobID(ctx, "batch-1")
		assert.Len(t, all, 3)
		applied, _ := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
		assert.Len(t, applied, 2)
		reverted, _ := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusReverted)
		assert.Len(t, reverted, 1)
		failed, _ := repo.FindByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusFailed)
		assert.Empty(t, failed)
		cnt, _ := repo.CountByBatchJobID(ctx, "batch-1")
		assert.EqualValues(t, 3, cnt)
		cnt, _ = repo.CountByBatchJobID(ctx, "missing")
		assert.Zero(t, cnt)
		cnt, _ = repo.CountByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusApplied)
		assert.EqualValues(t, 2, cnt)
		cnt, _ = repo.CountByBatchJobIDAndRevertStatus(ctx, "batch-1", models.RevertStatusReverted)
		assert.EqualValues(t, 1, cnt)
		mustCreate(t, db,
			&models.BatchFileOperation{BatchJobID: "mal", MovieID: "MALFORMED", GeneratedFiles: `{"replacements":[{"destination":"/cov-w1c/poster.jpg","backup":`, RevertStatus: models.RevertStatusApplied},
			&models.BatchFileOperation{BatchJobID: "mal", MovieID: "EMPTY", GeneratedFiles: `{"replacements":[]}`, RevertStatus: models.RevertStatusApplied},
			&models.BatchFileOperation{BatchJobID: "mal", MovieID: "VALID", GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/cov-w1c/valid.jpg", Backup: "/cov-w1c/valid.jpg.bak", DestSeq: 1}}}), RevertStatus: models.RevertStatusApplied},
		)
		destRows, err := repo.FindOperationsByDestination(ctx, "/cov-w1c/poster.jpg")
		require.NoError(t, err)
		require.Empty(t, destRows)
		repRows, err := repo.FindOperationsWithReplacements(ctx)
		require.NoError(t, err)
		require.Len(t, repRows, 1)
		require.Equal(t, "VALID", repRows[0].MovieID)
		hr := NewHistoryRepository(db)
		require.NoError(t, hr.Create(ctx, &models.History{MovieID: "NO-BATCH", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}))
		hRes, err := hr.FindByBatchJobID(ctx, "missing-batch")
		require.NoError(t, err)
		assert.Empty(t, hRes)
		require.NoError(t, db.Close())
		_, err = repo.FindOperationsWithReplacements(ctx)
		require.Error(t, err)
		_, err = repo.FindOperationsByDestination(ctx, "/x")
		require.Error(t, err)
		_, err = repo.FindOperationsWithLedger(ctx)
		require.Error(t, err)
	})
	t.Run("windows json escaping and unicode case fold", func(t *testing.T) {
		prevSep, prevProbe := fsutil.PathBackslashesAreSeparators, fsutil.CaseSensitiveProbe
		fsutil.PathBackslashesAreSeparators = true
		fsutil.CaseSensitiveProbe = func(string) (bool, error) { return false, nil }
		fsutil.ResetCaseSensitivityCache()
		t.Cleanup(func() {
			fsutil.PathBackslashesAreSeparators, fsutil.CaseSensitiveProbe = prevSep, prevProbe
			fsutil.ResetCaseSensitivityCache()
		})
		db := openTestDB(t)
		repo := NewBatchFileOperationRepository(db)
		id := seedDestRow(t, repo, "W9-UAUT", `D:\Media\Ä.jpg`, 11)
		decoy := seedDestRow(t, repo, "W9-UDECOY", `D:\Media\Poster.jpg`, 99)
		require.Nil(t, destinationLikePatterns("D:/Media/ä.jpg"))
		cands, err := repo.findDestinationCandidates(ctx, "D:/Media/ä.jpg")
		require.NoError(t, err)
		require.Len(t, cands, 2)
		assert.ElementsMatch(t, []uint{id, decoy}, []uint{cands[0].ID, cands[1].ID})
		rows, err := repo.FindOperationsByDestination(ctx, "D:/Media/ä.jpg")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, id, rows[0].ID)
		seedDestRow(t, repo, "ABC-001", `D:\media\library\ABC-001\poster.jpg`, 1)
		hits, err := repo.FindOperationsByDestination(ctx, `D:\media\library\ABC-001\poster.jpg`)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		misses, err := repo.FindOperationsByDestination(ctx, `D:\media\library\ABC-001\poster2.jpg`)
		require.NoError(t, err)
		require.Empty(t, misses)
		mustExec(t, db, "ALTER TABLE batch_file_operations DROP COLUMN new_path")
		_, err = repo.findDestinationCandidates(ctx, "/lib/err.mkv")
		require.Error(t, err)
		_, err = repo.FindOperationsByDestination(ctx, "/lib/err.mkv")
		require.Error(t, err)
	})
	t.Run("create update statement errors and missing job", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewBatchFileOperationRepository(db)
		jr := seedJob(t, db, "w248-upd-gone", models.JobStatusOrganized, time.Now().UTC().Add(-48*time.Hour))
		op := &models.BatchFileOperation{BatchJobID: jr.ID, OriginalPath: "/ug/src", NewPath: "/ug/dst"}
		require.NoError(t, repo.Create(ctx, op))
		require.NoError(t, NewJobRepository(db).DeleteOrganizedOlderThan(ctx, time.Now().UTC().Add(-24*time.Hour)))
		require.ErrorIs(t, repo.Update(ctx, op), ErrNotFound)
		assert.Zero(t, mustCount(t, db, &models.BatchFileOperation{}, "batch_job_id = ?", jr.ID))
		require.ErrorIs(t, repo.Update(ctx, &models.BatchFileOperation{ID: 424242, BatchJobID: "ghost"}), ErrNotFound)
		require.ErrorIs(t, repo.Update(ctx, &models.BatchFileOperation{ID: 434343}), ErrNotFound)
		dropTable(t, db, "batch_file_operations")
		_, err := repo.CountNoOpByBatchJobIDs(ctx, []string{"batch-1"})
		assert.Error(t, err)
		require.NoError(t, repo.CreateBatch(ctx, nil))
		require.ErrorContains(t, repo.CreateBatch(ctx, []*models.BatchFileOperation{{BatchJobID: "b"}}), "create batch file operation")
		require.ErrorContains(t, repo.Create(ctx, &models.BatchFileOperation{BatchJobID: "b"}), "create batch file operation")
		err = repo.Update(ctx, &models.BatchFileOperation{ID: 1, BatchJobID: "b"})
		require.ErrorContains(t, err, "update batch file operation")
		assert.NotErrorIs(t, err, ErrJobPruning)
		assert.NotErrorIs(t, err, ErrNotFound)
	})
	t.Run("backup candidates projection nonce and budget", func(t *testing.T) {
		repo := NewBatchFileOperationRepository(openTestDB(t))
		firstRaw, secondRaw := backupCandidateJSON("/first.dlbak.0123456789abcdef"), backupCandidateJSON("/second.dlbak.fedcba9876543210")
		firstID, secondID := seedBackupCandidate(t, repo, firstRaw), seedBackupCandidate(t, repo, secondRaw)
		seedBackupCandidate(t, repo, "")
		for _, name := range []string{"/x.dlbak.0123456789abcdeg", "/x.dlbak.0123456789abcdef.", "/x.dlbak.short", "/x.dlbak.0123456789abcdef.bad-ordinal", "/x.dlbak.0123456789abcdef.1.quarantine", "/x.dlbak.0123456789abcdef/.."} {
			require.Empty(t, replacementBackupNonce(name))
			rows, err := repo.FindReplacementBackupCandidates(t.Context(), name)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			require.Equal(t, firstID, rows[0].ID)
			require.Equal(t, secondID, rows[1].ID)
			require.Empty(t, rows[0].NFOSnapshot)
		}
		require.Equal(t, "0123456789abcdef", replacementBackupNonce("/x.DLBAK.0123456789ABCDEF.F"))
		repo2 := NewBatchFileOperationRepository(openTestDB(t))
		for i := 0; i < 300; i++ {
			seedBackupCandidate(t, repo2, backupCandidateJSON(fmt.Sprintf("/old/%d.nfo.dlbak.%016x.1", i, i+1)))
		}
		const target = "/current.nfo.dlbak.abcdef0123456789.2"
		id := seedBackupCandidate(t, repo2, backupCandidateJSON(target))
		queries := 0
		registerTableCallbackAt(t, repo2.GetDB(), "query", "", true, func(tx *gorm.DB) {
			queries++
			require.NotContains(t, strings.ToLower(tx.Statement.SQL.String()), "nfo_snapshot")
		})
		rows, err := repo2.FindReplacementBackupCandidates(t.Context(), target)
		require.NoError(t, err)
		require.Equal(t, 1, queries)
		require.Len(t, rows, 1)
		require.Equal(t, id, rows[0].ID)
		rows, err = repo2.FindReplacementBackupCandidates(t.Context(), "/legacy.bak")
		require.NoError(t, err)
		require.Equal(t, 2, queries)
		require.Len(t, rows, 301)
		_, err = repo2.FindReplacementBackupCandidates(canceledCtx(t), "/x.dlbak.0123456789abcdef")
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, repo2.GetDB().Migrator().DropTable(&models.BatchFileOperation{}))
		_, err = repo2.FindReplacementBackupCandidates(t.Context(), "/x.dlbak.0123456789abcdef")
		require.Error(t, err)
	})
}

type stubConnPool struct{}

func (stubConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) {
	return nil, errors.New("stub")
}
func (stubConnPool) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, errors.New("stub")
}
func (stubConnPool) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errors.New("stub")
}
func (stubConnPool) QueryRowContext(context.Context, string, ...any) *sql.Row { return &sql.Row{} }

type w15bOracle struct{ fail func(string) bool }
type w15bFailConn struct {
	driver.Conn
	oracle *w15bOracle
}

func (c *w15bFailConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.oracle.fail != nil && c.oracle.fail(q) {
		return nil, errW15BOracle
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}
func (c *w15bFailConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.oracle.fail != nil && c.oracle.fail(q) {
		return nil, errW15BOracle
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

type w15bFailConnector struct {
	dsn    string
	oracle *w15bOracle
}

func (c *w15bFailConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite3.SQLiteDriver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &w15bFailConn{Conn: conn, oracle: c.oracle}, nil
}
func (c *w15bFailConnector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

type w15bConnPoolWrapper struct{ real *sql.DB }

func (w w15bConnPoolWrapper) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return w.real.PrepareContext(ctx, q)
}
func (w w15bConnPoolWrapper) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return w.real.ExecContext(ctx, q, args...)
}
func (w w15bConnPoolWrapper) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return w.real.QueryContext(ctx, q, args...)
}
func (w w15bConnPoolWrapper) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return w.real.QueryRowContext(ctx, q, args...)
}

func w15bOracleRepo(t *testing.T, wrap bool) (*BatchFileOperationRepository, *w15bOracle) {
	t.Helper()
	oracle := &w15bOracle{}
	dsn := fmt.Sprintf("file:w15b_%d?mode=memory&cache=shared&_busy_timeout=5000", time.Now().UnixNano())
	sqlDB := sql.OpenDB(&w15bFailConnector{dsn: dsn, oracle: oracle})
	t.Cleanup(func() { _ = sqlDB.Close() })
	gdb, err := gorm.Open(&sqlite.Dialector{Conn: sqlDB}, &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent), NowFunc: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	d := &DB{DB: gdb, dsn: dsn, fs: afero.NewOsFs()}
	require.NoError(t, d.RunMigrationsOnStartup(t.Context()))
	if wrap {
		p := w15bConnPoolWrapper{real: sqlDB}
		gdb.ConnPool, gdb.Statement.ConnPool = p, p
	}
	return NewBatchFileOperationRepository(d), oracle
}

func columnGuardDBs(t *testing.T) (*DB, *BatchFileOperationRepository, *BatchFileOperationRepository) {
	t.Helper()
	cfg := &Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "column-guard.sqlite"), LogLevel: "error"}
	db, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	other, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	return db, NewBatchFileOperationRepository(db), NewBatchFileOperationRepository(other)
}

func columnGuardHooks(t *testing.T, db *DB, denyRead bool) *atomic.Int32 {
	t.Helper()
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	var writes atomic.Int32
	cfg := func(install bool) {
		conn, err := sqlDB.Conn(context.Background())
		require.NoError(t, err)
		require.NoError(t, conn.Raw(func(raw any) error {
			n := raw.(*sqlite3.SQLiteConn)
			if !install {
				n.RegisterUpdateHook(nil)
				n.RegisterAuthorizer(nil)
				return nil
			}
			n.RegisterUpdateHook(func(_ int, _, table string, _ int64) {
				if table == "batch_file_operations" {
					writes.Add(1)
				}
			})
			if denyRead {
				n.RegisterAuthorizer(func(action int, table, col, _ string) int {
					if action == sqlite3.SQLITE_READ && table == "batch_file_operations" && col == "generated_files" {
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
			}
			return nil
		}))
		require.NoError(t, conn.Close())
	}
	cfg(true)
	t.Cleanup(func() { cfg(false) })
	return &writes
}

func TestUpdateJournalInTx_AndNonJournalFieldContracts(t *testing.T) {
	ctx := context.Background()
	noop := func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{}, true, nil
	}
	t.Run("journal tx errors and busy contention", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewBatchFileOperationRepository(db)
		called := false
		err := repo.UpdateJournalInTx(ctx, 424242, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			called = true
			return models.GeneratedFilesJSON{}, true, nil
		})
		require.ErrorIs(t, err, ErrNotFound)
		require.False(t, called)
		require.Error(t, repo.UpdateJournalInTx(ctx, 1, nil))
		require.Error(t, NewBatchFileOperationRepository(&DB{DB: &gorm.DB{Config: &gorm.Config{ConnPool: stubConnPool{}}}}).UpdateJournalInTx(ctx, 1, noop))
		dropTable(t, db, "batch_file_operations")
		err = repo.UpdateJournalInTx(ctx, 1, noop)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNotFound)
		db2 := openTestDB(t)
		s2, _ := db2.DB.DB()
		require.NoError(t, s2.Close())
		require.Error(t, NewBatchFileOperationRepository(db2).UpdateJournalInTx(ctx, 1, noop))
		require.ErrorContains(t, NewBatchFileOperationRepository(db2).UpdateNonJournalFields(ctx, &models.BatchFileOperation{BatchJobID: "j"}), "database is closed")
		dsn := filepath.Join(t.TempDir(), "busy.db")
		seed, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
		require.NoError(t, err)
		require.NoError(t, seed.RunMigrationsOnStartup(ctx))
		seedJournalRow(t, NewBatchFileOperationRepository(seed), models.GeneratedFilesJSON{Roots: []string{"/dst/root"}})
		require.NoError(t, seed.Close())
		holder, _ := sql.Open("sqlite3", dsn)
		defer holder.Close()
		hc, _ := holder.Conn(ctx)
		_, _ = hc.ExecContext(ctx, "BEGIN IMMEDIATE")
		defer func() { _, _ = hc.ExecContext(ctx, "ROLLBACK"); _ = hc.Close() }()
		raw, _ := sql.Open("sqlite3", dsn+"?_busy_timeout=0")
		defer raw.Close()
		gdb, _ := gorm.Open(sqlite.Dialector{Conn: raw}, &gorm.Config{})
		err = NewBatchFileOperationRepository(&DB{DB: gdb}).UpdateJournalInTx(ctx, 1, noop)
		var se sqlite3.Error
		require.ErrorAs(t, err, &se)
	})
	t.Run("non-journal oracle faults and stale revert", func(t *testing.T) {
		rWrap, _ := w15bOracleRepo(t, true)
		row := &models.BatchFileOperation{BatchJobID: "j", MovieID: "W15B-001", NewPath: "/dst/lib/W15B-001.mkv", RevertStatus: models.RevertStatusApplied}
		require.ErrorIs(t, rWrap.UpdateNonJournalFields(ctx, row), gorm.ErrInvalidDB)
		require.ErrorContains(t, NewBatchFileOperationRepository(openTestDB(t)).UpdateNonJournalFields(ctx, nil), "must not be nil")
		for _, tc := range []struct{ name, match string }{
			{"begin", "BEGIN IMMEDIATE"}, {"status", "SET revert_status"}, {"reread", "SELECT revert_status FROM"}, {"commit", "COMMIT"},
		} {
			r, oracle := w15bOracleRepo(t, false)
			op := *row
			require.NoError(t, r.Create(ctx, &op))
			if tc.name == "reread" {
				require.NoError(t, r.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))
			}
			oracle.fail = func(q string) bool { return strings.Contains(q, tc.match) }
			mut := op
			mut.NewPath = "/dst/never.mkv"
			if tc.name == "reread" {
				mut.RevertStatus = models.RevertStatusApplied
			}
			require.ErrorIs(t, r.UpdateNonJournalFields(ctx, &mut), errW15BOracle)
			oracle.fail = nil
			stored, _ := r.FindByID(ctx, op.ID)
			if tc.name == "status" {
				require.Equal(t, "/dst/lib/W15B-001.mkv", stored.NewPath)
			} else if tc.name == "reread" {
				require.Equal(t, models.RevertStatusReverted, stored.RevertStatus)
			}
		}
		db := openTestDB(t)
		repo := NewBatchFileOperationRepository(db)
		op := &models.BatchFileOperation{BatchJobID: "stale", MovieID: "W15-STALE", OriginalPath: "/src", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, op))
		stale, _ := repo.FindByID(ctx, op.ID)
		require.NoError(t, repo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted))
		rev, _ := repo.FindByID(ctx, op.ID)
		yr := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
		stale.NewPath, stale.OriginalDirPath, stale.RevertedAt, stale.GeneratedFiles = "/dst/lib/W15-STALE.mkv", "/dst/lib", &yr, `{"roots":["/junk"]}`
		require.ErrorIs(t, repo.UpdateNonJournalFields(ctx, stale), ErrOperationRowReverted)
		got, _ := repo.FindByID(ctx, op.ID)
		require.Equal(t, models.RevertStatusReverted, got.RevertStatus)
		require.WithinDuration(t, rev.RevertedAt.UTC(), got.RevertedAt.UTC(), 2*time.Second)
		require.Equal(t, "/dst/lib/W15-STALE.mkv", got.NewPath)
		require.Empty(t, got.GeneratedFiles)
		idem := *got
		idem.NewPath, idem.RevertedAt = "/dst/lib/W15-IDEM.mkv", nil
		require.NoError(t, repo.UpdateNonJournalFields(ctx, &idem))
		got, _ = repo.FindByID(ctx, op.ID)
		require.Equal(t, "/dst/lib/W15-IDEM.mkv", got.NewPath)
		require.NotNil(t, got.RevertedAt)
	})
	t.Run("non-journal write trigger rollback and missing op", func(t *testing.T) {
		db := openRollbackDB(t)
		seedJob(t, db, "meta", models.JobStatusRunning, time.Now().UTC())
		repo := NewBatchFileOperationRepository(db)
		op := models.BatchFileOperation{BatchJobID: "meta", MovieID: "ORIG", OriginalPath: "/s", NewPath: "/l/orig.mp4", OperationType: models.OperationTypeMove, GeneratedFiles: `{"roots":["/l"]}`, RevertStatus: models.RevertStatusApplied}
		require.NoError(t, repo.Create(ctx, &op))
		orig, _ := repo.FindByID(ctx, op.ID)
		before := dbSnapshot(t, db)
		failTrigger(t, db, "rej_meta", "BEFORE UPDATE OF new_path", "batch_file_operations", "operation metadata rejected")
		in := *orig
		in.MovieID, in.NewPath, in.RevertStatus, in.GeneratedFiles, in.CreatedAt = "CHG", "/l/chg.mp4", models.RevertStatusFailed, `{"roots":["/stale"]}`, orig.CreatedAt.Add(-time.Hour)
		err := repo.UpdateNonJournalFields(ctx, &in)
		require.ErrorContains(t, err, "update non-journal fields")
		requireTriggerErr(t, err, "operation metadata rejected")
		require.Equal(t, before, dbSnapshot(t, db))
		mustExec(t, db, "DROP TRIGGER rej_meta")
		require.NoError(t, repo.UpdateNonJournalFields(ctx, &in))
		stored, _ := repo.FindByID(ctx, op.ID)
		require.Equal(t, "CHG", stored.MovieID)
		require.Equal(t, orig.GeneratedFiles, stored.GeneratedFiles)
		err = repo.Update(ctx, &models.BatchFileOperation{ID: 730031, BatchJobID: "meta", NewPath: "/no", RevertStatus: models.RevertStatusApplied})
		require.ErrorIs(t, err, ErrNotFound)
		require.NotErrorIs(t, err, ErrJobPruning)
	})
	t.Run("column guards", func(t *testing.T) {
		db, repo, other := columnGuardDBs(t)
		op := seedJournalRow(t, repo, models.GeneratedFilesJSON{Roots: []string{"/old"}})
		stale, _ := repo.FindByID(ctx, op.ID)
		require.NoError(t, other.UpdateJournalInTx(ctx, op.ID, func(c *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			l, err := models.ParseGeneratedFiles(c.GeneratedFiles)
			l.UndoStarted = true
			return l, true, err
		}))
		require.NoError(t, other.UpdateRevertStatus(ctx, op.ID, models.RevertStatusFailed))
		before, _ := other.FindByID(ctx, op.ID)
		refused := errors.New("column completion refused")
		var saw *models.BatchFileOperation
		writes := columnGuardHooks(t, db, false)
		err := repo.UpdateNonJournalFields(WithOperationColumnGuard(ctx, func(c *models.BatchFileOperation) error {
			cp := *c
			saw = &cp
			return refused
		}), stale)
		require.ErrorIs(t, err, refused)
		require.Equal(t, &models.BatchFileOperation{ID: op.ID, GeneratedFiles: before.GeneratedFiles, RevertStatus: models.RevertStatusFailed}, saw)
		require.Zero(t, writes.Load())
		after, _ := other.FindByID(ctx, op.ID)
		require.Equal(t, before, after)
		called := false
		require.NoError(t, repo.UpdateNonJournalFields(WithOperationColumnGuard(ctx, func(*models.BatchFileOperation) error {
			called = true
			return errors.New("boom")
		}), &models.BatchFileOperation{ID: 999999, RevertStatus: models.RevertStatusApplied}))
		require.False(t, called)
		db2, repo2, other2 := columnGuardDBs(t)
		op2 := seedJournalRow(t, repo2, models.GeneratedFilesJSON{Roots: []string{"/committed"}})
		b2, _ := other2.FindByID(ctx, op2.ID)
		c2 := *b2
		c2.NewPath = "/nope"
		w2 := columnGuardHooks(t, db2, true)
		err = repo2.UpdateNonJournalFields(WithOperationColumnGuard(ctx, func(*models.BatchFileOperation) error { called = true; return nil }), &c2)
		require.ErrorContains(t, err, "generated_files")
		require.False(t, called)
		require.Zero(t, w2.Load())
		require.NoError(t, repo2.UpdateNonJournalFields(WithOperationColumnGuard(ctx, nil), &c2))
		require.Equal(t, int32(2), w2.Load())
	})
}

func TestJournalCompletionColumnsAndResourceLimit(t *testing.T) {
	completion := func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		return models.GeneratedFilesJSON{Roots: []string{"/committed-root"}}, true, nil
	}
	for _, failure := range []string{"journal-callback", "completion-callback", "journal-sql", "completion-sql", "commit"} {
		t.Run(failure, func(t *testing.T) {
			db, repo, other := columnGuardDBs(t)
			before := seedJournalRow(t, other, models.GeneratedFilesJSON{Roots: []string{"/old-root"}})
			before, _ = other.FindByID(t.Context(), before.ID)
			if failure == "journal-sql" || failure == "completion-sql" {
				col := "generated_files"
				if failure == "completion-sql" {
					col = "new_path"
				}
				failTrigger(t, db, "rej_comp", "BEFORE UPDATE OF "+col, "batch_file_operations", "injected completion SQL failure")
			}
			sqlDB, _ := db.DB.DB()
			sqlDB.SetMaxOpenConns(1)
			sqlDB.SetMaxIdleConns(1)
			var writes, commits atomic.Int32
			cfg := func(on bool) {
				conn, _ := sqlDB.Conn(context.Background())
				_ = conn.Raw(func(raw any) error {
					n := raw.(*sqlite3.SQLiteConn)
					if !on {
						n.RegisterUpdateHook(nil)
						n.RegisterCommitHook(nil)
						return nil
					}
					n.RegisterUpdateHook(func(_ int, _, tbl string, _ int64) {
						if tbl == "batch_file_operations" {
							writes.Add(1)
						}
					})
					n.RegisterCommitHook(func() int {
						commits.Add(1)
						if failure == "commit" {
							return 1
						}
						return 0
					})
					return nil
				})
				_ = conn.Close()
			}
			cfg(true)
			t.Cleanup(func() { cfg(false) })
			sentinel := errors.New("injected callback failure")
			calls := 0
			ctx := WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) {
				calls++
				if failure == "completion-callback" {
					return nil, sentinel
				}
				return &JournalCompletionColumns{NewPath: "/must-rollback", RevertStatus: models.RevertStatusNoOp, FoundNFOPath: "/must-rollback.nfo"}, nil
			})
			err := repo.UpdateJournalInTx(ctx, before.ID, func(c *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				if failure == "journal-callback" {
					return models.GeneratedFilesJSON{}, true, sentinel
				}
				return completion(c)
			})
			require.Error(t, err)
			if failure == "journal-callback" || failure == "completion-callback" {
				require.ErrorIs(t, err, sentinel)
			}
			require.Equal(t, map[string]int32{"completion-sql": 1, "commit": 2}[failure], writes.Load())
			after, _ := other.FindByID(t.Context(), before.ID)
			require.Equal(t, before, after)
			cfg(false)
			mustExec(t, db, "DROP TRIGGER IF EXISTS rej_comp")
			require.NoError(t, repo.UpdateJournalInTx(WithJournalCompletionColumns(t.Context(), func() (*JournalCompletionColumns, error) {
				return &JournalCompletionColumns{NewPath: "/retried"}, nil
			}), before.ID, completion))
			retried, _ := other.FindByID(t.Context(), before.ID)
			require.Equal(t, "/retried", retried.NewPath)
			_ = calls
		})
	}
	t.Run("resource limit preserves ledger and recovers", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		db := openRollbackDB(t)
		pool, _ := db.DB.DB()
		repo := NewBatchFileOperationRepository(db)
		seedJob(t, db, "job-limit", models.JobStatusCompleted, time.Now().UTC())
		ledger := models.GeneratedFilesJSON{}
		for i := 0; i < 256; i++ {
			p := fmt.Sprintf("/owned/%s/art-%03d.jpg", strings.Repeat("a", 128), i)
			ledger.Replacements = append(ledger.Replacements, models.ReplacementEntry{Destination: p, Backup: p + ".dlbak.1", DestSeq: 1, Installed: true})
		}
		row := &models.BatchFileOperation{BatchJobID: "job-limit", MovieID: "LIMIT-001", OriginalPath: "/s", NewPath: "/d", OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
		require.NoError(t, repo.Create(ctx, row))
		before, _ := repo.FindByID(ctx, row.ID)
		var orig int
		setLimit := func(v int, save bool) {
			cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cCancel()
			conn, err := pool.Conn(cCtx)
			require.NoError(t, err)
			defer conn.Close()
			require.NoError(t, conn.Raw(func(raw any) error {
				n := raw.(*sqlite3.SQLiteConn)
				if save {
					orig = n.GetLimit(sqlite3.SQLITE_LIMIT_LENGTH)
				}
				n.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, v)
				return nil
			}))
		}
		setLimit(32768, true)
		t.Cleanup(func() { setLimit(orig, false) })
		err := repo.UpdateJournalInTx(ctx, row.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			return models.GeneratedFilesJSON{}, true, nil
		})
		var se sqlite3.Error
		require.ErrorAs(t, err, &se)
		require.Equal(t, sqlite3.ErrTooBig, se.Code)
		setLimit(orig, false)
		after, _ := repo.FindByID(ctx, row.ID)
		require.Equal(t, before, after)
		require.NoError(t, repo.UpdateJournalInTx(ctx, row.ID, func(c *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			next, err := models.ParseGeneratedFiles(c.GeneratedFiles)
			next.Replacements = append(next.Replacements, models.ReplacementEntry{Destination: "/owned/new.jpg", Backup: "/owned/new.jpg.dlbak.1", DestSeq: 1})
			return next, true, err
		}))
		rec, _ := repo.FindByID(ctx, row.ID)
		got, _ := models.ParseGeneratedFiles(rec.GeneratedFiles)
		require.Len(t, got.Replacements, len(ledger.Replacements)+1)
	})
}

type testDurableJournalConnection struct {
	mode                                       string
	sync, reads, sets, discards                int
	modeErr, errorRead, errorSet, errorDiscard error
	failRead, failSet                          int
	ignoredSet                                 bool
}

func (c *testDurableJournalConnection) journalMode(context.Context) (string, error) {
	return c.mode, c.modeErr
}
func (c *testDurableJournalConnection) synchronous(context.Context) (int, error) {
	if c.reads++; c.reads == c.failRead {
		return 0, c.errorRead
	}
	return c.sync, nil
}
func (c *testDurableJournalConnection) setSynchronous(ctx context.Context, mode int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.sets++; c.sets == c.failSet {
		return c.errorSet
	}
	if !c.ignoredSet {
		c.sync = mode
	}
	return nil
}
func (c *testDurableJournalConnection) discard() error { c.discards++; return c.errorDiscard }

func TestDurableJournalBoundariesAndNativeRestore(t *testing.T) {
	for _, prior := range []int{0, 1, 2, 3} {
		c := &testDurableJournalConnection{mode: "wal", sync: prior}
		restore, err := prepareDurableJournal(context.Background(), c)
		require.NoError(t, err)
		require.GreaterOrEqual(t, c.sync, 2)
		require.NoError(t, restore())
		require.Equal(t, prior, c.sync)
		require.Zero(t, c.discards)
	}
	for _, c := range []*testDurableJournalConnection{
		{modeErr: errDurableJournalTest}, {mode: "delete"}, {mode: "wal", failRead: 1, errorRead: errDurableJournalTest}, {mode: "wal", sync: 4},
	} {
		restore, err := prepareDurableJournal(context.Background(), c)
		require.Error(t, err)
		require.Nil(t, restore)
	}
	for _, c := range []*testDurableJournalConnection{
		{mode: "wal", sync: 1, failSet: 1, errorSet: errDurableJournalTest},
		{mode: "wal", sync: 1, failRead: 2, errorRead: errDurableJournalTest},
		{mode: "wal", sync: 1, ignoredSet: true},
	} {
		restore, err := prepareDurableJournal(context.Background(), c)
		require.Error(t, err)
		require.NoError(t, restore())
		require.Equal(t, 1, c.sync)
	}
	for _, discardErr := range []error{nil, driver.ErrBadConn, errDurableJournalTest} {
		c := &testDurableJournalConnection{mode: "wal", sync: 1, errorDiscard: discardErr, failSet: 2, errorSet: errDurableJournalTest}
		restore, err := prepareDurableJournal(context.Background(), c)
		require.NoError(t, err)
		require.ErrorContains(t, restore(), "connection discarded")
		require.Equal(t, 1, c.discards)
	}
	for _, kind := range []string{"readback", "read-error"} {
		c := &testDurableJournalConnection{mode: "wal", sync: 1}
		restore, err := prepareDurableJournal(context.Background(), c)
		require.NoError(t, err)
		if kind == "readback" {
			c.ignoredSet = true
		} else {
			c.failRead, c.errorRead = 3, errDurableJournalTest
		}
		require.Error(t, restore())
		require.Equal(t, 1, c.discards)
	}
	c := &testDurableJournalConnection{mode: "wal", sync: 1}
	restore, err := prepareDurableJournal(canceledCtx(t), c)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, restore())

	dbRef := openSingleConnDB(t, filepath.Join(t.TempDir(), "syn.sqlite"))
	opRef := &models.BatchFileOperation{BatchJobID: "ref", RevertStatus: models.RevertStatusApplied, GeneratedFiles: `{"roots":["untouched"]}`}
	repoRef := NewBatchFileOperationRepository(dbRef)
	require.NoError(t, repoRef.Create(t.Context(), opRef))
	mustExec(t, dbRef, "PRAGMA journal_mode=DELETE")
	require.ErrorContains(t, repoRef.UpdateJournalInTx(WithDurableJournal(t.Context()), opRef.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		t.Fatal("callback must not run")
		return models.GeneratedFilesJSON{}, true, nil
	}), "requires SQLite WAL")

	for _, kind := range []string{"commit", "callback", "canceled-commit", "write-fault"} {
		t.Run("native/"+kind, func(t *testing.T) {
			db := openSingleConnDB(t, filepath.Join(t.TempDir(), "journal.sqlite"))
			mustExec(t, db, "PRAGMA synchronous=1")
			repo := NewBatchFileOperationRepository(db)
			op := &models.BatchFileOperation{BatchJobID: "durable", RevertStatus: models.RevertStatusApplied}
			require.NoError(t, repo.Create(context.Background(), op))
			if kind == "write-fault" {
				failTrigger(t, db, "fault_durable", "BEFORE UPDATE OF generated_files", "batch_file_operations", "journal write failure")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := repo.UpdateJournalInTx(WithDurableJournal(ctx), op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
				if kind == "callback" {
					return models.GeneratedFilesJSON{}, false, errDurableJournalTest
				}
				if kind == "canceled-commit" {
					cancel()
					return models.GeneratedFilesJSON{}, false, nil
				}
				return models.GeneratedFilesJSON{Roots: []string{"durable-proof"}}, true, nil
			})
			if kind == "commit" {
				require.NoError(t, err)
			} else if kind != "canceled-commit" {
				require.Error(t, err)
			}
			var mode int
			require.NoError(t, db.Raw("PRAGMA synchronous").Scan(&mode).Error)
			require.Equal(t, 1, mode)
			sqlDB, _ := db.DB.DB()
			conn, err := sqlDB.Conn(context.Background())
			require.NoError(t, err)
			native := nativeDurableJournalConnection{conn}
			restore, err := prepareDurableJournal(context.Background(), native)
			require.NoError(t, err)
			require.NoError(t, restore())
			require.ErrorIs(t, native.discard(), driver.ErrBadConn)
			_ = conn.Close()
		})
	}
}
