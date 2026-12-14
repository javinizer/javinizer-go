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
	"github.com/javinizer/javinizer-go/internal/imageutil"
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
)

func (s *scraper) parseHTML(ctx context.Context, doc *goquery.Document, sourceURL string) (*models.ScraperResult, error) {
	cid := extractContentIDFromURL(sourceURL)
	marker, series, catalogSuffix, _ := classifyRemasterQuery(cid)
	if marker != "" {
		// The ScrapeURL-side analog of Search's pageDisplayIdentityMatchesQuery
		// guard: a 品番 row whose parseable identity belongs to another
		// release — a foreign series, catalog suffix or marker line, a
		// markerless row naming the base release rather than the remaster, or
		// (for H/HD cids, which keep the display number) a same-series row
		// numbering another release — means DMM followed a redirect or served
		// a different product for the cid. The page is rejected outright
		// instead of labeling another release's metadata with the cid-derived
		// identity via fillMarkerIDFromURL.
		if _, conflict := pageDisplayIdentityForCID(doc, cid, series, marker, catalogSuffix); conflict {
			return nil, models.NewScraperNotFoundError("DMM", fmt.Sprintf("DMM page for %s publishes a different release", cid))
		}
	}
	// Direct-URL scrapes take the same marker-aware path as search results: a
	// marker-bearing URL cid (dv00899ai) defers to the page's authoritative
	// 品番 instead of the cid-derived spelling.
	return s.parseHTMLWithOptions(ctx, doc, sourceURL, marker != "")
}

// parseHTMLWithOptions is parseHTML plus marker-path identity control: when
// verbatimContentID is true the server-stated content id (catalog digit
// intact) is persisted instead of the prefix-cleaned form.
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

	// 4-step pipeline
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

// extractIdentifiers populates ContentID and ID from the source URL.
func (s *scraper) extractIdentifiers(result *models.ScraperResult, doc *goquery.Document, sourceURL string, verbatim bool) {
	if cid := extractContentIDFromURL(sourceURL); cid != "" {
		if verbatim {
			cid = remasterid.StripRentalSuffix(cid)
			cid = strings.ToLower(strings.ReplaceAll(cid, "-", ""))
			result.ContentID = cid
			result.ID = normalizeID(cid)
			if marker, series, catalogSuffix, _ := classifyRemasterQuery(cid); marker != "" {
				if marker == "ai" {
					// AI release CIDs do not encode the display number (dv00899ai maps
					// to DV-818AI), so the CID-derived spelling would sort the title
					// under the wrong release; only the page 品番 may publish the identity.
					result.ID = ""
				} else if series == remasterid.T28Series {
					result.ID = t28CidDisplayID(cid)
				} else if strings.HasSuffix(result.ID, "HD") {
					result.ID = result.ID[:len(result.ID)-2] + "H"
				}
				if pageID := pageRemasterDisplayID(doc, cid, series, marker, catalogSuffix); pageID != "" {
					result.ID = pageID
				}
			}
			return
		}
		// Always strip rental 'r' suffix from content IDs regardless of URL path.
		// DMM uses 'r' suffix for rental content IDs across all URL types, not just /rental/ pages.
		cid = stripRentalSuffix(cid)
		if cleaned := cleanPrefixRegex.ReplaceAllString(strings.ToLower(cid), "$1"); cleaned != "" {
			cid = cleaned
		}
		result.ContentID = cid
		result.ID = normalizeID(cid)
	}
}

// extractTextualMetadata populates Title, Description, Director, Maker, Label, Series.
func (s *scraper) extractTextualMetadata(result *models.ScraperResult, doc *goquery.Document, isNewSite bool, jsonldMetadata map[string]any) {
	// Title
	var japaneseTitle string
	if isNewSite {
		if title := getStringFromMetadata(jsonldMetadata, "title"); title != "" {
			japaneseTitle = title
		} else {
			japaneseTitle = scraperutil.CleanString(doc.Find("h1").First().Text())
			if japaneseTitle == "" {
				ogTitle, _ := doc.Find(`meta[property="og:title"]`).Attr("content")
				japaneseTitle = scraperutil.CleanString(ogTitle)
			}
		}
	} else {
		japaneseTitle = scraperutil.CleanString(doc.Find("h1#title.item").Text())
	}
	result.Title = japaneseTitle
	result.OriginalTitle = japaneseTitle

	// Description
	if isNewSite {
		if desc := getStringFromMetadata(jsonldMetadata, "description"); desc != "" {
			result.Description = desc
		} else {
			result.Description = s.extractDescription(doc, isNewSite)
		}
	} else {
		result.Description = s.extractDescription(doc, isNewSite)
	}

	// Director
	result.Director = s.extractDirector(doc)

	// Maker
	if isNewSite {
		if maker := getStringFromMetadata(jsonldMetadata, "maker"); maker != "" {
			result.Maker = maker
		} else {
			result.Maker = s.extractMaker(doc, isNewSite)
		}
	} else {
		result.Maker = s.extractMaker(doc, isNewSite)
	}

	// Label
	result.Label = s.extractLabel(doc)

	// Series
	result.Series = s.extractSeries(doc, isNewSite)
}

