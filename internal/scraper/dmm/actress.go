package dmm

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func (s *scraper) collectActressesFromScope(ctx context.Context, scope *goquery.Selection, selector string, actresses *[]models.ActressInfo, indexByID map[int]int, swapWestern bool) {
	scope.Find(selector).Each(func(_ int, sel *goquery.Selection) {
		actress := s.extractActressFromLink(ctx, sel)
		if actress.DMMID == 0 {
			return
		}
		if swapWestern && actress.JapaneseName == "" && actress.FirstName != "" && actress.LastName != "" {
			actress.FirstName, actress.LastName = actress.LastName, actress.FirstName
		}
		upsertActressInfo(actresses, indexByID, actress)
	})
}

func (s *scraper) extractActresses(ctx context.Context, doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	actressIndexByID := make(map[int]int)

	doc.Find("tr").Each(func(_ int, row *goquery.Selection) {
		labelCell := row.Find("td").First()
		if labelCell.Length() == 0 {
			return
		}
		if !scraperutil.ContainsAny(strings.TrimSpace(labelCell.Text()), "Actress", "actress", "出演者", "演者") {
			return
		}
		if contentCell := row.Find("td").Eq(1); contentCell.Length() > 0 {
			s.collectActressesFromScope(ctx, contentCell, actressLinkSelector, &actresses, actressIndexByID, true)
		}
	})

	return actresses
}

func (s *scraper) extractActressesFromStreamingPage(ctx context.Context, doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	actressIndexByID := make(map[int]int)

	if castSection := doc.Find(`[data-e2eid='actress-information']`).First(); castSection.Length() > 0 {
		s.collectActressesFromScope(ctx, castSection, actressLinkSelector, &actresses, actressIndexByID, false)
		if len(actresses) > 0 {
			return actresses
		}
	}

	doc.Find("h2").EachWithBreak(func(_ int, heading *goquery.Selection) bool {
		if !strings.Contains(scraperutil.CleanString(heading.Text()), "この商品に出演しているAV女優") {
			return true
		}
		if container := findNearestActressContainer(heading); container != nil && container.Length() > 0 {
			s.collectActressesFromScope(ctx, container, actressLinkSelector, &actresses, actressIndexByID, false)
		}
		return len(actresses) == 0
	})
	if len(actresses) > 0 {
		return actresses
	}

	for _, scope := range []string{"table", "dl", ".productData", ".cmn-detail", ".product-info"} {
		s.collectActressesFromScope(ctx, doc.Selection, buildScopedActressSelector(scope), &actresses, actressIndexByID, false)
		if len(actresses) > 0 {
			return actresses
		}
	}

	logging.Debug("DMM Streaming: No reliable cast section found; skipping global actress-link fallback")
	return actresses
}

func (s *scraper) extractActressFromLink(ctx context.Context, sel *goquery.Selection) models.ActressInfo {
	href, exists := sel.Attr("href")
	if !exists {
		return models.ActressInfo{}
	}
	actressID := extractActressID(href)
	if actressID == 0 {
		return models.ActressInfo{}
	}
	actressName := cleanActressName(sel.Text())
	if shouldSkipActressName(actressName) {
		return models.ActressInfo{}
	}

	actress := scraperutil.ActressFromNameParts(actressName, false, false)
	actress.DMMID = actressID
	actress.ThumbURL = extractActressThumbURL(sel)
	if actress.ThumbURL == "" {
		actress.ThumbURL = s.tryActressThumbURLs(ctx, actress.FirstName, actress.LastName, actress.DMMID)
	}
	return actress
}

func buildScopedActressSelector(scope string) string {
	return fmt.Sprintf(
		"%s a[href*='?actress='], %s a[href*='&actress='], %s a[href*='/article=actress/id=']",
		scope, scope, scope,
	)
}

func findNearestActressContainer(sel *goquery.Selection) *goquery.Selection {
	if sel == nil {
		return nil
	}

	container := sel.Parent()
	for depth := 0; depth < 8 && container.Length() > 0; depth++ {
		if container.Find(actressLinkSelector).Length() > 0 {
			return container
		}
		container = container.Parent()
	}

	return nil
}

func extractActressID(href string) int {
	if raw := scraperutil.FirstRegexGroup(href, actressIDRegex, actressArticleIDRegex); raw != "" {
		if actressID, err := strconv.Atoi(raw); err == nil {
			return actressID
		}
	}
	return 0
}

func cleanActressName(name string) string {
	return strings.TrimSpace(actressParenRegex.ReplaceAllString(scraperutil.CleanString(name), ""))
}

func shouldSkipActressName(name string) bool {
	return name == "" || scraperutil.ContainsAny(name, "購入前", "レビュー", "ポイント")
}

