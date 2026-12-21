package fsutil

// POSTER-WRITE-HARDENING wave-43 (codex P2, PR#215) — the conditional
// take-aside handoff inside TakeAside (bound_take.go): the reservation
// re-proof is no longer followed by a replace-aware rename of src; the
// reservation ITSELF vacates onto a fresh claimed vacated name NO-REPLACE,
// the vacated object re-proves against the claim identity, and src publishes
// onto the provably-free scratch name NO-REPLACE. These legs replay a plant
// in every window the wave-38 construction left open (verify→vacate,
// vacate→publish, publish→cleanup), the claim/claim-release wedge legs, the
// vacate wedge legs (vanished, collision, indeterminate), and the
// compensation residue discipline (ride-back NO-REPLACE + re-proven drop).
//
// Lookup vocabulary (Stat calls on the wrapper filesystems; claim handle
// Stats bypass the wrappers): scratch #1 = reservation re-proof, #2 =
// publish classification, #3 = post-move re-proof, #4 = the bound unlink;
// vac #1 = claim-release verify, #2 = the release's unlink-adjacent
// re-proof (wave-58 dual-reproof), #3 = vacate classification, #4 =
// post-vacate identity re-proof, #5 = success-path cleanup binding.
// Windows that must survive further ordinal shifts are scripted
// STRUCTURALLY (the release's own unlink, rename arming, claim close), not
// by counting lookups.

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// w43VacNames lists the vacated-name residue (".vac." siblings) in dir.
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

	t.Run("entropy wedge refuses before anything relocates", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-entropy")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 entropy wedged")
		prev := takeAsideVacRandReader
		takeAsideVacRandReader = &w43FailReader{err: sentinel}
		t.Cleanup(func() { takeAsideVacRandReader = prev })

		hold, err := TakeAside(TakeAsideSpec{FS: base, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "reserve the take-aside vacated name")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "the still-claimed reservation was dropped re-proven")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
	})

	t.Run("claim collision re-draws and the take proceeds", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimrace")
		srcInfo, _ := base.Stat(src)
		fs, claims := newW43VacClaimOpenFailFs(base, os.ErrExist, 1)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err, "the first draw collided with a racer; the re-draw claimed")
		require.NoError(t, hold.Unlink())
		require.EqualValues(t, 1, *claims, "exactly one lost draw")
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

	t.Run("claim open hard error refuses", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-claimerr")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 claim open wedged")
		fs, _ := newW43VacClaimOpenFailFs(base, sentinel, 1)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "reserve take-aside vacated name")
		require.Equal(t, "journal bytes", string(w38Read(t, base, src)))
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

	t.Run("wedged release unlink refuses with our placeholder retained", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-relfail")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 release unlink wedged")
		fs := newW43VacRemoveFailFs(base, sentinel, 1)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "remove the take-aside vacated claim")
		vacNames := w43VacNames(t, base, "/out/w43-relfail")
		require.Len(t, vacNames, 1, "our own placeholder is retained when its verified unlink wedges")
		info, serr := base.Stat("/out/w43-relfail/" + vacNames[0])
		require.NoError(t, serr)
		require.Zero(t, info.Size())
		_, serr = base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "the still-claimed reservation was dropped re-proven")
	})

	t.Run("indeterminate release lookup refuses before anything relocates", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-relindet")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 release lookup wedged")
		fs := newW43FailNthVacStatFs(base, 1, sentinel)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.Nil(t, hold)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "inspect the take-aside vacated claim")
		_, serr := base.Stat(scratch)
		require.ErrorIs(t, serr, os.ErrNotExist, "nothing relocated — the reservation was dropped re-proven")
		require.Len(t, w43VacNames(t, base, "/out/w43-relindet"), 1, "our placeholder retained")
	})

	// Wave-58 (codex P2): the claim release dual-reproves — the head verify,
	// then a second identity pin at syscall adjacency to the unlink — so the
	// legs below replay a racer inside THAT added verify→re-proof window.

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

// Wave-r19 (codex P2, PR#215 finding F1): the close-failure leg binds the
// cleanup to the captured identity (releaseTakeAsideVacClaim — SameFile at
// unlink adjacency, retain on doubt, never a pathname Remove). A foreign plant
// swapped onto the candidate at Close is refused by the identity-bound release
// and retained byte-intact; the close error still surfaces.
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
	// The foreign plant is retained at the candidate name byte-intact — the
	// identity-bound release never unlinked an unproven occupant.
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

	t.Run("wedged cleanup unlink keeps our placeholder and the take stands", func(t *testing.T) {
		base := afero.NewMemMapFs()
		src, scratch, claim := w38TakeFixture(t, base, "/out/w43-cleanfail")
		srcInfo, _ := base.Stat(src)
		sentinel := errors.New("w43 cleanup unlink wedged")
		fs := newW43VacRemoveFailFs(base, sentinel, 3)

		hold, err := TakeAside(TakeAsideSpec{FS: fs, Src: src, Scratch: scratch, Claim: claim, Prove: w38SameProve(srcInfo)})
		require.NoError(t, err, "the cleanup wedge is warn-only — the take stands")
		require.Equal(t, "journal bytes", string(w38Read(t, base, scratch)))
		vacNames := w43VacNames(t, base, "/out/w43-cleanfail")
		require.Len(t, vacNames, 1, "our inert placeholder lingers for manual cleanup")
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

// vacNameOf returns the single vacated sibling name in dir.
func vacNameOf(t *testing.T, fs afero.Fs, dir string) string {
	t.Helper()
	names := w43VacNames(t, fs, dir)
	require.Len(t, names, 1)
	return dir + "/" + names[0]
}

// --- wedge doubles ---------------------------------------------------------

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

// w43FailReader wedges the vacated-name entropy draw.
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

func newW43VacRemoveFailFs(base afero.Fs, err error, failAt int) *hookFS {
	var calls int
	return &hookFS{
		Fs: base,
		remove: func(name string) error {
			if strings.Contains(name, ".vac.") {
				calls++
				if calls == failAt {
					return err
				}
			}
			return base.Remove(name)
		},
	}
}
