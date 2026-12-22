package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func w19UVFixture(t *testing.T, dir, content string) (afero.Fs, string, os.FileInfo) {
	t.Helper()
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(dir, 0o755))
	name := dir + "/verified"
	require.NoError(t, afero.WriteFile(base, name, []byte(content), 0o600))
	info, err := base.Stat(name)
	require.NoError(t, err)
	return base, name, info
}

func w19UVInstallFixture(t *testing.T, dir, content string) (afero.Fs, string, *BoundInstallIdentity) {
	t.Helper()
	base, name, info := w19UVFixture(t, dir, content)
	return base, name, NewWeakBoundInstallIdentity(info)
}

func newW19SrcVanishOnVacateFs(base afero.Fs, src string) afero.Fs {
	done := false
	return &hookFS{Fs: base, rename: func(o, n string) error {
		if !done && o == src && strings.Contains(n, ".vac.") {
			done = true
			if err := base.Remove(o); err != nil {
				return err
			}
		}
		return base.Rename(o, n)
	}}
}

func w38TakeFixture(t *testing.T, fs afero.Fs, dir string) (src, scratch string, claim os.FileInfo) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	src = filepath.Join(dir, "poster.jpg")
	require.NoError(t, afero.WriteFile(fs, src, []byte("journal bytes"), 0o644))
	scratch = filepath.Join(dir, "poster.jpg.dlq.takeaside")
	res, err := fs.OpenFile(scratch, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	claim, err = res.Stat()
	require.NoError(t, err)
	require.NoError(t, res.Close())
	return src, scratch, claim
}

func w38SameProve(expect os.FileInfo) func(os.FileInfo) error {
	return func(moved os.FileInfo) error {
		if !asideSameObject(moved, expect) {
			return errors.New("w38 prove refused")
		}
		return nil
	}
}

func w38Read(t *testing.T, fs afero.Fs, p string) []byte {
	t.Helper()
	return mustReadBytes(t, fs, p)
}

func w38Entries(t *testing.T, fs afero.Fs, dir string) []os.FileInfo {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	return entries
}

func w43VacNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	var names []string
	for _, e := range w38Entries(t, fs, dir) {
		if strings.Contains(e.Name(), ".vac.") {
			names = append(names, e.Name())
		}
	}
	return names
}

func vacNameOf(t *testing.T, fs afero.Fs, dir string) string {
	t.Helper()
	names := w43VacNames(t, fs, dir)
	require.Len(t, names, 1)
	return dir + "/" + names[0]
}

func newW38StatFailFs(base afero.Fs, victim string, err error) *hookFS {
	return &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if n == victim {
			return nil, err
		}
		return base.Stat(n)
	}}
}

func newW38RenameFailFs(base afero.Fs, from string, err error) *hookFS {
	return &hookFS{Fs: base, rename: func(o, n string) error {
		if o == from {
			return err
		}
		return base.Rename(o, n)
	}}
}

func newW43PlantAfterVacReleaseFs(base afero.Fs, plant []byte) *hookFS {
	done := false
	return &hookFS{Fs: base, remove: func(n string) error {
		if err := base.Remove(n); err != nil {
			return err
		}
		if !done && strings.Contains(n, ".vac.") {
			done = true
			return afero.WriteFile(base, n, plant, 0o600)
		}
		return nil
	}}
}

func newW43VacReleaseReproofRaceFs(base afero.Fs, plant []byte, removeOnly bool) (*hookFS, *bool) {
	done := false
	return &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		info, err := base.Stat(n)
		if err == nil && !done && strings.Contains(n, ".vac.") {
			done = true
			if rerr := base.Remove(n); rerr != nil {
				return nil, rerr
			}
			if !removeOnly {
				if werr := afero.WriteFile(base, n, plant, 0o600); werr != nil {
					return nil, werr
				}
			}
		}
		return info, err
	}}, &done
}

func newW43FailPostVacateLookupFs(base afero.Fs, err error) (*hookFS, *bool) {
	var armed, done bool
	return &hookFS{
		Fs: base,
		rename: func(o, n string) error {
			rerr := base.Rename(o, n)
			if rerr == nil && strings.Contains(n, ".vac.") {
				armed = true
			}
			return rerr
		},
		stat: func(n string) (os.FileInfo, error) {
			if armed && !done && strings.Contains(n, ".vac.") {
				done = true
				return nil, err
			}
			return base.Stat(n)
		},
	}, &done
}

func newW43FailNthVacStatFs(base afero.Fs, target int, err error) *hookFS {
	calls := 0
	return &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if strings.Contains(n, ".vac.") {
			if calls++; calls == target {
				return nil, err
			}
		}
		return base.Stat(n)
	}}
}

