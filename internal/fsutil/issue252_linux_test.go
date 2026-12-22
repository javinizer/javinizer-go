//go:build linux

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stubRenameNoReplaceKernelW16(t *testing.T, err error) {
	t.Helper()
	prev := renameNoReplaceKernel
	renameNoReplaceKernel = func(string, string) error { return err }
	t.Cleanup(func() { renameNoReplaceKernel = prev })
}

func stubPublishNoReplaceLinkW17L(t *testing.T, err error) {
	t.Helper()
	prev := publishNoReplaceLink
	publishNoReplaceLink = func(string, string) error { return err }
	t.Cleanup(func() { publishNoReplaceLink = prev })
}

func stubNoClobberProbeFn(t *testing.T, fn func(afero.Fs, string, string) error) {
	t.Helper()
	stubNoClobberProbe(t, fn)
}

type issue252VerifiedOperation struct {
	name string
	run  func(afero.Fs, string, string, VerifiedSourceProof) error
}

func issue252VerifiedOperations() []issue252VerifiedOperation {
	return []issue252VerifiedOperation{
		{"copy", CopyFileNoReplaceVerified},
		{"copy-mode", func(fs afero.Fs, s, d string, p VerifiedSourceProof) error {
			_, err := CopyFileNoReplaceVerifiedMode(fs, s, d, p, 0o640)
			return err
		}},
		{"copy-install", func(fs afero.Fs, s, d string, p VerifiedSourceProof) error {
			_, err := CopyFileNoReplaceVerifiedInstall(fs, s, d, p)
			return err
		}},
		{"copy-digest", func(fs afero.Fs, s, d string, p VerifiedSourceProof) error {
			_, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, s, d, p, stagingFileMode())
			return err
		}},
		{"copy-digest-mode", func(fs afero.Fs, s, d string, p VerifiedSourceProof) error {
			_, _, err := CopyFileNoReplaceVerifiedDigestMode(fs, s, d, p, 0o640)
			return err
		}},
		{"cross-device-move", MoveFileNoReplaceVerified},
		{"cross-device-move-mode", func(fs afero.Fs, s, d string, p VerifiedSourceProof) error {
			_, err := MoveFileNoReplaceVerifiedMode(fs, s, d, p, 0o640)
			return err
		}},
	}
}

func issue252AllStreamOperations() []issue252VerifiedOperation {
	return append(issue252VerifiedOperations(),
		issue252VerifiedOperation{"legacy-copy", func(fs afero.Fs, s, d string, _ VerifiedSourceProof) error { return CopyFileNoReplace(fs, s, d) }},
		issue252VerifiedOperation{"legacy-copy-digest", func(fs afero.Fs, s, d string, _ VerifiedSourceProof) error {
			_, err := copyFileNoReplaceDigest(fs, s, d)
			return err
		}},
		issue252VerifiedOperation{"legacy-cross-device-move", func(fs afero.Fs, s, d string, _ VerifiedSourceProof) error { return MoveFileNoReplace(fs, s, d) }},
	)
}

func review252Copies() map[string]func(afero.Fs, string, string, VerifiedSourceProof) (*BoundInstallIdentity, error) {
	return map[string]func(afero.Fs, string, string, VerifiedSourceProof) (*BoundInstallIdentity, error){
		"digest-mode": func(fs afero.Fs, s, d string, p VerifiedSourceProof) (*BoundInstallIdentity, error) {
			_, id, err := CopyFileNoReplaceVerifiedDigestMode(fs, s, d, p, 0o400)
			return id, err
		},
		"install": CopyFileNoReplaceVerifiedInstall,
	}
}

