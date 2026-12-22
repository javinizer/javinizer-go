package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

const pruningJobStatus models.JobStatus = "pruning"

// ErrJobPruning reports that a mutation raced a durable organized-job prune claim.
var ErrJobPruning = errors.New("organized job is being pruned")

// ErrStaleEnvelopeGeneration reports that an envelope write was based on an older (or otherwise invalid) durable generation.
var ErrStaleEnvelopeGeneration = errors.New("stale envelope generation")

type pruneMaintenanceContextKey struct{}

// WithPruneMaintenance authorizes the retention hook to mutate operation journals while their owning jobs carry the durable pruning fence.
func WithPruneMaintenance(ctx context.Context) context.Context {
	return context.WithValue(ctx, pruneMaintenanceContextKey{}, true)
}

func pruneMaintenance(ctx context.Context) bool {
	return ctx != nil && ctx.Value(pruneMaintenanceContextKey{}) == true
}

// JobRepository persists and queries Job records via GORM, composing BaseRepository for common operations.
type JobRepository struct {
	*BaseRepository[models.Job, string]

	pruneMu   sync.RWMutex
	pruneHook func(context.Context, []models.BatchFileOperation) error
}

// NewJobRepository constructs a JobRepository ordered by started_at then id for deterministic pagination.
func NewJobRepository(db *DB) *JobRepository {
	return &JobRepository{
		BaseRepository: NewBaseRepository[models.Job, string](
			db, "job",
			func(j models.Job) string { return j.ID },
			withDefaultOrder[models.Job, string]("started_at DESC, id DESC"),
			WithNewEntity[models.Job, string](func() models.Job { return models.Job{} }),
		),
	}
}

// SetOrganizedJobPruneHook installs the post-commit cleanup invoked after organized jobs and their operation rows are pruned.
func (r *JobRepository) SetOrganizedJobPruneHook(hook func(context.Context, []models.BatchFileOperation) error) {
	r.pruneMu.Lock()
	r.pruneHook = hook
	r.pruneMu.Unlock()
}

func (r *JobRepository) organizedJobPruneHook() func(context.Context, []models.BatchFileOperation) error {
	r.pruneMu.RLock()
	defer r.pruneMu.RUnlock()
	return r.pruneHook
}

// Create inserts a new job record, delegating to the base repository.
func (r *JobRepository) Create(ctx context.Context, job *models.Job) error {
	return r.BaseRepository.Create(ctx, job)
}

// Update saves all fields of the given job record.
func (r *JobRepository) Update(ctx context.Context, job *models.Job) error {
	if job == nil {
		return fmt.Errorf("update job: job must not be nil")
	}
	return r.saveVersioned(ctx, job, "update")
}

// Upsert inserts or replaces the given job record by primary key.
func (r *JobRepository) Upsert(ctx context.Context, job *models.Job) error {
	if job == nil {
		return fmt.Errorf("upsert job: job must not be nil")
	}
	return r.saveVersioned(ctx, job, "upsert")
}

func (r *JobRepository) saveVersioned(ctx context.Context, job *models.Job, operation string) error {
	expectedGeneration := job.EnvelopeGeneration
	var saved models.Job
	var savedOK bool
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&models.Job{}).
			Where("id = ? AND status <> ? AND envelope_generation = ?", job.ID, pruningJobStatus, expectedGeneration).
			Updates(map[string]any{
				"prune_version":       gorm.Expr("prune_version + 1"),
				"envelope_generation": gorm.Expr("envelope_generation + 1"),
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var existing models.Job
			statusResult := tx.Select("status, envelope_generation").Where("id = ?", job.ID).First(&existing)
			switch {
			case errors.Is(statusResult.Error, gorm.ErrRecordNotFound):
				candidate := *job
				candidate.PruneVersion = 0
				if err := tx.Create(&candidate).Error; err != nil {
					return err
				}
				saved = candidate
				savedOK = true
				return nil
			case statusResult.Error != nil:
				return statusResult.Error
			case existing.Status == pruningJobStatus:
				return ErrJobPruning
			default:
				return ErrStaleEnvelopeGeneration
			}
		}
		var durable models.Job
		if err := tx.Where("id = ?", job.ID).First(&durable).Error; err != nil {
			return err
		}
		candidate := *job
		preserveDurableEnvelopeColumns(&candidate, &durable)
		candidate.PruneVersion = durable.PruneVersion
		if err := tx.Save(&candidate).Error; err != nil {
			return err
		}
		saved = candidate
		savedOK = true
		return nil
	})
	if err != nil {
		return wrapDBErr(operation, fmt.Sprintf("job %s", job.ID), err)
	}
	if savedOK {
		*job = saved
	}
	return nil
}