func newW43VacClaimCloseFs(base afero.Fs, plant []byte, removeOnly bool) *hookFS {
	done := false
	return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		f, err := base.OpenFile(n, flag, perm)
		if err != nil || done || flag&os.O_EXCL == 0 || !strings.Contains(n, ".vac.") {
			return f, err
		}
		done = true
		return &hookFile{File: f, close: func() error {
			cerr := f.Close()
			if cerr == nil {
				if rerr := base.Remove(n); rerr != nil {
					return rerr
				}
				if !removeOnly {
					if werr := afero.WriteFile(base, n, plant, 0o600); werr != nil {
						return werr
					}
				}
			}
			return cerr
		}}, nil
	}}
}

func newW43VacClaimOpenFailFs(base afero.Fs, err error, maxClaims int) (*hookFS, *int) {
	claims := 0
	return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") && (maxClaims < 0 || claims < maxClaims) {
			claims++
			return nil, err
		}
		return base.OpenFile(n, flag, perm)
	}}, &claims
}

func newW43VacClaimHandleFailFs(base afero.Fs, statErr, closeErr error, plant []byte) *hookFS {
	done := false
	return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		f, err := base.OpenFile(n, flag, perm)
		if err != nil || done || flag&os.O_EXCL == 0 || !strings.Contains(n, ".vac.") {
			return f, err
		}
		done = true
		return &hookFile{
			File: f,
			stat: func() (os.FileInfo, error) {
				if statErr != nil {
					return nil, statErr
				}
				return f.Stat()
			},
			close: func() error {
				_ = f.Close()
				if closeErr != nil {
					if plant != nil {
						_ = base.Remove(n)
						_ = afero.WriteFile(base, n, plant, 0o600)
					}
					return closeErr
				}
				return nil
			},
		}, nil
	}}
}

