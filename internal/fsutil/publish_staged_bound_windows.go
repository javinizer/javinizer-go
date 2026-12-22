//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func publishStagedBoundOS(p StagedPublish) (os.FileInfo, error) {
	of, _ := osStagingHandle(p.FS, p.Handle)
	handleInfo, verr := stagedIdentityProof(p.FS, p.Staged, p.Handle)
	if verr != nil {
		_ = p.Handle.Close()
		return nil, fmt.Errorf("%w: %w", ErrPublishStagedVerify, verr)
	}
	if p.ApplyTimes {
		if terr := stagedHandleChtimes(of.Fd(), p.Atime, p.Mtime); terr != nil {
			if !errors.Is(terr, syscall.ENOSYS) {
				_ = p.Handle.Close()
				return nil, &StagingTimesError{Staged: p.Staged, Err: terr}
			}
		}
	}
	if cerr := p.Handle.Close(); cerr != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrPublishStagedClose, p.Staged, cerr)
	}
	if pubErr := p.Publish(p.FS, p.Staged, p.Dest); pubErr != nil {
		return nil, pubErr
	}
	destInfo, lerr := publishStagedBoundDestLstat(p.Dest)
	switch {
	case lerr == nil && os.SameFile(handleInfo, destInfo):
		return destInfo, nil
	case lerr != nil && !os.IsNotExist(lerr):
		return nil, fmt.Errorf("post-publish reverify of %s: %w: %w", p.Dest, lerr, ErrPublishStagedIdentityBreak)
	case lerr == nil && p.NoReplace:
		_, oerr := publishStagedBoundDestLstat(p.Dest)
		switch {
		case oerr != nil && !os.IsNotExist(oerr):
			return nil, fmt.Errorf("post-publish occupant binding lookup of %s: %w: %w", p.Dest, oerr, ErrPublishStagedIdentityBreak)
		default:
			return nil, fmt.Errorf("%w at %s — publish of %s installed a substituted name; post-publish occupant preserved (never displaced): %w", ErrPublishStagedForeignOccupant, p.Dest, p.Staged, ErrPublishStagedIdentityBreak)
		}
	default:
		return nil, fmt.Errorf("publish of %s installed a substituted name: %w", p.Staged, ErrPublishStagedIdentityBreak)
	}
}
