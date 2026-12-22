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

func normalizeLanguageChain(raw string) (string, bool) {
	if norm := normalizeLanguageCode(raw); norm != "" {
		return norm, true
	}
	if !strings.Contains(raw, "|") {
		return "", false
	}
	for _, part := range strings.Split(raw, "|") {
		if normalizeLanguageCode(part) == "" {
			return "", false
		}
	}
	return raw, true
}

func (r *translationResolver) parseModifier(tagName, modifier string) parsedModifier {
	if modifier == "" {
		return parsedModifier{}
	}
	if spec, ok := normalizeLanguageChain(modifier); ok {
		return parsedModifier{isLanguage: true, languageSpec: spec}
	}
	if tagName == "TITLE" && r.isNumericModifier(modifier) {
		return parsedModifier{truncationModifier: modifier}
	}
	if r.isTranslatableTag(tagName) && r.looksLikeLanguageSpec(modifier) {
		return parsedModifier{rejectedLanguage: true}
	}
	return parsedModifier{truncationModifier: modifier}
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

func appendUniqueLangs(dst []string, seen map[string]struct{}, langs ...string) []string {
	for _, lang := range langs {
		norm := normalizeLanguageCode(lang)
		if norm == "" {
			continue
		}
		if _, exists := seen[norm]; exists {
			continue
		}
		seen[norm] = struct{}{}
		dst = append(dst, norm)
	}
	return dst
}

func (r *translationResolver) languageCandidates(explicitLang string, ctx *Context) []string {
	var candidates []string
	seen := map[string]struct{}{}
	if explicitLang != "" {
		candidates = appendUniqueLangs(candidates, seen, strings.Split(explicitLang, "|")...)
	}
	candidates = appendUniqueLangs(candidates, seen, ctx.DefaultLanguage, r.defaultLanguage)
	return appendUniqueLangs(candidates, seen, r.fallbackLanguages...)
}

func (r *translationResolver) resolveTranslatedTag(tagName, explicitLang string, ctx *Context) string {
	for _, lang := range r.languageCandidates(explicitLang, ctx) {
		if value := r.translationFieldValue(tagName, lang, ctx); value != "" {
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
	tr, ok := ctx.Translations[lang]
	if !ok {
		return ""
	}
	if acc, ok := translatableTagAccessors[tagName]; ok {
		return acc.fromTranslation(&tr)
	}
	return ""
}

func normalizeLanguageList(langs []string) []string {
	if len(langs) == 0 {
		return nil
	}
	return appendUniqueLangs(make([]string, 0, len(langs)), map[string]struct{}{}, langs...)
}
