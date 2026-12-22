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

func TestCopyFileNoReplaceVerifiedInstall_CollisionKeepsOccupant(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in.srt", []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/out.srt", []byte("old"), 0o644))
	id, err := CopyFileNoReplaceVerifiedInstall(fs, "/in.srt", "/out.srt", admitAll)
	require.ErrorIs(t, err, ErrPublishCollision)
	assert.Nil(t, id)
	assert.Equal(t, []byte("old"), mustReadBytes(t, fs, "/out.srt"))
}

func TestObserveVerifiedInstall_VacantRefuses(t *testing.T) {
	fs := afero.NewMemMapFs()
	obs, err := ObserveVerifiedInstall(fs, "/absent.srt", writeTempIdentity(t, fs, "/seed.srt"))
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Nil(t, obs)
}

func TestObserveVerifiedInstall_NilIdentityFailsClosed(t *testing.T) {
	_, err := ObserveVerifiedInstall(afero.NewMemMapFs(), "/x", nil)
	require.Error(t, err)
}

func TestObserveVerifiedInstall_StrongIdentityRefusesWithoutCurrentStrongKey(t *testing.T) {
	fs := afero.NewMemMapFs()
	id := &BoundInstallIdentity{info: writeTempIdentity(t, fs, "/dst.srt").FileInfo(), device: 1, inode: 2, ok: true}
	obs, err := ObserveVerifiedInstall(fs, "/dst.srt", id)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Nil(t, obs)
}

func TestUnlinkVerifiedInstall_StrongIdentityRefusesWithoutCurrentStrongKey(t *testing.T) {
	fs := afero.NewMemMapFs()
	id := &BoundInstallIdentity{info: writeTempIdentity(t, fs, "/dst.srt").FileInfo(), device: 1, inode: 2, ok: true}
	require.ErrorIs(t, UnlinkVerifiedInstall(fs, "/dst.srt", id), ErrPublishCompleted)
	exists, err := afero.Exists(fs, "/dst.srt")
	require.NoError(t, err)
	assert.True(t, exists)
}

func TestUnlinkVerifiedInstall_NilIdentityFailsClosed(t *testing.T) {
	require.Error(t, UnlinkVerifiedInstall(afero.NewMemMapFs(), "/dst.srt", nil))
}

func TestUnlinkVerifiedInstall_StrongMismatchRestoresOccupant(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	owned, dst := filepath.Join(dir, "owned.srt"), filepath.Join(dir, "dst.srt")
	require.NoError(t, afero.WriteFile(fs, owned, []byte("owned"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign"), 0o644))
	info, err := fs.Stat(owned)
	require.NoError(t, err)
	dev, ino, ok := BoundObjectIdentity(fs, owned, info)
	require.True(t, ok)
	require.ErrorIs(t, UnlinkVerifiedInstall(fs, dst, &BoundInstallIdentity{info: info, device: dev, inode: ino, ok: true}), ErrTakeAsideForeign)
	assert.Equal(t, []byte("foreign"), mustReadBytes(t, fs, dst))
}

func TestSameBoundInstallObjectRejectsInvalidInputs(t *testing.T) {
	fs := afero.NewMemMapFs()
	same, err := sameBoundInstallObject(fs, "/dst.srt", nil, writeTempIdentity(t, fs, "/seed.srt"))
	require.NoError(t, err)
	assert.False(t, same)
}

func TestObserveVerifiedInstall_SymlinkSuccessorRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlink-capable host")
	}
	root, fs := t.TempDir(), afero.NewOsFs()
	src, dst := filepath.Join(root, "in.srt"), filepath.Join(root, "out.srt")
	writeFileOS(t, src, "ours", 0o644)
	id, err := CopyFileNoReplaceVerifiedInstall(fs, src, dst, admitAll)
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))
	require.NoError(t, os.Symlink(src, dst))
	obs, oerr := ObserveVerifiedInstall(fs, dst, id)
	require.ErrorIs(t, oerr, ErrPublishSuccessorUnproven)
	assert.Nil(t, obs)
}

