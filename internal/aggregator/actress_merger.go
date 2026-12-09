package aggregator

import (
	"github.com/javinizer/javinizer-go/internal/models"
)

// actressSource represents actress data from a single scraper source.
// The Aggregator maps ScraperResult → actressSource at the call boundary,
// decoupling actressMerger from the full scraper result shape.
type actressSource struct {
	Source    string
	Actresses []models.ActressInfo
}

// actressMergeOptions carries the narrow configuration needed for a single
// Merge call. The Aggregator populates these from its *Config and injected
// aliasResolver — actressMerger never accesses *config.Config directly.
type actressMergeOptions struct {
	Priority      []string
	SkipUnknown   bool
	UnknownText   string
	AliasResolver *aliasResolver
}

type actressMerger struct{}

// newActressMerger creates a new actressMerger.
func newActressMerger() *actressMerger {
	return &actressMerger{}
}

// Merge combines actresses from multiple sources according to priority,
// deduplicates by DMMID then by name key, fills empty fields from lower
// priority sources, applies alias resolution, and adds unknown actress
// fallback if configured.
//
// The method has 3 phases:
//  1. Collect + Dedup: iterate sources in priority order, deduplicate actresses
//     by DMMID then by name key, merge empty fields from lower priority sources.
//  2. Resolve: apply alias resolution to each actress if a resolver is provided.
//  3. Fallback: if no actresses were found and fallback mode is enabled, add
//     unknown actress text as a placeholder.
func (m *actressMerger) Merge(sources []actressSource, opts actressMergeOptions) []models.Actress {
	actressByDMMID := make(map[int]*models.Actress)
	actressByName := make(map[string]*models.Actress)
	ordered := make([]*models.Actress, 0)

	// Pre-process unknownText for case-insensitive comparison.
	// The original text is preserved for the fallback actress placeholder.
	unknownTextLower := ""
	if opts.UnknownText != "" {
		unknownTextLower = models.NormalizeActressNameKey(opts.UnknownText)
	}

	hadAnyActressFromScrapers := false

	for priority, src := range sources {
		if len(src.Actresses) == 0 {
			continue
		}

		for _, info := range src.Actresses {
			hadAnyActressFromScrapers = true

			nameKey := resolveCanonicalNameKey(opts.AliasResolver, info.JapaneseName, info.FirstName, info.LastName)

			if opts.SkipUnknown && unknownTextLower != "" && isUnknownActress(info, nameKey, unknownTextLower) {
				continue
			}

			var existing *models.Actress
			var foundInDMMIDMap bool

			if info.DMMID != 0 {
				existing, foundInDMMIDMap = actressByDMMID[info.DMMID]
			}

			if existing == nil && nameKey != "" {
				for _, actress := range ordered {
					if actress.DMMID == 0 {
						continue
					}
					actressNameKey := resolveCanonicalNameKey(opts.AliasResolver, actress.JapaneseName, actress.FirstName, actress.LastName)
					if actressNameKey == nameKey {
						existing = actress
						foundInDMMIDMap = true
						break
					}
				}

				if existing == nil {
					existing = actressByName[nameKey]
				}

				if existing == nil {
					existing = findRomajiMatch(ordered, info)
					if existing != nil {
						// Later credits keyed like this one (e.g. Japanese-only) must find it too.
						actressByName[nameKey] = existing
					}
				}
			}

			// If actress exists, merge fields
			if existing != nil {
				if existing.DMMID <= 0 && info.DMMID != 0 {
					oldDMMID := existing.DMMID
					existing.DMMID = info.DMMID
					// Move from placeholder/non-DMMID entries to real DMMID key.
					if foundInDMMIDMap && oldDMMID != info.DMMID {
						delete(actressByDMMID, oldDMMID)
					}
					if !foundInDMMIDMap && nameKey != "" {
						delete(actressByName, nameKey)
					}
					actressByDMMID[info.DMMID] = existing
				}
				// When two sources disagree on a non-zero DMMID for the same
				// actress (matched by name), the first DMMID wins. Re-indexing the
				// same pointer under the second DMMID here caused Phase 2 to emit
				// the actress twice (duplicate <actor> in NFO / DB rows).
				if existing.FirstName == "" && info.FirstName != "" {
					existing.FirstName = info.FirstName
				}
				if existing.LastName == "" && info.LastName != "" {
					existing.LastName = info.LastName
				}
				if existing.JapaneseName == "" && info.JapaneseName != "" {
					existing.JapaneseName = info.JapaneseName
				}
				if existing.ThumbURL == "" && info.ThumbURL != "" {
					existing.ThumbURL = info.ThumbURL
				}
			} else {
				// New actress - add to appropriate map
				actress := &models.Actress{
					DMMID:        info.DMMID,
					FirstName:    info.FirstName,
					LastName:     info.LastName,
					JapaneseName: info.JapaneseName,
					ThumbURL:     info.ThumbURL,
				}

				actress.SetScrapeEvidence(src.Source, info, priority)

				if info.DMMID != 0 {
					actressByDMMID[info.DMMID] = actress
					ordered = append(ordered, actress)
				} else if nameKey != "" {
					actressByName[nameKey] = actress
					ordered = append(ordered, actress)
				}
				// Skip actresses with no DMMID and no name
			}
		}
	}

	if len(ordered) > 0 {
		actresses := make([]models.Actress, 0, len(ordered))

		for _, actress := range ordered {
			if actress.DMMID == 0 {
				continue
			}
			if opts.AliasResolver != nil {
				opts.AliasResolver.Resolve(actress)
			}
			actresses = append(actresses, *actress)
		}

		for _, actress := range ordered {
			if actress.DMMID != 0 {
				continue
			}
			if opts.AliasResolver != nil {
				opts.AliasResolver.Resolve(actress)
			}
			actresses = append(actresses, *actress)
		}

		return actresses
	}

	// Phase 3: Fallback
	if !hadAnyActressFromScrapers && !opts.SkipUnknown && opts.UnknownText != "" {
		return []models.Actress{
			{
				FirstName:    opts.UnknownText,
				JapaneseName: opts.UnknownText,
			},
		}
	}

	return []models.Actress{}
}

// findRomajiMatch returns the entry crediting the same full romaji name as
// info, in either name order, when at least one of the two has no Japanese
// name. Romaji-only sources (JavLibrary in English) carry no Japanese name, so
// their name key never equals the Japanese-name key of the same actress.
// Both name parts must match: a single name is too weak to merge on.
func findRomajiMatch(ordered []*models.Actress, info models.ActressInfo) *models.Actress {
	key := romajiNameKey(info.FirstName, info.LastName)
	if key == "" {
		return nil
	}
	for _, actress := range ordered {
		if actress.JapaneseName != "" && info.JapaneseName != "" {
			continue
		}
		if key == romajiNameKey(actress.FirstName, actress.LastName) || key == romajiNameKey(actress.LastName, actress.FirstName) {
			return actress
		}
	}
	return nil
}

// romajiNameKey is the normalized "first last" name, or "" unless both parts
// are present.
func romajiNameKey(first, last string) string {
	first, last = models.NormalizeActressNameKey(first), models.NormalizeActressNameKey(last)
	if first == "" || last == "" {
		return ""
	}
	return first + " " + last
}

// Compile-time interface check
