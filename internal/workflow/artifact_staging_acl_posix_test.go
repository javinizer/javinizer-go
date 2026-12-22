//go:build !windows

package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func g3ACLFixture(t *testing.T, widen bool, chmodErr error) (*hookLstaterFS, *int, string) {
	t.Helper()
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	base, calls := afero.NewOsFs(), new(int)
	if chmodErr == nil {
		chmodErr = syscall.EPERM
	}
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onChmod: func(p string, _ os.FileMode) error {
				*calls++
				return &os.PathError{Op: "chmod", Path: p, Err: chmodErr}
			},
			onOpenFile: func(p string, fl int, m os.FileMode) (afero.File, error) {
				if widen && strings.Contains(p, ".jv-stage.artifact-marker.") {
					m = 0o644
				}
				return base.OpenFile(p, fl, m)
			},
		},
		onLstat: func(p string) (os.FileInfo, bool, error) { i, e := os.Lstat(p); return i, true, e },
	}, calls, t.TempDir()
}

func TestArtifactStageACLCleanupKeepsAuthenticatedProofFlow(t *testing.T) {
	fs, calls, parent := g3ACLFixture(t, false, nil)
	root, err := allocateArtifactStage(fs, parent)
	require.NoError(t, err)
	col := filepath.Join(root, artifactStageManifestName) + ".jv-stage.artifact-marker.0"
	require.NoError(t, os.WriteFile(col, []byte("existing"), 0o600))
	writeArtifactStageManifest(fs, root)
	m, ok := readArtifactStageAuthenticatedManifest(fs, root)
	require.True(t, ok && m.Directory.matchesPath(fs, root) && wfOSRead(t, col) == "existing" && mustSweepStat(t, filepath.Join(root, artifactStageManifestName)).Mode().Perm() == 0o600)
	require.NoError(t, os.WriteFile(filepath.Join(root, "leftover"), []byte("tmp"), 0o600))
	markArtifactStageCompleted(fs, root)
	writeArtifactStageProof(fs, root)
	require.True(t, readArtifactStageProof(fs, root))
	(&artifactStage{fs: fs, root: root}).cleanup()
	pr260AssertStageGone(t, fs, parent)
	require.Zero(t, *calls)
}

func TestArtifactStageACLEarlyFailureCleansOwnedRoot(t *testing.T) {
	fs, calls, parent := g3ACLFixture(t, false, nil)
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "acl-early"}, models.FileMatchInfo{Path: filepath.Join(parent, "missing.mp4")}, parent)
	cmd.Organize.Skip = false
	_, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
	require.ErrorContains(t, err, "artifact staging source")
	pr260AssertStageGone(t, fs, parent)
	require.Zero(t, *calls)
}

func TestArtifactStageACLDeferredPublicationAndCleanup(t *testing.T) {
	for _, move := range []bool{false, true} {
		fs, calls, _ := g3ACLFixture(t, false, nil)
		_, root, source, _, _, unrelated, match := pr260FencedFiles(t, "acl")
		dest, org := filepath.Join(root, "library"), g3VerifiedOrg(fs, false)
		cmd := g3VerifiedCmd("acl", match, dest, move, "")
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: org}, org, fs, root, source, dest, match, cmd)
		require.NoError(t, err)
		st.cleanup()
		pr260AssertStageGone(t, fs, root)
		pr260AssertStageGone(t, fs, dest)
		require.True(t, wfOSRead(t, filepath.Join(dest, "movie", "movie.mp4")) == "video" && wfOSRead(t, unrelated) == "unrelated" && *calls == 0)
	}
}

func TestArtifactStageACLInheritedWiderModeStillCleansOwnedRoot(t *testing.T) {
	fs, calls, parent := g3ACLFixture(t, true, nil)
	root, err := allocateArtifactStage(fs, parent)
	require.NoError(t, err)
	writeArtifactStageManifest(fs, root)
	m, ok := readArtifactStageAuthenticatedManifest(fs, root)
	require.True(t, ok && m.Directory.matchesPath(fs, root) && *calls == 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "leftover"), []byte("tmp"), 0o600))
	(&artifactStage{fs: fs, root: root}).cleanup()
	pr260AssertStageGone(t, fs, parent)
}

func TestArtifactStageUnexpectedChmodFailureStillRetained(t *testing.T) {
	fs, calls, parent := g3ACLFixture(t, true, syscall.EIO)
	root, err := allocateArtifactStage(fs, parent)
	require.NoError(t, err)
	writeArtifactStageManifest(fs, root)
	_, ok := readArtifactStageAuthenticatedManifest(fs, root)
	require.True(t, !ok && *calls == 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "payload"), []byte("preserve"), 0o600))
	(&artifactStage{fs: fs, root: root}).cleanup()
	sweepArtifactStaging(fs, parent)
	require.Equal(t, "preserve", wfOSRead(t, filepath.Join(root, "payload")))
}

func TestArtifactStageACLForeignSubstitutionStillRetained(t *testing.T) {
	for _, sym := range []bool{false, true} {
		fs, _, parent := g3ACLFixture(t, false, nil)
		root, _ := allocateArtifactStage(fs, parent)
		writeArtifactStageManifest(fs, root)
		manifest := wfOSRead(t, filepath.Join(root, artifactStageManifestName))
		require.NoError(t, os.Rename(root, root+".owned"))
		foreign := map[bool]string{true: filepath.Join(parent, "foreign"), false: root}[sym]
		require.NoError(t, os.Mkdir(foreign, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(foreign, "payload"), []byte("foreign"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(foreign, artifactStageManifestName), []byte(manifest), 0o600))
		if sym {
			require.NoError(t, os.Symlink(foreign, root))
		}
		(&artifactStage{fs: fs, root: root}).cleanup()
		sweepArtifactStaging(fs, parent)
		require.Equal(t, "foreign", wfOSRead(t, filepath.Join(foreign, "payload")))
	}
}
