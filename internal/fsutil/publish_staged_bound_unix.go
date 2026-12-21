//go:build !windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// publishStagedBoundOS is PublishStagedBound's POSIX implementation. It keeps
// the staged handle open across publish, verifies staged identity pre-publish
// and dest identity post-publish via Lstat, refuses name-based timestamp
// fallback on ENOSYS, preserves post-publish occupants and collision winners
// byte-intact, and restages from the open handle only when dest vanished.
func publishStagedBoundOS(p StagedPublish) (os.FileInfo, error) {
	staged, fh := p.Staged, p.Handle
	of, _ := osStagingHandle(p.FS, fh)
	for attempt := 0; ; attempt++ {
		handleInfo, verr := stagedIdentityProof(p.FS, staged, fh)
		if verr != nil {
			_ = fh.Close()
			return nil, fmt.Errorf("%w: %w", ErrPublishStagedVerify, verr)
		}
		var deferredTimesErr error
		if p.ApplyTimes {
			if terr := stagedHandleChtimes(of.Fd(), p.Atime, p.Mtime); terr != nil {
				if !errors.Is(terr, syscall.ENOSYS) {
					_ = fh.Close()
					return nil, &StagingTimesError{Staged: staged, Err: terr}
				}
				// No fd-scoped times primitive on this platform; skip times instead
				// of calling Chtimes by pathname (which could chase a planted substitute).
				deferredTimesErr = terr
			}
		}
		if pubErr := p.Publish(p.FS, staged, p.Dest); pubErr != nil {
			// Surface publish refusals (including ErrPublishCollision) verbatim;
			// never displace a winner that claimed dest first.
			_ = fh.Close()
			return nil, pubErr
		}
		destInfo, lerr := publishStagedBoundDestLstat(p.Dest)
		switch {
		case lerr == nil && os.SameFile(handleInfo, destInfo):
			_ = fh.Close()
			if deferredTimesErr != nil {
				// Return destInfo with ErrPublishCompleted so callers run revalidation.
				return destInfo, fmt.Errorf("staged times for %s never applied — no fd-scoped times primitive on this platform and the name-based fallback is refused (its check/apply window could chase a planted substitute); the destination carries the published bytes: %w: %w", p.Dest, deferredTimesErr, ErrPublishCompleted)
			}
			return destInfo, nil
		case lerr != nil && !os.IsNotExist(lerr):
			_ = fh.Close()
			return nil, fmt.Errorf("post-publish publish reverify of %s: %w: %w", p.Dest, lerr, ErrPublishStagedIdentityBreak)
		}
		if !os.IsNotExist(lerr) && p.NoReplace {
			// Never unlink a post-publish occupant; restage only if it vanished.
			_, oerr := publishStagedBoundDestLstat(p.Dest)
			switch {
			case os.IsNotExist(oerr):
			case oerr != nil:
				_ = fh.Close()
				return nil, fmt.Errorf("post-publish occupant binding lookup of %s: %w: %w", p.Dest, oerr, ErrPublishStagedIdentityBreak)
			default:
				_ = fh.Close()
				return nil, fmt.Errorf("%w at %s — post-publish occupant preserved, recovery refused (no evidence tied it to pre-publish obstruction; re-stage from handle never attempted over unverified foreign bytes): %w", ErrPublishStagedForeignOccupant, p.Dest, ErrPublishStagedIdentityBreak)
			}
		}
		if attempt+1 >= PublishStagedBoundAttempts {
			_ = fh.Close()
			return nil, fmt.Errorf("%w after %d attempts for %s: %w", ErrPublishStagedExhausted, PublishStagedBoundAttempts, p.Dest, ErrPublishStagedIdentityBreak)
		}
		newStaged, newFh, serr := createExclusiveStagingFile(p.FS, p.Dest, p.Suffix, p.NextOrdinal(), handleInfo.Mode().Perm(), p.ModeBestEffort)
		if serr != nil {
			_ = fh.Close()
			return nil, fmt.Errorf("re-stage substituted staged file for %s: %w: %w", p.Dest, serr, ErrPublishStagedIdentityBreak)
		}
		if rerr := publishStagedBoundRestream(fh, newFh); rerr != nil {
			DiscardFailedExclusiveStaging(p.FS, newStaged, newFh)
			_ = fh.Close()
			return nil, fmt.Errorf("re-stage substituted bytes for %s: %w: %w", p.Dest, rerr, ErrPublishStagedIdentityBreak)
		}
		RestoreStagingOwnership(p.FS, newFh, handleInfo)
		_ = fh.Close()
		staged, fh = newStaged, newFh
		of, _ = osStagingHandle(p.FS, fh)
	}
}
