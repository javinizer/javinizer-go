package progress

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProgress(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, NoopProgress, FromContext(ctx))
	assert.Equal(t, ctx, WithReporter(ctx, nil))
	assert.NotPanics(t, func() { NoopProgress.Report(ProgressStepScrape, 1, "done") })
	assert.Panics(t, func() { FromContext(nil) })
	var called int
	ctx = WithReporter(ctx, ReporterFunc(func(ProgressStep, float64, string) { called++ }))
	FromContext(ctx).Report(ProgressStepScrape, 0.5, "halfway")
	assert.Equal(t, 1, called)
}
