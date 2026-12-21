package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/config"
)

// stagingFileMode masks config.FilePerm with the cached process umask.
func stagingFileMode() os.FileMode {
	return config.FilePerm &^ os.FileMode(config.UmaskValue())
}

// StagingFileMode returns the default umask-masked destination staging mode.
func StagingFileMode() os.FileMode { return stagingFileMode() }

var noreplaceOrdinal atomic.Uint64

func nextNoReplaceOrdinal() uint64 { return noreplaceOrdinal.Add(1) }

// advanceNoReplaceOrdinalBeyond skips past an ordinal already burned by a probe collision.
func advanceNoReplaceOrdinalBeyond(v uint64) {
	for {
		cur := noreplaceOrdinal.Load()
		if cur >= v {
			return
		}
		if noreplaceOrdinal.CompareAndSwap(cur, v) {
			return
		}
	}
}

// classifyNoreplaceDestination returns done=true for lexical self or same-inode
// hardlink aliases (excluding symlink sources), or ErrPublishCollision if occupied.
func classifyNoreplaceDestination(fs afero.Fs, src, dst string) (done bool, err error) {
	if filepath.Clean(src) == filepath.Clean(dst) {
		return true, nil
	}
	srcInfo, statErr := asideLstat(fs, src)
	if statErr != nil {
		return false, fmt.Errorf("no-replace: probe source %s: %w", src, statErr)
	}
	dstInfo, dstErr := asideLstat(fs, dst)
	if dstErr == nil {
		if !asideIsSymlink(srcInfo) && os.SameFile(srcInfo, dstInfo) {
			return true, nil
		}
		return false, fmt.Errorf("%w: %s", ErrPublishCollision, dst)
	}
	if !os.IsNotExist(dstErr) {
		// Indeterminate destination state — refuse without touching (the same
		// posture history holds for its restores).
		return false, fmt.Errorf("no-replace: probe destination %s: %w", dst, dstErr)
	}
	return false, nil
}

// asideIsSymlink reports whether info names a symlink.
func asideIsSymlink(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink != 0
}

// MoveFileNoReplace moves src to dst without replacing an existing destination.
// Cross-device moves stage via CopyFileNoReplace and remove src with UnlinkVerified.
func MoveFileNoReplace(fs afero.Fs, src, dst string) error {
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return fmt.Errorf("no-replace move: create destination directory: %w", err)
	}
	if pubErr := PublishNoReplace(fs, src, dst); pubErr == nil {
		return nil
	} else if !isCrossDeviceError(pubErr) {
		return pubErr
	}

	// Cross-device leg: stage, stream, bound publish, verified source cleanup.
	srcPre, err := asideLstat(fs, src)
	if err != nil {
		return fmt.Errorf("no-replace move: re-probe source %s before staging: %w", src, err)
	}
	if err := CopyFileNoReplace(fs, src, dst); err != nil {
		return err
	}
	if rmErr := UnlinkVerified(fs, src, srcPre); rmErr != nil {
		// Wrap ErrPublishCompleted so callers never treat this as a pre-publish refusal.
		return fmt.Errorf("%w: no-replace move: published to %s but source cleanup refused (%w) — source preserved", ErrPublishCompleted, dst, rmErr)
	}
	return nil
}

// CopyFileNoReplace copies src to dst via dest-adjacent exclusive staging and
// a bound no-replace publish. src is never modified. On every failure leg the
// staged name is discarded via the bound discipline (a planted substitute is
// never unlinked), dst content is never replaced, and a foreign plant wins the
// name with ErrPublishCollision.
func CopyFileNoReplace(fs afero.Fs, src, dst string) error {
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return fmt.Errorf("no-replace copy: create destination directory: %w", err)
	}

	if err := ProbeNoClobberPublish(fs, filepath.Dir(dst)); err != nil {
		return err
	}

	srcFile, err := fs.Open(src)
	if err != nil {
		return fmt.Errorf("no-replace copy: open source %s: %w", src, err)
	}
	defer func() { _ = srcFile.Close() }()

	return copyStreamNoReplace(fs, srcFile, dst)
}

func copyFileNoReplaceDigest(fs afero.Fs, src, dst string) (string, error) {
	done, err := classifyNoreplaceDestination(fs, src, dst)
	if done || err != nil {
		return "", err
	}
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return "", fmt.Errorf("no-replace copy: create destination directory: %w", err)
	}

	if err := ProbeNoClobberPublish(fs, filepath.Dir(dst)); err != nil {
		return "", err
	}

	srcFile, err := fs.Open(src)
	if err != nil {
		return "", fmt.Errorf("no-replace copy: open source %s: %w", src, err)
	}
	defer func() { _ = srcFile.Close() }()

	return copyStreamNoReplaceDigest(fs, srcFile, dst)
}

