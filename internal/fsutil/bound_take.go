package fsutil

// Take-aside moves a verified object onto a reserved scratch name before a
// destructive pathname step so foreign bytes are never overwritten or unlinked:
//
//  1. The caller reserves scratch O_EXCL and captures its Claim identity.
//  2. TakeAside re-proves the reservation, vacates it no-replace to a fresh
//     crypto-claimed name, re-proves the vacated claim, publishes src onto
//     scratch no-replace, re-proves src at scratch via Prove, and drops the
//     vacated placeholder claim-bound.
//  3. BoundAside.Unlink vacates the proven object a second time onto a fresh
//     crypto-claimed terminal name, re-binds it there, and unlinks only the
//     terminal name.
//
// All compensations use PublishNoReplace so racing claimants stay byte-intact.

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// ErrTakeAsideForeign indicates a take-aside object or reservation failed its
// identity proof; the foreign occupant is preserved byte-intact.
var ErrTakeAsideForeign = errors.New("take-aside object failed the identity proof — foreign bytes preserved")

// ErrTakeAsideVanished indicates a take-aside scratch or vacated name was
// unexpectedly empty at a binding check (indeterminate, not a completed unlink).
var ErrTakeAsideVanished = errors.New("take-aside object vanished before its bound operation completed")

// ErrTakeAsideRestoreFailed indicates a no-replace compensation move could not
// restore src or scratch; the displaced object stays recoverable at its aside name.
var ErrTakeAsideRestoreFailed = errors.New("take-aside compensation could not restore the source name no-replace")

// TakeAsideSpec carries the inputs for one TakeAside call.
type TakeAsideSpec struct {
	// FS is the filesystem used for all lookups, moves, and removals.
	FS afero.Fs
	// Src is the path whose currently named object is taken aside.
	Src string
	// Scratch is the sibling name reserved O_EXCL by the caller.
	Scratch string
	// Claim is the scratch reservation's pre-close handle Stat, re-proven
	// before vacating scratch.
	Claim os.FileInfo
	// Prove verifies the object moved to Scratch matches what the caller
	// verified at Src; nil accepts it, errors are wrapped.
	Prove func(moved os.FileInfo) error
}

// asideLstat looks up name without following a final symlink when FS supports Lstater.
func asideLstat(fs afero.Fs, name string) (os.FileInfo, error) {
	if ls, ok := fs.(afero.Lstater); ok {
		info, _, err := ls.LstatIfPossible(name)
		return info, err
	}
	return fs.Stat(name)
}

// asideSameObject reports whether cur still names expect: regular non-symlink,
// matching dev/inode when both sides expose them, and matching size and mtime.
// Strong keys cannot ride a FileInfo wrapper because Go 1.27's os.SameFile
// type-asserts the concrete *os.fileStat.
func asideSameObject(cur, expect os.FileInfo) bool {
	if cur == nil || expect == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() {
		return false
	}
	if expectDev, expectIno, expectOK := boundObjectIdentity(expect); expectOK {
		if curDev, curIno, curOK := boundObjectIdentity(cur); curOK && (expectDev != curDev || expectIno != curIno) {
			return false
		}
	}
	return cur.Size() == expect.Size() && cur.ModTime().Equal(expect.ModTime())
}

// takeAsideVacClaimTries bounds vacated-name reservation retries on collision.
const takeAsideVacClaimTries = 64

// takeAsideVacRandReader supplies entropy for vacated-name tokens (overridable in tests).
var takeAsideVacRandReader io.Reader = cryptorand.Reader

