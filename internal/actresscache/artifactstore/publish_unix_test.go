//go:build darwin || linux

package artifactstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func publish(t *testing.T, s *Store, name string) Result {
	data, r := evidence(t, name)
	res := must(s.Publish(t.Context(), bytes.NewReader(data), r))(t)
	require.True(t, res.Published && res.FilesSynced && res.DirectorySynced)
	return res
}

func TestPublishFailureStagesGuardsAndRetries(t *testing.T) {
	ctx, sentinel := t.Context(), errors.New("injected")
	cctx, ccancel := context.WithCancel(ctx)
	ccancel()
	s, path := openStore(t)
	publish(t, s, "First")
	first := must(s.Load(ctx))(t)
	publish(t, s, "Second")
	require.NotEqual(t, first.Manifest.ArtifactSHA256, must(s.Load(ctx))(t).Manifest.ArtifactSHA256)
	publish(t, s, "Second")
	reopened := must(Open(path, limits()))(t)
	defer reopened.Close()
	_ = must(reopened.Load(ctx))(t)
	require.NoError(t, os.WriteFile(filepath.Join(path, "current.json"), []byte("corrupt"), 0600))
	rec := must(s.Load(ctx))(t)
	require.True(t, rec.Recovered)
	publish(t, s, "Third")
	d3, r3 := evidence(t, "Third")
	require.NoError(t, os.WriteFile(filepath.Join(path, rec.Manifest.ArtifactSHA256+".ndjson"), []byte("bad"), 0600))
	require.True(t, must(s.Publish(ctx, bytes.NewReader(d3), r3))(t).Published)

	failIf := func(cond bool, fn func() error) error {
		if cond {
			return sentinel
		}
		return fn()
	}
	for _, tc := range []struct {
		op   string
		n    int
		want error
	}{
		{"write", 1, sentinel}, {"short", 1, io.ErrShortWrite}, {"sync", 1, sentinel}, {"sync", 2, sentinel}, {"sync", 3, sentinel},
		{"close", 1, sentinel}, {"link", 1, sentinel}, {"rep", 1, sentinel}, {"rep", 2, sentinel}, {"dir", 1, sentinel}, {"dir", 2, sentinel}, {"dir", 3, sentinel},
	} {
		st, _ := openStore(t)
		publish(t, st, "First")
		before := must(st.Load(ctx))(t)
		d, rc := evidence(t, "Second")
		orig, c := st.ops, 0
		hit := func() bool { c++; return c == tc.n }
		switch tc.op {
		case "write":
			st.ops.write = func(*os.File, []byte) (int, error) { return 0, sentinel }
		case "short":
			st.ops.write = func(*os.File, []byte) (int, error) { return 0, nil }
		case "sync":
			st.ops.syncFile = func(f *os.File) error { return failIf(hit(), func() error { return orig.syncFile(f) }) }
		case "close":
			st.ops.closeFile = func(*os.File) error { return sentinel }
		case "link":
			st.ops.link = func(*os.Root, string, string) error { return sentinel }
		case "rep":
			st.ops.replace = func(r *os.Root, a, b string) error {
				return failIf(hit(), func() error { return orig.replace(r, a, b) })
			}
		case "dir":
			st.ops.syncDir = func(r *os.Root) error { return failIf(hit(), func() error { return orig.syncDir(r) }) }
		}
		res, err := st.Publish(ctx, bytes.NewReader(d), rc)
		require.ErrorIs(t, err, tc.want)
		if tc.op == "dir" && tc.n == 3 {
			require.True(t, res.Published && !res.DirectorySynced)
		} else {
			require.Equal(t, before.Manifest, must(st.Load(ctx))(t).Manifest)
		}
	}
	s2, p2 := openStore(t)
	publish(t, s2, "First")
	other := must(Open(p2, limits()))(t)
	defer other.Close()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	origSync, once := s2.ops.syncFile, sync.Once{}
	s2.ops.syncFile = func(f *os.File) error { once.Do(func() { close(entered); <-release }); return origSync(f) }
	d2, r2 := evidence(t, "Second")
	go func() { _, e := s2.Publish(context.Background(), bytes.NewReader(d2), r2); done <- e }()
	<-entered
	for _, target := range []*Store{s2, other} {
		require.ErrorIs(t, errOf(target.Publish(ctx, nil, r2)), ErrBusy)
	}
	_ = must(s2.Load(ctx))(t)
	close(release)
	require.NoError(t, <-done)
	require.ErrorIs(t, errOf(s2.Publish(cctx, nil, r2)), context.Canceled)
	require.Error(t, errOf(s2.Publish(ctx, nil, r2)))
	s2.ops = defaultOperations()
	ctx3, cancel3 := context.WithCancel(ctx)
	cnt := 0
	s2.ops.syncFile = func(f *os.File) error {
		cnt++
		if cnt == 3 {
			cancel3()
		}
		return f.Sync()
	}
	require.ErrorIs(t, errOf(s2.Publish(ctx3, bytes.NewReader(d3), r3)), context.Canceled)

	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(outside, []byte("x"), 0600))
	for _, setup := range []func(*Store, string, []byte, string){
		func(_ *Store, sp string, _ []byte, _ string) {
			_ = os.Symlink(outside, filepath.Join(sp, "current.json"))
		},
		func(_ *Store, sp string, _ []byte, _ string) {
			_ = os.Symlink(outside, filepath.Join(sp, ".writer.lock"))
		},
		func(_ *Store, sp string, _ []byte, n string) { _ = os.Symlink(outside, filepath.Join(sp, n)) },
		func(st *Store, _ string, _ []byte, _ string) { st.limits.MaxDirectoryEntries = 4 },
		func(st *Store, _ string, _ []byte, _ string) { st.limits.MaxStoredBytes = 1 },
		func(st *Store, _ string, d []byte, _ string) { st.limits.MaxStoredBytes = int64(len(d)) },
		func(_ *Store, sp string, _ []byte, _ string) {
			_ = os.WriteFile(filepath.Join(sp, "foreign"), nil, 0600)
		},
		func(_ *Store, sp string, _ []byte, _ string) { _ = os.Mkdir(filepath.Join(sp, ".stage-dir"), 0700) },
		func(st *Store, _ string, _ []byte, _ string) { st.limits.MaxManifestBytes = 1 },
	} {
		st, sp := openStore(t)
		d, rc := evidence(t, "Name")
		setup(st, sp, d, must(st.validate(ctx, d, rc))(t).Digest()+".ndjson")
		require.Error(t, errOf(st.Publish(ctx, bytes.NewReader(d), rc)))
	}
	shared, sym := t.TempDir(), filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Chmod(shared, 0777))
	require.NoError(t, os.Symlink(t.TempDir(), sym))
	require.Error(t, errOf(Open(shared, limits())))
	require.Error(t, errOf(Open(sym, limits())))

	st, sp := openStore(t)
	d, rc := evidence(t, "Whole")
	require.NoError(t, st.Close())
	for _, err := range []error{syncDirectory(st.root), errOf(st.lock()), st.capacity(ctx, 1, 1), errOf(st.stage(ctx, d)), errOf(st.Publish(ctx, bytes.NewReader(d), rc)), st.replaceSlot(ctx, "current.json", nil)} {
		require.Error(t, err)
	}
	live := must(Open(sp, limits()))(t)
	defer live.Close()
	require.NoError(t, os.Mkdir(filepath.Join(sp, "current.json"), 0700))
	for _, err := range []error{live.replaceSlot(ctx, "current.json", nil), errOf(live.Publish(ctx, bytes.NewReader([]byte("bad")), rc)), errOf(live.Publish(ctx, readerFunc(func([]byte) (int, error) { return 0, sentinel }), rc))} {
		require.Error(t, err)
	}
	require.ErrorIs(t, errOf(live.stage(cctx, nil)), context.Canceled)
	require.ErrorIs(t, live.capacity(cctx, 1, 1), context.Canceled)

	s3, p3 := openStore(t)
	name := must(s3.validate(ctx, d, rc))(t).Digest() + ".ndjson"
	require.NoError(t, os.WriteFile(filepath.Join(p3, name), []byte("wrong"), 0600))
	require.Error(t, s3.installObject(ctx, name, d))
	ctx4, cancel4 := context.WithCancel(ctx)
	s3.ops.syncFile = func(f *os.File) error { err := f.Sync(); cancel4(); return err }
	require.ErrorIs(t, s3.installObject(ctx4, "new.ndjson", d), context.Canceled)
	require.NoError(t, os.WriteFile(filepath.Join(p3, name), d, 0600))
	s3.ops = defaultOperations()
	nat, calls := s3.ops.openRead, 0
	s3.ops.openRead = func(r *os.Root, n string) (*os.File, error) {
		calls++
		if calls == 2 {
			return nil, sentinel
		}
		return nat(r, n)
	}
	require.ErrorIs(t, s3.installObject(ctx, name, d), sentinel)
	s3.ops = defaultOperations()
	require.NoError(t, os.Mkdir(filepath.Join(p3, "dir.ndjson"), 0700))
	require.Error(t, s3.installObject(ctx, "dir.ndjson", d))

	sl1, _ := openStore(t)
	sl1.ops.openFile = func(*os.Root, string, int, os.FileMode) (*os.File, error) { return nil, sentinel }
	require.ErrorIs(t, errOf(sl1.lock()), sentinel)
	sl2, _ := openStore(t)
	sl2.ops.lockHandle = func(*os.File) error { return sentinel }
	require.ErrorIs(t, errOf(sl2.lock()), sentinel)
	for _, mutate := range []func(*os.Root, string) error{
		func(*os.Root, string) error { return sentinel },
		func(r *os.Root, n string) error { return r.Symlink(".stage-s", n) },
		func(r *os.Root, n string) error { return r.Mkdir(n, 0700) },
		func(r *os.Root, n string) error { return r.WriteFile(n, bytes.Repeat([]byte("x"), 4097), 0600) },
		func(r *os.Root, n string) error { return r.WriteFile(n, []byte("bad\n"), 0600) },
		func(r *os.Root, n string) error { return r.WriteFile(n, []byte("o"), 0600) },
	} {
		reader, _ := openStore(t)
		publish(t, reader, "A")
		nat, once := reader.ops.openRead, false
		reader.ops.openRead = func(r *os.Root, n string) (*os.File, error) {
			if n == "current.json" && !once {
				once = true
				_ = r.Rename(n, ".stage-s")
				if err := mutate(r, n); err != nil {
					return nil, err
				}
				f, e := nat(r, n)
				if b, _ := r.ReadFile(n); string(b) == "o" {
					_ = r.Remove(n)
				}
				return f, e
			}
			return nat(r, n)
		}
		require.Error(t, errOf(reader.Load(ctx)))
	}
	for _, afterOpen := range []bool{false, true} {
		reader, _ := openStore(t)
		publish(t, reader, "A")
		nat := reader.ops.openRead
		reader.ops.openRead = func(r *os.Root, n string) (*os.File, error) {
			if strings.HasSuffix(n, ".ndjson") {
				var pinned *os.File
				if afterOpen {
					pinned, _ = nat(r, n)
				}
				b, _ := r.ReadFile(n)
				_ = r.Rename(n, ".stage-old")
				_ = r.WriteFile(n, b, 0600)
				if pinned != nil {
					return pinned, nil
				}
			}
			return nat(r, n)
		}
		require.Error(t, errOf(reader.Load(ctx)))
	}
	for _, finalPrev := range []bool{false, true} {
		reader, rp := openStore(t)
		writer := must(Open(rp, limits()))(t)
		defer writer.Close()
		publish(t, writer, "A")
		rctx, rcancel := context.WithCancel(ctx)
		defer rcancel()
		nat, cur, prev := reader.ops.openRead, 0, 0
		reader.ops.openRead = func(r *os.Root, n string) (*os.File, error) {
			if n == "current.json" || (finalPrev && n == "previous.json") {
				if n == "current.json" {
					cur++
				} else {
					prev++
				}
				ed, erc := evidence(t, fmt.Sprintf("G-%d-%d", cur, prev))
				_, _ = writer.Publish(ctx, bytes.NewReader(ed), erc)
				if !finalPrev || (n == "previous.json" && prev == manifestReadAttempts) {
					rcancel()
				}
			}
			return nat(r, n)
		}
		require.ErrorIs(t, errOf(reader.Load(rctx)), context.Canceled)
	}
}
