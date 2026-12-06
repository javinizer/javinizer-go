package dmm

import (
	"context"
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
)

// ResolveContentID resolves a content ID from a search ID using the DMM search.
// Note: this method is not cancellable — it uses context.Background() internally,
// so the scraper will continue making HTTP requests even if the caller's context
// is cancelled. For cancellation support, use ResolveContentIDCtx instead.
func (s *scraper) ResolveContentID(id string) (string, error) {
	return s.resolveContentIDCtx(context.Background(), id)
}

// ResolveContentIDCtx is the context-aware variant of ResolveContentID.
// It respects the caller's context for cancellation, rate limiting, and HTTP timeouts.
func (s *scraper) ResolveContentIDCtx(ctx context.Context, id string) (string, error) {
	return s.resolveContentIDCtx(ctx, id)
}

func (s *scraper) resolveContentIDCtx(ctx context.Context, id string) (string, error) {
	cid, _, err := s.resolveContentIDWithOrigin(ctx, id)
	return cid, err
}

// resolveContentIDWithOrigin is resolveContentIDCtx plus the resolution
// origin: fromCache reports whether the content id was served by the
// persistent cache instead of this call's verified resolver. Search gates its
// display-id fill on the origin — a cached AI mapping whose page publishes no
// 品番 cannot be verified in-flow (AI cid numbers diverge from display
// numbers), while a freshly resolved marker mapping was just verified
// against a product-page 品番.
func (s *scraper) resolveContentIDWithOrigin(ctx context.Context, id string) (string, bool, error) {
	if s.contentIDRepo == nil {
		return "", false, fmt.Errorf("content ID repository not available")
	}

	normalizedID := strings.ToUpper(id)
	foldedMarker, series, catalogSuffix, isContentID := classifyRemasterQuery(id)
	if cached, err := s.contentIDRepo.FindBySearchID(ctx, normalizedID); err == nil && cachedRemasterIdentityMatches(id, cached.ContentID, foldedMarker, series, catalogSuffix, isContentID) {
		logging.Debugf("DMM: Found cached content-id for %s: %s", id, cached.ContentID)
		return cached.ContentID, true, nil
	}
	cid, err := s.resolveContentIDFresh(ctx, id, normalizedID, foldedMarker, series, catalogSuffix, isContentID)
	return cid, false, err
}

// resolveContentIDFresh is the cache-miss half of resolution: the verified
// resolver path, kept verbatim from the original resolveContentIDCtx body.
func (s *scraper) resolveContentIDFresh(ctx context.Context, id, normalizedID, foldedMarker, series, catalogSuffix string, isContentID bool) (string, error) {
	logging.Debugf("DMM: Content-id not cached for %s, attempting to resolve via search", id)

	if isContentID {
		cid := remasterid.StripRentalSuffix(id)
		s.cacheContentID(ctx, normalizedID, cid)
		return cid, nil
	}
	if foldedMarker != "" {
		return s.resolveRemasterContentID(ctx, id, normalizedID, foldedMarker, series, catalogSuffix)
	}

	contentID := normalizeContentID(id)
	searchQuery := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	cleanSearchID := normalizedContentIDWithoutPadding(contentID)
	// Also include the prefix-stripped search query. When the input is a raw
	// content_id (e.g. "118abf030"), extractContentIDCandidates cleans the URL
	// cid with cleanPrefixRegex → "abf030", but searchQuery is "118abf030"
	// (prefix intact) and cleanSearchID is "abf30" (over-stripped zeros).
	// Without the prefix-stripped form, the cleaned URL cid doesn't match.
	strippedSearchQuery := cleanPrefixRegex.ReplaceAllString(searchQuery, "$1")
	matchIDs := uniqueNonEmptyStrings([]string{searchQuery, strippedSearchQuery, cleanSearchID, contentID})
	searchQueries := buildResolveContentIDSearchQueries(id, contentID)

	logging.Debugf("DMM: Searching for matches to searchQuery=%s, cleanSearchID=%s or contentID=%s", searchQuery, cleanSearchID, contentID)

	candidates := make([]contentIDCandidate, 0)
	for _, query := range searchQueries {
		searchURLFormatted := fmt.Sprintf(searchURL, query)
		logging.Debugf("DMM: Resolving content-id using search query variation: %s", query)

		if err := s.rateLimiter.Wait(ctx); err != nil {
			return "", fmt.Errorf("DMM: rate limit wait failed: %w", err)
		}

		resp, err := s.client.R().SetContext(ctx).Get(searchURLFormatted)
		if err != nil {
			return "", fmt.Errorf("DMM search unavailable (possible geo-restriction or network error): %w", err)
		}

		if resp.StatusCode() == 403 || resp.StatusCode() == 451 {
			return "", models.NewScraperStatusError(
				"DMM",
				resp.StatusCode(),
				fmt.Sprintf("DMM access blocked (status %d, likely geo-restriction)", resp.StatusCode()),
			)
		}

		if resp.StatusCode() != 200 {
			return "", models.NewScraperStatusError(
				"DMM",
				resp.StatusCode(),
				fmt.Sprintf("DMM search returned status code %d", resp.StatusCode()),
			)
		}

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
		if err != nil {
			return "", fmt.Errorf("failed to parse DMM search results: %w", err)
		}

		candidates = append(candidates, extractContentIDCandidates(doc, matchIDs)...)
		if len(candidates) > 0 {
			break
		}
	}

	if len(candidates) == 0 {
		return "", models.NewScraperNotFoundError("DMM", "no matching content-id found in DMM search results")
	}

	foundContentID := candidates[0].contentID
	minLength := candidates[0].length

	for _, c := range candidates[1:] {
		if c.length < minLength {
			minLength = c.length
			foundContentID = c.contentID
		}
	}

	logging.Debugf("DMM: Selected shortest candidate: %s (length: %d) from %d total candidates", foundContentID, minLength, len(candidates))

	mapping := &models.ContentIDMapping{
		SearchID:  normalizedID,
		ContentID: foundContentID,
		Source:    s.Name(),
	}

	if err := s.contentIDRepo.Create(ctx, mapping); err != nil {
		logging.Debugf("DMM: Failed to cache content-id mapping for %s: %v", id, err)
	} else {
		logging.Debugf("DMM: Cached content-id mapping: %s -> %s", normalizedID, foundContentID)
	}

	return foundContentID, nil
}
