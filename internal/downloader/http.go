package downloader

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
)

const imageAcceptHeader = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"

const defaultMediaMaxRetries = 2

func (d *Downloader) downloadWithRetry(ctx context.Context, url, destPath string, mediaType MediaType, options ...any) (*DownloadResult, error) {
	return d.downloadAttempts(ctx, url, destPath, mediaType, defaultMediaMaxRetries, options...)
}

func failDownloadResult(result *DownloadResult, startTime time.Time, err error) (*DownloadResult, error) {
	result.Error = err
	result.Duration = time.Since(startTime)
	return result, err
}

func (d *Downloader) beginDownloadReservation(ctx context.Context, overwriteExisting bool, dedup *sync.Map, destPath string, owner downloadOwnerOptions, result *DownloadResult, startTime time.Time) (*downloadReservation, bool, error) {
	if !overwriteExisting {
		return nil, false, nil
	}
	reservation, skipped, reservationErr := acquireDownloadReservation(ctx, dedup, destPath, owner.logicalKey, owner.ownerKey)
	if reservationErr != nil {
		result.Error = reservationErr
		result.Duration = time.Since(startTime)
		return nil, false, reservationErr
	}
	if skipped {
		result.Skipped = true
		result.Duration = time.Since(startTime)
		return nil, true, nil
	}
	return reservation, false, nil
}

func (d *Downloader) inspectDownloadDestination(destPath string, overwriteExisting bool, result *DownloadResult, startTime time.Time) (existed, alreadyPresent bool, err error) {
	info, statErr := d.fs.Stat(destPath)
	if !overwriteExisting {
		if statErr == nil {
			result.LocalPath = destPath
			result.Size = info.Size()
			result.Duration = time.Since(startTime)
			return true, true, nil
		}
		return false, false, nil
	}
	switch {
	case statErr == nil:
		result.Size = info.Size()
		return true, false, nil
	case os.IsNotExist(statErr):
		return false, false, nil
	default:
		result.Error = fmt.Errorf("failed to stat destination: %w", statErr)
		result.Duration = time.Since(startTime)
		return false, false, result.Error
	}
}

func (d *Downloader) downloadAttempts(ctx context.Context, url, destPath string, mediaType MediaType, maxRetries int, options ...any) (finalResult *DownloadResult, finalErr error) {
	startTime := time.Now()
	overwriteExisting, dedup := resolveDownloadOptions(options)
	owner := resolveDownloadOwnerOptions(options)

	result := &DownloadResult{URL: url, LocalPath: destPath, Type: mediaType}

	reservation, skipped, reservationErr := d.beginDownloadReservation(ctx, overwriteExisting, dedup, destPath, owner, result, startTime)
	if reservationErr != nil || skipped {
		return result, reservationErr
	}
	if reservation != nil {
		defer func() { finishDownloadReservation(dedup, destPath, reservation, finalErr == nil) }()
	}

	if err := validateURLScheme(url); err != nil {
		return failDownloadResult(result, startTime, err)
	}
	if err := ctx.Err(); err != nil {
		return failDownloadResult(result, startTime, err)
	}
	if _, alreadyPresent, err := d.inspectDownloadDestination(destPath, overwriteExisting, result, startTime); err != nil || alreadyPresent {
		return result, err
	}

	var req *http.Request
	failure := "failed to create directory: %w"
	err := d.fs.MkdirAll(filepath.Dir(destPath), config.DirPerm)
	if err == nil {
		failure = "failed to create request: %w"
		req, err = http.NewRequestWithContext(ctx, "GET", url, nil)
	}
	if err != nil {
		return failDownloadResult(result, startTime, fmt.Errorf(failure, err))
	}

	if d.config.UserAgent != "" {
		req.Header.Set("User-Agent", d.config.UserAgent)
	}
	switch mediaType {
	case MediaTypeCover, MediaTypePoster, MediaTypeExtrafanart, MediaTypeActress:
		req.Header.Set("Accept", imageAcceptHeader)
	}
	if referer := resolveDownloadReferer(url); referer != "" {
		req.Header.Set("Referer", referer)
	}

	if maxRetries <= 0 {
		return d.downloadOnce(ctx, req, url, destPath, mediaType, startTime, result.Size, options)
	}

	op := &retryableOperation{initialDelay: 100 * time.Millisecond, maxDelay: 10 * time.Second}
	lastResult := result
	if retryErr := op.ExecuteWithRetry(ctx, func() error {
		res, attemptErr := d.downloadOnce(ctx, req.Clone(ctx), url, destPath, mediaType, startTime, result.Size, options)
		lastResult = res
		return attemptErr
	}, maxRetries, redactURL(url)); retryErr != nil {
		return failDownloadResult(lastResult, startTime, retryErr)
	}
	return lastResult, nil
}

