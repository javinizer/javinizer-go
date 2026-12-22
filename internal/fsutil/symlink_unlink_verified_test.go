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

func symlinkHarness(t *testing.T) (afero.Fs, string, string, string) {
	t.Helper()
	root := t.TempDir()
	target, link := filepath.Join(root, "media", "movie.mkv"), filepath.Join(root, "library", "movie.mkv")
	writeFileOS(t, target, "video payload", 0o644)
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unsupported here: %v", err)
	}
	return afero.NewOsFs(), root, target, link
}

func readlinkOS(t *testing.T, link string) string {
	t.Helper()
	target, err := os.Readlink(link)
	require.NoError(t, err)
	return target
}

func countVacEntries(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	n := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), ".vac.") {
			n++
		}
	}
	return n
}

func TestUnlinkSymlinkVerified_RemovesThePinnedLink(t *testing.T) {
	base, root, target, link := symlinkHarness(t)
	require.NoError(t, UnlinkSymlinkVerified(base, link, target))
	_, serr := os.Lstat(link)
	assert.True(t, os.IsNotExist(serr))
	assert.FileExists(t, target)
	assert.Zero(t, countVacEntries(t, filepath.Join(root, "library")))
}

func TestUnlinkSymlinkVerified_ForeignPayloadRewoundByteIntact(t *testing.T) {
	base, root, target, _ := symlinkHarness(t)
	foreign := filepath.Join(root, "media", "other.mkv")
	writeFileOS(t, foreign, "other", 0o644)
	foreignLink := filepath.Join(root, "library", "foreign.mkv")
	if err := os.Symlink(foreign, foreignLink); err != nil {
		t.Skipf("symlink creation unsupported here: %v", err)
	}
	require.ErrorIs(t, UnlinkSymlinkVerified(base, foreignLink, target), ErrTakeAsideForeign)
	assert.Equal(t, foreign, readlinkOS(t, foreignLink))
	assert.Zero(t, countVacEntries(t, filepath.Join(root, "library")))
}

func TestUnlinkSymlinkVerified_RegularOccupantRewoundByteIntact(t *testing.T) {
	name := filepath.Join(t.TempDir(), "movie.mkv")
	writeFileOS(t, name, "foreign bytes", 0o644)
	require.ErrorIs(t, UnlinkSymlinkVerified(afero.NewOsFs(), name, filepath.Join(filepath.Dir(name), "elsewhere.mkv")), ErrTakeAsideForeign)
	assert.Equal(t, "foreign bytes", mustReadOS(t, name))
}

func TestUnlinkSymlinkVerified_AbsentNameClassifiesVanished(t *testing.T) {
	require.ErrorIs(t, UnlinkSymlinkVerified(afero.NewOsFs(), filepath.Join(t.TempDir(), "absent.mkv"), "whatever-target"), ErrTakeAsideVanished)
}

func TestUnlinkSymlinkVerified_NoLinkModelRetains(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	require.ErrorIs(t, UnlinkSymlinkVerified(&hookLstaterFS{hookFS: hookFS{Fs: base}}, link, target), ErrTakeAsideForeign)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestUnlinkSymlinkVerified_ReadlinkFaultRewinds(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel := errors.New("readlink wedged")
	fs := &hookLinkFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base}}, readlink: func(string) (string, error) { return "", sentinel }}
	err := UnlinkSymlinkVerified(fs, link, target)
	require.ErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrTakeAsideVanished)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestUnlinkSymlinkVerified_ReadlinkNotExistClassifiesVanished(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	fs := &hookLinkFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base}}, readlink: func(string) (string, error) { return "", os.ErrNotExist }}
	require.ErrorIs(t, UnlinkSymlinkVerified(fs, link, target), ErrTakeAsideVanished)
}

func newVacRemoveFailLinkFS(base afero.Fs, err error, done *bool) *hookLinkFS {
	return &hookLinkFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base, remove: func(n string) error {
		if strings.Contains(n, ".vac.") {
			if info, _, lerr := base.(afero.Lstater).LstatIfPossible(n); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
				*done = true
				return err
			}
		}
		return base.Remove(n)
	}}}}
}

func TestUnlinkSymlinkVerified_TerminalRemoveFaultRewinds(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel, done := errors.New("remove wedged"), false
	require.ErrorIs(t, UnlinkSymlinkVerified(newVacRemoveFailLinkFS(base, sentinel, &done), link, target), sentinel)
	require.True(t, done)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestUnlinkSymlinkVerified_TerminalRemoveVanishConsumes(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	done := false
	require.ErrorIs(t, UnlinkSymlinkVerified(newVacRemoveFailLinkFS(base, os.ErrNotExist, &done), link, target), ErrTakeAsideVanished)
	require.True(t, done)
}

func TestUnlinkSymlinkVerified_TerminalStatFaultRewinds(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel, armed := errors.New("lstat wedged"), false
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base, rename: func(o, n string) error {
			if filepath.Clean(o) == filepath.Clean(link) {
				armed = true
			}
			return base.Rename(o, n)
		}},
		lstat: func(n string) (os.FileInfo, bool, error) {
			if armed && strings.Contains(n, ".vac.") {
				return nil, true, sentinel
			}
			return base.(afero.Lstater).LstatIfPossible(n)
		},
	}
	require.ErrorIs(t, UnlinkSymlinkVerified(fs, link, target), sentinel)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestUnlinkSymlinkVerified_VacateVanishConsumes(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	done := false
	fs := &hookFS{Fs: &hookLstaterFS{hookFS: hookFS{Fs: base}}, rename: func(o, n string) error {
		if !done && filepath.Clean(o) == filepath.Clean(link) {
			done = true
			if err := base.Remove(o); err != nil && !os.IsNotExist(err) {
				return err
			}
			return &os.PathError{Op: "rename", Path: o, Err: os.ErrNotExist}
		}
		return base.Rename(o, n)
	}}
	require.ErrorIs(t, UnlinkSymlinkVerified(fs, link, target), ErrTakeAsideVanished)
	require.True(t, done)
}