func extractActressThumbURL(sel *goquery.Selection) string {
	extractFrom := func(root *goquery.Selection) string {
		if root == nil || root.Length() == 0 {
			return ""
		}

		if img := root.Find("img").First(); img.Length() > 0 {
			for _, attr := range []string{"data-src", "src", "srcset"} {
				if value, exists := img.Attr(attr); exists && value != "" && !strings.HasPrefix(value, "data:image") {
					return value
				}
			}
		}

		if source := root.Find("source").First(); source.Length() > 0 {
			if value, exists := source.Attr("srcset"); exists && value != "" {
				return value
			}
		}

		return ""
	}

	if thumbURL := normalizeActressThumbURL(extractFrom(sel)); thumbURL != "" {
		return thumbURL
	}

	return normalizeActressThumbURL(extractFrom(sel.Parent()))
}

func normalizeActressThumbURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}

	rawURL = strings.ReplaceAll(rawURL, "&amp;", "&")
	if commaIdx := strings.Index(rawURL, ","); commaIdx != -1 {
		rawURL = strings.TrimSpace(rawURL[:commaIdx])
	}
	if whitespaceIdx := strings.IndexAny(rawURL, " \t\r\n"); whitespaceIdx != -1 {
		rawURL = rawURL[:whitespaceIdx]
	}

	if strings.HasPrefix(rawURL, "//") {
		rawURL = "https:" + rawURL
	}
	if strings.HasPrefix(rawURL, "/") {
		rawURL = "https://video.dmm.co.jp" + rawURL
	}
	rawURL = strings.Replace(rawURL, "awsimgsrc.dmm.co.jp/pics_dig", "pics.dmm.co.jp", 1)

	if queryIdx := strings.Index(rawURL, "?"); queryIdx != -1 {
		rawURL = rawURL[:queryIdx]
	}

	rawURL = strings.TrimSpace(rawURL)
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !imageutil.IsDMMHost(parsed.Hostname()) {
		return ""
	}
	return rawURL
}

func upsertActressInfo(actresses *[]models.ActressInfo, indexByID map[int]int, actress models.ActressInfo) bool {
	if actress.DMMID == 0 {
		return false
	}

	if idx, exists := indexByID[actress.DMMID]; exists {
		existing := &(*actresses)[idx]
		if existing.ThumbURL == "" && actress.ThumbURL != "" {
			existing.ThumbURL = actress.ThumbURL
		}
		if existing.JapaneseName == "" && actress.JapaneseName != "" {
			existing.JapaneseName = actress.JapaneseName
		}
		if existing.FirstName == "" && actress.FirstName != "" {
			existing.FirstName = actress.FirstName
		}
		if existing.LastName == "" && actress.LastName != "" {
			existing.LastName = actress.LastName
		}
		return false
	}

	indexByID[actress.DMMID] = len(*actresses)
	*actresses = append(*actresses, actress)
	return true
}

type actressThumbKey struct {
	dmmID               int
	firstName, lastName string
}

func (s *scraper) tryActressThumbURLs(ctx context.Context, firstName, lastName string, dmmID int) string {
	key := actressThumbKey{dmmID: dmmID, firstName: strings.ToLower(firstName), lastName: strings.ToLower(lastName)}
	cachedMiss := false
	if dmmID > 0 {
		if cached, ok := s.actressThumbs.Load(key); ok {
			if cached.(string) != "" {
				return cached.(string)
			}
			cachedMiss = true
		}
	}
	stored, storedOK := s.storedActressThumb(ctx, dmmID)
	if stored != "" {
		s.actressThumbs.Store(key, stored)
		return stored
	}
	if cachedMiss {
		return ""
	}

	if dmmID <= 0 {
		thumbURL, _ := s.probeActressThumb(ctx, firstName, lastName, dmmID)
		return thumbURL
	}
	ch := s.actressThumbFlight.DoChan(fmt.Sprint(key), func() (any, error) {
		thumbURL, definitive := s.probeActressThumb(context.WithoutCancel(ctx), firstName, lastName, dmmID)
		if thumbURL != "" || definitive && storedOK {
			s.actressThumbs.Store(key, thumbURL)
		}
		return thumbURL, nil
	})
	select {
	case r := <-ch:
		return r.Val.(string)
	case <-ctx.Done():
		return ""
	}
}

func (s *scraper) storedActressThumb(ctx context.Context, dmmID int) (thumbURL string, ok bool) {
	if s.actressLookup == nil || dmmID <= 0 {
		return "", true
	}
	actress, err := s.actressLookup.FindByDMMID(ctx, dmmID)
	if err != nil {
		logging.Debugf("DMM: Stored thumbnail lookup for actress %d failed: %v", dmmID, err)
		return "", false
	}
	if actress == nil {
		return "", true
	}
	if actress.ThumbURL != "" {
		logging.Debugf("DMM: Using stored thumbnail for actress %d: %s", dmmID, actress.ThumbURL)
	}
	return actress.ThumbURL, true
}

