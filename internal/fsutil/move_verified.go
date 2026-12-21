package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/config"
)

// VerifiedSourceProof validates a freshly inspected source object against the
// caller's admitted identity before a verified publish consumes it.
type VerifiedSourceProof func(path string, info os.FileInfo) error

// MoveFileNoReplaceVerified moves src to dst without replacement while binding
// consumption to proof via a take-aside claim name (and handle pinning on EXDEV).
// A nil proof preserves MoveFileNoReplace's by-name behavior.
func MoveFileNoReplaceVerified(fs afero.Fs, src, dst string, proof VerifiedSourceProof) error {
	_, err := MoveFileNoReplaceVerifiedMode(fs, src, dst, proof, stagingFileMode())
	return err
}

// MoveFileNoReplaceVerifiedMode is MoveFileNoReplaceVerified with an explicit
// staging mode for cross-device copies and returns the installed object identity.
func MoveFileNoReplaceVerifiedMode(fs afero.Fs, src, dst string, proof VerifiedSourceProof, mode os.FileMode) (*BoundInstallIdentity, error) {
	if proof == nil {
		return nil, MoveFileNoReplace(fs, src, dst)
	}
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return nil, err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return nil, fmt.Errorf("verified move: create destination directory: %w", err)
	}
	claimName, claimClaim, cerr := claimTakeAsideVacName(fs, src)
	if cerr != nil {
		return nil, fmt.Errorf("verified move: reserve the source claim name for %s: %w", src, cerr)
	}
	if relErr := releaseTakeAsideVacClaim(fs, claimName, claimClaim); relErr != nil {
		return nil, fmt.Errorf("verified move: free the source claim name for %s: %w", src, relErr)
	}
	restoreClaim := func(cause error) error {
		// Restore no-replace so a racer re-claiming src is never clobbered.
		if back := PublishNoReplace(fs, claimName, src); back != nil {
			return errors.Join(cause, fmt.Errorf("%w: %s stays recoverable at claim %s: %v", ErrTakeAsideRestoreFailed, src, claimName, back))
		}
		return cause
	}
	if takeErr := PublishNoReplace(fs, src, claimName); takeErr != nil {
		if errors.Is(takeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: verified move source %s vanished under the claim take", ErrTakeAsideVanished, src)
		}
		if PublishCompleted(takeErr) && !PublishRefusal(takeErr) {
			// Strip ErrPublishCompleted because this internal hop never reached dst.
			return nil, fmt.Errorf("verified move: claim take of %s refused — nothing reached the destination (any residue recoverable at the claim name): %v", src, takeErr)
		}
		return nil, fmt.Errorf("verified move: claim take of %s refused — nothing relocated: %w", src, takeErr)
	}
	claimInfo, statErr := asideLstat(fs, claimName)
	switch {
	case errors.Is(statErr, os.ErrNotExist):
		return nil, fmt.Errorf("%w: verified move claim %s empty at the post-take re-proof", ErrTakeAsideVanished, claimName)
	case statErr != nil:
		return nil, restoreClaim(fmt.Errorf("verified move: inspect the taken claim %s: %w", claimName, statErr))
	}
	if perr := proof(claimName, claimInfo); perr != nil {
		return nil, restoreClaim(fmt.Errorf("verified move: the claimed object failed its admission proof (%w): %w", ErrTakeAsideForeign, perr))
	}
	claimDevice, claimInode, claimOK := BoundObjectIdentity(fs, claimName, claimInfo)
	if pubErr := PublishNoReplace(fs, claimName, dst); pubErr != nil {
		if !isCrossDeviceError(pubErr) {
			return nil, restoreClaim(fmt.Errorf("verified move: no-replace publish of the claimed %s onto %s refused: %w", claimName, dst, pubErr))
		}
		installed, copyErr := copyClaimAcrossDevices(fs, claimName, dst, proof, mode)
		if copyErr != nil {
			return nil, restoreClaim(copyErr)
		}
		if rmErr := UnlinkVerified(fs, claimName, claimInfo); rmErr != nil {
			return installed, fmt.Errorf("%w: verified move published to %s but the claimed-source cleanup refused (%w) — the taken-aside source stays recoverable at %s", ErrPublishCompleted, dst, rmErr, claimName)
		}
		// The cross-device leg published a NEW object: the stream tail's
		// installed identity is the object this call produced.
		return installed, nil
	}
	// Same-volume rename: the destination now names the claimed object the take
	// hop captured, so that pre-publish stat IS the installed identity.
	return newBoundInstallIdentity(claimInfo, claimDevice, claimInode, claimOK), nil
}

