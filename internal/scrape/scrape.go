// Package scrape implements the core scraping engine: a Scraper struct that orchestrates the full metadata scrape pipeline for a single MovieID.
package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/translation"
)

// ScrapeStatus represents the status of a scrape operation.
type ScrapeStatus string

// Status constants for ScrapeResult.Status.
const (
	StatusCompleted ScrapeStatus = "completed"
	StatusFailed    ScrapeStatus = "failed"
)

// MarshalJSON serializes ScrapeStatus to a JSON string.
func (s ScrapeStatus) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(s))
}

// UnmarshalJSON deserializes ScrapeStatus from a JSON string.
func (s *ScrapeStatus) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err != nil {
		return err
	}
	*s = ScrapeStatus(str)
	return nil
}

// ScrapeCmd holds the parameters for a single scrape operation.
type ScrapeCmd struct {
	MovieID          string
	ForceRefresh     bool
	SelectedScrapers []string
	PriorityOverride []string
	RawInput         string
	ParseWarning     string

	SkipPersist bool
}

// ScrapeResult holds the output of a scrape operation: the aggregated movie, per-scraper results, field sources, and timing.
type ScrapeResult struct {
	OfflineEvidence   *scrapeevidence.Report `json:"offline_evidence,omitempty"`
	RequestedMovieID  string                 `json:"-"`
	ExpectedContentID string                 `json:"-"`
	DirectURL         bool                   `json:"-"`

	Movie           *models.Movie `json:"movie,omitempty"`
	ScraperResults  []*models.ScraperResult
	FieldSources    map[string]string
	ActressSources  map[string]string
	Status          ScrapeStatus
	Message         string
	FailureKind     models.ScraperErrorKind
	FailureScrapers []string

	Cached bool `json:"cached,omitempty"`

	TranslationWarning     string                         `json:"translation_warning,omitempty"`
	TranslationWarningCode string                         `json:"translation_warning_code,omitempty"`
	TranslationOutput      *translation.TranslationOutput `json:"-"`
	NeedsPersistence       bool                           `json:"needs_persistence,omitempty"`

	StartedAt time.Time
	EndedAt   time.Time
}

// ScraperInstanceResolver is the narrow interface the scrape engine requires from the scraper registry.
type ScraperInstanceResolver interface {
	GetInstance(name string) (models.Scraper, bool)
	GetInstancesByPriorityForInput(priority []string, input string) []models.Scraper
	GetAllInstances() []models.Scraper

	Names() []string
}

// Scraper is the scrape engine that orchestrates cache lookup, multi-source scraping, and aggregation for a single MovieID.
type Scraper struct {
	registry    ScraperInstanceResolver
	aggregator  aggregator.AggregatorInterface
	actressRepo database.ActressRepositoryInterface
	movieRepo   database.MovieRepositoryInterface
	cfg         *Config
	translator  Translator
	breaker     *scraperCircuitBreaker
}

// ScraperInterface is the contract for executing a scrape operation.
type ScraperInterface interface {
	Scrape(ctx context.Context, cmd ScrapeCmd) (*ScrapeResult, error)
}

var _ ScraperInterface = (*Scraper)(nil)

// QueryRaw queries a single scraper by name and returns the unmerged result without calling Aggregate() or postProcessScraped().
func (s *Scraper) QueryRaw(ctx context.Context, movieID, scraperName string) (*models.ScraperResult, *models.ScraperError) {
	if ctx == nil {
		ctx = context.Background()
	}
	scraper, exists := s.registry.GetInstance(scraperName)
	if !exists || scraper == nil {
		return nil, &models.ScraperError{
			Scraper: scraperName,
			Kind:    models.ScraperErrorKindUnknown,
			Message: fmt.Sprintf("scraper %q is not registered or enabled", scraperName),
		}
	}
	if !scraper.IsEnabled() {
		return nil, &models.ScraperError{
			Scraper: scraperName,
			Kind:    models.ScraperErrorKindUnknown,
			Message: fmt.Sprintf("scraper %q is not enabled", scraperName),
		}
	}
	select {
	case <-ctx.Done():
		return nil, classifyContextError(scraperName, ctx.Err())
	default:
	}
	resolvedID := movieID
	rawInput := strings.TrimSpace(movieID)
	if parsed, parseErr := matcher.ParseInput(rawInput, s.registry); parseErr == nil && parsed.IsURL {
		resolvedID = parsed.ID
	}
	outcome := querySingle(ctx, resolvedID, rawInput, scraper)
	if outcome.failure != nil {
		return nil, outcome.failure
	}
	return outcome.result, nil
}