func (d *Downloader) cleanupStagedTemp(tempPath, destPath string, id installedDestIdentity, verb string) {
	if destStillHoldsInstalledObject(d.fs, tempPath, id) {
		_ = d.fs.Remove(tempPath)
	} else if _, lerr := lstatBackupCandidate(d.fs, tempPath); !os.IsNotExist(lerr) {
		logging.Warnf("downloader: %s install of %s left staged name %s in place — it no longer provably names the validated download (foreign substitution or indeterminate); preserved byte-intact for manual cleanup", verb, destPath, tempPath)
	}
}

func (d *Downloader) downloadOnce(ctx context.Context, req *http.Request, url, destPath string, mediaType MediaType, startTime time.Time, initialSize int64, options []any) (*DownloadResult, error) {
	result := &DownloadResult{URL: url, LocalPath: destPath, Type: mediaType, Size: initialSize}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return failDownloadResult(result, startTime, fmt.Errorf("failed to download: %w", err))
	}
	idleTimeout := time.Duration(d.config.DownloadTimeout) * time.Second
	var stallBody *StallReader
	if idleTimeout > 0 {
		stallBody = NewStallReader(resp.Body, idleTimeout, ctx)
		resp.Body = stallBody
	}
	defer func() { _ = httpclient.DrainAndClose(resp.Body) }()

	if resp.StatusCode != http.StatusOK {
		return failDownloadResult(result, startTime, &statusError{statusCode: resp.StatusCode})
	}

	tempPath, outFile, err := createDownloadTempFile(d.fs, destPath)
	if err != nil {
		return failDownloadResult(result, startTime, fmt.Errorf("failed to create file: %w", err))
	}

	written, err := io.Copy(outFile, resp.Body)
	if closeErr := outFile.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if stallBody != nil && err == nil {
		stallBody.Disarm()
	}
	removeAndFail := func(cause error) (*DownloadResult, error) {
		_ = d.fs.Remove(tempPath)
		return failDownloadResult(result, startTime, cause)
	}
	if err != nil {
		return removeAndFail(fmt.Errorf("failed to write file: %w", err))
	}
	if written == 0 {
		return removeAndFail(fmt.Errorf("%w: downloaded 0 bytes for %s", errDownloadEmpty, url))
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		return removeAndFail(fmt.Errorf("%w: downloaded %d of %d bytes for %s (truncated)", errDownloadTruncated, written, resp.ContentLength, url))
	}

	if d.shouldCompressImage(mediaType, options) {
		tempPath, written, _ = d.compressDownloadedImage(tempPath, destPath, written, url)
	}

	validatedInfo, validatedHandle, err := validateDownloadedMedia(d.fs, tempPath, resp.Header.Get("Content-Type"), destPath)
	if err != nil {
		return removeAndFail(err)
	}
	provenance := stagedInstallProvenance{
		identity: installedIdentityFromFileInfo(validatedInfo),
		handle:   validatedHandle,
	}

	ledger := resolveDownloadLedger(options)
	var installedID installedDestIdentity
	skipped, replaced, instErr := d.installOverwritingIdentity(ctx, tempPath, destPath, ledger, &installedID, provenance)
	completeDownload := func() (*DownloadResult, error) {
		result.Size, result.Downloaded, result.Replaced, result.producerIdentity = written, true, replaced, installedID
		result.Duration = time.Since(startTime)
		return result, nil
	}
	if instErr != nil {
		if errors.Is(instErr, errStagedInputSubstituted) {
			logging.Warnf("downloader: install of %s refused — staged name %s no longer names the validated download object (foreign substitution after validation); substitute preserved, destination untouched, manual cleanup advised", destPath, tempPath)
			return failDownloadResult(result, startTime, instErr)
		}
		if fsutil.PublishCompleted(instErr) {
			if installedID.known {
				logging.Warnf("downloader: install of %s completed despite the returned error (%v) — staged name %s could not be re-proven (possibly foreign) and is left in place; manual cleanup advised", destPath, instErr, tempPath)
				return completeDownload()
			}
			logging.Warnf("downloader: install of %s completed despite the returned error (%v) but the published identity is unavailable (virtual-fs posture or no dest info binding) — refusing to certify an unproven publish; staged name %s left in place (possibly foreign), manual cleanup advised", destPath, instErr, tempPath)
			return failDownloadResult(result, startTime, instErr)
		}
		d.cleanupStagedTemp(tempPath, destPath, provenance.identity, "failed")
		return failDownloadResult(result, startTime, instErr)
	}
	if skipped {
		d.cleanupStagedTemp(tempPath, destPath, provenance.identity, "skipped")
		result.Skipped = true
		result.LocalPath = destPath
		result.Duration = time.Since(startTime)
		return result, nil
	}
	return completeDownload()
}

