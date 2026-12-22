// Package poster provides a deep module that encapsulates poster crop, download-from-URL, and SSRF validation logic.
package poster

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/javinizer/javinizer-go/internal/models"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/downloader"
	httpclientiface "github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/spf13/afero"
)

const (
	maxPosterSize              = 50 << 20
	posterDownloadMaxRetries   = 2
	posterDownloadInitialDelay = 100 * time.Millisecond
)

type cropResult struct {
	CroppedPath       string
	FullPath          string
	CroppedURL        string
	SourceFull        bool
	SourceWidth       int
	SourceHeight      int
	SourceRevision    uint64
	SourceFingerprint string
}

// PosterManagerInterface defines the contract for poster operations.
type PosterManagerInterface interface {
	CropWithBounds(ctx context.Context, jobID, posterID string, x, y, width, height, maxPosterHeight int) (*cropResult, error)
	DownloadFromURL(ctx context.Context, jobID, posterID, rawURL, userAgent, referer string) (*cropResult, error)
	StagePosterDownload(ctx context.Context, req StagePosterRequest) (*StagedPoster, error)
	PromoteStagedPoster(staged *StagedPoster) (*cropResult, error)
	DiscardStagedPoster(staged *StagedPoster)
}

type ssrfCheckFunc func(rawURL string) error

// PosterManager implements PosterManagerInterface using an afero filesystem, a temporary directory, and an HTTP client.
type PosterManager struct {
	fs          afero.Fs
	tempDir     string
	httpClient  httpclientiface.HTTPClient
	idleTimeout time.Duration
	ssrfCheck   ssrfCheckFunc
}

// NewPosterManager creates a PosterManager backed by the given filesystem, temp directory root, and HTTP client.
func NewPosterManager(fs afero.Fs, tempDir string, httpClient httpclientiface.HTTPClient, idleTimeout time.Duration) *PosterManager {
	return &PosterManager{
		fs:          fs,
		tempDir:     tempDir,
		httpClient:  httpClient,
		idleTimeout: idleTimeout,
		ssrfCheck:   ssrf.CheckURL,
	}
}

// WithSSRFCheck returns a copy of the PosterManager with the provided SSRF check function.
func (pm *PosterManager) WithSSRFCheck(fn ssrfCheckFunc) *PosterManager {
	cp := *pm
	cp.ssrfCheck = fn
	return &cp
}

// CropWithBounds re-crops a temp poster for a given job using the supplied pixel bounds.
func (pm *PosterManager) CropWithBounds(_ context.Context, jobID, posterID string, x, y, width, height, maxPosterHeight int) (*cropResult, error) {
	source, err := pm.prepareManualCrop(jobID, posterID)
	if err != nil {
		return nil, err
	}

	sourcePath, croppedPath := source.path, source.croppedPath

	left := x
	top := y
	right := x + width
	bottom := y + height

	stagedPath := uniqueStagedSibling(croppedPath, "tmp")
	if _, err := imageutil.CropPosterWithBounds(pm.fs, sourcePath, stagedPath, left, top, right, bottom, maxPosterHeight); err != nil {
		if rmErr := pm.fs.Remove(stagedPath); rmErr != nil && !os.IsNotExist(rmErr) {
			logging.Warnf("staged crop cleanup failed for %s: %v", stagedPath, rmErr)
		}
		return nil, fmt.Errorf("crop failed: %w", err)
	}
	if err := pm.installStagedPreview(croppedPath, stagedPath); err != nil {
		_ = pm.fs.Remove(stagedPath)
		return nil, err
	}

	croppedURL := fmt.Sprintf("/api/v1/temp/posters/%s/%s.jpg?v=%d", url.PathEscape(jobID), url.PathEscape(posterID), time.Now().UnixMilli())

	result := &cropResult{
		CroppedPath:       croppedPath,
		FullPath:          sourcePath,
		CroppedURL:        croppedURL,
		SourceFull:        source.isFull,
		SourceRevision:    source.identity.Revision,
		SourceFingerprint: source.identity.Fingerprint,
	}
	if w, h, err := imageutil.ImageDimensions(pm.fs, sourcePath); err == nil {
		result.SourceWidth = w
		result.SourceHeight = h
	}
	return result, nil
}

