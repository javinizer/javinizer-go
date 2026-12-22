package fsutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func admitAll(string, os.FileInfo) error { return nil }

func sha256HexW(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeTempIdentity(t *testing.T, fs afero.Fs, path string) *BoundInstallIdentity {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, path, []byte("seed"), 0o644))
	info, err := fs.Stat(path)
	require.NoError(t, err)
	return NewWeakBoundInstallIdentity(info)
}

func newMkdirAllFailFS(base afero.Fs, err error) *hookFS {
	return &hookFS{Fs: base, mkdirAll: func(string, os.FileMode) error { return err }}
}

func newMidStreamFailFS(base afero.Fs, quota int, err error) *hookFS {
	return &hookFS{Fs: base, open: func(name string) (afero.File, error) {
		fh, oerr := base.Open(name)
		if oerr != nil {
			return nil, oerr
		}
		seen := 0
		return &hookFile{File: fh, read: func(p []byte) (int, error) {
			if seen >= quota {
				return 0, err
			}
			n, rerr := fh.Read(p)
			seen += n
			return n, rerr
		}}, nil
	}}
}

type midStreamMutator struct {
	fs      afero.Fs
	body    []byte
	quota   int
	mutated bool
}

func (m *midStreamMutator) open(name string) (afero.File, error) {
	fh, err := m.fs.Open(name)
	if err != nil {
		return nil, err
	}
	seen := 0
	return &hookFile{File: fh, read: func(p []byte) (int, error) {
		if !m.mutated && seen >= m.quota {
			m.mutated = true
			if err := afero.WriteFile(m.fs, name, m.body, 0o644); err != nil {
				return 0, err
			}
		}
		n, rerr := fh.Read(p)
		seen += n
		return n, rerr
	}}, nil
}

var verifiedCopyLanes = []struct {
	name string
	run  func(afero.Fs, string, string, VerifiedSourceProof) (string, error)
}{
	{"digest lane", func(fs afero.Fs, s, d string, p VerifiedSourceProof) (string, error) {
		dg, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, s, d, p, stagingFileMode())
		return dg, err
	}},
	{"copy lane", func(fs afero.Fs, s, d string, p VerifiedSourceProof) (string, error) {
		return "", CopyFileNoReplaceVerified(fs, s, d, p)
	}},
}

func seedCopyFault(t *testing.T, body string) (afero.Fs, string, string) {
	t.Helper()
	root := t.TempDir()
	src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
	writeFileOS(t, src, body, 0o644)
	return afero.NewOsFs(), src, dst
}

func TestVerifiedInstall_ObserveAndUnlinkContracts(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in.srt", []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/out.srt", []byte("old"), 0o644))
	id, err := CopyFileNoReplaceVerifiedInstall(fs, "/in.srt", "/out.srt", admitAll)
	require.ErrorIs(t, err, ErrPublishCollision)
	assert.Nil(t, id)
	assert.Equal(t, []byte("old"), mustReadBytes(t, fs, "/out.srt"))

	seed := writeTempIdentity(t, fs, "/seed.srt")
	obs, err := ObserveVerifiedInstall(fs, "/absent.srt", seed)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Nil(t, obs)
	_, err = ObserveVerifiedInstall(fs, "/x", nil)
	require.Error(t, err)
	require.Error(t, UnlinkVerifiedInstall(fs, "/dst.srt", nil))
	same, err := sameBoundInstallObject(fs, "/dst.srt", nil, seed)
	require.NoError(t, err)
	assert.False(t, same)

	strongID := &BoundInstallIdentity{info: writeTempIdentity(t, fs, "/dst.srt").FileInfo(), device: 1, inode: 2, ok: true}
	_, err = ObserveVerifiedInstall(fs, "/dst.srt", strongID)
	require.ErrorIs(t, err, ErrPublishCompleted)
	require.ErrorIs(t, UnlinkVerifiedInstall(fs, "/dst.srt", strongID), ErrPublishCompleted)

	indetFS := &hookLstaterFS{
		hookFS: hookFS{Fs: fs, stat: func(string) (os.FileInfo, error) { return nil, errors.New("stat indet") }},
		lstat:  func(string) (os.FileInfo, bool, error) { return nil, false, errors.New("lstat indet") },
	}
	_, err = ObserveVerifiedInstall(indetFS, "/dst.srt", seed)
	require.ErrorIs(t, err, ErrPublishCompleted)

	osfs, dir := afero.NewOsFs(), t.TempDir()
	owned, dst := filepath.Join(dir, "owned.srt"), filepath.Join(dir, "dst.srt")
	writeFileOS(t, owned, "owned", 0o644)
	writeFileOS(t, dst, "foreign", 0o644)
	info := stubOSStat(t, owned)
	dev, ino, ok := BoundObjectIdentity(osfs, owned, info)
	require.True(t, ok)
	require.ErrorIs(t, UnlinkVerifiedInstall(osfs, dst, &BoundInstallIdentity{info: info, device: dev, inode: ino, ok: true}), ErrTakeAsideForeign)
	assert.Equal(t, "foreign", mustReadOS(t, dst))

	if runtime.GOOS != "windows" {
		s, d := filepath.Join(dir, "in.srt"), filepath.Join(dir, "out.srt")
		writeFileOS(t, s, "ours", 0o644)
		cid, err := CopyFileNoReplaceVerifiedInstall(osfs, s, d, admitAll)
		require.NoError(t, err)
		require.NoError(t, osfs.Remove(d))
		require.NoError(t, os.Symlink(s, d))
		_, oerr := ObserveVerifiedInstall(osfs, d, cid)
		require.ErrorIs(t, oerr, ErrPublishSuccessorUnproven)
	}
}

