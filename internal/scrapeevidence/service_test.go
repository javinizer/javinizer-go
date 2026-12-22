package scrapeevidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actressmetadata"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

func rec(id, name string, obs time.Time) actresscache.Evidence {
	return actresscache.Evidence{
		Source: r18Source, SourceID: id,
		Provenance:  actresscache.Provenance{SourceURL: "https://fixtures.invalid/dump?secret=x", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "v1", ObservedAt: obs},
		Metadata:    actresscache.Metadata{JapaneseName: name, Aliases: []string{"Whole Alias"}, FirstName: "No", LastName: "No", ThumbnailURL: "https://fixtures.invalid/img"},
		ExternalIDs: []actresscache.ExternalID{{Namespace: "dmm", Value: "7"}},
	}
}

func install(t *testing.T, dir, slot string, recs []actresscache.Evidence) string {
	t.Helper()
	snap, err := actresscache.Build(t.Context(), recs, offline.DefaultLimits().Store.Artifact)
	require.NoError(t, err)
	enc, _ := json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: snap.Digest(), ArtifactBytes: int64(len(snap.Bytes())), Source: r18dump.Receipt{SHA256: strings.Repeat("a", 64), Bytes: 1, Rows: len(recs), ActressRows: len(recs), EmptyActressBlock: len(recs) == 0}})
	require.NoError(t, os.WriteFile(filepath.Join(dir, snap.Digest()+".ndjson"), snap.Bytes(), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, slot), append(enc, '\n'), 0o600))
	return snap.Digest()
}

func svc(t *testing.T, dir string) *Service {
	t.Helper()
	s, err := New(Options{Enabled: true, ArtifactDirectory: dir, MaxAge: 24 * time.Hour})
	require.NoError(t, err)
	s.now = func() time.Time { return testNow }
	return s
}

func raw(ids ...string) *models.ScraperResult {
	r := &models.ScraperResult{Source: r18Source, Actresses: []models.ActressInfo{{DMMID: 7, JapaneseName: "Orig"}}}
	r.SetR18DumpActorReferences(ids)
	return r
}

func res(t *testing.T, s *Service, in []*models.ScraperResult, cached bool) *Report {
	t.Helper()
	ctx, rel := s.Begin(t.Context(), true)
	defer rel()
	return Resolve(ctx, in, cached)
}

type cancelAt struct {
	context.Context
	cancel    context.CancelFunc
	at, calls int
}

