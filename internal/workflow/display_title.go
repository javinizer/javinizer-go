package workflow

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/template"
)

// ApplyDisplayTitleFromSource applies the DisplayTitle template to the scraped movie using the provided titleSource for template context.
func ApplyDisplayTitleFromSource(ctx context.Context, scraped *models.Movie, titleSource *models.Movie, displayTitleTmpl string, templateEngine template.EngineInterface, nameCfg nfo.NFONameConfig) {
	if scraped == nil || titleSource == nil || templateEngine == nil {
		if scraped != nil {
			scraped.DisplayTitle = scraped.Title
		}
		return
	}
	if displayTitleTmpl != "" {
		opts := nameCfg.TemplateRenderOptions()
		construction := opts.ContextOptions
		construction.FirstNameOrder = false
		displayCtx := template.NewContextFromMovieWithOptions(scraped, construction)
		displayCtx.Title = titleSource.Title
		if titleSource.OriginalTitle != "" {
			displayCtx.OriginalTitle = titleSource.OriginalTitle
		}
		opts.ApplyTo(displayCtx)
		if displayName, err := templateEngine.ExecuteWithContext(ctx, displayTitleTmpl, displayCtx); err == nil {
			scraped.DisplayTitle = displayName
		} else {
			scraped.DisplayTitle = scraped.Title
		}
	} else {
		scraped.DisplayTitle = scraped.Title
	}
}