func TestCopyFileNoReplaceDigest_TeeCertifiesDestination(t *testing.T) {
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
	landed, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, sha256HexW(landed), digest)
	t.Run("missing source carries no digest", func(t *testing.T) {
		again, err := copyFileNoReplaceDigest(base, filepath.Join(root, "absent.mkv"), filepath.Join(root, "x"))
		require.Error(t, err)
		assert.Empty(t, again)
	})
}

func TestCopyFileNoReplaceVerifiedDigest_AdmittedBytesCertified(t *testing.T) {
	base, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
	const content = "admitted video payload beyond any doubt"
	writeFileOS(t, src, content, 0o644)
	digest, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, dst, admitAll, stagingFileMode())
	require.NoError(t, err)
	assert.Equal(t, sha256HexW([]byte(content)), digest)
	assert.Equal(t, content, mustReadOS(t, dst))
	t.Run("a refusing proof publishes nothing and no digest", func(t *testing.T) {
		again, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, filepath.Join(root, "out2", "dst.mkv"), func(string, os.FileInfo) error { return errors.New("not admitted") }, stagingFileMode())
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		assert.Empty(t, again)
		_, serr := os.Stat(filepath.Join(root, "out2", "dst.mkv"))
		assert.True(t, os.IsNotExist(serr))
	})
}

func seedCopyFault(t *testing.T, body string) (afero.Fs, string, string) {
	t.Helper()
	root := t.TempDir()
	src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
	writeFileOS(t, src, body, 0o644)
	return afero.NewOsFs(), src, dst
}

func TestCopyFileNoReplaceDigest_FaultLegs(t *testing.T) {
	sentinel := errors.New("wedged")
	t.Run("destination directory failure carries no digest", func(t *testing.T) {
		fs, src, dst := seedCopyFault(t, "payload for the copy fault legs — long enough to stream past any one buffer")
		digest, err := copyFileNoReplaceDigest(newMkdirAllFailFS(fs, sentinel), src, dst)
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, digest)
		_, serr := os.Stat(dst)
		assert.True(t, os.IsNotExist(serr))
		_, derr := os.Stat(filepath.Dir(dst))
		assert.True(t, os.IsNotExist(derr))
	})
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

func TestCopyFileNoReplaceVerifiedDigest_FaultLegs(t *testing.T) {
	sentinel := errors.New("wedged")
	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs) afero.Fs
		srcAdjust func(string) string
		wantIs    error
	}{
		{"destination directory failure carries no digest", func(fs afero.Fs) afero.Fs { return newMkdirAllFailFS(fs, sentinel) }, nil, sentinel},
		{"missing source opens no stream and no digest", func(fs afero.Fs) afero.Fs { return fs }, func(s string) string { return filepath.Join(filepath.Dir(s), "absent.mkv") }, nil},
		{"handle stat failure refuses before a byte flows", func(fs afero.Fs) afero.Fs {
			return &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
				fh, err := fs.Open(n)
				if err != nil {
					return nil, err
				}
				return newStatFailFile(fh, sentinel), nil
			}}
		}, nil, sentinel},
		{"mid-stream failure inside the verified lane too", func(fs afero.Fs) afero.Fs { return newMidStreamFailFS(fs, 8, sentinel) }, nil, sentinel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, src, dst := seedCopyFault(t, "payload for the verified fault legs")
			if tc.srcAdjust != nil {
				src = tc.srcAdjust(src)
			}
			d, _, err := CopyFileNoReplaceVerifiedDigestMode(tc.wrap(fs), src, dst, admitAll, stagingFileMode())
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			} else {
				require.Error(t, err)
			}
			assert.Empty(t, d)
			_, serr := os.Stat(dst)
			assert.True(t, os.IsNotExist(serr))
		})
	}
}

func TestCopyFileNoReplaceVerified_MidStreamMutationRefusesPublication(t *testing.T) {
	admitted := []byte("admitted pre-copy source state — the NFO and metadata describe THESE bytes")
	mutant := bytes.Repeat([]byte("MID-STREAM IN-PLACE REWRITE "), 256)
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
				digest, err := lane.run(&hookLstaterFS{hookFS: hookFS{Fs: base, open: mut.open}}, src, dst, proof)
				require.ErrorIs(t, err, ErrTakeAsideForeign)
				assert.Empty(t, digest)
				assert.True(t, mut.mutated)
				_, serr := base.Stat(dst)
				assert.True(t, os.IsNotExist(serr))
				assert.Equal(t, mutant, mustReadBytes(t, base, src))
				assertNoBoundResidue(t, base, root)
			})
		}
	}
}

