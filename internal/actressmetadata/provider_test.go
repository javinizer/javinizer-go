package actressmetadata

import (
	"bytes"
	"context"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/stretchr/testify/require"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); require.NoError(t, err); return v }
}
func errOf[T any](_ T, err error) error { return err }
func claim(v string) Query              { return Query{Claim: &actresscache.ExternalID{Namespace: "dmm", Value: v}} }
func ref(source, id string) Query       { return Query{Reference: &Reference{Source: source, ID: id}} }

type boundaryCtx struct {
	context.Context
	calls            atomic.Int32
	reached, release chan struct{}
}

func (c *boundaryCtx) Err() error {
	if c.calls.Add(1) == 2 {
		close(c.reached)
		<-c.release
	}
	return c.Context.Err()
}

func TestSnapshotProvider(t *testing.T) {
	ctx := t.Context()
	lim := actresscache.Limits{MaxBytes: 100000, MaxRecordBytes: 10000, MaxRecords: 100, MaxStringBytes: 1000, MaxTotalStringBytes: 100000, MaxAliases: 10, MaxExternalIDs: 10, MaxTokensPerRecord: 200}
	old := must(actresscache.Decode(ctx, bytes.NewReader(must(os.ReadFile("../actresscache/testdata/evidence-v1.ndjson"))(t)), lim))(t)
	var store actresscache.Store
	_ = must(store.Replace(ctx, bytes.NewReader(old.Bytes()), lim))(t)
	p := must(NewSnapshotProvider(store.Current(), "fixture_a"))(t)
	_ = must(store.Replace(ctx, bytes.NewReader(must(actresscache.Build(ctx, nil, lim))(t).Bytes()), lim))(t)
	res := must(p.LookupEvidence(ctx, ref("fixture_a", "actor-1")))(t)
	require.Equal(t, Available, res.Outcome)
	require.Equal(t, old.Digest(), res.SnapshotDigest)
	res.Evidence.Metadata.Aliases[0] = "changed"
	require.NotEqual(t, "changed", must(p.LookupEvidence(ctx, ref("fixture_a", "actor-1")))(t).Evidence.Metadata.Aliases[0])
	require.Equal(t, Unmatched, must(must(NewSnapshotProvider(store.Current(), "fixture_a"))(t).LookupEvidence(ctx, ref("fixture_a", "actor-1")))(t).Outcome)
	require.Equal(t, NoSnapshot, must(must(NewSnapshotProvider(nil, "fixture_a"))(t).LookupEvidence(ctx, claim("7")))(t).Outcome)
	require.Equal(t, Ambiguous, must(must(NewSnapshotProvider(old, "fixture_a"))(t).LookupEvidence(ctx, claim("7")))(t).Outcome)
	r18 := NewR18DevSnapshotProvider(old)
	require.Equal(t, R18DevSource, r18.source)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, errOf(r18.LookupEvidence(cctx, claim("7"))), context.Canceled)
	recs := old.Records()[:1]
	recs[0].Source, recs[0].SourceID, recs[0].ExternalIDs = "r18dev", "7", nil
	rp := must(NewSnapshotProvider(must(actresscache.Build(ctx, recs, lim))(t), "r18dev"))(t)
	for _, q := range []Query{claim("7"), ref("dmm", "7"), ref("r18dev", recs[0].Metadata.JapaneseName)} {
		require.Equal(t, Unmatched, must(rp.LookupEvidence(ctx, q))(t).Outcome)
	}
	require.Equal(t, Available, must(rp.LookupEvidence(ctx, ref("r18dev", "7")))(t).Outcome)
	recs[0].ExternalIDs = []actresscache.ExternalID{{Namespace: "dmm", Value: "07"}}
	rp = must(NewSnapshotProvider(must(actresscache.Build(ctx, recs, lim))(t), "r18dev"))(t)
	for v, want := range map[string]Outcome{"7": Unmatched, "07": Available} {
		require.Equal(t, want, must(rp.LookupEvidence(ctx, claim(v)))(t).Outcome)
	}
	ap := must(NewSnapshotProvider(nil, "a"))(t)
	for _, q := range []Query{{}, {Reference: &Reference{Source: "a", ID: "7"}, Claim: claim("7").Claim}, ref("a", ""), claim(""), {Claim: &actresscache.ExternalID{Namespace: "DMM", Value: "7"}}} {
		require.Error(t, errOf(ap.LookupEvidence(ctx, q)))
	}
	require.Error(t, errOf((*SnapshotProvider)(nil).LookupEvidence(ctx, claim(""))))
	require.Error(t, errOf(NewSnapshotProvider(nil, "__skip__")))
	for i := range reflect.TypeOf((*SnapshotProvider)(nil)).NumMethod() {
		require.NotContains(t, strings.ToLower(reflect.TypeOf((*SnapshotProvider)(nil)).Method(i).Name), "scrape")
	}
	p = must(NewSnapshotProvider(must(actresscache.Build(ctx, old.Records()[:1], lim))(t), "fixture_a"))(t)
	for _, q := range []Query{ref("fixture_a", "actor-1"), ref("fixture_a", "missing"), claim("7"), claim("99")} {
		parent, cancel := context.WithCancel(ctx)
		bctx := &boundaryCtx{Context: parent, reached: make(chan struct{}), release: make(chan struct{})}
		done := make(chan error, 1)
		go func() { _, e := p.LookupEvidence(bctx, q); done <- e }()
		<-bctx.reached
		cancel()
		close(bctx.release)
		require.ErrorIs(t, <-done, context.Canceled)
	}
}
