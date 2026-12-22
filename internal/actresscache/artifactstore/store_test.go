package artifactstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/stretchr/testify/require"
)

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); require.NoError(t, err); return v }
}
func errOf[T any](_ T, err error) error { return err }
func limits() Limits {
	return Limits{MaxDirectoryEntries: 100, MaxStoredBytes: 1 << 20, MaxManifestBytes: 4096, MaxSourceBytes: 10000, MaxSourceRows: 100, Artifact: actresscache.Limits{MaxBytes: 10000, MaxRecordBytes: 2000, MaxRecords: 100, MaxStringBytes: 512, MaxTotalStringBytes: 10000, MaxAliases: 10, MaxExternalIDs: 10, MaxTokensPerRecord: 100}}
}
func evidence(t *testing.T, name string) ([]byte, r18dump.Receipt) {
	input := "COPY public.derived_actress (id,name_romaji) FROM stdin;\na\t" + name + "\n\\.\n"
	s, r, err := r18dump.Convert(t.Context(), strings.NewReader(input), actresscache.Provenance{SourceURL: "https://r18.dev/dump", ParserRevision: "copy-v1", ObservedAt: time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)}, r18dump.Limits{MaxInputBytes: 10000, MaxLineBytes: 1024, MaxRows: 100, Output: limits().Artifact})
	require.NoError(t, err)
	return s.Bytes(), r
}
func openStore(t *testing.T) (*Store, string) {
	p := t.TempDir()
	s := must(Open(p, limits()))(t)
	t.Cleanup(func() { _ = s.Close() })
	return s, p
}
func mustJSON(t *testing.T, m Manifest) []byte { return append(must(json.Marshal(m))(t), '\n') }
func writeSlot(t *testing.T, path, slot string, data []byte, r r18dump.Receipt) Manifest {
	s := must(actresscache.Decode(t.Context(), bytes.NewReader(data), limits().Artifact))(t)
	m := Manifest{1, "supplied-file-only", s.Digest(), int64(len(data)), r}
	require.NoError(t, os.WriteFile(filepath.Join(path, s.Digest()+".ndjson"), data, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(path, slot), mustJSON(t, m), 0600))
	return m
}
func writeRef(t *testing.T, path string, data []byte) string {
	d := fmt.Sprintf("%x", sha256.Sum256(data))
	require.NoError(t, os.WriteFile(filepath.Join(path, d+".ndjson"), data, 0600))
	return d
}

type refPauseCtx struct {
	context.Context
	calls            atomic.Int32
	pauseAt          int32
	reached, release chan struct{}
}

func (c *refPauseCtx) Err() error {
	if c.calls.Add(1) == c.pauseAt {
		close(c.reached)
		<-c.release
	}
	return c.Context.Err()
}