// NewQueryOnly constructs a Scraper engine with only the registry populated, suitable for QueryRaw() calls that bypass aggregation, cache, and persistence.
func NewQueryOnly(registry ScraperInstanceResolver) *Scraper {
	return &Scraper{
		registry: registry,
		cfg:      &Config{},
	}
}

// New constructs a Scraper engine from its registry, aggregator, repositories, config, and translator dependencies.
func New(
	registry ScraperInstanceResolver,
	aggregator aggregator.AggregatorInterface,
	actressRepo database.ActressRepositoryInterface,
	movieRepo database.MovieRepositoryInterface,
	cfg *Config,
	translator Translator,
) *Scraper {
	if translator == nil {
		translator = noOpTranslator{}
	}
	if cfg == nil {
		cfg = &Config{}
	}
	return &Scraper{
		registry:    registry,
		aggregator:  aggregator,
		actressRepo: actressRepo,
		movieRepo:   movieRepo,
		cfg:         cfg,
		translator:  translator,
		breaker:     newScraperCircuitBreaker(circuitBreakerThreshold),
	}
}

func resolveScrapeInput(ctx context.Context, cmd ScrapeCmd, registry ScraperInstanceResolver, cfg *Config) (ScrapeCmd, bool, error) {
	source := cmd.RawInput
	if source == "" {
		source = cmd.MovieID
	}
	source = strings.TrimSpace(source)
	isURL := false
	if source != "" {
		parsed, parseErr := matcher.ParseInput(source, registry)
		if parseErr != nil {
			logging.Warnf("[scrape] input parse failed for %q: %v (using as-is for MovieID)", RedactURLQuery(source), parseErr)
			cmd.MovieID = RedactURLQuery(source)
			cmd.RawInput = source
			cmd.ParseWarning = fmt.Sprintf("input could not be parsed: %v", parseErr)
		} else {
			cmd.MovieID = parsed.ID
			isURL = parsed.IsURL
			if parsed.IsURL {
				cmd.RawInput = source
			}
			if len(cmd.SelectedScrapers) == 0 && parsed.IsURL && len(parsed.CompatibleScrapers) > 0 {
				cmd.PriorityOverride = matcher.CalculateOptimalScrapers(nil, cfg.ScrapersPriority, parsed)
			} else if len(cmd.SelectedScrapers) > 0 {
				cmd.SelectedScrapers = matcher.CalculateOptimalScrapers(cmd.SelectedScrapers, cfg.ScrapersPriority, parsed)
			}
		}
	}

	if cmd.MovieID == "" {
		return cmd, false, fmt.Errorf("scrape called with empty MovieID")
	}

	return cmd, isURL, nil
}

func postProcessScraped(ctx context.Context, scraped *models.Movie, results []*models.ScraperResult, aggResult *aggregator.AggregateResult, cfg *Config, translator Translator, actressRepo database.ActressRepositoryInterface, cmd ScrapeCmd, startTime time.Time) *ScrapeResult {
	var fieldSources map[string]string
	var resolvedPriorities map[string][]string
	if aggResult != nil {
		fieldSources = aggResult.FieldSources
		resolvedPriorities = aggResult.ResolvedPriorities
	}

	actressSources := buildActressSourcesFromScrapeResults(results, resolvedPriorities, cmd.SelectedScrapers, scraped.Actresses)

	if scraped.Credits == nil && len(scraped.Actresses) > 0 && scrapeResultsContainActresses(results) {
		BuildCreditsFromScrape(scraped, actressSources, results)
	}
	if scraped.Credits == nil {
		scraped.Credits = []models.MovieCredit{}
		scraped.SkipCreditReconcile = true
	}
	if scraped.Credits != nil {
		AttachCreditPolicy(scraped, cfg)
	}

	if actressRepo != nil {
		if enriched := enrichActressesFromDB(ctx, scraped, actressRepo, cfg); enriched > 0 {
			logging.Debugf("[scrape] Enriched %d actresses from database", enriched)
		}
	}

	var translationWarning string
	var translationWarningCode string
	var translationOutput *translation.TranslationOutput
	if cfg.TranslationEnabled {
		translationWarning, translationWarningCode, translationOutput = applyTranslation(ctx, scraped, translator)
	}

	now := time.Now()
	result := &ScrapeResult{
		RequestedMovieID:       cmd.MovieID,
		Movie:                  scraped,
		ScraperResults:         results,
		FieldSources:           fieldSources,
		ActressSources:         actressSources,
		TranslationWarning:     translationWarning,
		TranslationWarningCode: translationWarningCode,
		TranslationOutput:      translationOutput,
		Message:                cmd.ParseWarning,
		Status:                 StatusCompleted,
		StartedAt:              startTime,
		EndedAt:                now,
	}

	return result
}

