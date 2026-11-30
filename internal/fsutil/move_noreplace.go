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

// move_noreplace.go — the organize-side atomic no-clobber composites (#224
// phases A+B). MoveFileFs/CopyFileFs keep REPLACE semantics for authorized
// overwrites; these two are the never-clobber variants built from the
// poster-write-hardening toolkit (CreateExclusiveStagingFile /
// PublishStagedBound / UnlinkVerified / PublishNoReplace).
//
// Vocabulary is deliberately the existing one: occupancy refuses with
// ErrPublishCollision, inexpressible volumes with ErrPublishNoReplaceUnsupported;
// both are PublishRefusal() subclasses. On every refusal/ambiguous failure,
// src AND dst are both preserved byte-intact.

// stagingFileMode restores the pre-#224 mode semantics for staging writes:
// the legacy OpenFile path let the kernel apply the process umask,
// CreateExclusiveStagingFileModeBestEffort applies the exact requested mode
// when permitted and keeps filesystem-assigned permissions when chmod is
// refused (issue #367). Without re-masking, organized files would land wider
// than the configured umask permits (codex P1). With no cached umask this
// degenerates to config.FilePerm unchanged.
func stagingFileMode() os.FileMode {
	return config.FilePerm &^ os.FileMode(config.UmaskValue())
}

// StagingFileMode is the historical destination staging mode — config.FilePerm
// as narrowed by the process umask (see stagingFileMode) — for callers that
// must state a staging mode explicitly and keep the default as their fallback.
// The deferred publication's plan resolves the ADMITTED source's permission
// bits and falls back here when nothing was bound (codex P2,
// PRRT_kwDORn9KaM6pw_EY); routing both lanes through one resolver keeps the
// explicit and the default mode from ever disagreeing.
func StagingFileMode() os.FileMode { return stagingFileMode() }

// noreplaceOrdinal is the process-local staging-name nonce for the
// no-replace composites (exclusive staging retries ordinals inside).
var noreplaceOrdinal atomic.Uint64

// nextNoReplaceOrdinal hands out the next ordinal for staging-name generation.
func nextNoReplaceOrdinal() uint64 { return noreplaceOrdinal.Add(1) }

// advanceNoReplaceOrdinalBeyond fast-forwards the shared nonce past an
// ordinal a probe collision already burned: the creation skip scan resumes
// from nextNoReplaceOrdinal, and without this the probe retry would select
// and collide on the same blocked name every round (codex P2, PR #255).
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

// classifyNoreplaceDestination runs the adoption/classification pre-check:
// PublishNoReplace carries NO adoption semantics (every occupied dst refuses),
// while organize keeps #225's no-op rules — lexical self, and same-inode
// (hardlink) aliases of the source. A symlink SOURCE pointing at dst's regular
// inode is NOT an alias (mirrors refuseExistingDestination's exclusion).
//
// Returns done=true with nil when the caller must return success without
// touching anything.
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

// MoveFileNoReplace moves src to dst without ever replacing destination
// content.
//
// Symlink-source corners (spec decision note): an EXDEV move of a symlink
// publishes the TARGET's bytes as a regular file and necessarily refuses the
// source cleanup (the identity check rejects symlink identities), surfacing an
// ambiguity error with both objects preserved; and on non-Linux POSIX the
// same-volume fallback's link(2) dereferences symlink sources, so some
// same-volume fallback implementations may link the target inode rather than
// renaming the link itself (POSIX leaves symlink-source link(2) behavior
// implementation-defined).
// Organizer sources are scanner-yielded regular files, so neither arises in
// production. Same-volume is PublishNoReplace (src consumed by the rename);
// cross-device stages dest-adjacent with O_EXCL, streams through the open
// handle, publishes with bound identity (PublishStagedBound), and removes src
// ONLY via identity-checked unlink — a source swapped after the publish is
// preserved and reported (both objects then exist; the move is done at dst
// but reported as ambiguous rather than silently destroying the foreign src).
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
		// dst was published; src could not be proven the pre-move object —
		// keep BOTH (a swapped source is foreign) and surface the ambiguity.
		// The wrap JOINS ErrPublishCompleted (publish already landed — callers
		// must never classify this as a pre-publish refusal) with the typed
		// cleanup error so diagnostics survive without either class lying.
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