func newW44TerminalRemoveFailFs(base afero.Fs, err error, fail int, plantScratchOnFail bool) *hookFS {
	var armed atomic.Value
	fails := 0
	return &hookFS{
		Fs: base,
		rename: func(o, n string) error {
			rerr := base.Rename(o, n)
			if rerr == nil && strings.Contains(n, ".vac.") {
				if info, serr := base.Stat(n); serr == nil && info.Size() > 0 {
					armed.Store(n)
				}
			}
			return rerr
		},
		remove: func(n string) error {
			if n == armed.Load() && (fail < 0 || fails < fail) {
				fails++
				if plantScratchOnFail {
					scratch := n[:strings.Index(n, ".vac.")]
					if werr := afero.WriteFile(base, scratch, []byte("racer on the freed scratch"), 0o600); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.Remove(n)
		},
	}
}

func newW44TerminalRemoveEnoentFs(base afero.Fs) *hookFS {
	var armed atomic.Value
	return &hookFS{
		Fs: base,
		rename: func(o, n string) error {
			rerr := base.Rename(o, n)
			if rerr == nil && strings.Contains(n, ".vac.") {
				if info, serr := base.Stat(n); serr == nil && info.Size() > 0 {
					armed.Store(n)
				}
			}
			return rerr
		},
		remove: func(n string) error {
			if n == armed.Load() {
				if rerr := base.Remove(n); rerr != nil {
					return rerr
				}
				return os.ErrNotExist
			}
			return base.Remove(n)
		},
	}
}

func newW44PlantOnUnlinkVacateRenameFs(base afero.Fs, scratch string, plant, plant2 []byte) *hookFS {
	done := false
	return &hookFS{Fs: base, rename: func(o, n string) error {
		if !done && o == scratch && strings.Contains(n, ".vac.") {
			done = true
			if err := base.Remove(o); err != nil {
				return err
			}
			if err := afero.WriteFile(base, o, plant, 0o600); err != nil {
				return err
			}
			err := base.Rename(o, n)
			if err == nil && plant2 != nil {
				if werr := afero.WriteFile(base, o, plant2, 0o600); werr != nil {
					return werr
				}
			}
			return err
		}
		return base.Rename(o, n)
	}}
}

func newW44VanishVacAfterUnlinkVacateFs(base afero.Fs, scratch string) afero.Fs {
	done := false
	return &hookFS{Fs: base, rename: func(o, n string) error {
		err := base.Rename(o, n)
		if err == nil && !done && o == scratch && strings.Contains(n, ".vac.") {
			done = true
			if rerr := base.Remove(n); rerr != nil {
				return rerr
			}
		}
		return err
	}}
}

func runTakeFixture(t *testing.T, dir string, wrap func(afero.Fs, string, string) afero.Fs) (afero.Fs, string, string, *BoundAside, error) {
	t.Helper()
	base := afero.NewMemMapFs()
	src, scratch, claim := w38TakeFixture(t, base, dir)
	srcInfo, _ := base.Stat(src)
	fs := afero.Fs(base)
	if wrap != nil {
		fs = wrap(base, src, scratch)
	}
	hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
	return base, src, scratch, hold, err
}

func runTakeFixtureProve(t *testing.T, dir string, wrap func(afero.Fs, string, string) afero.Fs, prove func(os.FileInfo) error) (afero.Fs, string, string, *BoundAside, error) {
	t.Helper()
	base := afero.NewMemMapFs()
	src, scratch, claim := w38TakeFixture(t, base, dir)
	hold, err := TakeAside(TakeAsideSpec{FS: wrap(base, src, scratch), Src: src, Scratch: scratch, Claim: claim, Prove: prove})
	return base, src, scratch, hold, err
}

func newBoundAsideHold(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
	t.Helper()
	base, src, scratch, hold, err := runTakeFixture(t, dir, nil)
	require.NoError(t, err)
	return base, src, scratch, hold
}

func TestUnlinkVerifiedInstallW_Cases(t *testing.T) {
	sentinel := errors.New("uvi fault")
	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs, string) afero.Fs
		wantIs    error
		wantNotIs error
		wantSub   string
		wantBody  string
	}{
		{"release foreign retains", func(b afero.Fs, _ string) afero.Fs { return newW43VacClaimCloseFs(b, []byte("foreign swap"), false) }, ErrTakeAsideForeign, nil, "", "verified bytes"},
		{"vacate collision refuses", func(b afero.Fs, _ string) afero.Fs { return newW43PlantAfterVacReleaseFs(b, []byte("racer")) }, ErrPublishCollision, nil, "occupant preserved byte-intact", "verified bytes"},
		{"vacate vanished refuses", newW19SrcVanishOnVacateFs, ErrTakeAsideVanished, nil, "vanished under the bound unlink", ""},
		{"terminal vanished refuses", newW44VanishVacAfterUnlinkVacateFs, ErrTakeAsideVanished, nil, "empty after the vacate", ""},
		{"terminal indeterminate rewinds", func(b afero.Fs, _ string) afero.Fs { fs, _ := newW43FailPostVacateLookupFs(b, sentinel); return fs }, sentinel, ErrTakeAsideRestoreFailed, "", "verified bytes"},
		{"wedged remove reclaimed strands", func(b afero.Fs, _ string) afero.Fs { return newW44TerminalRemoveFailFs(b, sentinel, -1, true) }, sentinel, nil, "", "racer on the freed scratch"},
		{"terminal vanished at remove", func(b afero.Fs, _ string) afero.Fs {
			return &hookFS{Fs: b, remove: func(n string) error {
				if strings.Contains(n, ".vac.") {
					if err := b.Remove(n); err != nil {
						return err
					}
					return os.ErrNotExist
				}
				return b.Remove(n)
			}}
		}, ErrTakeAsideVanished, nil, "vanished under the unlink", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, name, v := w19UVInstallFixture(t, "/uvi-"+strings.ReplaceAll(tc.name, " ", "-"), "verified bytes")
			err := UnlinkVerifiedInstall(tc.wrap(base, name), name, v)
			require.ErrorIs(t, err, tc.wantIs)
			if tc.wantNotIs != nil {
				require.NotErrorIs(t, err, tc.wantNotIs)
			}
			if tc.wantSub != "" {
				require.ErrorContains(t, err, tc.wantSub)
			}
			if tc.name == "wedged remove reclaimed strands" {
				require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
			}
			if tc.wantBody != "" {
				require.Equal(t, tc.wantBody, string(w38Read(t, base, name)))
			}
		})
	}
}

func TestUnlinkVerifiedW19_Cases(t *testing.T) {
	sentinel := errors.New("uv fault")
	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs, string) afero.Fs
		wantIs    error
		wantNotIs error
		wantSub   string
		wantBody  string
	}{
		{"release foreign retains", func(b afero.Fs, _ string) afero.Fs { return newW43VacClaimCloseFs(b, []byte("foreign swap"), false) }, ErrTakeAsideForeign, nil, "no longer names our claimed placeholder", "verified bytes"},
		{"vacate collision refuses", func(b afero.Fs, _ string) afero.Fs { return newW43PlantAfterVacReleaseFs(b, []byte("racer")) }, ErrPublishCollision, nil, "bound-unlink vacate", "verified bytes"},
		{"vacate vanished refuses", newW19SrcVanishOnVacateFs, ErrTakeAsideVanished, nil, "vanished under the bound unlink", ""},
		{"terminal vanished refuses", newW44VanishVacAfterUnlinkVacateFs, ErrTakeAsideVanished, nil, "empty after the vacate", ""},
		{"terminal indeterminate rewinds", func(b afero.Fs, _ string) afero.Fs { fs, _ := newW43FailPostVacateLookupFs(b, sentinel); return fs }, sentinel, ErrTakeAsideRestoreFailed, "", "verified bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, name, v := w19UVFixture(t, "/uv-"+strings.ReplaceAll(tc.name, " ", "-"), "verified bytes")
			err := UnlinkVerified(tc.wrap(base, name), name, v)
			require.ErrorIs(t, err, tc.wantIs)
			if tc.wantNotIs != nil {
				require.NotErrorIs(t, err, tc.wantNotIs)
			}
			if tc.wantSub != "" {
				require.ErrorContains(t, err, tc.wantSub)
			}
			if tc.wantBody != "" {
				require.Equal(t, tc.wantBody, string(w38Read(t, base, name)))
			}
		})
	}
}

