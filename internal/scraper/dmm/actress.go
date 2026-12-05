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

func (s *scraper) extractActresses(ctx context.Context, doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	actressIndexByID := make(map[int]int)

	doc.Find("tr").Each(func(i int, row *goquery.Selection) {
		labelCell := row.Find("td").First()
		if labelCell.Length() == 0 {
			return
		}

		labelText := strings.TrimSpace(labelCell.Text())

		isActressRow := strings.Contains(labelText, "Actress") ||
			strings.Contains(labelText, "actress") ||
			strings.Contains(labelText, "出演者") ||
			strings.Contains(labelText, "演者")

		if !isActressRow {
			return
		}

		contentCell := row.Find("td").Eq(1)
		if contentCell.Length() == 0 {
			return
		}

		contentCell.Find(actressLinkSelector).Each(func(j int, sel *goquery.Selection) {
			actress := s.extractActressFromLink(ctx, sel)
			if actress.DMMID == 0 {
				return
			}
			if actress.JapaneseName == "" && actress.FirstName != "" && actress.LastName != "" {
				actress.FirstName, actress.LastName = actress.LastName, actress.FirstName
			}

			if upsertActressInfo(&actresses, actressIndexByID, actress) {
				logging.Debugf("DMM: Actress extracted - Name: %s, ThumbURL: %s, ID: %d", actress.FullName(), actress.ThumbURL, actress.DMMID)
			}
		})
	})

	return actresses
}

