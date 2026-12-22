package organizer

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/template"
)

// MediaFormatConfig holds shared media file naming/format configuration.
type MediaFormatConfig struct {
	PosterFormat            string
	FanartFormat            string
	TrailerFormat           string
	ScreenshotFormat        string
	ScreenshotFolder        string
	ScreenshotPadding       int
	GroupActress            bool
	GroupActressMin         int
	GroupActressName        string
	GroupUnknownActressName string
	UnknownActressMode      models.UnknownActressMode
	ActressFolder           string
	ActressFormat           string
	ActressSortOrder        string
	ActressDelimiter        string
	FirstNameOrder          bool
	ActressLanguageJA       bool
}

// MediaFormatConfigFromAppConfig builds MediaFormatConfig from app and NFO name configs.
func MediaFormatConfigFromAppConfig(cfg *config.Config, nameCfg nfo.NFONameConfig, actressDelimiter string) MediaFormatConfig {
	mf := cfg.Output.MediaFormat
	return MediaFormatConfig{
		PosterFormat: mf.PosterFormat, FanartFormat: mf.FanartFormat, TrailerFormat: mf.TrailerFormat,
		ScreenshotFormat: mf.ScreenshotFormat, ScreenshotFolder: mf.ScreenshotFolder, ScreenshotPadding: mf.ScreenshotPadding,
		GroupActress: nameCfg.GroupActress, GroupActressMin: nameCfg.GroupActressMin,
		GroupActressName: nameCfg.GroupActressName, GroupUnknownActressName: nameCfg.GroupUnknownActressName,
		UnknownActressMode: nameCfg.UnknownActressMode, ActressFolder: mf.ActressFolder,
		ActressSortOrder: nameCfg.ActressSortOrder, ActressDelimiter: actressDelimiter,
		FirstNameOrder: nameCfg.FirstNameOrder, ActressLanguageJA: nameCfg.ActressLanguageJA,
		ActressFormat: mf.ActressFormat,
	}
}

// RenderOptionsFromMediaFormat returns the shared name policy for media templates.
func RenderOptionsFromMediaFormat(c MediaFormatConfig, useCreditedName bool) template.RenderOptions {
	return template.RenderOptions{
		ContextOptions: template.ContextOptions{
			FirstNameOrder:   c.FirstNameOrder,
			ActressSortOrder: c.ActressSortOrder,
			RenderCredits:    true,
			UseCreditedName:  useCreditedName,
		},
		GroupActress:            c.GroupActress,
		GroupActressMin:         c.GroupActressMin,
		GroupActressName:        c.GroupActressName,
		GroupUnknownActressName: c.GroupUnknownActressName,
		UnknownActressMode:      c.UnknownActressMode,
		ActressLanguageJa:       c.ActressLanguageJA,
		ActressDelimiter:        c.ActressDelimiter,
	}
}