func TestCopyFileNoReplaceDigest_AndVerifiedFaults(t *testing.T) {
	sentinel := errors.New("wedged")
	base, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
	content := make([]byte, 300000)
	for i := range content {
		content[i] = byte(i * 31)
	}
	require.NoError(t, os.WriteFile(src, content, 0o644))
	digest, err := copyFileNoReplaceDigest(base, src, dst)
	require.NoError(t, err)
	assert.Equal(t, sha256HexW(content), digest)

	again, err := copyFileNoReplaceDigest(base, filepath.Join(root, "absent.mkv"), filepath.Join(root, "x"))
	require.Error(t, err)
	assert.Empty(t, again)

	d2, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, filepath.Join(root, "out2", "dst.mkv"), admitAll, stagingFileMode())
	require.NoError(t, err)
	assert.Equal(t, sha256HexW(content), d2)

	d3, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, filepath.Join(root, "out3", "dst.mkv"), func(string, os.FileInfo) error { return errors.New("denied") }, stagingFileMode())
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.Empty(t, d3)

	_, err = copyFileNoReplaceDigest(newMkdirAllFailFS(base, sentinel), src, filepath.Join(root, "out4", "dst.mkv"))
	require.ErrorIs(t, err, sentinel)

	openFail := &hookFS{Fs: base, open: func(n string) (afero.File, error) {
		if filepath.Clean(n) == filepath.Clean(src) {
			return nil, sentinel
		}
		return base.Open(n)
	}}
	d4, err := copyFileNoReplaceDigest(openFail, src, filepath.Join(root, "out5", "dst.mkv"))
	require.ErrorIs(t, err, sentinel)
	assert.Empty(t, d4)
	d5, _, err := CopyFileNoReplaceVerifiedDigestMode(openFail, src, filepath.Join(root, "out6", "dst.mkv"), admitAll, stagingFileMode())
	require.ErrorIs(t, err, sentinel)
	assert.Empty(t, d5)

	if runtime.GOOS != "windows" {
		prev := publishNoClobberProbe
		publishNoClobberProbe = func(afero.Fs, string, string) error { return sentinel }
		t.Cleanup(func() { publishNoClobberProbe = prev })
		d6, err := copyFileNoReplaceDigest(base, src, filepath.Join(root, "out7", "dst.mkv"))
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, d6)
		publishNoClobberProbe = prev
	}

	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs) afero.Fs
		srcAdjust func(string) string
		wantIs    error
	}{
		{"mkdir", func(fs afero.Fs) afero.Fs { return newMkdirAllFailFS(fs, sentinel) }, nil, sentinel},
		{"missing source", func(fs afero.Fs) afero.Fs { return fs }, func(s string) string { return filepath.Join(filepath.Dir(s), "absent.mkv") }, nil},
		{"handle stat", func(fs afero.Fs) afero.Fs {
			return &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
				fh, err := fs.Open(n)
				if err != nil {
					return nil, err
				}
				return newStatFailFile(fh, sentinel), nil
			}}
		}, nil, sentinel},
		{"mid-stream", func(fs afero.Fs) afero.Fs { return newMidStreamFailFS(fs, 8, sentinel) }, nil, sentinel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, s, d := seedCopyFault(t, "payload for verified fault legs")
			if tc.srcAdjust != nil {
				s = tc.srcAdjust(s)
			}
			dg, _, err := CopyFileNoReplaceVerifiedDigestMode(tc.wrap(fs), s, d, admitAll, stagingFileMode())
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			} else {
				require.Error(t, err)
			}
			assert.Empty(t, dg)
		})
	}
}