func (s *scraper) extractActressesFromStreamingPage(ctx context.Context, doc *goquery.Document) []models.ActressInfo {
	actresses := make([]models.ActressInfo, 0)
	actressIndexByID := make(map[int]int)

	if castSection := doc.Find(`[data-e2eid='actress-information']`).First(); castSection.Length() > 0 {
		castSection.Find(actressLinkSelector).Each(func(i int, sel *goquery.Selection) {
			actress := s.extractActressFromLink(ctx, sel)
			if actress.DMMID == 0 {
				return
			}
			if upsertActressInfo(&actresses, actressIndexByID, actress) {
				logging.Debugf("DMM Streaming: Actress extracted from cast section - Name: %s, ID: %d", actress.FullName(), actress.DMMID)
			}
		})

		if len(actresses) > 0 {
			logging.Debugf("DMM Streaming: Found %d actresses in data-e2eid cast section", len(actresses))
			return actresses
		}
	}

	doc.Find("h2").Each(func(i int, heading *goquery.Selection) {
		if len(actresses) > 0 {
			return
		}
		if !strings.Contains(scraperutil.CleanString(heading.Text()), "この商品に出演しているAV女優") {
			return
		}

		container := findNearestActressContainer(heading)
		if container == nil || container.Length() == 0 {
			return
		}

		container.Find(actressLinkSelector).Each(func(j int, sel *goquery.Selection) {
			actress := s.extractActressFromLink(ctx, sel)
			if actress.DMMID == 0 {
				return
			}
			if upsertActressInfo(&actresses, actressIndexByID, actress) {
				logging.Debugf("DMM Streaming: Actress extracted from heading-matched cast section - Name: %s, ID: %d", actress.FullName(), actress.DMMID)
			}
		})
	})

	if len(actresses) > 0 {
		logging.Debugf("DMM Streaming: Found %d actresses via heading-matched cast section", len(actresses))
		return actresses
	}

	metadataSelectors := []string{
		buildScopedActressSelector("table"),
		buildScopedActressSelector("dl"),
		buildScopedActressSelector(".productData"),
		buildScopedActressSelector(".cmn-detail"),
		buildScopedActressSelector(".product-info"),
	}

	for _, selector := range metadataSelectors {
		doc.Find(selector).Each(func(i int, sel *goquery.Selection) {
			actress := s.extractActressFromLink(ctx, sel)
			if actress.DMMID > 0 {
				if !upsertActressInfo(&actresses, actressIndexByID, actress) {
					return
				}
				logging.Debugf("DMM Streaming: Actress extracted from metadata - Name: %s, ID: %d", actress.FullName(), actress.DMMID)
			}
		})

		if len(actresses) > 0 {
			logging.Debugf("DMM Streaming: Found %d actresses using selector: %s", len(actresses), selector)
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

	thumbURL := extractActressThumbURL(sel)

	isJapanese := actressJapaneseCharRe.MatchString(actressName)

	actress := models.ActressInfo{
		DMMID:    actressID,
		ThumbURL: thumbURL,
	}

	if isJapanese {
		actress.JapaneseName = actressName
	} else {
		parts := strings.Fields(actressName)
		if len(parts) >= 2 {
			actress.FirstName = parts[0]
			actress.LastName = parts[1]
		} else if len(parts) == 1 {
			actress.FirstName = parts[0]
		}
	}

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
	if matches := actressIDRegex.FindStringSubmatch(href); len(matches) > 1 {
		if actressID, err := strconv.Atoi(matches[1]); err == nil {
			return actressID
		}
	}
	if matches := actressArticleIDRegex.FindStringSubmatch(href); len(matches) > 1 {
		if actressID, err := strconv.Atoi(matches[1]); err == nil {
			return actressID
		}
	}
	return 0
}

func cleanActressName(name string) string {
	name = scraperutil.CleanString(name)
	name = actressParenRegex.ReplaceAllString(name, "")
	return strings.TrimSpace(name)
}

func shouldSkipActressName(name string) bool {
	return name == "" ||
		strings.Contains(name, "購入前") ||
		strings.Contains(name, "レビュー") ||
		strings.Contains(name, "ポイント")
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
	// Validate scheme/host after prefix handling and query stripping: scraped
	// HTML can carry file://, loopback, or metadata-host URLs that must not be
	// passed downstream as actress thumbnails. Reject anything that is not an
	// HTTP(S) URL on a DMM/FANZA host (parity with imageutil.IsDMMHost).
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

// actressThumbKey identifies one thumbnail lookup: the guessed URLs come from
// the DMM ID (via the actress page) and the romanized names.
type actressThumbKey struct {
	dmmID               int
	firstName, lastName string
}

// tryActressThumbURLs finds an actress thumbnail when the page has none. With
// a DMM actress ID the result is cached for the scraper's lifetime, so an
// actress appearing in many titles is looked up once; with
// actress_thumb_from_db a thumbnail already stored for the actress is reused.
func (s *scraper) tryActressThumbURLs(ctx context.Context, firstName, lastName string, dmmID int) string {
	// The guesses depend on the names as well as the ID, so the cache is keyed
	// on all three: a miss without names does not hide name-based guesses.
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
	// A cached miss only skips the probes: a thumbnail stored in the database
	// later in the run still wins.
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
	// Batch workers share this scraper: concurrent lookups of the same
	// actress share one actress-page fetch and probe round. The round is not
	// cancelled with any one caller, since others may still wait on it; its
	// requests are bounded by the client timeouts. Each caller stops waiting
	// when its own context ends.
	ch := s.actressThumbFlight.DoChan(fmt.Sprint(key), func() (any, error) {
		thumbURL, definitive := s.probeActressThumb(context.WithoutCancel(ctx), firstName, lastName, dmmID)
		// A miss is cached only when every lookup got an answer, so a
		// transient failure does not hide the thumbnail for the rest of the run.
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

// storedActressThumb returns the thumbnail stored for the actress in the local
// database, or "" when the lookup is disabled or has none. ok is false when
// the lookup failed, so the caller does not cache a miss.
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

// probeActressThumb guesses thumbnail URLs from the actress's names and probes
// them concurrently, returning the first candidate (in guess order) that
// exists. definitive is false when some
// lookup failed without an answer.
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

	// Probes start in guess order, at most maxThumbProbes at a time. The
	// earliest candidate that exists wins, so a hit is returned as soon as
	// every candidate before it has settled; the rest are cancelled.
	settled := make([]*probeResult, len(candidates))
	launched, inFlight, next := 0, 0, 0
	// earliestHit bounds the launches: guesses after a known hit cannot win.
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

// maxThumbProbes bounds the concurrent thumbnail probes for one actress, so
// batch workers do not burst requests at the image host.
const maxThumbProbes = 4

// isThumbAnswer reports whether a thumbnail probe settles that candidate: a
// hit, a redirect to DMM's now_printing placeholder, or a definite absence.
// Other redirects (a proxy or geo-block), rate limits (429), refusals and
// server errors leave it open to a retry.
func isThumbAnswer(status int, location string) bool {
	if status >= http.StatusMultipleChoices && status < http.StatusBadRequest {
		return strings.Contains(location, "now_printing")
	}
	return status < http.StatusBadRequest || status == http.StatusNotFound || status == http.StatusGone
}

// extractRomajiVariantsFromActressPageCtx reads the actress's hiragana reading
// from her DMM page and returns romaji spellings of it for thumbnail guesses.
// ok is false when the page could not be fetched or parsed.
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
