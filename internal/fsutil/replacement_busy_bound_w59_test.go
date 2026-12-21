package fsutil

// POSTER-WRITE-HARDENING wave-59 (codex P2, PR#215 finding F1) — the
// verify→Remove pathname window in releaseClaimedBusyObject is closed by
// delegating to the wave-44 bound-unlink construction (BoundAside.Unlink):
// the verified object vacates onto a fresh claimed terminal name NO-REPLACE,
// is re-bound to the observed identity there, and only the terminal name is
// unlinked. A foreign swap landing inside the verify→unlink window is caught
// at the terminal re-bind and refused typed (ErrTakeAsideForeign), the
// occupant rewound onto the claimed name byte-intact — never deleted by a
// pathname Remove. This test replays that swap on the REAL OsFs (dev/inode
// identity distinguishes the plant from the verified object) through the
// vacate rename, the one syscall a path-based verify→Remove pair could never
// bind.

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func newW59TerminalRemoveFailFs(base afero.Fs, err error, fail int) (*hookFS, *int) {
	var armed atomic.Value
	var fails int
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, ".vac.") {
				armed.Store(newname)
			}
			return rerr
		},
		remove: func(name string) error {
			if name == armed.Load() && (fail < 0 || fails < fail) {
				fails++
				return err
			}
			return base.Remove(name)
		},
	}, &fails
}

// A swap in the verify→unlink window is refused typed and the foreign plant
// keeps its bytes byte-intact at the claimed name — pre-wave-59 the pathname
// Remove deleted it.
func TestReleaseClaimedBusyObjectW59_SwapInVerifyUnlinkWindowPreserved(t *testing.T) {
	base := afero.NewOsFs()
	dir := t.TempDir()
	path := filepath.Join(dir, "claimed")
	require.NoError(t, afero.WriteFile(base, path, []byte("genuine claimed bytes"), 0o600))
	info, err := base.Stat(path)
	require.NoError(t, err)

	plant := []byte("foreign-plant-bytes")
	var done bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && oldname == path && strings.Contains(newname, ".vac.") {
				done = true
				foreign := path + ".foreign"
				if err := afero.WriteFile(base, foreign, plant, 0o600); err != nil {
					return err
				}
				if err := base.Rename(foreign, oldname); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}

	err = releaseClaimedBusyObject(fs, path, info)
	require.ErrorIs(t, err, ErrTakeAsideForeign,
		"a swap in the verify→unlink window is refused, never deleted")
	require.True(t, done, "the vacate-rename wedge must have fired")
	got, rerr := afero.ReadFile(base, path)
	require.NoError(t, rerr)
	require.Equal(t, plant, got,
		"the foreign plant keeps its bytes byte-intact at the claimed name — the wave-59 bound unlink never deleted it")
}
