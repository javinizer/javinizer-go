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

var maxPosterVerifyBytes int64 = 64 << 20

func readVerificationBound(r io.Reader) ([]byte, error) {
	lr := &io.LimitedReader{R: r, N: maxPosterVerifyBytes + 1}
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (d *Downloader) downloadSingleAsset(ctx context.Context, enabled bool, rawURL string, mediaType MediaType, resolveDest func(*template.Context) string, movie *models.Movie, multipart *MultipartInfo, options []any) (*DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	if !enabled || rawURL == "" {
		return &DownloadResult{Type: mediaType, Downloaded: false}, nil
	}
	destPath := resolveDest(d.buildTemplateContext(movie, multipart))
	return d.downloadWithRetry(ctx, rawURL, destPath, mediaType, overwriteExisting, dedup, resolveDownloadLedger(options))
}

func (d *Downloader) downloadCover(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, options ...any) (*DownloadResult, error) {
	return d.downloadSingleAsset(ctx, d.config.DownloadCover, movie.Poster.CoverURL, MediaTypeCover, func(tmplCtx *template.Context) string {
		return d.pathResolver.ResolveFanartPath(movie, nil, true, tmplCtx, destDir)
	}, movie, multipart, options)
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
	autoFallback := movie.Poster.ShouldCropPoster || (sourceWasCover &&
		(d.config.PosterFallbackMode == "center" || d.config.PosterFallbackMode == "fit"))

	if !manualIntent && !autoFallback {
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

	result := &DownloadResult{URL: posterURL, Type: MediaTypePoster}
	reservation, skipped, reservationErr := d.beginDownloadReservation(ctx, overwriteExisting, dedup, destPath, owner, result, startTime)
	if reservationErr != nil || skipped {
		return result, reservationErr
	}
	if reservation != nil {
		defer func() { finishDownloadReservation(dedup, destPath, reservation, finalErr == nil) }()
	}

	existed, alreadyPresent, statErr := d.inspectDownloadDestination(destPath, overwriteExisting, result, startTime)
	if statErr != nil || alreadyPresent {
		return result, statErr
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

	fullPath := uniqueTempPath(destPath, "full.tmp")
	stagedRetained := ""
	var fullIdentity installedDestIdentity
	defer func() {
		if stagedRetained != fullPath {
			removeScratchIfStillOurs(d.fs, fullPath, fullIdentity, "downloaded")
		}
	}()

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
		failPosterResult(fullResult, cropErr, startTime, false)
		return fullResult, cropErr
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
		cropOK, cropIdentity = d.cropDownloadedPoster(verifiedSource, cropPath, bounds)
		if cropOK {
			fsutil.SetHiddenAttribute(d.fs, cropPath)
			candidate = cropPath
			cropped = true
		}
	}
	if !cropped && autoFallback {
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
		cropIdentity = installedIdentityFromFileInfo(cropInfo)
	}

	if candidate == cropPath && cropIdentity.known && d.shouldCompressImage(MediaTypePoster, nil) {
		if fitted, _, fittedIdentity := d.compressDownloadedImage(cropPath, destPath, cropIdentity.size, posterURL); fitted != cropPath {
			cropPath, candidate, cropIdentity = fitted, fitted, fittedIdentity
		}
	}
	return cropPath, candidate, cropIdentity, nil
}

func failPosterResult(result *DownloadResult, err error, startTime time.Time, resetSize bool) {
	result.Error = err
	result.Downloaded = false
	result.Replaced = false
	result.LocalPath = ""
	if resetSize {
		result.Size = 0
	}
	result.Duration = time.Since(startTime)
}

func (d *Downloader) completePosterResult(result *DownloadResult, destPath string, replaced bool, startTime time.Time) {
	result.Downloaded = true
	result.Replaced = replaced
	d.finalizePosterResult(result, destPath)
	result.Duration = time.Since(startTime)
}

func (d *Downloader) installPosterOverwrite(ctx context.Context, candidate, destPath string, ledger downloadLedger, producerIdentity installedDestIdentity, result *DownloadResult, startTime time.Time) (string, error) {
	provenance, provErr := bindCandidateProvenanceFn(d.fs, candidate, producerIdentity)
	if provErr != nil {
		if errors.Is(provErr, errStagedInputSubstituted) {
			logging.Warnf("downloadPoster: install of %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between the crop/write and the install-time bind); substitute preserved, destination untouched, manual cleanup advised", destPath, candidate)
		} else {
			logging.Warnf("downloadPoster: install of %s refused — candidate %s could not be proven (path identity capture and no-follow re-open both failed); refusing to publish unauthenticated, destination untouched, candidate preserved for manual cleanup", destPath, candidate)
		}
		failPosterResult(result, provErr, startTime, false)
		return candidate, provErr
	}

	skipped, replaced, instErr := d.installOverwriting(ctx, candidate, destPath, ledger, provenance)
	switch {
	case instErr != nil:
		if errors.Is(instErr, errStagedInputSubstituted) {
			logging.Warnf("downloadPoster: install of %s refused — candidate name %s no longer names the crop/write-produced object (foreign substitution between crop and install); substitute preserved, destination untouched, manual cleanup advised", destPath, candidate)
			failPosterResult(result, instErr, startTime, false)
			return candidate, instErr
		}
		if fsutil.PublishCompleted(instErr) {
			logging.Warnf("downloadPoster: install of %s completed despite the returned error (%v) — staged name %s could not be re-proven (possibly foreign) and is left in place; manual cleanup advised", destPath, instErr, candidate)
			d.completePosterResult(result, destPath, replaced, startTime)
			return candidate, nil
		}
		failPosterResult(result, instErr, startTime, false)
		return "", instErr
	case skipped:
		result.Skipped = true
		result.Downloaded = false
		result.LocalPath = destPath
		result.Duration = time.Since(startTime)
		return "", nil
	default:
		d.completePosterResult(result, destPath, replaced, startTime)
		return "", nil
	}
}

func (d *Downloader) promotePosterNoReplace(candidate, destPath string, producerIdentity installedDestIdentity, existed bool, result *DownloadResult, startTime time.Time) (string, error) {
	outcome, promoteErr := promotePosterCandidateNoReplace(d.fs, candidate, destPath, producerIdentity)
	switch outcome {
	case promotePosterCandidateCollision:
		result.Downloaded = false
		result.Replaced = false
		if info, serr := d.fs.Stat(destPath); serr == nil {
			result.LocalPath = destPath
			result.Size = info.Size()
		}
		result.Duration = time.Since(startTime)
		return "", nil
	case promotePosterCandidateCompleted:
		d.completePosterResult(result, destPath, false, startTime)
		return candidate, nil
	case promotePosterCandidateRetained:
		failPosterResult(result, promoteErr, startTime, false)
		return candidate, promoteErr
	case promotePosterCandidateFailed:
		failPosterResult(result, promoteErr, startTime, true)
		return "", promoteErr
	default:
		d.completePosterResult(result, destPath, existed, startTime)
		return "", nil
	}
}

func removeScratchIfStillOurs(fs afero.Fs, path string, id installedDestIdentity, what string) {
	if destStillHoldsInstalledObject(fs, path, id) {
		_ = fs.Remove(path)
		return
	}
	if _, lerr := lstatBackupCandidate(fs, path); !os.IsNotExist(lerr) {
		logging.Warnf("downloadPoster: scratch name %s left in place — it no longer provably names the %s object (foreign substitution or indeterminate); preserved byte-intact for manual cleanup", path, what)
	}
}

func (d *Downloader) finalizePosterResult(result *DownloadResult, destPath string) {
	result.LocalPath = ""
	result.Size = 0
	if info, err := d.fs.Stat(destPath); err == nil {
		result.LocalPath = destPath
		result.Size = info.Size()
	}
}

func (d *Downloader) cropDownloadedPoster(source []byte, dst string, bounds *models.CropBounds) (bool, installedDestIdentity) {
	cfg, _, derr := image.DecodeConfig(bytes.NewReader(source))
	w, h := cfg.Width, cfg.Height
	if derr != nil || w <= 0 || h <= 0 {
		logging.Warnf("downloadPoster: cannot decode downloaded source for manual crop: %v", derr)
		return false, installedDestIdentity{}
	}

	if bounds.SourceAspect > 0 {
		got := float64(w) / float64(h)
		diff := math.Abs(got - bounds.SourceAspect)
		if diff > 0.01*bounds.SourceAspect {
			logging.Warnf("downloadPoster: manual crop aspect mismatch (crop %.4f, downloaded %.4f); falling back", bounds.SourceAspect, got)
			return false, installedDestIdentity{}
		}
	}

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
		if err := ctx.Err(); err != nil {
			return results, err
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
	return d.downloadSingleAsset(ctx, d.config.DownloadTrailer, movie.TrailerURL, MediaTypeTrailer, func(tmplCtx *template.Context) string {
		return d.pathResolver.ResolveTrailerPath(movie, true, tmplCtx, destDir)
	}, movie, multipart, options)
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
	formatOpts := models.FormatActressNameOptions{
		JapaneseNames: d.config.ActorJapaneseNames, FirstNameOrder: d.config.ActorFirstNameOrder,
		UnknownActress: d.config.UnknownActressText, UnknownActressMode: d.config.UnknownActressMode,
	}
	credits := make([]imageCredit, 0)
	addCredit := func(actress models.Actress, name string, credit *models.MovieCredit) {
		if name == "" {
			return
		}
		creditMovie := movie.Clone()
		creditMovie.Actresses = []models.Actress{actress}
		if credit != nil {
			creditMovie.SetRenderCredits([]models.MovieCredit{*credit})
		}
		credits = append(credits, imageCredit{actress: actress, name: name, movie: creditMovie})
	}
	if renderCredits, present := movie.RenderingCredits(); present {
		for _, credit := range renderCredits {
			if credit.Suppressed || credit.Actress == nil || (!credit.Actress.Verified && credit.Actress.AmbiguityQuarantined) {
				continue
			}
			c := credit
			addCredit(*credit.Actress, credit.RenderName(d.config.UseCreditedName, models.FormatActressName(*credit.Actress, formatOpts)), &c)
		}
	} else {
		for _, actress := range movie.Actresses {
			addCredit(actress, models.FormatActressName(actress, formatOpts), nil)
		}
	}
	if len(credits) == 0 {
		return []DownloadResult{}, nil
	}

	actressDir := filepath.Join(destDir, d.config.ActressFolder)
	results := make([]DownloadResult, 0, len(credits))
	for _, image := range credits {
		if err := ctx.Err(); err != nil {
			return results, err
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
func logDownloadErrors(results []DownloadResult, movieID, format string, withIndex bool) {
	for i := range results {
		if results[i].Error == nil {
			continue
		}
		if withIndex {
			logging.Warnf(format, i, movieID, results[i].Error)
		} else {
			logging.Warnf(format, movieID, results[i].Error)
		}
	}
}

func (d *Downloader) downloadAllWithExtrafanart(ctx context.Context, movie *models.Movie, destDir string, multipart *MultipartInfo, extrafanartEnabled bool, options ...any) ([]DownloadResult, error) {
	overwriteExisting, dedup := resolveDownloadOptions(options)
	baseOpts := []any{overwriteExisting, dedup, resolveDownloadLedger(options)}
	results := make([]DownloadResult, 0)
	criticalAttempted, criticalSucceeded := 0, 0

	recordCritical := func(res *DownloadResult, label string, wantType MediaType, enabled bool, hasURL bool) {
		if res.Error != nil {
			logging.Warnf("downloadAll: %s download failed for %s: %v", label, movie.ID, res.Error)
		}
		if res.Type == wantType && enabled && hasURL && !res.Skipped {
			criticalAttempted++
			if res.Error == nil && res.LocalPath != "" {
				criticalSucceeded++
			}
		}
		results = append(results, *res)
	}

	coverResult, _ := d.downloadCover(ctx, movie, destDir, multipart, baseOpts...)
	recordCritical(coverResult, "cover", MediaTypeCover, d.config.DownloadCover, movie.Poster.CoverURL != "")

	posterResult, _ := d.downloadPoster(ctx, movie, destDir, multipart, append(append([]any(nil), baseOpts...), resolveDownloadOwnerOptions(options))...)
	recordCritical(posterResult, "poster", MediaTypePoster, d.config.DownloadPoster, movie.Poster.PosterURL != "" || movie.Poster.CoverURL != "")

	extrafanart, _ := d.downloadExtrafanart(ctx, movie, destDir, multipart, extrafanartEnabled, baseOpts...)
	logDownloadErrors(extrafanart, movie.ID, "downloadAll: extrafanart[%d] download failed for %s: %v", true)
	results = append(results, extrafanart...)

	if trailerResult, _ := d.downloadTrailer(ctx, movie, destDir, multipart, baseOpts...); trailerResult != nil {
		if trailerResult.Error != nil {
			logging.Warnf("downloadAll: trailer download failed for %s: %v", movie.ID, trailerResult.Error)
		}
		results = append(results, *trailerResult)
	}

	if multipart == nil || multipart.PartNumber == 0 || multipart.PartNumber == 1 || overwriteExisting {
		actresses, err := d.downloadActressImages(ctx, movie, destDir, baseOpts...)
		if err != nil {
			logging.Warnf("downloadAll: actress image download aborted for %s: %v", movie.ID, err)
		}
		logDownloadErrors(actresses, movie.ID, "downloadAll: actress image download failed for %s: %v", false)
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
