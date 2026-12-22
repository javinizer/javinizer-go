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

func TestCopyFileNoReplaceVerifiedInstall_CollisionKeepsOccupant(t *testing.T) {
	fs := afero.NewMemMapFs()
	src, dst := "/in.srt", "/out.srt"
	require.NoError(t, afero.WriteFile(fs, src, []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old"), 0o644))
	identity, err := CopyFileNoReplaceVerifiedInstall(fs, src, dst, admitAll)
	require.ErrorIs(t, err, ErrPublishCollision)
	assert.Nil(t, identity)
	got, _ := afero.ReadFile(fs, dst)
	assert.Equal(t, "old", string(got), "the occupied destination is untouched")
}

func TestObserveVerifiedInstall_VacantRefuses(t *testing.T) {
	fs := afero.NewMemMapFs()
	identity := writeTempIdentity(t, fs, "/seed.srt")

	observed, err := ObserveVerifiedInstall(fs, "/absent.srt", identity)
	require.Error(t, err, "a vacant name after a proven publish is inconclusive and refused")
	assert.True(t, errors.Is(err, ErrPublishCompleted), "absence is the doubt class")
	assert.False(t, errors.Is(err, ErrPublishSuccessorUnproven), "absence is doubt, never an affirmative divergence")
	assert.Nil(t, observed)
}

func TestObserveVerifiedInstall_NilIdentityFailsClosed(t *testing.T) {
	_, err := ObserveVerifiedInstall(afero.NewMemMapFs(), "/x", nil)
	require.Error(t, err, "a bound observation without the publish-produced identity is a caller bug")
}

func TestObserveVerifiedInstall_StrongIdentityRefusesWithoutCurrentStrongKey(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dst.srt", []byte("seed"), 0o644))
	info, err := fs.Stat("/dst.srt")
	require.NoError(t, err)
	identity := &BoundInstallIdentity{info: info, device: 1, inode: 2, ok: true}

	observed, err := ObserveVerifiedInstall(fs, "/dst.srt", identity)
	require.Error(t, err)
	assert.Nil(t, observed)
	assert.ErrorIs(t, err, ErrPublishCompleted)
	assert.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
}

func TestUnlinkVerifiedInstall_StrongIdentityRefusesWithoutCurrentStrongKey(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dst.srt", []byte("seed"), 0o644))
	info, err := fs.Stat("/dst.srt")
	require.NoError(t, err)
	identity := &BoundInstallIdentity{info: info, device: 1, inode: 2, ok: true}

	err = UnlinkVerifiedInstall(fs, "/dst.srt", identity)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPublishCompleted)
	exists, existsErr := afero.Exists(fs, "/dst.srt")
	require.NoError(t, existsErr)
	assert.True(t, exists)
}

func TestUnlinkVerifiedInstall_NilIdentityFailsClosed(t *testing.T) {
	err := UnlinkVerifiedInstall(afero.NewMemMapFs(), "/dst.srt", nil)
	require.Error(t, err)
}

func TestUnlinkVerifiedInstall_StrongMismatchRestoresOccupant(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	owned := filepath.Join(dir, "owned.srt")
	dst := filepath.Join(dir, "dst.srt")
	require.NoError(t, afero.WriteFile(fs, owned, []byte("owned"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign"), 0o644))
	ownedInfo, err := fs.Stat(owned)
	require.NoError(t, err)
	device, inode, ok := BoundObjectIdentity(fs, owned, ownedInfo)
	require.True(t, ok)
	identity := &BoundInstallIdentity{info: ownedInfo, device: device, inode: inode, ok: true}

	err = UnlinkVerifiedInstall(fs, dst, identity)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr)
	assert.Equal(t, "foreign", string(got))
}

func TestSameBoundInstallObjectRejectsInvalidInputs(t *testing.T) {
	fs := afero.NewMemMapFs()
	identity := NewWeakBoundInstallIdentity(writeTempIdentity(t, fs, "/seed.srt").FileInfo())
	same, err := sameBoundInstallObject(fs, "/dst.srt", nil, identity)
	require.NoError(t, err)
	assert.False(t, same)
}
func writeTempIdentity(t *testing.T, fs afero.Fs, path string) *BoundInstallIdentity {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, path, []byte("seed"), 0o644))
	info, err := fs.Stat(path)
	require.NoError(t, err)
	return NewWeakBoundInstallIdentity(info)
}

func TestObserveVerifiedInstall_SymlinkSuccessorRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a symlink-capable test host without elevation")
	}
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "in.srt")
	dst := filepath.Join(root, "out.srt")
	require.NoError(t, os.WriteFile(src, []byte("ours"), 0o644))

	identity, err := CopyFileNoReplaceVerifiedInstall(fs, src, dst, admitAll)
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))
	require.NoError(t, os.Symlink(src, dst))

	observed, oerr := ObserveVerifiedInstall(fs, dst, identity)
	require.Error(t, oerr, "a symlink after a regular-file install is refused")
	assert.ErrorIs(t, oerr, ErrPublishSuccessorUnproven, "the successor class rides the refusal")
	assert.Nil(t, observed, "nothing is adopted from the symlink")
}

