package fsutil

import (
	"errors"
	"fmt"

	"github.com/spf13/afero"
)

// ErrReplaceUnsupported classifies a VIRTUAL (non-OsFs) filesystem's refusal of the rename-over step on platforms whose abstract rename cannot express atomic replace (Windows MoveFileW semantics).
var ErrReplaceUnsupported = errors.New("replace existing destination unsupported")

// RenameDestReplaced performs one bare fs.Rename exactly as the caller's existing inline replace-publish does (syscall-for-syscall identical — no MoveFileEx substitution on Windows, no semantics drift) and reports, publish-bound ONE SYSCALL ahead of the rename, whether the publish displaced an occupied destination that does not alias the source's own object (PR #249 codex P2).
func RenameDestReplaced(fs afero.Fs, src, dst string) (destReplaced bool, err error) {
	srcInfo := publishProbeIdentity(fs, src)
	occupied := publishDisplacesForeign(fs, dst, srcInfo)
	return occupied, fs.Rename(src, dst)
}

//nolint:unused // wired in the windows-tagged ReplaceFile (replacefile_windows.go); host-GOOS lint cannot see the cross-platform use.
func replaceFileVirtualFallback(fs afero.Fs, src, dst string) error {
	if err := fs.Rename(src, dst); err != nil {
		return fmt.Errorf("%w: %w", ErrReplaceUnsupported, err)
	}
	return nil
}
