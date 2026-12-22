package fanout

import (
	"context"

	"golang.org/x/sync/errgroup"
)

// BoundedFanOut dispatches work items across a bounded errgroup, collecting outcomes via a buffered channel.
func BoundedFanOut[T any, I any](
	ctx context.Context,
	maxWorkers int,
	items []I,
	work func(egCtx context.Context, item I) T,
) []T {
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(maxWorkers)

	outcomeCh := make(chan T, len(items))

	for _, item := range items {
		eg.Go(func() error {
			outcome := work(egCtx, item)
			outcomeCh <- outcome
			return nil
		})
	}

	go func() {
		_ = eg.Wait()
		close(outcomeCh)
	}()

	outcomes := make([]T, 0, len(items))
	for o := range outcomeCh {
		outcomes = append(outcomes, o)
	}

	return outcomes
}