// extractStructuredData populates ReleaseDate, Runtime, Rating, Genres, Actresses.
func (s *scraper) extractStructuredData(ctx context.Context, result *models.ScraperResult, doc *goquery.Document, sourceURL string, isNewSite bool, jsonldMetadata map[string]any) {
	// ReleaseDate
	if isNewSite {
		if date := getTimeFromMetadata(jsonldMetadata, "release_date"); date != nil {
			result.ReleaseDate = date
		} else if date := s.extractReleaseDate(doc); date != nil {
			result.ReleaseDate = date
		}
	} else {
		if date := s.extractReleaseDate(doc); date != nil {
			result.ReleaseDate = date
		}
	}

	// Runtime
	result.Runtime = s.extractRuntime(doc)

	// Rating
	if isNewSite {
		ratingValue := getFloat64FromMetadata(jsonldMetadata, "rating_value")
		ratingCount := getIntFromMetadata(jsonldMetadata, "rating_count")
		if ratingValue > 0 || ratingCount > 0 {
			result.Rating = &models.Rating{
				Score: ratingValue,
				Votes: ratingCount,
			}
		} else {
			result.Rating = s.extractRating(doc, isNewSite)
		}
	} else {
		result.Rating = s.extractRating(doc, isNewSite)
	}

	// Genres
	if isNewSite {
		if genres := getStringSliceFromMetadata(jsonldMetadata, "genres"); len(genres) > 0 {
			result.Genres = genres
		} else {
			result.Genres = s.extractGenres(doc)
		}
	} else {
		result.Genres = s.extractGenres(doc)
	}

	// Actresses
	isMonthlyPage := !isNewSite && strings.Contains(sourceURL, "/monthly/")

	if s.scrapeActress && !isMonthlyPage {
		if isNewSite {
			result.Actresses = s.extractActressesFromStreamingPage(ctx, doc)
			logging.Debugf("DMM: Extracted %d actresses from streaming page", len(result.Actresses))
		} else {
			result.Actresses = s.extractActresses(ctx, doc)
			logging.Debugf("DMM: Extracted %d actresses", len(result.Actresses))
		}
	} else if isMonthlyPage {
		logging.Debug("DMM: Skipping actress extraction (monthly page - no actress data)")
	} else {
		logging.Debug("DMM: Skipping actress extraction (scrape_actress=false)")
	}
}

// extractMediaFields populates CoverURL, PosterURL, ScreenshotURL, TrailerURL.
func (s *scraper) extractMediaFields(ctx context.Context, result *models.ScraperResult, doc *goquery.Document, sourceURL string, isNewSite bool, jsonldMetadata map[string]any) {
	// CoverURL
	if isNewSite {
		if coverURL := getStringFromMetadata(jsonldMetadata, "cover_url"); coverURL != "" {
			result.CoverURL = coverURL
		} else {
			result.CoverURL = s.extractCoverURL(doc, isNewSite, result.ContentID)
		}
	} else {
		result.CoverURL = s.extractCoverURL(doc, isNewSite, result.ContentID)
	}

	// www search only lists the DVD release of dual-release titles, whose
	// package images are much smaller than the digital ones.
	if !isNewSite && strings.Contains(result.CoverURL, "/mono/movie/") {
		// The page's own cid keeps the channel prefix that ContentID may have
		// lost to prefix cleaning (1star00835 -> star00835).
		pageCID := result.ContentID
		if m := dmmCIDRegex.FindStringSubmatch(sourceURL); len(m) > 1 {
			pageCID = m[1]
		}
		if digitalCover := s.findDigitalCoverURL(ctx, result.ID, pageCID); digitalCover != "" {
			result.CoverURL = digitalCover
		}
	}

	// PosterURL
	if result.CoverURL != "" {
		// The poster probe fetches artwork, so it follows download_proxy.
		posterURL, shouldCrop := imageutil.GetOptimalPosterURL(result.CoverURL, s.imageClient(s.mediaClient).GetClient())
		result.ShouldCropPoster = shouldCrop
		if shouldCrop {
			result.PosterURL = result.CoverURL
		} else {
			result.PosterURL = posterURL
		}
	}

	// Screenshots
	var screenshots []string
	if isNewSite {
		if ss := getStringSliceFromMetadata(jsonldMetadata, "screenshots"); len(ss) > 0 {
			screenshots = ss
		} else {
			screenshots = s.extractScreenshots(doc, isNewSite)
		}
	} else {
		screenshots = s.extractScreenshots(doc, isNewSite)
	}
	result.ScreenshotURL = s.filterPlaceholderScreenshots(ctx, screenshots)

	// TrailerURL
	if isNewSite {
		if trailerURL := getStringFromMetadata(jsonldMetadata, "trailer_url"); trailerURL != "" {
			result.TrailerURL = trailerURL
		} else {
			result.TrailerURL = s.extractTrailerURLNewSite(doc)
		}
	} else {
		result.TrailerURL = s.extractTrailerURL(doc, sourceURL)
	}
}

