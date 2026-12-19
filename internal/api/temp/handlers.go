package temp

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

var newTempImageHTTPClient = httpclient.NewAdaptiveMediaProxyHTTPClient

// serveTempPoster serves temporarily cropped posters from the configured temp directory.
// These are created during batch scraping for preview in the review page.
// @Router /api/v1/temp/posters/{jobId}/{filename} [get]
// @Summary Serve temporary poster image
// @Description Serves temporarily cropped posters from batch jobs. These are ephemeral and preserved when organization fails for retry.
// @Tags temp
// @Param jobId path string true "Job ID"
// @Param filename path string true "Filename"
// @Success 200 {file} binary
// @Failure 404 {object} contracts.ErrorResponse
func serveTempPoster(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		apiCfg := rt.GetAPIConfig()
		tempCfg := apiCfg.TempConfig()
		deps := rt.Deps()

		jobID := c.Param("jobId")
		filename := c.Param("filename")

		// Validate filename has .jpg extension
		if !strings.HasSuffix(strings.ToLower(filename), ".jpg") {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}

		// Get the job's stored TempDir for consistent path resolution
		// This ensures temp posters remain accessible even if system.temp_dir is changed
		// If job is not in memory (evicted after 24h cleanup), falls back to config TempDir
		// This is acceptable for ephemeral temp posters since they're cleaned up on organization
		tempDir := tempCfg.TempDir
		if deps.JobStore != nil {
			if job, ok := deps.JobStore.GetJob(jobID); ok && job.TempDir != "" {
				tempDir = job.TempDir
			}
		}

		posterRoot := filepath.Join(tempDir, "posters")
		posterPath, ok := resolvePosterPath(posterRoot, jobID, filename)
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}

		// Read once and serve those exact bytes. Hashing the path and then
		// reopening it through c.File leaves a replacement window where the
		// identity headers can describe a different poster than the response body.
		body, err := os.ReadFile(posterPath)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}
		c.Header("Content-Type", "image/jpeg")
		writeImageBody(c, body)
	}
}

// serveCroppedPoster serves persistent cropped posters from data/posters/
// These are stored in the database and persist across scraping sessions
// @Router /api/v1/posters/{filename} [get]
// @Summary Serve cropped poster image
// @Description Serves persistent cropped posters from the database. These persist across scraping sessions.
// @Tags temp
// @Param filename path string true "Filename"
// @Success 200 {file} binary
// @Failure 404 {object} contracts.ErrorResponse
func serveCroppedPoster() gin.HandlerFunc {
	return func(c *gin.Context) {
		filename := c.Param("filename")

		if !strings.HasSuffix(strings.ToLower(filename), ".jpg") {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}

		posterDir := filepath.Join("data", "posters")
		posterPath, ok := resolvePosterPath(posterDir, filename)
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}

		// Check if file exists and is accessible before serving
		if _, err := os.Stat(posterPath); err != nil {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}

		// Set cache headers for better performance
		c.Header("Cache-Control", "public, max-age=86400")
		c.File(posterPath)
	}
}