func (s *scraper) probeActressThumb(ctx context.Context, firstName, lastName string, dmmID int) (thumbURL string, definitive bool) {
	candidates := make([]string, 0)
	definitive = true

	if firstName != "" && lastName != "" {
		firstLower := strings.ToLower(firstName)
		lastLower := strings.ToLower(lastName)

		candidates = append(candidates,
			fmt.Sprintf("https://pics.dmm.co.jp/mono/actjpgs/%s_%s.jpg", lastLower, firstLower),
			fmt.Sprintf("https://pics.dmm.co.jp/mono/actjpgs/%s_%s.jpg", firstLower, lastLower),
		)
	}

	if dmmID > 0 {
		romajiVariants, ok := s.extractRomajiVariantsFromActressPageCtx(ctx, dmmID)
		definitive = ok
		for _, romaji := range romajiVariants {
			candidates = append(candidates,
				fmt.Sprintf("https://pics.dmm.co.jp/mono/actjpgs/%s.jpg", romaji),
			)
		}
	}

	client := s.imageClient(s.thumbnailClient)
	probeCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	type probeResult struct {
		i               int
		found, answered bool
	}
	results := make(chan probeResult, len(candidates))
	probe := func(i int) {
		resp, err := client.R().
			SetContext(probeCtx).
			SetDoNotParseResponse(true).
			Head(candidates[i])
		if err != nil {
			results <- probeResult{i: i}
			return
		}
		_ = resp.RawBody().Close()
		results <- probeResult{
			i:        i,
			found:    resp.StatusCode() == http.StatusOK,
			answered: isThumbAnswer(resp.StatusCode(), resp.Header().Get("Location")),
		}
	}

	settled := make([]*probeResult, len(candidates))
	launched, inFlight, next := 0, 0, 0
	earliestHit := len(candidates)
	for next < len(candidates) {
		if launched < earliestHit && inFlight < maxThumbProbes {
			i := launched
			wg.Go(func() { probe(i) })
			launched++
			inFlight++
			continue
		}
		r := <-results
		inFlight--
		settled[r.i] = &r
		if r.found && r.i < earliestHit {
			earliestHit = r.i
		}
		for ; next < len(candidates) && settled[next] != nil; next++ {
			if settled[next].found {
				logging.Debugf("DMM: Found actress thumbnail via fallback: %s", candidates[next])
				return candidates[next], true
			}
			if !settled[next].answered {
				definitive = false
			}
		}
	}

	logging.Debugf("DMM: No actress thumbnail found (tried %d candidates)", len(candidates))
	return "", definitive
}

const maxThumbProbes = 4

func isThumbAnswer(status int, location string) bool {
	if status >= http.StatusMultipleChoices && status < http.StatusBadRequest {
		return strings.Contains(location, "now_printing")
	}
	return status < http.StatusBadRequest || status == http.StatusNotFound || status == http.StatusGone
}

func (s *scraper) extractRomajiVariantsFromActressPageCtx(ctx context.Context, dmmID int) (variants []string, ok bool) {
	url := fmt.Sprintf("https://www.dmm.co.jp/mono/dvd/-/list/=/article=actress/id=%d/", dmmID)

	if err := s.rateLimiter.Wait(ctx); err != nil {
		logging.Debugf("DMM: Rate limit wait failed for actress page: %v", err)
		return nil, false
	}

	resp, err := s.client.R().SetContext(ctx).Get(url)
	if err != nil || resp.StatusCode() != 200 {
		logging.Debugf("DMM: Failed to fetch actress page for ID %d", dmmID)
		return nil, false
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.String()))
	if err != nil {
		return nil, false
	}

	title := doc.Find("title").Text()

	re := regexp.MustCompile(`\(([ぁ-ん]+)\)`)
	matches := re.FindStringSubmatch(title)

	if len(matches) < 2 {
		logging.Debugf("DMM: No hiragana reading found in actress page title")
		return nil, true
	}

	hiragana := matches[1]
	logging.Debugf("DMM: Extracted hiragana reading: %s", hiragana)

	romaji := hiraganaToRomaji(hiragana)
	logging.Debugf("DMM: Converted to romaji: %s", romaji)

	variants = make([]string, 0)

	if len(romaji) >= 4 {
		splitPoints := []int{8, 7, 6, 5, 4, 3, 9, 10, 2}
		for _, splitPoint := range splitPoints {
			if splitPoint < len(romaji)-1 {
				lastName := romaji[:splitPoint]
				firstName := romaji[splitPoint:]
				variant := lastName + "_" + firstName
				variants = append(variants, variant)
			}
		}
	}

	variants = append(variants, romaji)

	logging.Debugf("DMM: Generated %d romaji variants from hiragana", len(variants))
	return variants, true
}