func TestUnlinkSymlinkVerified_ClaimFaultRefuses(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel := errors.New("claim wedged")
	prev := takeAsideVacRandReader
	takeAsideVacRandReader = errReader{err: sentinel}
	t.Cleanup(func() { takeAsideVacRandReader = prev })
	require.ErrorIs(t, UnlinkSymlinkVerified(base, link, target), sentinel)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestSymlinkTargetsEqual_Contract(t *testing.T) {
	assert.True(t, symlinkTargetsEqual("/a/b.mkv", "/a/b.mkv"))
	assert.True(t, symlinkTargetsEqual("/a/./b.mkv", "/a/b.mkv"))
	assert.False(t, symlinkTargetsEqual("/a/b.mkv", "/a/c.mkv"))
	assert.False(t, symlinkTargetsEqual("/a/b.mkv", "/A/b.mkv"))
}

func TestReadlinkNoFollow(t *testing.T) {
	t.Run("no link model", func(t *testing.T) {
		_, ok, err := ReadlinkNoFollow(afero.NewMemMapFs(), "/x")
		require.NoError(t, err)
		assert.False(t, ok)
	})
}

func TestVacateLinkObject_MovesLinkNotTarget(t *testing.T) {
	base, root, target, link := symlinkHarness(t)
	terminal := filepath.Join(root, "library", "terminal.bin")
	require.NoError(t, vacateLinkObjectNoReplace(base, link, terminal))
	_, serr := os.Lstat(link)
	assert.True(t, os.IsNotExist(serr))
	assert.Equal(t, target, readlinkOS(t, terminal))
	info, err := os.Lstat(terminal)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
	assert.FileExists(t, target)
}

func TestVacateLinkObject_OccupiedTerminalCollides(t *testing.T) {
	base, root, target, link := symlinkHarness(t)
	terminal := filepath.Join(root, "library", "terminal.bin")
	writeFileOS(t, terminal, "claimed", 0o644)
	require.ErrorIs(t, vacateLinkObjectNoReplace(base, link, terminal), ErrPublishCollision)
	assert.Equal(t, "claimed", mustReadOS(t, terminal))
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestVacateLinkObject_AbsentNameNotExist(t *testing.T) {
	root := t.TempDir()
	assert.ErrorIs(t, vacateLinkObjectNoReplace(afero.NewOsFs(), filepath.Join(root, "absent"), filepath.Join(root, "terminal")), os.ErrNotExist)
}

func TestUnlinkSymlinkVerified_ClaimReleaseFaultRefuses(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel := errors.New("claim rebind indeterminate")
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
		if strings.Contains(n, ".vac.") {
			return nil, true, sentinel
		}
		return base.(afero.Lstater).LstatIfPossible(n)
	}}
	require.ErrorIs(t, UnlinkSymlinkVerified(fs, link, target), sentinel)
	assert.Equal(t, target, readlinkOS(t, link))
	assert.Equal(t, 1, countVacEntries(t, filepath.Dir(link)))
}

func TestUnlinkSymlinkVerified_RewindFailureJoinsRestoreClass(t *testing.T) {
	base, root, target, _ := symlinkHarness(t)
	name := filepath.Join(root, "library", "regular.mkv")
	writeFileOS(t, name, "foreign regular", 0o644)
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(o, n string) error {
		if filepath.Clean(n) == filepath.Clean(name) {
			return errors.New("rewind vetoed")
		}
		return base.Rename(o, n)
	}}}
	err := UnlinkSymlinkVerified(fs, name, target)
	require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
	assert.Contains(t, err.Error(), "rewind vetoed")
	assert.Equal(t, 1, countVacEntries(t, filepath.Dir(name)))
	_, rerr := os.ReadFile(name)
	assert.Error(t, rerr)
}

func TestUnlinkSymlinkVerified_VacateRefusalRetains(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	sentinel := errors.New("vacate wedged")
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(string, string) error { return sentinel }}}
	err := UnlinkSymlinkVerified(fs, link, target)
	require.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "occupant preserved byte-intact")
	require.NotErrorIs(t, err, ErrTakeAsideVanished)
	assert.Equal(t, target, readlinkOS(t, link))
}

func TestUnlinkSymlinkVerified_TerminalEmptyAfterVacateConsumes(t *testing.T) {
	base, _, target, link := symlinkHarness(t)
	fs := &hookFS{Fs: base, rename: func(o, n string) error {
		err := base.Rename(o, n)
		if err == nil && filepath.Clean(o) == filepath.Clean(link) {
			_ = base.Remove(n)
		}
		return err
	}}
	require.ErrorIs(t, UnlinkSymlinkVerified(fs, link, target), ErrTakeAsideVanished)
}
