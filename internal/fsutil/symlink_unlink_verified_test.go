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

func TestUnlinkSymlinkVerified_Matrix(t *testing.T) {
	sentinel := errors.New("unlink symlink fault")
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, base afero.Fs, root, target, link string, done *bool) (afero.Fs, string)
		wantIs    error
		wantNotIs error
		wantSub   string
		wantDone  bool
		wantLink  string
		wantVacs  int
	}{
		{name: "removes pinned link", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return base, link
		}},
		{name: "foreign target rewound", setup: func(t *testing.T, base afero.Fs, root, _, _ string, _ *bool) (afero.Fs, string) {
			foreign := filepath.Join(root, "media", "other.mkv")
			writeFileOS(t, foreign, "other", 0o644)
			fl := filepath.Join(root, "library", "foreign.mkv")
			if err := os.Symlink(foreign, fl); err != nil {
				t.Skipf("symlink creation unsupported here: %v", err)
			}
			return base, fl
		}, wantIs: ErrTakeAsideForeign, wantLink: "other.mkv"},
		{name: "no link model retains", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookLstaterFS{hookFS: hookFS{Fs: base}}, link
		}, wantIs: ErrTakeAsideForeign, wantLink: "movie.mkv"},
		{name: "readlink fault rewinds", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookLinkFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base}}, readlink: func(string) (string, error) { return "", sentinel }}, link
		}, wantIs: sentinel, wantNotIs: ErrTakeAsideVanished, wantLink: "movie.mkv"},
		{name: "readlink not exist vanished", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookLinkFS{hookLstaterFS: hookLstaterFS{hookFS: hookFS{Fs: base}}, readlink: func(string) (string, error) { return "", os.ErrNotExist }}, link
		}, wantIs: ErrTakeAsideVanished, wantVacs: 1},
		{name: "terminal remove fault rewinds", setup: func(_ *testing.T, base afero.Fs, _, _, link string, done *bool) (afero.Fs, string) {
			return newVacRemoveFailLinkFS(base, sentinel, done), link
		}, wantIs: sentinel, wantDone: true, wantLink: "movie.mkv"},
		{name: "terminal remove vanish consumes", setup: func(_ *testing.T, base afero.Fs, _, _, link string, done *bool) (afero.Fs, string) {
			return newVacRemoveFailLinkFS(base, os.ErrNotExist, done), link
		}, wantIs: ErrTakeAsideVanished, wantDone: true, wantVacs: 1},
		{name: "terminal stat fault rewinds", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			armed := false
			return &hookLstaterFS{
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
			}, link
		}, wantIs: sentinel, wantLink: "movie.mkv"},
		{name: "vacate vanish consumes", setup: func(_ *testing.T, base afero.Fs, _, _, link string, done *bool) (afero.Fs, string) {
			return &hookFS{Fs: &hookLstaterFS{hookFS: hookFS{Fs: base}}, rename: func(o, n string) error {
				if !*done && filepath.Clean(o) == filepath.Clean(link) {
					*done = true
					if err := base.Remove(o); err != nil && !os.IsNotExist(err) {
						return err
					}
					return &os.PathError{Op: "rename", Path: o, Err: os.ErrNotExist}
				}
				return base.Rename(o, n)
			}}, link
		}, wantIs: ErrTakeAsideVanished, wantDone: true},
		{name: "claim fault refuses", setup: func(t *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			prev := takeAsideVacRandReader
			takeAsideVacRandReader = errReader{err: sentinel}
			t.Cleanup(func() { takeAsideVacRandReader = prev })
			return base, link
		}, wantIs: sentinel, wantLink: "movie.mkv"},
		{name: "claim release fault refuses", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookLstaterFS{hookFS: hookFS{Fs: base}, lstat: func(n string) (os.FileInfo, bool, error) {
				if strings.Contains(n, ".vac.") {
					return nil, true, sentinel
				}
				return base.(afero.Lstater).LstatIfPossible(n)
			}}, link
		}, wantIs: sentinel, wantLink: "movie.mkv", wantVacs: 1},
		{name: "vacate refusal retains", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(string, string) error { return sentinel }}}, link
		}, wantIs: sentinel, wantNotIs: ErrTakeAsideVanished, wantSub: "occupant preserved byte-intact", wantLink: "movie.mkv"},
		{name: "terminal empty after vacate", setup: func(_ *testing.T, base afero.Fs, _, _, link string, _ *bool) (afero.Fs, string) {
			return &hookFS{Fs: base, rename: func(o, n string) error {
				err := base.Rename(o, n)
				if err == nil && filepath.Clean(o) == filepath.Clean(link) {
					_ = base.Remove(n)
				}
				return err
			}}, link
		}, wantIs: ErrTakeAsideVanished},
		{name: "rewind failure joins restore class", setup: func(_ *testing.T, base afero.Fs, root, _, _ string, _ *bool) (afero.Fs, string) {
			name := filepath.Join(root, "library", "regular.mkv")
			writeFileOS(t, name, "foreign regular", 0o644)
			return &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(o, n string) error {
				if filepath.Clean(n) == filepath.Clean(name) {
					return errors.New("rewind vetoed")
				}
				return base.Rename(o, n)
			}}}, name
		}, wantIs: ErrTakeAsideRestoreFailed, wantSub: "rewind vetoed", wantVacs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, target, link := symlinkHarness(t)
			done := false
			fs, name := tc.setup(t, base, root, target, link, &done)
			err := UnlinkSymlinkVerified(fs, name, target)
			if tc.wantIs == nil {
				require.NoError(t, err)
				_, serr := os.Lstat(name)
				assert.True(t, os.IsNotExist(serr))
				assert.FileExists(t, target)
			} else {
				require.ErrorIs(t, err, tc.wantIs)
				if tc.wantNotIs != nil {
					require.NotErrorIs(t, err, tc.wantNotIs)
				}
				if tc.wantSub != "" {
					assert.Contains(t, err.Error(), tc.wantSub)
				}
			}
			if tc.wantDone {
				require.True(t, done)
			}
			if tc.wantLink != "" {
				assert.Equal(t, filepath.Join(root, "media", tc.wantLink), readlinkOS(t, name))
			}
			if tc.name == "rewind failure joins restore class" {
				_, rerr := os.ReadFile(name)
				assert.Error(t, rerr)
			}
			assert.Equal(t, tc.wantVacs, countVacEntries(t, filepath.Dir(name)))
		})
	}

	name := filepath.Join(t.TempDir(), "movie.mkv")
	writeFileOS(t, name, "foreign bytes", 0o644)
	require.ErrorIs(t, UnlinkSymlinkVerified(afero.NewOsFs(), name, filepath.Join(filepath.Dir(name), "elsewhere.mkv")), ErrTakeAsideForeign)
	assert.Equal(t, "foreign bytes", mustReadOS(t, name))
	require.ErrorIs(t, UnlinkSymlinkVerified(afero.NewOsFs(), filepath.Join(t.TempDir(), "absent.mkv"), "whatever-target"), ErrTakeAsideVanished)
}

