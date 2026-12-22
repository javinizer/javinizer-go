package dmm

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

var (
	dateRegex      = regexp.MustCompile(`\d{4}/\d{2}/\d{2}`)
	runtimeRegex   = regexp.MustCompile(`(\d+)\s?(?:minutes|分)`)
	seriesRegex    = regexp.MustCompile(`<a href="(?:/digital/videoa/|(?:/en)?/mono/dvd/)-/list/=/article=series/id=\d*/"[^>]*?>(.*)</a></td>`)
	ratingRegex    = regexp.MustCompile(`<strong>(.*)\s?(?:points|点)</strong>`)
	votesRegex     = regexp.MustCompile(`<p class="d-review__evaluates">.*?<strong>(\d+)</strong>`)
	genreNameRegex = regexp.MustCompile(`>([^<]+)</a>`)
	ratingWordMap  = map[string]float64{"One": 1.0, "Two": 2.0, "Three": 3.0, "Four": 4.0, "Five": 5.0}
)

func (s *scraper) parseHTML(ctx context.Context, doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	cid := extractContentIDFromURL(sourceURL)
	marker, series, catalogSuffix, _ := classifyRemasterQuery(cid)
	if marker != "" {
		if _, conflict := pageDisplayIdentityForCID(doc, cid, series, marker, catalogSuffix); conflict {
			return nil, models.NewScraperNotFoundError("DMM", fmt.Sprintf("DMM page for %s publishes a different release", cid))
		}
	}
	return s.parseHTMLWithOptions(ctx, doc, sourceURL, marker != "")
}

func (s *scraper) parseHTMLWithOptions(ctx context.Context, doc *goquery.Document, sourceURL string, verbatimContentID bool) (*models.ScraperResult, error) {
	result := &models.ScraperResult{
		Source:    s.Name(),
		SourceURL: sourceURL,
		Language:  "ja",
	}

	isNewSite := isVideoDMMURL(sourceURL)
	if doc.Url != nil {
		isNewSite = isVideoDMMURL(doc.Url.String())
		if cid := videoAVCID(sourceURL); cid != "" {
			if videoAVCID(doc.Url.String()) != cid {
				return nil, models.NewScraperNotFoundError("DMM", "video page does not match the requested content ID")
			}
			verbatimContentID = true
		}
	}
	var jsonldMetadata map[string]any
	if isNewSite {
		jsonldMetadata = extractMetadataFromJSONLD(doc)
	}

	s.extractIdentifiers(result, doc, sourceURL, verbatimContentID)
	s.extractTextualMetadata(result, doc, isNewSite, jsonldMetadata)
	if isNewSite && strings.TrimSpace(result.Title) == "" {
		hit := s.findVideoProduct(ctx, sourceURL, doc.Url)
		result.Title = strings.TrimSpace(hit.Title)
		result.OriginalTitle = result.Title
		if cover := hit.PackageImage.LargeURL; isDigitalCoverURL(cover) && getStringFromMetadata(jsonldMetadata, "cover_url") == "" {
			jsonldMetadata["cover_url"] = cmp.Or(s.extractCoverURLNewSite(doc, ""), cover)
		}
	}
	s.extractStructuredData(ctx, result, doc, sourceURL, isNewSite, jsonldMetadata)
	s.extractMediaFields(ctx, result, doc, sourceURL, isNewSite, jsonldMetadata)

	return result, nil
}

func (s *scraper) extractIdentifiers(result *models.ScraperResult, doc *goquery.Document, sourceURL string, verbatim bool) {
	cid := extractContentIDFromURL(sourceURL)
	if cid == "" {
		return
	}
	if verbatim {
		cid = strings.ToLower(strings.ReplaceAll(remasterid.StripRentalSuffix(cid), "-", ""))
		result.ContentID = cid
		result.ID = normalizeID(cid)
		if marker, series, catalogSuffix, _ := classifyRemasterQuery(cid); marker != "" {
			switch {
			case marker == "ai":
				result.ID = ""
			case series == remasterid.T28Series:
				result.ID = t28CidDisplayID(cid)
			case strings.HasSuffix(result.ID, "HD"):
				result.ID = result.ID[:len(result.ID)-2] + "H"
			}
			if pageID := pageRemasterDisplayID(doc, cid, series, marker, catalogSuffix); pageID != "" {
				result.ID = pageID
			}
		}
		return
	}
	cid = stripRentalSuffix(cid)
	if cleaned := cleanPrefixRegex.ReplaceAllString(strings.ToLower(cid), "$1"); cleaned != "" {
		cid = cleaned
	}
	result.ContentID = cid
	result.ID = normalizeID(cid)
}

