package organizer

import (
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
)

// Config holds the subset of application configuration needed by the Organizer.
type Config struct {
	FolderFormat     string
	FileFormat       string
	SubfolderFormat  []string
	ActressDelimiter string
	MaxTitleLength   int
	MaxPathLength    int

	OperationMode     operationmode.OperationMode
	RenameFile        bool
	AllowRevert       bool
	FirstNameOrder    bool
	ActressLanguageJA bool
	UseCreditedName   bool

	MediaFormatConfig

	MoveSubtitles      bool
	SubtitleExtensions []string
}

// ConfigFromAppConfig extracts Organizer-relevant fields from the application config.
//
// Config-bridge reads: cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat, cfg.Output.Template.SubfolderFormat,
// cfg.Output.Template.ActressDelimiter, cfg.Output.Template.MaxTitleLength, cfg.Output.Template.MaxPathLength,
// cfg.Output.GetOperationMode(), cfg.Output.Operation.RenameFile, cfg.Output.Operation.AllowRevert,
// cfg.Output.MediaFormat.PosterFormat, cfg.Output.MediaFormat.FanartFormat, cfg.Output.MediaFormat.TrailerFormat,
// cfg.Output.MediaFormat.ScreenshotFormat, cfg.Output.MediaFormat.ScreenshotFolder, cfg.Output.MediaFormat.ScreenshotPadding,
// cfg.Output.MediaFormat.ActressFolder, cfg.Output.MediaFormat.ActressFormat,
// cfg.Output.Operation.MoveSubtitles, cfg.Output.Operation.SubtitleExtensions,
// cfg.Metadata.NFO.Feature.UseCreditedName
// (Fields FirstNameOrder, GroupActress, GroupActressName are read via nameCfg — see NFONameConfigFromAppConfig)
func ConfigFromAppConfig(cfg *config.Config, nameCfg nfo.NFONameConfig) *Config {
	if cfg == nil {
		return nil
	}
	return &Config{
		FolderFormat:      cfg.Output.Template.FolderFormat,
		FileFormat:        cfg.Output.Template.FileFormat,
		SubfolderFormat:   cfg.Output.Template.SubfolderFormat,
		ActressDelimiter:  cfg.Output.Template.ActressDelimiter,
		MaxTitleLength:    cfg.Output.Template.MaxTitleLength,
		MaxPathLength:     cfg.Output.Template.MaxPathLength,
		OperationMode:     cfg.Output.GetOperationMode(),
		RenameFile:        cfg.Output.Operation.RenameFile,
		AllowRevert:       cfg.Output.Operation.AllowRevert,
		FirstNameOrder:    nameCfg.FirstNameOrder,
		UseCreditedName:   cfg.Metadata.NFO.Feature.UseCreditedName,
		ActressLanguageJA: nameCfg.ActressLanguageJA,
		MediaFormatConfig: MediaFormatConfig{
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
			ActressDelimiter:        cfg.Output.Template.ActressDelimiter,
			FirstNameOrder:          nameCfg.FirstNameOrder,
			ActressLanguageJA:       nameCfg.ActressLanguageJA,
			ActressFormat:           cfg.Output.MediaFormat.ActressFormat,
		},
		MoveSubtitles:      cfg.Output.Operation.MoveSubtitles,
		SubtitleExtensions: cfg.Output.Operation.SubtitleExtensions,
	}
}

func (c *Config) templateRenderOptions() template.RenderOptions {
	opts := RenderOptionsFromMediaFormat(c.MediaFormatConfig, c.UseCreditedName)
	opts.FirstNameOrder = c.FirstNameOrder
	opts.ActressLanguageJa = c.ActressLanguageJA
	opts.ActressDelimiter = c.ActressDelimiter
	return opts
}