func preserveDurableEnvelopeColumns(candidate, durable *models.Job) {
	candidate.EnvelopeGeneration = durable.EnvelopeGeneration
	candidate.ApplyPlan = cloneStringPtr(durable.ApplyPlan)
	candidate.Files = durable.Files
	candidate.Results = durable.Results
	candidate.Excluded = durable.Excluded
	candidate.FileMatchInfo = durable.FileMatchInfo
}

func cloneStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// CommitEnvelope compare-and-accepts a job envelope at the next durable generation.
func (r *JobRepository) CommitEnvelope(ctx context.Context, job *models.Job, expectedGeneration uint64) (uint64, error) {
	if job == nil {
		return 0, fmt.Errorf("commit envelope: job must not be nil")
	}

	var (
		accepted      uint64
		acceptedPrune uint64
	)
	err := retryOnLocked(func() error {
		return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			result := tx.Model(&models.Job{}).
				Where("id = ? AND status <> ? AND envelope_generation = ?", job.ID, pruningJobStatus, expectedGeneration).
				UpdateColumn("envelope_generation", gorm.Expr("envelope_generation + 1"))
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				var existing models.Job
				statusResult := tx.Select("status, envelope_generation").Where("id = ?", job.ID).First(&existing)
				switch {
				case errors.Is(statusResult.Error, gorm.ErrRecordNotFound):
					return ErrNotFound
				case statusResult.Error != nil:
					return statusResult.Error
				case existing.Status == pruningJobStatus:
					return ErrJobPruning
				default:
					return ErrStaleEnvelopeGeneration
				}
			}

			var current struct {
				EnvelopeGeneration uint64
				PruneVersion       uint64
			}
			if err := tx.Model(&models.Job{}).
				Select("envelope_generation, prune_version").
				Where("id = ?", job.ID).Scan(&current).Error; err != nil {
				return err
			}
			accepted = current.EnvelopeGeneration
			acceptedPrune = current.PruneVersion
			candidate := *job
			candidate.EnvelopeGeneration = accepted
			candidate.PruneVersion = current.PruneVersion
			return tx.Save(&candidate).Error
		})
	})
	if err != nil {
		return 0, wrapDBErr("commit envelope", fmt.Sprintf("job %s", job.ID), err)
	}
	job.EnvelopeGeneration = accepted
	job.PruneVersion = acceptedPrune
	return accepted, nil
}

// FindByID loads a job record by its primary key, delegating to the base repository.
func (r *JobRepository) FindByID(ctx context.Context, id string) (*models.Job, error) {
	return r.BaseRepository.FindByID(ctx, id)
}

// List returns all job records ordered by the base repository's default order.
func (r *JobRepository) List(ctx context.Context) ([]models.Job, error) {
	return r.ListAll(ctx)
}

