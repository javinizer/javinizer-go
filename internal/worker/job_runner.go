package worker

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type runnableJob interface {
	StartScrape(ctx context.Context, files []string, cfg ScrapePhaseConfig) error
	StartApply(ctx context.Context, cfg ApplyPhaseConfig) error
	Wait() error

	GetStatus() *BatchJobStatus
}

var (
	_ runnableJob = (ControlledJob)(nil)
)

// JobRunner orchestrates the sequential scrape→apply workflow.
type JobRunner struct {
	job           runnableJob
	scrapeCfg     *ScrapePhaseConfig
	applyCfg      *ApplyPhaseConfig
	batchCfg      BatchJobConfig
	applyWF       workflow.WorkflowInterface
	applyBatchCfg *BatchJobConfig
}

// NewJobRunner creates a JobRunner for the given ControlledJob.
func NewJobRunner(job ControlledJob, batchCfg BatchJobConfig) *JobRunner {
	return &JobRunner{job: job, batchCfg: batchCfg}
}

// SetRunOptions stores scrape and apply phase configs that Run() will use.
func (r *JobRunner) SetRunOptions(scrapeCfg ScrapePhaseConfig, applyCfg ApplyPhaseConfig) {
	r.scrapeCfg = &scrapeCfg
	r.applyCfg = &applyCfg
}

// SetApplyPhaseRuntime sets the workflow and batch config used during the apply phase.
func (r *JobRunner) SetApplyPhaseRuntime(wf workflow.WorkflowInterface, batchCfg BatchJobConfig) {
	r.applyWF = wf
	cfgCopy := batchCfg
	r.applyBatchCfg = &cfgCopy
}

func defaultApplyPhaseConfig(destination string) ApplyPhaseConfig {
	return ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{
			VideoCollisionPolicy: "fail",
			MoveFiles:            true,
			ForceUpdate:          false,
		},
		MergeOptions: workflow.MergeOptions{
			ForceOverwrite: true,
		},
		Destination: destination,
		GenerateNFO: true,
		Download:    true,
	}
}

// Run executes the full scrape→apply pipeline sequentially.
func (r *JobRunner) Run(ctx context.Context) error {
	status := r.job.GetStatus()
	jobID := status.ID.String()

	if r.batchCfg.MaxWorkers <= 0 && r.batchCfg.WorkerTimeout <= 0 && len(r.batchCfg.ScraperPriority) == 0 {
		return fmt.Errorf("job %s: cannot run — batch config not configured (provide JobConfig.BatchCfg at creation)", jobID)
	}

	files := status.Files

	if len(files) == 0 {
		return nil
	}

	scrapeCfg := ScrapePhaseConfig{
		Force:  false,
		Strict: false,
	}
	if r.scrapeCfg != nil {
		scrapeCfg = *r.scrapeCfg
	} else {
		scrapeCfg.SelectedScrapers = r.batchCfg.ScraperPriority
	}

	if err := r.job.StartScrape(ctx, files, scrapeCfg); err != nil {
		return fmt.Errorf("scrape phase failed to start: %w", err)
	}

	if err := r.job.Wait(); err != nil {
		return fmt.Errorf("scrape phase failed: %w", err)
	}

	status = r.job.GetStatus()
	hasCompleted := false
	for _, result := range status.Results {
		if result.Status == models.JobStatusCompleted && result.Movie != nil {
			hasCompleted = true
			break
		}
	}
	if !hasCompleted {
		return nil
	}

	effectiveApplyBatchCfg := r.batchCfg
	if r.applyWF != nil {
		if setter, ok := r.job.(interface {
			SetWorkflow(workflow.WorkflowInterface)
		}); ok {
			setter.SetWorkflow(r.applyWF)
		}
	}
	if r.applyBatchCfg != nil {
		effectiveApplyBatchCfg = *r.applyBatchCfg
		if setter, ok := r.job.(interface{ SetBatchCfg(BatchJobConfig) }); ok {
			setter.SetBatchCfg(effectiveApplyBatchCfg)
		}
	}

	applyCfg := defaultApplyPhaseConfig(status.Destination)
	if r.applyCfg != nil {
		applyCfg = *r.applyCfg
	}
	if applyCfg.GenerateNFO {
		applyCfg.GenerateNFO = effectiveApplyBatchCfg.NFOEnabled
	}

	if err := r.job.StartApply(ctx, applyCfg); err != nil {
		return fmt.Errorf("apply phase failed to start: %w", err)
	}

	if err := r.job.Wait(); err != nil {
		return fmt.Errorf("apply phase failed: %w", err)
	}

	return nil
}
