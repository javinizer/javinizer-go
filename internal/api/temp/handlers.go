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
	"github.com/spf13/afero"

	_ "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

var newTempImageHTTPClient = httpclient.NewAdaptiveMediaProxyHTTPClient

func resolveJPGPosterPath(c *gin.Context, dir string, segments ...string) (string, bool) {
	filename := segments[len(segments)-1]
	if !strings.HasSuffix(strings.ToLower(filename), ".jpg") {
		c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
		return "", false
	}
	posterPath, ok := resolvePosterPath(dir, segments...)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
		return "", false
	}
	return posterPath, true
}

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
		tempCfg := rt.GetAPIConfig().TempConfig()
		deps := rt.Deps()
		jobID, filename := c.Param("jobId"), c.Param("filename")

		tempDir := tempCfg.TempDir
		if deps.JobStore != nil {
			if job, ok := deps.JobStore.GetJob(jobID); ok && job.TempDir != "" {
				tempDir = job.TempDir
			}
		}

		posterPath, ok := resolveJPGPosterPath(c, filepath.Join(tempDir, "posters"), jobID, filename)
		if !ok {
			return
		}
		body, err := os.ReadFile(posterPath)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}
		c.Header("Content-Type", "image/jpeg")
		writeImageBody(c, body)
	}
}

// @Router /api/v1/posters/{filename} [get]
// @Summary Serve cropped poster image
// @Description Serves persistent cropped posters from the database. These persist across scraping sessions.
// @Tags temp
// @Param filename path string true "Filename"
// @Success 200 {file} binary
// @Failure 404 {object} contracts.ErrorResponse
func serveCroppedPoster() gin.HandlerFunc {
	return func(c *gin.Context) {
		posterPath, ok := resolveJPGPosterPath(c, filepath.Join("data", "posters"), c.Param("filename"))
		if !ok {
			return
		}
		if _, err := os.Stat(posterPath); err != nil {
			c.JSON(http.StatusNotFound, gin.H{errorResponseKey: notFoundMessage})
			return
		}
		c.Header("Cache-Control", "public, max-age=86400")
		c.File(posterPath)
	}
}

func resolveTempImageClientParams(tempCfg *core.TempNarrowConfig, fetchURL string) (userAgent, referer string) {
	userAgent = tempCfg.ScraperUserAgent
	if userAgent == "" {
		userAgent = config.DefaultUserAgent
	}
	return userAgent, resolveTempImageReferer(fetchURL, tempCfg.ScraperReferer)
}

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
		tempCfg := snap.APIConfig().TempConfig()
		resolvers := snap.DownloadProxyResolvers()

		rawURL, ok := core.RequireQuery(c, "url", "url query parameter is required")
		if !ok {
			return
		}
		parsedURL, err := url.Parse(rawURL)
		if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
			c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "invalid image url"})
			return
		}
		if !tempCfg.ImageCacheEnabled || tempCfg.ImageCacheTTLHours <= 0 {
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
			writeImageResponse(c, body, contentType, cacheControlForTTL(remaining))
			return
		}

		var staleFile afero.File
		var staleCT string
		if state == CacheStale {
			staleFile, staleCT = file, contentType
			defer func() { _ = staleFile.Close() }()
		}

		if err := httpclient.CheckMediaURL(rawURL, tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, tempCfg.TrustedMediaCIDRs...); err != nil {
			if staleFile != nil && serveStaleFile(c, staleFile, staleCT) {
				return
			}
			logging.Warnf("image cache: blocked %s: %v", redactImageURL(normalizedURL), err)
			c.JSON(http.StatusForbidden, gin.H{errorResponseKey: err.Error()})
			return
		}

		userAgent, referer := resolveTempImageClientParams(tempCfg, fetchURL)
		httpClient := newTempImageHTTPClient(tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, 60*time.Second, 0, tempCfg.TrustedMediaCIDRs...)
		defer httpClient.CloseIdleConnections()

		v, _, _ := imageCacheGroup.Do(normalizedURL, func() (any, error) {
			res := fetchAndCache(c.Request.Context(), fs, cacheDir, normalizedURL, fetchURL, httpClient, userAgent, referer, tempCfg.ImageCacheMaxSizeMB)
			if res.persistFailed && len(res.body) == 0 {
				if body, mediaType, berr := fetchBodyToMemory(c.Request.Context(), httpClient, fetchURL, userAgent, referer); berr == nil {
					res.body, res.contentType = body, mediaType
				}
			}
			return res, nil
		})
		result := v.(fetchResult)

		if result.err != nil {
			if result.persistFailed && len(result.body) > 0 {
				writeImageResponse(c, result.body, result.contentType, "private, max-age=300")
				return
			}
			if staleFile != nil && serveStaleFile(c, staleFile, staleCT) {
				return
			}
			kind := "fetch"
			if result.persistFailed {
				kind = "persist"
			}
			logging.Warnf("image cache: %s failed for %s: %v", kind, redactImageURL(normalizedURL), result.err)
			c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to fetch image"})
			return
		}

		if result.cachedPath != "" {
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
			writeImageResponse(c, body, result.contentType, cacheControlForTTL(ttl))
			return
		}
		if len(result.body) > 0 {
			writeImageResponse(c, result.body, result.contentType, "private, max-age=300")
		}
	}
}