func TestStoreLoadValidationSyscallsAndReferenced(t *testing.T) {
	ctx, sentinel := t.Context(), errors.New("err")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	s, path := openStore(t)
	require.ErrorIs(t, errOf(s.Load(ctx)), ErrEmpty)
	data, r := evidence(t, "Whole Name")
	m := writeSlot(t, path, "current.json", data, r)
	require.Equal(t, m, must(s.Load(ctx))(t).Manifest)
	writeSlot(t, path, "previous.json", data, r)
	mj := string(mustJSON(t, m))
	for _, bad := range []string{"{", "{}\n", `{"version":1,"version":1}` + "\n", strings.Replace(mj, `"version":1`, `"version":2`, 1), strings.Replace(mj, `supplied-file-only`, `complete-upstream`, 1), strings.Replace(mj, m.ArtifactSHA256, "../../outside", 1)} {
		require.NoError(t, os.WriteFile(filepath.Join(path, "current.json"), []byte(bad), 0600))
		require.True(t, must(s.Load(ctx))(t).Recovered)
	}
	require.NoError(t, os.WriteFile(filepath.Join(path, m.ArtifactSHA256+".ndjson"), []byte("corrupt"), 0600))
	require.Error(t, errOf(s.Load(ctx)))
	require.ErrorIs(t, errOf(s.Load(cctx)), context.Canceled)
	for _, edit := range []func(*r18dump.Receipt){
		func(r *r18dump.Receipt) { r.SHA256 = "BAD" }, func(r *r18dump.Receipt) { r.SHA256 = strings.Repeat("0", 64) },
		func(r *r18dump.Receipt) { r.Bytes = 0 }, func(r *r18dump.Receipt) { r.Bytes = 10001 },
		func(r *r18dump.Receipt) { r.Rows = -1 }, func(r *r18dump.Receipt) { r.Rows = 101 },
		func(r *r18dump.Receipt) { r.ActressRows, r.EmptyActressBlock = 0, true }, func(r *r18dump.Receipt) { r.EmptyActressBlock = true },
	} {
		cp := r
		edit(&cp)
		require.Error(t, errOf(s.validate(ctx, data, cp)))
	}
	require.Error(t, errOf(s.validate(ctx, []byte("garbage"), r)))
	require.Error(t, errOf(s.validate(ctx, append([]byte(" "), data...), r)))
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0600))
	for _, p := range []string{"relative", filepath.Join(t.TempDir(), "missing"), file} {
		require.Error(t, errOf(Open(p, limits())))
	}
	for _, edit := range []func(*Limits){
		func(l *Limits) { l.MaxManifestBytes = 0 }, func(l *Limits) { l.MaxManifestBytes = 1<<20 + 1 },
		func(l *Limits) { l.MaxSourceRows = 0 }, func(l *Limits) { l.MaxDirectoryEntries = 1_000_001 }, func(l *Limits) { l.Artifact.MaxBytes = 0 },
	} {
		l := limits()
		edit(&l)
		require.Error(t, errOf(Open(t.TempDir(), l)))
	}
	require.NoError(t, os.Mkdir(filepath.Join(path, "dir"), 0700))
	require.Error(t, errOf(s.readRegular(ctx, "dir", 4096)))
	require.NoError(t, os.WriteFile(filepath.Join(path, "oversize"), []byte("ab"), 0600))
	require.Error(t, errOf(s.readRegular(ctx, "oversize", 1)))
	require.ErrorIs(t, errOf(readBounded(ctx, io.MultiReader(strings.NewReader("x"), readerFunc(func([]byte) (int, error) { return 0, sentinel })), 10)), sentinel)
	require.Error(t, errOf(readBounded(ctx, strings.NewReader("xx"), 1)))
	require.ErrorIs(t, errOf(readBounded(cctx, strings.NewReader("x"), 10)), context.Canceled)
	ctx2, cancel2 := context.WithCancel(ctx)
	require.ErrorIs(t, errOf(readBounded(ctx2, readerFunc(func([]byte) (int, error) { cancel2(); return 0, io.EOF }), 10)), context.Canceled)

	for _, edit := range []func(*Manifest){
		func(ms *Manifest) { ms.ArtifactBytes++ },
		func(ms *Manifest) { ms.Source.ActressRows, ms.Source.EmptyActressBlock = 0, true },
		func(ms *Manifest) { ms.Source.SHA256 = strings.Repeat("0", 64) },
	} {
		st, sp := openStore(t)
		d, rc := evidence(t, "Whole")
		ms := writeSlot(t, sp, "current.json", d, rc)
		edit(&ms)
		require.NoError(t, os.WriteFile(filepath.Join(sp, "current.json"), mustJSON(t, ms), 0600))
		require.Error(t, errOf(st.Load(ctx)))
	}
	stD, spD := openStore(t)
	dD, rcD := evidence(t, "Whole")
	msD := writeSlot(t, spD, "current.json", dD, rcD)
	dD[len(dD)-2] ^= 1
	require.NoError(t, os.WriteFile(filepath.Join(spD, msD.ArtifactSHA256+".ndjson"), dD, 0600))
	require.Error(t, errOf(stD.Load(ctx)))
	require.ErrorIs(t, errOf(openWithRoot(t.TempDir(), limits(), func(string) (*os.Root, error) { return nil, sentinel })), sentinel)
	require.ErrorIs(t, errOf(openWithRoot(t.TempDir(), limits(), func(p string) (*os.Root, error) { root, e := os.OpenRoot(p); _ = root.Close(); return root, e })), os.ErrClosed)
	rp := filepath.Join(t.TempDir(), "root")
	require.NoError(t, os.Mkdir(rp, 0700))
	require.Error(t, errOf(openWithRoot(rp, limits(), func(p string) (*os.Root, error) {
		require.NoError(t, os.Rename(p, p+"-orig"))
		require.NoError(t, os.Mkdir(p, 0700))
		r, e := os.OpenRoot(p)
		t.Cleanup(func() { _ = r.Close() })
		return r, e
	})))
	stR, spR := openStore(t)
	require.NoError(t, os.WriteFile(filepath.Join(spR, "obj"), []byte("orig"), 0600))
	natR := stR.ops.openRead
	stR.ops.openRead = func(*os.Root, string) (*os.File, error) { return nil, sentinel }
	require.Error(t, errOf(stR.readRegular(ctx, "obj", 100)))
	stR.ops.openRead = func(r *os.Root, n string) (*os.File, error) { f, e := natR(r, n); _ = f.Close(); return f, e }
	require.Error(t, errOf(stR.readRegular(ctx, "obj", 100)))
	stR.ops.openRead = func(r *os.Root, n string) (*os.File, error) {
		_ = r.Rename(n, n+"-s")
		_ = r.WriteFile(n, []byte("r"), 0600)
		return natR(r, n)
	}
	require.Error(t, errOf(stR.readRegular(ctx, "obj", 100)))
	st1, sp1 := openStore(t)
	require.NoError(t, os.WriteFile(filepath.Join(sp1, ".stage-x"), []byte("x"), 0600))
	st1.ops.readDir = func(*os.File, int) ([]os.DirEntry, error) { return nil, sentinel }
	require.ErrorIs(t, st1.capacity(ctx, 1, 1), sentinel)
	st1.ops = defaultOperations()
	st1.ops.entryInfo = func(os.DirEntry) (os.FileInfo, error) { return nil, sentinel }
	require.ErrorIs(t, st1.capacity(ctx, 1, 1), sentinel)
	sr, _ := openStore(t)
	sr.ops.openRead = func(*os.Root, string) (*os.File, error) { t.Fatal("io"); return nil, nil }
	zero := strings.Repeat("0", 64)
	for _, d := range []string{"", "a", strings.Repeat("0", 63), strings.Repeat("0", 65), strings.Repeat("A", 64), strings.Repeat("g", 64), "../" + strings.Repeat("0", 61), zero + ".ndjson"} {
		require.Error(t, errOf(sr.LoadReferencedSnapshot(ctx, d)))
	}
	require.ErrorIs(t, errOf(sr.LoadReferencedSnapshot(cctx, zero)), context.Canceled)
	for _, setup := range []func(*Store, string, []byte) string{
		func(*Store, string, []byte) string { return zero },
		func(_ *Store, sp string, d []byte) string {
			_ = os.WriteFile(filepath.Join(sp, zero+".ndjson"), d, 0600)
			return zero
		},
		func(_ *Store, sp string, _ []byte) string { return writeRef(t, sp, []byte("malformed\n")) },
		func(_ *Store, sp string, d []byte) string { return writeRef(t, sp, append([]byte(" "), d...)) },
		func(_ *Store, sp string, d []byte) string {
			recs := must(actresscache.Decode(ctx, bytes.NewReader(d), limits().Artifact))(t).Records()
			recs[0].Source = "other"
			return writeRef(t, sp, must(actresscache.Build(ctx, recs, limits().Artifact))(t).Bytes())
		},
		func(_ *Store, sp string, _ []byte) string {
			_ = os.Mkdir(filepath.Join(sp, zero+".ndjson"), 0700)
			return zero
		},
		func(_ *Store, sp string, _ []byte) string {
			_ = os.Symlink(filepath.Join(sp, currentManifest), filepath.Join(sp, zero+".ndjson"))
			return zero
		},
		func(st *Store, sp string, d []byte) string {
			st.limits.Artifact.MaxBytes = int64(len(d) - 1)
			return writeRef(t, sp, d)
		},
	} {
		st, sp := openStore(t)
		d, rc := evidence(t, "Current")
		writeSlot(t, sp, currentManifest, d, rc)
		require.Error(t, errOf(st.LoadReferencedSnapshot(ctx, setup(st, sp, d))))
	}
	st, sp := openStore(t)
	require.Empty(t, must(st.LoadReferencedSnapshot(ctx, writeRef(t, sp, must(actresscache.Build(ctx, nil, limits().Artifact))(t).Bytes())))(t).Records())
	d, _ := evidence(t, "Pinned")
	recs := must(actresscache.Decode(ctx, bytes.NewReader(d), limits().Artifact))(t).Records()
	r2 := recs[0]
	r2.SourceID = "pinned-2"
	dig := writeRef(t, sp, must(actresscache.Build(ctx, append(recs, r2), limits().Artifact))(t).Bytes())
	probe := &refPauseCtx{Context: ctx}
	_ = must(st.LoadReferencedSnapshot(probe, dig))(t)
	parent, cancelP := context.WithCancel(ctx)
	pctx := &refPauseCtx{Context: parent, pauseAt: probe.calls.Load(), reached: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, e := st.LoadReferencedSnapshot(pctx, dig); done <- e }()
	<-pctx.reached
	cancelP()
	close(pctx.release)
	require.ErrorIs(t, <-done, context.Canceled)
}