// DownloadFromURL downloads a poster image from rawURL, validates the URL with SSRF checks, writes the full image, and attempts an automatic crop (falling back to a simple copy if cropping fails).
func (pm *PosterManager) DownloadFromURL(ctx context.Context, jobID, posterID, rawURL, userAgent, referer string) (*cropResult, error) {
	target, err := pm.prepareDownloadTarget(jobID, posterID, rawURL)
	if err != nil {
		return nil, err
	}

	tempPosterDir, tempFullPath, tempCroppedPath := target.dir, target.fullPath, target.croppedPath

	tempDownloadPath, err := pm.fetchPosterToTemp(ctx, rawURL, userAgent, referer, tempPosterDir, posterID)
	if err != nil {
		return nil, err
	}

	fullParked := uniqueStagedSibling(tempFullPath, "dlbak")
	hadFull := false
	if _, stErr := pm.fs.Stat(tempFullPath); stErr == nil {
		if rnErr := pm.fs.Rename(tempFullPath, fullParked); rnErr != nil {
			_ = pm.fs.Remove(tempDownloadPath)
			return nil, fmt.Errorf("failed to park previous full poster: %w", rnErr)
		}
		hadFull = true
	} else if !os.IsNotExist(stErr) {
		_ = pm.fs.Remove(tempDownloadPath)
		return nil, fmt.Errorf("failed to inspect previous full poster: %w", stErr)
	}
	_ = pm.fs.Remove(tempFullPath)
	if err := pm.fs.Rename(tempDownloadPath, tempFullPath); err != nil {
		_ = pm.fs.Remove(tempDownloadPath)
		if hadFull {
			if rrErr := pm.fs.Rename(fullParked, tempFullPath); rrErr != nil {
				logging.Warnf("poster restore %s: %v", tempFullPath, rrErr)
			}
		}
		return nil, fmt.Errorf("failed to finalize image download: %w", err)
	}

	cropParked := uniqueStagedSibling(tempCroppedPath, "dlbak")
	hadCrop := false
	if _, stErr := pm.fs.Stat(tempCroppedPath); stErr == nil {
		if rnErr := pm.fs.Rename(tempCroppedPath, cropParked); rnErr != nil {
			_ = pm.fs.Remove(tempFullPath)
			if hadFull {
				if rrErr := pm.fs.Rename(fullParked, tempFullPath); rrErr != nil {
					logging.Warnf("poster restore %s: %v", tempFullPath, rrErr)
				}
			}
			return nil, fmt.Errorf("failed to park previous cropped poster: %w", rnErr)
		}
		hadCrop = true
	} else if !os.IsNotExist(stErr) {
		_ = pm.fs.Remove(tempFullPath)
		if hadFull {
			if rrErr := pm.fs.Rename(fullParked, tempFullPath); rrErr != nil {
				logging.Warnf("poster restore %s: %v", tempFullPath, rrErr)
			}
		}
		return nil, fmt.Errorf("failed to inspect previous cropped poster: %w", stErr)
	}

	success := false
	defer func() {
		if !success {
			_ = pm.fs.Remove(tempFullPath)
			_ = pm.fs.Remove(tempCroppedPath)
			if hadFull {
				if rrErr := pm.fs.Rename(fullParked, tempFullPath); rrErr != nil {
					logging.Warnf("poster restore %s: %v", tempFullPath, rrErr)
				}
			}
			if hadCrop {
				if rrErr := pm.fs.Rename(cropParked, tempCroppedPath); rrErr != nil {
					logging.Warnf("poster restore %s: %v", tempCroppedPath, rrErr)
				}
			}
			return
		}
		_ = pm.fs.Remove(fullParked)
		_ = pm.fs.Remove(cropParked)
	}()

	identity, err := assetidentity.Measure(pm.fs, tempFullPath)
	if err != nil {
		return nil, fmt.Errorf("failed to measure downloaded poster: %w", err)
	}

	if _, err := imageutil.CropPosterFromCover(pm.fs, tempFullPath, tempCroppedPath, 0); err != nil {
		_ = pm.fs.Remove(tempCroppedPath)
		if copyErr := copyFile(pm.fs, tempFullPath, tempCroppedPath); copyErr != nil {
			_ = pm.fs.Remove(tempFullPath)
			return nil, fmt.Errorf("failed to create poster image: %w", copyErr)
		}
	}

	sourceWidth, sourceHeight, _ := imageutil.ImageDimensions(pm.fs, tempFullPath)

	croppedURL := fmt.Sprintf("/api/v1/temp/posters/%s/%s.jpg?v=%d", url.PathEscape(jobID), url.PathEscape(posterID), time.Now().UnixMilli())

	success = true
	return &cropResult{
		CroppedPath:       tempCroppedPath,
		FullPath:          tempFullPath,
		CroppedURL:        croppedURL,
		SourceFull:        true,
		SourceWidth:       sourceWidth,
		SourceHeight:      sourceHeight,
		SourceRevision:    identity.Revision,
		SourceFingerprint: identity.Fingerprint,
	}, nil
}

