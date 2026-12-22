package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/config"
)

// LinkFunc creates a hard link from oldname to newname — os.Link's exact shape.
type LinkFunc func(oldname, newname string) error

// LinkFileNoReplaceVerifiedInstall installs a verified no-replace hard link and returns its bound install identity.
func LinkFileNoReplaceVerifiedInstall(fs afero.Fs, src, dst string, link LinkFunc, proof VerifiedSourceProof) (*BoundInstallIdentity, error) {
	if proof == nil {
		return nil, link(src, dst)
	}
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return nil, err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return nil, fmt.Errorf("verified link: create destination directory: %w", err)
	}
	srcFile, err := openVerifiedSource(fs, src)
	if err != nil {
		return nil, fmt.Errorf("verified link: open source %s: %w", src, err)
	}
	defer func() { _ = srcFile.Close() }()
	srcInfo, statErr := srcFile.Stat()
	if statErr != nil {
		return nil, fmt.Errorf("verified link: inspect the open source handle %s: %w", src, statErr)
	}
	if perr := proof(src, srcInfo); perr != nil {
		return nil, fmt.Errorf("verified link: the open source handle failed its admission proof (%w): %w", ErrTakeAsideForeign, perr)
	}
	srcDevice, srcInode, srcOK := streamedHandleIdentity(srcFile, srcInfo)
	if lerr := link(src, dst); lerr != nil {
		return nil, lerr
	}
	dstInfo, dstErr := asideLstat(fs, dst)
	switch {
	case errors.Is(dstErr, os.ErrNotExist):
		return nil, fmt.Errorf("verified link: the installed entry %s vanished before its identity proof: %w", dst, dstErr)
	case dstErr != nil:
		return nil, fmt.Errorf("%w: verified link: the installed entry %s could not be re-proven (%v) — the publish may stand at the destination", ErrPublishCompleted, dst, dstErr)
	}
	if perr := proof(dst, dstInfo); perr != nil {
		admitted := newBoundInstallIdentity(srcInfo, srcDevice, srcInode, srcOK)
		same, identityErr := sameBoundInstallObject(fs, dst, dstInfo, admitted)
		if !same || identityErr != nil {
			return nil, errors.Join(
				fmt.Errorf("verified link: the installed entry %s failed its admission proof (%w): %w", dst, ErrTakeAsideForeign, perr),
				fmt.Errorf("%w: %s no longer provably names the object the link operation installed — the unproven entry is retained byte-intact (never bound-unlinked against its own current identity)", ErrPublishCompleted, dst),
				fmt.Errorf("%w: the occupant at %s must be retained, never observed as this operation's installed output", ErrPublishSuccessorUnproven, dst),
			)
		}
		if rmErr := UnlinkVerifiedInstall(fs, dst, admitted); rmErr != nil {
			return nil, errors.Join(
				fmt.Errorf("verified link: the installed entry %s failed its admission proof (%w): %w", dst, ErrTakeAsideForeign, perr),
				fmt.Errorf("%w: the rejected install could not be bound-unlinked and stays recoverable at %s: %v", ErrPublishCompleted, dst, rmErr),
			)
		}
		return nil, fmt.Errorf("verified link: the installed entry %s failed its admission proof — the rejected install was unlinked (%w): %w", dst, ErrTakeAsideForeign, perr)
	}
	return newBoundInstallIdentity(dstInfo, srcDevice, srcInode, srcOK), nil
}