func (s *scraper) extractDescription(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractDescriptionNewSite(doc)
	}

	desc := doc.Find("div.mg-b20.lh4 p.mg-b20").Text()
	if desc == "" {
		desc = doc.Find("div.mg-b20.lh4").Text()
	}
	return scraperutil.CleanString(desc)
}

func (s *scraper) extractReleaseDate(doc *goquery.Document) *time.Time {
	dateStr := dateRegex.FindString(doc.Text())

	if dateStr != "" {
		t, err := time.Parse("2006/01/02", dateStr)
		if err == nil {
			return &t
		}
	}
	return nil
}

func (s *scraper) extractRuntime(doc *goquery.Document) int {
	matches := runtimeRegex.FindStringSubmatch(doc.Text())

	if len(matches) > 1 {
		runtime, _ := strconv.Atoi(matches[1])
		return runtime
	}
	return 0
}

func (s *scraper) extractDirector(doc *goquery.Document) string {
	var director string
	doc.Find("a[href*='?director='], a[href*='/article=director/id=']").Each(func(i int, sel *goquery.Selection) {
		if director == "" {
			director = scraperutil.CleanString(sel.Text())
		}
	})
	return director
}

func (s *scraper) extractMaker(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractMakerNewSite(doc)
	}

	var maker string
	doc.Find("a[href*='?maker='], a[href*='/article=maker/id=']").Each(func(i int, sel *goquery.Selection) {
		if maker == "" {
			maker = scraperutil.CleanString(sel.Text())
		}
	})
	return maker
}

func (s *scraper) extractLabel(doc *goquery.Document) string {
	var label string
	doc.Find("a[href*='?label='], a[href*='/article=label/id=']").Each(func(i int, sel *goquery.Selection) {
		if label == "" {
			label = scraperutil.CleanString(sel.Text())
		}
	})
	return label
}

func (s *scraper) extractSeries(doc *goquery.Document, isNewSite bool) string {
	if isNewSite {
		return s.extractSeriesNewSite(doc)
	}

	html, _ := doc.Html()
	matches := seriesRegex.FindStringSubmatch(html)

	if len(matches) > 1 {
		return scraperutil.CleanString(matches[1])
	}
	return ""
}

func (s *scraper) extractRating(doc *goquery.Document, isNewSite bool) *models.Rating {
	if isNewSite {
		rating, votes := s.extractRatingNewSite(doc)
		if rating > 0 || votes > 0 {
			return &models.Rating{
				Score: rating,
				Votes: votes,
			}
		}
		return nil
	}

	var rating float64
	if scoreSel := doc.Find(".dcd-review__average strong").First(); scoreSel.Length() > 0 {
		rating, _ = strconv.ParseFloat(strings.TrimSpace(scoreSel.Text()), 64)
	} else {
		html, _ := doc.Html()
		if matches := ratingRegex.FindStringSubmatch(html); len(matches) > 1 {
			ratingStr := matches[1]
			ratingMap := map[string]float64{
				"One":   1.0,
				"Two":   2.0,
				"Three": 3.0,
				"Four":  4.0,
				"Five":  5.0,
			}
			if val, exists := ratingMap[ratingStr]; exists {
				rating = val
			} else {
				rating, _ = strconv.ParseFloat(ratingStr, 64)
			}
		}
	}
	rating = rating * 2

	var votes int
	if votesSel := doc.Find(".dcd-review__evaluates strong").First(); votesSel.Length() > 0 {
		votes, _ = strconv.Atoi(strings.TrimSpace(votesSel.Text()))
	} else {
		html, _ := doc.Html()
		if votesMatches := votesRegex.FindStringSubmatch(html); len(votesMatches) > 1 {
			votes, _ = strconv.Atoi(votesMatches[1])
		}
	}

	if rating > 0 || votes > 0 {
		return &models.Rating{
			Score: rating,
			Votes: votes,
		}
	}
	return nil
}

func (s *scraper) extractGenres(doc *goquery.Document) []string {
	genres := make([]string, 0)
	html, _ := doc.Html()

	if strings.Contains(html, "Genre:") || strings.Contains(html, "ジャンル：") {
		genreSection := ""
		parts := strings.Split(html, "Genre:")
		if len(parts) < 2 {
			parts = strings.Split(html, "ジャンル：")
		}

		if len(parts) >= 2 {
			endParts := strings.Split(parts[1], "</tr>")
			if len(endParts) > 0 {
				genreSection = endParts[0]
			}
		}

		matches := genreNameRegex.FindAllStringSubmatch(genreSection, -1)

		for _, match := range matches {
			if len(match) > 1 {
				genre := scraperutil.CleanString(match[1])
				if genre != "" {
					genres = append(genres, genre)
				}
			}
		}
	}

	return genres
}