func sha256HexW(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestCopyFileNoReplaceDigest_TeeCertifiesDestination(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "out", "dst.mkv")
	content := make([]byte, 300000)
	for i := range content {
		content[i] = byte(i * 31)
	}
	require.NoError(t, os.WriteFile(src, content, 0o644))

	digest, err := copyFileNoReplaceDigest(base, src, dst)
	require.NoError(t, err)
	assert.Equal(t, sha256HexW(content), digest)
	landed, readErr := os.ReadFile(dst)
	require.NoError(t, readErr)
	assert.Equal(t, sha256HexW(landed), digest, "the returned digest certifies exactly the published bytes")

	t.Run("missing source carries no digest", func(t *testing.T) {
		again, err := copyFileNoReplaceDigest(base, filepath.Join(root, "absent.mkv"), filepath.Join(root, "x"))
		require.Error(t, err)
		assert.Empty(t, again)
	})
}

func TestCopyFileNoReplaceVerifiedDigest_AdmittedBytesCertified(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "out", "dst.mkv")
	content := []byte("admitted video payload beyond any doubt")
	require.NoError(t, os.WriteFile(src, content, 0o644))
	admit := func(string, os.FileInfo) error { return nil }

	digest, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, dst, admit, stagingFileMode())
	require.NoError(t, err)
	assert.Equal(t, sha256HexW(content), digest)
	assert.Equal(t, content, func() []byte { b, _ := os.ReadFile(dst); return b }())

	t.Run("a refusing proof publishes nothing and no digest", func(t *testing.T) {
		sentinel := errors.New("not the admitted object")
		again, _, err := CopyFileNoReplaceVerifiedDigestMode(base, src, filepath.Join(root, "out2", "dst.mkv"), func(string, os.FileInfo) error { return sentinel }, stagingFileMode())
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		assert.Empty(t, again)
		_, statErr := os.Stat(filepath.Join(root, "out2", "dst.mkv"))
		assert.True(t, os.IsNotExist(statErr))
	})

}

func newMkdirAllFailFS(base afero.Fs, err error) *hookFS {
	return &hookFS{
		Fs:       base,
		mkdirAll: func(string, os.FileMode) error { return err },
	}
}

func newMidStreamFailFS(base afero.Fs, quota int, err error) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			fh, oerr := base.Open(name)
			if oerr != nil {
				return nil, oerr
			}
			var seen int
			return &hookFile{
				File: fh,
				read: func(p []byte) (int, error) {
					if seen >= quota {
						return 0, err
					}
					n, rerr := fh.Read(p)
					seen += n
					return n, rerr
				},
			}, nil
		},
	}
}

