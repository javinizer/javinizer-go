package dmm

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
)

var (
	separatorRunRegex   = regexp.MustCompile(`[-_.\s]+`)
	markerlessTailRegex = regexp.MustCompile(`^\d*(?:t28|[a-z]+)\d+[ez]?$`)
	nonAlnumRegex       = regexp.MustCompile(`[^a-z0-9]+`)
)

func cachedRemasterIdentityMatches(id, cid, marker, series, suffix string, raw bool) bool {
	if strings.TrimSpace(cid) == "" {
		return false
	}
	if marker == "" {
		return true
	}
	if raw {
		return strings.EqualFold(strings.TrimSpace(id), strings.TrimSpace(cid))
	}
	clean := cleanPrefixRegex.ReplaceAllString(strings.ToLower(cid), "$1")
	cachedMarker, cachedSuffix, ok := remasterid.ParseAnchoredMarkerCID(clean)
	if !ok || !remasterid.AnchoredCIDSeriesMatches(cid, series) || cachedMarker != marker || cachedSuffix != suffix {
		return false
	}
	if marker == "ai" {
		return true
	}
	qTail, qOK := remasterid.ParseTail(id)
	cTail, cOK := remasterid.ParseTail(cid)
	if !qOK || !cOK {
		return true
	}
	return qTail.TrimmedNumber() == cTail.TrimmedNumber()
}

func classifyRemasterQuery(id string) (foldedMarker, series, catalogSuffix string, isContentID bool) {
	stripped := remasterid.StripRentalSuffix(id)
	isContentID = remasterid.IsRawCIDShape(stripped)
	tail, ok := remasterid.ParseTail(stripped)
	if !ok {
		return "", "", "", isContentID
	}
	return tail.FoldedMarker(), tail.Series, tail.Suffix, isContentID
}

func canonicalRemasterDisplayID(id string) string {
	return remasterid.CanonicalDisplayID(id)
}

func t28CidDisplayID(cid string) string {
	if _, ambiguous := remasterid.UnprovenT28CIDNumber(cid); ambiguous {
		return ""
	}
	tail, ok := remasterid.ParseTail(cid)
	if !ok {
		return remasterid.CanonicalDisplayID(cleanPrefixRegex.ReplaceAllString(strings.ToLower(cid), "$1"))
	}
	if tail.Series == remasterid.T28Series {
		return remasterid.FormatCanonicalDisplayID(tail.Series, tail.TrimmedNumber(), tail.Suffix, tail.Marker)
	}
	return tail.CanonicalDisplayID()
}

func bindResolvedCID(urlCID, resolved string, exact bool) bool {
	if exact {
		a := remasterid.StripRentalSuffix(urlCID)
		b := remasterid.StripRentalSuffix(resolved)
		return a == b || remasterid.NormalizeCIDPadding(a) == remasterid.NormalizeCIDPadding(b)
	}
	a := remasterid.StripRentalSuffix(remasterid.CompactSeparators(urlCID))
	b := remasterid.CompactSeparators(resolved)
	if a == b {
		return true
	}
	ac := cleanPrefixRegex.ReplaceAllString(a, "$1")
	bc := cleanPrefixRegex.ReplaceAllString(b, "$1")
	return ac != "" && ac == bc
}

func remasterSearchSpellings(id string) []string {
	tail, ok := remasterid.ParseTail(id)
	if !ok {
		return nil
	}
	padded := tail.Number
	if len(padded) < 5 {
		padded = strings.Repeat("0", 5-len(padded)) + padded
	}
	paddedSuffix := padded + tail.Suffix
	displayMarker := "hd"
	short := "h"
	if tail.Marker == "ai" {
		displayMarker = "ai"
		short = "ai"
	}
	return []string{
		tail.Series + "-" + tail.Number + tail.Suffix + "-" + displayMarker,
		tail.Series + tail.Number + tail.Suffix + displayMarker,
		tail.Series + paddedSuffix + displayMarker,
		tail.Series + "-" + paddedSuffix + "-" + displayMarker,
		tail.Series + tail.Number + tail.Suffix + short,
		tail.Series + paddedSuffix + short,
	}
}

type remasterCandidate struct {
	contentID string
	cleanID   string
	urls      []string
	length    int
}