var (
	nonMediaContentPrefixes = []string{"text/", "application/json", "application/xml"}
	nonMediaBodyPrefixes    = []string{"<!doctype", "<html", "<head", "<?xml", "<error", "<response", "{"}
)

func validateDownloadedMedia(fs afero.Fs, tempPath, contentType, destPath string) (os.FileInfo, afero.File, error) {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if strings.HasSuffix(ct, "+xml") || slices.ContainsFunc(nonMediaContentPrefixes, func(p string) bool { return strings.HasPrefix(ct, p) }) {
		return nil, nil, fmt.Errorf("downloaded %q instead of media for %s (likely an auth challenge or proxy error response)", ct, destPath)
	}

	f, err := fs.Open(tempPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read downloaded file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("failed to stat downloaded file: %w", err)
	}
	head := make([]byte, 256)
	n, err := f.Read(head)
	if err != nil && !errors.Is(err, io.EOF) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("failed to read downloaded file: %w", err)
	}
	trimmed := strings.TrimSpace(strings.ToLower(string(head[:n])))
	if slices.ContainsFunc(nonMediaBodyPrefixes, func(p string) bool { return strings.HasPrefix(trimmed, p) }) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("downloaded an HTML/JSON document instead of media for %s (likely an auth challenge or proxy error)", destPath)
	}
	return info, f, nil
}

// ValidateMediaFile checks that tempPath is not an HTML, JSON, XML, or text error document disguised as media.
func ValidateMediaFile(fs afero.Fs, tempPath, contentType, destPath string) error {
	_, handle, err := validateDownloadedMedia(fs, tempPath, contentType, destPath)
	if err != nil {
		return err
	}
	_ = handle.Close()
	return nil
}

func resolveDownloadOptions(options []any) (bool, *sync.Map) {
	var overwriteExisting bool
	var dedup *sync.Map
	for _, option := range options {
		switch value := option.(type) {
		case bool:
			overwriteExisting = value
		case *sync.Map:
			dedup = value
		}
	}
	return overwriteExisting, dedup
}

type downloadOwnerOptions struct {
	logicalKey string
	ownerKey   string
}

func resolveDownloadOwnerOptions(options []any) downloadOwnerOptions {
	for _, option := range options {
		if owner, ok := option.(downloadOwnerOptions); ok {
			return owner
		}
	}
	return downloadOwnerOptions{}
}

const downloadOwnerClaimPrefix = "\x00poster-owner:"

