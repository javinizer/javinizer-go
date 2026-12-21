package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

// codex P1 (PRRT_kwDORn9KaM6qLkJz): a replant inside the authentication window
// leaves the identity the sweep authenticated OUT of sync with the tree about
// to be renamed+deleted — the rename must not reach it, the foreign content
// must stay byte-intact. The swap fires at the sweep's post-auth identity
// verify (the exact seam the binding closes).
func TestSweepArtifactStagingRefusesReplantBeforeRemove(t *testing.T) {
	base := afero.NewOsFs()
	parent := t.TempDir()
	seedStagingRoot(t, base, parent, nil)
	setSweepSeams(t, fsutil.ProcessDead, nil)

	var victim string
	entries, err := afero.ReadDir(base, parent)
	require.NoError(t, err)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), artifactStageDirPrefix) {
			victim = filepath.Join(parent, e.Name())
		}
	}
	require.NotEmpty(t, victim)

	done := false
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if !done && filepath.Clean(name) == filepath.Clean(victim) {
				done = true
				_ = base.RemoveAll(victim)
				_ = base.MkdirAll(victim, 0o755)
				_ = afero.WriteFile(base, filepath.Join(victim, "foreign.bin"), []byte("foreign"), 0o644)
			}
			if l, ok := base.(afero.Lstater); ok {
				return l.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	sweepArtifactStaging(fs, parent)
	require.True(t, done, "the identity probe ran")

	entries, err = afero.ReadDir(base, parent)
	require.NoError(t, err)
	kept := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		_, readErr := afero.ReadFile(base, filepath.Join(parent, e.Name(), "foreign.bin"))
		if readErr == nil {
			kept = true
		}
	}
	assert.True(t, kept, "the replanted foreign tree must be retained byte-intact, never finalized for removal")
}
