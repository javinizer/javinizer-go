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

func w19UVInstallFixture(t *testing.T, dir, content string) (afero.Fs, string, *BoundInstallIdentity) {
	t.Helper()
	base, name, info := w19UVFixture(t, dir, content)
	return base, name, NewWeakBoundInstallIdentity(info)
}

func TestUnlinkVerifiedInstallW_ReleaseFailureForeignRetains(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-rel", "verified bytes")
	fs := newW43VacClaimCloseFs(base, []byte("foreign swap at the terminal claim"), false)

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the verified object never moved")
}

func TestUnlinkVerifiedInstallW_VacateCollisionRefuses(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-coll", "verified bytes")
	fs := newW43PlantAfterVacReleaseFs(base, []byte("racer owning the fresh terminal draw"))

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, ErrPublishCollision)
	require.ErrorContains(t, err, "occupant preserved byte-intact")
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the verified object never moved")
}

func TestUnlinkVerifiedInstallW_VacateVanishedRefuses(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-van", "verified bytes")
	fs := newW19SrcVanishOnVacateFs(base, name)

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	require.ErrorContains(t, err, "vanished under the bound unlink")
}

func TestUnlinkVerifiedInstallW_TerminalVanishedRefuses(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-tvan", "verified bytes")
	fs := newW44VanishVacAfterUnlinkVacateFs(base, name)

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	require.ErrorContains(t, err, "empty after the vacate")
}

func TestUnlinkVerifiedInstallW_TerminalIndeterminateRewinds(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-tind", "verified bytes")
	sentinel := errors.New("uvi terminal lstat wedged")
	fs, _ := newW43FailPostVacateLookupFs(base, sentinel)

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the rewind landed on the freed name")
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the unproven object rewound byte-intact")
}

func TestUnlinkVerifiedInstallW_WedgedRemoveReclaimedStrands(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-wedge", "verified bytes")
	sentinel := errors.New("uvi terminal remove wedged")
	fs := newW44TerminalRemoveFailFs(base, sentinel, -1, true)

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, sentinel)
	require.ErrorIs(t, err, ErrTakeAsideRestoreFailed, "the rewind collided with the racer's reclaim")
	require.Equal(t, "racer on the freed scratch", string(w38Read(t, base, name)),
		"the racer's reclaim is never clobbered")
}

func TestBoundInstallIdentity_Accessors(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/i", []byte("v"), 0o600))
	info, err := base.Stat("/i")
	require.NoError(t, err)

	require.Nil(t, newBoundInstallIdentity(nil, 1, 2, true), "the nil info is a caller-bug nil")
	require.Nil(t, NewWeakBoundInstallIdentity(nil))

	weak := NewWeakBoundInstallIdentity(info)
	require.Same(t, info, weak.FileInfo())
	dev, ino, ok := weak.strongIdentity()
	require.False(t, ok)
	require.Zero(t, dev+ino)
	require.Empty(t, weak.LinkTarget())

	link := NewBoundInstallLinkIdentity(info, "/somewhere")
	require.Equal(t, "/somewhere", link.LinkTarget())
	require.Equal(t, "", NewBoundInstallLinkIdentity(info, "").LinkTarget())

	var nilID *BoundInstallIdentity
	require.Empty(t, nilID.LinkTarget())
	require.Nil(t, nilID.FileInfo())
	dev, ino, ok = nilID.strongIdentity()
	require.False(t, ok)
	require.Zero(t, dev+ino)
}