// claimTakeAsideVacName reserves scratch+".vac."+token O_EXCL and returns its
// pre-close handle Stat. If Stat fails the file is retained because its identity
// is unproven; if Close fails it is released identity-bound.
func claimTakeAsideVacName(fs afero.Fs, scratch string) (string, os.FileInfo, error) {
	for attempt := 0; attempt < takeAsideVacClaimTries; attempt++ {
		var token [16]byte
		if _, err := io.ReadFull(takeAsideVacRandReader, token[:]); err != nil {
			return "", nil, fmt.Errorf("vacated-name token for %s: %w", scratch, err)
		}
		candidate := scratch + ".vac." + hex.EncodeToString(token[:])
		reservation, rerr := fs.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case rerr == nil:
			info, serr := reservation.Stat()
			if serr != nil {
				// Identity is unproven, so retain the file rather than risk removing foreign bytes.
				_ = reservation.Close()
				logging.Warnf("take-aside vacated reservation %s left in place — its identity could not be proven (%v); manual cleanup advised", candidate, serr)
				return "", nil, fmt.Errorf("stat take-aside vacated reservation %s: %w", candidate, serr)
			}
			if cerr := reservation.Close(); cerr != nil {
				// Identity was captured; release only if it still matches.
				if relErr := releaseTakeAsideVacClaim(fs, candidate, info); relErr != nil {
					logging.Warnf("take-aside vacated reservation %s close-failure cleanup refused — the occupant no longer provably names our claimed placeholder (%v); left byte-intact for manual cleanup", candidate, relErr)
				}
				return "", nil, fmt.Errorf("close take-aside vacated reservation %s: %w", candidate, cerr)
			}
			return candidate, info, nil
		case os.IsExist(rerr):
			continue
		default:
			return "", nil, fmt.Errorf("reserve take-aside vacated name %s: %w", candidate, rerr)
		}
	}
	return "", nil, fmt.Errorf("take-aside vacated names exhausted for %s after %d attempts", scratch, takeAsideVacClaimTries)
}

// releaseTakeAsideVacClaim removes the claimed vacated placeholder only if it
// still matches vacClaim, leaving any foreign swap byte-intact.
func releaseTakeAsideVacClaim(fs afero.Fs, vacName string, vacClaim os.FileInfo) error {
	// Re-bind twice at syscall adjacency (cannot call Unlink because Unlink calls back here).
	cur, lerr := asideLstat(fs, vacName)
	switch {
	case os.IsNotExist(lerr):
		return nil
	case lerr != nil:
		return fmt.Errorf("inspect the take-aside vacated claim %s before its release: %w", vacName, lerr)
	case !asideSameObject(cur, vacClaim):
		return fmt.Errorf("take-aside vacated claim %s no longer names our claimed placeholder — foreign bytes preserved: %w", vacName, ErrTakeAsideForeign)
	}
	repro, rerr := asideLstat(fs, vacName)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil
		}
		return fmt.Errorf("re-prove the vacated claim %s before its unlink: %w", vacName, rerr)
	}
	if !asideSameObject(repro, vacClaim) || !asideSameObject(repro, cur) {
		return fmt.Errorf("take-aside vacated claim %s changed identity between the proof and the unlink — foreign bytes preserved: %w", vacName, ErrTakeAsideForeign)
	}
	if rerr := fs.Remove(vacName); rerr != nil && !os.IsNotExist(rerr) {
		return fmt.Errorf("remove the take-aside vacated claim %s (verified ours twice at syscall adjacency): %w", vacName, rerr)
	}
	return nil
}

// dropVacatedReservation removes the vacated placeholder via UnlinkVerified
// after confirming it still matches claim; mismatches warn and leave it intact.
func dropVacatedReservation(fs afero.Fs, vacName string, claim os.FileInfo) {
	cur, lerr := asideLstat(fs, vacName)
	switch {
	case os.IsNotExist(lerr):
		return
	case lerr != nil || !asideSameObject(cur, claim):
		logging.Warnf("take-aside vacated reservation cleanup of %s refused — the occupant no longer provably names the claimed placeholder; left byte-intact for manual cleanup", vacName)
		return
	}
	// Route through UnlinkVerified to avoid a verify→Remove pathname swap window.
	if uerr := UnlinkVerified(fs, vacName, claim); uerr != nil {
		if errors.Is(uerr, ErrTakeAsideVanished) {
			return
		}
		logging.Warnf("take-aside vacated reservation %s could not be bound-unlinked after a successful take (%v) — occupant left byte-intact for manual cleanup", vacName, uerr)
	}
}

// dropClaimedReservation removes name only if it still matches claim.
func dropClaimedReservation(fs afero.Fs, name string, claim os.FileInfo) {
	if cur, lerr := asideLstat(fs, name); lerr == nil && asideSameObject(cur, claim) {
		_ = fs.Remove(name)
	}
}

// vacRestoreOrDrop moves vacName back onto scratch no-replace and drops the
// restored reservation claim-bound, joining ErrTakeAsideRestoreFailed on failure.
func vacRestoreOrDrop(fs afero.Fs, scratch, vacName string, claim os.FileInfo, err error) error {
	if back := PublishNoReplace(fs, vacName, scratch); back != nil {
		return errors.Join(err, fmt.Errorf("%w: scratch %s occupied or indeterminate — the vacated object stays recoverable at %s: %v", ErrTakeAsideRestoreFailed, scratch, vacName, back))
	}
	dropClaimedReservation(fs, scratch, claim)
	return err
}