func (s *scraper) extractTextualMetadata(result *models.ScraperResult, doc *goquery.Document, isNewSite bool, jsonldMetadata map[string]any) {
	if !isNewSite {
		jsonldMetadata = nil
	}

	var japaneseTitle string
	if isNewSite {
		japaneseTitle = cmp.Or(
			getStringFromMetadata(jsonldMetadata, "title"),
			scraperutil.FirstValue(doc,
				scraperutil.AttrSelector{Selector: "h1"},
				scraperutil.AttrSelector{Selector: `meta[property="og:title"]`, Attr: "content"},
			),
		)
	} else {
		japaneseTitle = scraperutil.CleanString(doc.Find("h1#title.item").Text())
	}
	result.Title = japaneseTitle
	result.OriginalTitle = japaneseTitle
	result.Description = cmp.Or(getStringFromMetadata(jsonldMetadata, "description"), s.extractDescription(doc, isNewSite))
	result.Director = s.extractDirector(doc)
	result.Maker = cmp.Or(getStringFromMetadata(jsonldMetadata, "maker"), s.extractMaker(doc, isNewSite))
	result.Label = s.extractLabel(doc)
	result.Series = s.extractSeries(doc, isNewSite)
}

func (s *scraper) extractStructuredData(ctx context.Context, result *models.ScraperResult, doc *goquery.Document, sourceURL string, isNewSite bool, jsonldMetadata map[string]any) {
	if !isNewSite {
		jsonldMetadata = nil
	}

	result.ReleaseDate = cmp.Or(getTimeFromMetadata(jsonldMetadata, "release_date"), s.extractReleaseDate(doc))
	result.Runtime = s.extractRuntime(doc)

	ratingValue := getFloat64FromMetadata(jsonldMetadata, "rating_value")
	ratingCount := getIntFromMetadata(jsonldMetadata, "rating_count")
	if ratingValue > 0 || ratingCount > 0 {
		result.Rating = &models.Rating{Score: ratingValue, Votes: ratingCount}
	} else {
		result.Rating = s.extractRating(doc, isNewSite)
	}

	if genres := getStringSliceFromMetadata(jsonldMetadata, "genres"); len(genres) > 0 {
		result.Genres = genres
	} else {
		result.Genres = s.extractGenres(doc)
	}

	isMonthlyPage := !isNewSite && strings.Contains(sourceURL, "/monthly/")
	switch {
	case isMonthlyPage:
		logging.Debug("DMM: Skipping actress extraction (monthly page - no actress data)")
	case !s.scrapeActress:
		logging.Debug("DMM: Skipping actress extraction (scrape_actress=false)")
	case isNewSite:
		result.Actresses = s.extractActressesFromStreamingPage(ctx, doc)
		logging.Debugf("DMM: Extracted %d actresses from streaming page", len(result.Actresses))
	default:
		result.Actresses = s.extractActresses(ctx, doc)
		logging.Debugf("DMM: Extracted %d actresses", len(result.Actresses))
	}
}

func (s *scraper) extractMediaFields(ctx context.Context, result *models.ScraperResult, doc *goquery.Document, sourceURL string, isNewSite bool, jsonldMetadata map[string]any) {
	if !isNewSite {
		jsonldMetadata = nil
	}

	result.CoverURL = cmp.Or(getStringFromMetadata(jsonldMetadata, "cover_url"), s.extractCoverURL(doc, isNewSite, result.ContentID))

	if !isNewSite && strings.Contains(result.CoverURL, "/mono/movie/") {
		pageCID := cmp.Or(scraperutil.FirstRegexGroup(sourceURL, dmmCIDRegex), result.ContentID)
		if digitalCover := s.findDigitalCoverURL(ctx, result.ID, pageCID); digitalCover != "" {
			result.CoverURL = digitalCover
		}
	}

	if result.CoverURL != "" {
		scraperutil.ResolveOptimalPoster(result, s.imageClient(s.mediaClient).GetClient())
	}

	screenshots := getStringSliceFromMetadata(jsonldMetadata, "screenshots")
	if len(screenshots) == 0 {
		screenshots = s.extractScreenshots(doc, isNewSite)
	}
	result.ScreenshotURL = s.filterPlaceholderScreenshots(ctx, screenshots)

	if isNewSite {
		result.TrailerURL = cmp.Or(getStringFromMetadata(jsonldMetadata, "trailer_url"), s.extractTrailerURLNewSite(doc))
	} else {
		result.TrailerURL = s.extractTrailerURL(doc, sourceURL)
	}
}