func extractRemasterContentIDCandidates(doc *goquery.Document, wantSeries, wantFoldedMarker, wantSuffix string) []remasterCandidate {
	var out []remasterCandidate
	if doc == nil {
		return out
	}
	doc.Find("a").Each(func(i int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}
		var rawCID string
		if strings.Contains(href, "cid=") {
			if mm := dmmCIDRegex.FindStringSubmatch(href); len(mm) > 1 {
				rawCID = mm[1]
			}
		} else if strings.Contains(href, "video.dmm.co.jp") && strings.Contains(href, "id=") {
			if mm := dmmIDRegex.FindStringSubmatch(href); len(mm) > 1 {
				rawCID = mm[1]
			}
		}
		if rawCID == "" {
			return
		}
		rawCID = remasterid.StripRentalSuffix(rawCID)
		norm := strings.ToLower(strings.ReplaceAll(rawCID, "-", ""))
		clean := cleanPrefixRegex.ReplaceAllString(norm, "$1")
		folded, suffix, ok := remasterid.ParseAnchoredMarkerCID(clean)
		_, unproven := remasterid.UnprovenT28CIDNumber(norm)
		seriesMatches := remasterid.AnchoredCIDSeriesMatches(norm, wantSeries) || (wantSeries == "t" && unproven)
		if !ok || !seriesMatches || folded != wantFoldedMarker || suffix != wantSuffix {
			return
		}
		fullURL := ""
		if strings.HasPrefix(href, "/") {
			fullURL = "https://www.dmm.co.jp" + href
		} else if strings.HasPrefix(href, "http") {
			fullURL = href
		}
		out = append(out, remasterCandidate{contentID: norm, cleanID: clean, urls: []string{fullURL}, length: len(clean)})
	})
	return out
}

func (s *scraper) resolveRemasterContentID(ctx context.Context, id, normalizedID, foldedMarker, series, catalogSuffix string) (string, error) {
	queries := uniqueNonEmptyStrings(append(buildResolveContentIDSearchQueries(id, normalizeContentID(id)), remasterSearchSpellings(id)...))

	type aggCand struct {
		contentID string
		urls      []string
	}
	order := []string{}
	byContentID := map[string]*aggCand{}

	for _, query := range queries {
		searchURLFormatted := fmt.Sprintf(searchURL, query)
		logging.Debugf("DMM: remaster resolution query variation: %s", query)

		if err := s.rateLimiter.Wait(ctx); err != nil {
			return "", fmt.Errorf("DMM: rate limit wait failed: %w", err)
		}
		resp, err := s.client.R().SetContext(ctx).Get(searchURLFormatted)
		if err != nil {
			return "", fmt.Errorf("DMM search unavailable (possible geo-restriction or network error): %w", err)
		}
		if resp.StatusCode() == 403 || resp.StatusCode() == 451 {
			return "", models.NewScraperStatusError("DMM", resp.StatusCode(), fmt.Sprintf("DMM access blocked (status %d, likely geo-restriction)", resp.StatusCode()))
		}
		if resp.StatusCode() != 200 {
			return "", models.NewScraperStatusError("DMM", resp.StatusCode(), fmt.Sprintf("DMM search returned status code %d", resp.StatusCode()))
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
		var pageCands []remasterCandidate
		if err == nil {
			pageCands = extractRemasterContentIDCandidates(doc, series, foldedMarker, catalogSuffix)
		}
		for _, c := range pageCands {
			if existing, ok := byContentID[c.contentID]; ok {
				for _, u := range c.urls {
					if !slices.Contains(existing.urls, u) {
						existing.urls = append(existing.urls, u)
					}
				}
				continue
			}
			byContentID[c.contentID] = &aggCand{contentID: c.contentID, urls: append([]string{}, c.urls...)}
			order = append(order, c.contentID)
		}
	}

	if len(order) == 0 {
		return "", models.NewScraperNotFoundError("DMM", "no matching marker content-id found in DMM search results")
	}

	var verified []string
	for _, contentID := range order {
		c := byContentID[contentID]
		status, err := s.verifyCandidateDisplayID(ctx, id, c.urls)
		if err != nil {
			return "", fmt.Errorf("DMM: remaster display verification for %s: %w", id, err)
		}
		if status == displayVerified {
			verified = append(verified, contentID)
		}
	}
	if len(verified) == 1 {
		resolved := byContentID[verified[0]].contentID
		s.cacheContentID(ctx, normalizedID, resolved)
		return resolved, nil
	}
	return "", models.NewScraperNotFoundError("DMM", fmt.Sprintf("remaster resolution for %s could not verify a unique candidate (%d verified of %d distinct)", id, len(verified), len(order)))
}

func (s *scraper) cacheContentID(ctx context.Context, searchID, contentID string) {
	mapping := &models.ContentIDMapping{SearchID: searchID, ContentID: contentID, Source: s.Name()}
	if err := s.contentIDRepo.Create(ctx, mapping); err != nil {
		logging.Debugf("DMM: Failed to cache content-id mapping for %s: %v", searchID, err)
	}
}

type displayStatus int

const (
	displayVerified displayStatus = iota
	displayRejected
	displayUnverifiable
)

func (s *scraper) verifyCandidateDisplayID(ctx context.Context, id string, urls []string) (displayStatus, error) {
	identities := map[string]struct{}{}
	for _, u := range urls {
		if u == "" || (!strings.HasPrefix(u, "https://www.dmm.co.jp/") && !strings.HasPrefix(u, "https://video.dmm.co.jp/")) {
			continue
		}
		if err := s.rateLimiter.Wait(ctx); err != nil {
			return displayUnverifiable, err
		}
		var body string
		if strings.HasPrefix(u, "https://video.dmm.co.jp/") && s.useBrowser {
			page, err := s.fetchBrowserPage(ctx, u)
			body = page.HTML
			if err != nil {
				if ctx.Err() != nil {
					return displayUnverifiable, ctx.Err()
				}
				continue
			}
		} else {
			resp, err := s.client.R().SetContext(ctx).Get(u)
			if err != nil {
				if ctx.Err() != nil {
					return displayUnverifiable, ctx.Err()
				}
				continue
			}
			if resp.StatusCode() != 200 {
				continue
			}
			body = resp.String()
		}
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(body)); err == nil {
			if rawRemasterCIDPageConflict(doc, u) {
				return displayRejected, nil
			}
			if display := extractDisplayID(doc); display != "" {
				if tail, ok := remasterid.ParseTail(display); ok {
					identities[tail.IdentityKey()] = struct{}{}
				}
			}
		}
	}
	if len(identities) == 1 {
		if tail, ok := remasterid.ParseTail(id); ok {
			if _, match := identities[tail.IdentityKey()]; match {
				return displayVerified, nil
			}
		}
		return displayRejected, nil
	}
	return displayUnverifiable, nil
}