// copyStreamNoReplace is copyStreamNoReplaceDigest for callers that do not
// consume the streamed digest.
func copyStreamNoReplace(fs afero.Fs, srcFile afero.File, dst string) error {
	_, err := copyStreamNoReplaceDigest(fs, srcFile, dst)
	return err
}

// copyStreamNoReplaceDigest stages srcFile with O_EXCL, publishes no-replace,
// and returns the streamed SHA-256 digest of the published bytes.
func copyStreamNoReplaceDigest(fs afero.Fs, srcFile afero.File, dst string) (string, error) {
	digest, _, err := copyStreamNoReplaceDigestReproof(fs, srcFile, dst, nil, stagingFileMode())
	return digest, err
}

func copyStreamNoReplaceReproof(fs afero.Fs, srcFile afero.File, dst string, reproof func() error, mode os.FileMode) (*BoundInstallIdentity, error) {
	_, installed, err := copyStreamNoReplaceDigestReproof(fs, srcFile, dst, reproof, mode)
	return installed, err
}

// copyStreamNoReplaceInstallReproof is the identity-returning counterpart to
// copyStreamNoReplaceDigestReproof (without hashing). An indeterminate lookup
// after publish joins ErrPublishCompleted rather than fabricating an identity.
func copyStreamNoReplaceInstallReproof(fs afero.Fs, srcFile afero.File, dst string, reproof func() error) (*BoundInstallIdentity, error) {
	if err := ProbeNoClobberPublish(fs, filepath.Dir(dst)); err != nil {
		return nil, err
	}
	staged, handle, err := CreateExclusiveStagingFileModeBestEffort(fs, dst, ".nrstg", noreplaceOrdinal.Add(1), stagingFileMode())
	if err != nil {
		return nil, fmt.Errorf("no-replace copy: exclusive staging for %s: %w", dst, err)
	}
	if _, err := io.Copy(handle, srcFile); err != nil {
		DiscardFailedExclusiveStaging(fs, staged, handle)
		return nil, fmt.Errorf("no-replace copy: stream into staging for %s: %w", dst, err)
	}
	if reproof != nil {
		if rerr := reproof(); rerr != nil {
			DiscardFailedExclusiveStaging(fs, staged, handle)
			return nil, rerr
		}
	}

	stagedIdentity := stagingIdentity(handle)
	strongDevice, strongInode, strongOK := streamedHandleIdentity(handle, stagedIdentity)
	p := StagedPublish{
		FS:             fs,
		Publish:        func(fsys afero.Fs, s, d string) error { return PublishNoReplace(fsys, s, d) },
		NoReplace:      true,
		Staged:         staged,
		Handle:         handle,
		Dest:           dst,
		Suffix:         ".nrstg",
		NextOrdinal:    nextNoReplaceOrdinal,
		ModeBestEffort: true,
	}
	info, err := PublishStagedBoundInfo(p)
	if err != nil {
		discardStagedAfterFailedPublish(fs, staged, stagedIdentity, err)
		return nil, fmt.Errorf("no-replace copy: publish %s: %w", dst, err)
	}
	if info != nil {
		// Prefer the published object's key when publish restaged to a fresh inode.
		if dev, ino, ok := boundObjectIdentity(info); ok {
			strongDevice, strongInode, strongOK = dev, ino, true
		}
		return newBoundInstallIdentity(info, strongDevice, strongInode, strongOK), nil
	}
	installed, lerr := asideLstat(fs, dst)
	if lerr != nil {
		return nil, fmt.Errorf("no-replace copy: the installed identity at %s is indeterminate (%w): %w", dst, ErrPublishCompleted, lerr)
	}
	return verifiedWrapperCopyIdentity(fs, dst, installed, strongDevice, strongInode, strongOK)
}