func TestReview252SourceMutationDuringProbe(t *testing.T) {
	for name, op := range review252Copies() {
		t.Run(name, func(t *testing.T) {
			for _, mut := range []string{"rewrite", "swap"} {
				t.Run(mut, func(t *testing.T) {
					root := t.TempDir()
					src, dst := filepath.Join(root, "src"), filepath.Join(root, "out", "dst")
					original, foreign := []byte("admitted bytes"), []byte("foreign replacement with a different length")
					require.NoError(t, os.WriteFile(src, original, 0o600))
					admitted := stubOSStat(t, src)
					proof := func(_ string, fi os.FileInfo) error {
						if !os.SameFile(admitted, fi) {
							return errors.New("foreign source")
						}
						return nil
					}
					oldProbe := publishNoClobberProbe
					t.Cleanup(func() { publishNoClobberProbe = oldProbe })
					probes := 0
					publishNoClobberProbe = func(fs afero.Fs, s, d string) error {
						probes++
						if mut == "swap" {
							require.NoError(t, os.Rename(src, src+".admitted"))
						}
						require.NoError(t, os.WriteFile(src, foreign, 0o600))
						return oldProbe(fs, s, d)
					}
					installed, err := op(afero.NewOsFs(), src, dst, proof)
					require.Equal(t, 1, probes)
					require.Equal(t, string(foreign), mustReadOS(t, src))
					if mut == "rewrite" {
						require.ErrorIs(t, err, ErrTakeAsideForeign)
						require.Nil(t, installed)
						require.NoFileExists(t, dst)
						entries, re := os.ReadDir(filepath.Dir(dst))
						require.NoError(t, re)
						require.Empty(t, entries)
					} else {
						require.NoError(t, err)
						require.NotNil(t, installed)
						require.Equal(t, string(original), mustReadOS(t, dst))
						if name == "digest-mode" {
							require.Equal(t, os.FileMode(0o400), stubOSStat(t, dst).Mode().Perm())
						}
					}
				})
			}
		})
	}
}

func TestReview252ParentRetargetDuringProbe(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unsupported bool
	}{{"capable-new-parent", false}, {"unsupported-new-parent", true}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			a, b, link := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "out")
			require.NoError(t, os.Mkdir(a, 0o700))
			require.NoError(t, os.Mkdir(b, 0o700))
			require.NoError(t, os.Symlink(a, link))
			src, dst := filepath.Join(root, "src"), filepath.Join(link, "dst")
			const original = "admitted source bytes"
			writeFileOS(t, src, original, 0o600)
			admitted := stubOSStat(t, src)
			proof := func(_ string, fi os.FileInfo) error { require.True(t, os.SameFile(admitted, fi)); return nil }
			oldProbe := publishNoClobberProbe
			t.Cleanup(func() { publishNoClobberProbe = oldProbe })
			calls, planted, retained := 0, "", ""
			publishNoClobberProbe = func(fs afero.Fs, s, d string) error {
				calls++
				if calls == 1 {
					require.NoError(t, oldProbe(fs, s, d))
					retained, planted = filepath.Join(a, filepath.Base(d)), filepath.Join(b, filepath.Base(d))
					writeFileOS(t, planted, "foreign sentinel", 0o600)
					require.NoError(t, os.Remove(link))
					require.NoError(t, os.Symlink(b, link))
					return nil
				}
				if tc.unsupported {
					return errors.Join(ErrPublishNoReplaceUnsupported, syscall.EPERM)
				}
				return oldProbe(fs, s, d)
			}
			_, err := CopyFileNoReplaceVerifiedInstall(afero.NewOsFs(), src, dst, proof)
			require.Equal(t, 2, calls)
			require.Equal(t, "foreign sentinel", mustReadOS(t, planted))
			require.Zero(t, stubOSStat(t, retained).Size())
			require.Equal(t, original, mustReadOS(t, src))
			if tc.unsupported {
				require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
				require.NoFileExists(t, dst)
			} else {
				require.NoError(t, err)
				require.Equal(t, original, mustReadOS(t, dst))
			}
			names, re := os.ReadDir(b)
			require.NoError(t, re)
			for _, n := range names {
				require.False(t, strings.Contains(n.Name(), ".nrstg"))
			}
		})
	}
}

func TestReview252AdmissionPrecedesProbe(t *testing.T) {
	for name, op := range review252Copies() {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "out", "dst")
			writeFileOS(t, src, "source", 0o600)
			rej := errors.New("rejected source")
			stubNoClobberProbeFn(t, func(afero.Fs, string, string) error { t.Fatal("source admission must precede probe"); return nil })
			installed, err := op(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { return rej })
			require.ErrorIs(t, err, rej)
			require.ErrorIs(t, err, ErrTakeAsideForeign)
			require.Nil(t, installed)
			entries, re := os.ReadDir(filepath.Dir(dst))
			require.NoError(t, re)
			require.Empty(t, entries)
		})
	}
}

