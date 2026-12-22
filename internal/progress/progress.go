// Package progress provides context-scoped progress reporting for long-running operations (scrape, apply).
package progress

import "context"

// ProgressStep represents a step name in the progress reporting pipeline.
type ProgressStep string

// Progress step constants.
const (
	ProgressStepScrape   ProgressStep = "scrape"
	ProgressStepOrganize ProgressStep = "organize"
	ProgressStepDownload ProgressStep = "download"
	ProgressStepNFO      ProgressStep = "nfo"
	ProgressStepApply    ProgressStep = "apply"
)

// ProgressReporter is the contract for emitting progress updates during a long-running operation.
type ProgressReporter interface {
	Report(step ProgressStep, pct float64, msg string)
}

// ReporterFunc is a function adapter that satisfies ProgressReporter.
type ReporterFunc func(step ProgressStep, pct float64, msg string)

// Report calls the underlying function.
func (f ReporterFunc) Report(step ProgressStep, pct float64, msg string) {
	f(step, pct, msg)
}

type noopProgress struct{}

func (noopProgress) Report(ProgressStep, float64, string) {}

// NoopProgress is the default ProgressReporter returned by FromContext when no reporter has been injected.
var NoopProgress ProgressReporter = noopProgress{}

type reporterKey struct{}

// WithReporter returns a new context carrying the given ProgressReporter.
func WithReporter(ctx context.Context, r ProgressReporter) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, reporterKey{}, r)
}

// FromContext returns the ProgressReporter stored in ctx, or NoopProgress if none was set.
func FromContext(ctx context.Context) ProgressReporter {
	if r, ok := ctx.Value(reporterKey{}).(ProgressReporter); ok {
		return r
	}
	return NoopProgress
}