type downloadOwnerClaim struct {
	logicalKey string
	ownerKey   string
	done       chan struct{}
	mu         sync.Mutex
	destPath   string
	success    bool
}

func ownerClaimKey(logicalKey string) string {
	return downloadOwnerClaimPrefix + strings.ToLower(strings.TrimSpace(logicalKey))
}

// PrimeDownloadOwners registers one deterministic owner per logical key.
func PrimeDownloadOwners(dedup *sync.Map, owners map[string]string) {
	if dedup == nil {
		return
	}
	for logicalKey, ownerKey := range owners {
		logicalKey = strings.ToLower(strings.TrimSpace(logicalKey))
		ownerKey = strings.TrimSpace(ownerKey)
		if logicalKey == "" || ownerKey == "" {
			continue
		}
		dedup.LoadOrStore(ownerClaimKey(logicalKey), &downloadOwnerClaim{
			logicalKey: logicalKey,
			ownerKey:   ownerKey,
			done:       make(chan struct{}),
		})
	}
}

func (c *downloadOwnerClaim) bindDestination(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.destPath == "" {
		c.destPath = path
		return true
	}
	return c.destPath == path
}

func (c *downloadOwnerClaim) outcome() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.destPath, c.success
}

func (c *downloadOwnerClaim) complete(success bool) {
	c.mu.Lock()
	c.success = success
	c.mu.Unlock()
	close(c.done)
}

type downloadReservation struct {
	done    chan struct{}
	success bool
	claim   *downloadOwnerClaim
}

