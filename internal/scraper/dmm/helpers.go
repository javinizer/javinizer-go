package dmm

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type contentIDCandidate struct {
	contentID string
	url       string
	length    int
}

type urlCandidate struct {
	url       string
	priority  int
	contentID string
	idLength  int
}

func buildResolveContentIDSearchQueries(id string, normalizedContentID string) []string {
	id = strings.ToLower(strings.TrimSpace(id))
	searchID := strings.ReplaceAll(id, "-", "")
	contentID := strings.ToLower(strings.TrimSpace(normalizedContentID))
	cleanContentID := normalizedContentIDWithoutPadding(contentID)

	return uniqueNonEmptyStrings([]string{
		searchID,
		contentID,
		cleanContentID,
		id,
	})
}

func normalizedContentIDWithoutPadding(contentID string) string {
	contentID = strings.ToLower(strings.TrimSpace(contentID))
	if contentID == "" {
		return ""
	}
	return contentIDUnpadRegex.ReplaceAllString(contentID, "$1$2")
}

func stripRentalSuffix(cid string) string {
	if len(cid) >= 2 && strings.HasSuffix(strings.ToLower(cid), "r") {
		beforeR := cid[len(cid)-2]
		if beforeR >= '0' && beforeR <= '9' {
			return cid[:len(cid)-1]
		}
	}
	return cid
}

func uniqueNonEmptyStrings(values []string) []string {
	uniqueValues := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))

	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		uniqueValues = append(uniqueValues, value)
	}

	return uniqueValues
}

func extractContentIDCandidates(doc *goquery.Document, searchIDs []string) []contentIDCandidate {
	candidates := make([]contentIDCandidate, 0)
	if doc == nil || len(searchIDs) == 0 {
		return candidates
	}

	doc.Find("a").Each(func(i int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}

		var urlCID string

		if strings.Contains(href, "cid=") {
			matches := dmmCIDRegex.FindStringSubmatch(href)
			if len(matches) > 1 {
				urlCID = matches[1]
			}
		} else if strings.Contains(href, "video.dmm.co.jp") && strings.Contains(href, "id=") {
			matches := dmmIDRegex.FindStringSubmatch(href)
			if len(matches) > 1 {
				urlCID = matches[1]
			}
		}

		if urlCID == "" {
			return
		}

		urlCID = stripRentalSuffix(urlCID)

		normalizedHrefCID := strings.ToLower(strings.ReplaceAll(urlCID, "-", ""))
		cleanURLCID := cleanPrefixRegex.ReplaceAllString(normalizedHrefCID, "$1")
		if !matchesWithVariantSuffix(cleanURLCID, searchIDs...) {
			return
		}

		fullURL := ""
		if strings.HasPrefix(href, "/") {
			fullURL = "https://www.dmm.co.jp" + href
		} else if strings.HasPrefix(href, "http") {
			fullURL = href
		}

		candidates = append(candidates, contentIDCandidate{
			contentID: cleanURLCID,
			url:       fullURL,
			length:    len(cleanURLCID),
		})
		logging.Debugf("DMM: ✓ Found candidate %s (canonical: %s, length: %d), URL: %s", urlCID, cleanURLCID, len(cleanURLCID), fullURL)
	})

	return candidates
}

func hrefPaddingEquivalentCID(href, id string) bool {
	urlCID := extractContentIDFromURL(href)
	if urlCID == "" {
		return false
	}
	return remasterid.NormalizeCIDPadding(remasterid.StripRentalSuffix(urlCID)) == remasterid.NormalizeCIDPadding(id)
}

