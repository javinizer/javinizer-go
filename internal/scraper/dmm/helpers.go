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

var hiraganaRomajiMap = map[string]string{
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

func buildResolveContentIDSearchQueries(id, normalizedContentID string) []string {
	id = strings.ToLower(strings.TrimSpace(id))
	contentID := strings.ToLower(strings.TrimSpace(normalizedContentID))
	return uniqueNonEmptyStrings([]string{
		strings.ReplaceAll(id, "-", ""),
		contentID,
		normalizedContentIDWithoutPadding(contentID),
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
		if beforeR := cid[len(cid)-2]; beforeR >= '0' && beforeR <= '9' {
			return cid[:len(cid)-1]
		}
	}
	return cid
}

func uniqueNonEmptyStrings(values []string) []string {
	return scraperutil.DedupeStrings(values)
}

func extractHrefCID(href string) string {
	if strings.Contains(href, "cid=") {
		return scraperutil.FirstRegexGroup(href, dmmCIDRegex)
	}
	if strings.Contains(href, "video.dmm.co.jp") && strings.Contains(href, "id=") {
		return scraperutil.FirstRegexGroup(href, dmmIDRegex)
	}
	return ""
}

func resolveDMMHref(href string) string {
	if strings.HasPrefix(href, "/") {
		return "https://www.dmm.co.jp" + href
	}
	if strings.HasPrefix(href, "http") {
		return href
	}
	return ""
}

func extractContentIDCandidates(doc *goquery.Document, searchIDs []string) []contentIDCandidate {
	candidates := make([]contentIDCandidate, 0)
	if doc == nil || len(searchIDs) == 0 {
		return candidates
	}
	doc.Find("a").Each(func(_ int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}
		urlCID := extractHrefCID(href)
		if urlCID == "" {
			return
		}
		urlCID = stripRentalSuffix(urlCID)
		cleanURLCID := cleanPrefixRegex.ReplaceAllString(strings.ToLower(strings.ReplaceAll(urlCID, "-", "")), "$1")
		if !matchesWithVariantSuffix(cleanURLCID, searchIDs...) {
			return
		}
		candidates = append(candidates, contentIDCandidate{
			contentID: cleanURLCID,
			url:       resolveDMMHref(href),
			length:    len(cleanURLCID),
		})
	})
	return candidates
}

func hrefPaddingEquivalentCID(href, id string) bool {
	urlCID := extractContentIDFromURL(href)
	return urlCID != "" && remasterid.NormalizeCIDPadding(remasterid.StripRentalSuffix(urlCID)) == remasterid.NormalizeCIDPadding(id)
}

func (s *scraper) extractCandidateURLs(doc *goquery.Document, contentID string) []urlCandidate {
	var candidates []urlCandidate
	contentIDLower := strings.ToLower(contentID)
	baseID := cleanPrefixRegex.ReplaceAllString(contentIDLower, "$1")

	doc.Find("a").Each(func(_ int, sel *goquery.Selection) {
		href, exists := sel.Attr("href")
		if !exists {
			return
		}
		hrefLower := strings.ToLower(href)
		containsID := strings.Contains(hrefLower, contentIDLower) || strings.Contains(hrefLower, baseID) ||
			hrefPaddingEquivalentCID(href, contentIDLower) || hrefPaddingEquivalentCID(href, baseID)
		hrefCID := cleanPrefixRegex.ReplaceAllString(strings.ToLower(extractContentIDFromURL(href)), "$1")
		if !containsID || scraperutil.MovieIDsConflict(hrefCID, baseID) {
			return
		}

		fullURL := resolveDMMHref(href)
		if fullURL == "" {
			return
		}
		if !s.useBrowser && strings.Contains(fullURL, "video.dmm.co.jp") {
			cid := videoAVCID(fullURL)
			if cid == "" || hrefCID != baseID || (contentIDLower != baseID && cid != contentIDLower) {
				return
			}
		}
		if scraperutil.ContainsAny(fullURL, "/rental/-/search/", "/search/", "/list/", "/-/search/", "/-/list/", "/service/-/exchange/") {
			return
		}

		extractedID := extractContentIDFromURL(fullURL)
		if strings.Contains(fullURL, "/rental/") {
			extractedID = stripRentalSuffix(extractedID)
		}
		candidates = append(candidates, urlCandidate{
			url:       fullURL,
			priority:  urlPriority(fullURL),
			contentID: extractedID,
			idLength:  len(extractedID),
		})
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
	if matches := normalizeContentIDRegex.FindStringSubmatch(idNoHyphen); len(matches) > 2 {
		prefix, number, suffix := matches[1], matches[2], ""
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
	if matches := normalizeIDRegex.FindStringSubmatch(idLower); len(matches) > 2 {
		prefix, number, suffix := strings.ToUpper(matches[1]), matches[2], ""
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

func extractContentIDFromURL(rawURL string) string {
	return scraperutil.FirstRegexGroup(rawURL, dmmCIDRegex, dmmIDRegex)
}

func matchesWithVariantSuffix(urlCID string, searchIDs ...string) bool {
	for _, searchID := range searchIDs {
		if urlCID == searchID {
			return true
		}
		if len(urlCID) == len(searchID)+1 && strings.HasPrefix(urlCID, searchID) {
			if c := urlCID[len(searchID)]; c >= 'a' && c <= 'z' {
				return true
			}
		}
	}
	return false
}

func hiraganaToRomaji(hiragana string) string {
	var result strings.Builder
	runes := []rune(hiragana)
	for i := 0; i < len(runes); i++ {
		char := string(runes[i])
		if i+1 < len(runes) {
			next := string(runes[i+1])
			if next == "ゃ" || next == "ゅ" || next == "ょ" {
				if romaji, ok := hiraganaRomajiMap[char]; ok && len(romaji) > 0 {
					result.WriteString(romaji[:len(romaji)-1])
					result.WriteString(hiraganaRomajiMap[next])
					i++
					continue
				}
			}
			if char == "っ" {
				if romaji, ok := hiraganaRomajiMap[next]; ok && len(romaji) > 0 {
					result.WriteByte(romaji[0])
					continue
				}
			}
		}
		if romaji, ok := hiraganaRomajiMap[char]; ok {
			result.WriteString(romaji)
		} else {
			result.WriteString(char)
		}
	}
	return result.String()
}
