package worker

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type stubPhaseWorkflow struct {
	workflow.WorkflowInterface
	scrapeCalled bool
	applyCalled  bool
	lastApplyCmd workflow.ApplyCmd
}

func (s *stubPhaseWorkflow) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	s.scrapeCalled = true
	return &scrape.ScrapeResult{
		Status: scrape.StatusCompleted,
		Movie: &models.Movie{
			ID:        cmd.MovieID,
			ContentID: "cid-" + cmd.MovieID,
			Title:     "Test Movie",
		},
	}, &workflow.OrchestrationMeta{}, nil
}

func (s *stubPhaseWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.applyCalled = true
	s.lastApplyCmd = cmd
	return &workflow.ApplyResult{
		Movie: cmd.Movie,
	}, nil
}

func TestStandaloneJob_SetApplyPhaseRuntimeSwapsWorkflowAndBatchCfg(t *testing.T) {
	scrapeWF := &stubPhaseWorkflow{}
	applyWF := &stubPhaseWorkflow{}

	scrapeBatchCfg := BatchJobConfig{
		MaxWorkers:      1,
		WorkerTimeout:   5 * time.Second,
		ScraperPriority: []string{"r18dev"},
		NFOEnabled:      true,
	}
	applyBatchCfg := BatchJobConfig{
		MaxWorkers:      2,
		WorkerTimeout:   10 * time.Second,
		ScraperPriority: []string{"dmm"},
		NFOEnabled:      false,
	}

	factory := NewBatchJobFactory(nil, scrapeWF, nil, nil, scrapeBatchCfg, nil)
	job := factory.CreateStandaloneJob([]string{"/src/ABC-123.mp4"}, BatchJobOptions{
		Destination: "/dest",
	})
	job.SetRunOptions(
		factory.NewScrapeConfig(nil, false, false),
		ApplyPhaseConfig{
			Destination: "/dest",
			GenerateNFO: true,
		},
	)
	job.SetApplyPhaseRuntime(applyWF, applyBatchCfg)

	require.NoError(t, job.Run(context.Background()))
	assert.True(t, scrapeWF.scrapeCalled)
	assert.False(t, scrapeWF.applyCalled)
	assert.False(t, applyWF.scrapeCalled)
	assert.True(t, applyWF.applyCalled)
	assert.False(t, applyWF.lastApplyCmd.GenerateNFO)
}