func (c *cancelAt) Err() error {
	if c.calls++; c.calls == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

type pFunc func(context.Context, actressmetadata.Query) (actressmetadata.Result, error)

func (fn pFunc) LookupEvidence(ctx context.Context, q actressmetadata.Query) (actressmetadata.Result, error) {
	return fn(ctx, q)
}

func TestServiceAllContracts(t *testing.T) {
	off, err := New(Options{})
	require.NoError(t, err)
	ctx, rel := off.Begin(t.Context(), false)
	rel()
	require.True(t, ctx == t.Context() && Resolve(ctx, []*models.ScraperResult{raw("7")}, false) == nil && Resolve(nil, nil, false) == nil)
	require.True(t, res(t, off, nil, false).Outcome == Disabled && res(t, nil, nil, false).Outcome == Unavailable)
	cCtx, cn := context.WithCancel(t.Context())
	cn()
	cCtx, cRel := (*Service)(nil).Begin(cCtx, true)
	nCtx, nRel := (*Service)(nil).Begin(nil, true)
	require.True(t, Resolve(cCtx, nil, false).Outcome == Cancelled && Resolve(nCtx, nil, false).Outcome == Unavailable)
	cRel()
	nRel()
	missing := filepath.Join(t.TempDir(), "none")
	require.Equal(t, Unavailable, res(t, svc(t, missing), nil, false).Outcome)
	_, err = os.Stat(missing)
	require.True(t, os.IsNotExist(err))
	for _, o := range []Options{{Enabled: true}, {MaxAge: time.Minute}, {MaxAge: 8761 * time.Hour}, {Enabled: true, MaxAge: time.Hour, ArtifactDirectory: "rel"}, {Enabled: true, MaxAge: time.Hour, ArtifactDirectory: t.TempDir() + "\x00"}} {
		_, err := New(o)
		require.Error(t, err)
	}

	dir := t.TempDir()
	dg := install(t, dir, "current.json", []actresscache.Evidence{rec("7", "Seven", testNow), rec("007", "Zero", testNow)})
	s := svc(t, dir)
	in := raw("7", "007", "missing", "7")
	before := in.Clone()
	rep := res(t, s, []*models.ScraperResult{in}, false)
	require.True(t, rep.Outcome == Available && rep.SnapshotDigest == dg && len(rep.Observations) == 3)
	require.Equal(t, before, in)
	enc, _ := json.Marshal(rep)
	for _, bad := range []string{"thumbnail", "external", "first_name", "secret", "dmm"} {
		require.NotContains(t, string(enc), bad)
	}
	cl := rep.Clone()
	cl.Observations[0].Aliases[0] = "x"
	*cl.Observations[0].ObservedAt = testNow.Add(time.Hour)
	require.True(t, rep.Observations[0].Aliases[0] == "Whole Alias" && (*Report)(nil).Clone() == nil)
	rJSON := raw("7")
	require.NoError(t, json.Unmarshal([]byte(`{"source":"r18dev","r18_dump_actor_references":["7"]}`), rJSON))
	wrong := raw("7")
	wrong.Source = "dmm"
	for _, x := range [][]*models.ScraperResult{nil, {nil, wrong}, {raw([]string{}...)}} {
		require.Equal(t, NoSourceReference, res(t, s, x, false).Outcome)
	}
	require.Equal(t, NoSourceReference, res(t, s, []*models.ScraperResult{raw("7")}, true).Outcome)
	for _, x := range [][]*models.ScraperResult{{{Source: r18Source, Actresses: []models.ActressInfo{{DMMID: 7}}}}, {rJSON}, {raw("7"), {Source: r18Source}}} {
		require.Equal(t, UnsupportedIdentity, res(t, s, x, false).Outcome)
	}

	gdir := t.TempDir()
	a := install(t, gdir, "current.json", []actresscache.Evidence{rec("7", "A", testNow.Add(-time.Hour))})
	s = svc(t, gdir)
	ctxA, relA := s.BeginBatch(t.Context(), true, MaxReports)
	defer relA()
	install(t, gdir, "current.json", []actresscache.Evidence{rec("7", "B", testNow)})
	s.now = func() time.Time { return testNow.Add(48 * time.Hour) }
	var wg sync.WaitGroup
	for range MaxReports {
		wg.Go(func() { require.Equal(t, a, Resolve(ctxA, []*models.ScraperResult{raw("7")}, false).SnapshotDigest) })
	}
	wg.Wait()
	require.Equal(t, Stale, res(t, s, []*models.ScraperResult{raw("7")}, false).Outcome)
	s.now = func() time.Time { return testNow.Add(-time.Minute) }
	require.Equal(t, Future, res(t, s, []*models.ScraperResult{raw("7")}, false).Outcome)
	s.now = func() time.Time { return testNow }
	install(t, gdir, "previous.json", []actresscache.Evidence{rec("7", "Rec", testNow)})
	require.NoError(t, os.WriteFile(filepath.Join(gdir, "current.json"), []byte("bad"), 0o600))
	require.True(t, res(t, s, nil, false).Recovered)
	s = svc(t, gdir)
	require.Equal(t, "Rec", res(t, s, []*models.ScraperResult{raw("7")}, false).Observations[0].JapaneseName)

	var rels []func()
	for range MaxOperations {
		c, rl := s.Begin(t.Context(), true)
		rels = append(rels, rl)
		require.NotEqual(t, Busy, Resolve(c, nil, false).Outcome)
	}
	require.Equal(t, Busy, res(t, s, nil, false).Outcome)
	for _, rl := range rels {
		rl()
		rl()
	}
	ctx, rel = s.Begin(t.Context(), true)
	c2, cn2 := context.WithCancel(t.Context())
	carried := Carry(c2, ctx)
	cn2()
	off2, offRel := s.Begin(ctx, false)
	offRel()
	require.True(t, Resolve(carried, nil, false).Outcome == Cancelled && Resolve(Carry(ctx, nil), nil, false) == nil && Resolve(Carry(nil, nil), nil, false) == nil && Resolve(off2, nil, false) == nil)
	rel()
	require.Equal(t, Cancelled, Resolve(ctx, nil, false).Outcome)
	origLoad := s.load
	s.load = func(context.Context, string) (artifactstore.View, error) { panic("load panic") }
	for _, n := range []int{-1, 0, MaxReports + 1} {
		c, rl := s.BeginBatch(t.Context(), true, n)
		require.Equal(t, BudgetExceeded, Resolve(c, nil, false).Outcome)
		rl()
	}
	require.Panics(t, func() { _, _ = s.Begin(t.Context(), true) })
	c3, cn3 := context.WithCancel(t.Context())
	s.load = func(context.Context, string) (artifactstore.View, error) {
		cn3()
		return artifactstore.View{}, errors.New("x")
	}
	op3, rl3 := s.Begin(c3, true)
	require.Equal(t, Cancelled, Resolve(op3, nil, false).Outcome)
	rl3()
	s.load = origLoad
	ctx, rel = s.Begin(t.Context(), true)
	require.True(t, Resolve(ctx, []*models.ScraperResult{raw("7")}, false).Outcome == Available && Resolve(ctx, nil, false).Outcome == BudgetExceeded)
	rel()

	for _, at := range []int{2, 4, 5} {
		op, rl := s.Begin(t.Context(), true)
		st := op.Value(sessionKey{}).(*session)
		st.provider = pFunc(func(context.Context, actressmetadata.Query) (actressmetadata.Result, error) {
			return actressmetadata.Result{Outcome: actressmetadata.Unmatched, SnapshotDigest: st.base.SnapshotDigest}, nil
		})
		fc, fCn := context.WithCancel(t.Context())
		require.Equal(t, Cancelled, Resolve(Carry(&cancelAt{Context: fc, cancel: fCn, at: at}, op), []*models.ScraperResult{raw("7")}, false).Outcome)
		fCn()
		rl()
	}

	for _, tc := range []struct {
		want Outcome
		mut  func(*actressmetadata.Result, context.CancelFunc) error
	}{
		{ProviderFailed, func(*actressmetadata.Result, context.CancelFunc) error { return errors.New("fail") }},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error { o.SnapshotDigest = "x"; return nil }},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error { o.Evidence.Source = "dmm"; return nil }},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error { o.Evidence.SourceID = "7"; return nil }},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error { o.Evidence = nil; return nil }},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error {
			o.Evidence.Provenance = actresscache.Provenance{}
			return nil
		}},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error {
			o.Outcome = actressmetadata.Unmatched
			return nil
		}},
		{ProviderFailed, func(o *actressmetadata.Result, _ context.CancelFunc) error {
			o.Outcome, o.Evidence = "bad", nil
			return nil
		}},
		{Ambiguous, func(o *actressmetadata.Result, _ context.CancelFunc) error {
			o.Outcome, o.Evidence = actressmetadata.Ambiguous, nil
			return nil
		}},
		{Cancelled, func(_ *actressmetadata.Result, cn context.CancelFunc) error { cn(); return nil }},
	} {
		c, cn := context.WithCancel(t.Context())
		op, rl := s.Begin(c, true)
		st := op.Value(sessionKey{}).(*session)
		st.provider = pFunc(func(_ context.Context, q actressmetadata.Query) (actressmetadata.Result, error) {
			r := rec(q.Reference.ID, "N", testNow)
			o := actressmetadata.Result{Outcome: actressmetadata.Available, SnapshotDigest: st.base.SnapshotDigest, Evidence: &r}
			if q.Reference.ID == "7" {
				return o, nil
			}
			return o, tc.mut(&o, cn)
		})
		require.Equal(t, tc.want, Resolve(op, []*models.ScraperResult{raw("7", "007")}, false).Outcome)
		cn()
		rl()
	}

	bdir := t.TempDir()
	var recs []actresscache.Evidence
	var ids []string
	for i := range 8 {
		e := rec(fmt.Sprint(i), "N", testNow)
		e.Metadata.Aliases = []string{strings.Repeat("a", 4000), strings.Repeat("b", 4000), strings.Repeat("c", 4000)}
		recs, ids = append(recs, e), append(ids, fmt.Sprint(i))
	}
	install(t, bdir, "current.json", recs)
	bs := svc(t, bdir)
	for _, in := range [][]*models.ScraperResult{{raw(ids...)}, {raw(make([]string, 65)...)}, make([]*models.ScraperResult, 65)} {
		require.Equal(t, BudgetExceeded, res(t, bs, in, false).Outcome)
	}
	require.Equal(t, UnsupportedIdentity, res(t, bs, []*models.ScraperResult{raw("bad\x00ref")}, false).Outcome)

	op, rl := bs.Begin(t.Context(), true)
	st := op.Value(sessionKey{}).(*session)
	started, unblock, done, closed := make(chan struct{}), make(chan struct{}), make(chan *Report, 1), make(chan struct{})
	st.provider = pFunc(func(context.Context, actressmetadata.Query) (actressmetadata.Result, error) {
		close(started)
		<-unblock
		return actressmetadata.Result{Outcome: actressmetadata.Unmatched, SnapshotDigest: st.base.SnapshotDigest}, nil
	})
	go func() { done <- Resolve(op, []*models.ScraperResult{raw("0")}, false) }()
	<-started
	require.False(t, st.mu.TryLock())
	go func() { rl(); close(closed) }()
	close(unblock)
	require.Equal(t, Unmatched, (<-done).Outcome)
	<-closed
	for u, want := range map[string]string{"https://u:p@fixtures.invalid/p?t=1#f": "https://fixtures.invalid/p", "http://fixtures.invalid?": "http://fixtures.invalid", "file:///s": "", "bad": "", "https://[": ""} {
		require.Equal(t, want, offline.PresentationURL(u))
	}
}