func TestCopyFileNoReplaceVerified_MidStreamMutationAndReproof(t *testing.T) {
	admitted := []byte("admitted pre-copy source state")
	mutant := bytes.Repeat([]byte("MID-STREAM REWRITE "), 256)
	for _, lane := range verifiedCopyLanes {
		for _, kind := range []string{"memfs", "osfs"} {
			t.Run(lane.name+"/"+kind, func(t *testing.T) {
				var base afero.Fs
				var src, dst, root string
				if kind == "osfs" {
					base, root = afero.NewOsFs(), t.TempDir()
					src, dst = filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
					require.NoError(t, os.WriteFile(src, admitted, 0o644))
				} else {
					base, root = afero.NewMemMapFs(), "/"
					src, dst = filepath.FromSlash("/in/src.mkv"), filepath.FromSlash("/out/dst.mkv")
					require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o755))
					require.NoError(t, afero.WriteFile(base, src, admitted, 0o644))
				}
				proof, _ := verifyProofOf(t, base, src)
				mut := &midStreamMutator{fs: base, body: mutant, quota: 4}
				dg, err := lane.run(&hookLstaterFS{hookFS: hookFS{Fs: base, open: mut.open}}, src, dst, proof)
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				assert.Empty(t, dg)
				assert.True(t, mut.mutated)
				assert.Equal(t, mutant, mustReadBytes(t, base, src))
			})
		}
		t.Run(lane.name+"/reproof_stat_fault", func(t *testing.T) {
			sentinel := errors.New("re-inspect wedged")
			base, root := afero.NewOsFs(), t.TempDir()
			src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
			writeFileOS(t, src, "payload", 0o644)
			calls := 0
			fault := &hookFS{Fs: base, open: func(n string) (afero.File, error) {
				fh, err := base.Open(n)
				if err != nil {
					return nil, err
				}
				return &hookFile{File: fh, stat: func() (os.FileInfo, error) {
					if calls++; calls > 1 {
						return nil, sentinel
					}
					return fh.Stat()
				}}, nil
			}}
			_, err := lane.run(fault, src, dst, admitAll)
			require.ErrorIs(t, err, sentinel)
			assert.NotErrorIs(t, err, ErrTakeAsideForeign)
		})
	}
}

func TestCopyStreamNoReplaceInstallReproof_AndPartialDigest(t *testing.T) {
	sentinel := errors.New("wedged")
	t.Run("stream install reproof faults", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("aa"), 0o644))
		require.NoError(t, fs.MkdirAll("/out", 0o755))
		fin, _ := fs.Open("/in/a.mp4")
		defer fin.Close()
		broken := &hookFile{File: fin, read: func(p []byte) (int, error) {
			if len(p) > 1 {
				p = p[:1]
			}
			n, _ := fin.Read(p)
			return n, sentinel
		}}
		_, err := copyStreamNoReplaceInstallReproof(fs, broken, "/out/x.mp4", nil)
		require.Error(t, err)

		f2, _ := fs.Open("/in/a.mp4")
		defer f2.Close()
		_, err = copyStreamNoReplaceInstallReproof(fs, f2, "/out/x.mp4", func() error { return errors.New("reproof missed") })
		require.ErrorContains(t, err, "reproof missed")

		require.NoError(t, afero.WriteFile(fs, "/out/occ.mp4", []byte("occ"), 0o644))
		f3, _ := fs.Open("/in/a.mp4")
		defer f3.Close()
		_, err = copyStreamNoReplaceInstallReproof(fs, f3, "/out/occ.mp4", nil)
		require.Error(t, err)

		victim := ""
		wrapped := &hookLstaterFS{hookFS: hookFS{Fs: fs}, lstat: func(n string) (os.FileInfo, bool, error) {
			if n == victim {
				return nil, false, sentinel
			}
			return fs.(afero.Lstater).LstatIfPossible(n)
		}}
		_, err = CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/ok.mp4", nil)
		require.NoError(t, err)
		victim = "/out/y.mp4"
		_, _ = CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/y.mp4", nil)
	})

	t.Run("partial copy digest faults", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib/dir", 0o755))
		require.NoError(t, afero.WriteFile(base, "/lib/p.bin", make([]byte, 2*CopyPartialDigestSpan+3), 0o644))
		_, _, err := PartialCopyDigest(base, "/lib/dir")
		require.ErrorContains(t, err, "not a regular file")
		for _, tc := range []struct {
			name    string
			openErr error
			wrap    func(afero.File) *hookFile
			wantSub string
		}{
			{"open", sentinel, nil, "open artifact for partial digest"},
			{"stat", nil, func(f afero.File) *hookFile { return newStatFailFile(f, sentinel) }, "inspect artifact for partial digest"},
			{"head", nil, func(f afero.File) *hookFile {
				return &hookFile{File: f, readAt: func([]byte, int64) (int, error) { return 0, sentinel }}
			}, "head"},
			{"tail", nil, func(f afero.File) *hookFile {
				return &hookFile{File: f, readAt: func(p []byte, off int64) (int, error) {
					if off >= 1 {
						return 0, sentinel
					}
					return f.ReadAt(p, off)
				}}
			}, "tail"},
			{"close", nil, func(f afero.File) *hookFile {
				return &hookFile{File: f, close: func() error { return sentinel }}
			}, "close partial digest"},
		} {
			h := &hookFS{Fs: base, open: func(n string) (afero.File, error) {
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				fh, err := base.Open(n)
				if err != nil || tc.wrap == nil {
					return fh, err
				}
				return tc.wrap(fh), nil
			}}
			_, _, err := PartialCopyDigest(h, "/lib/p.bin")
			require.ErrorContains(t, err, tc.wantSub, tc.name)
			require.ErrorIs(t, err, sentinel, tc.name)
		}
	})
}

