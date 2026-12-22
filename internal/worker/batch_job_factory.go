package worker

import (
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// BatchJobOptions carries per-call overrides for batch job construction.
type BatchJobOptions struct {
	ID                    string
	ProfileID             string
	Destination           string
	OperationModeOverride operationmode.OperationMode
	Update                *bool
	ApplyPlan             *applyplan.Plan
	WF                    workflow.WorkflowInterface
}

// BatchJobFactoryInterface encapsulates job construction and phase configuration.
type BatchJobFactoryInterface interface {
	CreateJob(files []string, opts BatchJobOptions) BatchJobInterface

	CreateStandaloneJob(files []string, opts BatchJobOptions) StandaloneJob

	CreatePersistentStandaloneJob(files []string, opts BatchJobOptions) StandaloneJob
}

type batchJobFactory struct {
	jobStore         JobStoreInterface
	wf               workflow.WorkflowInterface
	matcher          matcher.MatcherInterface
	posterGen        poster.PosterGenerator
	batchCfg         BatchJobConfig
	emitter          eventlog.EventEmitter
	publicationFence database.ApplyPublicationFencer
}

// NewBatchJobFactory creates a BatchJobFactoryInterface with the given infrastructure dependencies.
func NewBatchJobFactory(jobStore JobStoreInterface, wf workflow.WorkflowInterface, m matcher.MatcherInterface, posterGen poster.PosterGenerator, batchCfg BatchJobConfig, emitter eventlog.EventEmitter, publicationFence ...database.ApplyPublicationFencer) BatchJobFactoryInterface {
	var fence database.ApplyPublicationFencer
	if len(publicationFence) > 0 {
		fence = publicationFence[0]
	}
	return &batchJobFactory{
		jobStore:         jobStore,
		wf:               wf,
		matcher:          m,
		posterGen:        posterGen,
		batchCfg:         batchCfg,
		emitter:          emitter,
		publicationFence: fence,
	}
}

func (f *batchJobFactory) CreateJob(files []string, opts BatchJobOptions) BatchJobInterface {
	jobCfg := f.buildJobConfig(opts)
	return f.jobStore.CreateJob(files, jobCfg)
}

func (f *batchJobFactory) CreateStandaloneJob(files []string, opts BatchJobOptions) StandaloneJob {
	jobCfg := f.buildJobConfig(opts)
	memStore := NewInMemoryJobStore()
	job := memStore.CreateJobBatch(files, jobCfg)
	return newStandaloneJobFromBatchJob(job)
}

func (f *batchJobFactory) CreatePersistentStandaloneJob(files []string, opts BatchJobOptions) StandaloneJob {
	store, ok := f.jobStore.(*JobStore)
	if !ok || store == nil {
		return f.CreateStandaloneJob(files, opts)
	}
	job := store.CreateJobBatch(files, f.buildJobConfig(opts))
	return newStandaloneJobFromBatchJob(job)
}

func (f *batchJobFactory) buildJobConfig(opts BatchJobOptions) *JobConfig {
	wf := f.wf
	if opts.WF != nil {
		wf = opts.WF
	}
	deps := NewBatchJobDeps(wf, f.matcher, f.posterGen, f.batchCfg)
	if f.emitter != nil {
		deps.Emitter = f.emitter
	}
	deps.PublicationFence = f.publicationFence
	return &JobConfig{
		ID:                    opts.ID,
		ProfileID:             opts.ProfileID,
		Destination:           opts.Destination,
		OperationModeOverride: opts.OperationModeOverride,
		Update:                opts.Update,
		ApplyPlan:             applyplan.Clone(opts.ApplyPlan),
		BatchJobDeps:          deps,
	}
}

var _ BatchJobFactoryInterface = (*batchJobFactory)(nil)
