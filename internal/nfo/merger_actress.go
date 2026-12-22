package nfo

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

func mergeActresses(fieldName string, scraped, nfo []models.Actress, strategy MergeStrategy, fm *fieldMerger) []models.Actress {
	scrapedEmpty := len(scraped) == 0
	nfoEmpty := len(nfo) == 0

	if scrapedEmpty && nfoEmpty {
		fm.recordEmpty(fieldName)
		return nil
	}

	if scrapedEmpty {
		fm.recordNFO(fieldName)
		return nfo
	}
	if nfoEmpty {
		fm.recordScraper(fieldName)
		return scraped
	}

	switch strategy {
	case PreferNFO, PreserveExisting, FillMissingOnly:
		merged := mergeActressSlices(scraped, nfo, true)
		fm.recordNFO(fieldName)
		fm.recordConflict()
		return merged
	case MergeArrays:
		merged := mergeActressSlices(scraped, nfo, false)
		fm.recordMerged(fieldName, 0.9)
		return merged
	default:
		fm.recordScraper(fieldName)
		fm.recordConflict()
		return scraped
	}
}

type actressMatch struct {
	actress     models.Actress
	fromScraper bool
	partner     *models.Actress
}

type romanizedActressName struct {
	first, last string
}

type actressLookupIndices struct {
	byJpName        map[string][]int
	byRomanizedName map[romanizedActressName][]int
}

type actressEntry struct {
	actress     models.Actress
	fromScraper bool
	matched     bool
	partnerIdx  int
}

type matchPair struct {
	aIdx int
	bIdx int
}

func buildActressLookupIndices(entries []actressEntry, fromScraper bool) actressLookupIndices {
	idx := actressLookupIndices{
		byJpName:        make(map[string][]int),
		byRomanizedName: make(map[romanizedActressName][]int),
	}
	for i, e := range entries {
		if e.fromScraper != fromScraper {
			continue
		}
		a := e.actress
		if jp := strings.ToLower(strings.TrimSpace(a.JapaneseName)); jp != "" {
			idx.byJpName["jp:"+jp] = append(idx.byJpName["jp:"+jp], i)
		}
		fn := strings.ToLower(strings.TrimSpace(a.FirstName))
		ln := strings.ToLower(strings.TrimSpace(a.LastName))
		if fn != "" || ln != "" {
			key := romanizedActressName{first: fn, last: ln}
			idx.byRomanizedName[key] = append(idx.byRomanizedName[key], i)
		}
	}
	return idx
}

func matchEntriesByDirection(entries []actressEntry, lookup actressLookupIndices, fromScraper bool) []matchPair {
	var pairs []matchPair

	matchFn := func(actress models.Actress) int {
		if jp := strings.ToLower(strings.TrimSpace(actress.JapaneseName)); jp != "" {
			key := "jp:" + jp
			for _, idx := range lookup.byJpName[key] {
				if !entries[idx].matched {
					return idx
				}
			}
		}
		fn := strings.ToLower(strings.TrimSpace(actress.FirstName))
		ln := strings.ToLower(strings.TrimSpace(actress.LastName))
		if fn != "" || ln != "" {
			for _, key := range []romanizedActressName{{first: fn, last: ln}, {first: ln, last: fn}} {
				for _, idx := range lookup.byRomanizedName[key] {
					if !entries[idx].matched {
						return idx
					}
				}
			}
		}
		return -1
	}

	for i := range entries {
		if entries[i].fromScraper != fromScraper || entries[i].matched {
			continue
		}
		matchedIdx := matchFn(entries[i].actress)
		if matchedIdx < 0 {
			continue
		}
		entries[matchedIdx].matched = true
		entries[i].matched = true
		pairs = append(pairs, matchPair{aIdx: i, bIdx: matchedIdx})
	}
	return pairs
}

func deduplicateActresses(scraped, nfo []models.Actress) []actressMatch {
	entries := make([]actressEntry, 0, len(scraped)+len(nfo))

	for _, a := range scraped {
		entries = append(entries, actressEntry{actress: a, fromScraper: true, partnerIdx: -1})
	}
	for _, a := range nfo {
		entries = append(entries, actressEntry{actress: a, fromScraper: false, partnerIdx: -1})
	}

	scrapedIndices := buildActressLookupIndices(entries, true)
	pairs := matchEntriesByDirection(entries, scrapedIndices, false)
	for _, pair := range pairs {
		entries[pair.bIdx].partnerIdx = pair.aIdx
		entries[pair.aIdx].partnerIdx = pair.bIdx
	}

	matches := make([]actressMatch, 0, len(entries))
	for _, e := range entries {
		m := actressMatch{
			actress:     e.actress,
			fromScraper: e.fromScraper,
		}
		if e.partnerIdx >= 0 {
			partner := entries[e.partnerIdx].actress
			m.partner = &partner
		}
		matches = append(matches, m)
	}

	return matches
}

func applyActressMergeStrategy(matches []actressMatch, preferNFO bool) []models.Actress {
	result := make([]models.Actress, 0, len(matches))

	for _, m := range matches {
		if m.partner == nil {
			result = append(result, m.actress)
			continue
		}

		if m.fromScraper {
			merged := m.actress
			nfoActress := *m.partner
			if preferNFO {
				if nfoActress.JapaneseName != "" {
					merged.JapaneseName = nfoActress.JapaneseName
				}
				if nfoActress.FirstName != "" {
					merged.FirstName = nfoActress.FirstName
				}
				if nfoActress.LastName != "" {
					merged.LastName = nfoActress.LastName
				}
			} else {
				if merged.JapaneseName == "" && nfoActress.JapaneseName != "" {
					merged.JapaneseName = nfoActress.JapaneseName
				}
				if merged.FirstName == "" && nfoActress.FirstName != "" {
					merged.FirstName = nfoActress.FirstName
				}
				if merged.LastName == "" && nfoActress.LastName != "" {
					merged.LastName = nfoActress.LastName
				}
			}
			if merged.ThumbURL == "" && nfoActress.ThumbURL != "" {
				merged.ThumbURL = nfoActress.ThumbURL
			}
			result = append(result, merged)
		} else {
			continue
		}
	}

	return result
}

func mergeActressSlices(scraped, nfo []models.Actress, preferNFO bool) []models.Actress {
	matches := deduplicateActresses(scraped, nfo)
	return applyActressMergeStrategy(matches, preferNFO)
}