func TestReview252NoPayloadReadOnUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name    string
		install bool
	}{{"digest-tail", false}, {"install-tail", true}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "out", "dst")
			require.NoError(t, os.Mkdir(filepath.Dir(dst), 0o700))
			writeFileOS(t, src, strings.Repeat("x", 1024), 0o600)
			f, err := os.Open(src)
			require.NoError(t, err)
			defer f.Close()
			var reads, count int
			counted := &hookFile{File: f, read: func(b []byte) (int, error) {
				reads++
				n, rerr := f.Read(b)
				count += n
				return n, rerr
			}}
			stubRenameNoReplaceKernelW16(t, syscall.EINVAL)
			stubPublishNoReplaceLinkW17L(t, syscall.EPERM)
			if tc.install {
				_, err = copyStreamNoReplaceInstallReproof(afero.NewOsFs(), counted, dst, nil)
			} else {
				_, _, err = copyStreamNoReplaceDigestReproof(afero.NewOsFs(), counted, dst, nil, 0o600)
			}
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.Zero(t, count)
			require.Zero(t, reads)
			entries, err := os.ReadDir(filepath.Dir(dst))
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestReview252ProbeCompletedDoesNotMeanPayloadPublished(t *testing.T) {
	for name, op := range review252Copies() {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "out", "dst")
			writeFileOS(t, src, "unchanged source", 0o600)
			admitted := stubOSStat(t, src)
			proof := func(_ string, fi os.FileInfo) error { require.True(t, os.SameFile(admitted, fi)); return nil }
			oldRename, oldRemove := renameNoReplaceKernel, publishNoReplaceRemove
			t.Cleanup(func() { renameNoReplaceKernel, publishNoReplaceRemove = oldRename, oldRemove })
			probes := 0
			renameNoReplaceKernel = func(s, d string) error {
				if strings.HasPrefix(filepath.Base(s), ".nrprobe.") {
					probes++
					return syscall.EINVAL
				}
				return oldRename(s, d)
			}
			publishNoReplaceRemove = func(s string) error {
				if strings.HasPrefix(filepath.Base(s), ".nrprobe.") {
					return syscall.EPERM
				}
				return oldRemove(s)
			}
			for range 2 {
				installed, err := op(afero.NewOsFs(), src, dst, proof)
				require.Error(t, err)
				require.Nil(t, installed)
				require.NoFileExists(t, dst)
				require.Equal(t, "unchanged source", mustReadOS(t, src))
				require.False(t, PublishCompleted(err))
			}
			require.Equal(t, 2, probes)
		})
	}
}

func TestIssue252VerifiedStreamsProbeBeforePayload(t *testing.T) {
	for _, tc := range issue252VerifiedOperations() {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source.mp4"), filepath.Join(root, "nas", "movie.mp4")
			payload := strings.Repeat("synthetic-media-", 64)
			writeFileOS(t, src, payload, 0o640)
			admitted := stubOSStat(t, src)
			proof := func(_ string, info os.FileInfo) error { require.True(t, os.SameFile(admitted, info)); return nil }
			oldRename := renameNoReplaceKernel
			t.Cleanup(func() { renameNoReplaceKernel = oldRename })
			probes, stagedBytes := 0, int64(0)
			renameNoReplaceKernel = func(s, d string) error {
				if filepath.Dir(s) != filepath.Dir(dst) {
					if d == dst {
						return syscall.EXDEV
					}
					return oldRename(s, d)
				}
				if strings.HasPrefix(filepath.Base(s), ".nrprobe.") {
					probes++
				} else if info, err := os.Stat(s); err == nil && info.Mode().IsRegular() && info.Size() > stagedBytes {
					stagedBytes = info.Size()
				}
				return syscall.EINVAL
			}
			oldLink := publishNoReplaceLink
			t.Cleanup(func() { publishNoReplaceLink = oldLink })
			publishNoReplaceLink = func(s, d string) error {
				if filepath.Dir(s) == filepath.Dir(dst) {
					return syscall.EPERM
				}
				return oldLink(s, d)
			}
			var err error
			for range 2 {
				err = tc.run(afero.NewOsFs(), src, dst, proof)
				require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			}
			require.NotErrorIs(t, err, syscall.EINVAL)
			require.False(t, PublishCompleted(err))
			require.Equal(t, payload, mustReadOS(t, src))
			require.NoFileExists(t, dst)
			entries, re := os.ReadDir(filepath.Dir(dst))
			require.NoError(t, re)
			require.Empty(t, entries)
			require.Equal(t, int64(0), stagedBytes)
			require.Equal(t, 1, probes)
		})
	}
}