func extractDisplayID(doc *goquery.Document) string {
	var out string
	doc.Find("tr").EachWithBreak(func(i int, sel *goquery.Selection) bool {
		th := strings.TrimSpace(sel.Find("th").First().Text())
		label := th
		if label == "" {
			label = strings.TrimSpace(sel.Find("td").First().Text())
		}
		if strings.Contains(label, "商品番号") || !strings.Contains(label, "品番") {
			return true
		}
		cells := sel.Find("td")
		var value string
		if th != "" {
			value = cells.First().Text()
		} else if cells.Length() >= 2 {
			value = cells.Eq(1).Text()
		}
		lower := strings.ToLower(value)
		norm := nonAlnumRegex.ReplaceAllString(lower, "")
		if norm == "" {
			return true
		}
		out = displaySeparatorForm(lower)
		return false
	})
	return out
}

func displaySeparatorForm(lower string) string {
	trimmed := strings.Trim(lower, "-_. ")
	return separatorRunRegex.ReplaceAllString(trimmed, "-")
}

func displayIdentityTuple(display string) (series, value, suffix, marker string, ok bool) {
	tail, ok := remasterid.ParseTail(display)
	if !ok {
		return "", "", "", "", false
	}
	return tail.Series, tail.TrimmedNumber(), tail.Suffix, tail.FoldedMarker(), true
}

func isMarkerlessDisplayID(display string) bool {
	return markerlessTailRegex.MatchString(remasterid.CompactSeparators(display))
}

func pageDisplayIdentityForCID(doc *goquery.Document, cid, series, foldedMarker, catalogSuffix string) (string, bool) {
	if doc == nil {
		return "", false
	}
	display := extractDisplayID(doc)
	if display == "" {
		return "", false
	}
	pSeries, number, ez, marker, ok := displayIdentityTuple(display)
	if !ok {
		if foldedMarker != "" && isMarkerlessDisplayID(display) {
			return "", true
		}
		return "", false
	}
	ambiguousNumber, ambiguousCID := remasterid.UnprovenT28CIDNumber(cid)
	if ambiguousCID && series == remasterid.T28Series && pSeries == "t" {
		series = "t"
	}
	if pSeries != series || ez != catalogSuffix || marker != foldedMarker {
		return "", true
	}
	if marker != "ai" {
		cidTail, cidOK := remasterid.ParseTail(cid)
		cidNumber := cidTail.Number
		if ambiguousCID && pSeries == "t" {
			cidNumber = "28" + ambiguousNumber
		}
		if cidOK && remasterid.TrimNumberZeros(cidNumber) != number {
			return "", true
		}
	}
	return remasterid.FormatCanonicalDisplayID(pSeries, number, ez, marker), false
}

func pageRemasterDisplayID(doc *goquery.Document, cid, series, foldedMarker, catalogSuffix string) string {
	pageID, _ := pageDisplayIdentityForCID(doc, cid, series, foldedMarker, catalogSuffix)
	return pageID
}
