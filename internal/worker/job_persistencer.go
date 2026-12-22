package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// JobPersistencer abstracts the database persistence operations for batch jobs.
type JobPersistencer interface {
	PersistJob(job *BatchJob) error

	DeleteJobFromDB(id string) error

	LoadJobs(ctx context.Context) ([]models.Job, error)

	UpsertJob(dbJob *models.Job) error
}

// NewNoopJobPersistence returns a no-op JobPersistencer.
func NewNoopJobPersistence() JobPersistencer {
	return noopJobPersistence{}
}

type noopJobPersistence struct{}

func (noopJobPersistence) PersistJob(_ *BatchJob) error                     { return nil }
func (noopJobPersistence) DeleteJobFromDB(_ string) error                   { return nil }
func (noopJobPersistence) LoadJobs(_ context.Context) ([]models.Job, error) { return nil, nil }
func (noopJobPersistence) UpsertJob(_ *models.Job) error                    { return nil }

type dbJobPersistence struct {
	jobRepo database.JobRepositoryInterface
}

func (p *dbJobPersistence) PersistJob(job *BatchJob) error {
	return persistToDatabase(p.jobRepo, job)
}

func (p *dbJobPersistence) DeleteJobFromDB(id string) error {
	if p.jobRepo == nil {
		return nil
	}
	if err := p.jobRepo.Delete(context.Background(), id); err != nil {
		logging.Warnf("Failed to delete job %s from database: %v", id, err)
		return fmt.Errorf("database deletion failed: %w", err)
	}
	return nil
}

func (p *dbJobPersistence) LoadJobs(ctx context.Context) ([]models.Job, error) {
	if p.jobRepo == nil {
		return nil, nil
	}
	return p.jobRepo.List(ctx)
}

func (p *dbJobPersistence) UpsertJob(dbJob *models.Job) error {
	if p.jobRepo == nil {
		return nil
	}
	if err := p.jobRepo.Upsert(context.Background(), dbJob); err != nil {
		logging.Warnf("Failed to upsert job %s in database: %v", dbJob.ID, err)
		return err
	}
	return nil
}

func normalizePersistJobForCompare(j *models.Job) models.Job {
	cp := *j
	cp.PruneVersion = 0
	cp.EnvelopeGeneration = 0
	cp.StartedAt = cp.StartedAt.Round(0).UTC()
	cp.CompletedAt = normalizedPersistTime(cp.CompletedAt)
	cp.OrganizedAt = normalizedPersistTime(cp.OrganizedAt)
	cp.RevertedAt = normalizedPersistTime(cp.RevertedAt)
	return cp
}

func samePersistEnvelope(a, b *models.Job) bool {
	if a == nil || b == nil || a.ID != b.ID {
		return false
	}
	return reflect.DeepEqual(normalizePersistJobForCompare(a), normalizePersistJobForCompare(b))
}

func normalizedPersistTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	normalized := value.Round(0).UTC()
	return &normalized
}

func persistToDatabase(jobRepo database.JobRepositoryInterface, job *BatchJob) error {
	if jobRepo == nil {
		return nil
	}

	dbJob, err := snapshotForPersist(job)
	if err != nil {
		job.controller.SetPersistError(err.Error())
		return err
	}
	if dbJob == nil {
		return nil
	}

	var (
		persistMsg         string
		persistErr         error
		acceptedGeneration = dbJob.EnvelopeGeneration
	)
	commit := func(candidate *models.Job) (uint64, error) {
		accepted, _, err := commitOrUpsertEnvelope(context.Background(), jobRepo, candidate)
		return accepted, err
	}
	if _, hasCommitter := jobRepo.(database.EnvelopeCommitter); hasCommitter && dbJob.EnvelopeGeneration == 0 {
		_, findErr := jobRepo.FindByID(context.Background(), job.ID.String())
		switch {
		case database.IsNotFound(findErr):
			persistErr = jobRepo.Upsert(context.Background(), dbJob)
			if persistErr == nil {
				acceptedGeneration = dbJob.EnvelopeGeneration
			}
		case findErr != nil:
			persistErr = findErr
		default:
			acceptedGeneration, persistErr = commit(dbJob)
		}
	} else {
		acceptedGeneration, persistErr = commit(dbJob)
	}
	if errors.Is(persistErr, database.ErrStaleEnvelopeGeneration) {
		latest, findErr := jobRepo.FindByID(context.Background(), job.ID.String())
		if findErr != nil {
			persistErr = findErr
		} else if latest == nil {
			persistErr = database.ErrNotFound
		} else if !samePersistEnvelope(dbJob, latest) {
			persistErr = database.ErrStaleEnvelopeGeneration
		} else {
			dbJob = latest
			acceptedGeneration, persistErr = commit(dbJob)
		}
	}
	if persistErr != nil {
		logging.Warnf("Failed to persist job %s in database: %v", job.ID.String(), persistErr)
		persistMsg = fmt.Sprintf("upsert failed: %v", persistErr)
		job.controller.SetPersistError(persistMsg)
		return fmt.Errorf("persist job %s: %w", job.ID.String(), persistErr)
	}
	job.mu.Lock()
	if dbJob.PruneVersion > job.pruneVersion {
		job.pruneVersion = dbJob.PruneVersion
	}
	job.mu.Unlock()
	advanceEnvelopeGeneration(job, acceptedGeneration)
	job.controller.SetPersistError("")
	return nil
}