// CopyFileNoReplaceDigest is CopyFileNoReplace with the streamed bytes'
// sha256 teed off the single publish pass: the destination provably carries
// the returned digest (the staged file holds exactly the streamed bytes and
// the bound publish renames it unchanged). No second read of the payload is
// ever taken — the digest exists because the copy had to stream anyway.
func CopyFileNoReplaceDigest(fs afero.Fs, src, dst string) (string, error) {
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

// copyStreamNoReplaceDigest is the shared publish tail of CopyFileNoReplace
// and the verified composites (move_verified.go): the ALREADY-OPEN source
// stream is staged dest-adjacent with O_EXCL, streamed through its pinned
// handle, and bound-published onto dst with no-replace semantics. The source
// stream tees into a sha256 as it flows, so the returned digest certifies
// the published destination's bytes for the same single read the copy
// performs. On every failure leg the staged name is discarded via the bound
// discipline (a planted substitute is never unlinked) and dst content is
// never replaced.
func copyStreamNoReplaceDigest(fs afero.Fs, srcFile afero.File, dst string) (string, error) {
	digest, _, err := copyStreamNoReplaceDigestReproof(fs, srcFile, dst, nil, stagingFileMode())
	return digest, err
}

// copyStreamNoReplaceReproof is copyStreamNoReplaceDigestReproof for callers
// that do not consume the streamed digest. The installed object's identity
// rides out (codex P1, PRRT_kwDORn9KaM6p3Dq1): a caller recording the publish
// for later compensation binds THAT object, never a name lookup taken after
// its lock release.
func copyStreamNoReplaceReproof(fs afero.Fs, srcFile afero.File, dst string, reproof func() error, mode os.FileMode) (*BoundInstallIdentity, error) {
	_, installed, err := copyStreamNoReplaceDigestReproof(fs, srcFile, dst, reproof, mode)
	return installed, err
}

// copyStreamNoReplaceInstallReproof is the identity-returning publish-tail
// twin of copyStreamNoReplaceDigestReproof (codex P1, PR #276, finding
// ntCe6): instead of a streamed digest it hands back the INSTALLED OBJECT's
// identity — the one proven at publish time — so a caller can bind its
// post-publication record (the deferred publication's rollback observation)
// to the object this copy actually installed rather than to whatever
// occupies the destination name at some later lookup. Every stream/proof /
// discard discipline of the digest twin holds byte-for-byte; the only
// difference is what a success carries out:
//
//   - POSIX/Windows legs: PublishStagedBoundInfo's post-publish reverify
//     stat — the destination lookup os.SameFile-bound to the staged inode,
//     i.e. provably the object this operation installed;
//   - the virtual leg (wrapper/MemMap filesystems — no rename-away threat
//     model, and CloseStaged restamps mem handles): the pre-close staged
//     identity is NOT taken (its recorded mtime can drift from the
//     published entry's at handle close, falsely refusing a later
//     asideSameObject compare); the destination is looked up directly right
//     after the proven publish instead;
//   - an indeterminate post-publish lookup: the published bytes provably
//     landed (the bound publish's own reverify held), so the refusal joins
//     ErrPublishCompleted (the doubt class — this operation's bytes stand
//     at the destination) with the lookup error, never asserting an
//     identity. Error legs are exactly the digest twin's.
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
	// codex P1, PRRT_kwDORn9KaM6qKyWN: pairs of the published identity must
	// come from the object's FINAL identity — the OS publish leg restages
	// bytes into a fresh O_EXCL object when a plant consumed the staged
	// name, so the pre-publish handle capture would describe the abandoned
	// staging entry and make the observation reject our own install.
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
		// Same as the digest twin: the published object's own key outranks the
		// initial handle capture when the publish restaged onto a fresh inode.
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

// copyStreamNoReplaceDigestReproof is copyStreamNoReplaceDigest with the
// verified composites' post-stream re-validation seam: reproof, when
// non-nil, runs AFTER the staged stream completes and BEFORE the bound
// publish. The pinned source descriptor pins the file OBJECT, not an
// immutable snapshot of its bytes, so an in-place rewrite landing after the
// admission proof but mid-stream must refuse here — otherwise the publish
// (and the teed digest) would describe content the proof never admitted
// (codex P2, PRRT_kwDORn9KaM6nkVjY). A refusal discards the staged copy
// through the same bound discipline as a stream failure: nothing is
// published and no digest is attributed.
//
// mode is the staged file's requested permission set: the verified composites
// hand down the ADMITTED source's bits (codex P2, PRRT_kwDORn9KaM6pw_EY),
// every other caller passes stagingFileMode(). On volumes that refuse POSIX
// chmod outright (EPERM/ENOTSUP/EOPNOTSUPP), CreateExclusiveStagingFileModeBestEffort
// keeps the filesystem-assigned permissions (issue #367).
func copyStreamNoReplaceDigestReproof(fs afero.Fs, srcFile afero.File, dst string, reproof func() error, mode os.FileMode) (string, *BoundInstallIdentity, error) {
	// All streaming entry points, including the verified composites, must
	// reject incapable destinations before creating or filling payload staging.
	// A positive probe is advisory; the bound atomic publish below still decides.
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
	// codex P1, PRRT_kwDORn9KaM6qKyWN: pairs of the published identity must
	// come from the object's FINAL identity — the OS publish leg restages
	// bytes into a fresh O_EXCL object when a plant consumed the staged
	// name, so the pre-publish handle capture would describe the abandoned
	// staging entry and make the observation reject our own install.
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
		// The publish leg returned the re-proved post-publish identity: its own
		// dev/inode outranks the pre-publish handle capture (the restage case).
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

// discardStagedAfterFailedPublish removes the staged copy after a failed
// bound publish. The staged name is ordinal-shaped and attacker-observable;
// a racer can substitute a foreign file within remove windows, so the removal
// is executed via UnlinkVerified bound to the identity captured at staging
// time (#224 codex finding) — a foreign substitute is never unlinked.
//
// It is skipped for classes where the contract deliberately retains the
// staged name: ErrPublishStagedVerify (name unproven from the start) and any
// ErrPublishCompleted-carrying class (the name was left in place and may
// already address a foreign object).
func discardStagedAfterFailedPublish(fs afero.Fs, staged string, identity os.FileInfo, pubErr error) {
	if errors.Is(pubErr, ErrPublishStagedVerify) || PublishCompleted(pubErr) {
		return
	}
	if identity == nil {
		return // identity unknowable — keep both, never unbound-remove
	}
	// Removal must be bound to the verified staged INODE, never the name:
	// a directory writer who renames the staged name away and plants a
	// substitute would otherwise get ITS file deleted between our proof and
	// the unlink. Vacate via a plain rename (no no-replace primitive needed —
	// this works on exFAT too, codex r4), then re-prove the vacated object
	// matches the staged identity; any mismatch or move-away restores the
	// occupancy without deleting anything.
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