func (pm *PosterManager) fetchPosterToTemp(ctx context.Context, rawURL, userAgent, referer, tempPosterDir, posterID string) (string, error) {
	for attempt := 0; ; attempt++ {
		tempPath, retryable, err := pm.fetchPosterAttempt(ctx, rawURL, userAgent, referer, tempPosterDir, posterID)
		if err == nil {
			return tempPath, nil
		}
		if !retryable || attempt >= posterDownloadMaxRetries || ctx.Err() != nil {
			return "", err
		}
		delay := posterDownloadInitialDelay * time.Duration(1<<uint(attempt))
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

func (pm *PosterManager) fetchPosterAttempt(ctx context.Context, rawURL, userAgent, referer, tempPosterDir, posterID string) (string, bool, error) {
	downloadReq, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return "", false, fmt.Errorf("invalid URL: %w", err)
	}
	if userAgent != "" {
		downloadReq.Header.Set("User-Agent", userAgent)
	}
	downloadReq.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	if resolvedReferer := httpclientiface.ResolveMediaReferer(rawURL, referer); resolvedReferer != "" {
		downloadReq.Header.Set("Referer", resolvedReferer)
	}

	resp, err := pm.httpClient.Do(downloadReq)
	if err != nil {
		return "", downloader.IsRetryableError(err), fmt.Errorf("failed to download image: %w", err)
	}
	defer func() { _ = drainAndClose(resp.Body) }()

	var stallBody *downloader.StallReader
	if pm.idleTimeout > 0 {
		stallBody = downloader.NewStallReader(resp.Body, pm.idleTimeout, ctx)
		resp.Body = stallBody
	}

	if resp.StatusCode != http.StatusOK {
		return "", downloader.IsRetryableStatusCode(resp.StatusCode), fmt.Errorf("image download failed with status %d", resp.StatusCode)
	}

	tmpFile, err := afero.TempFile(pm.fs, tempPosterDir, posterID+"-full-*.tmp")
	if err != nil {
		return "", false, fmt.Errorf("failed to create temp file: %w", err)
	}
	tempDownloadPath := tmpFile.Name()

	written, err := io.Copy(tmpFile, io.LimitReader(resp.Body, maxPosterSize+1))
	closeErr := tmpFile.Close()
	if stallBody != nil && err == nil && written < maxPosterSize+1 {
		stallBody.Disarm()
	}
	if err != nil {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", downloader.IsRetryableError(err), fmt.Errorf("failed to write image: %w", err)
	}
	if closeErr != nil {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", false, fmt.Errorf("failed to close temp file: %w", closeErr)
	}

	if written >= maxPosterSize+1 {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", false, fmt.Errorf("image too large (max 50 MB)")
	}
	if written == 0 {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", true, fmt.Errorf("downloaded empty poster image (0 bytes)")
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", true, fmt.Errorf("downloaded poster image truncated (%d of %d bytes)", written, resp.ContentLength)
	}
	if err := downloader.ValidateMediaFile(pm.fs, tempDownloadPath, resp.Header.Get("Content-Type"), posterID); err != nil {
		_ = pm.fs.Remove(tempDownloadPath)
		return "", false, err
	}

	return tempDownloadPath, false, nil
}

type manualCropSource struct {
	path, croppedPath string
	isFull            bool
	identity          assetidentity.AssetRevision
}

func (pm *PosterManager) prepareManualCrop(jobID, posterID string) (manualCropSource, error) {
	if err := ValidateJobID(jobID); err != nil {
		return manualCropSource{}, err
	}
	if err := validatePosterID(posterID); err != nil {
		return manualCropSource{}, err
	}

	tempPosterDir := filepath.Join(pm.tempDir, "posters", jobID)
	sourcePath := filepath.Join(tempPosterDir, fmt.Sprintf("%s-full.jpg", posterID))
	sourceIsFull := true

	if _, err := pm.fs.Stat(sourcePath); err != nil {
		sourcePath = filepath.Join(tempPosterDir, fmt.Sprintf("%s.jpg", posterID))
		sourceIsFull = false
	}

	if _, err := pm.fs.Stat(sourcePath); err != nil {
		return manualCropSource{}, fmt.Errorf("source poster not found for manual crop: %w", err)
	}
	identity, err := assetidentity.Measure(pm.fs, sourcePath)
	if err != nil {
		return manualCropSource{}, fmt.Errorf("failed to measure source poster: %w", err)
	}

	croppedPath := filepath.Join(tempPosterDir, fmt.Sprintf("%s.jpg", posterID))

	return manualCropSource{
		path: sourcePath, croppedPath: croppedPath, isFull: sourceIsFull, identity: identity,
	}, validatePathsWithinDir(tempPosterDir, sourcePath, croppedPath)
}

type posterDownloadTarget struct {
	dir, fullPath, croppedPath string
}

func (pm *PosterManager) prepareDownloadTarget(jobID, posterID, rawURL string) (posterDownloadTarget, error) {
	if err := ValidateJobID(jobID); err != nil {
		return posterDownloadTarget{}, err
	}
	if err := validatePosterID(posterID); err != nil {
		return posterDownloadTarget{}, err
	}

	if err := pm.ssrfCheck(rawURL); err != nil {
		return posterDownloadTarget{}, fmt.Errorf("SSRF validation failed: %w", err)
	}

	tempPosterDir := filepath.Join(pm.tempDir, "posters", jobID)
	if err := pm.fs.MkdirAll(tempPosterDir, configDirPermTemp); err != nil {
		return posterDownloadTarget{}, fmt.Errorf("failed to create temp poster directory: %w", err)
	}

	tempFullPath := filepath.Join(tempPosterDir, fmt.Sprintf("%s-full.jpg", posterID))
	tempCroppedPath := filepath.Join(tempPosterDir, fmt.Sprintf("%s.jpg", posterID))

	return posterDownloadTarget{
		dir: tempPosterDir, fullPath: tempFullPath, croppedPath: tempCroppedPath,
	}, validatePathsWithinDir(tempPosterDir, tempFullPath, tempCroppedPath)
}

func validatePosterID(posterID string) error {
	if posterID == "" || posterID == "." || posterID == ".." {
		return fmt.Errorf("invalid poster ID: %q", posterID)
	}
	if strings.ContainsAny(posterID, "/\\") {
		return fmt.Errorf("invalid poster ID: %q must not contain path separators", posterID)
	}
	return nil
}

// ValidateJobID ensures the jobID is a safe, non-empty path component with no directory traversal.
func ValidateJobID(jobID string) error {
	_, err := models.ParseJobID(jobID)
	return err
}

func validatePathsWithinDir(dir string, paths ...string) error {
	cleanDir := filepath.Clean(dir) + string(os.PathSeparator)
	for _, path := range paths {
		if !strings.HasPrefix(filepath.Clean(path), cleanDir) {
			return fmt.Errorf("path %q escapes directory %q", path, dir)
		}
	}
	return nil
}

func copyFile(fs afero.Fs, src, dst string) (retErr error) {
	in, err := fs.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open source file: %w", err)
	}
	defer func() { _ = in.Close() }()

	out, err := fs.Create(dst)
	if err != nil {
		return fmt.Errorf("failed to create destination file: %w", err)
	}
	defer func() {
		if closeErr := out.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("failed to close destination file: %w", closeErr)
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("failed to copy file contents: %w", err)
	}
	return nil
}

func drainAndClose(body io.ReadCloser) error {
	if body == nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 1<<20))
	return body.Close()
}

var _ PosterManagerInterface = (*PosterManager)(nil)

const configDirPermTemp = 0755