// ListByStatus returns jobs whose status equals the filter, ordered by the base repository's default order.
func (r *JobRepository) ListByStatus(ctx context.Context, status string, limit int) ([]models.Job, error) {
	var jobs []models.Job
	query := r.GetDB().WithContext(ctx).
		Model(&models.Job{})
	if status != "" {
		query = query.Where("status = ?", status)
	}
	query = query.Order("started_at DESC, id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&jobs).Error
	if err != nil {
		return nil, wrapDBErr("list", "jobs by status", err)
	}
	return jobs, nil
}

// ListByStatusAndPhase is ListByStatus with the durable phase marker (jobs.results envelope's current_phase key) pushed down to SQL.
func (r *JobRepository) ListByStatusAndPhase(ctx context.Context, status, phase string, limit int) ([]models.Job, error) {
	var jobs []models.Job
	query := r.GetDB().WithContext(ctx).
		Model(&models.Job{})
	if status != "" {
		query = query.Where("status = ?", status)
	}
	if phase != "" {
		if phase == "scrape" {
			query = query.Where("COALESCE(CASE WHEN json_valid(results) THEN json_extract(results, '$.current_phase') END, '') IN ('', ?)", phase)
		} else {
			query = query.Where("COALESCE(CASE WHEN json_valid(results) THEN json_extract(results, '$.current_phase') END, '') = ?", phase)
		}
	}
	query = query.Order("started_at DESC, id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&jobs).Error; err != nil {
		return nil, wrapDBErr("list", "jobs by status and phase", err)
	}
	return jobs, nil
}

// Delete removes the job record with the given primary key, delegating to the base repository.
func (r *JobRepository) Delete(ctx context.Context, id string) error {
	return r.BaseRepository.Delete(ctx, id)
}

// DeleteOrganizedOlderThan removes organized jobs whose organized_at predates the given date.
func (r *JobRepository) DeleteOrganizedOlderThan(ctx context.Context, date time.Time) error {
	var prunedJobs []models.Job
	var prunedOps []models.BatchFileOperation
	cutoff := date.UTC().Format(sqliteTimeFormat)
	hook := r.organizedJobPruneHook()
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.Job{}).
			Where("status = ? AND datetime(organized_at) < datetime(?)", models.JobStatusOrganized, cutoff).
			Update("status", pruningJobStatus).Error; err != nil {
			return wrapDBErr("claim", "organized jobs for pruning", err)
		}
		if err := tx.Where("status = ? AND datetime(organized_at) < datetime(?)", pruningJobStatus, cutoff).Find(&prunedJobs).Error; err != nil {
			return wrapDBErr("find", "organized jobs", err)
		}
		if len(prunedJobs) == 0 {
			return nil
		}
		for start := 0; start < len(prunedJobs); start += pruneDeleteBatchSize {
			end := start + pruneDeleteBatchSize
			if end > len(prunedJobs) {
				end = len(prunedJobs)
			}
			jobIDs := make([]string, 0, end-start)
			for _, job := range prunedJobs[start:end] {
				jobIDs = append(jobIDs, job.ID)
			}
			var chunk []models.BatchFileOperation
			if err := tx.Where("batch_job_id IN ?", jobIDs).Find(&chunk).Error; err != nil {
				return wrapDBErr("find", "organized job operations", err)
			}
			prunedOps = append(prunedOps, chunk...)
		}
		blocked := make(map[string]bool)
		for _, op := range prunedOps {
			if models.PrimaryUndoNeedsRetention(op) {
				blocked[op.BatchJobID] = true
			}
		}
		if len(blocked) > 0 {
			ids := make([]string, 0, len(blocked))
			for id := range blocked {
				ids = append(ids, id)
			}
			for start := 0; start < len(ids); start += pruneDeleteBatchSize {
				end := start + pruneDeleteBatchSize
				if end > len(ids) {
					end = len(ids)
				}
				if err := tx.Model(&models.Job{}).Where("id IN ? AND status = ?", ids[start:end], pruningJobStatus).
					Update("status", models.JobStatusOrganized).Error; err != nil {
					return wrapDBErr("release", "primary Undo retention claims", err)
				}
			}
			eligibleJobs := make([]models.Job, 0, len(prunedJobs))
			for _, job := range prunedJobs {
				if !blocked[job.ID] {
					eligibleJobs = append(eligibleJobs, job)
				}
			}
			eligibleOps := make([]models.BatchFileOperation, 0, len(prunedOps))
			for _, op := range prunedOps {
				if !blocked[op.BatchJobID] {
					eligibleOps = append(eligibleOps, op)
				}
			}
			prunedJobs, prunedOps = eligibleJobs, eligibleOps
		}
		if hasReplacementLedger(prunedOps) && hook == nil {
			return fmt.Errorf("prune organized jobs: replacement cleanup hook is not configured")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(prunedJobs) == 0 {
		return nil
	}

	if hook != nil && len(prunedOps) > 0 {
		if err := hook(WithPruneMaintenance(ctx), prunedOps); err != nil {
			return wrapDBErr("prune", "organized job backups", err)
		}
	}

	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(prunedJobs); start += pruneDeleteBatchSize {
			end := start + pruneDeleteBatchSize
			if end > len(prunedJobs) {
				end = len(prunedJobs)
			}
			jobChunk := prunedJobs[start:end]
			if err := deletePrunedJobChunk(tx, jobChunk); err != nil {
				return err
			}
		}
		return nil
	})
}

const pruneDeleteBatchSize = 200

func deletePrunedJobChunk(tx *gorm.DB, jobs []models.Job) error {
	jobPredicates := make([]string, 0, len(jobs))
	jobArgs := make([]any, 0, len(jobs)*2)
	for _, job := range jobs {
		jobPredicates = append(jobPredicates, "(id = ? AND prune_version = ?)")
		jobArgs = append(jobArgs, job.ID, job.PruneVersion)
	}
	jobWhere := "status = ? AND (" + strings.Join(jobPredicates, " OR ") + ")"
	jobWhereArgs := append([]any{pruningJobStatus}, jobArgs...)
	eligibleJobs := tx.Model(&models.Job{}).Select("id").Where(jobWhere, jobWhereArgs...)
	if err := tx.Where("batch_job_id IN (?)", eligibleJobs).Delete(&models.BatchFileOperation{}).Error; err != nil {
		return wrapDBErr("delete", "organized job operations", err)
	}
	if err := tx.Where("id IN (?) AND NOT EXISTS (SELECT 1 FROM batch_file_operations WHERE batch_job_id = jobs.id)", eligibleJobs).Delete(&models.Job{}).Error; err != nil {
		return wrapDBErr("delete", "organized jobs", err)
	}
	return nil
}

func hasReplacementLedger(ops []models.BatchFileOperation) bool {
	for _, op := range ops {
		if strings.TrimSpace(op.GeneratedFiles) == "" {
			continue
		}
		gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
		if err != nil || len(gf.Replacements) > 0 {
			return true
		}
	}
	return false
}
