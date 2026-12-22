package placeholder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

type skipFilterKey struct{}

// WithSkipFilter returns a derived context that instructs FilterURLs to bypass HTTP checks.
func WithSkipFilter(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipFilterKey{}, true)
}

// ShouldSkipFilter reports whether placeholder filtering has been disabled on ctx.
func ShouldSkipFilter(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	skip, _ := ctx.Value(skipFilterKey{}).(bool)
	return skip
}

func isPlaceholder(ctx context.Context, client *resty.Client, url string, cfg Config) (bool, error) {
	if url == "" {
		return false, fmt.Errorf("empty URL")
	}

	if !cfg.Enabled {
		return false, nil
	}

	hashSet := make(map[string]bool, len(cfg.Hashes))
	for _, h := range cfg.Hashes {
		hashSet[h] = true
	}

	resp, err := client.R().SetContext(ctx).Head(url)
	if err != nil {
		return false, fmt.Errorf("HEAD request failed: %w", err)
	}

	if resp.StatusCode() == 404 {
		logging.Debugf("placeholder: 404 response for %s, treating as missing", url)
		return false, nil
	}

	if resp.StatusCode() >= 400 {
		return false, models.NewScraperStatusError("placeholder", resp.StatusCode(), "HEAD request failed")
	}

	contentLengthStr := resp.Header().Get("Content-Length")
	logging.Debugf("placeholder: HEAD check for %s: Content-Length=%s, threshold=%d", url, contentLengthStr, cfg.Threshold)

	if contentLengthStr != "" {
		contentLength, err := strconv.ParseInt(contentLengthStr, 10, 64)
		if err == nil && contentLength >= cfg.Threshold {
			return false, nil
		}
	}

	httpClient := client.GetClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("download request creation failed: %w", err)
	}

	for k, vv := range client.Header {
		if strings.EqualFold(k, "Accept-Encoding") {
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}

	downloadResp, err := httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("download failed: %w", err)
	}
	defer func() { _ = downloadResp.Body.Close() }()

	if downloadResp.StatusCode == http.StatusNotFound {
		logging.Debugf("placeholder: 404 response on download for %s, treating as missing", url)
		return false, nil
	}

	if downloadResp.StatusCode >= 400 {
		return false, models.NewScraperStatusError("placeholder", downloadResp.StatusCode, "download failed")
	}

	hasher := sha256.New()
	bodySize, err := streamAndHash(io.LimitReader(downloadResp.Body, cfg.Threshold), hasher)
	if err != nil {
		return false, fmt.Errorf("streaming hash failed: %w", err)
	}

	logging.Debugf("placeholder: Streamed %s: size=%d", url, bodySize)

	if bodySize >= cfg.Threshold {
		return false, nil
	}

	hashStr := hex.EncodeToString(hasher.Sum(nil))

	if hashSet[hashStr] {
		logging.Debugf("placeholder: Placeholder detected for %s via hash match: %s", url, hashStr)
		return true, nil
	}

	return false, nil
}

func streamAndHash(r io.Reader, h hash.Hash) (int64, error) {
	buf := make([]byte, 32*1024)
	var total int64
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			total += int64(n)
			_, _ = h.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return total, readErr
		}
	}
	return total, nil
}

const maxConcurrentChecks = 8

// FilterURLs returns retained URLs and the number of confirmed placeholders removed.
func FilterURLs(ctx context.Context, client *resty.Client, urls []string, cfg Config) ([]string, int) {
	if len(urls) == 0 || !cfg.Enabled || ShouldSkipFilter(ctx) {
		return urls, 0
	}

	placeholders := make([]bool, len(urls))
	sem := make(chan struct{}, maxConcurrentChecks)
	var wg sync.WaitGroup
	for i, url := range urls {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			found, err := isPlaceholder(ctx, client, url, cfg)
			if err != nil {
				logging.Warnf("placeholder: check failed for %s: %v", url, err)
				return
			}
			placeholders[i] = found
		})
	}
	wg.Wait()

	filtered := make([]string, 0, len(urls))
	filteredCount := 0
	for i, url := range urls {
		if placeholders[i] {
			filteredCount++
		} else {
			filtered = append(filtered, url)
		}
	}

	if filteredCount > 0 {
		logging.Debugf("placeholder: Filtered %d placeholder screenshots", filteredCount)
	}

	return filtered, filteredCount
}

// FilterDMMURLs filters DMM placeholder screenshots according to settings and logs when any are removed.
func FilterDMMURLs(ctx context.Context, client *resty.Client, settings *models.ScraperSettings, urls []string, logPrefix string) []string {
	if len(urls) == 0 {
		return urls
	}
	cfg := ConfigFromSettings(settings, DefaultDMMPlaceholderHashes)
	filtered, count := FilterURLs(ctx, client, urls, cfg)
	if count > 0 && logPrefix != "" {
		logging.Debugf("%s: Filtered %d placeholder screenshots", logPrefix, count)
	}
	return filtered
}
