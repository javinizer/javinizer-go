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

func takeUVFixture(t *testing.T, dir, content string) (afero.Fs, string, os.FileInfo) {
	t.Helper()
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(dir, 0o755))
	name := dir + "/verified"
	require.NoError(t, afero.WriteFile(base, name, []byte(content), 0o600))
	info, err := base.Stat(name)
	require.NoError(t, err)
	return base, name, info
}

func takeFixture(t *testing.T, fs afero.Fs, dir string) (src, scratch string, claim os.FileInfo) {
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

func takeSameProve(expect os.FileInfo) func(os.FileInfo) error {
	return func(moved os.FileInfo) error {
		if !asideSameObject(moved, expect) {
			return errors.New("take prove refused")
		}
		return nil
	}
}

func takeVacNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".vac.") {
			names = append(names, e.Name())
		}
	}
	return names
}

func vacNameOf(t *testing.T, fs afero.Fs, dir string) string {
	t.Helper()
	names := takeVacNames(t, fs, dir)
	require.Len(t, names, 1)
	return dir + "/" + names[0]
}

func newTakeStatFailFs(base afero.Fs, victim string, err error) *hookFS {
	return &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if n == victim {
			return nil, err
		}
		return base.Stat(n)
	}}
}

func newTakePlantAfterVacReleaseFs(base afero.Fs, plant []byte) *hookFS {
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

func newTakeVacReleaseReproofRaceFs(base afero.Fs, plant []byte, removeOnly bool) (*hookFS, *bool) {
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

func newTakeFailPostVacateLookupFs(base afero.Fs, err error) (*hookFS, *bool) {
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

func newTakeVacClaimCloseFs(base afero.Fs, plant []byte, removeOnly bool) *hookFS {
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

func newTakeVacClaimHandleFailFs(base afero.Fs, statErr, closeErr error, plant []byte) *hookFS {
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

func newTakeTerminalRemoveFailFs(base afero.Fs, err error, fail int, plantScratchOnFail bool) *hookFS {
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

func newTakeVanishAfterVacateFs(base afero.Fs, scratch string) afero.Fs {
	done := false
	return &hookFS{Fs: base, rename: func(o, n string) error {
		err := base.Rename(o, n)
		if err == nil && !done && o == scratch && strings.Contains(n, ".vac.") {
			done = true
			return base.Remove(n)
		}
		return err
	}}
}

func newTakeSrcVanishOnVacateFs(base afero.Fs, src string) afero.Fs {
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

func runTakeFixture(t *testing.T, dir string, wrap func(afero.Fs, string, string) afero.Fs, prove func(os.FileInfo) error) (afero.Fs, string, string, *BoundAside, error) {
	t.Helper()
	base := afero.NewMemMapFs()
	src, scratch, claim := takeFixture(t, base, dir)
	if prove == nil {
		srcInfo, _ := base.Stat(src)
		prove = takeSameProve(srcInfo)
	}
	fs := afero.Fs(base)
	if wrap != nil {
		fs = wrap(base, src, scratch)
	}
	hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: prove})
	return base, src, scratch, hold, err
}

func newBoundAsideHold(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
	t.Helper()
	base, src, scratch, hold, err := runTakeFixture(t, dir, nil, nil)
	require.NoError(t, err)
	return base, src, scratch, hold
}

func TestUnlinkVerified_Cases(t *testing.T) {
	sentinel := errors.New("uv fault")
	type tc struct {
		name      string
		install   bool
		wrap      func(afero.Fs, string) afero.Fs
		wantIs    error
		wantIs2   error
		wantNotIs error
		wantSub   string
		wantBody  string
	}
	cases := []tc{
		{"install/release foreign", true, func(b afero.Fs, _ string) afero.Fs { return newTakeVacClaimCloseFs(b, []byte("foreign swap"), false) }, ErrTakeAsideForeign, nil, nil, "", "verified bytes"},
		{"install/vacate collision", true, func(b afero.Fs, _ string) afero.Fs { return newTakePlantAfterVacReleaseFs(b, []byte("racer")) }, ErrPublishCollision, nil, nil, "occupant preserved byte-intact", "verified bytes"},
		{"install/vacate vanished", true, newTakeSrcVanishOnVacateFs, ErrTakeAsideVanished, nil, nil, "vanished under the bound unlink", ""},
		{"install/terminal vanished", true, newTakeVanishAfterVacateFs, ErrTakeAsideVanished, nil, nil, "empty after the vacate", ""},
		{"install/terminal indeterminate", true, func(b afero.Fs, _ string) afero.Fs { fs, _ := newTakeFailPostVacateLookupFs(b, sentinel); return fs }, sentinel, nil, ErrTakeAsideRestoreFailed, "", "verified bytes"},
		{"install/wedged remove reclaimed", true, func(b afero.Fs, _ string) afero.Fs { return newTakeTerminalRemoveFailFs(b, sentinel, -1, true) }, sentinel, ErrTakeAsideRestoreFailed, nil, "", "racer on the freed scratch"},
		{"install/terminal enoent", true, func(b afero.Fs, _ string) afero.Fs {
			return &hookFS{Fs: b, remove: func(n string) error {
				if strings.Contains(n, ".vac.") {
					if err := b.Remove(n); err != nil {
						return err
					}
					return os.ErrNotExist
				}
				return b.Remove(n)
			}}
		}, ErrTakeAsideVanished, nil, nil, "vanished under the unlink", ""},
		{"plain/release foreign", false, func(b afero.Fs, _ string) afero.Fs { return newTakeVacClaimCloseFs(b, []byte("foreign swap"), false) }, ErrTakeAsideForeign, nil, nil, "no longer names our claimed placeholder", "verified bytes"},
		{"plain/vacate collision", false, func(b afero.Fs, _ string) afero.Fs { return newTakePlantAfterVacReleaseFs(b, []byte("racer")) }, ErrPublishCollision, nil, nil, "bound-unlink vacate", "verified bytes"},
		{"plain/vacate vanished", false, newTakeSrcVanishOnVacateFs, ErrTakeAsideVanished, nil, nil, "vanished under the bound unlink", ""},
		{"plain/terminal vanished", false, newTakeVanishAfterVacateFs, ErrTakeAsideVanished, nil, nil, "empty after the vacate", ""},
		{"plain/terminal indeterminate", false, func(b afero.Fs, _ string) afero.Fs { fs, _ := newTakeFailPostVacateLookupFs(b, sentinel); return fs }, sentinel, nil, ErrTakeAsideRestoreFailed, "", "verified bytes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base, name, info := takeUVFixture(t, "/uv-"+strings.ReplaceAll(c.name, "/", "-"), "verified bytes")
			var err error
			if c.install {
				err = UnlinkVerifiedInstall(c.wrap(base, name), name, NewWeakBoundInstallIdentity(info))
			} else {
				err = UnlinkVerified(c.wrap(base, name), name, info)
			}
			require.ErrorIs(t, err, c.wantIs)
			if c.wantIs2 != nil {
				require.ErrorIs(t, err, c.wantIs2)
			}
			if c.wantNotIs != nil {
				require.NotErrorIs(t, err, c.wantNotIs)
			}
			if c.wantSub != "" {
				require.ErrorContains(t, err, c.wantSub)
			}
			if c.wantBody != "" {
				require.Equal(t, c.wantBody, string(mustReadBytes(t, base, name)))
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
	_, _, ok := weak.strongIdentity()
	require.False(t, ok)
	require.Empty(t, weak.LinkTarget())
	require.Equal(t, "/somewhere", NewBoundInstallLinkIdentity(info, "/somewhere").LinkTarget())
	require.Empty(t, NewBoundInstallLinkIdentity(info, "").LinkTarget())
	var nilID *BoundInstallIdentity
	require.Empty(t, nilID.LinkTarget())
	require.Nil(t, nilID.FileInfo())
	_, _, ok = nilID.strongIdentity()
	require.False(t, ok)
}

func TestTakeAside_HappyAndShapeTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		fs   func() afero.Fs
	}{{"virtual", afero.NewMemMapFs}, {"osfs", afero.NewOsFs}} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := tc.fs(), t.TempDir()
			if tc.name == "virtual" {
				dir = "/out/take-happy"
			}
			src, scratch, claim := takeFixture(t, fs, dir)
			srcInfo, err := fs.Stat(src)
			require.NoError(t, err)
			hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: takeSameProve(srcInfo)})
			require.NoError(t, err)
			require.Equal(t, scratch, hold.Scratch())
			_, err = fs.Stat(src)
			require.ErrorIs(t, err, os.ErrNotExist)
			require.Equal(t, "journal bytes", string(mustReadBytes(t, fs, scratch)))
			require.NoError(t, hold.Unlink())
			_, err = fs.Stat(scratch)
			require.ErrorIs(t, err, os.ErrNotExist)
			require.NoError(t, hold.Unlink())
			require.NoError(t, hold.Restore())
			require.Empty(t, takeVacNames(t, fs, dir))
		})
	}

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
	require.Equal(t, runtime.GOOS == "windows", asideSameObject(other, expect))
	require.False(t, asideSameObject(mk("bigger", []byte("xyz")), expect))
	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(filepath.Join(tmp, "expect"), link))
	linkInfo, err := os.Lstat(link)
	require.NoError(t, err)
	require.False(t, asideSameObject(linkInfo, expect))
}