func TestUnlinkVerifiedInstallW_TerminalVanishedAtRemove(t *testing.T) {
	base, name, verified := w19UVInstallFixture(t, "/uvi-tvr", "verified bytes")
	fs := &hookFS{
		Fs: base,
		remove: func(name string) error {
			if strings.Contains(name, ".vac.") {
				if err := base.Remove(name); err != nil {
					return err
				}
				return os.ErrNotExist
			}
			return base.Remove(name)
		},
	}

	err := UnlinkVerifiedInstall(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	require.ErrorContains(t, err, "vanished under the unlink")
}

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

func newW19SrcVanishOnVacateFs(base afero.Fs, src string) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && oldname == src && strings.Contains(newname, ".vac.") {
				done = true
				if err := base.Remove(oldname); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestUnlinkVerifiedW19_ReleaseFailureForeignRetains(t *testing.T) {
	base, name, verified := w19UVFixture(t, "/uv-rel", "verified bytes")
	fs := newW43VacClaimCloseFs(base, []byte("foreign swap at the terminal claim"), false)

	err := UnlinkVerified(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorContains(t, err, "no longer names our claimed placeholder")
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the verified object never moved")
}

func TestUnlinkVerifiedW19_VacateCollisionRefuses(t *testing.T) {
	base, name, verified := w19UVFixture(t, "/uv-coll", "verified bytes")
	fs := newW43PlantAfterVacReleaseFs(base, []byte("racer owning the fresh terminal draw"))

	err := UnlinkVerified(fs, name, verified)
	require.ErrorIs(t, err, ErrPublishCollision)
	require.ErrorContains(t, err, "bound-unlink vacate")
	require.ErrorContains(t, err, "occupant preserved byte-intact")
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the verified object never moved")
}

func TestUnlinkVerifiedW19_VacateVanishedRefuses(t *testing.T) {
	base, name, verified := w19UVFixture(t, "/uv-van", "verified bytes")
	fs := newW19SrcVanishOnVacateFs(base, name)

	err := UnlinkVerified(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	require.ErrorContains(t, err, "vanished under the bound unlink")
}

func TestUnlinkVerifiedW19_TerminalVanishedRefuses(t *testing.T) {
	base, name, verified := w19UVFixture(t, "/uv-tvan", "verified bytes")
	fs := newW44VanishVacAfterUnlinkVacateFs(base, name)

	err := UnlinkVerified(fs, name, verified)
	require.ErrorIs(t, err, ErrTakeAsideVanished)
	require.ErrorContains(t, err, "empty after the vacate")
}

func TestUnlinkVerifiedW19_TerminalIndeterminateRewinds(t *testing.T) {
	base, name, verified := w19UVFixture(t, "/uv-tind", "verified bytes")
	sentinel := errors.New("uv terminal lstat wedged")
	fs, _ := newW43FailPostVacateLookupFs(base, sentinel)

	err := UnlinkVerified(fs, name, verified)
	require.ErrorIs(t, err, sentinel)
	require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the rewind landed on the freed name")
	require.Equal(t, "verified bytes", string(w38Read(t, base, name)), "the unproven object rewound byte-intact")
}

func w38TakeFixture(t *testing.T, fs afero.Fs, dir string) (src, scratch string, claim os.FileInfo) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	src = filepath.Join(dir, "poster.jpg")
	require.NoError(t, afero.WriteFile(fs, src, []byte("journal bytes"), 0o644))
	scratch = filepath.Join(dir, "poster.jpg.dlq.takeaside")
	reservation, err := fs.OpenFile(scratch, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	claim, err = reservation.Stat()
	require.NoError(t, err)
	require.NoError(t, reservation.Close())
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

func TestTakeAsideW38_HappyAndBoundUnlink(t *testing.T) {
	for _, mk := range []struct {
		name string
		fs   func() afero.Fs
	}{
		{"virtual", func() afero.Fs { return afero.NewMemMapFs() }},
		{"osfs", func() afero.Fs { return afero.NewOsFs() }},
	} {
		t.Run(mk.name, func(t *testing.T) {
			fs := mk.fs()
			dir := t.TempDir()
			if mk.name == "virtual" {
				dir = "/out/w38-happy"
			}
			src, scratch, claim := w38TakeFixture(t, fs, dir)
			srcInfo, serr := fs.Stat(src)
			require.NoError(t, serr)

			hold, err := TakeAside(TakeAsideSpec{
				FS: fs, Src: src, Scratch: scratch, Claim: claim,
				Prove: w38SameProve(srcInfo),
			})
			require.NoError(t, err)
			require.Equal(t, scratch, hold.Scratch())
			_, lerr := fs.Stat(src)
			require.ErrorIs(t, lerr, os.ErrNotExist, "the move freed the source name")
			require.Equal(t, "journal bytes", string(w38Read(t, fs, scratch)))

			require.NoError(t, hold.Unlink())
			_, lerr = fs.Stat(scratch)
			require.ErrorIs(t, lerr, os.ErrNotExist, "the bound unlink removed the scratch")
			require.NoError(t, hold.Unlink(), "a finalized hold's unlink is a no-op")
			require.NoError(t, hold.Restore(), "a finalized hold's restore is a no-op")
			require.Empty(t, w43VacNames(t, fs, dir), "wave-43: the vacated placeholder was dropped claim-bound — no litter")
		})
	}
}

func TestTakeAsideW38_ReservationLegs(t *testing.T) {
	t.Run("indeterminate reservation lookup refuses before the move", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-resv-indet")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w38 lstat wedged")
		fs := newW38StatFailFs(base, scratch, sentinel)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)), "nothing was moved")
		require.Zero(t, len(w38Entries(t, base, "/out/w38-resv-indet"))-2, "source + reservation untouched")
	})

	t.Run("foreign reservation swap refuses with bytes preserved", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-resv-swap")
		srcInfo, _ := base.Stat(src)
		require.NoError(t, base.Remove(scratch))
		require.NoError(t, afero.WriteFile(base, scratch, []byte("foreign reservation"), 0o644))

		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, "foreign reservation", string(w38Read(t, base, scratch)),
			"the foreign occupant at the reservation name is never displaced")
	})

	t.Run("w43: failed move preserves a swapped scratch occupant", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-move-fail-swap")
		srcInfo, _ := base.Stat(src)
		moveErr := errors.New("w38 rename wedged")
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if oldname == src {
					_ = base.Remove(scratch)
					return errors.Join(moveErr, afero.WriteFile(base, scratch, []byte("foreign-placement"), 0o600))
				}
				return base.Rename(oldname, newname)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, moveErr)
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"wave-43: the publish refusal collided with the plant — the vacated placeholder strands recoverable at the vacated name")
		require.Equal(t, "foreign-placement", string(w38Read(t, base, scratch)),
			"the occupant swapped in during the failed move is preserved byte-intact")
		require.Len(t, w43VacNames(t, base, "/out/w38-move-fail-swap"), 1,
			"only our inert 0-byte placeholder lingers at the vacated name")
	})
}