func TestCopyFileNoReplaceDigest_FaultLegs(t *testing.T) {
	sentinel := errors.New("wedged")
	seed := func(t *testing.T) (afero.Fs, string, string) {
		root := t.TempDir()
		fs := afero.NewOsFs()
		src := filepath.Join(root, "src.mkv")
		dst := filepath.Join(root, "out", "dst.mkv")
		require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
		require.NoError(t, os.WriteFile(src, []byte("payload for the copy fault legs — long enough to stream past any one buffer"), 0o644))
		return fs, src, dst
	}

	t.Run("destination directory failure carries no digest", func(t *testing.T) {
		fs, src, dst := seed(t)
		digest, err := copyFileNoReplaceDigest(newMkdirAllFailFS(fs, sentinel), src, dst)
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, digest)
		_, statErr := os.Stat(dst)
		assert.True(t, os.IsNotExist(statErr), "the refused install writes no destination")
		_, dirErr := os.Stat(filepath.Dir(dst))
		assert.True(t, os.IsNotExist(dirErr), "the wedged MkdirAll never created the destination directory")
	})

}

func TestCopyFileNoReplaceVerifiedDigest_FaultLegs(t *testing.T) {
	sentinel := errors.New("wedged")
	seed := func(t *testing.T) (afero.Fs, string, string) {
		root := t.TempDir()
		fs := afero.NewOsFs()
		src := filepath.Join(root, "src.mkv")
		dst := filepath.Join(root, "out", "dst.mkv")
		require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
		require.NoError(t, os.WriteFile(src, []byte("payload for the verified fault legs"), 0o644))
		return fs, src, dst
	}
	admit := func(string, os.FileInfo) error { return nil }

	t.Run("destination directory failure carries no digest", func(t *testing.T) {
		fs, src, dst := seed(t)
		digest, _, err := CopyFileNoReplaceVerifiedDigestMode(newMkdirAllFailFS(fs, sentinel), src, dst, admit, stagingFileMode())
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, digest)
	})

	t.Run("missing source opens no stream and no digest", func(t *testing.T) {
		fs, _, dst := seed(t)
		digest, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, filepath.Join(filepath.Dir(dst), "absent.mkv"), dst, admit, stagingFileMode())
		require.Error(t, err)
		assert.Empty(t, digest)
	})

	t.Run("handle stat failure refuses before a byte flows", func(t *testing.T) {
		fs, src, dst := seed(t)
		statFailFS := &hookFS{
			Fs: fs,
			open: func(name string) (afero.File, error) {
				fh, err := fs.Open(name)
				if err != nil {
					return nil, err
				}
				return &partialDigestFaultFile{File: fh, statErr: sentinel}, nil
			},
		}
		digest, _, err := CopyFileNoReplaceVerifiedDigestMode(statFailFS, src, dst, admit, stagingFileMode())
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, digest)
		_, statErr := os.Stat(dst)
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("mid-stream failure inside the verified lane too", func(t *testing.T) {
		fs, src, dst := seed(t)
		digest, _, err := CopyFileNoReplaceVerifiedDigestMode(newMidStreamFailFS(fs, 8, sentinel), src, dst, admit, stagingFileMode())
		require.ErrorIs(t, err, sentinel)
		assert.Empty(t, digest)
		_, statErr := os.Stat(dst)
		assert.True(t, os.IsNotExist(statErr), "no partial publish, no partial digest")
	})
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
	var seen int
	return &hookFile{
		File: fh,
		read: func(p []byte) (int, error) {
			if !m.mutated && seen >= m.quota {
				m.mutated = true
				if err := afero.WriteFile(m.fs, name, m.body, 0o644); err != nil {
					return 0, err
				}
			}
			n, rerr := fh.Read(p)
			seen += n
			return n, rerr
		},
	}, nil
}

