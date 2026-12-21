package history

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func newVacClaimHookFS(base afero.Fs, target string, hook func()) (*hookFS, *bool) {
	done := false
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if !done && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 && strings.HasPrefix(name, target+".vac.") {
				done = true
				hook()
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &done
}

func newVacateVanishFS(base afero.Fs, target string) (*hookFS, *bool) {
	done := false
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if !done && filepath.Clean(oldname) == filepath.Clean(target) {
				done = true
				if rmErr := base.Remove(oldname); rmErr != nil && !os.IsNotExist(rmErr) {
					return rmErr
				}
				return &os.PathError{Op: "rename", Path: oldname, Err: os.ErrNotExist}
			}
			return base.Rename(oldname, newname)
		},
	}, &done
}

func plannedDeleteOp(t *testing.T, path, content string) *models.BatchFileOperation {
	t.Helper()
	return &models.BatchFileOperation{
		OperationType:  models.OperationTypeMove,
		GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PlannedDeletes: []models.DeleteEntry{{Path: path, SHA256: sha256HexOf([]byte(content))}}}),
	}
}

// codex P1 (PRRT_kwDORn9KaM6m6WAj): a swap landing around the pinned hash
// window must NOT delete the new occupant. The contract splits by what each
// platform can observe: the pinned digest refuses foreign bytes planted
// BEFORE the hash on every platform, and a plant swap INSIDE the hash→unlink
// window rides the no-replace vacate onto the terminal, fails the identity
// rebind against the hashed handle's identity, and is rewound onto the freed
// name byte-intact — where the terminal "identity rebind" is dev/inode on
// POSIX OsFs but size+mtime only on memfs and on Windows OsFs (fsutil's
// bound identity exposes no kernel identity there by construction, so a
// same-size, same-mtime, same-bytes swap is definitionally unobservable).
// The legs below pin each half on exactly the platforms that can prove it:
// the hash leg and the size/mtime legs are the whole Windows OsFs contract
// and run everywhere; the dev/inode leg is POSIX-shaped and skips where the
// filesystem exposes no kernel identity.
func TestCleanupGeneratedFilesFS_PlannedDeleteVerifyUnlinkSwapRetainsForeign(t *testing.T) {
	const target = "/dst-w161f/lib/w161f-ours.nfo"
	const aside = "/dst-w161f/lib/w161f-aside.bin"
	plant := []byte("a foreign occupant swapped onto the pinned name")

	t.Run("memfs swap (size/window leg)", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
		require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
		fs, done := newVacClaimHookFS(base, target, func() {
			require.NoError(t, base.Rename(target, aside))
			require.NoError(t, afero.WriteFile(base, target, plant, 0o666))
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161f")
		require.True(t, *done, "the swap actually fired inside the hash→unlink window")

		got, err := afero.ReadFile(base, target)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.Equal(t, string(plant), string(got), "foreign bytes survive byte-intact after the rewind")
		kept, err := afero.ReadFile(base, aside)
		require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
		assert.Equal(t, "ours", string(kept), "the hashed object was never the removal target")
		entries, readErr := afero.ReadDir(base, filepath.Dir(target))
		require.NoError(t, readErr)
		for _, e := range entries {
			assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
		}
	})

	t.Run("osfs hash leg: pre-window foreign bytes refused before any claim (all platforms)", func(t *testing.T) {
		base := afero.NewOsFs()
		root := t.TempDir()
		targetOS := filepath.Join(root, "lib", "w161h-ours.nfo")
		require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
		require.NoError(t, afero.WriteFile(base, targetOS, plant, 0o666))
		fs, done := newVacClaimHookFS(base, targetOS, func() {
			t.Error("the digest must refuse before the verified unlink claims a terminal")
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
		assert.False(t, *done, "the pinned digest never matched the foreign occupant — no claim ran")

		got, err := afero.ReadFile(base, targetOS)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.Equal(t, string(plant), string(got), "foreign bytes survive byte-intact")
		entries, readErr := afero.ReadDir(base, filepath.Dir(targetOS))
		require.NoError(t, readErr)
		for _, e := range entries {
			assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
		}
	})

	t.Run("osfs size/mtime legs pin the in-window swap (all platforms)", func(t *testing.T) {
		for _, arm := range []struct {
			name       string
			plantBytes []byte
			shiftMtime bool
		}{
			{name: "different size", plantBytes: plant},
			{name: "same size, shifted mtime", plantBytes: []byte("OURS"), shiftMtime: true},
		} {
			t.Run(arm.name, func(t *testing.T) {
				base := afero.NewOsFs()
				root := t.TempDir()
				targetOS := filepath.Join(root, "lib", "w161m-ours.nfo")
				asideOS := filepath.Join(root, "lib", "w161m-aside.bin")
				require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
				require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
				admitted, statErr := base.Stat(targetOS)
				require.NoError(t, statErr)

				fs, done := newVacClaimHookFS(base, targetOS, func() {
					require.NoError(t, base.Rename(targetOS, asideOS))
					require.NoError(t, afero.WriteFile(base, targetOS, arm.plantBytes, 0o666))
					if arm.shiftMtime {
						shifted := admitted.ModTime().Add(2 * time.Hour)
						require.NoError(t, base.Chtimes(targetOS, shifted, shifted))
					}
					plantInfo, err := base.Stat(targetOS)
					require.NoError(t, err)
					if arm.shiftMtime {
						require.Equal(t, admitted.Size(), plantInfo.Size(), "the fixture keeps the admitted size — only the mtime leg can observe the swap")
						require.False(t, admitted.ModTime().Equal(plantInfo.ModTime()), "the fixture shifts the mtime")
					} else {
						require.NotEqual(t, admitted.Size(), plantInfo.Size(), "the fixture changes the size — the size leg observes the swap even where no dev/inode exists")
					}
				})
				cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
				require.True(t, *done, "the swap actually fired inside the hash→unlink window")

				got, err := afero.ReadFile(base, targetOS)
				require.NoError(t, err, "the foreign occupant is retained, never unlinked")
				assert.Equal(t, string(arm.plantBytes), string(got), "foreign bytes survive byte-intact after the terminal rewind")
				kept, err := afero.ReadFile(base, asideOS)
				require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
				assert.Equal(t, "ours", string(kept), "the hashed object was never the removal target")
				entries, readErr := afero.ReadDir(base, filepath.Dir(targetOS))
				require.NoError(t, readErr)
				for _, e := range entries {
					assert.NotContains(t, e.Name(), ".vac.", "no bound-unlink terminal litter remains")
				}
			})
		}
	})

	t.Run("osfs dev/ino leg pins the swap even at identical size and mtime (POSIX)", func(t *testing.T) {
		base := afero.NewOsFs()
		root := t.TempDir()
		targetOS := filepath.Join(root, "lib", "w161f-ours.nfo")
		asideOS := filepath.Join(root, "lib", "w161f-aside.bin")
		require.NoError(t, base.MkdirAll(filepath.Dir(targetOS), 0o777))
		require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
		admitted, statErr := base.Stat(targetOS)
		require.NoError(t, statErr)
		if _, _, ok := restoreSourceIdentity(admitted); !ok {
			t.Skip("platform exposes no dev/inode identity: a same-size, same-mtime, same-bytes swap is indistinguishable from the admitted object there — the size/mtime legs carry that platform's coverage")
		}

		var plantInfo os.FileInfo
		fs, done := newVacClaimHookFS(base, targetOS, func() {
			require.NoError(t, base.Rename(targetOS, asideOS))
			require.NoError(t, afero.WriteFile(base, targetOS, []byte("ours"), 0o666))
			require.NoError(t, base.Chtimes(targetOS, admitted.ModTime(), admitted.ModTime()))
			var err error
			plantInfo, err = base.Stat(targetOS)
			require.NoError(t, err)
			require.False(t, os.SameFile(admitted, plantInfo), "the swap fixture must name a different inode")
		})
		cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, targetOS, "ours"), root)
		require.True(t, *done, "the swap actually fired inside the hash→unlink window")

		cur, err := base.Stat(targetOS)
		require.NoError(t, err, "the foreign occupant is retained, never unlinked")
		assert.True(t, os.SameFile(plantInfo, cur), "the name still names the foreign inode — the hashed inode was never unlinked")
		survivor, err := base.Stat(asideOS)
		require.NoError(t, err, "the pinned bytes survive under the swapped-aside name")
		assert.True(t, os.SameFile(admitted, survivor), "the hashed inode was never removed")
	})
}

// A pinned destination consumed by a racer between the hash and the verified
// unlink is the consumed outcome: the vacate answers ENOENT, the entry is
// final, and the empty parent prunes exactly like a successful removal.
func TestCleanupGeneratedFilesFS_PlannedDeleteUnlinkVanishConsumes(t *testing.T) {
	const target = "/dst-w161v/lib/w161v-ours.nfo"
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
	require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
	fs, done := newVacateVanishFS(base, target)
	cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161v")
	require.True(t, *done, "the vanish actually fired at the vacate")

	if _, err := base.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the vanished entry stays gone: %v", err)
	}
	if _, err := base.Stat(filepath.Dir(target)); !os.IsNotExist(err) {
		t.Fatalf("the consumed entry's empty parent was pruned: %v", err)
	}
	info, err := base.Stat("/dst-w161v")
	require.NoError(t, err, "the stopAt boundary itself is retained")
	assert.True(t, info.IsDir())
}

// A pinned identity that cannot be captured from the open handle leaves the
// removal with nothing to bind to: the entry retains even when its bytes
// match the pin.
func TestCleanupGeneratedFilesFS_PlannedDeletePinnedStatFaultRetains(t *testing.T) {
	const target = "/dst-w161s/w161s-ours.nfo"
	sentinel := errors.New("pinned stat wedged")
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(filepath.Dir(target), 0o777))
	require.NoError(t, afero.WriteFile(base, target, []byte("ours"), 0o666))
	fs := &hookFS{Fs: base, onOpen: func(name string) (afero.File, error) {
		fh, err := base.Open(name)
		if err != nil {
			return nil, err
		}
		if filepath.Clean(name) == filepath.Clean(target) {
			return &hookFile{File: fh, onStat: func() (os.FileInfo, error) { return nil, sentinel }}, nil
		}
		return fh, nil
	}}
	cleanupGeneratedFilesFS(fs, plannedDeleteOp(t, target, "ours"), "/dst-w161s")
	got, err := afero.ReadFile(base, target)
	require.NoError(t, err, "an unprovable identity retains the entry — never a blind pathname remove")
	assert.Equal(t, "ours", string(got))
}