func TestTakeAsideW38_PostMoveLegs(t *testing.T) {
	t.Run("post-move scratch vanished is the vanished sentinel", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-postmove-vanish")
		srcInfo, _ := base.Stat(src)
		calls := 0
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					calls++
					if calls == 3 {
						_ = base.Remove(name)
						return nil, os.ErrNotExist
					}
				}
				return base.Stat(name)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideVanished)
		_, lerr := base.Stat(src)
		require.ErrorIs(t, lerr, os.ErrNotExist,
			"the move relocated the object before it vanished from the scratch — no compensation runs on nothing")
		_, lerr = base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist,
			"the vacated placeholder rode back and was dropped re-proven — no residue")
		require.Empty(t, w43VacNames(t, base, "/out/w38-postmove-vanish"), "no vacated-name litter")
	})

	t.Run("post-move indeterminate lookup restores the source name", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-postmove-indet")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w38 post-move lstat wedged")
		calls := 0
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					calls++
					if calls == 3 {
						return nil, sentinel
					}
				}
				return base.Stat(name)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"the move-back succeeded — the source name re-holds its object")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})

	t.Run("prove refusal with a reclaimed source keeps both objects", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w38-prove-reclaim")
		prove := func(os.FileInfo) error { return errors.New("w38 prove refused") }
		calls := 0
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					calls++
					if calls == 3 {
						if err := afero.WriteFile(base, src, []byte("racer at source"), 0o600); err != nil {
							return nil, err
						}
					}
				}
				return base.Stat(name)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: prove})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "w38 prove refused")
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"the source name re-claimed mid-wedge — the move-back refused no-replace")
		require.Equal(t, "racer at source", string(w38Read(t, base, src)),
			"the racer's claimant is never clobbered")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)),
			"the taken-aside object stays recoverable at the scratch name")
	})
}

func TestTakeAsideW38_UnlinkLegs(t *testing.T) {
	newHold := func(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
		t.Helper()
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, dir)
		srcInfo, _ := base.Stat(src)
		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err)
		return base, src, scratch, hold
	}

	t.Run("indeterminate unlink lookup keeps the hold live for compensation", func(t *testing.T) {
		base, src, scratch, hold := newHold(t, "/out/w38-unlink-indet")
		sentinel := errors.New("w38 unlink lstat wedged")
		func() {
			wfs := newW38StatFailFs(base, scratch, sentinel)
			whold := &BoundAside{fs: wfs, src: src, scratch: scratch, held: hold.held, moved: true}
			require.ErrorIs(t, whold.Unlink(), sentinel)
		}()
		require.NoError(t, hold.Unlink())
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		_ = src
	})

	t.Run("swap under the unlink refuses and preserves", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w38-unlink-swap")
		require.NoError(t, base.Remove(scratch))
		require.NoError(t, afero.WriteFile(base, scratch, []byte("foreign scratch object"), 0o644))
		err := hold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.Equal(t, "foreign scratch object", string(w38Read(t, base, scratch)),
			"the swapped-in occupant is never unlinked")
	})

	t.Run("terminal unlink answering ENOENT after a racer's unlink completes the hold", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w38-unlink-enoent")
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
	require.True(t, asideSameObject(expect, expect), "the object matches itself")
	require.False(t, asideSameObject(nil, expect), "a nil lookup never matches")

	mk("other", []byte("x"))
	require.NoError(t, os.Chtimes(filepath.Join(tmp, "other"), expect.ModTime(), expect.ModTime()))
	otherInfo, err := os.Lstat(filepath.Join(tmp, "other"))
	require.NoError(t, err)
	if runtime.GOOS == "windows" {
		require.True(t, asideSameObject(otherInfo, expect),
			"windows exposes no dev/ino — the shape binding alone answers")
	} else {
		require.False(t, asideSameObject(otherInfo, expect),
			"same shape, different inode refuses via dev/ino")
	}

	bigger := mk("bigger", []byte("xyz"))
	require.False(t, asideSameObject(bigger, expect), "size divergence refuses")

	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(filepath.Join(tmp, "expect"), link))
	linkInfo, lerr := os.Lstat(link)
	require.NoError(t, lerr)
	require.False(t, asideSameObject(linkInfo, expect), "a symlink refuses")

	require.False(t, asideSameObject(expect, nil), "a nil expectation never matches")

	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/m", []byte("mm"), 0o600))
	memInfo, merr := base.Stat("/m")
	require.NoError(t, merr)
	require.True(t, asideSameObject(memInfo, memInfo), "no dev/ino on either side — shape match answers")
}

