package downloader

import (
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

// Config holds the subset of application configuration needed by the Downloader.
type Config struct {
	organizer.MediaFormatConfig

	DownloadCover       bool
	DownloadPoster      bool
	DownloadExtrafanart bool
	DownloadTrailer     bool
	DownloadActress     bool
	DownloadTimeout     int

	MaxPosterHeight    int
	PosterFallbackMode string

	MaxImageWidth  int
	MaxImageHeight int
	MaxImageSizeKB int
	ImageQuality   int

	UserAgent string

	ActorJapaneseNames  bool
	ActorFirstNameOrder bool
	UseCreditedName     bool
	ActressDelimiter    string
	UnknownActressMode  models.UnknownActressMode
	UnknownActressText  string
}

// ConfigFromAppConfig extracts Downloader-relevant fields from the application config.
//
// Config-bridge reads: cfg.Output.MediaFormat.PosterFormat, cfg.Output.MediaFormat.FanartFormat, cfg.Output.MediaFormat.TrailerFormat,
// cfg.Output.MediaFormat.ScreenshotFormat, cfg.Output.MediaFormat.ScreenshotFolder, cfg.Output.MediaFormat.ScreenshotPadding,
// cfg.Output.MediaFormat.ActressFolder, cfg.Output.MediaFormat.ActressFormat,
// cfg.Output.Download.DownloadCover, cfg.Output.Download.DownloadPoster,
// cfg.Output.Download.DownloadExtrafanart, cfg.Output.Download.DownloadTrailer, cfg.Output.Download.DownloadActress,
// cfg.Output.Download.DownloadTimeout, cfg.Scrapers.UserAgent,
// cfg.Metadata.NFO.Feature.UseCreditedName, cfg.Metadata.NFO.Format.ActressLanguageJA,
// cfg.Metadata.NFO.Format.UnknownActressMode, cfg.Metadata.NFO.Format.UnknownActressText,
// cfg.Output.MediaFormat.MaxPosterHeight, cfg.Output.MediaFormat.PosterFallbackMode,
// cfg.Output.MediaFormat.MaxImageWidth, cfg.Output.MediaFormat.MaxImageHeight,
// cfg.Output.MediaFormat.MaxImageSizeKB, cfg.Output.MediaFormat.ImageQuality
// (Fields FirstNameOrder, GroupActress, GroupActressName are read via nameCfg — see NFONameConfigFromAppConfig)
func ConfigFromAppConfig(cfg *config.Config, nameCfg nfo.NFONameConfig) *Config {
	if cfg == nil {
		return nil
	}
	return &Config{
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat:            cfg.Output.MediaFormat.PosterFormat,
			FanartFormat:            cfg.Output.MediaFormat.FanartFormat,
			TrailerFormat:           cfg.Output.MediaFormat.TrailerFormat,
			ScreenshotFormat:        cfg.Output.MediaFormat.ScreenshotFormat,
			ScreenshotFolder:        cfg.Output.MediaFormat.ScreenshotFolder,
			ScreenshotPadding:       cfg.Output.MediaFormat.ScreenshotPadding,
			GroupActress:            nameCfg.GroupActress,
			GroupActressMin:         nameCfg.GroupActressMin,
			GroupActressName:        nameCfg.GroupActressName,
			GroupUnknownActressName: nameCfg.GroupUnknownActressName,
			UnknownActressMode:      nameCfg.UnknownActressMode,
			ActressFolder:           cfg.Output.MediaFormat.ActressFolder,
			ActressSortOrder:        nameCfg.ActressSortOrder,
			ActressDelimiter:        nameCfg.ActressDelimiter,
			FirstNameOrder:          nameCfg.FirstNameOrder,
			ActressLanguageJA:       nameCfg.ActressLanguageJA,
			ActressFormat:           cfg.Output.MediaFormat.ActressFormat,
		},
		DownloadCover:       cfg.Output.Download.DownloadCover,
		DownloadPoster:      cfg.Output.Download.DownloadPoster,
		DownloadExtrafanart: cfg.Output.Download.DownloadExtrafanart,
		DownloadTrailer:     cfg.Output.Download.DownloadTrailer,
		DownloadActress:     cfg.Output.Download.DownloadActress,
		DownloadTimeout:     cfg.Output.Download.DownloadTimeout,
		MaxPosterHeight:     cfg.Output.MediaFormat.MaxPosterHeight,
		PosterFallbackMode:  cfg.Output.MediaFormat.PosterFallbackMode,
		MaxImageWidth:       cfg.Output.MediaFormat.MaxImageWidth,
		MaxImageHeight:      cfg.Output.MediaFormat.MaxImageHeight,
		MaxImageSizeKB:      cfg.Output.MediaFormat.MaxImageSizeKB,
		ImageQuality:        cfg.Output.MediaFormat.ImageQuality,
		UserAgent:           cfg.Scrapers.UserAgent,
		ActorJapaneseNames:  cfg.Metadata.NFO.Format.ActressLanguageJA,
		ActorFirstNameOrder: nameCfg.FirstNameOrder,
		UseCreditedName:     cfg.Metadata.NFO.Feature.UseCreditedName,
		ActressDelimiter:    nameCfg.ActressDelimiter,
		UnknownActressMode:  cfg.Metadata.NFO.Format.UnknownActressMode,
		UnknownActressText:  cfg.Metadata.NFO.Format.UnknownActressText,
	}
}

// HTTPClientConfig holds the pre-resolved HTTP client configuration.
type HTTPClientConfig struct {
	Timeout           time.Duration
	DownloadProxy     *models.ProxyProfile
	ProxyResolvers    []models.DownloadProxyResolver
	GlobalProxy       *models.ProxyProfile
	GlobalProxyConfig *models.ProxyConfig
}
