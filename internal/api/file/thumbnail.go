package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "image/gif"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/spf13/afero"
)

const (
	thumbnailDefaultSize     = 256
	thumbnailMinSize         = 64
	thumbnailMaxSize         = 512
	thumbnailJPEGQuality     = 80
	thumbnailMaxImageBytes   = 40 << 20
	thumbnailVideoTimeout    = 20 * time.Second
	thumbnailCacheShard      = "thumbnails"
	thumbnailEvictEveryWrite = 50
	thumbnailCacheFallbackMB = 256
	thumbnailFallbackSeekSec = 30.0
	thumbnailSeekFraction    = 0.1
)

var (
	thumbnailImageExts     = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true}
	thumbnailVideoDemuxers = map[string]string{
		".mp4": "mov", ".mov": "mov", ".m4v": "mov",
		".mkv": "matroska", ".webm": "matroska",
		".avi": "avi", ".wmv": "asf", ".flv": "flv",
		".mpg": "mpeg", ".mpeg": "mpeg", ".m2ts": "mpegts", ".ts": "mpegts",
	}
	// ffmpegFormatWhitelist keeps ffmpeg off demuxers such as hls, concat and dash,
	// which open further files that the allowed-directory check never saw.
	ffmpegFormatWhitelist = strings.Join(slices.Compact(slices.Sorted(maps.Values(thumbnailVideoDemuxers))), ",")

	errThumbnailUnavailable = errors.New("thumbnail unavailable")
	errFFmpegNotFound       = errors.New("ffmpeg not found")

	ffmpegFallbackPaths = []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg"}
	// Windows has no /dev/stdin, so ffmpeg reopens the validated path there.
	videoInputFromStdin = runtime.GOOS != "windows"
)

type thumbnailer struct {
	findFFmpeg    func() (string, error)
	runFFmpeg     func(ctx context.Context, ffmpeg string, args []string, stdin *os.File) ([]byte, error)
	probeDuration func(ctx context.Context, path string) float64
	videoSlots    chan struct{}
	imageSlots    chan struct{}
	writes        atomic.Int64
}

func newThumbnailer() *thumbnailer {
	return &thumbnailer{
		findFFmpeg:    lookupFFmpeg(ffmpegFallbackPaths),
		runFFmpeg:     runFFmpegProcess,
		probeDuration: probeVideoDuration,
		videoSlots:    make(chan struct{}, 2),
		imageSlots:    make(chan struct{}, 4),
	}
}

// lookupFFmpeg resolves ffmpeg once. GUI launches (desktop app) often have a
// minimal PATH, so common install locations are checked as a fallback.
func lookupFFmpeg(fallbacks []string) func() (string, error) {
	return sync.OnceValues(func() (string, error) {
		if p, err := exec.LookPath("ffmpeg"); err == nil {
			return p, nil
		}
		for _, candidate := range fallbacks {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
		}
		return "", errFFmpegNotFound
	})
}

func runFFmpegProcess(ctx context.Context, ffmpeg string, args []string, stdin *os.File) ([]byte, error) {
	cmd := exec.CommandContext(ctx, ffmpeg, args...) //nolint:gosec // G204: ffmpeg is resolved by lookupFFmpeg and args are built by ffmpegFrameArgs; the only path is the allowlist-validated file
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func probeVideoDuration(ctx context.Context, path string) float64 {
	info, err := mediainfo.Analyze(ctx, path)
	if err != nil || info == nil {
		return 0
	}
	return info.Duration
}

// @Summary Get file thumbnail
// @Description Returns a thumbnail for an image or video file inside the allowed directories. Video frames require ffmpeg; 404 when no thumbnail can be produced.
// @Tags file
// @Produce image/jpeg
// @Param path query string true "Absolute file path"
// @Param size query int false "Longest edge in pixels (64-512, default 256)"
// @Success 200 {file} binary
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 403 {object} contracts.ErrorResponse
// @Failure 404 {object} contracts.ErrorResponse
// @Router /api/v1/browse/thumbnail [get]
func serveThumbnail(rt *core.APIRuntime) gin.HandlerFunc {
	return newThumbnailer().handler(rt)
}

func (t *thumbnailer) handler(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		rawPath := strings.TrimSpace(c.Query("path"))
		if rawPath == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "path query parameter is required"})
			return
		}
		size := parseThumbnailSize(c.Query("size"))

		cleaned := filepath.Clean(rawPath)
		dir, name := filepath.Split(cleaned)
		if name == "" || name == "." || name == ".." {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "path must point to a file"})
			return
		}
		ext := strings.ToLower(filepath.Ext(name))
		isImage, isVideo := thumbnailImageExts[ext], thumbnailVideoDemuxers[ext] != ""
		if !isImage && !isVideo {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: errThumbnailUnavailable.Error()})
			return
		}

		apiCfg := rt.GetAPIConfig()
		validDir, err := core.ValidateScanPath(dir, apiCfg.SecurityConfig())
		if err != nil {
			apperrors.WriteAPIError(c, err)
			return
		}

		root, err := os.OpenRoot(validDir)
		if err != nil {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: errThumbnailUnavailable.Error()})
			return
		}
		defer func() { _ = root.Close() }()
		src, err := root.Open(name)
		if err != nil {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: errThumbnailUnavailable.Error()})
			return
		}
		defer func() { _ = src.Close() }()
		info, err := src.Stat()
		if err != nil || !info.Mode().IsRegular() {
			c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: errThumbnailUnavailable.Error()})
			return
		}

		fullPath := filepath.Join(validDir, name)
		key := thumbnailCacheKey(fullPath, size, info)
		etag := `"` + key[:32] + `"`
		if match := c.GetHeader("If-None-Match"); match != "" && match == etag {
			c.Status(http.StatusNotModified)
			return
		}

		tempCfg := apiCfg.TempConfig()
		fs := rt.Deps().GetFs()
		cachePath := filepath.Join(tempCfg.TempDir, "image-cache", thumbnailCacheShard, key+".jpg")
		data, cached := readThumbnailCache(fs, cachePath)
		if !cached {
			if isImage {
				data, err = t.imageThumbnail(c.Request.Context(), src, size)
			} else {
				data, err = t.videoThumbnail(c.Request.Context(), src, fullPath, size)
			}
			if err != nil {
				if !errors.Is(err, errFFmpegNotFound) && !errors.Is(err, context.Canceled) {
					logging.Debugf("thumbnail: %s: %v", fullPath, err)
				}
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: errThumbnailUnavailable.Error()})
				return
			}
			t.writeCache(fs, tempCfg, cachePath, data)
		}
		contentType := http.DetectContentType(data)

		c.Header("Cache-Control", "private, max-age=86400")
		c.Header("ETag", etag)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, contentType, data)
	}
}