// copyClaimAcrossDevices opens the claimed source and streams it across volumes;
// streamVerifiedSource closes the handle before the caller unlinks the claim.
func copyClaimAcrossDevices(fs afero.Fs, claimName, dst string, proof VerifiedSourceProof, mode os.FileMode) (*BoundInstallIdentity, error) {
	srcFile, err := openVerifiedSource(fs, claimName)
	if err != nil {
		return nil, fmt.Errorf("verified move: open the claimed source %s for the cross-device publish: %w", claimName, err)
	}
	return streamVerifiedSource(fs, srcFile, claimName, dst, proof, "verified move", "claim handle", true, mode)
}

// streamVerifiedSource closes srcFile on every exit path (required on Windows
// before subsequent unlink/publish), validates proof against the handle Stat,
// and re-proves handle identity after streaming to reject in-place rewrites.
func streamVerifiedSource(fs afero.Fs, srcFile afero.File, src, dst string, proof VerifiedSourceProof, op, noun string, crossDevice bool, mode os.FileMode) (*BoundInstallIdentity, error) {
	defer func() { _ = srcFile.Close() }()
	srcInfo, statErr := srcFile.Stat()
	if statErr != nil {
		return nil, fmt.Errorf("%s: inspect the open %s %s: %w", op, noun, src, statErr)
	}
	if perr := proof(src, srcInfo); perr != nil {
		return nil, fmt.Errorf("%s: the open %s failed its admission proof (%w): %w", op, noun, ErrTakeAsideForeign, perr)
	}
	installed, copyErr := copyStreamNoReplaceReproof(fs, srcFile, dst, reproofStreamedSource(srcFile, srcInfo, src, op, noun), mode)
	if copyErr != nil {
		if crossDevice {
			return nil, fmt.Errorf("%s: cross-device publish of the claim onto %s: %w", op, dst, copyErr)
		}
		return nil, copyErr
	}
	return installed, nil
}

// CopyFileNoReplaceVerified copies src to dst without replacement, binding the
// streamed bytes to proof via the open source handle. A nil proof falls back to CopyFileNoReplace.
func CopyFileNoReplaceVerified(fs afero.Fs, src, dst string, proof VerifiedSourceProof) error {
	_, err := CopyFileNoReplaceVerifiedMode(fs, src, dst, proof, stagingFileMode())
	return err
}

// CopyFileNoReplaceVerifiedMode is CopyFileNoReplaceVerified with an explicit
// destination staging mode applied verbatim (no umask masking).
func CopyFileNoReplaceVerifiedMode(fs afero.Fs, src, dst string, proof VerifiedSourceProof, mode os.FileMode) (*BoundInstallIdentity, error) {
	if proof == nil {
		return nil, CopyFileNoReplace(fs, src, dst)
	}
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return nil, err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return nil, fmt.Errorf("verified copy: create destination directory: %w", err)
	}
	srcFile, err := openVerifiedSource(fs, src)
	if err != nil {
		return nil, fmt.Errorf("verified copy: open source %s: %w", src, err)
	}
	return streamVerifiedSource(fs, srcFile, src, dst, proof, "verified copy", "source handle", false, mode)
}

// CopyFileNoReplaceVerifiedInstall is CopyFileNoReplaceVerified returning the
// installed destination object's identity so callers do not re-stat dst by name.
func CopyFileNoReplaceVerifiedInstall(fs afero.Fs, src, dst string, proof VerifiedSourceProof) (*BoundInstallIdentity, error) {
	if proof == nil {
		return nil, CopyFileNoReplace(fs, src, dst)
	}
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return nil, err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return nil, fmt.Errorf("verified copy: create destination directory: %w", err)
	}
	srcFile, err := openVerifiedSource(fs, src)
	if err != nil {
		return nil, fmt.Errorf("verified copy: open source %s: %w", src, err)
	}
	return streamVerifiedSourceInstall(fs, srcFile, src, dst, proof)
}