func newW38StatFailFs(base afero.Fs, victim string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if name == victim {
				return nil, err
			}
			return base.Stat(name)
		},
	}
}

func newW38RenameFailFs(base afero.Fs, from string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if oldname == from {
				return err
			}
			return base.Rename(oldname, newname)
		},
	}
}

func w38Read(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	body, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return body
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

func TestTakeAsideW43_PlantInEveryWindow(t *testing.T) {
	t.Run("verify→vacate plant rides back byte-intact (reverify-mismatch refusal)", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-win1")
		srcInfo, _ := base.Stat(src)
		plant := []byte("plant between the re-proof and the vacate")
		var done bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if !done && oldname == scratch && strings.Contains(newname, ".vac.") {
					done = true
					if err := base.Remove(oldname); err != nil {
						return err
					}
					if err := afero.WriteFile(base, oldname, plant, 0o600); err != nil {
						return err
					}
				}
				return base.Rename(oldname, newname)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign, "the vacate moved the plant — the post-vacate re-proof refuses it")
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the plant rode back onto the free scratch no-replace")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)), "src never relocated")
		require.Equal(t, plant, w38Read(t, base, scratch), "the plant is preserved byte-intact, never overwritten")
		require.Empty(t, w43VacNames(t, base, "/out/w43-win1"), "the plant rode back; no vacated-name litter")
	})

	t.Run("vacate→publish plant is the typed publish-collision refusal", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-win2")
		srcInfo, _ := base.Stat(src)
		plant := []byte("plant winning the vacate-to-publish gap")
		calls := 0
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					calls++
					if calls == 2 {
						if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
							return nil, err
						}
					}
				}
				return base.Stat(name)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrPublishCollision, "the no-replace publish reported the plant")
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"the ride-back collided with the same plant — our placeholder strands recoverable at the vacated name")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)), "src never relocated")
		require.Equal(t, plant, w38Read(t, base, scratch), "the plant is preserved byte-intact")
		vacNames := w43VacNames(t, base, "/out/w43-win2")
		require.Len(t, vacNames, 1, "only our own inert placeholder strands")
		info, serr := base.Stat("/out/w43-win2/" + vacNames[0])
		require.NoError(t, serr)
		require.Zero(t, info.Size(), "the stranded vacated name holds our 0-byte reservation placeholder")
	})

	t.Run("publish→cleanup swap is preserved and the take stands", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-win3")
		srcInfo, _ := base.Stat(src)
		occupant := []byte("foreign swap at the vacated name")
		var vac string
		var done bool
		fs := &hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if flag&os.O_EXCL != 0 && strings.Contains(name, ".vac.") {
					vac = name
				}
				return base.OpenFile(name, flag, perm)
			},
			rename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && !done && oldname == src && newname == scratch {
					done = true
					if rerr := base.Remove(vac); rerr != nil {
						return rerr
					}
					if werr := afero.WriteFile(base, vac, occupant, 0o600); werr != nil {
						return werr
					}
				}
				return err
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err, "the publish landed — the refused vacated-name cleanup is warn-only")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		vacNames := w43VacNames(t, base, "/out/w43-win3")
		require.Len(t, vacNames, 1)
		require.Equal(t, occupant, w38Read(t, base, "/out/w43-win3/"+vacNames[0]),
			"the foreign occupant at the vacated name is never unlinked")
		require.NoError(t, hold.Unlink())
	})
}

