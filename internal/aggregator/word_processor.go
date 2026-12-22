package aggregator

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/models"
)

type wordReplacementEntry struct {
	orig       string
	repl       string
	wildcardRe *regexp.Regexp
}

const censorGlyphClass = "*＊○◯〇●×✕✖"

const wildcardSentinels = "?？"

func compileWildcardPattern(pattern string) *regexp.Regexp {
	if pattern == "" {
		return nil
	}
	var b strings.Builder
	for i := 0; i < len(pattern); {
		r, size := utf8.DecodeRuneInString(pattern[i:])
		i += size
		if strings.ContainsRune(wildcardSentinels, r) {
			for i < len(pattern) {
				nr, ns := utf8.DecodeRuneInString(pattern[i:])
				if !strings.ContainsRune(wildcardSentinels, nr) {
					break
				}
				i += ns
			}
			b.WriteString("[" + regexp.QuoteMeta(censorGlyphClass) + "]+")
			continue
		}
		b.WriteString(regexp.QuoteMeta(string(r)))
	}
	return regexp.MustCompile(b.String())
}

func buildWordReplacementSorted(entries []wordReplacementEntry) []wordReplacementEntry {
	sorted := make([]wordReplacementEntry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i].orig) != len(sorted[j].orig) {
			return len(sorted[i].orig) > len(sorted[j].orig)
		}
		return sorted[i].orig < sorted[j].orig
	})
	return sorted
}

type wordProcessor struct {
	cfg    *MetadataConfig
	repo   wordLookup
	cache  map[string]string
	sorted []wordReplacementEntry
	mu     sync.RWMutex
}

// NewWordProcessor creates a WordProcessor from config and an optional repository.
func NewWordProcessor(cfg *MetadataConfig, repo wordLookup) *wordProcessor {
	if cfg == nil {
		return nil
	}
	wp := &wordProcessor{
		cfg:   cfg,
		repo:  repo,
		cache: make(map[string]string),
	}
	if cfg.WordReplacement.Enabled && repo != nil {
		wp.loadCache(context.Background())
	}
	return wp
}

func (wp *wordProcessor) Apply(text string) string {
	if wp == nil || wp.cfg == nil || !wp.cfg.WordReplacement.Enabled {
		return text
	}

	if text == "" {
		return text
	}

	wp.mu.RLock()
	sorted := wp.sorted
	wp.mu.RUnlock()

	if len(sorted) == 0 {
		return text
	}

	result := text
	for _, p := range sorted {
		switch {
		case p.wildcardRe != nil:
			result = replaceWildcardBounded(result, p.wildcardRe, p.repl)
		case strings.ContainsRune(p.orig, '*'):
			result = replaceTokenBounded(result, p.orig, p.repl)
		case strings.Contains(result, p.orig):
			result = strings.ReplaceAll(result, p.orig, p.repl)
		}
	}

	return result
}

func replaceBounded(text, repl string, findNext func(string) (int, int, bool)) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for {
		lo, hi, ok := findNext(text[i:])
		if !ok {
			b.WriteString(text[i:])
			break
		}
		start, end := i+lo, i+hi
		if (start > 0 && !isCensorBoundary(boundaryRuneBefore(text, start))) ||
			(end < len(text) && !isCensorBoundary(boundaryRuneAfter(text, end))) {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		b.WriteString(text[i:start])
		b.WriteString(repl)
		i = end
	}
	return b.String()
}

func replaceWildcardBounded(text string, re *regexp.Regexp, repl string) string {
	if !re.MatchString(text) {
		return text
	}
	return replaceBounded(text, repl, func(s string) (int, int, bool) {
		loc := re.FindStringIndex(s)
		if loc == nil {
			return 0, 0, false
		}
		return loc[0], loc[1], true
	})
}

func replaceTokenBounded(text, orig, repl string) string {
	if orig == "" || !strings.Contains(text, orig) {
		return text
	}
	return replaceBounded(text, repl, func(s string) (int, int, bool) {
		idx := strings.Index(s, orig)
		if idx < 0 {
			return 0, 0, false
		}
		return idx, idx + len(orig), true
	})
}

func isCensorBoundary(r rune) bool {
	return r != '*' && !unicode.In(r, unicode.Latin)
}

func boundaryRuneBefore(text string, start int) rune {
	if start <= 0 || start > len(text) {
		return -1
	}
	r, _ := utf8.DecodeLastRuneInString(text[:start])
	return r
}

func boundaryRuneAfter(text string, end int) rune {
	if end < 0 || end >= len(text) {
		return -1
	}
	r, _ := utf8.DecodeRuneInString(text[end:])
	return r
}

func (wp *wordProcessor) applyFields(fields ...*string) {
	for _, f := range fields {
		*f = wp.Apply(*f)
	}
}

func (wp *wordProcessor) applyToMovie(movie *models.Movie) {
	if wp == nil || wp.cfg == nil || !wp.cfg.WordReplacement.Enabled {
		return
	}

	wp.applyFields(&movie.Title, &movie.OriginalTitle, &movie.Description, &movie.Director, &movie.Maker, &movie.Label, &movie.Series)

	for i := range movie.Translations {
		t := &movie.Translations[i]
		wp.applyFields(&t.Title, &t.OriginalTitle, &t.Description, &t.Director, &t.Maker, &t.Label, &t.Series)
	}
}

func (wp *wordProcessor) Reload(ctx context.Context) {
	if wp == nil {
		return
	}
	wp.loadCache(ctx)
}

func (wp *wordProcessor) loadCache(ctx context.Context) {
	if wp.repo == nil {
		return
	}

	rows, err := wp.repo.GetReplacementEntries(ctx)
	if err == nil {
		cache := make(map[string]string, len(rows))
		entries := make([]wordReplacementEntry, 0, len(rows))
		for _, row := range rows {
			if row.Original == "" {
				continue
			}
			cache[row.Original] = row.Replacement
			entry := wordReplacementEntry{orig: row.Original, repl: row.Replacement}
			if row.MatchMode == models.MatchModeWildcard {
				entry.wildcardRe = compileWildcardPattern(row.Original)
			}
			entries = append(entries, entry)
		}
		wp.mu.Lock()
		wp.cache = cache
		wp.sorted = buildWordReplacementSorted(entries)
		wp.mu.Unlock()
	}
}