func TestIssue252VerifiedPreflightPreservesEarlyCollision(t *testing.T) {
	for _, tc := range issue252VerifiedOperations() {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source"), filepath.Join(root, "target")
			writeFileOS(t, src, "source", 0o600)
			writeFileOS(t, dst, "foreign", 0o600)
			stubNoClobberProbeFn(t, func(afero.Fs, string, string) error { t.Fatal("must refuse before preflight"); return nil })
			err := tc.run(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { t.Fatal("must refuse before admission"); return nil })
			require.ErrorIs(t, err, ErrPublishCollision)
			require.Equal(t, "foreign", mustReadOS(t, dst))
			require.Equal(t, "source", mustReadOS(t, src))
		})
	}
}

func TestIssue252VerifiedPositiveProbeStillChecksPublication(t *testing.T) {
	for _, tc := range issue252VerifiedOperations() {
		for _, sub := range []struct {
			name      string
			collision bool
		}{{"late-io-error", false}, {"late-collision", true}} {
			t.Run(tc.name+"/"+sub.name, func(t *testing.T) {
				root := t.TempDir()
				src, dst := filepath.Join(root, "source"), filepath.Join(root, "nas", "target")
				writeFileOS(t, src, "source", 0o600)
				oldRename := renameNoReplaceKernel
				t.Cleanup(func() { renameNoReplaceKernel = oldRename })
				probes, publishes := 0, 0
				renameNoReplaceKernel = func(s, d string) error {
					if filepath.Dir(s) != filepath.Dir(dst) {
						if d == dst {
							return syscall.EXDEV
						}
						return oldRename(s, d)
					}
					if strings.HasPrefix(filepath.Base(s), ".nrprobe.") {
						err := oldRename(s, d)
						if strings.HasSuffix(d, ".published") {
							probes++
							require.NoError(t, err)
							if sub.collision {
								writeFileOS(t, dst, "foreign", 0o600)
							}
						}
						return err
					}
					if d == dst {
						publishes++
						if sub.collision {
							return oldRename(s, d)
						}
						return syscall.EIO
					}
					return oldRename(s, d)
				}
				err := tc.run(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { return nil })
				if sub.collision {
					require.ErrorIs(t, err, ErrPublishCollision)
					require.Equal(t, "foreign", mustReadOS(t, dst))
				} else {
					require.ErrorIs(t, err, syscall.EIO)
					require.NoFileExists(t, dst)
				}
				require.False(t, PublishCompleted(err))
				require.Equal(t, 1, probes)
				require.Equal(t, 1, publishes)
				require.Equal(t, "source", mustReadOS(t, src))
			})
		}
	}
}

func TestIssue252VerifiedPreflightKeepsForeignProbeSubstitution(t *testing.T) {
	for _, tc := range issue252VerifiedOperations() {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source"), filepath.Join(root, "nas", "target")
			writeFileOS(t, src, "source", 0o600)
			oldRename := renameNoReplaceKernel
			t.Cleanup(func() { renameNoReplaceKernel = oldRename })
			renameNoReplaceKernel = func(s, d string) error {
				if filepath.Dir(s) != filepath.Dir(dst) && d == dst {
					return syscall.EXDEV
				}
				return oldRename(s, d)
			}
			var replaced string
			stubNoClobberProbeFn(t, func(_ afero.Fs, s, _ string) error {
				replaced = s
				require.NoError(t, os.Rename(s, s+".retained"))
				writeFileOS(t, s, "foreign probe successor", 0o600)
				return fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
			})
			err := tc.run(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { return nil })
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.NotEmpty(t, replaced)
			require.Equal(t, "foreign probe successor", mustReadOS(t, replaced))
			require.Equal(t, "source", mustReadOS(t, src))
			require.NoFileExists(t, dst)
		})
	}
}

