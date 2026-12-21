package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stagingIdentity's defensive legs: a nil handle or a Stat failure yield nil
// (UnlinkVerified then never binds; the keep-both postcondition holds).
func TestStagingIdentity_DefensiveLegs(t *testing.T) {
	assert.Nil(t, stagingIdentity(nil))

	fh := newStatFailFile(nil)
	assert.Nil(t, stagingIdentity(fh))
}

func newStatFailFile(base afero.File) *hookFile {
	return &hookFile{
		File: base,
		stat: func() (os.FileInfo, error) { return nil, errors.New("simulated stat failure") },
	}
}

func TestDiscardBound_NilIdentityKeepsBoth(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", nil, fsutil_cropErr("boom"))
	content, err := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
	require.NoError(t, err)
	assert.Equal(t, "staged", string(content))
}

func TestDiscardBound_VacateSwapPreservesSubstitution(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean("/out/a.mp4.nrstg.9") {
				_ = base.Remove(oldname)
				_ = afero.WriteFile(base, oldname, []byte("substitute"), 0o644)
			}
			return base.Rename(oldname, newname)
		},
	}
	require.NoError(t, base.MkdirAll("/out", 0777))
	require.NoError(t, afero.WriteFile(base, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
	info, err := fs.Stat("/out/a.mp4.nrstg.9")
	require.NoError(t, err)

	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("publish failed"))

	content, rerr := afero.ReadFile(base, "/out/a.mp4.nrstg.9")
	require.NoError(t, rerr)
	assert.Equal(t, "substitute", string(content))
	entries, derr := afero.ReadDir(base, "/out")
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".vac.", "no vac residue left")
	}
}

// The three keep-both aborts of the vacate-discard: claim cannot reserve a vac
// name (entropy fail), the vac release refuses (its Remove fails), or the vacate
// rename itself errors — every failure leaves the staged object untouched.
func TestDiscardBound_AbortLegsKeepStaged(t *testing.T) {
	t.Run("claim-fail", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)

		prev := takeAsideVacRandReader
		takeAsideVacRandReader = failingReaderR4{}
		t.Cleanup(func() { takeAsideVacRandReader = prev })

		discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("pub failed"))
		content, _ := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
		assert.Equal(t, "staged", string(content))
	})

	t.Run("release-refuses-remove-vac-fails", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)

		// Releasing the vacated claim calls fs.Remove(claimName) — refuse it.
		wrapped := &hookFS{
			Fs: fs,
			remove: func(name string) error {
				if strings.Contains(name, ".vac.") {
					return errors.New("simulated release refusal")
				}
				return fs.Remove(name)
			},
		}
		discardStagedAfterFailedPublish(wrapped, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("pub failed"))
		content, _ := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
		assert.Equal(t, "staged", string(content))
	})

	t.Run("rename-vacate-fail", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)

		notRenamed := &hookFS{
			Fs: fs,
			rename: func(oldname, newname string) error {
				if strings.HasPrefix(oldname, "/out/a.mp4.nrstg.9") {
					return errors.New("simulated rename refusal")
				}
				return fs.Rename(oldname, newname)
			},
		}
		discardStagedAfterFailedPublish(notRenamed, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("pub failed"))
		content, _ := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
		assert.Equal(t, "staged", string(content))
	})
}

type failingReaderR4 struct{}

func (f failingReaderR4) Read(p []byte) (int, error) { return 0, errors.New("rand reader disabled") }
