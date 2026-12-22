//go:build !windows

package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestArtifactStageCleanupRetainsTreeAndProofWhenRenameChangesIdentity(t *testing.T) {
	parent, base := t.TempDir(), afero.NewOsFs()
	var mu sync.Mutex
	saved, known, seq := map[string]uint64{}, map[string]bool{}, uint64(0)
	ident := func(name string) (os.FileInfo, error) {
		info, err := base.Stat(name)
		if err != nil {
			return nil, err
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			key, clone := filepath.Clean(name), *stat
			mu.Lock()
			known[key] = true
			if ino, ok := saved[key]; ok {
				clone.Ino = ino
			}
			mu.Unlock()
			return sysStatInfo{info, &clone}, nil
		}
		return info, nil
	}
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base, onStat: ident, onRename: func(o, n string) error {
			if err := base.Rename(o, n); err != nil {
				return err
			}
			key := filepath.Clean(n)
			mu.Lock()
			defer mu.Unlock()
			if !known[key] {
				seq++
				saved[key], known[key] = 1_000_000_000+seq, true
			}
			return nil
		}},
		onLstat: func(n string) (os.FileInfo, bool, error) { i, e := ident(n); return i, true, e },
	}
	root := seedStagingRoot(t, fs, parent, nil)
	(&artifactStage{fs: fs, root: root, finalRoot: filepath.Join(parent, "MIDV-516")}).cleanup()
	entries, _ := afero.ReadDir(fs, parent)
	retained := ""
	for _, e := range entries {
		if e.IsDir() && strings.Contains(e.Name(), artifactStageQuarantineMark) {
			retained = filepath.Join(parent, e.Name())
		}
	}
	require.True(t, retained != "" && g3DirExists(t, fs, retained))
	wfExist(t, fs, root+artifactStageProofSuffix)
}
