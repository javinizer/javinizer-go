package dmm

import (
	"context"
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func (s *scraper) ResolveContentID(id string) (string, error) {
	return s.resolveContentIDCtx(context.Background(), id)
}

func (s *scraper) ResolveContentIDCtx(ctx context.Context, id string) (string, error) {
	return s.resolveContentIDCtx(ctx, id)
}

func (s *scraper) resolveContentIDCtx(ctx context.Context, id string) (string, error) {
	cid, _, err := s.resolveContentIDWithOrigin(ctx, id)
	return cid, err
}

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

func (s *scraper) fetchDMMSearchDoc(ctx context.Context, query string) (*goquery.Document, error) {
	if err := s.rateLimiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("DMM: rate limit wait failed: %w", err)
	}
	resp, err := s.client.R().SetContext(ctx).Get(fmt.Sprintf(searchURL, query))
	if err != nil {
		return nil, fmt.Errorf("DMM search unavailable (possible geo-restriction or network error): %w", err)
	}
	if resp.StatusCode() == 403 || resp.StatusCode() == 451 {
		return nil, models.NewScraperStatusError("DMM", resp.StatusCode(), fmt.Sprintf("DMM access blocked (status %d, likely geo-restriction)", resp.StatusCode()))
	}
	if resp.StatusCode() != 200 {
		return nil, models.NewScraperStatusError("DMM", resp.StatusCode(), fmt.Sprintf("DMM search returned status code %d", resp.StatusCode()))
	}
	return scraperutil.ParseHTMLDocument(resp.String(), "failed to parse DMM search results")
}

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
	strippedSearchQuery := cleanPrefixRegex.ReplaceAllString(searchQuery, "$1")
	matchIDs := uniqueNonEmptyStrings([]string{searchQuery, strippedSearchQuery, cleanSearchID, contentID})

	candidates := make([]contentIDCandidate, 0)
	for _, query := range buildResolveContentIDSearchQueries(id, contentID) {
		doc, err := s.fetchDMMSearchDoc(ctx, query)
		if err != nil {
			return "", err
		}
		if candidates = append(candidates, extractContentIDCandidates(doc, matchIDs)...); len(candidates) > 0 {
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

	s.cacheContentID(ctx, normalizedID, foundContentID)
	return foundContentID, nil
}
