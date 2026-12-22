package jobs

import (
	"context"
	"time"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
)

// JobDeps holds the dependencies that job API handlers need.
type JobDeps struct {
	JobRepo         database.JobRepositoryInterface
	BatchFileOpRepo database.BatchFileOperationRepositoryInterface
	JobStore        worker.JobStoreInterface
	Reverter        history.BatchReverter
	EventEmitter    eventlog.EventEmitter
	AllowRevert     bool
	AllowRevertFn   func() bool
}

func (d JobDeps) allowRevert() bool {
	if d.AllowRevertFn != nil {
		return d.AllowRevertFn()
	}
	return d.AllowRevert
}

// NewJobDeps creates a JobDeps from individual dependencies.
func NewJobDeps(
	jobRepo database.JobRepositoryInterface,
	batchFileOpRepo database.BatchFileOperationRepositoryInterface,
	jobStore worker.JobStoreInterface,
	reverter history.BatchReverter,
	eventEmitter eventlog.EventEmitter,
	allowRevert bool,
) JobDeps {
	return JobDeps{
		JobRepo:         jobRepo,
		BatchFileOpRepo: batchFileOpRepo,
		JobStore:        jobStore,
		Reverter:        reverter,
		EventEmitter:    eventEmitter,
		AllowRevert:     allowRevert,
	}
}

// JobWithStats holds a job together with its computed operation and revert counts.
type JobWithStats struct {
	Job           models.Job
	OpCount       int64
	RevertedCount int64
	NoopCount     int64
}

// GetJobWithStats returns a single job with its operation and revert counts.
func (d JobDeps) GetJobWithStats(ctx context.Context, jobID string) (*JobWithStats, error) {
	job, err := d.JobRepo.FindByID(ctx, jobID)
	if err != nil {
		return nil, err
	}

	opCount, err := d.BatchFileOpRepo.CountByBatchJobID(ctx, job.ID)
	if err != nil {
		return nil, err
	}

	revertedCount, err := d.BatchFileOpRepo.CountByBatchJobIDAndRevertStatus(ctx, job.ID, models.RevertStatusReverted)
	if err != nil {
		return nil, err
	}

	noopCounts, err := d.BatchFileOpRepo.CountNoOpByBatchJobIDs(ctx, []string{job.ID})
	if err != nil {
		return nil, err
	}

	return &JobWithStats{
		Job:           *job,
		OpCount:       opCount,
		RevertedCount: revertedCount,
		NoopCount:     noopCounts[job.ID],
	}, nil
}

func jobWithStatsToListItem(result *JobWithStats) contracts.JobListItem {
	job := result.Job
	return contracts.JobListItem{
		ID:             job.ID,
		Status:         job.Status,
		TotalFiles:     job.TotalFiles,
		Completed:      job.Completed,
		Failed:         job.Failed,
		OperationCount: result.OpCount,
		RevertedCount:  result.RevertedCount,
		NoopCount:      result.NoopCount,
		Progress:       job.Progress,
		Destination:    job.Destination,
		StartedAt:      job.StartedAt.Format(time.RFC3339),
		CompletedAt:    contracts.FormatTimePtr(job.CompletedAt),
		OrganizedAt:    contracts.FormatTimePtr(job.OrganizedAt),
		RevertedAt:     contracts.FormatTimePtr(job.RevertedAt),
	}
}

type jobStatusLister interface {
	ListByStatus(ctx context.Context, status string, limit int) ([]models.Job, error)
}

func visitMatchingJobStatus[T any](rows []T, status models.JobStatus, statusOf func(*T) models.JobStatus, visit func(*T)) {
	for i := range rows {
		row := &rows[i]
		if status == "" || statusOf(row) == status {
			visit(row)
		}
	}
}

// ListJobsWithStatsByStatus returns jobs with their operation and revert counts, filtered by job status in SQL when a non-empty filter is provided.
func (d JobDeps) ListJobsWithStatsByStatus(ctx context.Context, status string, limit int) ([]JobWithStats, error) {
	var jobs []models.Job
	var err error
	if status != "" {
		if repo, ok := d.JobRepo.(jobStatusLister); ok {
			jobs, err = repo.ListByStatus(ctx, status, limit)
		} else {
			all, listErr := d.JobRepo.List(ctx)
			if listErr != nil {
				return nil, listErr
			}
			jobs = make([]models.Job, 0, len(all))
			visitMatchingJobStatus(all, models.JobStatus(status), func(job *models.Job) models.JobStatus {
				return job.Status
			}, func(job *models.Job) {
				jobs = append(jobs, *job)
			})
		}
	} else if limit > 0 {
		if repo, ok := d.JobRepo.(jobStatusLister); ok {
			jobs, err = repo.ListByStatus(ctx, "", limit)
		} else {
			jobs, err = d.JobRepo.List(ctx)
		}
	} else {
		jobs, err = d.JobRepo.List(ctx)
	}
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return d.attachJobCounts(ctx, jobs)
}

type jobStatusPhaseLister interface {
	ListByStatusAndPhase(ctx context.Context, status, phase string, limit int) ([]models.Job, error)
}

// ListJobsWithStatsByStatusAndPhase is ListJobsWithStatsByStatus with the durable phase marker included in the SQL predicate.
func (d JobDeps) ListJobsWithStatsByStatusAndPhase(ctx context.Context, status, phase string, limit int) ([]JobWithStats, error) {
	if phase == "" {
		return d.ListJobsWithStatsByStatus(ctx, status, limit)
	}
	if repo, ok := d.JobRepo.(jobStatusPhaseLister); ok {
		jobs, err := repo.ListByStatusAndPhase(ctx, status, phase, limit)
		if err != nil {
			return nil, err
		}
		return d.attachJobCounts(ctx, jobs)
	}
	stats, err := d.ListJobsWithStatsByStatus(ctx, status, 0)
	if err != nil {
		return nil, err
	}
	matched := make([]JobWithStats, 0, len(stats))
	for _, stat := range stats {
		job := stat.Job
		snapshot, _ := jobpersist.Decode(&job)
		if snapshot.CurrentPhase == phase || (phase == "scrape" && snapshot.CurrentPhase == "") {
			matched = append(matched, stat)
		}
	}
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, nil
}

func (d JobDeps) attachJobCounts(ctx context.Context, jobs []models.Job) ([]JobWithStats, error) {
	jobIDs := make([]string, 0, len(jobs))
	for _, job := range jobs {
		jobIDs = append(jobIDs, job.ID)
	}

	var opCounts, revertedCounts, noopCounts map[string]int64
	if len(jobIDs) > 0 {
		var err error
		opCounts, err = d.BatchFileOpRepo.CountByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			return nil, err
		}
		revertedCounts, err = d.BatchFileOpRepo.CountRevertedByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			return nil, err
		}
		noopCounts, err = d.BatchFileOpRepo.CountNoOpByBatchJobIDs(ctx, jobIDs)
		if err != nil {
			return nil, err
		}
	} else {
		opCounts = make(map[string]int64)
		revertedCounts = make(map[string]int64)
		noopCounts = make(map[string]int64)
	}

	results := make([]JobWithStats, len(jobs))
	for i, job := range jobs {
		results[i] = JobWithStats{
			Job:           job,
			OpCount:       opCounts[job.ID],
			RevertedCount: revertedCounts[job.ID],
			NoopCount:     noopCounts[job.ID],
		}
	}

	return results, nil
}