func TestIssue252VerifiedMoveProbeFailureRestorationCollision(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "source"), filepath.Join(root, "nas", "target")
	writeFileOS(t, src, "admitted source", 0o600)
	oldRename := renameNoReplaceKernel
	t.Cleanup(func() { renameNoReplaceKernel = oldRename })
	var claim string
	renameNoReplaceKernel = func(s, d string) error {
		if filepath.Dir(s) != filepath.Dir(dst) && d == dst {
			claim = s
			return syscall.EXDEV
		}
		return oldRename(s, d)
	}
	stubNoClobberProbeFn(t, func(_ afero.Fs, _, _ string) error {
		require.NoFileExists(t, src)
		writeFileOS(t, src, "foreign source successor", 0o600)
		return fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
	})
	err := MoveFileNoReplaceVerified(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { return nil })
	require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
	require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
	require.False(t, PublishCompleted(err))
	require.Equal(t, "foreign source successor", mustReadOS(t, src))
	require.NotEmpty(t, claim)
	require.Equal(t, "admitted source", mustReadOS(t, claim))
	require.NoFileExists(t, dst)
}

func TestIssue252VerifiedPreflightRefusalAttributesNoOutput(t *testing.T) {
	for _, name := range []string{"mode", "install", "digest-mode"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source"), filepath.Join(root, "out", "target")
			writeFileOS(t, src, "source", 0o600)
			stubNoClobberProbeFn(t, func(afero.Fs, string, string) error {
				return fmt.Errorf("%w: %w", ErrPublishNoReplaceUnsupported, syscall.EPERM)
			})
			fs := afero.NewOsFs()
			proof := func(string, os.FileInfo) error { return nil }
			var id *BoundInstallIdentity
			var digest string
			var err error
			switch name {
			case "mode":
				id, err = CopyFileNoReplaceVerifiedMode(fs, src, dst, proof, 0o600)
			case "install":
				id, err = CopyFileNoReplaceVerifiedInstall(fs, src, dst, proof)
			case "digest-mode":
				digest, id, err = CopyFileNoReplaceVerifiedDigestMode(fs, src, dst, proof, 0o600)
			}
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.Nil(t, id)
			require.Empty(t, digest)
			require.FileExists(t, src)
			require.NoFileExists(t, dst)
		})
	}
}

func TestIssue252VerifiedInterruptedStreamPreservesSource(t *testing.T) {
	for _, name := range []string{"mode", "install", "digest-mode"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "source"), filepath.Join(root, "out", "target")
			writeFileOS(t, src, "source", 0o600)
			require.NoError(t, os.Mkdir(filepath.Dir(dst), 0o700))
			fs := afero.NewOsFs()
			in, err := fs.Open(src)
			require.NoError(t, err)
			var closed bool
			file := &hookFile{File: in, read: func([]byte) (int, error) { return 0, syscall.EINTR }, close: func() error { closed = true; return in.Close() }}
			proof := func(string, os.FileInfo) error { return nil }
			var id *BoundInstallIdentity
			var digest string
			switch name {
			case "mode":
				id, err = streamVerifiedSource(fs, file, src, dst, proof, "copy", "source", false, 0o600)
			case "install":
				id, err = streamVerifiedSourceInstall(fs, file, src, dst, proof)
			case "digest-mode":
				digest, id, err = streamVerifiedSourceDigest(fs, file, src, dst, proof, "copy", "source", 0o600)
			}
			require.ErrorIs(t, err, syscall.EINTR)
			require.True(t, closed)
			require.Nil(t, id)
			require.Empty(t, digest)
			require.False(t, PublishCompleted(err))
			require.Equal(t, "source", mustReadOS(t, src))
			entries, re := os.ReadDir(filepath.Dir(dst))
			require.NoError(t, re)
			require.Empty(t, entries)
		})
	}
}