func (s *scraper) extractDescription(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractDescriptionNewSite(doc)
	}
	return scraperutil.CleanString(cmp.Or(doc.Find("div.mg-b20.lh4 p.mg-b20").Text(), doc.Find("div.mg-b20.lh4").Text()))
}

func (s *scraper) extractReleaseDate(doc *goquery.Document) *time.Time {
	if dateStr := dateRegex.FindString(doc.Text()); dateStr != "" {
		return scraperutil.ParseDate(dateStr)
	}
	return nil
}

func (s *scraper) extractRuntime(doc *goquery.Document) int {
	if raw := scraperutil.FirstRegexGroup(doc.Text(), runtimeRegex); raw != "" {
		runtime, _ := strconv.Atoi(raw)
		return runtime
	}
	return 0
}

func extractArticleLink(doc *goquery.Document, key string) string {
	sel := fmt.Sprintf("a[href*='?%s='], a[href*='/article=%s/id=']", key, key)
	var value string
	doc.Find(sel).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		value = scraperutil.CleanString(s.Text())
		return value == ""
	})
	return value
}

func (s *scraper) extractDirector(doc *goquery.Document) string {
	return extractArticleLink(doc, "director")
}

func (s *scraper) extractMaker(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractMakerNewSite(doc)
	}
	return extractArticleLink(doc, "maker")
}

func (s *scraper) extractLabel(doc *goquery.Document) string {
	return extractArticleLink(doc, "label")
}

func (s *scraper) extractSeries(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractSeriesNewSite(doc)
	}
	html, _ := doc.Html()
	return scraperutil.CleanString(scraperutil.FirstRegexGroup(html, seriesRegex))
}

func (s *scraper) extractRating(doc *goquery.Document, isNewSite bool) *models.Rating {
	if isNewSite {
		rating, votes := s.extractRatingNewSite(doc)
		if rating > 0 || votes > 0 {
			return &models.Rating{Score: rating, Votes: votes}
		}
		return nil
	}

	var rating float64
	if scoreSel := doc.Find(".dcd-review__average strong").First(); scoreSel.Length() > 0 {
		rating, _ = strconv.ParseFloat(strings.TrimSpace(scoreSel.Text()), 64)
	} else {
		html, _ := doc.Html()
		if ratingStr := scraperutil.FirstRegexGroup(html, ratingRegex); ratingStr != "" {
			if val, exists := ratingWordMap[ratingStr]; exists {
				rating = val
			} else {
				rating, _ = strconv.ParseFloat(ratingStr, 64)
			}
		}
	}
	rating *= 2

	var votes int
	if votesSel := doc.Find(".dcd-review__evaluates strong").First(); votesSel.Length() > 0 {
		votes, _ = strconv.Atoi(strings.TrimSpace(votesSel.Text()))
	} else {
		html, _ := doc.Html()
		if votesStr := scraperutil.FirstRegexGroup(html, votesRegex); votesStr != "" {
			votes, _ = strconv.Atoi(votesStr)
		}
	}

	if rating > 0 || votes > 0 {
		return &models.Rating{Score: rating, Votes: votes}
	}
	return nil
}

func (s *scraper) extractGenres(doc *goquery.Document) []string {
	genres := make([]string, 0)
	html, _ := doc.Html()
	_, after, ok := strings.Cut(html, "Genre:")
	if !ok {
		_, after, ok = strings.Cut(html, "ジャンル：")
	}
	if !ok {
		return genres
	}
	genreSection, _, _ := strings.Cut(after, "</tr>")
	for _, match := range genreNameRegex.FindAllStringSubmatch(genreSection, -1) {
		if genre := scraperutil.CleanString(match[1]); genre != "" {
			genres = append(genres, genre)
		}
	}
	return genres
}