// serveTempImage proxies remote images for preview UI.
// This is used for hotlink-protected sources (e.g., JavBus) where direct browser loads may return 403.
// When server-side image caching is enabled (system.image_cache_enabled), fetched images are persisted
// to disk under {temp_dir}/image-cache/ so they remain available when the source is unreachable.
// Stale-if-error: an expired entry whose re-fetch fails is served from disk rather than erroring.
// @Router /api/v1/temp/image [get]
// @Summary Proxy remote images
// @Description Proxies remote images for preview UI, handling hotlink protection and CORS issues. When image caching is enabled, fetched images are persisted server-side with stale-if-error semantics.
// @Tags temp
// @Param url query string true "Image URL"
// @Success 200 {file} binary
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 403 {object} contracts.ErrorResponse
// @Failure 502 {object} contracts.ErrorResponse
func serveTempImage(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		snap := rt.Snapshot()
		apiCfg := snap.APIConfig()
		tempCfg := apiCfg.TempConfig()
		resolvers := snap.DownloadProxyResolvers()

		rawURL := strings.TrimSpace(c.Query("url"))
		if rawURL == "" {
			c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "url query parameter is required"})
			return
		}

		parsedURL, err := url.Parse(rawURL)
		if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
			c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "invalid image url"})
			return
		}

		cacheEnabled := tempCfg.ImageCacheEnabled && tempCfg.ImageCacheTTLHours > 0
		if !cacheEnabled {
			serveTempImageUncached(c, tempCfg, parsedURL.String(), rawURL, resolvers...)
			return
		}

		fs := rt.Deps().GetFs()
		cacheDir := tempCfg.TempDir
		ttl := time.Duration(tempCfg.ImageCacheTTLHours) * time.Hour

		fetchURL := parsedURL.String()
		keyURL := *parsedURL
		keyURL.Fragment = ""
		normalizedURL := keyURL.String()
		file, contentType, remaining, state := get(fs, cacheDir, normalizedURL, ttl)
		if state == CacheFresh {
			defer func() { _ = file.Close() }()
			body, rerr := io.ReadAll(file)
			if rerr != nil {
				c.AbortWithStatus(http.StatusBadGateway)
				return
			}
			c.Header("Content-Type", contentType)
			c.Header("Cache-Control", cacheControlForTTL(remaining))
			c.Header("X-Content-Type-Options", "nosniff")
			writeImageBody(c, body)
			return
		}

		var staleFile afero.File
		var staleCT string
		if state == CacheStale {
			staleFile = file
			staleCT = contentType
		}
		if staleFile != nil {
			defer func() { _ = staleFile.Close() }()
		}

		if err := httpclient.CheckMediaURL(rawURL, tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers); err != nil {
			if staleFile != nil && serveStaleFile(c, staleFile, staleCT) {
				return
			}
			logging.Warnf("image cache: blocked %s: %v", redactImageURL(normalizedURL), err)
			c.JSON(http.StatusForbidden, gin.H{errorResponseKey: err.Error()})
			return
		}

		userAgent := tempCfg.ScraperUserAgent
		if userAgent == "" {
			userAgent = config.DefaultUserAgent
		}
		referer := resolveTempImageReferer(fetchURL, tempCfg.ScraperReferer)
		httpClient := newTempImageHTTPClient(tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, 60*time.Second, 0)
		defer httpClient.CloseIdleConnections()

		v, ferr, _ := imageCacheGroup.Do(normalizedURL, func() (any, error) {
			res := fetchAndCache(c.Request.Context(), fs, cacheDir, normalizedURL, fetchURL, httpClient, userAgent, referer, tempCfg.ImageCacheMaxSizeMB)
			if res.persistFailed && len(res.body) == 0 {
				body, mediaType, berr := fetchBodyToMemory(c.Request.Context(), httpClient, fetchURL, userAgent, referer)
				if berr == nil {
					res.body = body
					res.contentType = mediaType
				}
			}
			return res, nil
		})
		result := v.(fetchResult)
		_ = ferr

		if result.err != nil {
			if result.persistFailed && len(result.body) > 0 {
				c.Header("Content-Type", result.contentType)
				c.Header("Cache-Control", "private, max-age=300")
				c.Header("X-Content-Type-Options", "nosniff")
				writeImageBody(c, result.body)
				return
			}
			if staleFile != nil && serveStaleFile(c, staleFile, staleCT) {
				return
			}
			if result.persistFailed {
				logging.Warnf("image cache: persist failed for %s: %v", redactImageURL(normalizedURL), result.err)
				c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to fetch image"})
				return
			}
			logging.Warnf("image cache: fetch failed for %s: %v", redactImageURL(normalizedURL), result.err)
			c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to fetch image"})
			return
		}

		if result.cachedPath != "" {
			c.Header("Content-Type", result.contentType)
			c.Header("Cache-Control", cacheControlForTTL(ttl))
			c.Header("X-Content-Type-Options", "nosniff")
			cachedFile, openErr := fs.Open(result.cachedPath)
			if openErr != nil {
				c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to open cached image"})
				return
			}
			body, rerr := io.ReadAll(cachedFile)
			_ = cachedFile.Close()
			if rerr != nil {
				c.AbortWithStatus(http.StatusBadGateway)
				return
			}
			writeImageBody(c, body)
			return
		}

		if len(result.body) > 0 {
			c.Header("Content-Type", result.contentType)
			c.Header("Cache-Control", "private, max-age=300")
			c.Header("X-Content-Type-Options", "nosniff")
			writeImageBody(c, result.body)
		}
	}
}

