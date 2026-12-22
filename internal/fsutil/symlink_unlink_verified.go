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

// UnlinkSymlinkVerified removes the symlink object at name only when it provably still carries the pinned readlink payload.
func UnlinkSymlinkVerified(fs afero.Fs, name, expectTarget string) error {
	return unlinkVacatedVerified(fs, name, "bound symlink-unlink", "occupant preserved byte-intact", vacateLinkObjectNoReplace, func(terminal string, term os.FileInfo) error {
		if term.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("bound symlink-unlink terminal %s is not the pinned symlink object (mode %v) — occupant preserved (never unlinked): %w", terminal, term.Mode(), ErrTakeAsideForeign)
		}
		target, readable, rerr := ReadlinkNoFollow(fs, terminal)
		switch {
		case rerr != nil && errors.Is(rerr, os.ErrNotExist):
			return fmt.Errorf("%w: %s (terminal %s vanished at the readlink re-auth)", ErrTakeAsideVanished, name, terminal)
		case rerr != nil:
			return fmt.Errorf("readlink the bound symlink-unlink terminal %s: %w", terminal, rerr)
		case !readable:
			return fmt.Errorf("bound symlink-unlink terminal %s has no provable link model — retained: %w", terminal, ErrTakeAsideForeign)
		case !symlinkTargetsEqual(target, expectTarget):
			return fmt.Errorf("bound symlink-unlink terminal %s targets %q, not the pinned %q — foreign link preserved (never unlinked): %w", terminal, target, expectTarget, ErrTakeAsideForeign)
		}
		return nil
	})
}