func TestIssue252CompletionBelongsOnlyToFinalPayload(t *testing.T) {
	for _, tc := range issue252AllStreamOperations() {
		for _, sub := range []struct {
			name      string
			failProbe bool
		}{{"payload-cleanup-failure", false}, {"probe-cleanup-failure", true}} {
			t.Run(tc.name+"/"+sub.name, func(t *testing.T) {
				root := t.TempDir()
				src, dst := filepath.Join(root, "source"), filepath.Join(root, "out", "target")
				writeFileOS(t, src, "admitted source", 0o600)
				oldRename, oldRemove := renameNoReplaceKernel, publishNoReplaceRemove
				t.Cleanup(func() { renameNoReplaceKernel, publishNoReplaceRemove = oldRename, oldRemove })
				probes := 0
				renameNoReplaceKernel = func(s, d string) error {
					if filepath.Dir(s) != filepath.Dir(dst) && d == dst {
						return syscall.EXDEV
					}
					isProbe := strings.HasPrefix(filepath.Base(s), ".nrprobe.")
					if isProbe && strings.HasSuffix(d, ".published") {
						probes++
					}
					if (sub.failProbe && isProbe) || (!sub.failProbe && strings.Contains(filepath.Base(s), ".nrstg.")) {
						return syscall.EINVAL
					}
					return oldRename(s, d)
				}
				publishNoReplaceRemove = func(p string) error {
					if (sub.failProbe && strings.HasPrefix(filepath.Base(p), ".nrprobe.")) || (!sub.failProbe && (strings.Contains(filepath.Base(p), ".nrstg.") || p == dst)) {
						return syscall.EPERM
					}
					return oldRemove(p)
				}
				for range 2 {
					err := tc.run(afero.NewOsFs(), src, dst, func(string, os.FileInfo) error { return nil })
					require.Error(t, err)
					if sub.failProbe {
						require.False(t, PublishCompleted(err))
						require.NoFileExists(t, dst)
						require.ErrorContains(t, err, "no payload published")
						require.ErrorContains(t, err, syscall.EPERM.Error())
						require.ErrorContains(t, err, ".published")
					} else {
						require.True(t, PublishCompleted(err))
						require.Equal(t, "admitted source", mustReadOS(t, dst))
					}
					require.Equal(t, "admitted source", mustReadOS(t, src))
					if !sub.failProbe {
						break
					}
				}
				if sub.failProbe {
					require.Equal(t, 2, probes)
				} else {
					require.Equal(t, 1, probes)
				}
			})
		}
	}
}

func TestNoClobberProbeLinuxFUSERefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		move bool
	}{{"copy", false}, {"cross-device move", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "movie.mp4"), filepath.Join(dir, "out", "movie.mp4")
			writeFileOS(t, src, "original payload", 0o600)
			prevK, prevL := renameNoReplaceKernel, publishNoReplaceLink
			t.Cleanup(func() { renameNoReplaceKernel, publishNoReplaceLink = prevK, prevL })
			probes, links := 0, 0
			renameNoReplaceKernel = func(s, d string) error {
				if s == src {
					require.True(t, tc.move)
					return syscall.EXDEV
				}
				require.True(t, strings.HasPrefix(filepath.Base(s), ".nrprobe."))
				require.Equal(t, filepath.Dir(dst), filepath.Dir(s))
				probes++
				return syscall.EINVAL
			}
			publishNoReplaceLink = func(s, _ string) error {
				links++
				require.True(t, strings.HasPrefix(filepath.Base(s), ".nrprobe."))
				return syscall.EPERM
			}
			op := CopyFileNoReplace
			if tc.move {
				op = MoveFileNoReplace
			}
			for range 2 {
				err := op(afero.NewOsFs(), src, dst)
				require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
				require.NotErrorIs(t, err, syscall.EINVAL)
				require.False(t, isCrossDeviceError(err))
				for _, txt := range []string{"renameat2(RENAME_NOREPLACE)", syscall.EINVAL.Error(), "link(2)", syscall.EPERM.Error(), "source/destination pair", "filesystem support or access policy"} {
					require.ErrorContains(t, err, txt)
				}
			}
			require.Equal(t, 1, probes)
			require.Equal(t, 1, links)
			require.Equal(t, "original payload", mustReadOS(t, src))
			entries, err := os.ReadDir(filepath.Dir(dst))
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestNoClobberProbeLinuxSameVolumeMoveUntouched(t *testing.T) {
	for _, tc := range []struct {
		name      string
		incapable bool
	}{{"capable", false}, {"incapable", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "dest")
			writeFileOS(t, src, "payload", 0o600)
			stubNoClobberProbeFn(t, func(afero.Fs, string, string) error { t.Fatal("same-volume move must never probe"); return nil })
			if tc.incapable {
				stubRenameNoReplaceKernelW16(t, syscall.EINVAL)
				stubPublishNoReplaceLinkW17L(t, syscall.EPERM)
			}
			err := MoveFileNoReplace(afero.NewOsFs(), src, dst)
			if tc.incapable {
				require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
				require.NotErrorIs(t, err, syscall.EINVAL)
				require.FileExists(t, src)
				require.NoFileExists(t, dst)
			} else {
				require.NoError(t, err)
				require.NoFileExists(t, src)
				require.FileExists(t, dst)
			}
		})
	}
}

