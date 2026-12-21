package history

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func newOpenVanishFS(base afero.Fs, path string, info os.FileInfo) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onOpen: func(name string) (afero.File, error) {
				if filepath.Clean(name) == filepath.Clean(path) {
					return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
				}
				return base.Open(name)
			},
		},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == filepath.Clean(path) && info != nil {
				return info, true, nil
			}
			if lst, ok := base.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			fi, err := base.Stat(name)
			return fi, false, err
		},
	}
}

// A planned delete whose destination disappears between the lstat probe and
// the open is consumed exactly like an absent path (reverter.go: the Open
// ENOENT leg marks dirsToCheck and continues): the entry never reaches the
// hash-and-remove arm — no removal fires even though the pin WOULD have
// matched the reported bytes — and the now-empty parent directory is pruned
// as with any consumed delete. The prune is the discriminative observable:
// the lstat succeeded, so only this leg could have marked the directory (the
// generic open-error leg beneath it deliberately does not).
func TestCleanupGeneratedFilesFS_PlannedDeleteOpenVanishes(t *testing.T) {
	const dst = "/dst-w161h/lib/W161H-001-tray.jpg"
	newOp := func() *models.BatchFileOperation {
		return &models.BatchFileOperation{
			OperationType:  models.OperationTypeMove,
			GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: dst, SHA256: sha256HexOf([]byte("published"))}}}),
		}
	}

	t.Run("stale probe of a vanished file consumes the entry and prunes the empty parent", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o777))
		require.NoError(t, afero.WriteFile(base, "/probe-template", []byte("x"), 0o666))
		templateInfo, err := base.Stat("/probe-template")
		require.NoError(t, err)
		fs := newOpenVanishFS(base, dst, templateInfo)
		cleanupGeneratedFilesFS(fs, newOp(), "/dst-w161h")
		if _, err := base.Stat(filepath.Dir(dst)); !os.IsNotExist(err) {
			t.Fatalf("the consumed entry's empty parent was pruned: %v", err)
		}
		info, err := base.Stat("/dst-w161h")
		require.NoError(t, err, "the stopAt boundary itself is retained")
		assert.True(t, info.IsDir())
	})

	t.Run("pinned bytes under a failing open are never removed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o777))
		require.NoError(t, afero.WriteFile(base, dst, []byte("published"), 0o666))
		fs := newOpenVanishFS(base, dst, nil)
		cleanupGeneratedFilesFS(fs, newOp(), "/dst-w161h")
		got, err := afero.ReadFile(base, dst)
		require.NoError(t, err)
		assert.Equal(t, "published", string(got),
			"the open-vanish leg consumed the entry before the hash-and-remove arm — a matching pin alone never deletes")
		info, err := base.Stat(filepath.Dir(dst))
		require.NoError(t, err, "the still-occupied parent is never pruned")
		assert.True(t, info.IsDir())
	})
}
