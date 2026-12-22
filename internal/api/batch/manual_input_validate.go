package batch

import (
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

const (
	maxManualInputLen = 4096
)

func sanitizeManualInput(input string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cc, r) {
			return -1
		}
		return r
	}, input)
}

func validateManualURL(input string, registry matcher.URLScraperLister) error {
	u, err := url.Parse(input)
	if err != nil {
		return fmt.Errorf("malformed manual input")
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q: only http and https are allowed", u.Scheme)
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		parsed, perr := matcher.ParseInput(input, registry)
		if perr != nil {
			return perr
		}
		if !parsed.IsURL {
			return fmt.Errorf("no enabled scraper can handle URL %q", scrape.RedactURLQuery(input))
		}
	}
	return nil
}

func validateAndSanitizeManualInputs(
	rawInputs map[string]string,
	files []string,
	registry matcher.URLScraperLister,
	fileMatcher matcher.MatcherInterface,
) (map[string]string, error) {
	if len(rawInputs) > len(files) {
		return nil, fmt.Errorf("manual_inputs count (%d) exceeds files count (%d)", len(rawInputs), len(files))
	}
	if len(rawInputs) == 0 {
		return rawInputs, nil
	}
	fileSet := make(map[string]struct{}, len(files))
	for _, f := range files {
		fileSet[f] = struct{}{}
	}
	result := make(map[string]string, len(rawInputs))
	for path, raw := range rawInputs {
		if _, ok := fileSet[path]; !ok {
			return nil, fmt.Errorf("manual_inputs key %q is not in files", path)
		}
		sanitized := strings.TrimSpace(sanitizeManualInput(raw))
		if utf8.RuneCountInString(sanitized) > maxManualInputLen {
			return nil, fmt.Errorf("manual input for %q exceeds %d characters", path, maxManualInputLen)
		}
		if sanitized == "" {
			continue
		}
		if err := validateManualURL(sanitized, registry); err != nil {
			return nil, err
		}
		result[path] = sanitized
	}
	if err := validateManualInputIDCollisions(result, registry, files, fileMatcher); err != nil {
		return nil, err
	}
	return result, nil
}

func validateManualInputIDCollisions(
	inputs map[string]string,
	registry matcher.URLScraperLister,
	files []string,
	fileMatcher matcher.MatcherInterface,
) error {
	if len(inputs) == 0 {
		return nil
	}

	paths := append([]string(nil), files...)
	sort.Strings(paths)

	originalIDs := make(map[string]string, len(paths))
	effectiveIDs := make(map[string]string, len(paths))
	for _, path := range paths {
		info := models.FileMatchInfo{Name: filepath.Base(path), Extension: filepath.Ext(path)}
		if fileMatcher != nil {
			if match := fileMatcher.MatchFile(info); match != nil && strings.TrimSpace(match.ID) != "" {
				originalIDs[path] = strings.ToLower(strings.TrimSpace(match.ID))
			}
		}

		effectiveIDs[path] = originalIDs[path]
		if raw, overridden := inputs[path]; overridden {
			parsed, err := matcher.ParseInput(raw, registry)
			if err != nil || parsed == nil || strings.TrimSpace(parsed.ID) == "" {
				continue
			}
			effectiveIDs[path] = strings.ToLower(strings.TrimSpace(parsed.ID))
		}
	}

	for i, path := range paths {
		id := effectiveIDs[path]
		if id == "" {
			continue
		}
		_, pathOverridden := inputs[path]
		for _, otherPath := range paths[i+1:] {
			if effectiveIDs[otherPath] != id {
				continue
			}
			_, otherOverridden := inputs[otherPath]
			if !pathOverridden && !otherOverridden {
				continue
			}
			if originalIDs[path] != "" && originalIDs[path] == originalIDs[otherPath] {
				continue
			}
			return fmt.Errorf("manual input ID %q for %q collides with the submitted file %q", id, path, otherPath)
		}
	}
	return nil
}