func TestTakeAsideW43_VacateLegs(t *testing.T) {
	t.Run("reservation vanished before the vacate is an indeterminate refusal", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-vacvanish")
		srcInfo, _ := base.Stat(src)
		var done bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if !done && oldname == scratch && strings.Contains(newname, ".vac.") {
					done = true
					if err := base.Remove(oldname); err != nil {
						return err
					}
				}
				return base.Rename(oldname, newname)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "vanished before its no-replace vacate")
		require.NotErrorIs(t, err, ErrTakeAsideForeign, "nothing foreign was proven — a plain indeterminate refusal")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)), "src untouched")
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist, "the vanished reservation freed the scratch name")
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacvanish"))
	})

	t.Run("plant at the vacated name between release and vacate is the typed collision", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-vaccoll")
		srcInfo, _ := base.Stat(src)
		plant := []byte("plant riding the vacated name")
		fs := newW43PlantAfterVacReleaseFs(base, plant)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "take-aside vacate of the reservation")
		require.ErrorIs(t, err, ErrPublishCollision, "no-replace refused the occupied vacated name")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, vacNameOf(t, base, "/out/w43-vaccoll")),
			"the plant at the vacated name is preserved byte-intact")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist,
			"nothing relocated — the still-claimed reservation was dropped re-proven, mirroring the wave-38 failed-move posture")
	})

	t.Run("post-vacate vanished is the vanished sentinel", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-vacgone")
		srcInfo, _ := base.Stat(src)
		var done bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && !done && oldname == scratch && strings.Contains(newname, ".vac.") {
					done = true
					if rerr := base.Remove(newname); rerr != nil {
						return rerr
					}
				}
				return err
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideVanished)
		require.ErrorContains(t, err, "post-vacate re-proof")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)), "src never relocated")
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist, "the vacate freed the scratch name")
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacgone"))
	})

	t.Run("post-vacate indeterminate lookup compensates cleanly", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-vacindet")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 post-vacate lookup wedged")
		fs, _ := newW43FailPostVacateLookupFs(base, sentinel)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the ride-back onto the free scratch landed")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist, "the restored reservation was dropped re-proven")
		require.Empty(t, w43VacNames(t, base, "/out/w43-vacindet"))
	})
}

func TestTakeAsideW43_VacatedClaimLegs(t *testing.T) {
	t.Run("foreign swap at the claim release refuses and preserves", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimswap")
		srcInfo, _ := base.Stat(src)
		occupant := []byte("foreign swap inside the claim-release window")
		fs := newW43VacClaimCloseFs(base, occupant, false)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "no longer names our claimed placeholder")
		vacNames := w43VacNames(t, base, "/out/w43-claimswap")
		require.Len(t, vacNames, 1)
		require.Equal(t, occupant, w38Read(t, base, "/out/w43-claimswap/"+vacNames[0]),
			"the foreign occupant is never unlinked")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist,
			"nothing relocated — the still-claimed reservation was dropped re-proven")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
	})

	t.Run("claim raced away on its own frees the release — take proceeds", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimvanish")
		srcInfo, _ := base.Stat(src)
		fs := newW43VacClaimCloseFs(base, nil, true)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err, "an already-free vacated name releases itself")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.NoError(t, hold.Unlink())
	})

	t.Run("repeated claim collisions exhaust the draw loop", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimexh")
		srcInfo, _ := base.Stat(src)
		fs, claims := newW43VacClaimOpenFailFs(base, os.ErrExist, -1)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorContains(t, err, "take-aside vacated names exhausted")
		require.EqualValues(t, takeAsideVacClaimTries, *claims)
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "the still-claimed reservation was dropped re-proven")
	})

	t.Run("claim whose identity cannot be read is retained (wave-r19, F1)", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimstat")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 claim stat wedged")
		fs := newW43VacClaimHandleFailFs(base, sentinel, nil, nil)

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "stat take-aside vacated reservation")
		require.Len(t, w43VacNames(t, base, "/out/w43-claimstat"), 1,
			"wave-r19 (F1): the unproven claim is retained for manual cleanup — never unlinked when identity is unprovable")
		require.Contains(t, logs.String(), "left in place",
			"the retain-on-doubt leg warned that the placeholder's identity could not be proven")
	})

	t.Run("claim whose close fails releases its reservation identity-bound (wave-r19, F1)", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimclose")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 claim close wedged")
		fs := newW43VacClaimHandleFailFs(base, nil, sentinel, nil)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "close take-aside vacated reservation")
		require.Empty(t, w43VacNames(t, base, "/out/w43-claimclose"))
	})

	t.Run("claim vanished between the release proofs completes the release", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-relvanish2")
		srcInfo, _ := base.Stat(src)
		fs, done := newW43VacReleaseReproofRaceFs(base, nil, true)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err, "gone between the proofs through nobody's unlink of ours — the release completed itself and the take proceeds")
		require.True(t, *done, "the racer actually fired inside the verify→re-proof window")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		require.Empty(t, w43VacNames(t, base, "/out/w43-relvanish2"))
		require.NoError(t, hold.Unlink())
	})

	t.Run("indeterminate release re-proof refuses before anything relocates", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-relreproof")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 release re-proof wedged")
		fs := newW43FailNthVacStatFs(base, 2, sentinel)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "re-prove the vacated claim")
		require.NotErrorIs(t, err, ErrTakeAsideForeign, "an indeterminate answer proves nothing foreign")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Len(t, w43VacNames(t, base, "/out/w43-relreproof"), 1, "our placeholder retained byte-intact")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "nothing relocated — the reservation was dropped re-proven")
	})

	t.Run("foreign swap between the release proofs refuses and preserves", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-relswap2")
		srcInfo, _ := base.Stat(src)
		occupant := []byte("foreign swap inside the release's verify→re-proof window")
		fs, done := newW43VacReleaseReproofRaceFs(base, occupant, false)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "changed identity between the proof and the unlink")
		require.True(t, *done, "the swap actually fired inside the verify→re-proof window")
		vacNames := w43VacNames(t, base, "/out/w43-relswap2")
		require.Len(t, vacNames, 1)
		require.Equal(t, occupant, w38Read(t, base, "/out/w43-relswap2/"+vacNames[0]),
			"the occupant swapped in under the re-proof is never unlinked")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "nothing relocated — the reservation was dropped re-proven")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
	})
}

