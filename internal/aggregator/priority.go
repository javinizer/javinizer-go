package aggregator

import (
	"unicode"
)

func isRegexPattern(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '^' || s[len(s)-1] == '$' {
		return true
	}
	if len(s) >= 2 {
		for i := 0; i < len(s)-1; i++ {
			if s[i+1] == '*' || s[i+1] == '+' || s[i+1] == '?' {
				return true
			}
		}
	}
	meta := []rune{'\\', '[', ']', '(', ')', '|', '{', '}'}
	for _, r := range s {
		for _, m := range meta {
			if r == m {
				return true
			}
		}
	}
	return false
}

func (a *Aggregator) resolvePriorities() {
	a.resolvedPriorities = make(map[string][]string)

	globalPriority := getFieldPriorityFromConfig(a.cfg, "")

	fields := []string{
		"ID", "ContentID", "Title", "OriginalTitle", "Description",
		"Director", "Maker", "Label", "Series", "PosterURL", "CoverURL",
		"TrailerURL", "Runtime", "ReleaseDate", "Rating", "Actress",
		"Genre", "ScreenshotURL",
	}

	for _, field := range fields {
		fieldSnake := toSnakeCase(field)

		fieldPriority := copySlice(globalPriority)

		if a.cfg != nil && a.cfg.Metadata != nil {
			if fp := a.cfg.Metadata.Priority.PerFieldOverride(fieldSnake); len(fp) > 0 {
				fieldPriority = copySlice(fp)
			}
		}

		a.resolvedPriorities[field] = fieldPriority
	}
}

func getFieldPriorityFromConfig(cfg *Config, fieldKey string) []string {
	if cfg == nil {
		return nil
	}

	if cfg.Metadata != nil {
		if fp := cfg.Metadata.Priority.PerFieldOverride(fieldKey); len(fp) > 0 {
			return fp
		}
		if len(cfg.Metadata.Priority.Priority) > 0 {
			return cfg.Metadata.Priority.Priority
		}
	}

	if len(cfg.ScrapersPriority) > 0 {
		return cfg.ScrapersPriority
	}

	return nil
}

func copySlice(src []string) []string {
	if src == nil {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

func toSnakeCase(s string) string {
	var result []byte
	runes := []rune(s)
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				prev := runes[i-1]
				if prev >= 'a' && prev <= 'z' {
					result = append(result, '_')
				} else if prev >= 'A' && prev <= 'Z' && i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z' {
					result = append(result, '_')
				}
			}
			result = append(result, []byte(string(unicode.ToLower(r)))...)
		} else {
			result = append(result, []byte(string(r))...)
		}
	}
	return string(result)
}
