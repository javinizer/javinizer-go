package template

import (
	"strconv"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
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

func isASCIILangTag(s string) bool {
	if len(s) < 2 || len(s) > 3 {
		return false
	}
	for _, r := range strings.ToLower(s) {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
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
		return isASCIILangTag(trimmed[:idx])
	}
	return isASCIILangTag(trimmed)
}

type translatableFieldAccessor struct {
	fromCtx         func(*Context) string
	fromTranslation func(*models.MovieTranslation) string
}

var translatableTagAccessors = map[string]translatableFieldAccessor{
	"TITLE":         {func(c *Context) string { return c.Title }, func(t *models.MovieTranslation) string { return t.Title }},
	"ORIGINALTITLE": {func(c *Context) string { return c.OriginalTitle }, func(t *models.MovieTranslation) string { return t.OriginalTitle }},
	"DIRECTOR":      {func(c *Context) string { return c.Director }, func(t *models.MovieTranslation) string { return t.Director }},
	"MAKER":         {func(c *Context) string { return c.Maker }, func(t *models.MovieTranslation) string { return t.Maker }},
	"STUDIO":        {func(c *Context) string { return c.Maker }, func(t *models.MovieTranslation) string { return t.Maker }},
	"LABEL":         {func(c *Context) string { return c.Label }, func(t *models.MovieTranslation) string { return t.Label }},
	"SERIES":        {func(c *Context) string { return c.Series }, func(t *models.MovieTranslation) string { return t.Series }},
	"SET":           {func(c *Context) string { return c.Series }, func(t *models.MovieTranslation) string { return t.Series }},
	"DESCRIPTION":   {func(c *Context) string { return c.Description }, func(t *models.MovieTranslation) string { return t.Description }},
}

func (r *translationResolver) isTranslatableTag(tagName string) bool {
	_, ok := translatableTagAccessors[tagName]
	return ok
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
	if acc, ok := translatableTagAccessors[tagName]; ok {
		return acc.fromCtx(ctx)
	}
	return ""
}

func (r *translationResolver) translationFieldValue(tagName, lang string, ctx *Context) string {
	if ctx.Translations == nil {
		return ""
	}
	translation, ok := ctx.Translations[lang]
	if !ok {
		return ""
	}
	if acc, ok := translatableTagAccessors[tagName]; ok {
		return acc.fromTranslation(&translation)
	}
	return ""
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