// copyStreamNoReplaceDigestReproof streams srcFile into exclusive staging with
// optional post-stream reproof before publishing no-replace with mode.
func copyStreamNoReplaceDigestReproof(fs afero.Fs, srcFile afero.File, dst string, reproof func() error, mode os.FileMode) (string, *BoundInstallIdentity, error) {
	// Reject incapable destinations before staging bytes (atomic publish still decides).
	if err := ProbeNoClobberPublish(fs, filepath.Dir(dst)); err != nil {
		return "", nil, err
	}
	staged, handle, err := CreateExclusiveStagingFileModeBestEffort(fs, dst, ".nrstg", noreplaceOrdinal.Add(1), mode)
	if err != nil {
		return "", nil, fmt.Errorf("no-replace copy: exclusive staging for %s: %w", dst, err)
	}
	h := sha256.New()
	if _, err := io.Copy(handle, io.TeeReader(srcFile, h)); err != nil {
		DiscardFailedExclusiveStaging(fs, staged, handle)
		return "", nil, fmt.Errorf("no-replace copy: stream into staging for %s: %w", dst, err)
	}
	if reproof != nil {
		if rerr := reproof(); rerr != nil {
			DiscardFailedExclusiveStaging(fs, staged, handle)
			return "", nil, rerr
		}
	}

	stagedIdentity := stagingIdentity(handle)
	strongDevice, strongInode, strongOK := streamedHandleIdentity(handle, stagedIdentity)
	p := StagedPublish{
		FS:             fs,
		Publish:        func(fsys afero.Fs, s, d string) error { return PublishNoReplace(fsys, s, d) },
		NoReplace:      true,
		Staged:         staged,
		Handle:         handle,
		Dest:           dst,
		Suffix:         ".nrstg",
		NextOrdinal:    nextNoReplaceOrdinal,
		ModeBestEffort: true,
	}
	info, err := PublishStagedBoundInfo(p)
	if err != nil {
		discardStagedAfterFailedPublish(fs, staged, stagedIdentity, err)
		return "", nil, fmt.Errorf("no-replace copy: publish %s: %w", dst, err)
	}
	if info != nil {
		// Prefer the published object's key when publish restaged to a fresh inode.
		if dev, ino, ok := boundObjectIdentity(info); ok {
			strongDevice, strongInode, strongOK = dev, ino, true
		}
		return hex.EncodeToString(h.Sum(nil)), newBoundInstallIdentity(info, strongDevice, strongInode, strongOK), nil
	}
	// The wrapper/virtual publish returns no FileInfo. Probe its result and
	// re-prove any native producer key before carrying it; truly virtual handles
	// retain the existing weak-identity posture, as in the install twin.
	installed, lerr := asideLstat(fs, dst)
	if lerr != nil {
		return "", nil, fmt.Errorf("no-replace copy: the installed identity at %s is indeterminate (%w): %w", dst, ErrPublishCompleted, lerr)
	}
	identity, identityErr := verifiedWrapperCopyIdentity(fs, dst, installed, strongDevice, strongInode, strongOK)
	if identityErr != nil {
		return "", nil, identityErr
	}
	return hex.EncodeToString(h.Sum(nil)), identity, nil
}

// stagingIdentity captures the staged object's identity while its handle is
// pinned (identity-bearing opens), so post-failure cleanup can re-prove the
// name before unlinking (see discardStagedAfterFailedPublish).
func stagingIdentity(fh afero.File) os.FileInfo {
	if fh == nil {
		return nil
	}
	info, err := fh.Stat()
	if err != nil {
		return nil
	}
	return info
}

// discardStagedAfterFailedPublish removes staged only if it still matches
// identity; skips ErrPublishStagedVerify and ErrPublishCompleted classes.
func discardStagedAfterFailedPublish(fs afero.Fs, staged string, identity os.FileInfo, pubErr error) {
	if errors.Is(pubErr, ErrPublishStagedVerify) || PublishCompleted(pubErr) {
		return
	}
	if identity == nil {
		return
	}
	// Rename to a fresh sibling (works on exFAT too) and re-prove identity
	// before unlinking so a substituted file is restored instead of deleted.
	vac, claimInfo, claimErr := claimTakeAsideVacName(fs, staged)
	if claimErr != nil {
		return // could not claim a vacated sibling; keep both
	}
	if relErr := releaseTakeAsideVacClaim(fs, vac, claimInfo); relErr != nil {
		return
	}
	if err := fs.Rename(staged, vac); err != nil {
		return // staged already gone or foreign-won window — keep both
	}
	vacInfo, lerr := asideLstat(fs, vac)
	if lerr != nil || !asideSameObject(vacInfo, identity) {
		// The object renamed into vac is NOT the verified staged copy — a plant
		// won the rename window. Restore occupancy: put it back on the staged
		// name (best-effort) and delete nothing.
		// A failed restore keeps both names live; the caller's error still
		// propagates the publish outcome. `rb` is informational only.
		rb := fs.Rename(vac, staged)
		_ = rb
		return
	}
	_ = fs.Remove(vac)
}

// Native-backed wrappers still expose the streamed object's eager handle key.
// Carry that producer key across the wrapper publication only after proving the
// destination still names it. Never manufacture an original key by querying
// the destination, and keep genuinely virtual handles weak.
func verifiedWrapperCopyIdentity(fs afero.Fs, dst string, installed os.FileInfo, device, inode uint64, strong bool) (*BoundInstallIdentity, error) {
	identity := newBoundInstallIdentity(installed, device, inode, strong)
	if strong {
		if _, err := ObserveVerifiedInstall(fs, dst, identity); err != nil {
			return nil, fmt.Errorf("no-replace copy: reprove wrapper install %s: %w", dst, err)
		}
	}
	return identity, nil
}