func TestBoundInstallIdentity_Accessors(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/i", []byte("v"), 0o600))
	info, err := base.Stat("/i")
	require.NoError(t, err)
	require.Nil(t, newBoundInstallIdentity(nil, 1, 2, true))
	require.Nil(t, NewWeakBoundInstallIdentity(nil))
	weak := NewWeakBoundInstallIdentity(info)
	require.Same(t, info, weak.FileInfo())
	dev, ino, ok := weak.strongIdentity()
	require.False(t, ok)
	require.Zero(t, dev+ino)
	require.Empty(t, weak.LinkTarget())
	require.Equal(t, "/somewhere", NewBoundInstallLinkIdentity(info, "/somewhere").LinkTarget())
	require.Equal(t, "", NewBoundInstallLinkIdentity(info, "").LinkTarget())
	var nilID *BoundInstallIdentity
	require.Empty(t, nilID.LinkTarget())
	require.Nil(t, nilID.FileInfo())
	dev, ino, ok = nilID.strongIdentity()
	require.False(t, ok)
	require.Zero(t, dev+ino)
}

func TestTakeAsideW38_HappyAndBoundUnlink(t *testing.T) {
	for _, tc := range []struct {
		name string
		fs   func() afero.Fs
	}{{"virtual", afero.NewMemMapFs}, {"osfs", afero.NewOsFs}} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := tc.fs(), t.TempDir()
			if tc.name == "virtual" {
				dir = "/out/w38-happy"
			}
			src, scratch, claim := w38TakeFixture(t, fs, dir)
			srcInfo, err := fs.Stat(src)
			require.NoError(t, err)
			hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
			require.NoError(t, err)
			require.Equal(t, scratch, hold.Scratch())
			_, lerr := fs.Stat(src)
			require.ErrorIs(t, lerr, os.ErrNotExist)
			require.Equal(t, "journal bytes", string(w38Read(t, fs, scratch)))
			require.NoError(t, hold.Unlink())
			_, lerr = fs.Stat(scratch)
			require.ErrorIs(t, lerr, os.ErrNotExist)
			require.NoError(t, hold.Unlink())
			require.NoError(t, hold.Restore())
			require.Empty(t, w43VacNames(t, fs, dir))
		})
	}
}

func TestTakeAsideW38_ReservationLegs(t *testing.T) {
	t.Run("indeterminate reservation lookup refuses before the move", func(t *testing.T) {
		sentinel := errors.New("w38 lstat wedged")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w38-resv-indet", func(b afero.Fs, _, sc string) afero.Fs { return newW38StatFailFs(b, sc, sentinel) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Len(t, w38Entries(t, base, "/out/w38-resv-indet"), 2)
		_ = scratch
	})
	t.Run("foreign reservation swap refuses with bytes preserved", func(t *testing.T) {
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w38-resv-swap", func(b afero.Fs, _, sc string) afero.Fs {
			require.NoError(t, b.Remove(sc))
			require.NoError(t, afero.WriteFile(b, sc, []byte("foreign reservation"), 0o644))
			return b
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, "foreign reservation", string(w38Read(t, base, scratch)))
	})
	t.Run("w43: failed move preserves a swapped scratch occupant", func(t *testing.T) {
		moveErr := errors.New("w38 rename wedged")
		base, _, scratch, hold, err := runTakeFixture(t, "/out/w38-move-fail-swap", func(b afero.Fs, s, sc string) afero.Fs {
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if o == s {
					_ = b.Remove(sc)
					return errors.Join(moveErr, afero.WriteFile(b, sc, []byte("foreign-placement"), 0o600))
				}
				return b.Rename(o, n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, moveErr)
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "foreign-placement", string(w38Read(t, base, scratch)))
		require.Len(t, w43VacNames(t, base, "/out/w38-move-fail-swap"), 1)
	})
}