func TestClaimTakeAsideVacNameW19_CloseFailureForeignSwapRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/out", 0o755))
	scratch := "/out/scratch"
	plant := []byte("foreign plant swapped onto the vacated claim")
	closeErr := errors.New("w19 claim close wedged")
	fs := newW43VacClaimHandleFailFs(base, nil, closeErr, plant)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	name, info, err := claimTakeAsideVacName(fs, scratch)
	require.ErrorIs(t, err, closeErr, "the original close failure still surfaces")
	require.Empty(t, name)
	require.Nil(t, info)
	require.Contains(t, logs.String(), "close-failure cleanup refused",
		"the close-failure cleanup warned when the identity-bound release refused the swapped occupant")
	names := w43VacNames(t, base, "/out")
	require.Len(t, names, 1, "the foreign plant is retained — never a pathname Remove")
	require.Equal(t, plant, w38Read(t, base, "/out/"+names[0]))
}

func TestTakeAsideW43_CleanupLegs(t *testing.T) {
	t.Run("vacated name vanished on its own completes the cleanup", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-cleanvanish")
		srcInfo, _ := base.Stat(src)
		var vac string
		calls := 0
		fs := &hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if flag&os.O_EXCL != 0 && strings.Contains(name, ".vac.") {
					vac = name
				}
				return base.OpenFile(name, flag, perm)
			},
			stat: func(name string) (os.FileInfo, error) {
				if name == scratch {
					calls++
					if calls == 3 {
						if err := base.Remove(vac); err != nil {
							return nil, err
						}
					}
				}
				return base.Stat(name)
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
		moveErr := errors.New("w43 publish wedged")
		plant := []byte("foreign swap of the restored reservation")
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if oldname == src && newname == scratch {
					return moveErr
				}
				if strings.Contains(oldname, ".vac.") && newname == scratch {
					err := base.Rename(oldname, newname)
					if err == nil {
						if rerr := base.Remove(newname); rerr != nil {
							return rerr
						}
						if werr := afero.WriteFile(base, newname, plant, 0o600); werr != nil {
							return werr
						}
					}
					return err
				}
				return base.Rename(oldname, newname)
			},
		}

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, moveErr)
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the ride-back itself landed")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
		require.Equal(t, plant, w38Read(t, base, scratch),
			"the swap under the drop is never unlinked — retained byte-intact")
		require.Empty(t, w43VacNames(t, base, "/out/w43-dropswap"))
	})
}

func vacNameOf(t *testing.T, fs afero.Fs, dir string) string {
	t.Helper()
	names := w43VacNames(t, fs, dir)
	require.Len(t, names, 1)
	return dir + "/" + names[0]
}

func newW43PlantAfterVacReleaseFs(base afero.Fs, plant []byte) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		remove: func(name string) error {
			if err := base.Remove(name); err != nil {
				return err
			}
			if !done && strings.Contains(name, ".vac.") {
				done = true
				return afero.WriteFile(base, name, plant, 0o600)
			}
			return nil
		},
	}
}

func newW43VacReleaseReproofRaceFs(base afero.Fs, plant []byte, removeOnly bool) (*hookFS, *bool) {
	var done bool
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			info, err := base.Stat(name)
			if err == nil && !done && strings.Contains(name, ".vac.") {
				done = true
				if rerr := base.Remove(name); rerr != nil {
					return nil, rerr
				}
				if !removeOnly {
					if werr := afero.WriteFile(base, name, plant, 0o600); werr != nil {
						return nil, werr
					}
				}
			}
			return info, err
		},
	}, &done
}

func newW43FailPostVacateLookupFs(base afero.Fs, err error) (*hookFS, *bool) {
	var armed, done bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, ".vac.") {
				armed = true
			}
			return rerr
		},
		stat: func(name string) (os.FileInfo, error) {
			if armed && !done && strings.Contains(name, ".vac.") {
				done = true
				return nil, err
			}
			return base.Stat(name)
		},
	}, &done
}

func newW43FailNthVacStatFs(base afero.Fs, n int, err error) *hookFS {
	var calls int
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if strings.Contains(name, ".vac.") {
				calls++
				if calls == n {
					return nil, err
				}
			}
			return base.Stat(name)
		},
	}
}