func serveStaleFile(c *gin.Context, f afero.File, contentType string) bool {
	body, err := io.ReadAll(f)
	if err != nil {
		logging.Warnf("image cache: failed to serve stale entry: %v", err)
		return false
	}
	c.Header("Content-Type", contentType)
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Content-Type-Options", "nosniff")
	writeImageBody(c, body)
	return true
}

const imageProxyCSP = "default-src 'none'; sandbox"

func writeImageBody(c *gin.Context, body []byte) {
	c.Header("Content-Security-Policy", imageProxyCSP)
	assetidentity.SetHeaders(c.Writer, assetidentity.FromBytes(body))
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	c.Status(http.StatusOK)
	if _, err := c.Writer.Write(body); err != nil {
		c.AbortWithStatus(http.StatusBadGateway)
	}
}

func serveTempImageUncached(c *gin.Context, tempCfg *core.TempNarrowConfig, downloadURL, rawURL string, resolvers ...models.DownloadProxyResolver) {
	if err := httpclient.CheckMediaURL(rawURL, tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers); err != nil {
		logging.Warnf("image proxy: blocked %s: %v", redactImageURL(downloadURL), err)
		c.JSON(http.StatusForbidden, gin.H{errorResponseKey: err.Error()})
		return
	}

	httpClient := newTempImageHTTPClient(tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, 60*time.Second, 0)
	defer httpClient.CloseIdleConnections()

	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, downloadURL, nil)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "failed to create request"})
		return
	}

	userAgent := tempCfg.ScraperUserAgent
	if userAgent == "" {
		userAgent = config.DefaultUserAgent
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	if referer := resolveTempImageReferer(downloadURL, tempCfg.ScraperReferer); referer != "" {
		req.Header.Set("Referer", referer)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		logging.Warnf("image proxy: fetch failed for %s: %v", redactImageURL(downloadURL), err)
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to fetch image"})
		return
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	if resp.StatusCode != http.StatusOK {
		logging.Warnf("image proxy: upstream status %d for %s", resp.StatusCode, redactImageURL(downloadURL))
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source returned non-200 status"})
		return
	}

	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]))
	if mediaType != "" && mediaType != octetStream && !isCacheableMediaType(mediaType) {
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source returned unsupported content type"})
		return
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxImageProxyResponseSize+1))
	if len(body) > maxImageProxyResponseSize {
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source response too large"})
		return
	}
	if len(body) == 0 {
		if readErr != nil {
			c.AbortWithStatus(http.StatusBadGateway)
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source returned empty body"})
		return
	}
	sniffed := sniffImageType(body)
	if !isCacheableMediaType(sniffed) {
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source returned non-image content"})
		return
	}

	c.Header("Content-Type", contentTypeForExt(extForContentType(sniffed)))
	c.Header("Cache-Control", "private, max-age=300")
	c.Header("X-Content-Type-Options", "nosniff")
	writeImageBody(c, body)
}

// resolveTempImageReferer selects a compatible Referer for preview image proxy requests.
func resolveTempImageReferer(downloadURL, configuredReferer string) string {
	return httpclient.ResolveMediaReferer(downloadURL, configuredReferer)
}

// isSafePathSegment reports whether s is a single safe path segment: non-empty,
// not "." or "..", and containing no path separators (os.PathSeparator or '/').
// filepath.Base alone is insufficient because filepath.Base("..") == "..",
// which would let a jobID/filename of ".." escape its intended directory.
func resolvePosterPath(dir string, segments ...string) (string, bool) {
	for _, segment := range segments {
		if !isSafePathSegment(segment) {
			return "", false
		}
	}
	parts := append([]string{dir}, segments...)
	path := filepath.Join(parts...)
	return path, pathWithinDir(dir, path)
}

func pathWithinDir(dir, path string) bool {
	cleanPath := filepath.Clean(path)
	cleanDir := filepath.Clean(dir) + string(os.PathSeparator)
	return strings.HasPrefix(cleanPath, cleanDir)
}

func isSafePathSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	if strings.ContainsAny(s, "/"+string(os.PathSeparator)+"\\") {
		return false
	}
	return s == filepath.Base(s)
}

func cacheControlForTTL(remaining time.Duration) string {
	maxAge := int64(remaining.Seconds())
	if maxAge > 86400 {
		maxAge = 86400
	}
	return fmt.Sprintf("private, max-age=%d", maxAge)
}

func redactImageURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	return u.String()
}