func TestTakeAsideW38_PostMoveLegs(t *testing.T) {
	t.Run("post-move scratch vanished is the vanished sentinel", func(t *testing.T) {
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w38-postmove-vanish", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc {
					if calls++; calls == 3 {
						_ = b.Remove(n)
						return nil, os.ErrNotExist
					}
				}
				return b.Stat(n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideVanished)
		_, lerr := base.Stat(src)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		_, lerr = base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w38-postmove-vanish"))
	})
	t.Run("post-move indeterminate lookup restores the source name", func(t *testing.T) {
		sentinel := errors.New("w38 post-move lstat wedged")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w38-postmove-indet", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc {
					if calls++; calls == 3 {
						return nil, sentinel
					}
				}
				return b.Stat(n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})
	t.Run("prove refusal with a reclaimed source keeps both objects", func(t *testing.T) {
		base, src, scratch, hold, err := runTakeFixtureProve(t, "/out/w38-prove-reclaim", func(b afero.Fs, s, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc {
					if calls++; calls == 3 {
						if err := afero.WriteFile(b, s, []byte("racer at source"), 0o600); err != nil {
							return nil, err
						}
					}
				}
				return b.Stat(n)
			}}
		}, func(os.FileInfo) error { return errors.New("w38 prove refused") })
		require.Nil(t, hold)
		require.ErrorContains(t, err, "w38 prove refused")
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "racer at source", string(w38Read(t, base, src)))
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
	})
}

func TestTakeAsideW38_UnlinkLegs(t *testing.T) {
	t.Run("indeterminate unlink lookup keeps the hold live for compensation", func(t *testing.T) {
		base, src, scratch, hold := newBoundAsideHold(t, "/out/w38-unlink-indet")
		sentinel := errors.New("w38 unlink lstat wedged")
		whold := &BoundAside{fs: newW38StatFailFs(base, scratch, sentinel), src: src, scratch: scratch, held: hold.held, moved: true}
		require.ErrorIs(t, whold.Unlink(), sentinel)
		require.NoError(t, hold.Unlink())
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})
	t.Run("swap under the unlink refuses and preserves", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w38-unlink-swap")
		require.NoError(t, base.Remove(scratch))
		require.NoError(t, afero.WriteFile(base, scratch, []byte("foreign scratch object"), 0o644))
		require.ErrorIs(t, hold.Unlink(), ErrTakeAsideForeign)
		require.Equal(t, "foreign scratch object", string(w38Read(t, base, scratch)))
	})
	t.Run("terminal unlink answering ENOENT after a racer's unlink completes the hold", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w38-unlink-enoent")
		whold := &BoundAside{fs: newW44TerminalRemoveEnoentFs(base), scratch: scratch, held: hold.held, moved: true}
		require.NoError(t, whold.Unlink())
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w38-unlink-enoent"))
	})
}

func TestAsideSameObjectW38_ShapeTable(t *testing.T) {
	tmp := t.TempDir()
	mk := func(name string, data []byte) os.FileInfo {
		p := filepath.Join(tmp, name)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		info, err := os.Lstat(p)
		require.NoError(t, err)
		return info
	}
	expect := mk("expect", []byte("x"))
	require.True(t, asideSameObject(expect, expect))
	require.False(t, asideSameObject(nil, expect))
	require.False(t, asideSameObject(expect, nil))
	mk("other", []byte("x"))
	require.NoError(t, os.Chtimes(filepath.Join(tmp, "other"), expect.ModTime(), expect.ModTime()))
	other, err := os.Lstat(filepath.Join(tmp, "other"))
	require.NoError(t, err)
	if runtime.GOOS == "windows" {
		require.True(t, asideSameObject(other, expect))
	} else {
		require.False(t, asideSameObject(other, expect))
	}
	require.False(t, asideSameObject(mk("bigger", []byte("xyz")), expect))
	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(filepath.Join(tmp, "expect"), link))
	linkInfo, err := os.Lstat(link)
	require.NoError(t, err)
	require.False(t, asideSameObject(linkInfo, expect))
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/m", []byte("mm"), 0o600))
	memInfo, err := base.Stat("/m")
	require.NoError(t, err)
	require.True(t, asideSameObject(memInfo, memInfo))
}