func TestCopyFileNoReplaceVerified_MidStreamMutationRefusesPublication(t *testing.T) {
	admitted := []byte("admitted pre-copy source state — the NFO and metadata describe THESE bytes")
	mutant := bytes.Repeat([]byte("MID-STREAM IN-PLACE REWRITE "), 256)
	lanes := []struct {
		name string
		run  func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error)
	}{
		{"digest lane", func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error) {
			d, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, src, dst, proof, stagingFileMode())
			return d, err
		}},
		{"copy lane", func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error) {
			return "", CopyFileNoReplaceVerified(fs, src, dst, proof)
		}},
	}
	for _, lane := range lanes {
		for _, fsKind := range []string{"memfs", "osfs"} {
			t.Run(lane.name+"/"+fsKind, func(t *testing.T) {
				var base afero.Fs
				var src, dst, root string
				if fsKind == "osfs" {
					base = afero.NewOsFs()
					root = t.TempDir()
					src = filepath.Join(root, "src.mkv")
					dst = filepath.Join(root, "out", "dst.mkv")
					require.NoError(t, os.WriteFile(src, admitted, 0o644))
				} else {
					base = afero.NewMemMapFs()
					src = filepath.FromSlash("/in/src.mkv")
					dst = filepath.FromSlash("/out/dst.mkv")
					require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o755))
					require.NoError(t, afero.WriteFile(base, src, admitted, 0o644))
					root = "/"
				}
				proof, _ := verifyProofOf(t, base, src)
				mut := &midStreamMutator{fs: base, body: mutant, quota: 4}

				digest, err := lane.run(&verifyHookFS{Fs: base, open: mut.open}, src, dst, proof)
				require.ErrorIs(t, err, ErrTakeAsideForeign, "the post-stream re-proof refuses the mid-stream-mutated object")
				assert.Empty(t, digest, "no digest may certify the post-admission bytes")
				assert.True(t, mut.mutated, "the replay really landed mid-stream")
				_, statErr := base.Stat(dst)
				assert.True(t, os.IsNotExist(statErr), "the refused publication writes no destination")
				got, rerr := afero.ReadFile(base, src)
				require.NoError(t, rerr)
				assert.Equal(t, mutant, got, "the source keeps its mid-stream bytes untouched by the refusal")
				assertNoBoundResidue(t, base, root)
			})
		}
	}
}

func TestCopyFileNoReplaceVerified_ReproofStatFaultRefusesPublication(t *testing.T) {
	sentinel := errors.New("re-inspect wedged")
	lanes := []struct {
		name string
		run  func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error)
	}{
		{"digest lane", func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error) {
			d, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, src, dst, proof, stagingFileMode())
			return d, err
		}},
		{"copy lane", func(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (string, error) {
			return "", CopyFileNoReplaceVerified(fs, src, dst, proof)
		}},
	}
	for _, lane := range lanes {
		t.Run(lane.name, func(t *testing.T) {
			base := afero.NewOsFs()
			root := t.TempDir()
			src := filepath.Join(root, "src.mkv")
			dst := filepath.Join(root, "out", "dst.mkv")
			require.NoError(t, os.WriteFile(src, []byte("payload for the re-inspect fault leg"), 0o644))
			admit := func(string, os.FileInfo) error { return nil }
			calls := 0
			fault := &hookFS{
				Fs: base,
				open: func(name string) (afero.File, error) {
					fh, err := base.Open(name)
					if err != nil {
						return nil, err
					}
					return &hookFile{
						File: fh,
						stat: func() (os.FileInfo, error) {
							calls++
							if calls > 1 {
								return nil, sentinel
							}
							return fh.Stat()
						},
					}, nil
				},
			}

			digest, err := lane.run(fault, src, dst, admit)
			require.ErrorIs(t, err, sentinel)
			assert.ErrorContains(t, err, "re-inspect the streamed")
			assert.NotErrorIs(t, err, ErrTakeAsideForeign, "an indeterminate re-inspection is not a foreign-object drift verdict")
			assert.Empty(t, digest, "no digest may be attributed to bytes the re-proof never re-inspected")
			assert.Equal(t, 2, calls, "exactly the admission Stat and the post-stream re-inspection touched the source handle")
			_, statErr := os.Stat(dst)
			assert.True(t, os.IsNotExist(statErr), "the refused publication writes no destination")
			assertNoBoundResidue(t, base, root)
		})
	}
}

func TestCopyFileNoReplaceVerifiedDigest_SourceOpenRefuseCarriesNoDigest(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "out", "dst.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o644))
	sentinel := errors.New("source open wedged")

	openFailFS := &hookFS{
		Fs: fs,
		open: func(name string) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(src) {
				return nil, sentinel
			}
			return fs.Open(name)
		},
	}
	digest, _, err := CopyFileNoReplaceVerifiedDigestMode(openFailFS, src, dst, func(string, os.FileInfo) error { return nil }, stagingFileMode())
	require.ErrorIs(t, err, sentinel)
	assert.Empty(t, digest)
	_, statErr := os.Stat(dst)
	assert.True(t, os.IsNotExist(statErr), "no open, no stream, no destination")
}

