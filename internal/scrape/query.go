package scrape

import (
	"context"
	"errors"
	"fmt"
	"net"
	neturl "net/url"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/scraper/image/placeholder"
)

type queryOutcome struct {
	result  *models.ScraperResult
	failure *models.ScraperError
}

func resolveScraperNames(selectedScrapers, priorityOverride []string, cfg *Config) []string {
	if len(selectedScrapers) > 0 {
		return selectedScrapers
	}
	if len(priorityOverride) > 0 {
		return priorityOverride
	}
	if cfg != nil && len(cfg.ScrapersPriority) > 0 {
		return cfg.ScrapersPriority
	}
	return nil
}

func (s *Scraper) contentIDResolverName(scraperNames []string) string {
	fallback := ""
	for _, name := range scraperNames {
		if sc, ok := s.registry.GetInstance(name); ok && sc != nil {
			if !sc.IsEnabled() {
				continue
			}
			if cfg := sc.Config(); cfg != nil && cfg.FallbackOnly {
				if fallback == "" {
					fallback = name
				}
				continue
			}
		}
		return name
	}
	if fallback != "" {
		return fallback
	}
	return scraperNames[0]
}

func (s *Scraper) resolveContentID(ctx context.Context, movieID string, scraperNames []string) string {
	if len(scraperNames) == 0 {
		return movieID
	}
	resolverName := s.contentIDResolverName(scraperNames)
	resolver, exists := s.registry.GetInstance(resolverName)
	if !exists || resolver == nil {
		return movieID
	}
	if s.breaker != nil && s.breaker.isTripped(resolverName) {
		return movieID
	}
	if r, ok := resolver.(models.ContentIDResolverCtx); ok && r != nil {
		contentID, err := r.ResolveContentIDCtx(ctx, movieID)
		if err != nil {
			failure := classifyScraperError(resolverName, err, "")
			if s.breaker != nil && ctx.Err() == nil && failure.Kind == models.ScraperErrorKindUnavailable {
				s.breaker.recordOutcome(resolverName, failure)
			}
			logging.Debugf("[scrape] %s content-ID resolution failed: %v, using original ID", resolverName, err)
			return movieID
		}
		logging.Debugf("[scrape] Resolved content-ID: %s → %s", movieID, contentID)
		return contentID
	}
	if r, ok := resolver.(models.ContentIDResolver); ok && r != nil {
		contentID, err := r.ResolveContentID(movieID)
		if err != nil {
			logging.Debugf("[scrape] %s content-ID resolution failed: %v, using original ID", resolverName, err)
			return movieID
		}
		logging.Debugf("[scrape] Resolved content-ID: %s → %s", movieID, contentID)
		return contentID
	}
	return movieID
}

var maxQueryConcurrency = runtime.NumCPU()

func (s *Scraper) queryWithFallback(ctx context.Context, movieID, resolvedMovieID, rawInput string, scrapers []models.Scraper, startTime time.Time) ([]*models.ScraperResult, []models.ScraperError) {
	var primary, fallback []models.Scraper
	for _, sc := range scrapers {
		if cfg := sc.Config(); cfg != nil && cfg.FallbackOnly {
			fallback = append(fallback, sc)
		} else {
			primary = append(primary, sc)
		}
	}

	results, failures := s.queryAll(ctx, movieID, resolvedMovieID, rawInput, primary, startTime)
	if len(fallback) == 0 || hasMetadataResult(results, primary) {
		return results, failures
	}
	fallbackResults, fallbackFailures := s.queryAll(ctx, movieID, resolvedMovieID, rawInput, fallback, startTime)
	return append(results, fallbackResults...), append(failures, fallbackFailures...)
}

func hasMetadataResult(results []*models.ScraperResult, scrapers []models.Scraper) bool {
	imageOnly := make(map[string]bool)
	for _, sc := range scrapers {
		if io, ok := sc.(interface{ ImageOnly() bool }); ok && io.ImageOnly() {
			imageOnly[sc.Name()] = true
		}
	}
	for _, r := range results {
		if !imageOnly[r.Source] {
			return true
		}
	}
	return false
}