func (s *scraper) extractCandidateURLs(doc *goquery.Document, contentID string) []urlCandidate {
	var candidates []urlCandidate

	excludePatterns := []string{
		"/rental/-/search/",
		"/search/",
		"/list/",
		"/-/search/",
		"/-/list/",
		"/service/-/exchange/",
	}

	contentIDLower := strings.ToLower(contentID)
	baseID := cleanPrefixRegex.ReplaceAllString(contentIDLower, "$1")

	logging.Debugf("DMM: extractCandidateURLs looking for contentID=%s, baseID=%s", contentIDLower, baseID)
	logging.Debugf("DMM: Browser mode enabled=%v, excludePatterns=%v", s.useBrowser, excludePatterns)

	doc.Find("a").Each(func(i int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}

		hrefLower := strings.ToLower(href)
		logging.Debugf("DMM: Checking link href=%s, contains contentID=%v, contains baseID=%v",
			hrefLower, strings.Contains(hrefLower, contentIDLower), strings.Contains(hrefLower, baseID))
		containsID := strings.Contains(hrefLower, contentIDLower) || strings.Contains(hrefLower, baseID)
		if !containsID {
			containsID = hrefPaddingEquivalentCID(href, contentIDLower) || hrefPaddingEquivalentCID(href, baseID)
		}
		hrefCID := cleanPrefixRegex.ReplaceAllString(strings.ToLower(extractContentIDFromURL(href)), "$1")
		if !containsID || scraperutil.MovieIDsConflict(hrefCID, baseID) {
			return
		}

		var fullURL string
		if strings.HasPrefix(href, "/") {
			fullURL = "https://www.dmm.co.jp" + href
		} else if strings.HasPrefix(href, "http") {
			fullURL = href
		} else {
			return
		}

		if !s.useBrowser && strings.Contains(fullURL, "video.dmm.co.jp") {
			cid := videoAVCID(fullURL)
			if cid == "" || hrefCID != baseID || (contentIDLower != baseID && cid != contentIDLower) {
				return
			}
		}

		excluded := false
		for _, pattern := range excludePatterns {
			if strings.Contains(fullURL, pattern) {
				logging.Debugf("DMM: URL excluded by pattern '%s': %s", pattern, fullURL)
				excluded = true
				break
			}
		}
		if excluded {
			return
		}

		priority := urlPriority(fullURL)

		extractedID := extractContentIDFromURL(fullURL)
		if strings.Contains(fullURL, "/rental/") {
			extractedID = stripRentalSuffix(extractedID)
		}
		idLen := len(extractedID)

		candidates = append(candidates, urlCandidate{
			url:       fullURL,
			priority:  priority,
			contentID: extractedID,
			idLength:  idLen,
		})
		logging.Debugf("DMM: Found candidate URL (priority %d, ID: %s, len: %d): %s", priority, extractedID, idLen, fullURL)
	})

	logging.Debugf("DMM: Found %d candidate URLs total", len(candidates))
	return candidates
}

func normalizeContentID(id string) string {
	idLower := strings.ToLower(id)

	hadHyphen := strings.Contains(idLower, "-")

	idNoHyphen := strings.ReplaceAll(idLower, "-", "")

	if cleaned := cleanPrefixRegex.ReplaceAllString(idNoHyphen, "$1"); cleaned != "" {
		idNoHyphen = cleaned
	}

	matches := normalizeContentIDRegex.FindStringSubmatch(idNoHyphen)

	if len(matches) > 2 {
		prefix := matches[1]
		number := matches[2]
		suffix := ""
		if len(matches) > 3 {
			suffix = matches[3]
		}

		if !hadHyphen && len(prefix) >= 4 && len(prefix) <= 6 && len(number) >= 3 && len(number) <= 4 {
			return prefix + number + suffix
		}

		if len(number) < 5 {
			number = strings.Repeat("0", 5-len(number)) + number
		}
		return prefix + number + suffix
	}

	return idNoHyphen
}