func TestSymlinkTargetsEqual_AndReadlinkNoFollow(t *testing.T) {
	assert.True(t, symlinkTargetsEqual("/a/b.mkv", "/a/b.mkv") && symlinkTargetsEqual("/a/./b.mkv", "/a/b.mkv"))
	assert.False(t, symlinkTargetsEqual("/a/b.mkv", "/a/c.mkv") || symlinkTargetsEqual("/a/b.mkv", "/A/b.mkv"))
	_, ok, err := ReadlinkNoFollow(afero.NewMemMapFs(), "/x")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestVacateLinkObject_MovesLinkNotTarget(t *testing.T) {
	base, root, target, link := symlinkHarness(t)
	terminal := filepath.Join(root, "library", "terminal.bin")
	require.NoError(t, vacateLinkObjectNoReplace(base, link, terminal))
	_, serr := os.Lstat(link)
	assert.True(t, os.IsNotExist(serr))
	assert.Equal(t, target, readlinkOS(t, terminal))
	info, err := os.Lstat(terminal)
	require.True(t, err == nil && info.Mode()&os.ModeSymlink != 0)
	assert.FileExists(t, target)
}

func TestVacateLinkObject_OccupiedTerminalCollides(t *testing.T) {
	base, root, target, link := symlinkHarness(t)
	terminal := filepath.Join(root, "library", "terminal.bin")
	writeFileOS(t, terminal, "claimed", 0o644)
	require.ErrorIs(t, vacateLinkObjectNoReplace(base, link, terminal), ErrPublishCollision)
	assert.True(t, mustReadOS(t, terminal) == "claimed" && readlinkOS(t, link) == target)
}

func TestVacateLinkObject_AbsentNameNotExist(t *testing.T) {
	root := t.TempDir()
	assert.ErrorIs(t, vacateLinkObjectNoReplace(afero.NewOsFs(), filepath.Join(root, "absent"), filepath.Join(root, "terminal")), os.ErrNotExist)
}