func TestCopyFileNoReplaceDigest_NoClobberProbeRefuseCarriesNoDigest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the no-clobber preflight is bypassed on windows")
	}
	sentinel := errors.New("synthetic no-clobber publish denial")
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "out", "dst.mkv")
	require.NoError(t, os.WriteFile(src, []byte("payload denied by the no-clobber preflight"), 0o644))

	prev := publishNoClobberProbe
	publishNoClobberProbe = func(afero.Fs, string, string) error { return sentinel }
	t.Cleanup(func() { publishNoClobberProbe = prev })

	digest, err := copyFileNoReplaceDigest(fs, src, dst)
	require.ErrorIs(t, err, sentinel, "the preflight verdict surfaces through the digest route")
	assert.ErrorContains(t, err, "no-clobber preflight")
	assert.Empty(t, digest)
	_, statErr := os.Stat(dst)
	assert.True(t, os.IsNotExist(statErr), "a refused preflight installs no destination")
	entries, readErr := os.ReadDir(filepath.Dir(dst))
	require.NoError(t, readErr)
	assert.Empty(t, entries, "no staging or probe residue survives the refusal")
}

func TestCopyFileNoReplaceDigest_SourceOpenRefuseCarriesNoDigest(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "out", "dst.mkv")
	require.NoError(t, os.WriteFile(src, []byte("payload whose open is refused"), 0o644))
	sentinel := errors.New("source open wedged")

	openFailFS := &hookFS{
		Fs: fs,
		open: func(name string) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(src) {
				return nil, sentinel
			}
			return fs.Open(name)
		},
	}
	digest, err := copyFileNoReplaceDigest(openFailFS, src, dst)
	require.ErrorIs(t, err, sentinel)
	assert.ErrorContains(t, err, "no-replace copy: open source")
	assert.Empty(t, digest)
	_, statErr := os.Stat(dst)
	assert.True(t, os.IsNotExist(statErr), "no open, no stream, no destination")
}

func TestCoverCopyStreamNoReplaceInstall_CopyFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("aa"), 0o644))
	fin, err := fs.Open("/in/a.mp4")
	require.NoError(t, err)
	defer func() { _ = fin.Close() }()
	require.NoError(t, fs.MkdirAll("/out", 0o755))

	broken := &hookFile{
		File: fin,
		read: func(p []byte) (int, error) {
			if len(p) > 1 {
				p = p[:1]
			}
			n, rerr := fin.Read(p)
			if rerr == nil && n > 0 {
				return n, errors.New("forced mid-copy failure")
			}
			return n, rerr
		},
	}
	_, err = copyStreamNoReplaceInstallReproof(fs, broken, "/out/x.mp4", nil)
	require.Error(t, err, "stream error propagates wrapped as no-replace copy failure")
	if _, lerr := fs.Stat("/out/x.mp4"); lerr == nil {
		t.Fatalf("partial copy left at destination after copy failure")
	}
}

func TestCoverCopyStreamNoReplaceInstall_ReproofFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	fin, err := fs.Open("/in/a.mp4")
	require.NoError(t, err)
	defer func() { _ = fin.Close() }()

	_, err = copyStreamNoReplaceInstallReproof(fs, fin, "/out/x.mp4", func() error {
		return errors.New("reproof missed")
	})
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
	require.Error(t, err, "publishing into an occupied target refuses")
}

type lstatVanishAfterCreateFs struct {
	afero.Fs
	victim string
}

func (f *lstatVanishAfterCreateFs) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if name == f.victim {
		return nil, false, errors.New("simulated indeterminate lstat")
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(name)
}

func (f *lstatVanishAfterCreateFs) Lstat(name string) (os.FileInfo, error) {
	if name == f.victim {
		return nil, errors.New("simulated indeterminate lstat")
	}
	return f.Fs.(interface {
		Lstat(string) (os.FileInfo, error)
	}).Lstat(name)
}

