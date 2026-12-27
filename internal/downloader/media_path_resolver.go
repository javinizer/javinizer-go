package downloader

import (
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

// MediaPathResolver computes media file paths (poster, fanart, trailer, screenshots) without downloading.
type MediaPathResolver struct {
	cfg    organizer.MediaFormatConfig
	engine template.EngineInterface
}

// NewMediaPathResolver creates a resolver that computes media file paths using the given format config and template engine.
func NewMediaPathResolver(cfg organizer.MediaFormatConfig, engine template.EngineInterface) *MediaPathResolver {
	if engine == nil {
		engine = template.NewEngine()
	}
	return &MediaPathResolver{cfg: cfg, engine: engine}
}

func (r *MediaPathResolver) resolveMediaPath(format string, ctx *template.Context, fallbackID string, fallbackSuffix string, fallbackExt string, templateExt string) string {
	fileName, err := r.engine.Execute(format, ctx)
	templateProduced := err == nil && fileName != ""

	if !templateProduced {
		fileName = fmt.Sprintf("%s-%s%s", fallbackID, fallbackSuffix, fallbackExt)
	}
	fileName = template.SanitizeFilename(fileName)
	if fileName == "" {
		sanitizedID := template.SanitizeFilename(fallbackID)
		if sanitizedID == "" {
			sanitizedID = "unknown"
		}
		fileName = fmt.Sprintf("%s-%s%s", sanitizedID, fallbackSuffix, fallbackExt)
	}

	if templateProduced && templateExt != "" && filepath.Ext(fileName) == "" {
		fileName += templateExt
	}

	return fileName
}

func joinPath(folderPath string, fileName string) string {
	if folderPath == "" {
		return fileName
	}
	return filepath.Join(folderPath, fileName)
}

func (r *MediaPathResolver) resolveImagePath(format, suffix string, movie *models.Movie, fileResults []models.FileMatchInfo, downloadEnabled bool, ctx *template.Context, folderPath string) string {
	if !downloadEnabled {
		return ""
	}

	imgCtx := ctx.Clone()
	if first := models.FirstValidFileResult(fileResults); first != nil {
		imgCtx.PartNumber = first.PartNumber
		imgCtx.PartSuffix = first.PartSuffix
		imgCtx.IsMultiPart = first.IsMultiPart
	}

	fileName := r.resolveMediaPath(format, imgCtx, movie.ID, suffix, ".jpg", "")
	return joinPath(folderPath, fileName)
}

// ResolvePosterPath computes the poster filename and joins it with folderPath.
func (r *MediaPathResolver) ResolvePosterPath(movie *models.Movie, fileResults []models.FileMatchInfo, downloadEnabled bool, ctx *template.Context, folderPath string) string {
	return r.resolveImagePath(r.cfg.PosterFormat, "poster", movie, fileResults, downloadEnabled, ctx, folderPath)
}

// ResolveFanartPath computes the fanart/cover filename and joins it with folderPath.
func (r *MediaPathResolver) ResolveFanartPath(movie *models.Movie, fileResults []models.FileMatchInfo, downloadEnabled bool, ctx *template.Context, folderPath string) string {
	return r.resolveImagePath(r.cfg.FanartFormat, "fanart", movie, fileResults, downloadEnabled, ctx, folderPath)
}

// ResolveTrailerPath computes the trailer filename and joins it with folderPath.
func (r *MediaPathResolver) ResolveTrailerPath(movie *models.Movie, downloadEnabled bool, ctx *template.Context, folderPath string) string {
	if !downloadEnabled || movie == nil || movie.TrailerURL == "" {
		return ""
	}
	ext := extractTrailerExt(movie.TrailerURL)
	fileName := r.resolveMediaPath(r.cfg.TrailerFormat, ctx.Clone(), movie.ID, "trailer", ext, ext)
	if isHLSPlaylist(movie.TrailerURL) && filepath.Ext(fileName) != ext {
		fileName = strings.TrimSuffix(fileName, ".mp4") + ext
	}
	return joinPath(folderPath, fileName)
}

func extractTrailerExt(rawURL string) string {
	if isHLSPlaylist(rawURL) {
		return ".ts"
	}
	if parsed, err := url.Parse(rawURL); err == nil {
		if ext := path.Ext(parsed.Path); isSafeASCIIExt(ext) {
			return ext
		}
	}
	return ".mp4"
}

func isSafeASCIIExt(ext string) bool {
	if len(ext) < 2 || len(ext) > 10 || ext[0] != '.' {
		return false
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// ResolveScreenshotNames computes screenshot filenames (without directory).
func (r *MediaPathResolver) ResolveScreenshotNames(movie *models.Movie, downloadEnabled bool, ctx *template.Context) []string {
	screenshots := []string{}
	if !downloadEnabled || len(movie.Screenshots) == 0 {
		return screenshots
	}
	for i := range movie.Screenshots {
		screenshots = append(screenshots, r.resolveScreenshotName(ctx, i+1))
	}
	return screenshots
}

func (r *MediaPathResolver) resolveScreenshotName(ctx *template.Context, index int) string {
	shotCtx := ctx.Clone()
	shotCtx.Index = index
	name, err := r.engine.Execute(r.cfg.ScreenshotFormat, shotCtx)
	if err == nil {
		name = template.SanitizeFilename(name)
	}
	if err != nil || name == "" {
		return r.screenshotFallbackName(index)
	}
	return name
}

func (r *MediaPathResolver) screenshotFallbackName(index int) string {
	if r.cfg.ScreenshotPadding > 0 {
		return fmt.Sprintf("fanart%0*d.jpg", r.cfg.ScreenshotPadding, index)
	}
	return fmt.Sprintf("fanart%d.jpg", index)
}

type screenshotDownload struct {
	url, filename string
}

func (r *MediaPathResolver) planScreenshotDownloads(movie *models.Movie, ctx *template.Context) []screenshotDownload {
	downloads := make([]screenshotDownload, len(movie.Screenshots))
	for i, url := range movie.Screenshots {
		downloads[i] = screenshotDownload{url: url, filename: r.resolveScreenshotName(ctx, i+1)}
	}
	return downloads
}