// streamVerifiedSourceInstall is the identity-returning variant of streamVerifiedSource.
func streamVerifiedSourceInstall(fs afero.Fs, srcFile afero.File, src, dst string, proof VerifiedSourceProof) (*BoundInstallIdentity, error) {
	defer func() { _ = srcFile.Close() }()
	srcInfo, statErr := srcFile.Stat()
	if statErr != nil {
		return nil, fmt.Errorf("verified copy: inspect the open source handle %s: %w", src, statErr)
	}
	if perr := proof(src, srcInfo); perr != nil {
		return nil, fmt.Errorf("verified copy: the open source handle failed its admission proof (%w): %w", ErrTakeAsideForeign, perr)
	}
	return copyStreamNoReplaceInstallReproof(fs, srcFile, dst, reproofStreamedSource(srcFile, srcInfo, src, "verified copy", "source handle"))
}

// CopyFileNoReplaceVerifiedDigestMode copies src to dst with no-replace verification, staging mode, and streamed SHA-256 digest.
func CopyFileNoReplaceVerifiedDigestMode(fs afero.Fs, src, dst string, proof VerifiedSourceProof, mode os.FileMode) (string, *BoundInstallIdentity, error) {
	if proof == nil {
		digest, err := copyFileNoReplaceDigest(fs, src, dst)
		return digest, nil, err
	}
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return "", nil, err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return "", nil, fmt.Errorf("verified copy: create destination directory: %w", err)
	}
	srcFile, err := openVerifiedSource(fs, src)
	if err != nil {
		return "", nil, fmt.Errorf("verified copy: open source %s: %w", src, err)
	}
	return streamVerifiedSourceDigest(fs, srcFile, src, dst, proof, "verified copy", "source handle", mode)
}

// streamVerifiedSourceDigest is the digest-returning variant of streamVerifiedSource.
func streamVerifiedSourceDigest(fs afero.Fs, srcFile afero.File, src, dst string, proof VerifiedSourceProof, op, noun string, mode os.FileMode) (string, *BoundInstallIdentity, error) {
	defer func() { _ = srcFile.Close() }()
	srcInfo, statErr := srcFile.Stat()
	if statErr != nil {
		return "", nil, fmt.Errorf("%s: inspect the open %s %s: %w", op, noun, src, statErr)
	}
	if perr := proof(src, srcInfo); perr != nil {
		return "", nil, fmt.Errorf("%s: the open %s failed its admission proof (%w): %w", op, noun, ErrTakeAsideForeign, perr)
	}
	return copyStreamNoReplaceDigestReproof(fs, srcFile, dst, reproofStreamedSource(srcFile, srcInfo, src, op, noun), mode)
}

// reproofStreamedSource re-checks the opened handle's identity, size, mtime,
// and mode after streaming to detect in-place rewrites without re-resolving src
// (a post-open rename-over on Windows would make path re-resolution falsely fail).
func reproofStreamedSource(srcFile afero.File, admitted os.FileInfo, src, op, noun string) func() error {
	admDevice, admInode, admStrong := streamedHandleIdentity(srcFile, admitted)
	admSize, admModTime, admMode := admitted.Size(), admitted.ModTime(), admitted.Mode().Perm()
	return func() error {
		info, err := srcFile.Stat()
		if err != nil {
			return fmt.Errorf("%s: re-inspect the streamed %s %s: %w", op, noun, src, err)
		}
		curDevice, curInode, curStrong := streamedHandleIdentity(srcFile, info)
		if curStrong != admStrong || (admStrong && (curDevice != admDevice || curInode != admInode)) ||
			info.Size() != admSize || !info.ModTime().Equal(admModTime) || info.Mode().Perm() != admMode {
			return fmt.Errorf("%s: the streamed %s %s drifted from its admitted object mid-stream (%w)", op, noun, src, ErrTakeAsideForeign)
		}
		return nil
	}
}
