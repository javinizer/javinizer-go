package worker

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type noopWorkflow struct{}

func (noopWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}
func (noopWorkflow) Apply(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (noopWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (noopWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (noopWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

type funcWorkflow struct {
	noopWorkflow
	scrapeFn func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
	applyFn  func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error)
}

func (f *funcWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if f.scrapeFn != nil {
		return f.scrapeFn(ctx, cmd)
	}
	return nil, nil, nil
}

func (f *funcWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	if f.applyFn != nil {
		return f.applyFn(ctx, cmd)
	}
	return nil, nil
}

type funcPosterGen struct {
	fn func(context.Context, string, *models.Movie) error
}

func (f funcPosterGen) GeneratePoster(ctx context.Context, jobID string, movie *models.Movie) error {
	if f.fn != nil {
		return f.fn(ctx, jobID, movie)
	}
	return nil
}