func newW43VacClaimCloseFs(base afero.Fs, plant []byte, removeOnly bool) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil || done || flag&os.O_EXCL == 0 || !strings.Contains(name, ".vac.") {
				return file, err
			}
			done = true
			return &hookFile{
				File: file,
				close: func() error {
					cerr := file.Close()
					if cerr == nil {
						if rerr := base.Remove(name); rerr != nil {
							return rerr
						}
						if !removeOnly {
							if werr := afero.WriteFile(base, name, plant, 0o600); werr != nil {
								return werr
							}
						}
					}
					return cerr
				},
			}, nil
		},
	}
}

type w43FailReader struct{ err error }

func (r *w43FailReader) Read([]byte) (int, error) { return 0, r.err }

func newW43VacClaimOpenFailFs(base afero.Fs, err error, maxClaims int) (*hookFS, *int) {
	var claims int
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.Contains(name, ".vac.") {
				if maxClaims < 0 || claims < maxClaims {
					claims++
					return nil, err
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &claims
}

func newW43VacClaimHandleFailFs(base afero.Fs, statErr, closeErr error, plant []byte) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil || done || flag&os.O_EXCL == 0 || !strings.Contains(name, ".vac.") {
				return file, err
			}
			done = true
			return &hookFile{
				File: file,
				stat: func() (os.FileInfo, error) {
					if statErr != nil {
						return nil, statErr
					}
					return file.Stat()
				},
				close: func() error {
					_ = file.Close()
					if closeErr != nil {
						if plant != nil {
							_ = base.Remove(name)
							_ = afero.WriteFile(base, name, plant, 0o600)
						}
						return closeErr
					}
					return nil
				},
			}, nil
		},
	}
}

func TestTakeAsideW44_UnlinkPlantInSecondRenameWindow(t *testing.T) {
	newHold := func(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
		t.Helper()
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, dir)
		srcInfo, _ := base.Stat(src)
		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err)
		return base, src, scratch, hold
	}

	t.Run("plant in the bind→vacate window rides back preserved", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-plantvac")
		plant := []byte("plant swapped onto the scratch inside the second rename window")
		fs := newW44PlantOnUnlinkVacateRenameFs(base, scratch, plant, nil)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign,
			"the vacate moved the PLANT — the terminal re-bind refuses it, never deletes it")
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"the scratch name was free — the plant rode back no-replace")
		require.Equal(t, plant, w38Read(t, base, scratch),
			"the plant is preserved byte-intact at the scratch name — the wave-38 unlink would have deleted it")
		require.Empty(t, w43VacNames(t, base, "/out/w44-plantvac"), "the ride-back freed the terminal name")
		err = whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign,
			"a retry keeps refusing the substituted occupant — the foreign bytes are never unlinked")
		require.Equal(t, plant, w38Read(t, base, scratch))
	})

	t.Run("ride-back collision strands the plant recoverable at the terminal name", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-plantcoll")
		plant := []byte("plant the vacate moved")
		plant2 := []byte("racer reclaiming the freed scratch")
		fs := newW44PlantOnUnlinkVacateRenameFs(base, scratch, plant, plant2)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorIs(t, err, ErrTakeAsideRestoreFailed,
			"the ride-back collided with the racer's reclaim — typed, nothing clobbered")
		require.Equal(t, plant2, w38Read(t, base, scratch), "the racer's reclaim is preserved byte-intact")
		vacName := vacNameOf(t, base, "/out/w44-plantcoll")
		require.Equal(t, plant, w38Read(t, base, vacName),
			"the vacate-moved plant strands recoverable at the terminal name — never unlinked")
		require.NoError(t, whold.Unlink(), "the stranded hold is inert — the scratch no longer names anything ours")
	})
}

func TestTakeAsideW44_UnlinkTerminalLegs(t *testing.T) {
	newHold := func(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
		t.Helper()
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, dir)
		srcInfo, _ := base.Stat(src)
		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err)
		return base, src, scratch, hold
	}

	t.Run("vacated object vanishing before the re-bind completed the hold", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-vacvanish")
		fs := newW44VanishVacAfterUnlinkVacateFs(base, scratch)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		require.NoError(t, whold.Unlink(),
			"gone through nobody's unlink of OURS — the outcome the unlink exists to reach")
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
		require.Empty(t, w43VacNames(t, base, "/out/w44-vacvanish"))
	})

	t.Run("indeterminate terminal lookup rewinds onto the scratch", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-vacindet")
		sentinel := errors.New("w44 terminal lstat wedged")
		fs, done := newW43FailPostVacateLookupFs(base, sentinel)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, sentinel,
			"the indeterminate answer at the terminal identity re-bind refuses typed — the wrap text rides the wave-58 release's own arming, so only the class is pinned")
		require.True(t, *done, "the wedge fired at the post-vacate binding instant, not inside the release's own proofs")
		require.NotErrorIs(t, err, ErrTakeAsideRestoreFailed, "the rewind landed on the free scratch")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)),
			"the unproven object rewound onto the pre-Unlink name — nothing deleted on doubt")
		require.NoError(t, whold.Unlink(), "the retry (wedge spent) re-runs and lands")
		_, lerr := base.Stat(scratch)
		require.ErrorIs(t, lerr, os.ErrNotExist)
	})

}