// BoundAside holds a verified object at its scratch name until Unlink or Restore.
type BoundAside struct {
	fs      afero.Fs
	src     string
	scratch string
	held    os.FileInfo
	moved   bool
}

// Scratch returns the reserved scratch name.
func (h *BoundAside) Scratch() string { return h.scratch }

// TakeAside re-proves Scratch against Claim, vacates the reservation no-replace
// onto a fresh crypto-claimed name, publishes Src onto the freed Scratch
// no-replace, verifies the moved object with Prove, and drops the vacated
// placeholder claim-bound. All failure compensations move objects back
// no-replace, returning ErrTakeAsideForeign, ErrTakeAsideVanished, or joining
// ErrTakeAsideRestoreFailed without overwriting foreign occupants.
func TakeAside(spec TakeAsideSpec) (*BoundAside, error) {
	reservation, rerr := asideLstat(spec.FS, spec.Scratch)
	switch {
	case rerr != nil:
		return nil, fmt.Errorf("inspect take-aside reservation %s before the move: %w", spec.Scratch, rerr)
	case !asideSameObject(reservation, spec.Claim):
		return nil, fmt.Errorf("take-aside reservation %s no longer names the claimed placeholder — foreign reservation swap: %w", spec.Scratch, ErrTakeAsideForeign)
	}
	// Vacate the reservation itself no-replace so any swapped-in plant is preserved.
	vacName, vacClaim, cerr := claimTakeAsideVacName(spec.FS, spec.Scratch)
	if cerr != nil {
		dropClaimedReservation(spec.FS, spec.Scratch, spec.Claim)
		return nil, fmt.Errorf("reserve the take-aside vacated name for %s: %w", spec.Scratch, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(spec.FS, vacName, vacClaim); relErr != nil {
		dropClaimedReservation(spec.FS, spec.Scratch, spec.Claim)
		return nil, relErr
	}
	if vacErr := PublishNoReplace(spec.FS, spec.Scratch, vacName); vacErr != nil {
		if os.IsNotExist(vacErr) {
			return nil, fmt.Errorf("take-aside reservation %s vanished before its no-replace vacate: %w", spec.Scratch, vacErr)
		}
		dropClaimedReservation(spec.FS, spec.Scratch, spec.Claim)
		return nil, fmt.Errorf("take-aside vacate of the reservation %s onto %s refused — occupant preserved byte-intact: %w", spec.Scratch, vacName, vacErr)
	}
	vacated, verr := asideLstat(spec.FS, vacName)
	switch {
	case os.IsNotExist(verr):
		return nil, fmt.Errorf("%w: %s (vacated reservation empty at the post-vacate re-proof)", ErrTakeAsideVanished, vacName)
	case verr != nil:
		return nil, vacRestoreOrDrop(spec.FS, spec.Scratch, vacName, spec.Claim,
			fmt.Errorf("inspect the vacated reservation %s after the vacate: %w", vacName, verr))
	case !asideSameObject(vacated, spec.Claim):
		return nil, vacRestoreOrDrop(spec.FS, spec.Scratch, vacName, spec.Claim,
			fmt.Errorf("take-aside vacated a foreign plant from %s, not the claimed placeholder — plant preserved byte-intact: %w", spec.Scratch, ErrTakeAsideForeign))
	}
	if pubErr := PublishNoReplace(spec.FS, spec.Src, spec.Scratch); pubErr != nil {
		return nil, vacRestoreOrDrop(spec.FS, spec.Scratch, vacName, spec.Claim,
			fmt.Errorf("take-aside publish of %s onto the freed scratch %s refused — occupant preserved byte-intact: %w", spec.Src, spec.Scratch, pubErr))
	}
	hold := &BoundAside{fs: spec.FS, src: spec.Src, scratch: spec.Scratch, moved: true}
	moved, merr := asideLstat(spec.FS, spec.Scratch)
	switch {
	case os.IsNotExist(merr):
		hold.moved = false
		return nil, vacRestoreOrDrop(spec.FS, spec.Scratch, vacName, spec.Claim,
			fmt.Errorf("%w: %s (scratch empty at the post-move re-proof)", ErrTakeAsideVanished, spec.Scratch))
	case merr != nil:
		return nil, hold.restoreOrJoinVac(vacName, spec.Claim, fmt.Errorf("inspect take-aside object %s after the move: %w", spec.Scratch, merr))
	}
	if perr := spec.Prove(moved); perr != nil {
		return nil, hold.restoreOrJoinVac(vacName, spec.Claim, fmt.Errorf("take-aside object at %s failed the identity proof: %w", spec.Scratch, perr))
	}
	dropVacatedReservation(spec.FS, vacName, spec.Claim)
	hold.held = moved
	return hold, nil
}

func (h *BoundAside) restoreOrJoin(err error) error {
	if rerr := h.Restore(); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

func (h *BoundAside) restoreOrJoinVac(vacName string, claim os.FileInfo, err error) error {
	return vacRestoreOrDrop(h.fs, h.scratch, vacName, claim, h.restoreOrJoin(err))
}

// Restore moves the taken-aside object back onto src via PublishNoReplace,
// returning ErrTakeAsideRestoreFailed on failure. Idempotent once restored or unlinked.
func (h *BoundAside) Restore() error {
	if !h.moved {
		return nil
	}
	if back := PublishNoReplace(h.fs, h.scratch, h.src); back != nil {
		return fmt.Errorf("%w: %s stays recoverable at scratch %s: %v", ErrTakeAsideRestoreFailed, h.src, h.scratch, back)
	}
	h.moved = false
	return nil
}

// Unlink removes the proven held object by vacating it onto a fresh
// crypto-claimed terminal name, re-binding it there, and unlinking only the
// terminal name (closing the scratch verify→Remove window). ENOENT counts as
// success because the object is already gone; foreign substitutions or failed
// removes rewind to scratch no-replace without unlinking anything.
func (h *BoundAside) Unlink() error {
	if !h.moved || h.held == nil {
		return nil
	}
	cur, lerr := asideLstat(h.fs, h.scratch)
	switch {
	case os.IsNotExist(lerr):
		h.moved = false
		return nil
	case lerr != nil:
		return fmt.Errorf("inspect take-aside object %s at the unlink: %w", h.scratch, lerr)
	case !asideSameObject(cur, h.held):
		return fmt.Errorf("take-aside object %s no longer names the verified object at the unlink: %w", h.scratch, ErrTakeAsideForeign)
	}
	vacName, vacClaim, cerr := claimTakeAsideVacName(h.fs, h.scratch)
	if cerr != nil {
		return fmt.Errorf("reserve the bound unlink's terminal name for %s: %w", h.scratch, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(h.fs, vacName, vacClaim); relErr != nil {
		return relErr
	}
	if pubErr := PublishNoReplace(h.fs, h.scratch, vacName); pubErr != nil {
		// Treat ErrPublishCompleted as refusal: hard-link fallback may leave both names linked.
		return fmt.Errorf("bound unlink's terminal vacate of %s onto %s refused — every occupant preserved byte-intact: %w", h.scratch, vacName, pubErr)
	}
	terminal, terr := asideLstat(h.fs, vacName)
	switch {
	case os.IsNotExist(terr):
		h.moved = false
		return nil
	case terr != nil:
		return h.rerideTerminal(vacName, fmt.Errorf("inspect the bound unlink's terminal object %s: %w", vacName, terr))
	case !asideSameObject(terminal, h.held):
		return h.rerideTerminal(vacName, fmt.Errorf("bound unlink's terminal vacate moved a substituted occupant from %s (never unlinked): %w", h.scratch, ErrTakeAsideForeign))
	}
	if rerr := h.fs.Remove(vacName); rerr != nil {
		if os.IsNotExist(rerr) {
			h.moved = false
			return nil
		}
		return h.rerideTerminal(vacName, fmt.Errorf("remove the bound unlink's verified terminal object %s: %w", vacName, rerr))
	}
	h.moved = false
	return nil
}

// rerideTerminal rewinds the terminal object back onto scratch no-replace;
// on refusal it joins ErrTakeAsideRestoreFailed and marks the hold unmoved.
func (h *BoundAside) rerideTerminal(vacName string, err error) error {
	if back := PublishNoReplace(h.fs, vacName, h.scratch); back != nil {
		h.moved = false
		return errors.Join(err, fmt.Errorf("%w: scratch %s re-claimed or indeterminate — the terminal object stays recoverable at %s: %v", ErrTakeAsideRestoreFailed, h.scratch, vacName, back))
	}
	return err
}

// UnlinkVerified removes name only after vacating it no-replace to a fresh
// crypto-claimed terminal sibling and re-binding it against verified. ENOENT
// returns ErrTakeAsideVanished, mismatches return ErrTakeAsideForeign, and
// failed rewinds join ErrTakeAsideRestoreFailed.
func UnlinkVerified(fs afero.Fs, name string, verified os.FileInfo) error {
	terminal, termClaim, cerr := claimTakeAsideVacName(fs, name)
	if cerr != nil {
		return fmt.Errorf("reserve the bound-unlink terminal for %s: %w", name, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(fs, terminal, termClaim); relErr != nil {
		return relErr
	}
	if moveErr := PublishNoReplace(fs, name, terminal); moveErr != nil {
		if os.IsNotExist(moveErr) {
			return fmt.Errorf("%w: %s vanished under the bound unlink", ErrTakeAsideVanished, name)
		}
		return fmt.Errorf("bound-unlink vacate of %s onto %s refused — occupant preserved byte-intact: %w", name, terminal, moveErr)
	}
	term, terr := asideLstat(fs, terminal)
	switch {
	case os.IsNotExist(terr):
		return fmt.Errorf("%w: %s (terminal %s empty after the vacate)", ErrTakeAsideVanished, name, terminal)
	case terr != nil:
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("inspect the bound-unlink terminal %s: %w", terminal, terr))
	case !asideSameObject(term, verified):
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("bound-unlink terminal %s names a foreign object, not the verified one — foreign bytes preserved (never unlinked): %w", terminal, ErrTakeAsideForeign))
	}
	if rerr := fs.Remove(terminal); rerr != nil {
		if os.IsNotExist(rerr) {
			return fmt.Errorf("%w: %s (terminal %s vanished under the unlink)", ErrTakeAsideVanished, name, terminal)
		}
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("remove the bound-unlink terminal %s: %w", terminal, rerr))
	}
	return nil
}

// UnlinkVerifiedInstall is UnlinkVerified for identities whose publish carried
// a strong kernel key.
func UnlinkVerifiedInstall(fs afero.Fs, name string, verified *BoundInstallIdentity) error {
	if verified == nil || verified.FileInfo() == nil {
		return fmt.Errorf("bound install unlink of %s requires the identity its publish produced", name)
	}
	terminal, termClaim, cerr := claimTakeAsideVacName(fs, name)
	if cerr != nil {
		return fmt.Errorf("reserve the bound-unlink terminal for %s: %w", name, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(fs, terminal, termClaim); relErr != nil {
		return relErr
	}
	if moveErr := PublishNoReplace(fs, name, terminal); moveErr != nil {
		if os.IsNotExist(moveErr) {
			return fmt.Errorf("%w: %s vanished under the bound unlink", ErrTakeAsideVanished, name)
		}
		return fmt.Errorf("bound-unlink vacate of %s onto %s refused — occupant preserved byte-intact: %w", name, terminal, moveErr)
	}
	term, terr := asideLstat(fs, terminal)
	switch {
	case os.IsNotExist(terr):
		return fmt.Errorf("%w: %s (terminal %s empty after the vacate)", ErrTakeAsideVanished, name, terminal)
	case terr != nil:
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("inspect the bound-unlink terminal %s: %w", terminal, terr))
	}
	same, serr := sameBoundInstallObject(fs, terminal, term, verified)
	if serr != nil {
		return rerideBoundUnlink(fs, terminal, name, serr)
	}
	if !same {
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("bound-unlink terminal %s names a foreign object, not the verified one — foreign bytes preserved (never unlinked): %w", terminal, ErrTakeAsideForeign))
	}
	if rerr := fs.Remove(terminal); rerr != nil {
		if os.IsNotExist(rerr) {
			return fmt.Errorf("%w: %s (terminal %s vanished under the unlink)", ErrTakeAsideVanished, name, terminal)
		}
		return rerideBoundUnlink(fs, terminal, name, fmt.Errorf("remove the bound-unlink terminal %s: %w", terminal, rerr))
	}
	return nil
}

// ObserveVerifiedInstall confirms name still addresses the object a verified
// publish installed. Absence or indeterminate lookup returns ErrPublishCompleted
// (inconclusive, never silently uninstalled); non-regular or diverging occupants
// join ErrPublishSuccessorUnproven and ErrPublishCompleted so callers retain
// the occupant without adopting or arming rollback against it.
func ObserveVerifiedInstall(fs afero.Fs, name string, installed *BoundInstallIdentity) (os.FileInfo, error) {
	if installed == nil || installed.FileInfo() == nil && installed.LinkTarget() == "" {
		return nil, fmt.Errorf("bound install observation of %s requires the identity its publish produced", name)
	}
	cur, err := asideLstat(fs, name)
	switch {
	case os.IsNotExist(err):
		return nil, fmt.Errorf("%w: bound install observation of %s found no entry — the publish proved an install, so an absent name can never be adopted or quietly uninstalled", ErrPublishCompleted, name)
	case err != nil || cur == nil:
		return nil, errors.Join(ErrPublishCompleted, fmt.Errorf("bound install observation of %s is indeterminate (%v) — the destination cannot be proven to name the installed object", name, err), err)
	}
	if target := installed.LinkTarget(); target != "" {
		if cur.Mode()&os.ModeSymlink == 0 {
			return nil, errors.Join(ErrPublishCompleted, ErrPublishSuccessorUnproven, fmt.Errorf("bound link install observation of %s found a non-link successor", name))
		}
		reader, ok := fs.(afero.LinkReader)
		if !ok {
			return nil, fmt.Errorf("%w: filesystem cannot verify installed link %s", ErrPublishCompleted, name)
		}
		currentTarget, readErr := reader.ReadlinkIfPossible(name)
		if readErr != nil {
			return nil, fmt.Errorf("%w: read installed link %s: %w", ErrPublishCompleted, name, readErr)
		}
		if currentTarget != target {
			return nil, errors.Join(ErrPublishCompleted, ErrPublishSuccessorUnproven, fmt.Errorf("bound link install observation of %s found a different link target", name))
		}
		return cur, nil
	}
	if cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() {
		// Reject non-regular occupants so unbound confirmation cannot adopt or unlink a planted link.
		return nil, errors.Join(
			fmt.Errorf("%w: %s no longer names a regular-file object of this operation's install (mode %v) — the occupant is an explicitly unproven successor, retained byte-intact (never adopted as installed output)", ErrPublishSuccessorUnproven, name, cur.Mode()),
			fmt.Errorf("%w: this operation's own installed bytes may still stand elsewhere under another name", ErrPublishCompleted),
		)
	}
	same, serr := sameBoundInstallObject(fs, name, cur, installed)
	if serr != nil {
		return nil, serr
	}
	if !same {
		return nil, errors.Join(
			fmt.Errorf("%w: %s no longer provably names the object this operation installed — the regular-file occupant is an explicitly unproven successor, retained byte-intact (never adopted as installed output)", ErrPublishSuccessorUnproven, name),
			fmt.Errorf("%w: this operation's own installed bytes may still stand elsewhere under another name", ErrPublishCompleted),
		)
	}
	return cur, nil
}

func sameBoundInstallObject(fs afero.Fs, name string, cur os.FileInfo, installed *BoundInstallIdentity, opened ...afero.File) (bool, error) {
	if cur == nil || installed == nil || installed.FileInfo() == nil || cur.Mode()&os.ModeSymlink != 0 || !cur.Mode().IsRegular() {
		return false, nil
	}
	expectDevice, expectInode, expectOK := installed.strongIdentity()
	if !expectOK {
		return asideSameObject(cur, installed.FileInfo()), nil
	}
	curDevice, curInode, curOK := BoundObjectIdentity(fs, name, cur)
	if len(opened) > 0 {
		curDevice, curInode, curOK = streamedHandleIdentity(opened[0], cur)
	}
	if !curOK {
		return false, fmt.Errorf("%w: bound install observation of %s cannot re-derive the strong identity required by PRRT_kwDORn9KaM6qJY2k", ErrPublishCompleted, name)
	}
	if curDevice != expectDevice || curInode != expectInode {
		return false, nil
	}
	info := installed.FileInfo()
	return cur.Size() == info.Size() && cur.ModTime().Equal(info.ModTime()), nil
}

// rerideBoundUnlink rewinds terminal back onto name no-replace after a doubt
// leg, joining ErrTakeAsideRestoreFailed if the rewind fails.
func rerideBoundUnlink(fs afero.Fs, terminal, name string, err error) error {
	if back := PublishNoReplace(fs, terminal, name); back != nil {
		return errors.Join(err, fmt.Errorf("%w: %s re-claimed or indeterminate — the terminal object stays recoverable at %s: %v", ErrTakeAsideRestoreFailed, name, terminal, back))
	}
	return err
}
