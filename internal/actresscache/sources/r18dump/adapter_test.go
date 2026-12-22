package r18dump

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/stretchr/testify/require"
)

const header = "COPY public.derived_actress (id, name_romaji, image_url, name_kanji, name_kana) FROM stdin;\n"
const fixture = header + "001\tJane Doe\tbare.jpg\t日本名\tかな\n\\.\n-- complete local input\n"

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error)                   { return f(p) }
func errOf3(_ *actresscache.Snapshot, _ Receipt, err error) error { return err }

func TestConvertShapesLimitsErrorsAndAdmission(t *testing.T) {
	ctx := t.Context()
	budgets := func() Limits {
		return Limits{10000, 1024, 100, actresscache.Limits{MaxBytes: 10000, MaxRecordBytes: 2000, MaxRecords: 100, MaxStringBytes: 512, MaxTotalStringBytes: 10000, MaxAliases: 10, MaxExternalIDs: 10, MaxTokensPerRecord: 100}}
	}
	prov := actresscache.Provenance{SourceURL: "https://r18.dev/dump", ParserRevision: "r18-copy-v1", ObservedAt: time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)}
	conv := func(in string, l Limits) (*actresscache.Snapshot, Receipt) {
		s, r, e := Convert(ctx, strings.NewReader(in), prov, l)
		require.NoError(t, e)
		return s, r
	}
	for i, in := range []string{
		header + "\\.\n", "COPY \"public\".\"derived_actress\" (\"name_romaji\", \"id\", \"name_kana\") FROM stdin;\nWhole Name\tabc\tWhole Name\n\\.\n",
		header + "a\t\\N\t\\N\t日本\t\\N\n\\.\n", header + "a\t\\\\N\t\\N\t\\N\t\\N\n\\.\n", "COPY public.other (id) FROM stdin;\nx\n\\.\n" + fixture,
	} {
		_, r := conv(in, budgets())
		require.Equal(t, i == 0, r.EmptyActressBlock)
	}
	for _, in := range []string{
		"", "-- no block\n", header, header + "a\tJane\t\\N\t\\N\t\\N\n", strings.TrimSuffix(fixture, "\n"),
		header + "a\tb\n\\.\n", header + "\\N\tJane\t\\N\t\\N\t\\N\n\\.\n", header + " \tJane\t\\N\t\\N\t\\N\n\\.\n",
		header + "a\t\\N\t\\N\t\\N\t\\N\n\\.\n", header + "a\t\\q\t\\N\t\\N\t\\N\n\\.\n", header + "a\tend\\\t\\N\t\\N\t\\N\n\\.\n",
		header + "a\tJane\x00\t\\N\t\\N\t\\N\n\\.\n", fixture + "\xff\n", strings.ReplaceAll(fixture, "\n", "\r\n"),
		fixture + header + "\\.\n", "COPY public.derived_actress (name_romaji) FROM stdin;\n\\.\n",
		"COPY public.derived_actress (id,id) FROM stdin;\n\\.\n", "COPY public.derived_actress (id,unknown) FROM stdin;\n\\.\n",
		"COPY public.derived_actress (id,1bad) FROM stdin;\n\\.\n", "COPY public.derived_actress FROM stdin;\n\\.\n",
		fixture + "COPY invalid\n", header + "a\tJane\t\\N\t\\N\t\\N\na\tJane\t\\N\t\\N\t\\N\n\\.\n",
	} {
		require.Error(t, errOf3(Convert(ctx, strings.NewReader(in), prov, budgets())))
	}
	l := budgets()
	l.MaxInputBytes, l.MaxLineBytes, l.MaxRows, l.Output.MaxRecords = int64(len(fixture)), len(strings.TrimSuffix(header, "\n")), 1, 1
	conv(fixture, l)
	for _, edit := range []func(*Limits){
		func(l *Limits) { l.MaxInputBytes-- }, func(l *Limits) { l.MaxLineBytes-- }, func(l *Limits) { l.MaxRows = 0 },
		func(l *Limits) { l.MaxInputBytes = 0 }, func(l *Limits) { l.MaxInputBytes = 1<<63 - 1 }, func(l *Limits) { l.MaxLineBytes = 0 },
		func(l *Limits) { l.MaxLineBytes = 1<<20 + 1 }, func(l *Limits) { l.Output.MaxBytes = 0 }, func(l *Limits) { l.Output.MaxRecords = 0 }, func(l *Limits) { l.MaxLineBytes = 16 },
	} {
		c := l
		edit(&c)
		require.Error(t, errOf3(Convert(ctx, strings.NewReader(fixture), prov, c)))
	}
	double := strings.Replace(fixture, "\\.\n", "002\tOther\t\\N\t\\N\t\\N\n\\.\n", 1)
	for _, edit := range []func(*Limits){func(l *Limits) { l.MaxRows = 1 }, func(l *Limits) { l.Output.MaxRecords = 1 }, func(l *Limits) { l.Output.MaxTotalStringBytes = 300 }} {
		c := budgets()
		edit(&c)
		require.Error(t, errOf3(Convert(ctx, strings.NewReader(double), prov, c)))
	}
	sentinel := errors.New("late")
	require.ErrorIs(t, errOf3(Convert(ctx, io.MultiReader(strings.NewReader(fixture), readerFunc(func([]byte) (int, error) { return 0, sentinel })), prov, budgets())), sentinel)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, errOf3(Convert(cctx, strings.NewReader(fixture), prov, budgets())), context.Canceled)
	require.ErrorIs(t, (&collector{ctx: cctx}).add(r18devdump.DumpRow{}), context.Canceled)
	cctx, cancel = context.WithCancel(ctx)
	require.ErrorIs(t, errOf3(Convert(cctx, readerFunc(func(p []byte) (int, error) { cancel(); return copy(p, fixture), nil }), prov, budgets())), context.Canceled)
	cctx, cancel = context.WithCancel(ctx)
	require.ErrorIs(t, errOf3(Convert(cctx, io.MultiReader(strings.NewReader(fixture), readerFunc(func([]byte) (int, error) { cancel(); return 0, io.EOF })), prov, budgets())), context.Canceled)
	n, err := (&lineGate{ctx: ctx}).Read(nil)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Error(t, errOf3(Convert(ctx, nil, prov, budgets())))
	for _, edit := range []func(*actresscache.Provenance){
		func(p *actresscache.Provenance) { p.DatasetSHA256 = strings.Repeat("a", 64) }, func(p *actresscache.Provenance) { p.SourceURL = "file:///tmp/dump" },
		func(p *actresscache.Provenance) { p.ParserRevision = "" }, func(p *actresscache.Provenance) { p.ParserRevision = "\xff" },
		func(p *actresscache.Provenance) { p.ParserRevision = strings.Repeat("a", 513) }, func(p *actresscache.Provenance) { p.ObservedAt = time.Time{} },
		func(p *actresscache.Provenance) { p.ObservedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }, func(p *actresscache.Provenance) { p.SourceURL = "https://%xx" },
		func(p *actresscache.Provenance) { p.SourceURL = "https://user:secret@r18.dev/" }, func(p *actresscache.Provenance) { p.SourceURL = "https://r18.dev/#fragment" },
	} {
		p := prov
		edit(&p)
		require.Error(t, errOf3(Convert(ctx, strings.NewReader(header+"\\.\n"), p, budgets())))
	}
	empty, err := actresscache.Build(ctx, nil, budgets().Output)
	require.NoError(t, err)
	l = budgets()
	l.Output.MaxBytes, l.Output.MaxRecordBytes = int64(len(empty.Bytes())), len(empty.Bytes())-1
	conv(header+"\\.\n", l)
	p := prov
	p.DatasetSHA256 = strings.Repeat("0", 64)
	single, err := actresscache.Build(ctx, []actresscache.Evidence{{Source: "r18dev", SourceID: "a", Provenance: p, Metadata: actresscache.Metadata{Aliases: []string{"Jane"}}}}, budgets().Output)
	require.NoError(t, err)
	for i, edit := range []func(*actresscache.Limits){func(o *actresscache.Limits) { o.MaxBytes = int64(len(single.Bytes())) }, func(o *actresscache.Limits) { o.MaxTotalStringBytes = 250 }, func(*actresscache.Limits) {}} {
		out := budgets().Output
		edit(&out)
		c := collector{ctx: ctx, provenance: p, limits: out, usedBytes: int64(len(empty.Bytes())), seen: map[string]bool{}}
		row := r18devdump.DumpRow{Table: "derived_actress", Columns: []string{"id", "name_romaji"}, Values: []string{"a", "Jane"}}
		require.NoError(t, c.add(row))
		if i != 2 {
			row.Values[0] = "b"
		}
		require.Error(t, c.add(row))
	}
	var b strings.Builder
	b.WriteString("COPY public.derived_actress (id,name_romaji) FROM stdin;\n")
	for i := range 11 {
		fmt.Fprintf(&b, "%d\tWhole\n", i)
	}
	b.WriteString("\\.\n")
	s11, _ := conv(b.String(), budgets())
	l = budgets()
	l.Output.MaxBytes = int64(len(s11.Bytes())) - 1
	require.Error(t, errOf3(Convert(ctx, strings.NewReader(b.String()), prov, l)))
	s, r := conv(fixture, budgets())
	out := budgets().Output
	out.MaxBytes = 1
	require.Error(t, errOf3(buildResult(ctx, s.Records(), prov, r, out)))
	d, err := actresscache.Decode(ctx, bytes.NewReader(s.Bytes()), budgets().Output)
	require.NoError(t, err)
	require.Equal(t, s.Bytes(), d.Bytes())
}