func TestTakeAsideW43_PlantInEveryWindow(t *testing.T) {
	t.Run("verify→vacate plant rides back byte-intact (reverify-mismatch refusal)", func(t *testing.T) {
		plant := []byte("plant between the re-proof and the vacate")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-win1", func(b afero.Fs, _, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					if err := b.Remove(o); err != nil {
						return err
					}
					if err := afero.WriteFile(b, o, plant, 0o600); err != nil {
						return err
					}
				}
				return b.Rename(o, n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, scratch))
		require.Empty(t, w43VacNames(t, base, "/out/w43-win1"))
	})
	t.Run("vacate→publish plant is the typed publish-collision refusal", func(t *testing.T) {
		plant := []byte("plant winning the vacate-to-publish gap")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-win2", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc {
					if calls++; calls == 2 {
						if err := afero.WriteFile(b, n, plant, 0o600); err != nil {
							return nil, err
						}
					}
				}
				return b.Stat(n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrPublishCollision)
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, scratch))
		vacNames := w43VacNames(t, base, "/out/w43-win2")
		require.Len(t, vacNames, 1)
		info, serr := base.Stat("/out/w43-win2/" + vacNames[0])
		require.NoError(t, serr)
		require.Zero(t, info.Size())
	})
	t.Run("publish→cleanup swap is preserved and the take stands", func(t *testing.T) {
		occ := []byte("foreign swap at the vacated name")
		base, _, scratch, hold, err := runTakeFixture(t, "/out/w43-win3", func(b afero.Fs, s, sc string) afero.Fs {
			vac, done := "", false
			return &hookFS{
				Fs: b,
				openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
					if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") {
						vac = n
					}
					return b.OpenFile(n, flag, perm)
				},
				rename: func(o, n string) error {
					err := b.Rename(o, n)
					if err == nil && !done && o == s && n == sc {
						done = true
						if rerr := b.Remove(vac); rerr != nil {
							return rerr
						}
						if werr := afero.WriteFile(b, vac, occ, 0o600); werr != nil {
							return werr
						}
					}
					return err
				},
			}
		})
		require.NoError(t, err)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		vacNames := w43VacNames(t, base, "/out/w43-win3")
		require.Len(t, vacNames, 1)
		require.Equal(t, occ, w38Read(t, base, "/out/w43-win3/"+vacNames[0]))
		require.NoError(t, hold.Unlink())
	})
}

func TestTakeAsideW43_VacateLegs(t *testing.T) {
	t.Run("reservation vanished before the vacate is an indeterminate refusal", func(t *testing.T) {
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-vacvanish", func(b afero.Fs, _, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					if err := b.Remove(o); err != nil {
						return err
					}
				}
				return b.Rename(o, n)
			}}
		})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "vanished before its no-replace vacate")
		require.NotErrorIs(t, err, ErrTakeAsideForeign)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacvanish"))
	})
	t.Run("plant at the vacated name between release and vacate is the typed collision", func(t *testing.T) {
		plant := []byte("plant riding the vacated name")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-vaccoll", func(b afero.Fs, _, _ string) afero.Fs { return newW43PlantAfterVacReleaseFs(b, plant) })
		require.Nil(t, hold)
		require.ErrorContains(t, err, "take-aside vacate of the reservation")
		require.ErrorIs(t, err, ErrPublishCollision)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, vacNameOf(t, base, "/out/w43-vaccoll")))
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist)
	})
	t.Run("post-vacate vanished is the vanished sentinel", func(t *testing.T) {
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-vacgone", func(b afero.Fs, _, sc string) afero.Fs { return newW44VanishVacAfterUnlinkVacateFs(b, sc) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideVanished)
		require.ErrorContains(t, err, "post-vacate re-proof")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacgone"))
	})
	t.Run("post-vacate indeterminate lookup compensates cleanly", func(t *testing.T) {
		sentinel := errors.New("w43 post-vacate lookup wedged")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-vacindet", func(b afero.Fs, _, _ string) afero.Fs {
			fs, _ := newW43FailPostVacateLookupFs(b, sentinel)
			return fs
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacindet"))
	})
}