func TestCoverLstatIndeterminateVanishLeg(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/a.mp4", []byte("data"), 0o644))
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	wrapped := &lstatVanishAfterCreateFs{Fs: fs}
	if _, cerr := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/a.mp4", "/out/x.mp4", nil); cerr != nil {
		t.Fatalf("initial verified copy failed: %v", cerr)
	}
	wrapped.victim = "/out/x.mp4"
	require.NoError(t, afero.WriteFile(fs, "/in/b.mp4", []byte("data"), 0o644))
	_, err := CopyFileNoReplaceVerifiedInstall(wrapped, "/in/b.mp4", "/out/x.mp4", nil)
	t.Logf("outcome: %v", err)
}

func TestCoverObserveVerifiedInstall_IndeterminateLookup(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dst", []byte("x"), 0o644))
	info, err := fs.Stat("/dst")
	require.NoError(t, err)

	wrapped := &hookLstaterFS{
		hookFS: hookFS{
			Fs: fs,
			stat: func(name string) (os.FileInfo, error) {
				if name == "/dst" {
					return nil, errors.New("stat indeterminate")
				}
				return fs.Stat(name)
			},
		},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if name == "/dst" {
				return nil, false, errors.New("lstat indeterminate")
			}
			return fs.(afero.Lstater).LstatIfPossible(name)
		},
	}
	got, err := ObserveVerifiedInstall(wrapped, "/dst", NewWeakBoundInstallIdentity(info))
	require.Error(t, err, "an indeterminate lookup is refused, never adopted")
	assert.True(t, errors.Is(err, ErrPublishCompleted), "the doubt class rides the refusal")
	assert.Nil(t, got, "nothing is adopted from an unreadable destination")
}

type partialDigestFaultFile struct {
	afero.File
	statErr    error
	readAtErr  error
	readAtFrom int64
	closeErr   error
}

func (f *partialDigestFaultFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.File.Stat()
}

func (f *partialDigestFaultFile) ReadAt(p []byte, off int64) (int, error) {
	if f.readAtErr != nil && off >= f.readAtFrom {
		return 0, f.readAtErr
	}
	return f.File.ReadAt(p, off)
}

func (f *partialDigestFaultFile) Close() error {
	if f.closeErr != nil {
		return f.closeErr
	}
	return f.File.Close()
}

func newPartialDigestFaultFS(base afero.Fs, openErr error, file *partialDigestFaultFile) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			if openErr != nil {
				return nil, openErr
			}
			fh, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			if file == nil {
				return fh, nil
			}
			file.File = fh
			return file, nil
		},
	}
}

func TestPartialCopyDigest_FaultLegs(t *testing.T) {
	errSentinel := errors.New("wedged")
	seed := func(t *testing.T) (afero.Fs, string) {
		base := afero.NewMemMapFs()
		path := "/lib/payload.bin"
		require.NoError(t, base.MkdirAll("/lib", 0o755))
		require.NoError(t, afero.WriteFile(base, path, make([]byte, 2*CopyPartialDigestSpan+3), 0o644))
		return base, path
	}

	t.Run("open refused", func(t *testing.T) {
		base, path := seed(t)
		_, _, err := PartialCopyDigest(newPartialDigestFaultFS(base, errSentinel, nil), path)
		require.ErrorContains(t, err, "open artifact for partial digest")
		require.ErrorIs(t, err, errSentinel)
	})

	t.Run("handle stat refused", func(t *testing.T) {
		base, path := seed(t)
		_, _, err := PartialCopyDigest(newPartialDigestFaultFS(base, nil, &partialDigestFaultFile{statErr: errSentinel}), path)
		require.ErrorContains(t, err, "inspect artifact for partial digest")
		require.ErrorIs(t, err, errSentinel)
	})

	t.Run("non-regular entry refused", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/lib/dir", 0o755))
		_, _, err := PartialCopyDigest(base, "/lib/dir")
		require.ErrorContains(t, err, "not a regular file")
	})

	t.Run("head read refused", func(t *testing.T) {
		base, path := seed(t)
		_, _, err := PartialCopyDigest(newPartialDigestFaultFS(base, nil, &partialDigestFaultFile{readAtErr: errSentinel, readAtFrom: 0}), path)
		require.ErrorContains(t, err, "head")
		require.ErrorIs(t, err, errSentinel)
	})

	t.Run("tail read refused", func(t *testing.T) {
		base, path := seed(t)
		_, _, err := PartialCopyDigest(newPartialDigestFaultFS(base, nil, &partialDigestFaultFile{readAtErr: errSentinel, readAtFrom: 1}), path)
		require.ErrorContains(t, err, "tail")
		require.ErrorIs(t, err, errSentinel)
	})

	t.Run("close refused", func(t *testing.T) {
		base, path := seed(t)
		_, _, err := PartialCopyDigest(newPartialDigestFaultFS(base, nil, &partialDigestFaultFile{closeErr: errSentinel}), path)
		require.ErrorContains(t, err, "close partial digest")
		require.ErrorIs(t, err, errSentinel)
	})
}

