package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/afero"
)

// ReadlinkNoFollow resolves the link OBJECT at name without following it, through the afero LinkReader seam (OsFs and wrappers that forward it).
func ReadlinkNoFollow(fs afero.Fs, name string) (target string, ok bool, err error) {
	lr, supported := fs.(afero.LinkReader)
	if !supported {
		return "", false, nil
	}
	target, err = lr.ReadlinkIfPossible(name)
	if err != nil {
		return "", true, err
	}
	return target, true, nil
}

func symlinkTargetsEqual(a, b string) bool {
	return a == b || filepath.Clean(a) == filepath.Clean(b)
}

func vacateLinkObjectNoReplace(fs afero.Fs, name, terminal string) error {
	if _, ok := fs.(*afero.OsFs); ok {
		return vacateLinkObjectOsFs(name, terminal)
	}
	return publishNoReplaceVirtual(fs, name, terminal)
}

// UnlinkSymlinkVerified removes the symlink object at name ONLY when it provably still carries the pinned readlink payload — the deterministic ownership certificate for a soft-link install (the expected target string is the whole payload a symlink can carry, so a readlink match authenticates the exact directory entry the install created; the install's creation time cannot exist at pin time, which is why no mtime/identity tuple participates — see models.DeleteEntry LinkTarget).
func UnlinkSymlinkVerified(fs afero.Fs, name, expectTarget string) error {
	terminal, termClaim, cerr := claimTakeAsideVacName(fs, name)
	if cerr != nil {
		return fmt.Errorf("reserve the bound symlink-unlink terminal for %s: %w", name, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(fs, terminal, termClaim); relErr != nil {
		return relErr
	}
	rewind := func(cause error) error {
		if back := vacateLinkObjectNoReplace(fs, terminal, name); back != nil {
			return errors.Join(cause, fmt.Errorf("%w: %s re-claimed or indeterminate — the terminal object stays recoverable at %s: %v", ErrTakeAsideRestoreFailed, name, terminal, back))
		}
		return cause
	}
	if moveErr := vacateLinkObjectNoReplace(fs, name, terminal); moveErr != nil {
		if errors.Is(moveErr, os.ErrNotExist) {
			return fmt.Errorf("%w: %s vanished under the bound symlink unlink", ErrTakeAsideVanished, name)
		}
		return fmt.Errorf("bound symlink-unlink vacate of %s onto %s refused — occupant preserved byte-intact: %w", name, terminal, moveErr)
	}
	term, terr := asideLstat(fs, terminal)
	switch {
	case errors.Is(terr, os.ErrNotExist):
		return fmt.Errorf("%w: %s (terminal %s empty after the vacate)", ErrTakeAsideVanished, name, terminal)
	case terr != nil:
		return rewind(fmt.Errorf("inspect the bound symlink-unlink terminal %s: %w", terminal, terr))
	case term.Mode()&os.ModeSymlink == 0:
		return rewind(fmt.Errorf("bound symlink-unlink terminal %s is not the pinned symlink object (mode %v) — occupant preserved (never unlinked): %w", terminal, term.Mode(), ErrTakeAsideForeign))
	}
	target, readable, rerr := ReadlinkNoFollow(fs, terminal)
	switch {
	case rerr != nil && errors.Is(rerr, os.ErrNotExist):
		return fmt.Errorf("%w: %s (terminal %s vanished at the readlink re-auth)", ErrTakeAsideVanished, name, terminal)
	case rerr != nil:
		return rewind(fmt.Errorf("readlink the bound symlink-unlink terminal %s: %w", terminal, rerr))
	case !readable:
		return rewind(fmt.Errorf("bound symlink-unlink terminal %s has no provable link model — retained: %w", terminal, ErrTakeAsideForeign))
	case !symlinkTargetsEqual(target, expectTarget):
		return rewind(fmt.Errorf("bound symlink-unlink terminal %s targets %q, not the pinned %q — foreign link preserved (never unlinked): %w", terminal, target, expectTarget, ErrTakeAsideForeign))
	}
	if rmErr := fs.Remove(terminal); rmErr != nil {
		if errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("%w: %s (terminal %s vanished under the unlink)", ErrTakeAsideVanished, name, terminal)
		}
		return rewind(fmt.Errorf("remove the bound symlink-unlink terminal %s: %w", terminal, rmErr))
	}
	return nil
}
