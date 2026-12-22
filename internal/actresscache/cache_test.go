package actresscache

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(data []byte) (int, error) { return f(data) }
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); require.NoError(t, err); return v }
}
func errOf[T any](_ T, err error) error { return err }
func testLimits() Limits {
	return Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
}
func testEvidence() []Evidence {
	d := sha256.Sum256([]byte("fixture dataset v1\n"))
	p := Provenance{SourceURL: "https://fixtures.invalid/source", DatasetSHA256: hex.EncodeToString(d[:]), ParserRevision: "fixture-v1", ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	return []Evidence{
		{Source: "fixture_a", SourceID: "actor-1", Provenance: p, Metadata: Metadata{FirstName: "Alpha", JapaneseName: "甲", Aliases: []string{"Alias B", "Alias A"}}, ExternalIDs: []ExternalID{{Namespace: "other", Value: "01"}, {Namespace: "dmm", Value: "7"}}},
		{Source: "fixture_b", SourceID: "actor-2", Provenance: p, Metadata: Metadata{FirstName: "Different", JapaneseName: "乙", Aliases: []string{"Alias C"}}, ExternalIDs: []ExternalID{{Namespace: "dmm", Value: "7"}}},
	}
}

func TestSnapshotBuildDecodeAndPrimitives(t *testing.T) {
	ctx := t.Context()
	recs := testEvidence()
	s := must(Build(ctx, recs, testLimits()))(t)
	require.Equal(t, "v1:fixture_a:YWN0b3ItMQ", must(SourceKey("fixture_a", "actor-1"))(t))
	res := must(s.Lookup("dmm", "7"))(t)
	require.True(t, res.Ambiguous && len(res.Candidates) == 2)
	for _, q := range []string{"07", "missing"} {
		require.Empty(t, must(s.Lookup("dmm", q))(t).Candidates)
	}
	require.Error(t, errOf(s.Lookup("DMM", "7")))
	_, ok := s.Get("v1:fixture:missing")
	require.False(t, ok)
	recs[0].Metadata.FirstName, recs[0].Metadata.ThumbnailURL = "Renamed", "https://fixtures.invalid/new.jpg"
	require.NotEqual(t, s.Digest(), must(Build(ctx, recs, testLimits()))(t).Digest())
	require.Equal(t, UniqueLookupResult{}, s.LookupUniqueKey(ExternalIDLookupKey{}))
	require.NotNil(t, s.LookupUniqueKey(must(NewExternalIDLookupKey("other", "01"))(t)).Candidate)
	require.Error(t, errOf(NewExternalIDLookupKey("DMM", "7")))
	require.Empty(t, must(Decode(ctx, bytes.NewReader(must(Build(ctx, nil, testLimits()))(t).Bytes()), testLimits()))(t).Records())
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, errOf(Build(cctx, testEvidence(), testLimits())), context.Canceled)
	require.ErrorIs(t, errOf(Decode(cctx, readerFunc(func([]byte) (int, error) { t.Fatal("read"); return 0, io.EOF }), testLimits())), context.Canceled)
	for _, e := range []error{errOf(SourceKey("fixture", "")), errOf(SourceKey("fixture", "bad\nID")), errOf(SourceKey("fixture", strings.Repeat("x", 257))), errOf(SourceKey("fixture", "\xff")), errOf(SourceKey("fixture.name", "id"))} {
		require.Error(t, e)
	}
	headerBytes := bytes.IndexByte(s.Bytes(), '\n') + 1
	for _, edit := range []func([]Evidence, *Limits){
		func(r []Evidence, _ *Limits) { r[1] = r[0] }, func(r []Evidence, _ *Limits) { r[0].SourceID = "" },
		func(r []Evidence, _ *Limits) { r[0].SourceID = " actor-1" }, func(r []Evidence, _ *Limits) { r[0].Source = "Fixture" },
		func(r []Evidence, _ *Limits) { r[0].Metadata.FirstName = string([]byte{0xff}) }, func(r []Evidence, _ *Limits) { r[0].Provenance = Provenance{} },
		func(r []Evidence, _ *Limits) { r[0].Provenance.DatasetSHA256 = strings.Repeat("A", 64) },
		func(r []Evidence, _ *Limits) { r[0].Provenance.SourceURL = "https://user:secret@fixtures.invalid/" },
		func(r []Evidence, _ *Limits) { r[0].Metadata.ThumbnailURL = "file:///media/a.jpg" },
		func(r []Evidence, _ *Limits) { r[0].Metadata.Aliases = []string{"same", "same"} },
		func(r []Evidence, _ *Limits) { r[0].ExternalIDs = append(r[0].ExternalIDs, r[0].ExternalIDs[0]) },
		func(_ []Evidence, l *Limits) { l.MaxBytes = 0 }, func(_ []Evidence, l *Limits) { l.MaxRecords = 1 },
		func(_ []Evidence, l *Limits) { l.MaxBytes = 2 }, func(_ []Evidence, l *Limits) { l.MaxRecordBytes = 1 },
		func(_ []Evidence, l *Limits) { l.MaxStringBytes = 1 }, func(_ []Evidence, l *Limits) { l.MaxBytes = int64(headerBytes) },
		func(_ []Evidence, l *Limits) { l.MaxTokensPerRecord = 10 },
		func(r []Evidence, _ *Limits) {
			r[0].Provenance.ObservedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		},
		func(r []Evidence, l *Limits) {
			l.MaxStringBytes = 64
			r[0].Metadata.Aliases = []string{strings.Repeat("a", 65)}
		},
		func(r []Evidence, _ *Limits) { r[0].ExternalIDs[0].Namespace = "DMM" },
		func(r []Evidence, _ *Limits) { r[0].Metadata.Aliases = []string{" \t"} },
		func(r []Evidence, _ *Limits) { r[0].Metadata = Metadata{}; r[0].ExternalIDs = nil },
		func(r []Evidence, l *Limits) {
			r[0].Metadata.Aliases = make([]string, 1<<18)
			l.MaxBytes, l.MaxRecordBytes, l.MaxAliases = 1024, 1024, math.MaxInt
		},
		func(_ []Evidence, l *Limits) { l.MaxTotalStringBytes = 32 },
		func(r []Evidence, l *Limits) {
			r[0].Metadata.FirstName = strings.Repeat("&", 2048)
			l.MaxRecordBytes = 4096
		},
	} {
		r, l := testEvidence(), testLimits()
		edit(r, &l)
		require.Error(t, errOf(Build(ctx, r, l)))
	}
	for _, capStr := range []int64{189, 194} {
		l := testLimits()
		l.MaxTotalStringBytes = capStr
		require.Error(t, errOf(Build(ctx, testEvidence()[:1], l)))
	}
	valid := s.Bytes()
	require.Error(t, errOf(Decode(ctx, nil, testLimits())))
	for _, pair := range [][2]string{
		{`"record_count":2`, `"record_count":0,"record_count":2`}, {`"source_id":"actor-1"`, `"source_id":"shadow","source_id":"actor-1"`},
		{`"parser_revision":"fixture-v1"`, `"parser_revision":"shadow","parser_revision":"fixture-v1"`}, {`"first_name":"Alpha"`, `"first_name":"shadow","first_name":"Alpha"`},
		{`"namespace":"dmm"`, `"namespace":"other","namespace":"dmm"`}, {`"source_id"`, `"Source_id"`}, {`"source_id"`, `"actor_id"`},
		{`"metadata":{"first_name":"Alpha","japanese_name":"甲","aliases":["Alias A","Alias B"]}`, `"metadata":null`},
		{`"record_count":2`, `"record_count":null`}, {`"schema_version":1`, `"schema_version":2`}, {`"record_count":2`, `"record_count":3`},
		{`"record_count":2`, `"record_count":1`}, {`"record_count":2`, `"other_count":2`}, {`"actor-1"`, `"\ud800"`}, {`"actor-1"`, `"\udc00"`},
		{`"record_count":2`, `"source":"unexpected","record_count":2`}, {`"record_count":2`, `"record_count":2.5`},
		{`"source_id":"actor-1"`, `"format":"unexpected","source_id":"actor-1"`}, {`"observed_at":"2026-01-02T03:04:05Z"`, `"observed_at":"not-a-date"`},
		{`"source_id":"actor-1"`, `"source\u005fid":"other","source_id":"actor-1"`}, {`["Alias A","Alias B"]`, strings.Repeat("[", 64) + `"Alias A"` + strings.Repeat("]", 64)},
	} {
		require.Error(t, errOf(Decode(ctx, bytes.NewReader(bytes.Replace(valid, []byte(pair[0]), []byte(pair[1]), 1)), testLimits())))
	}
	for _, raw := range [][]byte{
		nil, valid[:len(valid)-1], append(append([]byte(nil), valid...), '\n'), append(append([]byte(nil), valid...), '{', '}'),
		[]byte("\x1f\x8bcompressed\n"), bytes.Replace(valid, []byte("Alpha"), []byte{0xff}, 1),
		[]byte("{\"format\":\"x\\\n"), []byte("{\"format\":\"\\u12\n"), []byte("{\"format\":\"\\u00xy\"}\n"),
		[]byte("{\"format\":\"\\ud800\\u0041\"}\n"), []byte("{\"format\":\"\\ud800\\u00xy\"}\n"),
		[]byte("{\"format\":\"x\",7:0}\n"), []byte("{\"aliases\":[\"a\"}\n"), []byte("{} {}\n"), []byte("{}\n"),
		[]byte(strings.Repeat(`{"metadata":`, 10) + `{}` + strings.Repeat("}", 10) + "\n"),
	} {
		require.Error(t, errOf(Decode(ctx, bytes.NewReader(raw), testLimits())))
	}
	paired := must(Decode(ctx, bytes.NewReader(bytes.Replace(valid, []byte(`"actor-1"`), []byte(`"\ud83d\ude00"`), 1)), testLimits()))(t)
	rec, ok := paired.Get(must(SourceKey("fixture_a", "😀"))(t))
	require.True(t, ok && rec.SourceID == "😀")
	r, l := testEvidence()[0], testLimits()
	r.Metadata.FirstName, l.MaxStringBytes = strings.Repeat("é", 3000), 8000
	large := must(Build(ctx, []Evidence{r}, l))(t)
	require.Equal(t, large.Bytes(), must(Decode(ctx, bytes.NewReader(large.Bytes()), l))(t).Bytes())
	l = testLimits()
	l.MaxBytes = int64(len(valid))
	require.Error(t, errOf(Decode(ctx, io.MultiReader(bytes.NewReader(valid), strings.NewReader("x")), l)))
	sentinel := errors.New("late")
	require.ErrorIs(t, errOf(Decode(ctx, io.MultiReader(bytes.NewReader(valid), readerFunc(func([]byte) (int, error) { return 0, sentinel })), testLimits())), sentinel)
	for _, tc := range []struct {
		set   func(*Limits, int)
		exact int
	}{
		{func(l *Limits, n int) { l.MaxBytes = int64(n) }, len(valid)}, {func(l *Limits, n int) { l.MaxRecordBytes = n }, 430},
		{func(l *Limits, n int) { l.MaxRecords = n }, 2}, {func(l *Limits, n int) { l.MaxStringBytes = n }, 64},
		{func(l *Limits, n int) { l.MaxTotalStringBytes = int64(n) }, 364}, {func(l *Limits, n int) { l.MaxAliases = n }, 2},
		{func(l *Limits, n int) { l.MaxExternalIDs = n }, 2}, {func(l *Limits, n int) { l.MaxTokensPerRecord = n }, 44},
	} {
		l := testLimits()
		tc.set(&l, tc.exact)
		_ = must(Decode(ctx, bytes.NewReader(valid), l))(t)
		for _, v := range []int{tc.exact - 1, 0} {
			tc.set(&l, v)
			require.Error(t, errOf(Decode(ctx, bytes.NewReader(valid), l)))
		}
	}
	values := []string{"<>&\u2028\u2029😀", "quote\" slash\\ newline\n", "literal \\ud800 escaped text"}
	for ch := rune(0); ch < 128; ch++ {
		values = append(values, string(ch)+"claim")
	}
	for _, v := range values {
		recs := testEvidence()
		recs[0].Metadata.FirstName = v
		got := must(Decode(ctx, bytes.NewReader(must(Build(ctx, recs, testLimits()))(t).Bytes()), testLimits()))(t)
		er, _ := got.Get(must(SourceKey("fixture_a", "actor-1"))(t))
		require.Equal(t, v, er.Metadata.FirstName)
	}
	var store Store
	require.Nil(t, store.Current())
	pub := must(store.Replace(ctx, bytes.NewReader(valid), testLimits()))(t)
	require.Error(t, errOf(store.Replace(ctx, strings.NewReader("corrupt\n"), testLimits())))
	noRead := readerFunc(func([]byte) (int, error) { t.Error("read"); return 0, io.EOF })
	require.ErrorIs(t, errOf(store.Replace(cctx, noRead, testLimits())), context.Canceled)
	wctx, wcancel := context.WithCancel(ctx)
	entered, release, done, once := make(chan struct{}), make(chan struct{}), make(chan error, 1), sync.Once{}
	go func() {
		_, e := store.Replace(wctx, readerFunc(func(p []byte) (int, error) { close(entered); <-release; return copy(p, valid), io.EOF }), testLimits())
		done <- e
	}()
	<-entered
	require.ErrorIs(t, errOf(store.Replace(ctx, noRead, testLimits())), ErrBusy)
	wcancel()
	once.Do(func() { close(release) })
	require.ErrorIs(t, <-done, context.Canceled)
	repl := must(Build(ctx, recs, testLimits()))(t)
	require.ErrorIs(t, errOf(store.publish(cctx, repl)), context.Canceled)
	require.Same(t, pub, store.Current())
	require.Same(t, repl, must(store.publish(ctx, repl))(t))
	require.ErrorIs(t, errOf((contextReader{ctx: cctx, reader: bytes.NewReader([]byte("x"))}).Read(make([]byte, 4))), context.Canceled)
	sz := jsonSize{ctx: cctx, left: 100}
	sz.add(1)
	require.ErrorIs(t, sz.err, context.Canceled)
	sz = jsonSize{ctx: ctx, left: 100}
	sz.text("é")
	require.NoError(t, sz.err)
	rec0, lim0, used, lines := s.Records()[0], testLimits(), int64(0), bytes.Split(valid, []byte{'\n'})
	counted := &countReader{reader: bytes.NewReader(valid)}
	for _, err := range []error{
		errOf(prepareRecord(cctx, rec0, lim0, int64(lim0.MaxRecordBytes), &used)),
		errOf(assembleSnapshot(cctx, lines[0], nil)),
		errOf(assembleSnapshot(cctx, lines[0], []keyedEvidence{{record: rec0, encoded: lines[1]}})),
		errOf(readCacheLine(cctx, bufio.NewReader(counted), counted, lim0)),
		errOf((&jsonTokens{ctx: cctx, decoder: json.NewDecoder(bytes.NewReader(lines[1])), limits: lim0, totalStrings: &used}).next(false)),
	} {
		require.ErrorIs(t, err, context.Canceled)
	}
	measured := must(measureRecord(ctx, rec0, int64(lim0.MaxRecordBytes)))(t)
	require.Error(t, errOf(encodeEvidence(ctx, rec0, measured+1, lim0, &used)))
	lim0.MaxTokensPerRecord = 10
	require.Error(t, errOf(encodeEvidence(ctx, rec0, measured, lim0, &used)))
}