func TestTakeAsideW43_VacatedClaimLegs(t *testing.T) {
	t.Run("foreign swap at the claim release refuses and preserves", func(t *testing.T) {
		occ := []byte("foreign swap inside the claim-release window")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-claimswap", func(b afero.Fs, _, _ string) afero.Fs { return newW43VacClaimCloseFs(b, occ, false) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "no longer names our claimed placeholder")
		require.Equal(t, occ, w38Read(t, base, vacNameOf(t, base, "/out/w43-claimswap")))
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
	})
	t.Run("claim raced away on its own frees the release — take proceeds", func(t *testing.T) {
		base, _, scratch, hold, err := runTakeFixture(t, "/out/w43-claimvanish", func(b afero.Fs, _, _ string) afero.Fs { return newW43VacClaimCloseFs(b, nil, true) })
		require.NoError(t, err)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.NoError(t, hold.Unlink())
	})
	t.Run("repeated claim collisions exhaust the draw loop", func(t *testing.T) {
		var claims *int
		base, _, scratch, hold, err := runTakeFixture(t, "/out/w43-claimexh", func(b afero.Fs, _, _ string) afero.Fs {
			var fs afero.Fs
			fs, claims = newW43VacClaimOpenFailFs(b, os.ErrExist, -1)
			return fs
		})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "take-aside vacated names exhausted")
		require.EqualValues(t, takeAsideVacClaimTries, *claims)
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist)
	})
	t.Run("claim whose identity cannot be read is retained (wave-r19, F1)", func(t *testing.T) {
		sentinel := errors.New("w43 claim stat wedged")
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		base, _, _, hold, err := runTakeFixture(t, "/out/w43-claimstat", func(b afero.Fs, _, _ string) afero.Fs { return newW43VacClaimHandleFailFs(b, sentinel, nil, nil) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "stat take-aside vacated reservation")
		require.Len(t, w43VacNames(t, base, "/out/w43-claimstat"), 1)
		require.Contains(t, logs.String(), "left in place")
	})
	t.Run("claim whose close fails releases its reservation identity-bound (wave-r19, F1)", func(t *testing.T) {
		sentinel := errors.New("w43 claim close wedged")
		base, _, _, hold, err := runTakeFixture(t, "/out/w43-claimclose", func(b afero.Fs, _, _ string) afero.Fs { return newW43VacClaimHandleFailFs(b, nil, sentinel, nil) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "close take-aside vacated reservation")
		require.Empty(t, w43VacNames(t, base, "/out/w43-claimclose"))
	})
	t.Run("claim vanished between the release proofs completes the release", func(t *testing.T) {
		var done *bool
		base, _, scratch, hold, err := runTakeFixture(t, "/out/w43-relvanish2", func(b afero.Fs, _, _ string) afero.Fs {
			var fs afero.Fs
			fs, done = newW43VacReleaseReproofRaceFs(b, nil, true)
			return fs
		})
		require.NoError(t, err)
		require.True(t, *done)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.Empty(t, w43VacNames(t, base, "/out/w43-relvanish2"))
		require.NoError(t, hold.Unlink())
	})
	t.Run("indeterminate release re-proof refuses before anything relocates", func(t *testing.T) {
		sentinel := errors.New("w43 release re-proof wedged")
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-relreproof", func(b afero.Fs, _, _ string) afero.Fs { return newW43FailNthVacStatFs(b, 2, sentinel) })
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "re-prove the vacated claim")
		require.NotErrorIs(t, err, ErrTakeAsideForeign)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Len(t, w43VacNames(t, base, "/out/w43-relreproof"), 1)
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist)
	})
	t.Run("foreign swap between the release proofs refuses and preserves", func(t *testing.T) {
		occ := []byte("foreign swap inside the release's verify→re-proof window")
		var done *bool
		base, src, scratch, hold, err := runTakeFixture(t, "/out/w43-relswap2", func(b afero.Fs, _, _ string) afero.Fs {
			var fs afero.Fs
			fs, done = newW43VacReleaseReproofRaceFs(b, occ, false)
			return fs
		})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "changed identity between the proof and the unlink")
		require.True(t, *done)
		require.Equal(t, occ, w38Read(t, base, vacNameOf(t, base, "/out/w43-relswap2")))
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
	})
}

func TestClaimTakeAsideVacNameW19_CloseFailureForeignSwapRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/out", 0o755))
	plant, closeErr := []byte("foreign plant swapped onto the vacated claim"), errors.New("w19 claim close wedged")
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	name, info, err := claimTakeAsideVacName(newW43VacClaimHandleFailFs(base, nil, closeErr, plant), "/out/scratch")
	require.ErrorIs(t, err, closeErr)
	require.Empty(t, name)
	require.Nil(t, info)
	require.Contains(t, logs.String(), "close-failure cleanup refused")
	require.Equal(t, plant, w38Read(t, base, vacNameOf(t, base, "/out")))
}

func TestTakeAsideW43_CleanupLegs(t *testing.T) {
	t.Run("vacated name vanished on its own completes the cleanup", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-cleanvanish")
		srcInfo, _ := base.Stat(src)
		vac, calls := "", 0
		fs := &hookFS{
			Fs: base,
			openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") {
					vac = n
				}
				return base.OpenFile(n, flag, perm)
			},
			stat: func(n string) (os.FileInfo, error) {
				if n == scratch {
					if calls++; calls == 3 {
						if err := base.Remove(vac); err != nil {
							return nil, err
						}
					}
				}
				return base.Stat(n)
			},
		}
		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.Empty(t, w43VacNames(t, base, "/out/w43-cleanvanish"))
		require.NoError(t, hold.Unlink())
	})
	t.Run("ride-back landing swapped before the drop is retained", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-dropswap")
		srcInfo, _ := base.Stat(src)
		moveErr, plant := errors.New("w43 publish wedged"), []byte("foreign swap of the restored reservation")
		fs := &hookFS{Fs: base, rename: func(o, n string) error {
			if o == src && n == scratch {
				return moveErr
			}
			if strings.Contains(o, ".vac.") && n == scratch {
				err := base.Rename(o, n)
				if err == nil {
					if rerr := base.Remove(n); rerr != nil {
						return rerr
					}
					if werr := afero.WriteFile(base, n, plant, 0o600); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.Rename(o, n)
		}}
		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, moveErr)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, scratch))
		require.Empty(t, w43VacNames(t, base, "/out/w43-dropswap"))
	})
}