// Scrape runs the cache-aware scrape pipeline for the given command and returns the aggregated result.
func (s *Scraper) Scrape(ctx context.Context, cmd ScrapeCmd) (*ScrapeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	startTime := time.Now()
	progress.FromContext(ctx).Report(progress.ProgressStepScrape, 0, "Starting...")

	cmd, isURL, err := resolveScrapeInput(ctx, cmd, s.registry, s.cfg)
	if err != nil {
		return nil, err
	}
	var expectedContentID string
	if cmd.ForceRefresh && !isURL && s.movieRepo != nil {
		known, lookupErr := s.movieRepo.FindByID(ctx, cmd.MovieID)
		if lookupErr == nil {
			expectedContentID = known.ContentID
		} else if !database.IsNotFound(lookupErr) {
			return nil, fmt.Errorf("read refresh identity: %w", lookupErr)
		}
	}

	var actressRepo database.ActressRepositoryInterface
	if s.actressRepo != nil {
		actressRepo = s.actressRepo
	}

	skipCache := cmd.ForceRefresh || len(cmd.SelectedScrapers) > 0 || isURL

	if !skipCache {
		result := s.tryCache(ctx, cmd, actressRepo, startTime)
		if result != nil {
			progress.FromContext(ctx).Report(progress.ProgressStepScrape, 1, "Found in cache")
			return result, nil
		}
	}

	progress.FromContext(ctx).Report(progress.ProgressStepScrape, 0.2, "Querying scrapers...")

	scraperNames := resolveScraperNames(cmd.SelectedScrapers, cmd.PriorityOverride, s.cfg)
	if candidates := s.registry.GetInstancesByPriorityForInput(scraperNames, cmd.MovieID); allImageOnly(candidates) {
		return noMetadataSourceResult(cmd.MovieID, candidates, startTime), nil
	}
	queryCtx := ctx
	if s.cfg.QueryTimeout > 0 {
		var cancel context.CancelFunc
		queryCtx, cancel = context.WithTimeout(ctx, s.cfg.QueryTimeout)
		defer cancel()
	}
	resolvedID := s.resolveContentID(queryCtx, cmd.MovieID, scraperNames)
	scrapers := s.registry.GetInstancesByPriorityForInput(scraperNames, resolvedID)

	results, failures := s.queryWithFallback(queryCtx, cmd.MovieID, resolvedID, cmd.RawInput, scrapers, startTime)
	if len(results) == 0 {
		kind := classifyFailures(failures)
		return failedResult(cmd.MovieID, buildNoResultsError(failures), kind, failingScrapersForKind(failures, kind), startTime), nil
	}
	if onlyImageResults(results, scrapers) {
		return imageOnlyFailedResult(cmd.MovieID, failures, scrapers, startTime), nil
	}

	progress.FromContext(ctx).Report(progress.ProgressStepScrape, 0.7, "Aggregating metadata...")

	var scraped *models.Movie
	var aggResult *aggregator.AggregateResult
	if len(cmd.SelectedScrapers) > 0 {
		scraped, aggResult, err = s.aggregator.AggregateWithPriority(results, cmd.SelectedScrapers)
	} else {
		scraped, aggResult, err = s.aggregator.Aggregate(results)
	}
	if err != nil {
		return nil, err
	}

	if scraped.ContentID == "" && resolvedID != "" && resolvedID != cmd.MovieID {
		scraped.ContentID = resolvedID
		logging.Debugf("[scrape] Using resolved ContentID %q as fallback (aggregator produced empty ContentID)", resolvedID)
	}

	result := postProcessScraped(ctx, scraped, results, aggResult, s.cfg, s.translator, actressRepo, cmd, startTime)
	result.ExpectedContentID = expectedContentID
	result.DirectURL = isURL

	progress.FromContext(ctx).Report(progress.ProgressStepScrape, 1.0, "Completed")
	return result, nil
}

func scrapeResultsContainActresses(results []*models.ScraperResult) bool {
	for _, result := range results {
		if result != nil && len(result.Actresses) > 0 {
			return true
		}
	}
	return false
}

func failedResult(movieID string, message string, failureKind models.ScraperErrorKind, failureScrapers []string, startTime time.Time) *ScrapeResult {
	now := time.Now()
	return &ScrapeResult{
		Status:          StatusFailed,
		Message:         message,
		FailureKind:     failureKind,
		FailureScrapers: failureScrapers,
		StartedAt:       startTime,
		EndedAt:         now,
	}
}