func TestCopyFileNoReplaceVerified_ReproofStatFaultRefusesPublication(t *testing.T) {
	sentinel := errors.New("re-inspect wedged")
	for _, lane := range verifiedCopyLanes {
		t.Run(lane.name, func(t *testing.T) {
			base, root := afero.NewOsFs(), t.TempDir()
			src, dst := filepath.Join(root, "src.mkv"), filepath.Join(root, "out", "dst.mkv")
			writeFileOS(t, src, "payload for the re-inspect fault leg", 0o644)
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
			digest, err := lane.run(fault, src, dst, admitAll)
			require.ErrorIs(t, err, sentinel)
			assert.ErrorContains(t, err, "re-inspect the streamed")
			assert.NotErrorIs(t, err, ErrTakeAsideForeign)
			assert.Empty(t, digest)
			assert.Equal(t, 2, calls)
			_, serr := os.Stat(dst)
			assert.True(t, os.IsNotExist(serr))
			assertNoBoundResidue(t, base, root)
		})
	}
}

func TestCopyFileNoReplaceVerifiedDigest_SourceOpenRefuseCarriesNoDigest(t *testing.T) {
	fs, src, dst := seedCopyFault(t, "payload")
	sentinel := errors.New("source open wedged")
	wrap := &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
		if filepath.Clean(n) == filepath.Clean(src) {
			return nil, sentinel
		}
		return fs.Open(n)
	}}
	d, _, err := CopyFileNoReplaceVerifiedDigestMode(wrap, src, dst, admitAll, stagingFileMode())
	require.ErrorIs(t, err, sentinel)
	assert.Empty(t, d)
	_, serr := os.Stat(dst)
	assert.True(t, os.IsNotExist(serr))
}

func TestCopyFileNoReplaceDigest_NoClobberProbeRefuseCarriesNoDigest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no-clobber preflight bypassed on windows")
	}
	sentinel := errors.New("synthetic no-clobber publish denial")
	fs, src, dst := seedCopyFault(t, "payload denied by the no-clobber preflight")
	prev := publishNoClobberProbe
	publishNoClobberProbe = func(afero.Fs, string, string) error { return sentinel }
	t.Cleanup(func() { publishNoClobberProbe = prev })
	d, err := copyFileNoReplaceDigest(fs, src, dst)
	require.ErrorIs(t, err, sentinel)
	assert.ErrorContains(t, err, "no-clobber preflight")
	assert.Empty(t, d)
	_, serr := os.Stat(dst)
	assert.True(t, os.IsNotExist(serr))
	entries, err := os.ReadDir(filepath.Dir(dst))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestCopyFileNoReplaceDigest_SourceOpenRefuseCarriesNoDigest(t *testing.T) {
	fs, src, dst := seedCopyFault(t, "payload whose open is refused")
	sentinel := errors.New("source open wedged")
	wrap := &hookFS{Fs: fs, open: func(n string) (afero.File, error) {
		if filepath.Clean(n) == filepath.Clean(src) {
			return nil, sentinel
		}
		return fs.Open(n)
	}}
	d, err := copyFileNoReplaceDigest(wrap, src, dst)
	require.ErrorIs(t, err, sentinel)
	assert.ErrorContains(t, err, "no-replace copy: open source")
	assert.Empty(t, d)
	_, serr := os.Stat(dst)
	assert.True(t, os.IsNotExist(serr))
}

func TestCoverCopyStreamNoReplaceInstall_CopyFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("aa"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	fin, err := fs.Open("/in/a.mp4")
	require.NoError(t, err)
	defer func() { _ = fin.Close() }()
	broken := &hookFile{File: fin, read: func(p []byte) (int, error) {
		if len(p) > 1 {
			p = p[:1]
		}
		n, rerr := fin.Read(p)
		if rerr == nil && n > 0 {
			return n, errors.New("forced mid-copy failure")
		}
		return n, rerr
	}}
	_, err = copyStreamNoReplaceInstallReproof(fs, broken, "/out/x.mp4", nil)
	require.Error(t, err)
	_, lerr := fs.Stat("/out/x.mp4")
	require.Error(t, lerr)
}