func parseThumbnailSize(raw string) int {
	size, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || size <= 0 {
		return thumbnailDefaultSize
	}
	return min(max(size, thumbnailMinSize), thumbnailMaxSize)
}

func thumbnailCacheKey(path string, size int, info os.FileInfo) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("v1|%s|%d|%d|%d", path, size, info.Size(), info.ModTime().UnixNano())))
	return hex.EncodeToString(sum[:])
}

func acquire(ctx context.Context, slots chan struct{}) (func(), error) {
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *thumbnailer) imageThumbnail(ctx context.Context, src io.Reader, size int) ([]byte, error) {
	release, err := acquire(ctx, t.imageSlots)
	if err != nil {
		return nil, err
	}
	defer release()
	data, err := io.ReadAll(io.LimitReader(src, thumbnailMaxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	if len(data) > thumbnailMaxImageBytes {
		return nil, fmt.Errorf("image exceeds %d bytes", thumbnailMaxImageBytes)
	}
	out, _, err := imageutil.FitImage(data, imageutil.FitLimits{MaxWidth: size, MaxHeight: size, Quality: thumbnailJPEGQuality})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (t *thumbnailer) videoThumbnail(ctx context.Context, src *os.File, fullPath string, size int) ([]byte, error) {
	ffmpeg, err := t.findFFmpeg()
	if err != nil {
		return nil, err
	}
	release, err := acquire(ctx, t.videoSlots)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, thumbnailVideoTimeout)
	defer cancel()

	offset := thumbnailFallbackSeekSec
	if duration := t.probeDuration(ctx, fullPath); duration > 0 {
		offset = min(duration*thumbnailSeekFraction, max(duration-1, 0))
	}

	input, stdin := fullPath, (*os.File)(nil)
	if videoInputFromStdin {
		input, stdin = "/dev/stdin", src
	}

	for _, seek := range []float64{offset, 0} {
		if stdin != nil {
			if _, err = stdin.Seek(0, io.SeekStart); err != nil {
				return nil, fmt.Errorf("rewind video: %w", err)
			}
		}
		var out []byte
		out, err = t.runFFmpeg(ctx, ffmpeg, ffmpegFrameArgs(input, seek, size), stdin)
		if err == nil && len(out) > 0 {
			return out, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if err == nil {
		err = errors.New("ffmpeg produced no frame")
	}
	return nil, err
}

func ffmpegFrameArgs(input string, seek float64, size int) []string {
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		// ffmpeg picks the demuxer from file contents, so a playlist disguised as a
		// video could otherwise make the server fetch URLs or read files outside the
		// allowed directories.
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", ffmpegFormatWhitelist,
		"-ss", strconv.FormatFloat(seek, 'f', 2, 64),
		"-i", input,
		"-frames:v", "1", "-an", "-sn", "-dn",
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", size, size),
		"-f", "image2pipe", "-c:v", "mjpeg", "-q:v", "4",
		"pipe:1",
	}
}

func readThumbnailCache(fs afero.Fs, path string) ([]byte, bool) {
	data, err := afero.ReadFile(fs, path)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

func (t *thumbnailer) writeCache(fs afero.Fs, tempCfg *core.TempNarrowConfig, cachePath string, data []byte) {
	if tempCfg.TempDir == "" {
		return
	}
	cacheRoot := filepath.Join(tempCfg.TempDir, "image-cache")
	stageDir := filepath.Join(cacheRoot, ".tmp")
	if err := fs.MkdirAll(stageDir, 0o755); err != nil {
		return
	}
	if err := fs.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return
	}
	staged, err := afero.TempFile(fs, stageDir, "thumb-*")
	if err != nil {
		return
	}
	stagedName := staged.Name()
	_, werr := staged.Write(data)
	cerr := staged.Close()
	if werr != nil || cerr != nil {
		_ = fs.Remove(stagedName)
		return
	}
	if err := fs.Rename(stagedName, cachePath); err != nil {
		_ = fs.Remove(stagedName)
		return
	}

	if t.writes.Add(1)%thumbnailEvictEveryWrite != 0 {
		return
	}
	limitMB := tempCfg.ImageCacheMaxSizeMB
	if limitMB <= 0 {
		limitMB = thumbnailCacheFallbackMB
	}
	if _, removed, err := worker.EvictImageCacheToSize(fs, tempCfg.TempDir, int64(limitMB)<<20, cachePath); err != nil {
		logging.Warnf("thumbnail cache: size eviction failed: %v", err)
	} else if removed > 0 {
		logging.Infof("thumbnail cache: evicted %d entr(ies) to enforce the %d MB quota", removed, limitMB)
	}
}
