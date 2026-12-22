//go:build linux

package workflow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/logging"
)

func TestReadNFOSnapshotSkipsRelativeCandidateWithoutWorkingDirectory(t *testing.T) {
	origWD := g4Ok(os.Getwd())
	origPWD, hadPWD := os.LookupEnv("PWD")
	root := t.TempDir()
	emptyCWD, absNFO, content := filepath.Join(root, "empty-cwd"), filepath.Join(root, "movie.nfo"), "<movie><title>absolute fallback</title></movie>"
	require.NoError(t, os.Mkdir(emptyCWD, 0o700))
	wfOSWrite(t, absNFO, content)
	base := afero.NewOsFs()
	var opened []string
	fs := &hookFS{Fs: base, onOpen: func(p string) (afero.File, error) { opened = append(opened, p); return base.Open(p) }}

	t.Run("skips relative and reads absolute", func(t *testing.T) {
		t.Chdir(emptyCWD)
		require.NoError(t, os.Remove(emptyCWD))
		_, err := os.Getwd()
		require.ErrorIs(t, err, os.ErrNotExist)
		res := readNFOSnapshot(logging.GlobalLogger(), fs, "movie.nfo", absNFO)
		require.True(t, res.FoundPath == absNFO && res.Content == content && len(opened) == 1 && opened[0] == absNFO)
	})
	pwd, present := os.LookupEnv("PWD")
	require.True(t, g4Ok(os.Getwd()) == origWD && present == hadPWD && pwd == origPWD && wfOSRead(t, absNFO) == content)
	require.NoDirExists(t, emptyCWD)
}
