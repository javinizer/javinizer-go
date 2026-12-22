package database

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestJobRepository_VersionedUpsertAndNilValidation(t *testing.T) {
	ctx := context.Background()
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
	cancelCtx, cancel := context.WithCancel(ctx)
	fired := false
	require.NoError(t, db.DB.Callback().Update().After("gorm:update").Register("test:cancel_job_prune_pluck", func(tx *gorm.DB) {
		if !fired && tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "jobs" {
			fired = true
			cancel()
		}
	}))
	t.Cleanup(func() { _ = db.DB.Callback().Update().Remove("test:cancel_job_prune_pluck") })
	loaded, err = repo.FindByID(ctx, job.ID)
	require.NoError(t, err)
	require.Error(t, repo.Upsert(cancelCtx, loaded))
}

func TestJobRepository_DeleteOrganizedOlderThan_ErrorPaths(t *testing.T) {
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	t.Run("no_jobs", func(t *testing.T) {
		require.NoError(t, NewJobRepository(openTestDB(t)).DeleteOrganizedOlderThan(ctx, time.Now().UTC()))
	})
	t.Run("job_delete_failure_rolls_back", func(t *testing.T) {
		db := openTestDB(t)
		jobRepo, opRepo := NewJobRepository(db), NewBatchFileOperationRepository(db)
		job := &models.Job{ID: "organized-trigger-failure", Status: models.JobStatusOrganized, StartedAt: old.Add(-time.Hour), OrganizedAt: &old}
		op := &models.BatchFileOperation{BatchJobID: job.ID, OriginalPath: "/trigger/source.mp4", NewPath: "/trigger/dest.mp4", OperationType: models.OperationTypeMove}
		require.NoError(t, jobRepo.Create(ctx, job))
		require.NoError(t, opRepo.Create(ctx, op))
		failTrigger(t, db, "fail_organized_job_delete", "BEFORE DELETE", "jobs")
		err := jobRepo.DeleteOrganizedOlderThan(ctx, cutoff)
		require.ErrorContains(t, err, "delete organized jobs")
		_, err = jobRepo.FindByID(ctx, job.ID)
		require.NoError(t, err)
		_, err = opRepo.FindByID(ctx, op.ID)
		require.NoError(t, err)
	})
	t.Run("operation_lookup_failure", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		require.NoError(t, repo.Create(ctx, &models.Job{ID: "organized-op-lookup", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		dropTable(t, db, "batch_file_operations")
		require.ErrorContains(t, repo.DeleteOrganizedOlderThan(ctx, time.Now().UTC()), "find organized job operations")
	})
	t.Run("operation_delete_failure", func(t *testing.T) {
		db := openTestDB(t)
		repo, opRepo := NewJobRepository(db), NewBatchFileOperationRepository(db)
		require.NoError(t, repo.Create(ctx, &models.Job{ID: "organized-op-del", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{BatchJobID: "organized-op-del", OriginalPath: "/f/s", NewPath: "/f/d", OperationType: models.OperationTypeMove}))
		failTrigger(t, db, "fail_pruned_operation_delete", "BEFORE DELETE", "batch_file_operations")
		require.ErrorContains(t, repo.DeleteOrganizedOlderThan(ctx, cutoff), "delete organized job operations")
	})
	t.Run("replacement_hook_required", func(t *testing.T) {
		db := openTestDB(t)
		repo, opRepo := NewJobRepository(db), NewBatchFileOperationRepository(db)
		require.NoError(t, repo.Create(ctx, &models.Job{ID: "organized-hook-req", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		require.NoError(t, opRepo.Create(ctx, &models.BatchFileOperation{
			BatchJobID:     "organized-hook-req",
			OriginalPath:   "/hr/s",
			NewPath:        "/hr/d",
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{Replacements: []models.ReplacementEntry{{Destination: "/hr/d", Backup: "/hr/d.dlbak.a"}}}),
		}))
		require.ErrorContains(t, repo.DeleteOrganizedOlderThan(ctx, cutoff), "cleanup hook is not configured")
		assert.True(t, hasReplacementLedger([]models.BatchFileOperation{{GeneratedFiles: `{"Replacements":[{"backup":"/x"}]}`}}))
		assert.True(t, hasReplacementLedger([]models.BatchFileOperation{{GeneratedFiles: "not-json"}}))
		_, err := repo.FindByID(ctx, "organized-hook-req")
		require.NoError(t, err)
	})
	t.Run("claimed_job_lookup_failure", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		require.NoError(t, repo.Create(ctx, &models.Job{ID: "organized-claim-query", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		injectDatabaseCallbackError(t, db, "query", "jobs", 1)
		require.ErrorContains(t, repo.DeleteOrganizedOlderThan(ctx, cutoff), "find organized jobs")
	})
}

func TestJobRepository_DeleteOrganizedOlderThan_VersionFenceAndBatching(t *testing.T) {
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	t.Run("version_fence", func(t *testing.T) {
		db := openTestDB(t)
		repo, opRepo := NewJobRepository(db), NewBatchFileOperationRepository(db)
		job := &models.Job{ID: "organized-version-fence", Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}
		op := &models.BatchFileOperation{BatchJobID: job.ID, OriginalPath: "/fence/source", NewPath: "/fence/dest", OperationType: models.OperationTypeMove}
		require.NoError(t, repo.Create(ctx, job))
		require.NoError(t, opRepo.Create(ctx, op))
		repo.SetOrganizedJobPruneHook(func(hookCtx context.Context, _ []models.BatchFileOperation) error {
			curJob, err := repo.FindByID(hookCtx, job.ID)
			require.NoError(t, err)
			curJob.Progress = 0.5
			curOp, err := opRepo.FindByID(hookCtx, op.ID)
			require.NoError(t, err)
			curOp.NewPath = "/fence/concurrent-dest"
			errs := []error{
				repo.Update(hookCtx, curJob),
				opRepo.Update(ctx, curOp),
				opRepo.Create(ctx, &models.BatchFileOperation{BatchJobID: job.ID, OriginalPath: "/fence/c", NewPath: "/fence/cd"}),
				opRepo.CreateBatch(ctx, []*models.BatchFileOperation{{BatchJobID: job.ID, OriginalPath: "/fence/n", NewPath: "/fence/nd"}}),
				opRepo.UpdateJournalInTx(ctx, op.ID, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
					return models.GeneratedFilesJSON{}, true, nil
				}),
				opRepo.UpdateRevertStatus(ctx, op.ID, models.RevertStatusReverted),
				opRepo.UpdateNonJournalFields(ctx, curOp),
			}
			for _, e := range errs {
				require.ErrorIs(t, e, ErrJobPruning)
			}
			return errors.Join(errs...)
		})
		require.ErrorIs(t, repo.DeleteOrganizedOlderThan(ctx, cutoff), ErrJobPruning)
		gotJob, err := repo.FindByID(ctx, job.ID)
		require.NoError(t, err)
		require.Equal(t, pruningJobStatus, gotJob.Status)
		gotOp, err := opRepo.FindByID(ctx, op.ID)
		require.NoError(t, err)
		require.Equal(t, "/fence/dest", gotOp.NewPath)
	})
	t.Run("ensure_operation_writable_diagnostics", func(t *testing.T) {
		db := openTestDB(t)
		repo, opRepo := NewJobRepository(db), NewBatchFileOperationRepository(db)
		job := &models.Job{ID: "op-fence-diag", Status: models.JobStatusOrganized, StartedAt: time.Now(), OrganizedAt: &old}
		op := &models.BatchFileOperation{BatchJobID: job.ID, OriginalPath: "/diag/s", NewPath: "/diag/d"}
		require.NoError(t, repo.Create(ctx, job))
		require.NoError(t, opRepo.Create(ctx, op))
		mustExec(t, db, "UPDATE jobs SET status = ? WHERE id = ?", pruningJobStatus, job.ID)
		require.ErrorIs(t, ensureOperationWritable(db.DB, op.ID), ErrJobPruning)
		mustExec(t, db, "UPDATE jobs SET status = ? WHERE id = ?", models.JobStatusOrganized, job.ID)
		require.NoError(t, ensureOperationWritable(db.DB, 99999))
		dropTable(t, db, "batch_file_operations")
		require.Error(t, ensureOperationWritable(db.DB, op.ID))
		dropTable(t, db, "jobs")
		require.Error(t, ensureJobWritable(db.DB, job.ID))
	})
	t.Run("batches_large_retention_set", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewJobRepository(db)
		for i := 0; i < 401; i++ {
			require.NoError(t, repo.Create(ctx, &models.Job{ID: fmt.Sprintf("organized-batch-%03d", i), Status: models.JobStatusOrganized, StartedAt: old, OrganizedAt: &old}))
		}
		require.NoError(t, repo.DeleteOrganizedOlderThan(ctx, cutoff))
		jobs, err := repo.List(ctx)
		require.NoError(t, err)
		require.Empty(t, jobs)
	})
}

func TestJobRepository_ListByStatusAndPhase(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	db := openTestDB(t)
	repo := NewJobRepository(db)
	for _, job := range []*models.Job{
		{ID: "jobs-lbp-apply", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{},"current_phase":"apply"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now},
		{ID: "jobs-lbp-scrape", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{},"current_phase":"scrape"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-time.Minute)},
		{ID: "jobs-lbp-legacy", Status: models.JobStatusRunning, Files: "[]", Results: `{"domain":{}}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-2 * time.Minute)},
		{ID: "jobs-lbp-empty", Status: models.JobStatusRunning, Files: "[]", Results: "", Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-3 * time.Minute)},
		{ID: "jobs-lbp-corrupt", Status: models.JobStatusRunning, Files: "[]", Results: "not-json{", Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(-4 * time.Minute)},
		{ID: "jobs-lbp-org", Status: models.JobStatusOrganized, Files: "[]", Results: `{"domain":{},"current_phase":"scrape"}`, Excluded: "{}", FileMatchInfo: "{}", StartedAt: now.Add(time.Minute)},
	} {
		require.NoError(t, repo.Create(ctx, job))
	}
	got, err := repo.ListByStatus(ctx, "running", 1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	got, err = repo.ListByStatus(ctx, "running", 0)
	require.NoError(t, err)
	assert.Len(t, got, 5)
	got, err = repo.ListByStatusAndPhase(ctx, "running", "scrape", 1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "jobs-lbp-scrape", got[0].ID)
	got, err = repo.ListByStatusAndPhase(ctx, "running", "scrape", 0)
	require.NoError(t, err)
	require.Len(t, got, 4)
	got, err = repo.ListByStatusAndPhase(ctx, "running", "", 0)
	require.NoError(t, err)
	assert.Len(t, got, 5)
	got, err = repo.ListByStatusAndPhase(ctx, "", "scrape", 0)
	require.NoError(t, err)
	assert.Len(t, got, 5)
	got, err = repo.ListByStatusAndPhase(ctx, "", "apply", 0)
	require.NoError(t, err)
	assert.Len(t, got, 1)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.ListByStatusAndPhase(canceled, "running", "scrape", 0)
	require.ErrorContains(t, err, "jobs by status and phase")
	_, err = repo.ListByStatus(canceled, "running", 0)
	require.ErrorContains(t, err, "jobs by status")
}
