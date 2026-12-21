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

func (d *Downloader) downloadAttempts(ctx context.Context, url, destPath string, mediaType MediaType, maxRetries int, options ...any) (finalResult *DownloadResult, finalErr error) {
	startTime := time.Now()
	overwriteExisting, dedup := resolveDownloadOptions(options)
	owner := resolveDownloadOwnerOptions(options)

	result := &DownloadResult{
		URL:        url,
		LocalPath:  destPath,
		Type:       mediaType,
		Downloaded: false,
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

	if err := validateURLScheme(url); err != nil {
		result.Error = err
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	select {
	case <-ctx.Done():
		result.Error = ctx.Err()
		result.Duration = time.Since(startTime)
		return result, result.Error
	default:
	}

	// Classify twice on overwrite: fail-fast before downloading, then again
	// under the destination lock so concurrent ops cannot both choose "create".
	if overwriteExisting {
		info, err := d.fs.Stat(destPath)
		switch {
		case err == nil:
			result.Size = info.Size()
		case os.IsNotExist(err):
		default:
			result.Error = fmt.Errorf("failed to stat destination: %w", err)
			result.Duration = time.Since(startTime)
			return result, result.Error
		}
	} else if info, err := d.fs.Stat(destPath); err == nil {
		result.Size = info.Size()
		result.Duration = time.Since(startTime)
		return result, nil
	}

	var req *http.Request
	failure := "failed to create directory: %w"
	err := d.fs.MkdirAll(filepath.Dir(destPath), config.DirPerm)
	if err == nil {
		failure = "failed to create request: %w"
		req, err = http.NewRequestWithContext(ctx, "GET", url, nil)
	}
	if err != nil {
		result.Error = fmt.Errorf(failure, err)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	if d.config.UserAgent != "" {
		req.Header.Set("User-Agent", d.config.UserAgent)
	}
	switch mediaType {
	case MediaTypeCover, MediaTypePoster, MediaTypeExtrafanart, MediaTypeActress:
		// Keep apply-time image representation negotiation aligned with the
		// review poster fetch. A content-negotiating host must return the same
		// bytes for the later fingerprint comparison to be meaningful.
		req.Header.Set("Accept", imageAcceptHeader)
	}
	if referer := resolveDownloadReferer(url); referer != "" {
		req.Header.Set("Referer", referer)
	}

	if maxRetries <= 0 {
		return d.downloadOnce(ctx, req, url, destPath, mediaType, startTime, result.Size, options)
	}

	op := &retryableOperation{
		initialDelay: 100 * time.Millisecond,
		maxDelay:     10 * time.Second,
	}

	lastResult := result
	retryErr := op.ExecuteWithRetry(ctx, func() error {
		res, attemptErr := d.downloadOnce(ctx, req.Clone(ctx), url, destPath, mediaType, startTime, result.Size, options)
		lastResult = res
		return attemptErr
	}, maxRetries, redactURL(url))

	if retryErr != nil {
		lastResult.Error = retryErr
		lastResult.Duration = time.Since(startTime)
		return lastResult, retryErr
	}

	return lastResult, nil
}

func (d *Downloader) downloadOnce(ctx context.Context, req *http.Request, url, destPath string, mediaType MediaType, startTime time.Time, initialSize int64, options []any) (*DownloadResult, error) {
	result := &DownloadResult{
		URL:        url,
		LocalPath:  destPath,
		Type:       mediaType,
		Size:       initialSize,
		Downloaded: false,
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		result.Error = fmt.Errorf("failed to download: %w", err)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}
	idleTimeout := time.Duration(d.config.DownloadTimeout) * time.Second
	var stallBody *StallReader
	if idleTimeout > 0 {
		stallBody = NewStallReader(resp.Body, idleTimeout, ctx)
		resp.Body = stallBody
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	if resp.StatusCode != http.StatusOK {
		result.Error = &statusError{statusCode: resp.StatusCode}
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	tempPath, outFile, err := createDownloadTempFile(d.fs, destPath)
	if err != nil {
		result.Error = fmt.Errorf("failed to create file: %w", err)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	written, err := io.Copy(outFile, resp.Body)
	closeErr := outFile.Close()
	if err == nil && closeErr != nil {
		err = closeErr
	}

	if stallBody != nil && err == nil {
		stallBody.Disarm()
	}

	if err != nil {
		_ = d.fs.Remove(tempPath)
		result.Error = fmt.Errorf("failed to write file: %w", err)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	// Reject empty 200 responses before overwriting existing artwork.
	if written == 0 {
		_ = d.fs.Remove(tempPath)
		result.Error = fmt.Errorf("%w: downloaded 0 bytes for %s", errDownloadEmpty, url)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	// Only positive Content-Length proves truncation (0=unspecified, -1=chunked).
	if resp.ContentLength > 0 && written != resp.ContentLength {
		_ = d.fs.Remove(tempPath)
		result.Error = fmt.Errorf("%w: downloaded %d of %d bytes for %s (truncated)", errDownloadTruncated, written, resp.ContentLength, url)
		result.Duration = time.Since(startTime)
		return result, result.Error
	}

	// Shrink oversized artwork before validation so the install provenance
	// snapshot below already describes the final bytes.
	if d.shouldCompressImage(mediaType, options) {
		tempPath, written, _ = d.compressDownloadedImage(tempPath, destPath, written, url)
	}

	validatedInfo, validatedHandle, err := validateDownloadedMedia(d.fs, tempPath, resp.Header.Get("Content-Type"), destPath)
	if err != nil {
		_ = d.fs.Remove(tempPath)
		result.Error = err
		result.Duration = time.Since(startTime)
		return result, result.Error
	}
	// Pass the validated handle and its fstat identity into installOverwriting
	// so a swap after validation cannot publish unverified bytes.
	provenance := stagedInstallProvenance{
		identity: installedIdentityFromFileInfo(validatedInfo),
		handle:   validatedHandle,
	}

	ledger := resolveDownloadLedger(options)
	var installedID installedDestIdentity
	skipped, replaced, instErr := d.installOverwritingIdentity(ctx, tempPath, destPath, ledger, &installedID, provenance)
	if instErr != nil {
		// Retain tempPath on substitution so a foreign file is never unlinked.
		if errors.Is(instErr, errStagedInputSubstituted) {
			logging.Warnf("downloader: install of %s refused — staged name %s no longer names the validated download object (foreign substitution after validation); substitute preserved, destination untouched, manual cleanup advised", destPath, tempPath)
			result.Error = instErr
			result.Duration = time.Since(startTime)
			return result, result.Error
		}
		// ErrPublishCompleted means dest has the new bytes, while tempPath may
		// now name a foreign object and must not be removed. Refuse to certify
		// success if installedID is unknown.
		if fsutil.PublishCompleted(instErr) {
			if installedID.known {
				logging.Warnf("downloader: install of %s completed despite the returned error (%v) — staged name %s could not be re-proven (possibly foreign) and is left in place; manual cleanup advised", destPath, instErr, tempPath)
				result.producerIdentity = installedID
				result.Size = written
				result.Downloaded = true
				result.Replaced = replaced
				result.Duration = time.Since(startTime)
				return result, nil
			}
			logging.Warnf("downloader: install of %s completed despite the returned error (%v) but the published identity is unavailable (virtual-fs posture or no dest info binding) — refusing to certify an unproven publish; staged name %s left in place (possibly foreign), manual cleanup advised", destPath, instErr, tempPath)
			result.Error = instErr
			result.Duration = time.Since(startTime)
			return result, result.Error
		}
		// Remove tempPath only while it still matches the validated identity.
		if destStillHoldsInstalledObject(d.fs, tempPath, provenance.identity) {
			_ = d.fs.Remove(tempPath)
		} else if _, lerr := lstatBackupCandidate(d.fs, tempPath); !os.IsNotExist(lerr) {
			logging.Warnf("downloader: failed install of %s left staged name %s in place — it no longer provably names the validated download (foreign substitution or indeterminate); preserved byte-intact for manual cleanup", destPath, tempPath)
		}
		result.Error = instErr
		result.Duration = time.Since(startTime)
		return result, result.Error
	}
	if skipped {
		// Remove tempPath only while it still matches the validated identity.
		if destStillHoldsInstalledObject(d.fs, tempPath, provenance.identity) {
			_ = d.fs.Remove(tempPath)
		} else if _, lerr := lstatBackupCandidate(d.fs, tempPath); !os.IsNotExist(lerr) {
			logging.Warnf("downloader: skipped install of %s left staged name %s in place — it no longer provably names the validated download (foreign substitution or indeterminate); preserved byte-intact for manual cleanup", destPath, tempPath)
		}
		result.Skipped = true
		result.Downloaded = false
		result.LocalPath = destPath // the preserved existing artwork
		result.Duration = time.Since(startTime)
		return result, nil
	}

	result.Size = written
	result.Downloaded = true
	result.Replaced = replaced
	result.producerIdentity = installedID
	result.Duration = time.Since(startTime)

	return result, nil
}

// validateDownloadedMedia rejects provably non-media payloads (text/HTML/JSON/XML)
// while passing unknown binary bytes through. On success it returns the open
// handle and its fstat identity for provenance-bound installation.
func validateDownloadedMedia(fs afero.Fs, tempPath, contentType, destPath string) (os.FileInfo, afero.File, error) {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	// Any declared text/* type is provably not image/video payload —
	// "text/plain" prose like "rate limit exceeded" must not reach
	// replaceFile. Media arrives as image/*, video/*, octet-stream, or an
	// undeclared type (checked by content below).
	if strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "application/json") ||
		strings.HasPrefix(ct, "application/xml") ||
		strings.HasSuffix(ct, "+xml") {
		return nil, nil, fmt.Errorf("downloaded %q instead of media for %s (likely an auth challenge or proxy error response)", ct, destPath)
	}

	f, err := fs.Open(tempPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read downloaded file: %w", err)
	}

	// Capture the validated object's identity THROUGH THE HANDLE before the
	// sniff read: on OsFs this is fstat — dev/inode, size, and mtime of
	// exactly the object being sniffed. InstallOverwriting's provenance gate
	// compares the staged name against this snapshot, never against a later
	// path re-lookup of the mutable temp name.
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
	if strings.HasPrefix(trimmed, "<!doctype") || strings.HasPrefix(trimmed, "<html") ||
		strings.HasPrefix(trimmed, "<head") || strings.HasPrefix(trimmed, "<?xml") ||
		strings.HasPrefix(trimmed, "<error") || strings.HasPrefix(trimmed, "<response") ||
		strings.HasPrefix(trimmed, "{") {
		_ = f.Close()
		return nil, nil, fmt.Errorf("downloaded an HTML/JSON document instead of media for %s (likely an auth challenge or proxy error)", destPath)
	}
	return info, f, nil
}

// ValidateMediaFile checks that tempPath is not an HTML, JSON, XML, or text
// error document disguised as media.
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

// downloadOwnerOptions carries the apply phase's deterministic owner claim
// into the poster reservation. Empty values retain the legacy first-arrival
// reservation behavior for direct downloader callers.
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

// downloadOwnerClaim is primed before apply fan-out. The owner binds the
// concrete destination when it starts; workers for a different destination
// under the same logical movie key do not get incorrectly skipped.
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

// PrimeDownloadOwners registers one deterministic owner per logical key. It
// is safe to call with an existing map and never overwrites a prior claim.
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

// acquireDownloadReservation accepts optional logicalKey, ownerKey arguments
// so the pre-registered owner gets the first reservation even when worker
// scheduling is arbitrary. Existing direct callers may omit them.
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

func finishDownloadReservation(dedup *sync.Map, destPath string, reservation *downloadReservation, success bool) {
	if reservation == nil {
		return
	}
	reservation.success = success
	if !success {
		dedup.Delete(destPath)
	}
	if reservation.claim != nil {
		reservation.claim.complete(success)
		claimKey := ownerClaimKey(reservation.claim.logicalKey)
		if current, ok := dedup.Load(claimKey); ok && current == reservation.claim {
			dedup.Delete(claimKey)
		}
	}
	close(reservation.done)
}

// releaseDownloadOwnerClaim unblocks the next sibling when the primed owner
// has no poster work (for example, no source URL or overwrite disabled).
func releaseDownloadOwnerClaim(dedup *sync.Map, logicalKey, ownerKey string) {
	if dedup == nil || strings.TrimSpace(logicalKey) == "" || strings.TrimSpace(ownerKey) == "" {
		return
	}
	key := ownerClaimKey(logicalKey)
	value, ok := dedup.Load(key)
	claim, claimOK := value.(*downloadOwnerClaim)
	if !ok || !claimOK || claim.ownerKey != strings.TrimSpace(ownerKey) {
		return
	}
	claim.complete(false)
	if current, exists := dedup.Load(key); exists && current == claim {
		dedup.Delete(key)
	}
}

// ReleaseDownloadOwnerClaim releases a primed poster owner when the complete
// apply item exits before the poster reservation can do so (for example after
// a pre-apply skip, organize failure, or recovered panic).
func ReleaseDownloadOwnerClaim(dedup *sync.Map, logicalKey, ownerKey string) {
	releaseDownloadOwnerClaim(dedup, logicalKey, ownerKey)
}

func uniqueTempPath(destPath, suffix string) string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return fsutil.HiddenTempPath(destPath, "."+hex.EncodeToString(buf)+"."+suffix)
}

// downloadTempClaimTries bounds the exclusive temp-name claim loop; every
// collision (or racing claimant) costs one draw.
const downloadTempClaimTries = 8

// createDownloadTempFile claims a fresh staging file with O_CREATE|O_EXCL so
// an existing occupant is never truncated.
func createDownloadTempFile(fs afero.Fs, destPath string) (string, afero.File, error) {
	for attempt := 0; attempt < downloadTempClaimTries; attempt++ {
		tempPath := uniqueTempPath(destPath, "tmp")
		outFile, err := fs.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
		switch {
		case err == nil:
			fsutil.SetHiddenAttribute(fs, tempPath)
			return tempPath, outFile, nil
		case os.IsExist(err):
			continue // a racer (or a stale shard) owns this draw — draw again
		default:
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("download temp names exhausted for %s after %d attempts", destPath, downloadTempClaimTries)
}

// retryableOperation wraps an attempt function with retry logic for transient errors.
type retryableOperation struct {
	initialDelay time.Duration
	maxDelay     time.Duration
}

// ExecuteWithRetry runs attemptFn with exponential backoff for retryable errors.
// It retries on errors classified as retryable by isRetryableError, and fails
// immediately on non-retryable errors.
// Exponential backoff formula: delay = min(initialDelay * 2^(retryAttempt-1), maxDelay)
// Context cancellation is respected during backoff delays and attempts.
func (ro *retryableOperation) ExecuteWithRetry(ctx context.Context, attemptFn func() error, maxRetries int, url string) error {
	if maxRetries < 0 {
		maxRetries = 0
	}

	var lastErr error
	totalAttempts := maxRetries + 1 // Initial attempt + retries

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

// statusError represents an HTTP status code error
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

// isRetryableError determines if an error is retryable (503, 500, 429, network errors)
// Returns false for non-retryable errors (404, 403, 401, 400)
func isRetryableError(err error) bool {
	if err == nil {
		return false
	}

	var sErr *statusError
	if errors.As(err, &sErr) {
		return IsRetryableStatusCode(sErr.statusCode)
	}

	if errors.Is(err, errDownloadStalled) ||
		errors.Is(err, errDownloadTruncated) ||
		errors.Is(err, errDownloadEmpty) {
		return true
	}

	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}

	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// validateURLScheme checks if the URL uses http or https scheme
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

// ResolveMediaReferer selects a compatible Referer header for media requests.
// Delegates to httpclient.ResolveMediaReferer.
func resolveMediaReferer(downloadURL, configuredReferer string) string {
	return httpclient.ResolveMediaReferer(downloadURL, configuredReferer)
}

// resolveDownloadReferer selects a compatible Referer header for media downloads.
func resolveDownloadReferer(downloadURL string) string {
	return resolveMediaReferer(downloadURL, "")
}