func normalizeID(contentID string) string {
	idLower := strings.ToLower(contentID)

	if cleaned := cleanPrefixRegex.ReplaceAllString(idLower, "$1"); cleaned != "" {
		idLower = cleaned
	}

	matches := normalizeIDRegex.FindStringSubmatch(idLower)

	if len(matches) > 2 {
		prefix := strings.ToUpper(matches[1])
		number := matches[2]
		suffix := ""
		if len(matches) > 3 {
			suffix = strings.ToUpper(matches[3])
		}

		trimmed := strings.TrimLeft(number, "0")
		if trimmed == "" {
			trimmed = "0"
		}
		if len(trimmed) < 3 {
			number = strings.Repeat("0", 3-len(trimmed)) + trimmed
		} else {
			number = trimmed
		}

		return prefix + "-" + number + suffix
	}

	return strings.ToUpper(contentID)
}

func extractContentIDFromURL(url string) string {
	matches := dmmCIDRegex.FindStringSubmatch(url)
	if len(matches) > 1 {
		return matches[1]
	}

	matches = dmmIDRegex.FindStringSubmatch(url)
	if len(matches) > 1 {
		return matches[1]
	}

	return ""
}

func matchesWithVariantSuffix(urlCID string, searchIDs ...string) bool {
	for _, searchID := range searchIDs {
		if urlCID == searchID {
			return true
		}

		if len(urlCID) == len(searchID)+1 && strings.HasPrefix(urlCID, searchID) {
			suffix := urlCID[len(searchID):]
			if len(suffix) == 1 && suffix[0] >= 'a' && suffix[0] <= 'z' {
				return true
			}
		}
	}
	return false
}

func hiraganaToRomaji(hiragana string) string {
	mapping := map[string]string{
		"あ": "a", "い": "i", "う": "u", "え": "e", "お": "o",
		"か": "ka", "き": "ki", "く": "ku", "け": "ke", "こ": "ko",
		"が": "ga", "ぎ": "gi", "ぐ": "gu", "げ": "ge", "ご": "go",
		"さ": "sa", "し": "si", "す": "su", "せ": "se", "そ": "so",
		"ざ": "za", "じ": "zi", "ず": "zu", "ぜ": "ze", "ぞ": "zo",
		"た": "ta", "ち": "ti", "つ": "tu", "て": "te", "と": "to",
		"だ": "da", "ぢ": "di", "づ": "du", "で": "de", "ど": "do",
		"な": "na", "に": "ni", "ぬ": "nu", "ね": "ne", "の": "no",
		"は": "ha", "ひ": "hi", "ふ": "hu", "へ": "he", "ほ": "ho",
		"ば": "ba", "び": "bi", "ぶ": "bu", "べ": "be", "ぼ": "bo",
		"ぱ": "pa", "ぴ": "pi", "ぷ": "pu", "ぺ": "pe", "ぽ": "po",
		"ま": "ma", "み": "mi", "む": "mu", "め": "me", "も": "mo",
		"や": "ya", "ゆ": "yu", "よ": "yo",
		"ら": "ra", "り": "ri", "る": "ru", "れ": "re", "ろ": "ro",
		"わ": "wa", "を": "wo", "ん": "n",
		"ゃ": "ya", "ゅ": "yu", "ょ": "yo",
		"ぁ": "a", "ぃ": "i", "ぅ": "u", "ぇ": "e", "ぉ": "o",
		"っ": "",
	}

	result := ""
	runes := []rune(hiragana)

	for i := 0; i < len(runes); i++ {
		char := string(runes[i])

		if i+1 < len(runes) {
			next := string(runes[i+1])
			if next == "ゃ" || next == "ゅ" || next == "ょ" {
				if romaji, ok := mapping[char]; ok {
					if len(romaji) > 0 {
						consonant := romaji[:len(romaji)-1]
						result += consonant + mapping[next]
						i++
						continue
					}
				}
			}

			if char == "っ" && i+1 < len(runes) {
				nextChar := string(runes[i+1])
				if romaji, ok := mapping[nextChar]; ok && len(romaji) > 0 {
					result += string(romaji[0])
					continue
				}
			}
		}

		if romaji, ok := mapping[char]; ok {
			result += romaji
		} else {
			result += char
		}
	}

	return result
}
