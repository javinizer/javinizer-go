package worker

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/poster"
)

// JobStoreInterface defines the contract for the in-memory batch job store.
type JobStoreInterface interface {
	GetJob(id string) (*BatchJobStatus, bool)

	GetJobForControl(id string) (ControlledJob, bool)

	GetBatchJob(id string) (BatchJobInterface, bool)

	CreateJob(files []string, jobCfg ...*JobConfig) BatchJobInterface

	CreateJobBatch(files []string, jobCfg ...*JobConfig) *BatchJob

	DeleteJob(id string) error

	PersistJob(job *BatchJob) error

	PersistJobByID(id string) error

	ListJobs() []*BatchJobStatus

	CleanupStaleTempDirs(ctx context.Context) (int, error)

	SetReconstructionDeps(m matcher.MatcherInterface, pg poster.PosterGenerator, batchCfg BatchJobConfig)

	AcquireEditAccess(id string) (BatchJobInterface, func(), error)

	AcquireExclusionAccess(id string) (BatchJobInterface, func(), error)

	AcquireRescrapeAccess(id string) (ControlledJob, func(), error)

	JobGone(id string) bool

	AcquireSharedLease(id string) (func(), error)
}

var _ JobStoreInterface = (*JobStore)(nil)
