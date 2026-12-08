package commandutil

import (
	"fmt"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
)

// BatchJobSpec is the per-run identity of a persisted batch job.
type BatchJobSpec struct {
	ID           string
	ProfileID    string
	Destination  string
	SkipOrganize bool
	DryRun       bool
}

func (b *bootstrapResult) NewPersistentBatchJob(cfg *config.Config, batchCfg worker.BatchJobConfig, files []string, spec BatchJobSpec) (worker.StandaloneJob, error) {
	if spec.ID == "" {
		spec.ID = models.NewJobID().String()
	}
	jobWF, err := b.NewJobWorkflow(spec.ID)
	if err != nil {
		return nil, err
	}
	repos := b.DB.Repositories()
	var initialPersistErr error
	storeOpts := []worker.JobStoreOption{
		worker.WithHistoryRepo(repos.HistoryRepo),
		worker.WithCollisionRepo(repos.CreditCollisionRepo),
		worker.WithSkipStartupRecovery(),
		worker.WithInitialPersistErrorReporter(func(err error) { initialPersistErr = err }),
	}
	if spec.DryRun {
		storeOpts = append(storeOpts, worker.WithPersistence(worker.NewNoopJobPersistence()))
	}
	jobStore := worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, cfg.System.TempDir, nil, nil, storeOpts...)
	emitter := eventlog.NewEmitter(repos.EventRepo)
	publicationFence, _ := repos.MovieRepo.(database.ApplyPublicationFencer)
	factory := worker.NewBatchJobFactory(jobStore, jobWF, b.Matcher, nil, batchCfg, emitter, publicationFence)
	persistUpdate, persistMode := persistedJobMode(spec.SkipOrganize)
	job := factory.CreatePersistentStandaloneJob(files, worker.BatchJobOptions{
		ID:                    spec.ID,
		ProfileID:             spec.ProfileID,
		Destination:           spec.Destination,
		OperationModeOverride: persistMode,
		Update:                persistUpdate,
		WF:                    jobWF,
	})
	if initialPersistErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrJobPersistenceFailed, initialPersistErr)
	}
	return job, nil
}