func TestTakeAside_ReservationPostMoveAndWindows(t *testing.T) {
	sentinel := errors.New("take fault")
	moveErr := errors.New("take rename wedged")

	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs, string, string) afero.Fs
		prove     func(os.FileInfo) error
		wantOK    bool
		wantIs    error
		wantIs2   error
		wantNotIs error
		wantSub   string
		wantSrc   string
		wantScr   string
		wantVacs  int
	}{
		{"resv indeterminate", func(b afero.Fs, _, sc string) afero.Fs { return newTakeStatFailFs(b, sc, sentinel) }, nil, false, sentinel, nil, nil, "", "journal bytes", "", -1},
		{"resv foreign swap", func(b afero.Fs, _, sc string) afero.Fs {
			_ = b.Remove(sc)
			_ = afero.WriteFile(b, sc, []byte("foreign reservation"), 0o644)
			return b
		}, nil, false, ErrTakeAsideForeign, nil, nil, "", "journal bytes", "foreign reservation", -1},
		{"move fail swapped scratch", func(b afero.Fs, s, sc string) afero.Fs {
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if o == s {
					_ = b.Remove(sc)
					return errors.Join(moveErr, afero.WriteFile(b, sc, []byte("foreign-placement"), 0o600))
				}
				return b.Rename(o, n)
			}}
		}, nil, false, moveErr, ErrTakeAsideRestoreFailed, nil, "", "", "foreign-placement", 1},
		{"post-move vanished", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc && func() bool { calls++; return calls == 3 }() {
					_ = b.Remove(n)
					return nil, os.ErrNotExist
				}
				return b.Stat(n)
			}}
		}, nil, false, ErrTakeAsideVanished, nil, nil, "", "", "", 0},
		{"post-move indeterminate", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc && func() bool { calls++; return calls == 3 }() {
					return nil, sentinel
				}
				return b.Stat(n)
			}}
		}, nil, false, sentinel, nil, ErrTakeAsideRestoreFailed, "", "journal bytes", "", -1},
		{"prove refusal reclaimed source", func(b afero.Fs, s, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc && func() bool { calls++; return calls == 3 }() {
					_ = afero.WriteFile(b, s, []byte("racer at source"), 0o600)
				}
				return b.Stat(n)
			}}
		}, func(os.FileInfo) error { return errors.New("take prove refused") }, false, ErrTakeAsideRestoreFailed, nil, nil, "take prove refused", "racer at source", "journal bytes", -1},
		{"verify-to-vacate plant", func(b afero.Fs, _, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					_ = b.Remove(o)
					_ = afero.WriteFile(b, o, []byte("plant1"), 0o600)
				}
				return b.Rename(o, n)
			}}
		}, nil, false, ErrTakeAsideForeign, nil, ErrTakeAsideRestoreFailed, "", "journal bytes", "plant1", 0},
		{"vacate-to-publish plant", func(b afero.Fs, _, sc string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if n == sc && func() bool { calls++; return calls == 2 }() {
					_ = afero.WriteFile(b, n, []byte("plant2"), 0o600)
				}
				return b.Stat(n)
			}}
		}, nil, false, ErrPublishCollision, ErrTakeAsideRestoreFailed, nil, "", "journal bytes", "plant2", 1},
		{"publish-to-cleanup swap stands", func(b afero.Fs, s, sc string) afero.Fs {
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
						_ = b.Remove(vac)
						_ = afero.WriteFile(b, vac, []byte("occ"), 0o600)
					}
					return err
				},
			}
		}, nil, true, nil, nil, nil, "", "", "journal bytes", 1},
		{"resv vanished before vacate", func(b afero.Fs, _, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					_ = b.Remove(o)
				}
				return b.Rename(o, n)
			}}
		}, nil, false, nil, nil, ErrTakeAsideForeign, "vanished before its no-replace vacate", "journal bytes", "", 0},
		{"vacate collision", func(b afero.Fs, _, _ string) afero.Fs { return newTakePlantAfterVacReleaseFs(b, []byte("vplant")) }, nil, false, ErrPublishCollision, nil, nil, "take-aside vacate", "journal bytes", "", 1},
		{"post-vacate vanished", func(b afero.Fs, _, sc string) afero.Fs { return newTakeVanishAfterVacateFs(b, sc) }, nil, false, ErrTakeAsideVanished, nil, nil, "post-vacate re-proof", "journal bytes", "", 0},
		{"post-vacate indeterminate", func(b afero.Fs, _, _ string) afero.Fs { fs, _ := newTakeFailPostVacateLookupFs(b, sentinel); return fs }, nil, false, sentinel, nil, ErrTakeAsideRestoreFailed, "", "journal bytes", "", 0},
		{"vac claim swap", func(b afero.Fs, _, _ string) afero.Fs { return newTakeVacClaimCloseFs(b, []byte("occ"), false) }, nil, false, ErrTakeAsideForeign, nil, nil, "no longer names our claimed placeholder", "journal bytes", "", 1},
		{"vac claim vanished proceeds", func(b afero.Fs, _, _ string) afero.Fs { return newTakeVacClaimCloseFs(b, nil, true) }, nil, true, nil, nil, nil, "", "", "journal bytes", 0},
		{"vac claims exhausted", func(b afero.Fs, _, _ string) afero.Fs {
			return &hookFS{Fs: b, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") {
					return nil, os.ErrExist
				}
				return b.OpenFile(n, flag, perm)
			}}
		}, nil, false, nil, nil, nil, "take-aside vacated names exhausted", "journal bytes", "", -1},
		{"vac claim stat fail", func(b afero.Fs, _, _ string) afero.Fs { return newTakeVacClaimHandleFailFs(b, sentinel, nil, nil) }, nil, false, sentinel, nil, nil, "stat take-aside vacated reservation", "", "", 1},
		{"vac claim close fail", func(b afero.Fs, _, _ string) afero.Fs { return newTakeVacClaimHandleFailFs(b, nil, sentinel, nil) }, nil, false, sentinel, nil, nil, "close take-aside vacated reservation", "", "", 0},
		{"vac release vanished proceeds", func(b afero.Fs, _, _ string) afero.Fs {
			fs, _ := newTakeVacReleaseReproofRaceFs(b, nil, true)
			return fs
		}, nil, true, nil, nil, nil, "", "", "journal bytes", 0},
		{"vac release indeterminate", func(b afero.Fs, _, _ string) afero.Fs {
			calls := 0
			return &hookFS{Fs: b, stat: func(n string) (os.FileInfo, error) {
				if strings.Contains(n, ".vac.") && func() bool { calls++; return calls == 2 }() {
					return nil, sentinel
				}
				return b.Stat(n)
			}}
		}, nil, false, sentinel, nil, ErrTakeAsideForeign, "re-prove the vacated claim", "journal bytes", "", 1},
		{"vac release swap", func(b afero.Fs, _, _ string) afero.Fs {
			fs, _ := newTakeVacReleaseReproofRaceFs(b, []byte("occ"), false)
			return fs
		}, nil, false, ErrTakeAsideForeign, nil, nil, "changed identity between the proof and the unlink", "journal bytes", "", 1},
		{"cleanup vac vanished", func(b afero.Fs, _, sc string) afero.Fs {
			vac, calls := "", 0
			return &hookFS{
				Fs: b,
				openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
					if flag&os.O_EXCL != 0 && strings.Contains(n, ".vac.") {
						vac = n
					}
					return b.OpenFile(n, flag, perm)
				},
				stat: func(n string) (os.FileInfo, error) {
					if n == sc && func() bool { calls++; return calls == 3 }() {
						_ = b.Remove(vac)
					}
					return b.Stat(n)
				},
			}
		}, nil, true, nil, nil, nil, "", "", "journal bytes", 0},
		{"ride-back drop swap", func(b afero.Fs, s, sc string) afero.Fs {
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if o == s && n == sc {
					return moveErr
				}
				if strings.Contains(o, ".vac.") && n == sc {
					if err := b.Rename(o, n); err != nil {
						return err
					}
					_ = b.Remove(n)
					return afero.WriteFile(b, n, []byte("drop-swap"), 0o600)
				}
				return b.Rename(o, n)
			}}
		}, nil, false, moveErr, nil, ErrTakeAsideRestoreFailed, "", "journal bytes", "drop-swap", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := "/out/take-" + strings.ReplaceAll(tc.name, " ", "-")
			base, src, scratch, hold, err := runTakeFixture(t, dir, tc.wrap, tc.prove)
			if tc.wantSrc != "" {
				require.Equal(t, tc.wantSrc, string(mustReadBytes(t, base, src)))
			}
			if tc.wantScr != "" {
				require.Equal(t, tc.wantScr, string(mustReadBytes(t, base, scratch)))
			}
			if tc.wantVacs >= 0 {
				require.Len(t, takeVacNames(t, base, dir), tc.wantVacs)
			}
			if tc.wantOK {
				require.NoError(t, err)
				require.NoError(t, hold.Unlink())
			} else {
				require.Nil(t, hold)
				if tc.wantIs != nil {
					require.ErrorIs(t, err, tc.wantIs)
				}
				if tc.wantIs2 != nil {
					require.ErrorIs(t, err, tc.wantIs2)
				}
				if tc.wantNotIs != nil {
					require.NotErrorIs(t, err, tc.wantNotIs)
				}
				if tc.wantSub != "" {
					require.ErrorContains(t, err, tc.wantSub)
				}
			}
		})
	}
}