func (s *Scraper) queryAll(ctx context.Context, movieID, resolvedMovieID, rawInput string, scrapers []models.Scraper, startTime time.Time) ([]*models.ScraperResult, []models.ScraperError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(scrapers) <= 1 {
		if len(scrapers) == 0 {
			return nil, nil
		}
		outcome := s.queryWithBreaker(ctx, resolvedMovieID, rawInput, scrapers[0])
		var results []*models.ScraperResult
		var failures []models.ScraperError
		if outcome.result != nil {
			results = append(results, outcome.result)
		}
		if outcome.failure != nil {
			failures = append(failures, *outcome.failure)
		}
		return results, failures
	}

	outcomes := make([]queryOutcome, len(scrapers))

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxQueryConcurrency)

	for i, scraper := range scrapers {
		i, scraper := i, scraper
		g.Go(func() error {
			outcomes[i] = s.queryWithBreaker(gCtx, resolvedMovieID, rawInput, scraper)
			return nil
		})
	}

	_ = g.Wait()

	results := make([]*models.ScraperResult, 0, len(scrapers))
	failures := make([]models.ScraperError, 0)
	for _, outcome := range outcomes {
		switch {
		case outcome.result != nil:
			results = append(results, outcome.result)
		case outcome.failure != nil:
			failures = append(failures, *outcome.failure)
		}
	}

	return results, failures
}

func querySingle(ctx context.Context, movieID, rawInput string, scraper models.Scraper) (outcome queryOutcome) {
	defer func() {
		if r := recover(); r != nil {
			outcome = queryOutcome{
				failure: &models.ScraperError{
					Scraper: scraper.Name(),
					Message: panicutil.FormatRecover(r).Error(),
				},
			}
		}
	}()

	if rawInput != "" {
		if uh, ok := scraper.(models.URLHandler); ok && uh.CanHandleURL(rawInput) {
			result, err := safeScrapeURL(ctx, uh, rawInput)
			if err == nil && result != nil {
				if strings.TrimSpace(result.ID) == "" {
					err = models.NewScraperNotFoundError(scraper.Name(), "direct URL returned result without ID")
				} else {
					outcome = queryOutcome{result: result}
					return
				}
			}
			if err == nil && result == nil {
				err = models.NewScraperNotFoundError(scraper.Name(), "URL handler returned no result")
			}
			if isContextError(ctx, err) {
				outcome = queryOutcome{failure: classifyContextError(scraper.Name(), err)}
				return
			}
			if se, ok := models.AsScraperError(err); ok {
				if se.Kind != models.ScraperErrorKindNotFound {
					outcome = queryOutcome{failure: classifyScraperError(scraper.Name(), err, "")}
					return
				}
			} else {
				outcome = queryOutcome{failure: classifyScraperError(scraper.Name(), err, "")}
				return
			}
		}
	}

	scraperQuery := movieID
	if mappedQuery, ok := models.ResolveSearchQueryForScraper(scraper, movieID); ok {
		scraperQuery = mappedQuery
	}

	scraperResult, err := safeSearch(ctx, scraper, scraperQuery)
	if err != nil {
		if isContextError(ctx, err) {
			outcome = queryOutcome{failure: classifyContextError(scraper.Name(), err)}
			return
		}

		if scraperQuery != movieID {
			if se, ok := models.AsScraperError(err); ok && se.Kind == models.ScraperErrorKindNotFound {
				retryResult, retryErr := safeSearch(ctx, scraper, movieID)
				if retryErr == nil {
					outcome = queryOutcome{result: retryResult}
					return
				}
				if isContextError(ctx, retryErr) {
					outcome = queryOutcome{failure: classifyContextError(scraper.Name(), retryErr)}
					return
				}
				outcome = queryOutcome{failure: classifyScraperError(scraper.Name(), retryErr, fmt.Sprintf("%v (mapped query: %v)", retryErr, err))}
				return
			}
		}

		outcome = queryOutcome{failure: classifyScraperError(scraper.Name(), err, "")}
		return
	}

	outcome = queryOutcome{result: scraperResult}
	return
}

func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *neturl.Error
	return errors.As(err, &urlErr)
}

func isContextError(ctx context.Context, err error) bool {
	if errors.Is(err, ctx.Err()) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	return false
}

func classifyContextError(scraperName string, err error) *models.ScraperError {
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "scrape timed out"
	} else if errors.Is(err, context.Canceled) {
		msg = "scrape canceled"
	}
	return &models.ScraperError{
		Scraper:   scraperName,
		Kind:      models.ScraperErrorKindUnavailable,
		Message:   msg,
		Retryable: true,
		Temporary: true,
		Cause:     err,
	}
}