func TestReproofStreamedSourceRejectsModeDrift(t *testing.T) {
	fs := afero.NewOsFs()
	path := filepath.Join(t.TempDir(), "source")
	require.NoError(t, afero.WriteFile(fs, path, []byte("unchanged bytes"), 0600))
	require.NoError(t, fs.Chmod(path, 0644))
	t.Cleanup(func() { _ = fs.Chmod(path, 0600) })
	file, err := fs.Open(path)
	require.NoError(t, err)
	defer file.Close()
	info, err := file.Stat()
	require.NoError(t, err)
	reproof := reproofStreamedSource(file, info, path, "test", "handle")
	require.NoError(t, reproof())
	require.NoError(t, os.Chmod(path, 0444))
	changed, err := file.Stat()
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
				base := afero.NewOsFs()
				destination := filepath.Join(t.TempDir(), "output")
				fs := &hookLstaterFS{
					hookFS: hookFS{
						Fs: base,
						rename: func(src, dst string) error {
							if err := base.Rename(src, dst); err != nil {
								return err
							}
							if swap && dst == destination {
								info, err := base.Stat(dst)
								if err != nil {
									return err
								}
								body, err := afero.ReadFile(base, dst)
								if err != nil {
									return err
								}
								if err = base.Rename(dst, dst+".saved"); err != nil {
									return err
								}
								if err = afero.WriteFile(base, dst, body, info.Mode()); err != nil {
									return err
								}
								return base.Chtimes(dst, info.ModTime(), info.ModTime())
							}
							return nil
						},
					},
				}
				source := filepath.Join(t.TempDir(), "source")
				require.NoError(t, afero.WriteFile(fs, source, []byte("same bytes"), 0600))
				file, err := fs.Open(source)
				require.NoError(t, err)
				defer file.Close()
				var identity *BoundInstallIdentity
				if digest {
					_, identity, err = copyStreamNoReplaceDigestReproof(fs, file, destination, nil, 0600)
				} else {
					identity, err = copyStreamNoReplaceInstallReproof(fs, file, destination, nil)
				}
				if swap {
					require.Error(t, err)
					require.True(t, PublishSuccessorUnproven(err))
					require.True(t, PublishCompleted(err))
					require.Nil(t, identity)
					require.FileExists(t, destination)
					require.FileExists(t, destination+".saved")
				} else {
					require.NoError(t, err)
					dev, ino, strong := identity.ObjectIdentity()
					require.True(t, strong, "native-backed wrapper must retain producer handle key")
					info, err := fs.Stat(destination)
					require.NoError(t, err)
					currentDev, currentIno, currentStrong := BoundObjectIdentity(fs, destination, info)
					require.True(t, currentStrong)
					require.Equal(t, dev, currentDev)
					require.Equal(t, ino, currentIno)
				}
			})
		}
	}
}

func TestWrapperCopyVirtualIdentityRemainsWeak(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "source", []byte("virtual"), 0600))
	file, err := fs.Open("source")
	require.NoError(t, err)
	defer file.Close()
	identity, err := copyStreamNoReplaceInstallReproof(fs, file, "output", nil)
	require.NoError(t, err)
	_, _, strong := identity.ObjectIdentity()
	require.False(t, strong)
	require.Equal(t, int64(7), identity.FileInfo().Size())
}
