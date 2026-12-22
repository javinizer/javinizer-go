package organizer

import (
	"github.com/javinizer/javinizer-go/internal/models"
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
