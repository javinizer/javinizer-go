package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
)

// OrchestrationMeta carries metadata about what the workflow's Scrape orchestrator did beyond the core scrape query.
type OrchestrationMeta struct {
	models.OrchestrationState `json:",inline"`
	NeedsPersistence          bool                          `json:"needs_persistence,omitempty"`
	RenderDisplayTitle        database.DisplayTitleRenderer `json:"-"`
}

type scrapeOrchestrator interface {
	Execute(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *OrchestrationMeta, error)
}

type scrapeOrchImpl struct {
	scraper        scrape.ScraperInterface
	movieRepo      database.MovieRepositoryInterface
	displayTitle   string
	templateEngine template.EngineInterface
	nameCfg        nfo.NFONameConfig
	logger         logging.Logger
}

var _ scrapeOrchestrator = (*scrapeOrchImpl)(nil)

func newScrapeOrchestrator(scraper scrape.ScraperInterface, movieRepo database.MovieRepositoryInterface, displayTitle string, templateEngine template.EngineInterface, nameCfg nfo.NFONameConfig, logger logging.Logger) scrapeOrchestrator {
	return &scrapeOrchImpl{
		scraper:        scraper,
		movieRepo:      movieRepo,
		displayTitle:   displayTitle,
		templateEngine: templateEngine,
		nameCfg:        nameCfg,
		logger:         logger,
	}
}

func (o *scrapeOrchImpl) Execute(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *OrchestrationMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	var meta OrchestrationMeta

	if o.scraper == nil {
		return nil, nil, fmt.Errorf("workflow scraper not configured (scraper was nil at construction)")
	}

	result, err := o.scraper.Scrape(ctx, cmd)
	if err != nil && (result == nil || result.Movie == nil) {
		return result, nil, err
	}

	if result != nil {
		if result.TranslationWarning != "" {
			s := result.TranslationWarning
			meta.TranslationWarning = &s
		}
		if result.TranslationWarningCode != "" {
			meta.TranslationWarningCode = result.TranslationWarningCode
		}
		if result.NeedsPersistence {
			meta.NeedsPersistence = true
		}
	}

	if result != nil && result.Movie != nil {
		enforceRefreshIdentity := cmd.ForceRefresh && !result.DirectURL
		result.Movie.RequireExactContentID = enforceRefreshIdentity && strings.TrimSpace(result.Movie.ContentID) != ""
		result.Movie.RefreshMovieID = ""
		result.Movie.RefreshExpectedContentID = ""
		if enforceRefreshIdentity {
			result.Movie.RefreshExpectedContentID = result.ExpectedContentID
			result.Movie.RefreshMovieID = result.RequestedMovieID
			if result.Movie.RefreshMovieID == "" {
				result.Movie.RefreshMovieID = cmd.MovieID
			}
		}
		meta.RenderDisplayTitle = func(ctx context.Context, movie *models.Movie) string {
			rendered := *movie
			ApplyDisplayTitleFromSource(ctx, &rendered, movie, o.displayTitle, o.templateEngine, o.nameCfg)
			return rendered.DisplayTitle
		}
		ApplyDisplayTitleFromSource(ctx, result.Movie, result.Movie, o.displayTitle, o.templateEngine, o.nameCfg)
		meta.DisplayTitleApplied = true
	}

	if result != nil && result.Movie != nil && o.movieRepo != nil && !cmd.SkipPersist {
		var genreTrans []models.GenreTranslationData
		var actressTrans []models.ActressTranslationData
		if result.TranslationOutput != nil {
			genreTrans = result.TranslationOutput.GenreTranslations
			actressTrans = result.TranslationOutput.ActressTranslations
		}
		savedMovie, upsertErr := database.UpsertWithDisplayTitle(ctx, o.movieRepo, result.Movie, genreTrans, actressTrans, meta.RenderDisplayTitle)
		if upsertErr != nil {
			resolveLogger(o.logger).Warnf("[workflow] Failed to persist %s: %v", result.Movie.ID, upsertErr)
			return result, &meta, upsertErr
		}
		result.Movie = savedMovie
		meta.Persisted = true
		meta.NeedsPersistence = false
	}

	return result, &meta, err
}

type noOpScrapeOrchestrator struct{}

var _ scrapeOrchestrator = (*noOpScrapeOrchestrator)(nil)

func (noOpScrapeOrchestrator) Execute(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *OrchestrationMeta, error) {
	return nil, nil, fmt.Errorf("scrape not configured")
}