func TestPublishNoReplaceLinuxW16_UnsupportedFlagDegradesToFallback(t *testing.T) {
	for _, errno := range []error{syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			stubRenameNoReplaceKernelW16(t, errno)
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg")
			writeFileOS(t, src, "staged", 0o644)
			require.NoError(t, publishNoReplaceOSFS(src, dst))
			require.Equal(t, "staged", mustReadOS(t, dst))
			_, err := os.Stat(src)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestPublishNoReplaceLinuxW16_DegradedPublishStillRefusesOccupied(t *testing.T) {
	stubRenameNoReplaceKernelW16(t, syscall.ENOSYS)
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg")
	writeFileOS(t, src, "staged", 0o644)
	writeFileOS(t, dst, "racer", 0o644)
	require.ErrorIs(t, publishNoReplaceOSFS(src, dst), ErrPublishCollision)
	require.Equal(t, "racer", mustReadOS(t, dst))
}

func TestPublishNoReplaceLinuxW16_GenericKernelErrorSurfaces(t *testing.T) {
	stubRenameNoReplaceKernelW16(t, syscall.EPERM)
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg")
	writeFileOS(t, src, "staged", 0o644)
	err := publishNoReplaceOSFS(src, dst)
	require.ErrorIs(t, err, syscall.EPERM)
	require.NotErrorIs(t, err, ErrPublishCollision)
	require.Contains(t, err.Error(), "no-replace renameat2")
	_, serr := os.Stat(dst)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestPublishNoReplaceLinuxW17_UnsupportedKernelAndLinksRefuseEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name         string
		kernel, link error
	}{
		{"enosys kernel + eperm links (FAT/exFAT posture)", syscall.ENOSYS, syscall.EPERM},
		{"einval kernel + enotsup links", syscall.EINVAL, syscall.ENOTSUP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubRenameNoReplaceKernelW16(t, tc.kernel)
			stubPublishNoReplaceLinkW17L(t, tc.link)
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "staged.tmp"), filepath.Join(dir, "poster.jpg")
			writeFileOS(t, src, "staged", 0o644)
			err := PublishNoReplace(afero.NewOsFs(), src, dst)
			require.ErrorIs(t, err, ErrPublishNoReplaceUnsupported)
			require.ErrorIs(t, err, tc.link)
			require.NotErrorIs(t, err, ErrPublishCollision)
			require.Equal(t, "staged", mustReadOS(t, src))
			_, serr := os.Stat(dst)
			require.ErrorIs(t, serr, os.ErrNotExist)
		})
	}
}

func TestVacateLinkObjectOsFsLinux_KernelResponseClasses(t *testing.T) {
	root := t.TempDir()
	name, terminal, target := filepath.Join(root, "movie.mkv"), filepath.Join(root, "terminal"), filepath.Join(root, "real.mkv")
	writeFileOS(t, target, "x", 0o644)
	require.NoError(t, os.Symlink(target, name))
	t.Run("eexist maps to the publish collision class", func(t *testing.T) {
		stubRenameNoReplaceKernelW16(t, syscall.EEXIST)
		require.ErrorIs(t, vacateLinkObjectOsFs(name, terminal), ErrPublishCollision)
	})
	t.Run("unsupported classes refuse typed, never the link(2) fallback", func(t *testing.T) {
		for _, errno := range []error{syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP} {
			stubRenameNoReplaceKernelW16(t, errno)
			require.ErrorIs(t, vacateLinkObjectOsFs(name, terminal), ErrPublishNoReplaceUnsupported)
		}
	})
	t.Run("enoent keeps the not-exist class for the caller's vanished mapping", func(t *testing.T) {
		stubRenameNoReplaceKernelW16(t, syscall.ENOENT)
		assert.True(t, errors.Is(vacateLinkObjectOsFs(name, terminal), os.ErrNotExist))
	})
	t.Run("any other kernel failure wraps", func(t *testing.T) {
		stubRenameNoReplaceKernelW16(t, syscall.EIO)
		err := vacateLinkObjectOsFs(name, terminal)
		require.ErrorIs(t, err, syscall.EIO)
		require.NotErrorIs(t, err, ErrPublishNoReplaceUnsupported)
	})
	got, _ := os.Readlink(name)
	assert.Equal(t, target, got)
}