func TestReproofModeDrift_AndWrapperCopyIdentity(t *testing.T) {
	fs, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "source")
	require.NoError(t, afero.WriteFile(fs, p, []byte("unchanged bytes"), 0o600))
	require.NoError(t, fs.Chmod(p, 0o644))
	t.Cleanup(func() { _ = fs.Chmod(p, 0o600) })
	f, err := fs.Open(p)
	require.NoError(t, err)
	defer f.Close()
	info, _ := f.Stat()
	reproof := reproofStreamedSource(f, info, p, "test", "handle")
	require.NoError(t, reproof())
	require.NoError(t, os.Chmod(p, 0o444))
	require.ErrorIs(t, reproof(), ErrTakeAsideForeign)

	for _, digest := range []bool{false, true} {
		for _, swap := range []bool{false, true} {
			t.Run(fmt.Sprintf("digest=%v/swap=%v", digest, swap), func(t *testing.T) {
				base, dst := afero.NewOsFs(), filepath.Join(t.TempDir(), "output")
				h := &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(s, d string) error {
					if err := base.Rename(s, d); err != nil {
						return err
					}
					if swap && d == dst {
						info, _ := base.Stat(d)
						body, _ := afero.ReadFile(base, d)
						_ = base.Rename(d, d+".saved")
						_ = afero.WriteFile(base, d, body, info.Mode())
						return base.Chtimes(d, info.ModTime(), info.ModTime())
					}
					return nil
				}}}
				src := filepath.Join(t.TempDir(), "source")
				writeFileOS(t, src, "same bytes", 0o600)
				sf, _ := h.Open(src)
				defer sf.Close()
				var id *BoundInstallIdentity
				if digest {
					_, id, err = copyStreamNoReplaceDigestReproof(h, sf, dst, nil, 0o600)
				} else {
					id, err = copyStreamNoReplaceInstallReproof(h, sf, dst, nil)
				}
				if swap {
					require.True(t, PublishSuccessorUnproven(err))
					require.True(t, PublishCompleted(err))
					require.Nil(t, id)
				} else {
					require.NoError(t, err)
					dev, ino, strong := id.ObjectIdentity()
					require.True(t, strong)
					cd, ci, cs := BoundObjectIdentity(h, dst, stubOSStat(t, dst))
					require.True(t, cs)
					require.Equal(t, [2]uint64{dev, ino}, [2]uint64{cd, ci})
				}
			})
		}
	}

	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "source", []byte("virtual"), 0o600))
	mf, _ := mem.Open("source")
	defer mf.Close()
	id, err := copyStreamNoReplaceInstallReproof(mem, mf, "output", nil)
	require.NoError(t, err)
	_, _, strong := id.ObjectIdentity()
	require.False(t, strong)
}
