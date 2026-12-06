package actressmetadata

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/stretchr/testify/require"
)

type metadataBoundaryContext struct {
	context.Context
	errCalls atomic.Int32
	reached  chan struct{}
	release  chan struct{}
}

func (ctx *metadataBoundaryContext) Err() error {
	if ctx.errCalls.Add(1) == 2 {
		close(ctx.reached)
		<-ctx.release
	}
	return ctx.Context.Err()
}

func cancelAtMetadataBoundary(t *testing.T, call func(context.Context)) {
	t.Helper()
	parent, cancel := context.WithCancel(t.Context())
	ctx := &metadataBoundaryContext{Context: parent, reached: make(chan struct{}), release: make(chan struct{})}
	finished := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(ctx.release) }) }
	go func() {
		defer close(finished)
		call(ctx)
	}()
	defer func() {
		cancel()
		release()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("metadata call did not join after cleanup")
		}
	}()
	select {
	case <-ctx.reached:
	case <-finished:
		t.Fatal("metadata call returned before the requested cancellation boundary")
	case <-time.After(5 * time.Second):
		t.Fatal("metadata call did not reach the cancellation boundary")
	}
	cancel()
	release()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("metadata call did not return after cancellation")
	}
	require.ErrorIs(t, parent.Err(), context.Canceled)
}

func cloneQuery(q Query) Query {
	if q.Reference != nil {
		reference := *q.Reference
		q.Reference = &reference
	}
	if q.Claim != nil {
		claim := *q.Claim
		q.Claim = &claim
	}
	return q
}

func TestSnapshotCancellationAfterLookupDiscardsEvidence(t *testing.T) {
	snapshot, err := actresscache.Build(t.Context(), fixture(t).Records()[:1], limits())
	require.NoError(t, err)
	p := provider(t, snapshot, "fixture_a")
	before := snapshot.Bytes()
	for _, tc := range []struct {
		name string
		q    Query
		want Outcome
	}{
		{"matching_reference", ref("fixture_a", "actor-1"), Available},
		{"missing_reference", ref("fixture_a", "missing"), Unmatched},
		{"matching_claim", claim("7"), Available},
		{"missing_claim", claim("99"), Unmatched},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalQuery := cloneQuery(tc.q)
			baseline, baselineErr := p.LookupEvidence(t.Context(), tc.q)
			require.NoError(t, baselineErr)
			require.Equal(t, tc.want, baseline.Outcome)
			require.Equal(t, snapshot.Digest(), baseline.SnapshotDigest)
			if tc.want == Available {
				require.NotNil(t, baseline.Evidence)
			}

			var got Result
			var gotErr error
			cancelAtMetadataBoundary(t, func(ctx context.Context) {
				got, gotErr = p.LookupEvidence(ctx, tc.q)
			})
			require.ErrorIs(t, gotErr, context.Canceled)
			require.Equal(t, Result{}, got, "no outcome, digest or evidence may escape a cancelled lookup")
			require.Equal(t, originalQuery, tc.q)
			require.Equal(t, before, snapshot.Bytes())

			retried, retryErr := p.LookupEvidence(t.Context(), tc.q)
			require.NoError(t, retryErr)
			require.Equal(t, baseline, retried, "cancellation must not poison the pinned snapshot")
		})
	}
}
