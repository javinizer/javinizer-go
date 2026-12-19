package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
)

// maxPosterVerifyBytes bounds the identity-verification snapshot: the download
// path caps nothing, so manual-crop verification streams must not materialize
// an unbounded same-URL-replacement body. 64 MiB covers any sane poster
// (full-res 8 K scans stay well under this) while capping a same-URL
// substitution at ~64 MiB per worker — under default concurrency the worst-
// case verification footprint is bounded by ~5×64 MiB instead of ~2.5 GiB.
// Var (not const) so tests can shrink the bound without writing big files.
var maxPosterVerifyBytes int64 = 64 << 20

// readVerificationBound reads r up to maxPosterVerifyBytes+1 bytes, enforcing
// the verification limit *during* the read (not via a beforehand pathname
// Stat, which a scratch-substitution writer could invalidate between checks).
// len(out) > maxPosterVerifyBytes marks an over-limit body.
func readVerificationBound(r io.Reader) ([]byte, error) {
	lr := &io.LimitedReader{R: r, N: maxPosterVerifyBytes + 1}
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (d *Downloader) downloadCover(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, options ...any) (*DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	if !d.config.DownloadCover || movie.Poster.CoverURL == "" {
		return &DownloadResult{Type: MediaTypeCover, Downloaded: false}, nil
	}

	tmplCtx := d.buildTemplateContext(movie, multipart)
	destPath := d.pathResolver.ResolveFanartPath(movie, nil, true, tmplCtx, destDir)

	return d.downloadWithRetry(ctx, movie.Poster.CoverURL, destPath, MediaTypeCover, overwriteExisting, dedup, resolveDownloadLedger(options))
}

func shouldFallbackPosterToCover(ctx context.Context, err error, sourceWasCover bool, posterURL, coverURL string) bool {
	if err == nil || sourceWasCover || coverURL == "" || coverURL == posterURL || ctx.Err() != nil {
		return false
	}
	var sErr *statusError
	return errors.As(err, &sErr) || isRetryableError(err)
}

func (d *Downloader) downloadPoster(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, options ...any) (finalResult *DownloadResult, finalErr error) {
	startTime := time.Now()
	defer func() {
		var refusal *PosterRecropRequiredError
		if errors.As(finalErr, &refusal) {
			logging.Warnf("downloadPoster: code=%s reason=%s", PosterRecropRequiredCode, refusal.Reason)
			finalResult.Duration = time.Since(startTime)
		}
	}()
	overwriteExisting, dedup := resolveDownloadOptions(options)
	owner := resolveDownloadOwnerOptions(options)
	ledger := resolveDownloadLedger(options)
	if !d.config.DownloadPoster {
		releaseDownloadOwnerClaim(dedup, owner.logicalKey, owner.ownerKey)
		return &DownloadResult{Type: MediaTypePoster, Downloaded: false}, nil
	}

	posterURL := movie.Poster.PosterURL
	sourceWasCover := posterURL == ""
	if sourceWasCover {
		posterURL = movie.Poster.CoverURL
	}
	if posterURL == "" {
		releaseDownloadOwnerClaim(dedup, owner.logicalKey, owner.ownerKey)
		return &DownloadResult{Type: MediaTypePoster, Downloaded: false}, nil
	}

	tmplCtx := d.buildTemplateContext(movie, multipart)
	destPath := d.pathResolver.ResolvePosterPath(movie, nil, true, tmplCtx, destDir)
	if !overwriteExisting {
		releaseDownloadOwnerClaim(dedup, owner.logicalKey, owner.ownerKey)
	}

	bounds := movie.Poster.PosterCropBounds
	manualIntent := bounds != nil && movie.Poster.PosterCropSourceFull
	geometryUsable := manualIntent && bounds.Valid()
	// Clearing the poster URL leaves only the cover as a fallback source. New
	// modes must render it even if an earlier native poster cleared the crop
	// flag; retain the historical direct-download behavior for legacy mode.
	autoFallback := movie.Poster.ShouldCropPoster || (sourceWasCover &&
		(d.config.PosterFallbackMode == "center" || d.config.PosterFallbackMode == "fit"))

	if !manualIntent && !autoFallback {
		if !overwriteExisting {
			releaseDownloadOwnerClaim(dedup, owner.logicalKey, owner.ownerKey)
		}
		res, err := d.downloadWithRetry(ctx, posterURL, destPath, MediaTypePoster, overwriteExisting, dedup, ledger, owner)
		if shouldFallbackPosterToCover(ctx, err, sourceWasCover, posterURL, movie.Poster.CoverURL) {
			logging.Warnf("downloadPoster: poster download failed for %s (%v), falling back to cover", movie.ID, err)
			fallbackMovie := movie.Clone()
			fallbackMovie.Poster.PosterURL = ""
			fallbackMovie.Poster.ShouldCropPoster = true
			return d.downloadPoster(ctx, fallbackMovie, destDir, multipart, options...)
		}
		return res, err
	}

	result := &DownloadResult{
		URL:  posterURL,
		Type: MediaTypePoster,
	}
	var reservation *downloadReservation
	if overwriteExisting {
		var skipped bool
		var reservationErr error
		reservation, skipped, reservationErr = acquireDownloadReservation(ctx, dedup, destPath, owner.logicalKey, owner.ownerKey)
		if reservationErr != nil {
			result.Error = reservationErr
			result.Duration = time.Since(startTime)
			return result, result.Error
		}
		if skipped {
			result.Skipped = true
			result.Duration = time.Since(startTime)
			return result, nil
		}
		defer func() {
			finishDownloadReservation(dedup, destPath, reservation, finalErr == nil)
		}()
	}

	existed := false
	if overwriteExisting {
		_, err := d.fs.Stat(destPath)
		switch {
		case err == nil:
			existed = true
		case os.IsNotExist(err):
		default:
			result.Error = fmt.Errorf("failed to stat destination: %w", err)
			result.Duration = time.Since(startTime)
			return result, result.Error
		}
	} else if info, err := d.fs.Stat(destPath); err == nil {
		// Existing artwork is never replaced outside overwrite mode, even with
		// pending manual crop geometry: downloaded paths feed the revert
		// delete-list, so replacing here would leave NO poster after a revert.
		result.LocalPath = destPath
		result.Size = info.Size()
		result.Duration = time.Since(startTime)
		return result, nil
	}

	if manualIntent {
		var reason PosterRecropReason
		switch {
		case bounds.SourceFingerprint == "":
			reason = SourceFingerprintMissing
		case !assetidentity.ValidFingerprint(bounds.SourceFingerprint):
			reason = SourceFingerprintInvalid
		}
		if reason != "" {
			result.Error = &PosterRecropRequiredError{Reason: reason, Bounds: *bounds}
			return result, result.Error
		}
	}

	// One GET feeds every poster-producing path below — manual crop, promote,
	// and auto crop all reuse the already-downloaded bytes, so a single-use or
	// signed poster URL cannot be consumed twice.
	fullPath := uniqueTempPath(destPath, "full.tmp")
	// Wave-42 (codex P2, PR#215): when the cropped install below returns an
	// error carrying fsutil.ErrPublishCompleted, the staged (candidate) name
	// could not be re-proven and may now address a FOREIGN occupant fsutil
	// deliberately left byte-intact. The deferred scratch unlinks must then
	// skip the candidate name — stagedRetained gates BOTH scratch legs (the
	// candidate is fullPath when no crop applied, cropPath when it did);
	// every other scratch cleans exactly as before. Plain failures keep the
	// prior cleanup (stagedRetained stays "").
	// Wave-65 (codex P2, PR#215 finding F1): BOTH scratch defers are now
	// identity-bound exactly like the wave-62 failed-install cleanup — the
	// scratch FileInfo is captured at the write instant (fullPath right after
	// the download; cropPath at the crop in BOTH modes — wave-66 deepened the
	// at-crop capture into the crop producer's identity record, see the
	// provenance bind below) and before removal the defer SameFile-probes the
	// name still names that record; a foreign write rotated into the
	// crop→cleanup window is preserved byte-intact for manual cleanup instead
	// of being destroyed by a pathname Remove.
	// Wave-67 (codex P2, PR#215 — producer-returned records): those captures
	// no longer run as caller-side lookups of the mutable names — the full
	// download's record is the install's post-publish-VERIFIED identity filed
	// on fullResult, and the crop records are the crop producers' own
	// post-write FileInfo handed back with the result.
	// stagedRetained's carve-outs still cover substitution / completed-publish
	// detection (the candidate skip); the binding covers the non-retained
	// scratch and the candidate on its plain-success/failure legs.
	stagedRetained := ""
	var fullIdentity installedDestIdentity
	defer func() {
		if stagedRetained != fullPath {
			removeScratchIfStillOurs(d.fs, fullPath, fullIdentity, "downloaded")
		}
	}()

	// The crop source keeps its original bytes: manual crop bounds are bound
	// to its fingerprint, and the cropped poster is re-encoded anyway.
	fullResult, err := d.downloadWithRetry(ctx, posterURL, fullPath, MediaTypePoster, overwriteExisting, nil, ledger, skipImageCompression{})
	if !manualIntent && shouldFallbackPosterToCover(ctx, err, sourceWasCover, posterURL, movie.Poster.CoverURL) {
		logging.Warnf("downloadPoster: poster download failed for %s (%v), falling back to cover", movie.ID, err)
		fullResult, err = d.downloadWithRetry(ctx, movie.Poster.CoverURL, fullPath, MediaTypePoster, overwriteExisting, nil, ledger, skipImageCompression{})
	}
	fullResult.LocalPath = ""
	if err != nil || !fullResult.Downloaded {
		fullResult.Downloaded = false
		fullResult.Replaced = false
		fullResult.Duration = time.Since(startTime)
		return fullResult, err
	}
	// Wave-67 (codex P2, PR#215): the full download's producer record rides ON
	// its result — the install's post-publish-verified destination identity,
	// captured before the producer returned. No caller-side re-lookup of the
	// mutable fullPath: a swap between producer-return and such a capture used
	// to have the probe authenticate the substitute. The completed-despite-
	// error (wave-41) leg files no record — an unknown identity keeps the
	// wave-53 fail-closed posture both here and at the bind below.
	fullIdentity = fullResult.producerIdentity
	var verifiedSource []byte
	if manualIntent {
		var refusal *PosterRecropRequiredError
		verifiedSource, refusal = d.verifyPosterSource(fullPath, bounds)
		if refusal != nil {
			fullResult.Error = refusal
			fullResult.Downloaded = false
			fullResult.Replaced = false
			fullResult.Size = 0
			return fullResult, refusal
		}
	}

	cropPath := uniqueTempPath(destPath, "crop.tmp")
	var cropIdentity installedDestIdentity
	defer func() {
		if stagedRetained != cropPath {
			removeScratchIfStillOurs(d.fs, cropPath, cropIdentity, "cropped")
		}
	}()

	var candidate string
	var cropErr error
	cropPath, candidate, cropIdentity, cropErr = d.renderPosterCandidate(fullPath, cropPath, destPath, posterURL, verifiedSource, bounds, geometryUsable, autoFallback)
	if cropErr != nil {
		fullResult.Error = cropErr
		fullResult.Downloaded = false
		fullResult.Replaced = false
		fullResult.LocalPath = ""
		fullResult.Duration = time.Since(startTime)
		return fullResult, fullResult.Error
	}

	producerIdentity := fullIdentity
	if candidate == cropPath {
		producerIdentity = cropIdentity
	}
	if overwriteExisting {
		var installErr error
		stagedRetained, installErr = d.installPosterOverwrite(ctx, candidate, destPath, ledger, producerIdentity, fullResult, startTime)
		return fullResult, installErr
	}
	var promoteErr error
	stagedRetained, promoteErr = d.promotePosterNoReplace(candidate, destPath, producerIdentity, existed, fullResult, startTime)
	return fullResult, promoteErr
}

func (d *Downloader) verifyPosterSource(fullPath string, bounds *models.CropBounds) ([]byte, *PosterRecropRequiredError) {
	// Bound the verification allocation (codex P1-boundedness): the HTTP
	// download has no response-size cap, so a same-URL substitution could
	// otherwise force a multi-gigabyte in-memory snapshot merely to discover
	// a fingerprint mismatch. The Stat gate preserves the single-snapshot
	// guarantee (one bounded ReadFile whose bytes are both measured and
	// cropped) without ever materializing an unbounded body.
	verifier, openErr := d.fs.Open(fullPath)
	if openErr != nil {
		return nil, &PosterRecropRequiredError{Reason: SourceIdentityUnavailable, Bounds: *bounds, Cause: fmt.Errorf("measure downloaded poster: %w", openErr)}
	}
	verifiedSource, err := readVerificationBound(verifier)
	_ = verifier.Close()
	switch {
	case err != nil:
		return nil, &PosterRecropRequiredError{Reason: SourceIdentityUnavailable, Bounds: *bounds, Cause: fmt.Errorf("measure downloaded poster: %w", err)}
	case int64(len(verifiedSource)) > maxPosterVerifyBytes:
		return nil, &PosterRecropRequiredError{Reason: SourceIdentityUnavailable, Bounds: *bounds, Cause: fmt.Errorf("downloaded poster %s exceeds the %d-byte verification bound", fullPath, maxPosterVerifyBytes)}
	case !strings.EqualFold(assetidentity.FromBytes(verifiedSource).Fingerprint, bounds.SourceFingerprint):
		return nil, &PosterRecropRequiredError{Reason: SourceFingerprintMismatch, Bounds: *bounds}
	}
	return verifiedSource, nil
}

func (d *Downloader) renderPosterCandidate(fullPath, cropPath, destPath, posterURL string, verifiedSource []byte, bounds *models.CropBounds, geometryUsable, autoFallback bool) (string, string, installedDestIdentity, error) {
	var cropIdentity installedDestIdentity
	candidate := fullPath
	cropped := false
	if geometryUsable {
		var cropOK bool
		// Wave-67 (codex P2, PR#215): the crop producer hands its write leg's
		// OWN post-write identity record back with its result — the record the
		// install-time provenance bind authenticates against (and the
		// scratch-defer binding), taken inside the producer before ANY
		// install-time lookup of the name. A fallback (undecodable / aspect
		// drift / empty rect) files no record and the name's wave-65 unknown
		// posture (retain, never unlink on doubt) applies.
		cropOK, cropIdentity = d.cropDownloadedPoster(verifiedSource, cropPath, bounds)
		if cropOK {
			fsutil.SetHiddenAttribute(d.fs, cropPath)
			candidate = cropPath
			cropped = true
		}
	}
	if !cropped && autoFallback {
		// Auto-crop after manual verification must consume the verified byte
		// snapshot — a scratch substitution between verify and crop must never
		// reach the published output (codex P2 poster_recrop fallback).
		var cropInfo os.FileInfo
		var cropErr error
		if verifiedSource != nil {
			cropInfo, cropErr = imageutil.RenderPosterFromCoverReader(d.fs, bytes.NewReader(verifiedSource), cropPath, d.config.MaxPosterHeight, d.config.PosterFallbackMode)
		} else {
			cropInfo, cropErr = imageutil.RenderPosterFromCover(d.fs, fullPath, cropPath, d.config.MaxPosterHeight, d.config.PosterFallbackMode)
		}
		if cropErr != nil {
			return cropPath, candidate, cropIdentity, fmt.Errorf("failed to crop poster: %w", cropErr)
		}
		fsutil.SetHiddenAttribute(d.fs, cropPath)
		candidate = cropPath
		// Wave-67: same producer-returned record for the auto-crop leg.
		cropIdentity = installedIdentityFromFileInfo(cropInfo)
	}

	// Wave-47 (codex P2, PR#215 finding F1-media) as deepened by wave-48
	// (codex P2, PR#215 finding 6): the candidate NAME is bound to the exact
	// object downloadPoster just produced end to end. The crop writers hand
	// back no handle, so the candidate is re-opened O_RDONLY no-follow
	// immediately after the crop/write completes and THAT fd rides as the
	// install provenance (bindCandidateProvenance — identity frozen from its
	// own fstat; a failed open/fstat degrades to the wave-47 post-write
	// no-follow capture, never a failure). installOverwriting owns the handle
	// through every publish (the wave-29/30 bound-publish family closes it at
	// publish adjacency and re-proves the landed destination), so a substitute
	// rotated onto the candidate name inside the crop/write→install window is
	// refused — before any bytes-at-dest mutation — instead of being published
	// and confirmed as ours. Wave-53 (codex P2, PR#215 finding 2): the
	// non-overwrite rename promote below now shares the SAME candidate-provenance
	// binding — the bound publish re-proves the candidate name at publish
	// adjacency, so a substitute rotated onto it inside the crop/write→promote
	// window is refused too (the pre-shape legacy leg published by name
	// unprovenanced). Wave-53 (codex P3, PR#215 finding 3): when both the
	// path identity capture and the no-follow re-open fail, bindCandidateProvenance
	// returns the typed errCandidateProvenanceUnprobeable refusal — fail CLOSED
	// on either leg (never publish unauthenticated; nothing recorded or touched,
	// candidate preserved for manual cleanup).
	// Wave-66 (codex P2, PR#215 — bind the candidate to the PRODUCER'S
	// identity): the candidate's producer record — wave-67's full-download
	// record filed on the install's result, or the crop producers' returned
	// post-write FileInfo — rides into BOTH the overwrite-mode bind below and
	// the non-overwrite promote's bind
	// (promotePosterCandidateNoReplace). bindCandidateProvenance compares its
	// install-time Lstat AND the re-opened fd's fstat against THAT record, so
	// a substitute rotated onto the candidate name between the producer write
	// and the bind no longer authenticates against itself: the bind refuses
	// typed (errStagedInputSubstituted), the substitute is preserved
	// byte-intact, and the install/refusal posture below is unchanged.
	// The crop source kept its original bytes; the crop itself is what gets
	// installed, so the configured image limits apply to it. A fitted crop
	// replaces the candidate with its own producer record (the old crop
	// scratch is unlinked by the compressor while it still names the crop).
	if candidate == cropPath && cropIdentity.known && d.shouldCompressImage(MediaTypePoster, nil) {
		if fitted, _, fittedIdentity := d.compressDownloadedImage(cropPath, destPath, cropIdentity.size, posterURL); fitted != cropPath {
			cropPath, candidate, cropIdentity = fitted, fitted, fittedIdentity
		}
	}
	return cropPath, candidate, cropIdentity, nil
}

func (d *Downloader) installPosterOverwrite(ctx context.Context, candidate, destPath string, ledger downloadLedger, producerIdentity installedDestIdentity, result *DownloadResult, startTime time.Time) (string, error) {
	provenance, provErr := bindCandidateProvenanceFn(d.fs, candidate, producerIdentity)
	if provErr != nil {
		if errors.Is(provErr, errStagedInputSubstituted) {
			// Wave-66: the name provably stopped naming the producer-written
			// object between the crop/download and the bind — the same
			// retained-substitute posture as the install-time substitution
			// refusal below, reached before installOverwriting ever ran.
			logging.Warnf("downloadPoster: install of %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between the crop/write and the install-time bind); substitute preserved, destination untouched, manual cleanup advised", destPath, candidate)
		} else {
			logging.Warnf("downloadPoster: install of %s refused — candidate %s could not be proven (path identity capture and no-follow re-open both failed); refusing to publish unauthenticated, destination untouched, candidate preserved for manual cleanup", destPath, candidate)
		}
		result.Error = provErr
		result.Downloaded = false
		result.Replaced = false
		result.LocalPath = ""
		result.Duration = time.Since(startTime)
		return candidate, result.Error
	}

	skipped, replaced, instErr := d.installOverwriting(ctx, candidate, destPath, ledger, provenance)
	switch {
	case instErr != nil:
		// Wave-47 (codex P2, PR#215 finding F1-media): the candidate name
		// provably stopped naming the crop/write-produced object inside the
		// capture→install window — the staged occupant is now FOREIGN bytes.
		// The install published nothing on the create path (the destination
		// was never touched) and already ran the set-aside restore + journal
		// retraction on the replace path, so the only remaining duty is
		// retaining the candidate name: stagedRetained gates BOTH deferred
		// scratch unlinks off it (the wave-42 retained-candidate discipline —
		// the possibly-foreign substitute stays byte-intact for manual
		// inspection, warn-logged, matching download()'s wave-45 refusal
		// posture in http.go) while the non-candidate scratch still reaps.
		if errors.Is(instErr, errStagedInputSubstituted) {
			logging.Warnf("downloadPoster: install of %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between crop and install); substitute preserved, destination untouched, manual cleanup advised", destPath, candidate)
			result.Error = instErr
			result.Downloaded = false
			result.Replaced = false
			result.LocalPath = ""
			result.Duration = time.Since(startTime)
			return candidate, result.Error
		}
		// Wave-42 (codex P2, PR#215): an install error carrying
		// fsutil.ErrPublishCompleted proves the destination WAS published
		// with the candidate bytes — the POSIX hard-link fallback's staged
		// cleanup could not re-prove the candidate name
		// (fsutil.ErrPublishNoReplaceStagedUnverified: it may now address a
		// FOREIGN occupant fsutil deliberately left byte-intact) or its
		// unlink failed with the destination rollback failing too (wave-20).
		// This is a completed download, never a failure: record it exactly
		// like the success leg below (dest enters CreatedPaths through
		// Downloaded && !Replaced, so a later revert leaves the new media
		// behind) and NEVER remove the candidate name — unlinking there
		// could destroy foreign bytes. The retained staged name is
		// warn-logged for manual cleanup, matching download()'s wave-41
		// posture in http.go. Every other error keeps the prior failure leg
		// (both scratch names reaped by the deferred cleanups).
		if fsutil.PublishCompleted(instErr) {
			logging.Warnf("downloadPoster: install of %s completed despite the returned error (%v) — staged name %s could not be re-proven (possibly foreign) and is left in place; manual cleanup advised", destPath, instErr, candidate)
			result.Downloaded = true
			result.Replaced = replaced
			d.finalizePosterResult(result, destPath)
			result.Duration = time.Since(startTime)
			return candidate, nil
		}
		result.Error = instErr
		result.Downloaded = false
		result.Replaced = false
		result.LocalPath = ""
		result.Duration = time.Since(startTime)
		return "", result.Error
	case skipped:
		// Ledger-less destructive overwrite refused: keep existing artwork,
		// report skip (reuse the existing path for downstream state).
		result.Skipped = true
		result.Downloaded = false
		result.LocalPath = destPath
		result.Duration = time.Since(startTime)
		return "", nil
	default:
		result.Downloaded = true
		result.Replaced = replaced
		d.finalizePosterResult(result, destPath)
		result.Duration = time.Since(startTime)
		return "", nil
	}
}

func (d *Downloader) promotePosterNoReplace(candidate, destPath string, producerIdentity installedDestIdentity, existed bool, result *DownloadResult, startTime time.Time) (string, error) {
	// overwriteExisting=false — the overwrite leg above terminated already.
	// Wave-51 (codex P2 parity for the legacy promote): the non-overwrite
	// promote must NEVER replace an occupied destination — 'existing
	// artwork is never replaced outside overwrite mode' covers a racer that
	// claimed destPath inside the download→promote window too. The
	// pre-shape plain Rename CLOBBERED that racer on POSIX (replace
	// semantics: its bytes destroyed, no backup, no ledger entry) while
	// Windows's MoveFileW refused — the wave-15 classifier window on the
	// legacy leg, plus a POSIX/Windows parity break. The promote now rides
	// the shared no-replace primitive: a collision keeps the racer's bytes
	// byte-intact and lands exactly the pre-download existing-artwork
	// outcome, and the publish-completed class (the POSIX hard-link
	// fallback's staged-residue legs) is honored like the wave-42 install
	// path — the destination provably carries the candidate bytes and the
	// possibly-foreign candidate name is retained for manual cleanup.
	// Wave-53 (codex P2, PR#215 finding 2): the candidate is now bound to its
	// validated-handle provenance BEFORE the promote publish through
	// promotePosterCandidateNoReplace (the same bindCandidateProvenance +
	// bound-publish discipline the overwrite install uses). A substitute
	// rotated onto the candidate name inside the crop/write→promote window
	// is refused (errStagedInputSubstituted) instead of being published
	// unprovenanced — the legacy leg's last unprovenanced publish surface is
	// closed. The both-fail refusal (finding 3) fails closed there too.
	outcome, promoteErr := promotePosterCandidateNoReplace(d.fs, candidate, destPath, producerIdentity)
	switch outcome {
	case promotePosterCandidateCollision:
		// fullResult carries the FULL download's bookkeeping: reset it to
		// the pre-download existing-artwork outcome so the racer's
		// destination NEVER enters CreatedPaths (a later revert would
		// delete those foreign bytes) — exactly the early-classification
		// leg's shape above.
		result.Downloaded = false
		result.Replaced = false
		if info, serr := d.fs.Stat(destPath); serr == nil {
			result.LocalPath = destPath
			result.Size = info.Size()
		}
		result.Duration = time.Since(startTime)
		return "", nil
	case promotePosterCandidateCompleted:
		result.Downloaded = true
		result.Replaced = false
		d.finalizePosterResult(result, destPath)
		result.Duration = time.Since(startTime)
		return candidate, nil
	case promotePosterCandidateRetained:
		// Substitution (errStagedInputSubstituted) or both-fail refusal
		// (errCandidateProvenanceUnprobeable): the candidate name is
		// possibly foreign — preserve it byte-intact for manual cleanup.
		result.Error = promoteErr
		result.Downloaded = false
		result.Replaced = false
		result.LocalPath = ""
		result.Duration = time.Since(startTime)
		return candidate, result.Error
	case promotePosterCandidateFailed:
		// A plain publish failure — the candidate is provably ours, so the
		// deferred cleanup reaps both scratch names; surface the error.
		result.Downloaded = false
		result.Replaced = false
		result.LocalPath = ""
		result.Size = 0
		result.Error = promoteErr
		result.Duration = time.Since(startTime)
		return "", result.Error
	default: // promotePosterCandidateSucceeded
		result.Downloaded = true
		result.Replaced = existed
		d.finalizePosterResult(result, destPath)
		result.Duration = time.Since(startTime)
		return "", nil
	}
}

// removeScratchIfStillOurs is downloadPoster's wave-65 identity-bound scratch
// cleanup (codex P2, PR#215 finding F1), mirroring http.go's wave-62
// failed-install cleanup: remove the scratch name ONLY when it still provably
// names the object the caller captured at the write instant (dev/inode when
// exposed, then size + mtime). A foreign write rotated onto the name inside
// the crop→cleanup window is preserved byte-intact for manual cleanup
// instead of being destroyed by a pathname Remove. An unproven/unknown
// identity (the write never completed, or the capture failed) retains too —
// never unlink on doubt. A name that already vanished (ENOENT) is a silent
// no-op.
func removeScratchIfStillOurs(fs afero.Fs, path string, id installedDestIdentity, what string) {
	if destStillHoldsInstalledObject(fs, path, id) {
		_ = fs.Remove(path)
		return
	}
	if _, lerr := lstatBackupCandidate(fs, path); !os.IsNotExist(lerr) {
		logging.Warnf("downloadPoster: scratch name %s left in place — it no longer provably names the %s object (foreign substitution or indeterminate); preserved byte-intact for manual cleanup", path, what)
	}
}

// finalizePosterResult points result at the promoted poster, or clears the
// location fields so a caller can never see a dangling (removed) temp path.
func (d *Downloader) finalizePosterResult(result *DownloadResult, destPath string) {
	result.LocalPath = ""
	result.Size = 0
	if info, err := d.fs.Stat(destPath); err == nil {
		result.LocalPath = destPath
		result.Size = info.Size()
	}
}

// cropDownloadedPoster applies the normalized review-page geometry to an
// already-downloaded full source image and writes the cropped poster to dst.
// Returns false when the geometry does not apply to this image (undecodable,
// aspect drift, empty rect); the caller then falls back to the pre-geometry
// behavior with the temp file still in place.
// Wave-67 (codex P2, PR#215): on success the producer's own post-write
// identity record rides back with the bool — CropPosterWithBounds'
// producer-side capture, never a caller-side re-lookup.
func (d *Downloader) cropDownloadedPoster(source []byte, dst string, bounds *models.CropBounds) (bool, installedDestIdentity) {
	cfg, _, derr := image.DecodeConfig(bytes.NewReader(source))
	w, h := cfg.Width, cfg.Height
	if derr != nil || w <= 0 || h <= 0 {
		logging.Warnf("downloadPoster: cannot decode downloaded source for manual crop: %v", derr)
		return false, installedDestIdentity{}
	}

	// Aspect guard: the geometry was normalized against the review-time
	// source; if the downloaded image no longer matches that aspect, the
	// geometry targets a different image — refuse and fall back.
	if bounds.SourceAspect > 0 {
		got := float64(w) / float64(h)
		diff := math.Abs(got - bounds.SourceAspect)
		if diff > 0.01*bounds.SourceAspect {
			logging.Warnf("downloadPoster: manual crop aspect mismatch (crop %.4f, downloaded %.4f); falling back", bounds.SourceAspect, got)
			return false, installedDestIdentity{}
		}
	}

	// Valid() guarantees unit-square containment, so no clamping is needed:
	// rounding stays within [0,w]×[0,h] (the 1e-9 tolerance cannot edge over a
	// pixel boundary) — only degenerate rounding needs a guard.
	fw, fh := float64(w), float64(h)
	left := int(math.Round(bounds.X * fw))
	top := int(math.Round(bounds.Y * fh))
	right := int(math.Round((bounds.X + bounds.Width) * fw))
	bottom := int(math.Round((bounds.Y + bounds.Height) * fh))
	if right <= left || bottom <= top {
		logging.Warnf("downloadPoster: manual crop geometry collapses to empty rect; falling back")
		return false, installedDestIdentity{}
	}

	cropInfo, cropErr := imageutil.CropPosterWithBoundsReader(d.fs, bytes.NewReader(source), dst, left, top, right, bottom, d.config.MaxPosterHeight)
	if cropErr != nil {
		logging.Warnf("downloadPoster: manual crop failed: %v", cropErr)
		return false, installedDestIdentity{}
	}
	return true, installedIdentityFromFileInfo(cropInfo)
}

// downloadExtrafanart downloads screenshots to the extrafanart subdirectory.
// Extrafanart is used by media centers like Kodi/Plex for background images.
// Note: In the original Javinizer, screenshots and extrafanart are the same thing.
func (d *Downloader) downloadExtrafanart(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, enabled bool, options ...any) ([]DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	if !enabled || len(movie.Screenshots) == 0 {
		return []DownloadResult{}, nil
	}

	extrafanartDir := filepath.Join(destDir, d.config.ScreenshotFolder)
	tmplCtx := d.buildTemplateContext(movie, multipart)
	downloads := d.pathResolver.planScreenshotDownloads(movie, tmplCtx)
	results := make([]DownloadResult, 0, len(downloads))

	for _, screenshot := range downloads {
		select {
		case <-ctx.Done():
			return results, ctx.Err()
		default:
		}

		destPath := filepath.Join(extrafanartDir, screenshot.filename)
		result, err := d.downloadWithRetry(ctx, screenshot.url, destPath, MediaTypeExtrafanart, overwriteExisting, dedup, resolveDownloadLedger(options))
		if err != nil {
			result.Error = err
		}
		results = append(results, *result)
	}

	return results, nil
}

func (d *Downloader) downloadTrailer(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, options ...any) (*DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	if !d.config.DownloadTrailer || movie.TrailerURL == "" {
		return &DownloadResult{Type: MediaTypeTrailer, Downloaded: false}, nil
	}

	tmplCtx := d.buildTemplateContext(movie, multipart)
	destPath := d.pathResolver.ResolveTrailerPath(movie, true, tmplCtx, destDir)

	return d.downloadWithRetry(ctx, movie.TrailerURL, destPath, MediaTypeTrailer, overwriteExisting, dedup, resolveDownloadLedger(options))
}

func (d *Downloader) downloadActressImages(ctx context.Context, movie *models.Movie, destDir string, options ...any) ([]DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	if !d.config.DownloadActress {
		return []DownloadResult{}, nil
	}

	type imageCredit struct {
		actress models.Actress
		name    string
		movie   *models.Movie
	}
	credits := make([]imageCredit, 0)
	if renderCredits, present := movie.RenderingCredits(); present {
		for _, credit := range renderCredits {
			if credit.Suppressed || credit.Actress == nil || (!credit.Actress.Verified && credit.Actress.AmbiguityQuarantined) {
				continue
			}
			canonical := models.FormatActressName(*credit.Actress, models.FormatActressNameOptions{
				JapaneseNames: d.config.ActorJapaneseNames, FirstNameOrder: d.config.ActorFirstNameOrder,
				UnknownActress: d.config.UnknownActressText, UnknownActressMode: d.config.UnknownActressMode,
			})
			name := credit.RenderName(d.config.UseCreditedName, canonical)
			if name == "" {
				continue
			}
			creditMovie := movie.Clone()
			creditMovie.Actresses = []models.Actress{*credit.Actress}
			creditMovie.SetRenderCredits([]models.MovieCredit{credit})
			credits = append(credits, imageCredit{actress: *credit.Actress, name: name, movie: creditMovie})
		}
	} else {
		for i := range movie.Actresses {
			actress := movie.Actresses[i]
			name := models.FormatActressName(actress, models.FormatActressNameOptions{
				JapaneseNames: d.config.ActorJapaneseNames, FirstNameOrder: d.config.ActorFirstNameOrder,
				UnknownActress: d.config.UnknownActressText, UnknownActressMode: d.config.UnknownActressMode,
			})
			if name == "" {
				continue
			}
			legacyMovie := movie.Clone()
			legacyMovie.Actresses = []models.Actress{actress}
			credits = append(credits, imageCredit{actress: actress, name: name, movie: legacyMovie})
		}
	}
	if len(credits) == 0 {
		return []DownloadResult{}, nil
	}

	actressDir := filepath.Join(destDir, d.config.ActressFolder)
	results := make([]DownloadResult, 0, len(credits))
	for _, image := range credits {
		select {
		case <-ctx.Done():
			return results, ctx.Err()
		default:
		}
		if image.actress.ThumbURL == "" {
			continue
		}
		filename := d.generateActressFilename(image.movie, image.name, d.config.ActressFormat)
		if filename == "" {
			filename = fmt.Sprintf("%s.jpg", template.SanitizeFilename(image.name))
		}
		destPath := filepath.Join(actressDir, filename)
		result, err := d.downloadWithRetry(ctx, image.actress.ThumbURL, destPath, MediaTypeActress, overwriteExisting, dedup, resolveDownloadLedger(options))
		if err != nil {
			result.Error = err
		}
		results = append(results, *result)
	}
	return results, nil
}
func (d *Downloader) downloadAllWithExtrafanart(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, extrafanartEnabled bool, options ...any) ([]DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	results := make([]DownloadResult, 0)
	criticalAttempted := 0
	criticalSucceeded := 0

	coverResult, _ := d.downloadCover(ctx, movie, destDir, multipart, overwriteExisting, dedup, resolveDownloadLedger(options))

	if coverResult != nil {
		if coverResult.Error != nil {
			logging.Warnf("downloadAll: cover download failed for %s: %v", movie.ID, coverResult.Error)
		}
		if coverResult.Type == MediaTypeCover && d.config.DownloadCover && movie.Poster.CoverURL != "" && !coverResult.Skipped {
			criticalAttempted++
			if coverResult.Error == nil && coverResult.LocalPath != "" {
				criticalSucceeded++
			}
		}
		results = append(results, *coverResult)
	}

	owner := resolveDownloadOwnerOptions(options)
	posterResult, _ := d.downloadPoster(ctx, movie, destDir, multipart, overwriteExisting, dedup, resolveDownloadLedger(options), owner)
	if posterResult != nil {
		if posterResult.Error != nil {
			logging.Warnf("downloadAll: poster download failed for %s: %v", movie.ID, posterResult.Error)
		}
		if posterResult.Type == MediaTypePoster && d.config.DownloadPoster && !posterResult.Skipped {
			posterURL := movie.Poster.PosterURL
			if posterURL == "" {
				posterURL = movie.Poster.CoverURL
			}
			if posterURL != "" {
				criticalAttempted++
				if posterResult.Error == nil && posterResult.LocalPath != "" {
					criticalSucceeded++
				}
			}
		}
		results = append(results, *posterResult)
	}

	extrafanart, _ := d.downloadExtrafanart(ctx, movie, destDir, multipart, extrafanartEnabled, overwriteExisting, dedup, resolveDownloadLedger(options))
	for i := range extrafanart {
		if extrafanart[i].Error != nil {
			logging.Warnf("downloadAll: extrafanart[%d] download failed for %s: %v", i, movie.ID, extrafanart[i].Error)
		}
	}
	results = append(results, extrafanart...)

	if trailerResult, _ := d.downloadTrailer(ctx, movie, destDir, multipart, overwriteExisting, dedup, resolveDownloadLedger(options)); trailerResult != nil {
		if trailerResult.Error != nil {
			logging.Warnf("downloadAll: trailer download failed for %s: %v", movie.ID, trailerResult.Error)
		}
		results = append(results, *trailerResult)
	}

	partNumber := 0
	if multipart != nil {
		partNumber = multipart.PartNumber
	}
	if partNumber == 0 || partNumber == 1 || overwriteExisting {
		actresses, err := d.downloadActressImages(ctx, movie, destDir, overwriteExisting, dedup, resolveDownloadLedger(options))
		if err != nil {
			logging.Warnf("downloadAll: actress image download aborted for %s: %v", movie.ID, err)
		}
		for i := range actresses {
			if actresses[i].Error != nil {
				logging.Warnf("downloadAll: actress image download failed for %s: %v", movie.ID, actresses[i].Error)
			}
		}
		results = append(results, actresses...)
	}

	if posterResult != nil && errors.Is(posterResult.Error, ErrPosterRecropRequired) {
		return results, fmt.Errorf("download poster: %w", posterResult.Error)
	}
	if criticalAttempted > 0 && criticalSucceeded == 0 {
		return results, &DownloadPartialError{Attempted: criticalAttempted, Succeeded: criticalSucceeded}
	}

	return results, nil
}