func classifyScraperError(scraperName string, err error, fallbackMsg string) *models.ScraperError {
	if se, ok := models.AsScraperError(err); ok {
		copied := *se
		copied.Scraper = scraperName
		if copied.Message == "" {
			copied.Message = err.Error()
		}
		if copied.Kind == models.ScraperErrorKindUnknown && copied.StatusCode == 0 && isTransportError(copied.Cause) {
			copied.Kind = models.ScraperErrorKindUnavailable
			copied.Retryable = true
			copied.Temporary = true
		}
		return &copied
	}
	msg := fallbackMsg
	if msg == "" {
		msg = err.Error()
	}
	if isTransportError(err) {
		return &models.ScraperError{
			Scraper:   scraperName,
			Kind:      models.ScraperErrorKindUnavailable,
			Message:   msg,
			Retryable: true,
			Temporary: true,
			Cause:     err,
		}
	}
	return &models.ScraperError{
		Scraper: scraperName,
		Kind:    models.ScraperErrorKindUnknown,
		Message: msg,
		Cause:   err,
	}
}

func (s *Scraper) shouldSkipPlaceholderFilter(scraperName string) bool {
	if s.cfg == nil || len(s.cfg.ScreenshotPriority) == 0 {
		return false
	}
	return !slices.Contains(s.cfg.ScreenshotPriority, scraperName)
}

func (s *Scraper) queryWithBreaker(ctx context.Context, movieID, rawInput string, scraper models.Scraper) queryOutcome {
	if err := ctx.Err(); err != nil {
		return queryOutcome{failure: classifyContextError(scraper.Name(), err)}
	}
	if s.breaker != nil {
		if skip := s.breaker.skipFailure(scraper.Name()); skip != nil {
			return queryOutcome{failure: skip}
		}
	}
	queryCtx := ctx
	if s.shouldSkipPlaceholderFilter(scraper.Name()) {
		queryCtx = placeholder.WithSkipFilter(ctx)
	}
	outcome := querySingle(queryCtx, movieID, rawInput, scraper)
	if s.breaker != nil && ctx.Err() == nil {
		if outcome.result != nil {
			s.breaker.recordOutcome(scraper.Name(), nil)
		} else if outcome.failure != nil {
			s.breaker.recordOutcome(scraper.Name(), outcome.failure)
		}
	}
	return outcome
}

func safeSearch(ctx context.Context, scraper models.Scraper, id string) (result *models.ScraperResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicutil.HandleRecover(r)
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	result, err = scraper.Search(ctx, id)
	if result != nil {
		result.NormalizeMediaURLs()
	}
	return result, err
}

type urlRedactedError struct {
	msg   string
	cause error
}

func (e *urlRedactedError) Error() string { return e.msg }
func (e *urlRedactedError) Unwrap() error { return e.cause }

func redactErrorURL(err error, rawURL string) error {
	if err == nil || rawURL == "" {
		return err
	}
	redacted := RedactSourceURL(rawURL)
	if redacted == rawURL || !strings.Contains(err.Error(), rawURL) {
		return err
	}
	if se, ok := models.AsScraperError(err); ok {
		clone := *se
		clone.Message = strings.ReplaceAll(clone.Message, rawURL, redacted)
		if clone.Cause != nil {
			clone.Cause = redactErrorURL(clone.Cause, rawURL)
		}
		return &clone
	}
	return &urlRedactedError{
		msg:   strings.ReplaceAll(err.Error(), rawURL, redacted),
		cause: err,
	}
}

func safeScrapeURL(ctx context.Context, handler models.URLHandler, url string) (result *models.ScraperResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			redacted := strings.ReplaceAll(fmt.Sprint(r), url, RedactSourceURL(url))
			err = panicutil.HandleRecover(redacted)
			err = redactErrorURL(err, url)
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	result, err = handler.ScrapeURL(ctx, url)
	if result != nil {
		result.NormalizeMediaURLs()
		result.SourceURL = RedactSourceURL(result.SourceURL)
	}
	if err != nil {
		err = redactErrorURL(err, url)
	}
	return result, err
}