func TestTakeAsideW44_UnlinkPlantInSecondRenameWindow(t *testing.T) {
	t.Run("plant in the bind→vacate window rides back preserved", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-plantvac")
		plant := []byte("plant swapped onto the scratch inside the second rename window")
		whold := &BoundAside{fs: newW44PlantOnUnlinkVacateRenameFs(base, scratch, plant, nil), scratch: scratch, held: hold.held, moved: true}
		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, plant, w38Read(t, base, scratch))
		require.Empty(t, w43VacNames(t, base, "/out/w44-plantvac"))
		require.ErrorIs(t, whold.Unlink(), ErrTakeAsideForeign)
		require.Equal(t, plant, w38Read(t, base, scratch))
	})
	t.Run("ride-back collision strands the plant recoverable at the terminal name", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-plantcoll")
		plant, plant2 := []byte("plant the vacate moved"), []byte("racer reclaiming the freed scratch")
		whold := &BoundAside{fs: newW44PlantOnUnlinkVacateRenameFs(base, scratch, plant, plant2), scratch: scratch, held: hold.held, moved: true}
		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, plant2, w38Read(t, base, scratch))
		require.Equal(t, plant, w38Read(t, base, vacNameOf(t, base, "/out/w44-plantcoll")))
		require.NoError(t, whold.Unlink())
	})
}

func TestTakeAsideW44_UnlinkTerminalLegs(t *testing.T) {
	t.Run("vacated object vanishing before the re-bind completed the hold", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-vacvanish")
		whold := &BoundAside{fs: newW44VanishVacAfterUnlinkVacateFs(base, scratch), scratch: scratch, held: hold.held, moved: true}
		require.NoError(t, whold.Unlink())
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w44-vacvanish"))
	})
	t.Run("indeterminate terminal lookup rewinds onto the scratch", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-vacindet")
		sentinel := errors.New("w44 terminal lstat wedged")
		fs, done := newW43FailPostVacateLookupFs(base, sentinel)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}
		err := whold.Unlink()
		require.ErrorIs(t, err, sentinel)
		require.True(t, *done)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.NoError(t, whold.Unlink())
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})
}

func TestTakeAsideW44_UnlinkVacatePublishLegs(t *testing.T) {
	t.Run("hard vacate failure relocates nothing", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-vachard")
		sentinel := errors.New("w44 vacate rename wedged")
		whold := &BoundAside{fs: newW38RenameFailFs(base, scratch, sentinel), scratch: scratch, held: hold.held, moved: true}
		require.ErrorIs(t, whold.Unlink(), sentinel)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.Empty(t, w43VacNames(t, base, "/out/w44-vachard"))
	})
	t.Run("publish-completed vacate retains both names — never an unverified delete", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-vaccompleted")
		done := false
		fs := &hookFS{Fs: base, rename: func(o, n string) error {
			if !done && o == scratch && strings.Contains(n, ".vac.") {
				done = true
				if err := base.Rename(o, n); err != nil {
					return err
				}
				return fmt.Errorf("no-replace publish %s -> %s: %w", o, n, ErrPublishCompleted)
			}
			return base.Rename(o, n)
		}}
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}
		err := whold.Unlink()
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.ErrorContains(t, err, "every occupant preserved byte-intact")
		vacName := vacNameOf(t, base, "/out/w44-vaccompleted")
		require.Equal(t, "journal bytes", string(w38Read(t, base, vacName)))
		require.NoError(t, base.Remove(vacName))
		require.NoError(t, whold.Unlink())
	})
	t.Run("foreign swap at the terminal claim release refuses and preserves", func(t *testing.T) {
		base, _, scratch, hold := newBoundAsideHold(t, "/out/w44-relswap")
		occ := []byte("foreign swap inside the terminal claim-release window")
		whold := &BoundAside{fs: newW43VacClaimCloseFs(base, occ, false), scratch: scratch, held: hold.held, moved: true}
		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "no longer names our claimed placeholder")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.Equal(t, occ, w38Read(t, base, vacNameOf(t, base, "/out/w44-relswap")))
	})
}