func TestTakeAsideW44_UnlinkVacatePublishLegs(t *testing.T) {
	newHold := func(t *testing.T, dir string) (afero.Fs, string, string, *BoundAside) {
		t.Helper()
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, dir)
		srcInfo, _ := base.Stat(src)
		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err)
		return base, src, scratch, hold
	}

	t.Run("hard vacate failure relocates nothing", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-vachard")
		sentinel := errors.New("w44 vacate rename wedged")
		fs := newW38RenameFailFs(base, scratch, sentinel)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)),
			"a no-replace failure moved nothing — the held object stays put")
		require.Empty(t, w43VacNames(t, base, "/out/w44-vachard"), "the released claim left no litter")
	})

	t.Run("publish-completed vacate retains both names — never an unverified delete", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-vaccompleted")
		var done bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if !done && oldname == scratch && strings.Contains(newname, ".vac.") {
					done = true
					if err := base.Rename(oldname, newname); err != nil {
						return err
					}
					return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed AND publish rollback failed: %w", oldname, newname, ErrPublishCompleted)
				}
				return base.Rename(oldname, newname)
			},
		}
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, ErrPublishCompleted,
			"the completed class is NOT honored for the vacate — it is not the install goal (contrast wave-44 finding F1)")
		require.ErrorContains(t, err, "every occupant preserved byte-intact")
		vacName := vacNameOf(t, base, "/out/w44-vaccompleted")
		require.Equal(t, "journal bytes", string(w38Read(t, base, vacName)),
			"the landed object is RETAINED recoverable at the terminal name — residue, never deleted unverified")
		require.NoError(t, base.Remove(vacName))
		require.NoError(t, whold.Unlink(), "residue cleared — the freed scratch completes the hold")
	})

	t.Run("foreign swap at the terminal claim release refuses and preserves", func(t *testing.T) {
		base, _, scratch, hold := newHold(t, "/out/w44-relswap")
		occupant := []byte("foreign swap inside the terminal claim-release window")
		fs := newW43VacClaimCloseFs(base, occupant, false)
		whold := &BoundAside{fs: fs, scratch: scratch, held: hold.held, moved: true}

		err := whold.Unlink()
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "no longer names our claimed placeholder")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)), "the held object never moved")
		vacName := vacNameOf(t, base, "/out/w44-relswap")
		require.Equal(t, occupant, w38Read(t, base, vacName), "the foreign occupant of the draw is preserved")
	})
}

func newW44TerminalRemoveFailFs(base afero.Fs, err error, fail int, plantScratchOnFail bool) *hookFS {
	var armed atomic.Value
	var fails int
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, ".vac.") {
				if info, serr := base.Stat(newname); serr == nil && info.Size() > 0 {
					armed.Store(newname)
				}
			}
			return rerr
		},
		remove: func(name string) error {
			if name == armed.Load() && (fail < 0 || fails < fail) {
				fails++
				if plantScratchOnFail {
					scratch := name[:strings.Index(name, ".vac.")]
					if werr := afero.WriteFile(base, scratch, []byte("racer on the freed scratch"), 0o600); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.Remove(name)
		},
	}
}

func newW44TerminalRemoveEnoentFs(base afero.Fs) *hookFS {
	var armed atomic.Value
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, ".vac.") {
				if info, serr := base.Stat(newname); serr == nil && info.Size() > 0 {
					armed.Store(newname)
				}
			}
			return rerr
		},
		remove: func(name string) error {
			if name == armed.Load() {
				if rerr := base.Remove(name); rerr != nil {
					return rerr
				}
				return os.ErrNotExist
			}
			return base.Remove(name)
		},
	}
}

func newW44PlantOnUnlinkVacateRenameFs(base afero.Fs, scratch string, plant, plant2 []byte) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && oldname == scratch && strings.Contains(newname, ".vac.") {
				done = true
				if err := base.Remove(oldname); err != nil {
					return err
				}
				if err := afero.WriteFile(base, oldname, plant, 0o600); err != nil {
					return err
				}
				err := base.Rename(oldname, newname)
				if err == nil && plant2 != nil {
					if werr := afero.WriteFile(base, oldname, plant2, 0o600); werr != nil {
						return werr
					}
				}
				return err
			}
			return base.Rename(oldname, newname)
		},
	}
}

func newW44VanishVacAfterUnlinkVacateFs(base afero.Fs, scratch string) *hookFS {
	var done bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && !done && oldname == scratch && strings.Contains(newname, ".vac.") {
				done = true
				if rerr := base.Remove(newname); rerr != nil {
					return rerr
				}
			}
			return err
		},
	}
}