func serveStaleFile(c *gin.Context, f afero.File, contentType string) bool {
	body, err := io.ReadAll(f)
	if err != nil {
		logging.Warnf("image cache: failed to serve stale entry: %v", err)
		return false
	}
	writeImageResponse(c, body, contentType, "no-cache")
	return true
}

const imageProxyCSP = "default-src 'none'; sandbox"

func writeImageResponse(c *gin.Context, body []byte, contentType, cacheControl string) {
	c.Header("Content-Type", contentType)
	c.Header("Cache-Control", cacheControl)
	c.Header("X-Content-Type-Options", "nosniff")
	writeImageBody(c, body)
}

func writeImageBody(c *gin.Context, body []byte) {
	c.Header("Content-Security-Policy", imageProxyCSP)
	assetidentity.SetHeaders(c.Writer, assetidentity.FromBytes(body))
	c.Status(http.StatusOK)
	if c.Request.Method == http.MethodHead {
		return
	}
	if _, err := c.Writer.Write(body); err != nil {
		c.AbortWithStatus(http.StatusBadGateway)
	}
}

func serveTempImageUncached(c *gin.Context, tempCfg *core.TempNarrowConfig, downloadURL, rawURL string, resolvers ...models.DownloadProxyResolver) {
	if err := httpclient.CheckMediaURL(rawURL, tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, tempCfg.TrustedMediaCIDRs...); err != nil {
		logging.Warnf("image proxy: blocked %s: %v", redactImageURL(downloadURL), err)
		c.JSON(http.StatusForbidden, gin.H{errorResponseKey: err.Error()})
		return
	}

	httpClient := newTempImageHTTPClient(tempCfg.ProxyConfig, tempCfg.DownloadProxyConfig, resolvers, 60*time.Second, 0, tempCfg.TrustedMediaCIDRs...)
	defer httpClient.CloseIdleConnections()

	userAgent, referer := resolveTempImageClientParams(tempCfg, downloadURL)
	req, err := newTempImageRequest(c.Request.Context(), downloadURL, userAgent, referer)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{errorResponseKey: "failed to create request"})
		return
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		logging.Warnf("image proxy: fetch failed for %s: %v", redactImageURL(downloadURL), err)
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "failed to fetch image"})
		return
	}
	defer func() { _ = httpclient.DrainAndClose(resp.Body) }()

	if resp.StatusCode != http.StatusOK {
		logging.Warnf("image proxy: upstream status %d for %s", resp.StatusCode, redactImageURL(downloadURL))
		c.JSON(http.StatusBadGateway, gin.H{errorResponseKey: "image source returned non-200 status"})
		return
	}
	if _, err := validateImageMediaType(resp.Header.Get("Content-Type")); err != nil {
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
	writeImageResponse(c, body, contentTypeForExt(extForContentType(sniffed)), "private, max-age=300")
}

func resolveTempImageReferer(downloadURL, configuredReferer string) string {
	return httpclient.ResolveMediaReferer(downloadURL, configuredReferer)
}

func resolvePosterPath(dir string, segments ...string) (string, bool) {
	for _, segment := range segments {
		if !isSafePathSegment(segment) {
			return "", false
		}
	}
	path := filepath.Join(append([]string{dir}, segments...)...)
	return path, pathWithinDir(dir, path)
}

func pathWithinDir(dir, path string) bool {
	return strings.HasPrefix(filepath.Clean(path), filepath.Clean(dir)+string(os.PathSeparator))
}

func isSafePathSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/"+string(os.PathSeparator)+"\\") && s == filepath.Base(s)
}

func cacheControlForTTL(remaining time.Duration) string {
	return fmt.Sprintf("private, max-age=%d", min(int64(remaining.Seconds()), 86400))
}

func redactImageURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	u.User, u.RawQuery, u.ForceQuery = nil, "", false
	return u.String()
}