func TestTakeAside_UnlinkAndClaimVacName(t *testing.T) {
	sentinel := errors.New("unlink fault")

	t.Run("claim vac close failure retains foreign swap", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out", 0o755))
		plant := []byte("foreign plant")
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		name, info, err := claimTakeAsideVacName(newTakeVacClaimHandleFailFs(base, nil, sentinel, plant), "/out/scratch")
		require.ErrorIs(t, err, sentinel)
		require.Empty(t, name)
		require.Nil(t, info)
		require.Contains(t, logs.String(), "close-failure cleanup refused")
		require.Equal(t, plant, mustReadBytes(t, base, vacNameOf(t, base, "/out")))
	})

	for _, tc := range []struct {
		name      string
		wrap      func(afero.Fs, string) afero.Fs
		wantOK    bool
		wantIs    error
		wantIs2   error
		wantNotIs error
		wantSub   string
		wantScr   string
		wantVacs  int
	}{
		{"indeterminate lookup", func(b afero.Fs, sc string) afero.Fs { return newTakeStatFailFs(b, sc, sentinel) }, false, sentinel, nil, nil, "", "journal bytes", -1},
		{"scratch vanished before unlink", func(b afero.Fs, sc string) afero.Fs { _ = b.Remove(sc); return b }, true, nil, nil, nil, "", "", 0},
		{"swap under unlink", func(b afero.Fs, sc string) afero.Fs {
			_ = b.Remove(sc)
			_ = afero.WriteFile(b, sc, []byte("foreign"), 0o644)
			return b
		}, false, ErrTakeAsideForeign, nil, nil, "", "foreign", -1},
		{"terminal enoent completes", func(b afero.Fs, _ string) afero.Fs {
			var armed atomic.Value
			return &hookFS{
				Fs: b,
				rename: func(o, n string) error {
					rerr := b.Rename(o, n)
					if rerr == nil && strings.Contains(n, ".vac.") {
						armed.Store(n)
					}
					return rerr
				},
				remove: func(n string) error {
					if n == armed.Load() {
						_ = b.Remove(n)
						return os.ErrNotExist
					}
					return b.Remove(n)
				},
			}
		}, true, nil, nil, nil, "", "", 0},
		{"plant in bind-to-vacate rides back", func(b afero.Fs, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					_ = b.Remove(o)
					_ = afero.WriteFile(b, o, []byte("plant"), 0o600)
				}
				return b.Rename(o, n)
			}}
		}, false, ErrTakeAsideForeign, nil, ErrTakeAsideRestoreFailed, "", "plant", 0},
		{"ride-back collision strands", func(b afero.Fs, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					_ = b.Remove(o)
					_ = afero.WriteFile(b, o, []byte("plant1"), 0o600)
					err := b.Rename(o, n)
					if err == nil {
						_ = afero.WriteFile(b, o, []byte("plant2"), 0o600)
					}
					return err
				}
				return b.Rename(o, n)
			}}
		}, false, ErrTakeAsideForeign, ErrTakeAsideRestoreFailed, nil, "", "plant2", 1},
		{"vacated vanished completes", newTakeVanishAfterVacateFs, true, nil, nil, nil, "", "", 0},
		{"indeterminate terminal rewinds", func(b afero.Fs, _ string) afero.Fs { fs, _ := newTakeFailPostVacateLookupFs(b, sentinel); return fs }, false, sentinel, nil, ErrTakeAsideRestoreFailed, "", "journal bytes", 0},
		{"hard vacate failure", func(b afero.Fs, sc string) afero.Fs {
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if o == sc {
					return sentinel
				}
				return b.Rename(o, n)
			}}
		}, false, sentinel, nil, nil, "", "journal bytes", 0},
		{"publish completed retains both", func(b afero.Fs, sc string) afero.Fs {
			done := false
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if !done && o == sc && strings.Contains(n, ".vac.") {
					done = true
					if err := b.Rename(o, n); err != nil {
						return err
					}
					return fmt.Errorf("no-replace publish %s -> %s: %w", o, n, ErrPublishCompleted)
				}
				return b.Rename(o, n)
			}}
		}, false, ErrPublishCompleted, nil, nil, "every occupant preserved byte-intact", "", 1},
		{"terminal claim release swap", func(b afero.Fs, _ string) afero.Fs { return newTakeVacClaimCloseFs(b, []byte("occ"), false) }, false, ErrTakeAsideForeign, nil, nil, "no longer names our claimed placeholder", "journal bytes", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := "/out/unlink-" + strings.ReplaceAll(tc.name, " ", "-")
			base, src, scratch, hold := newBoundAsideHold(t, dir)
			whold := &BoundAside{fs: tc.wrap(base, scratch), src: src, scratch: scratch, held: hold.held, moved: true}
			err := whold.Unlink()
			if tc.wantOK {
				require.NoError(t, err)
				_, serr := base.Stat(scratch)
				require.ErrorIs(t, serr, os.ErrNotExist)
			} else {
				require.ErrorIs(t, err, tc.wantIs)
				if tc.wantIs2 != nil {
					require.ErrorIs(t, err, tc.wantIs2)
				}
				if tc.wantNotIs != nil {
					require.NotErrorIs(t, err, tc.wantNotIs)
				}
				if tc.wantSub != "" {
					require.ErrorContains(t, err, tc.wantSub)
				}
			}
			if tc.wantScr != "" {
				require.Equal(t, tc.wantScr, string(mustReadBytes(t, base, scratch)))
			}
			if tc.wantVacs >= 0 {
				require.Len(t, takeVacNames(t, base, dir), tc.wantVacs)
			}
		})
	}
}
