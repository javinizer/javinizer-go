package aggregator

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
)

// AggregateResult carries the byproducts of an aggregation call.
type AggregateResult struct {
	FieldSources       map[string]string
	ResolvedPriorities map[string][]string
}

// AggregatorInterface abstracts aggregator operations for dependency injection.
type AggregatorInterface interface {
	Aggregate(results []*models.ScraperResult) (*models.Movie, *AggregateResult, error)

	AggregateWithPriority(results []*models.ScraperResult, customPriority []string) (*models.Movie, *AggregateResult, error)

	ReloadReplacementCaches(ctx context.Context)
}

var _ AggregatorInterface = (*Aggregator)(nil)

// Aggregator combines metadata from multiple scrapers based on priority.
type Aggregator struct {
	cfg                *Config
	templateEngine     template.EngineInterface
	genreProcessor     *genreProcessor
	wordProcessor      *wordProcessor
	aliasResolver      *aliasResolver
	actressMerger      *actressMerger
	resolvedPriorities map[string][]string
}

// ReloadReplacementCaches refreshes the genre, word, and alias replacement caches from their backing repositories.
func (a *Aggregator) ReloadReplacementCaches(ctx context.Context) {
	if a == nil {
		return
	}
	if a.genreProcessor != nil {
		a.genreProcessor.Reload(ctx)
	}
	if a.wordProcessor != nil {
		a.wordProcessor.Reload(ctx)
	}
	if a.aliasResolver != nil {
		a.aliasResolver.Reload(ctx)
	}
}

// New creates a new aggregator with injected sub-modules.
func New(cfg *Config, gp *genreProcessor, wp *wordProcessor, ar *aliasResolver) *Aggregator {
	if cfg == nil {
		return nil
	}
	te := cfg.TemplateEngine
	if te == nil {
		te = template.NewEngine()
	}
	agg := &Aggregator{
		cfg:            cfg,
		templateEngine: te,
		genreProcessor: gp,
		wordProcessor:  wp,
		aliasResolver:  ar,
		actressMerger:  newActressMerger(),
	}
	agg.resolvePriorities()
	return agg
}