func TestCoverCopyStreamNoReplaceInstall_ReproofFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	fin, err := fs.Open("/in/a.mp4")
	require.NoError(t, err)
	defer func() { _ = fin.Close() }()
	_, err = copyStreamNoReplaceInstallReproof(fs, fin, "/out/x.mp4", func() error { return errors.New("reproof missed") })
	require.ErrorContains(t, err, "reproof missed")
}

func TestCoverCopyStreamNoReplaceInstall_PublishCollides(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/out/x.mp4", []byte("occupant"), 0o644))
	fin, err := fs.Open("/in/a.mp4")
	require.NoError(t, err)
	defer func() { _ = fin.Close() }()
	_, err = copyStreamNoReplaceInstallReproof(fs, fin, "/out/x.mp4", nil)
	require.Error(t, err)
}

func TestCoverLstatIndeterminateVanishLeg(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/in/b.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	victim := ""
	wrapped := &hookLstaterFS{hookFS: hookFS{Fs: fs}, lstat: func(n string) (os.FileInfo, bool, error) {
		if n == victim {
			return nil, false, errors.New("simulated indeterminate lstat")
		}
		return fs.(afero.Lstater).LstatIfPossible(n)
	}}
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", nil)
	require.NoError(t, err)
	victim = "/out/x.mp4"
	_, _ = CopyFileNoReplaceVerifiedInstall(wrapped, "/in/b.mp4", "/out/x.mp4", nil)
}

func TestCoverObserveVerifiedInstall_IndeterminateLookup(t *testing.T) {
	fs := afero.NewMemMapFs()
	id := writeTempIdentity(t, fs, "/dst")
	wrapped := &hookLstaterFS{
		hookFS: hookFS{Fs: fs, stat: func(n string) (os.FileInfo, error) {
			if n == "/dst" {
				return nil, errors.New("stat indeterminate")
			}
			return fs.Stat(n)
		}},
		lstat: func(n string) (os.FileInfo, bool, error) {
			if n == "/dst" {
				return nil, false, errors.New("lstat indeterminate")
			}
			return fs.(afero.Lstater).LstatIfPossible(n)
		},
	}
	got, err := ObserveVerifiedInstall(wrapped, "/dst", id)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.Nil(t, got)
}

func TestPartialCopyDigest_FaultLegs(t *testing.T) {
	sentinel := errors.New("wedged")
	seed := func(t *testing.T) (afero.Fs, string) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib", 0o755))
		require.NoError(t, afero.WriteFile(base, "/lib/payload.bin", make([]byte, 2*CopyPartialDigestSpan+3), 0o644))
		return base, "/lib/payload.bin"
	}
	mkFS := func(base afero.Fs, openErr error, wrap func(afero.File) *hookFile) *hookFS {
		return &hookFS{Fs: base, open: func(n string) (afero.File, error) {
			if openErr != nil {
				return nil, openErr
			}
			fh, err := base.Open(n)
			if err != nil || wrap == nil {
				return fh, err
			}
			return wrap(fh), nil
		}}
	}
	for _, tc := range []struct {
		name    string
		openErr error
		wrap    func(afero.File) *hookFile
		wantSub string
		wantIs  error
	}{
		{"open refused", sentinel, nil, "open artifact for partial digest", sentinel},
		{"handle stat refused", nil, func(f afero.File) *hookFile { return newStatFailFile(f, sentinel) }, "inspect artifact for partial digest", sentinel},
		{"head read refused", nil, func(f afero.File) *hookFile {
			return &hookFile{File: f, readAt: func([]byte, int64) (int, error) { return 0, sentinel }}
		}, "head", sentinel},
		{"tail read refused", nil, func(f afero.File) *hookFile {
			return &hookFile{File: f, readAt: func(p []byte, off int64) (int, error) {
				if off >= 1 {
					return 0, sentinel
				}
				return f.ReadAt(p, off)
			}}
		}, "tail", sentinel},
		{"close refused", nil, func(f afero.File) *hookFile {
			return &hookFile{File: f, close: func() error { return sentinel }}
		}, "close partial digest", sentinel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, p := seed(t)
			_, _, err := PartialCopyDigest(mkFS(base, tc.openErr, tc.wrap), p)
			require.ErrorContains(t, err, tc.wantSub)
			require.ErrorIs(t, err, tc.wantIs)
		})
	}
	t.Run("non-regular entry refused", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib/dir", 0o755))
		_, _, err := PartialCopyDigest(base, "/lib/dir")
		require.ErrorContains(t, err, "not a regular file")
	})
}

