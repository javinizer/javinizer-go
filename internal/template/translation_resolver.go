package template

import (
	"strconv"
	"strings"
)

type translationResolver struct {
	defaultLanguage   string
	fallbackLanguages []string
}

func newTranslationResolver(opts engineOptions) *translationResolver {
	return &translationResolver{
		defaultLanguage:   opts.DefaultLanguage,
		fallbackLanguages: opts.FallbackLanguages,
	}
}

func (r *translationResolver) parseModifier(tagName, modifier string) parsedModifier {
	if modifier == "" {
		return parsedModifier{}
	}

	normalized := normalizeLanguageCode(modifier)
	if normalized != "" {
		return parsedModifier{
			isLanguage:   true,
			languageSpec: normalized,
		}
	}

	if strings.Contains(modifier, "|") {
		parts := strings.Split(modifier, "|")
		valid := true
		for _, part := range parts {
			if normalizeLanguageCode(part) == "" {
				valid = false
				break
			}
		}
		if valid {
			return parsedModifier{
				isLanguage:   true,
				languageSpec: modifier,
			}
		}
	}

	if tagName == "TITLE" && r.isNumericModifier(modifier) {
		return parsedModifier{
			truncationModifier: modifier,
		}
	}

	if r.isTranslatableTag(tagName) && r.looksLikeLanguageSpec(modifier) {
		return parsedModifier{rejectedLanguage: true}
	}

	return parsedModifier{
		truncationModifier: modifier,
	}
}

func (r *translationResolver) isNumericModifier(modifier string) bool {
	if modifier == "" {
		return false
	}
	n, err := strconv.Atoi(modifier)
	return err == nil && n > 0
}

func (r *translationResolver) looksLikeLanguageSpec(modifier string) bool {
	if modifier == "" {
		return false
	}

	if strings.Contains(modifier, "|") {
		return true
	}

	trimmed := strings.TrimSpace(modifier)
	if idx := strings.IndexAny(trimmed, "-_"); idx > 0 {
		prefix := trimmed[:idx]
		if len(prefix) >= 2 && len(prefix) <= 3 {
			for _, r := range strings.ToLower(prefix) {
				if r < 'a' || r > 'z' {
					return false
				}
			}
			return true
		}
		return false
	}

	lower := strings.ToLower(trimmed)
	if len(lower) >= 2 && len(lower) <= 3 {
		for _, r := range lower {
			if r < 'a' || r > 'z' {
				return false
			}
		}
		return true
	}

	return false
}

func (r *translationResolver) isTranslatableTag(tagName string) bool {
	switch tagName {
	case "TITLE", "ORIGINALTITLE", "DIRECTOR", "MAKER", "STUDIO", "LABEL", "SERIES", "SET", "DESCRIPTION":
		return true
	default:
		return false
	}
}

func (r *translationResolver) languageCandidates(explicitLang string, ctx *Context) []string {
	var candidates []string
	seen := map[string]struct{}{}

	addCandidate := func(lang string) {
		lang = normalizeLanguageCode(lang)
		if lang == "" {
			return
		}
		if _, exists := seen[lang]; exists {
			return
		}
		seen[lang] = struct{}{}
		candidates = append(candidates, lang)
	}

	if explicitLang != "" {
		for _, lang := range strings.Split(explicitLang, "|") {
			addCandidate(lang)
		}
	}

	if ctx.DefaultLanguage != "" {
		addCandidate(ctx.DefaultLanguage)
	}

	if r.defaultLanguage != "" {
		addCandidate(r.defaultLanguage)
	}

	for _, lang := range r.fallbackLanguages {
		addCandidate(lang)
	}

	return candidates
}

func (r *translationResolver) resolveTranslatedTag(tagName, explicitLang string, ctx *Context) string {
	candidates := r.languageCandidates(explicitLang, ctx)

	for _, lang := range candidates {
		value := r.translationFieldValue(tagName, lang, ctx)
		if value != "" {
			return value
		}
	}

	return r.resolveBaseTag(tagName, ctx)
}

func (r *translationResolver) resolveBaseTag(tagName string, ctx *Context) string {
	switch tagName {
	case "TITLE":
		return ctx.Title
	case "ORIGINALTITLE":
		return ctx.OriginalTitle
	case "DIRECTOR":
		return ctx.Director
	case "MAKER", "STUDIO":
		return ctx.Maker
	case "LABEL":
		return ctx.Label
	case "SERIES", "SET":
		return ctx.Series
	case "DESCRIPTION":
		return ctx.Description
	default:
		return ""
	}
}

func (r *translationResolver) translationFieldValue(tagName, lang string, ctx *Context) string {
	if ctx.Translations == nil {
		return ""
	}

	translation, ok := ctx.Translations[lang]
	if !ok {
		return ""
	}

	switch tagName {
	case "TITLE":
		return translation.Title
	case "ORIGINALTITLE":
		return translation.OriginalTitle
	case "DIRECTOR":
		return translation.Director
	case "MAKER", "STUDIO":
		return translation.Maker
	case "LABEL":
		return translation.Label
	case "SERIES", "SET":
		return translation.Series
	case "DESCRIPTION":
		return translation.Description
	default:
		return ""
	}
}

func normalizeLanguageList(langs []string) []string {
	if len(langs) == 0 {
		return nil
	}

	out := make([]string, 0, len(langs))
	seen := map[string]struct{}{}
	for _, lang := range langs {
		norm := normalizeLanguageCode(lang)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}