func acquireDownloadReservation(ctx context.Context, dedup *sync.Map, destPath string, ownerArgs ...string) (*downloadReservation, bool, error) {
	if dedup == nil {
		return nil, false, nil
	}
	logicalKey, ownerKey := "", ""
	if len(ownerArgs) > 0 {
		logicalKey = strings.ToLower(strings.TrimSpace(ownerArgs[0]))
	}
	if len(ownerArgs) > 1 {
		ownerKey = strings.TrimSpace(ownerArgs[1])
	}
	claimKey := ownerClaimKey(logicalKey)
	for {
		var claim *downloadOwnerClaim
		if logicalKey != "" && ownerKey != "" {
			if value, ok := dedup.Load(claimKey); ok {
				claim, _ = value.(*downloadOwnerClaim)
				if claim != nil && claim.ownerKey != ownerKey {
					select {
					case <-claim.done:
						dest, success := claim.outcome()
						if success && dest == destPath {
							return nil, true, nil
						}
						continue
					case <-ctx.Done():
						return nil, false, ctx.Err()
					}
				}
				if claim != nil && !claim.bindDestination(destPath) {
					claim = nil
				}
			}
		}
		value, loaded := dedup.LoadOrStore(destPath, &downloadReservation{done: make(chan struct{}), claim: claim})
		if !loaded {
			return value.(*downloadReservation), false, nil
		}
		reservation, ok := value.(*downloadReservation)
		if !ok {
			return nil, true, nil
		}
		select {
		case <-reservation.done:
			if reservation.success {
				return nil, true, nil
			}
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

func completeAndDeleteOwnerClaim(dedup *sync.Map, claim *downloadOwnerClaim, success bool) {
	claim.complete(success)
	key := ownerClaimKey(claim.logicalKey)
	if current, ok := dedup.Load(key); ok && current == claim {
		dedup.Delete(key)
	}
}

func finishDownloadReservation(dedup *sync.Map, destPath string, reservation *downloadReservation, success bool) {
	if reservation == nil {
		return
	}
	reservation.success = success
	if !success {
		dedup.Delete(destPath)
	}
	if reservation.claim != nil {
		completeAndDeleteOwnerClaim(dedup, reservation.claim, success)
	}
	close(reservation.done)
}

func releaseDownloadOwnerClaim(dedup *sync.Map, logicalKey, ownerKey string) {
	if dedup == nil || strings.TrimSpace(logicalKey) == "" || strings.TrimSpace(ownerKey) == "" {
		return
	}
	value, ok := dedup.Load(ownerClaimKey(logicalKey))
	claim, claimOK := value.(*downloadOwnerClaim)
	if !ok || !claimOK || claim.ownerKey != strings.TrimSpace(ownerKey) {
		return
	}
	completeAndDeleteOwnerClaim(dedup, claim, false)
}

// ReleaseDownloadOwnerClaim releases a primed poster owner when the complete apply item exits before the poster reservation can do so (for example after a pre-apply skip, organize failure, or recovered panic).
func ReleaseDownloadOwnerClaim(dedup *sync.Map, logicalKey, ownerKey string) {
	releaseDownloadOwnerClaim(dedup, logicalKey, ownerKey)
}

func uniqueTempPath(destPath, suffix string) string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return fsutil.HiddenTempPath(destPath, "."+hex.EncodeToString(buf)+"."+suffix)
}

const downloadTempClaimTries = 8

func createDownloadTempFile(fs afero.Fs, destPath string) (string, afero.File, error) {
	for attempt := 0; attempt < downloadTempClaimTries; attempt++ {
		tempPath := uniqueTempPath(destPath, "tmp")
		outFile, err := fs.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
		switch {
		case err == nil:
			fsutil.SetHiddenAttribute(fs, tempPath)
			return tempPath, outFile, nil
		case os.IsExist(err):
			continue
		default:
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("download temp names exhausted for %s after %d attempts", destPath, downloadTempClaimTries)
}

type retryableOperation struct {
	initialDelay time.Duration
	maxDelay     time.Duration
}

func (ro *retryableOperation) ExecuteWithRetry(ctx context.Context, attemptFn func() error, maxRetries int, url string) error {
	if maxRetries < 0 {
		maxRetries = 0
	}

	var lastErr error
	totalAttempts := maxRetries + 1

	for attempt := 0; attempt < totalAttempts; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if err := attemptFn(); err == nil {
			return nil
		} else {
			lastErr = err
		}

		if !isRetryableError(lastErr) {
			return fmt.Errorf("download failed after %d attempt(s): %s returned %w", attempt+1, url, lastErr)
		}

		if attempt == totalAttempts-1 {
			break
		}

		retryAttempt := attempt + 1
		delay := ro.initialDelay * time.Duration(1<<uint(retryAttempt-1))
		if delay > ro.maxDelay {
			delay = ro.maxDelay
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}

	return fmt.Errorf("download failed after %d attempt(s): %s returned %w", totalAttempts, url, lastErr)
}

type statusError struct {
	statusCode int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.statusCode)
}

// IsRetryableStatusCode reports whether an HTTP status code is transient and safe to retry.
func IsRetryableStatusCode(statusCode int) bool {
	switch statusCode {
	case http.StatusServiceUnavailable,
		http.StatusInternalServerError,
		http.StatusTooManyRequests,
		http.StatusGatewayTimeout,
		http.StatusRequestTimeout:
		return true
	default:
		return false
	}
}

// IsRetryableError reports whether an error is transient and safe to retry.
func IsRetryableError(err error) bool {
	return isRetryableError(err)
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	var sErr *statusError
	if errors.As(err, &sErr) {
		return IsRetryableStatusCode(sErr.statusCode)
	}
	if errors.Is(err, errDownloadStalled) || errors.Is(err, errDownloadTruncated) || errors.Is(err, errDownloadEmpty) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	var dnsErr *net.DNSError
	var opErr *net.OpError
	return errors.As(err, &netErr) || errors.As(err, &dnsErr) || errors.As(err, &opErr)
}

func validateURLScheme(urlStr string) error {
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}

	scheme := strings.ToLower(parsedURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme '%s': only http and https are allowed", scheme)
	}

	return nil
}

func resolveMediaReferer(downloadURL, configuredReferer string) string {
	return httpclient.ResolveMediaReferer(downloadURL, configuredReferer)
}

func resolveDownloadReferer(downloadURL string) string {
	return resolveMediaReferer(downloadURL, "")
}