func TestReproofStreamedSourceRejectsModeDrift(t *testing.T) {
	fs, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "source")
	require.NoError(t, afero.WriteFile(fs, p, []byte("unchanged bytes"), 0o600))
	require.NoError(t, fs.Chmod(p, 0o644))
	t.Cleanup(func() { _ = fs.Chmod(p, 0o600) })
	f, err := fs.Open(p)
	require.NoError(t, err)
	defer f.Close()
	info, err := f.Stat()
	require.NoError(t, err)
	reproof := reproofStreamedSource(f, info, p, "test", "handle")
	require.NoError(t, reproof())
	require.NoError(t, os.Chmod(p, 0o444))
	changed, err := f.Stat()
	require.NoError(t, err)
	require.Equal(t, info.Size(), changed.Size())
	require.Equal(t, info.ModTime(), changed.ModTime())
	require.NotEqual(t, info.Mode().Perm(), changed.Mode().Perm())
	require.ErrorIs(t, reproof(), ErrTakeAsideForeign)
}

func TestWrapperCopyCarriesProducerIdentity(t *testing.T) {
	for _, digest := range []bool{false, true} {
		for _, swap := range []bool{false, true} {
			t.Run(fmt.Sprintf("digest=%v/swap=%v", digest, swap), func(t *testing.T) {
				base, dst := afero.NewOsFs(), filepath.Join(t.TempDir(), "output")
				fs := &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(s, d string) error {
					if err := base.Rename(s, d); err != nil {
						return err
					}
					if swap && d == dst {
						info, err := base.Stat(d)
						if err != nil {
							return err
						}
						body, err := afero.ReadFile(base, d)
						if err != nil {
							return err
						}
						if err = base.Rename(d, d+".saved"); err != nil {
							return err
						}
						if err = afero.WriteFile(base, d, body, info.Mode()); err != nil {
							return err
						}
						return base.Chtimes(d, info.ModTime(), info.ModTime())
					}
					return nil
				}}}
				src := filepath.Join(t.TempDir(), "source")
				require.NoError(t, afero.WriteFile(fs, src, []byte("same bytes"), 0o600))
				f, err := fs.Open(src)
				require.NoError(t, err)
				defer f.Close()
				var id *BoundInstallIdentity
				if digest {
					_, id, err = copyStreamNoReplaceDigestReproof(fs, f, dst, nil, 0o600)
				} else {
					id, err = copyStreamNoReplaceInstallReproof(fs, f, dst, nil)
				}
				if swap {
					require.True(t, PublishSuccessorUnproven(err))
					require.True(t, PublishCompleted(err))
					require.Nil(t, id)
					require.FileExists(t, dst)
					require.FileExists(t, dst+".saved")
				} else {
					require.NoError(t, err)
					dev, ino, strong := id.ObjectIdentity()
					require.True(t, strong)
					info, err := fs.Stat(dst)
					require.NoError(t, err)
					cd, ci, cs := BoundObjectIdentity(fs, dst, info)
					require.True(t, cs)
					require.Equal(t, [2]uint64{dev, ino}, [2]uint64{cd, ci})
				}
			})
		}
	}
}

func TestWrapperCopyVirtualIdentityRemainsWeak(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "source", []byte("virtual"), 0o600))
	f, err := fs.Open("source")
	require.NoError(t, err)
	defer f.Close()
	id, err := copyStreamNoReplaceInstallReproof(fs, f, "output", nil)
	require.NoError(t, err)
	_, _, strong := id.ObjectIdentity()
	require.False(t, strong)
	require.Equal(t, int64(7), id.FileInfo().Size())
}
