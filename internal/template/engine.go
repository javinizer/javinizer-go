package template

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	cjkRegex                   = regexp.MustCompile(`[\p{Han}\p{Hiragana}\p{Katakana}\p{Hangul}]`)
	conditionalTokenRegex      = regexp.MustCompile(`(?i)<IF:[A-Z_]+>|</IF>`)
	conditionalStructureRegex  = regexp.MustCompile(`(?i)<IF:[A-Z_]+>|</IF>|<ELSE>`)
	degenerateConditionalRegex = regexp.MustCompile(`(?i)<IF:>|<ELSE[:\s][^>]*>|</IF[:\s][^>]*>|</ELSE>|</ENDIF>|<ENDIF>`)
	malformedTagRegex          = regexp.MustCompile(`(?i)<[A-Z_]+[0-9][^>]*>`)
)

// DefaultMaxTemplateBytes, DefaultMaxOutputBytes, and DefaultMaxConditionalDepth are the default size and depth limits for template rendering.
const (
	DefaultMaxTemplateBytes    = 64 * 1024
	DefaultMaxOutputBytes      = 10 * 1024 * 1024
	DefaultMaxConditionalDepth = 32
)

type engineOptions struct {
	MaxTemplateBytes    int
	MaxOutputBytes      int
	MaxConditionalDepth int
	DefaultLanguage     string
	FallbackLanguages   []string
}

type parsedModifier struct {
	isLanguage         bool
	languageSpec       string
	truncationModifier string
	firstNameOrder     *bool
	delimiter          string
	delimSet           bool
	rejectedLanguage   bool
}

type tagResolver func(ctx *Context) (string, error)

const listDelimiterSentinel = "\x00SEP\x00"

// Engine is a template processor for format strings
type Engine struct {
	tagPattern          *regexp.Regexp
	conditionalPattern  *regexp.Regexp
	options             engineOptions
	tagRegistry         map[string]tagResolver
	modifierPipeline    []modifierStep
	translationResolver *translationResolver
}

// EngineInterface is the contract for template rendering and path validation operations.
type EngineInterface interface {
	Execute(template string, ctx *Context) (string, error)
	ExecuteWithContext(execCtx context.Context, template string, ctx *Context) (string, error)
	ExecuteWithMaxBytes(tmpl string, ctx *Context, maxBytes int) (string, error)
	TruncateTitle(title string, maxLen int) string
	TruncateTitleBytes(title string, maxBytes int) string
	ValidatePathLength(path string, maxLen int) error
	ValidateTags(template string) error
}

var _ EngineInterface = (*Engine)(nil)

// NewEngine creates a new template engine
func NewEngine() *Engine {
	return newEngineWithOptions(engineOptions{})
}

func newEngineWithOptions(opts engineOptions) *Engine {
	if opts.MaxTemplateBytes <= 0 {
		opts.MaxTemplateBytes = DefaultMaxTemplateBytes
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if opts.MaxConditionalDepth <= 0 {
		opts.MaxConditionalDepth = DefaultMaxConditionalDepth
	}

	opts.DefaultLanguage = normalizeLanguageCode(opts.DefaultLanguage)
	opts.FallbackLanguages = normalizeLanguageList(opts.FallbackLanguages)

	eng := &Engine{
		tagPattern:          regexp.MustCompile(`(?i)<([A-Z_]+)(?::([^>]+))?>`),
		conditionalPattern:  regexp.MustCompile(`(?is)<IF:([A-Z_]+)>(.*?)(?:<ELSE>(.*?))?</IF>`),
		options:             opts,
		tagRegistry:         newTagRegistry(),
		translationResolver: newTranslationResolver(opts),
	}
	eng.modifierPipeline = newModifierPipeline(eng)
	return eng
}

// Execute processes a template string with the given context
func (e *Engine) Execute(template string, ctx *Context) (string, error) {
	return e.ExecuteWithContext(context.Background(), template, ctx)
}

// ExecuteWithMaxBytes renders tmpl so the rendered output stays within maxBytes, truncating the title when needed.
func (e *Engine) ExecuteWithMaxBytes(tmpl string, ctx *Context, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		return "", fmt.Errorf("maxBytes must be positive, got %d", maxBytes)
	}
	return e.executeOrClamp(tmpl, ctx, maxBytes)
}

func (e *Engine) executeOrClamp(tmpl string, ctx *Context, maxBytes int) (string, error) {
	result, err := e.Execute(tmpl, ctx)
	if err != nil {
		if !errors.Is(err, errOutputLimit) {
			return "", err
		}
		return e.clampResult(tmpl, ctx, "", maxBytes)
	}
	return e.clampResult(tmpl, ctx, result, maxBytes)
}

func (e *Engine) clampResult(tmpl string, ctx *Context, result string, maxBytes int) (string, error) {
	if result != "" && len(result) <= maxBytes {
		return result, nil
	}
	renderBudget := func(budget int) (string, int, error) {
		truncCtx := ctx.Clone()
		truncCtx.Title = e.TruncateTitleBytes(ctx.Title, budget)
		if ctx.OriginalTitle != ctx.Title {
			truncCtx.OriginalTitle = e.TruncateTitleBytes(ctx.OriginalTitle, budget)
		} else {
			truncCtx.OriginalTitle = truncCtx.Title
		}
		for lang, tr := range ctx.Translations {
			tr.Title = e.TruncateTitleBytes(ctx.Translations[lang].Title, budget)
			tr.OriginalTitle = e.TruncateTitleBytes(ctx.Translations[lang].OriginalTitle, budget)
			truncCtx.Translations[lang] = tr
		}
		candidate, err := e.Execute(tmpl, truncCtx)
		if err != nil {
			return "", 0, err
		}
		return candidate, len(candidate), nil
	}
	maxBudget := len(ctx.Title)
	if len(ctx.OriginalTitle) > maxBudget {
		maxBudget = len(ctx.OriginalTitle)
	}
	for _, tr := range ctx.Translations {
		if len(tr.Title) > maxBudget {
			maxBudget = len(tr.Title)
		}
		if len(tr.OriginalTitle) > maxBudget {
			maxBudget = len(tr.OriginalTitle)
		}
	}
	shortestLen := len(result)
	if shortestLen == 0 {
		shortestLen = maxBytes + 1
	}
	lo, hi := 0, maxBudget
	bestFit := ""
	foundFit := false
	for lo <= hi {
		mid := lo + (hi-lo)/2
		candidate, candLen, err := renderBudget(mid)
		if err != nil {
			hi = mid - 1
			continue
		}
		if candLen < shortestLen {
			shortestLen = candLen
		}
		if candLen <= maxBytes {
			bestFit = candidate
			foundFit = true
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if foundFit {
		return bestFit, nil
	}
	for _, budget := range []int{0, 1, 2, 3, 4} {
		candidate, candLen, err := renderBudget(budget)
		if err == nil {
			if candLen < shortestLen {
				shortestLen = candLen
			}
			if candLen <= maxBytes {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("folder template cannot fit within the available %d-byte budget by truncating title fields; shortest rendering is %d bytes; shorten the folder template or destination path, or increase max_path_length", maxBytes, shortestLen)
}

// ExecuteWithContext processes a template string with cancellation support and output limits.
func (e *Engine) ExecuteWithContext(execCtx context.Context, template string, ctx *Context) (string, error) {
	if execCtx == nil {
		return "", fmt.Errorf("execution context cannot be nil")
	}
	if ctx == nil {
		return "", fmt.Errorf("context cannot be nil")
	}
	if err := e.checkExecutionContext(execCtx); err != nil {
		return "", err
	}
	if err := e.Validate(template); err != nil {
		return "", err
	}

	result := template

	var err error
	result, err = e.processConditionalsWithContext(execCtx, result, ctx)
	if err != nil {
		return "", err
	}

	tagReplacements := make(map[string]string)
	matches := e.tagPattern.FindAllStringSubmatch(result, -1)

	for i, match := range matches {
		if i%25 == 0 {
			if err := e.checkExecutionContext(execCtx); err != nil {
				return "", err
			}
		}

		fullTag := match[0]
		tagName := strings.ToUpper(match[1])
		modifier := ""
		if len(match) > 2 {
			modifier = match[2]
		}

		if _, seen := tagReplacements[fullTag]; !seen {
			value, err := e.resolveTag(tagName, modifier, ctx)
			if err != nil {
				value = ""
			}
			tagReplacements[fullTag] = value
		}
	}

	result = e.tagPattern.ReplaceAllStringFunc(result, func(match string) string {
		return tagReplacements[match]
	})

	if err := e.ensureOutputWithinLimit(result); err != nil {
		return "", err
	}

	if err := e.checkExecutionContext(execCtx); err != nil {
		return "", err
	}
	return result, nil
}

func (e *Engine) processConditionalsWithContext(execCtx context.Context, template string, ctx *Context) (string, error) {
	result := template

	matches := e.conditionalPattern.FindAllStringSubmatch(result, -1)

	blockReplacements := make(map[string]string)

	for i, match := range matches {
		if i%25 == 0 {
			if err := e.checkExecutionContext(execCtx); err != nil {
				return "", err
			}
		}
		fullBlock := match[0]
		tagName := strings.ToUpper(match[1])
		trueContent := match[2]
		falseContent := ""
		if len(match) > 3 {
			falseContent = match[3]
		}

		value, _ := e.resolveTag(tagName, "", ctx)
		hasValue := value != ""

		replacement := ""
		if hasValue {
			replacement = trueContent
		} else {
			replacement = falseContent
		}

		blockReplacements[fullBlock] = replacement
	}

	result = e.conditionalPattern.ReplaceAllStringFunc(result, func(match string) string {
		return blockReplacements[match]
	})

	if err := e.ensureOutputWithinLimit(result); err != nil {
		return "", err
	}

	return result, nil
}

// Validate checks template shape and size before execution.
func (e *Engine) Validate(template string) error {
	if len(template) > e.options.MaxTemplateBytes {
		return fmt.Errorf("template size %d exceeds maximum %d bytes", len(template), e.options.MaxTemplateBytes)
	}

	depth := 0
	tokens := conditionalTokenRegex.FindAllString(template, -1)
	for _, token := range tokens {
		if strings.HasPrefix(strings.ToUpper(token), "<IF:") {
			depth++
			if depth > e.options.MaxConditionalDepth {
				return fmt.Errorf("conditional depth %d exceeds maximum %d", depth, e.options.MaxConditionalDepth)
			}
			continue
		}

		depth--
		if depth < 0 {
			return fmt.Errorf("invalid template conditionals: unexpected closing </IF>")
		}
	}

	if depth != 0 {
		return fmt.Errorf("invalid template conditionals: unclosed <IF> block")
	}

	return nil
}

// ValidateTags checks that every tag token resolves to a known tag and that conditionals are well-formed and unnested.
func (e *Engine) ValidateTags(template string) error {
	if err := e.validateConditionalNesting(template); err != nil {
		return err
	}
	if degenerateConditionalRegex.MatchString(template) {
		return fmt.Errorf("malformed conditional token")
	}
	if malformedTagRegex.MatchString(template) {
		return fmt.Errorf("malformed template tag")
	}
	matches := e.tagPattern.FindAllStringSubmatch(template, -1)
	for _, match := range matches {
		tagName := strings.ToUpper(match[1])
		if match[2] != "" && strings.Contains(match[2], "<") {
			return fmt.Errorf("invalid '<' in tag modifier: %s", match[2])
		}
		if tagName == "IF" {
			if match[2] == "" {
				return fmt.Errorf("<IF> missing condition tag")
			}
			condTag := strings.ToUpper(match[2])
			if !e.isKnownTag(condTag) {
				return fmt.Errorf("unknown tag: %s", condTag)
			}
			continue
		}
		if tagName == "ELSE" {
			continue
		}
		if !e.isKnownTag(tagName) {
			return fmt.Errorf("unknown tag: %s", tagName)
		}
		if len(match) > 2 && match[2] != "" {
			switch tagName {
			case "PART", "DISC", "INDEX":
				if !strictDigitModifier(match[2]) {
					return fmt.Errorf("invalid numeric modifier for %s: %s", tagName, match[2])
				}
			}
		}
	}
	return nil
}

func (e *Engine) validateConditionalNesting(template string) error {
	depth := 0
	sawElse := false
	for _, token := range conditionalStructureRegex.FindAllString(template, -1) {
		upper := strings.ToUpper(token)
		switch {
		case strings.HasPrefix(upper, "<IF:"):
			depth++
			sawElse = false
			if depth > 1 {
				return fmt.Errorf("nested conditionals are not supported")
			}
		case upper == "<ELSE>":
			if depth < 1 {
				return fmt.Errorf("<ELSE> outside of <IF> block")
			}
			if sawElse {
				return fmt.Errorf("multiple <ELSE> in one <IF> block")
			}
			sawElse = true
		default:
			depth--
			if depth < 0 {
				return fmt.Errorf("unexpected </IF>")
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("unclosed <IF> block")
	}
	return nil
}

func strictDigitModifier(modifier string) bool {
	if modifier == "" {
		return false
	}
	for i := 0; i < len(modifier); i++ {
		if modifier[i] < '0' || modifier[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(modifier)
	return err == nil && n >= 1 && n <= 9
}

func (e *Engine) isKnownTag(tagName string) bool {
	switch tagName {
	case "ACTORS", "ACTRESSES", "ACTRESS", "ACTORNAME", "ACTRESSNAME":
		return true
	}
	_, ok := e.tagRegistry[tagName]
	return ok
}

var errOutputLimit = fmt.Errorf("output exceeds maximum")

func (e *Engine) ensureOutputWithinLimit(output string) error {
	if len(output) > e.options.MaxOutputBytes {
		return fmt.Errorf("rendered template size %d exceeds maximum %d bytes: %w", len(output), e.options.MaxOutputBytes, errOutputLimit)
	}
	return nil
}

func (e *Engine) checkExecutionContext(execCtx context.Context) error {
	if err := execCtx.Err(); err != nil {
		return fmt.Errorf("template execution canceled: %w", err)
	}
	return nil
}

func (e *Engine) resolveTag(tagName, modifier string, ctx *Context) (string, error) {
	switch tagName {
	case "ACTORS", "ACTRESSES":
		return e.resolveActressListTag(modifier, ctx), nil
	case "ACTRESS", "ACTORNAME", "ACTRESSNAME":
		return e.resolveActressNameTag(modifier, ctx), nil
	}

	resolver, ok := e.tagRegistry[tagName]
	if !ok {
		return "", fmt.Errorf("unknown tag: %s", tagName)
	}

	value, err := resolver(ctx)
	if err != nil {
		return "", err
	}

	parsed := e.translationResolver.parseModifier(tagName, modifier)
	if e.translationResolver.isTranslatableTag(tagName) && !parsed.rejectedLanguage {
		translated := e.translationResolver.resolveTranslatedTag(tagName, parsed.languageSpec, ctx)
		if translated != "" {
			value = translated
		}
	}

	value = e.applyModifier(value, modifier, tagName, parsed)

	return value, nil
}

type modifierStep func(value, modifier, tagName string, parsed parsedModifier) (string, bool)

func (e *Engine) applyModifier(value, modifier, tagName string, parsed parsedModifier) string {
	for _, step := range e.modifierPipeline {
		if result, handled := step(value, modifier, tagName, parsed); handled {
			return result
		}
	}
	return value
}

func newModifierPipeline(e *Engine) []modifierStep {
	return []modifierStep{
		func(value, modifier, tagName string, _ parsedModifier) (string, bool) {
			switch tagName {
			case "ACTORS", "ACTRESSES", "GENRES":
				if strings.Contains(value, listDelimiterSentinel) {
					delimiter := ", "
					if modifier != "" {
						delimiter = modifier
					}
					return strings.ReplaceAll(value, listDelimiterSentinel, delimiter), true
				}
			}
			return value, false
		},

		func(value, modifier, _ string, _ parsedModifier) (string, bool) {
			if modifier == "" {
				return value, true
			}
			return value, false
		},

		func(value, modifier, tagName string, _ parsedModifier) (string, bool) {
			switch tagName {
			case "ID", "CONTENTID":
				return e.applyCaseModifier(value, modifier), true
			}
			return value, false
		},

		func(value, _, tagName string, parsed parsedModifier) (string, bool) {
			if e.translationResolver.isTranslatableTag(tagName) {
				if parsed.truncationModifier != "" {
					var maxLen int
					if _, err := fmt.Sscanf(parsed.truncationModifier, "%d", &maxLen); err != nil || maxLen <= 0 {
						return value, true
					}
					return e.TruncateTitle(value, maxLen), true
				}
			}
			return value, false
		},

		func(value, modifier, tagName string, _ parsedModifier) (string, bool) {
			if tagName == "RELEASEDATE" && value != "" {
				return e.formatDateFromString(value, modifier), true
			}
			return value, false
		},

		func(value, modifier, tagName string, _ parsedModifier) (string, bool) {
			switch tagName {
			case "INDEX", "PART", "DISC":
				if modifier != "" && value != "" {
					if width, ok := parsePaddingWidth(modifier); ok {
						if num, parseErr := strconv.Atoi(value); parseErr == nil {
							return fmt.Sprintf("%0*d", width, num), true
						}
					}
					return value, true
				}
			}
			return value, false
		},
	}
}

const maxNumericPaddingWidth = 9

func parsePaddingWidth(modifier string) (int, bool) {
	if modifier == "" {
		return 0, false
	}
	for i := 0; i < len(modifier); i++ {
		if modifier[i] < '0' || modifier[i] > '9' {
			return 0, false
		}
	}
	trimmed := strings.TrimLeft(modifier, "0")
	if trimmed == "" {
		return 0, false
	}
	if len(trimmed) > 1 {
		return maxNumericPaddingWidth, true
	}
	return int(trimmed[0] - '0'), true
}

func (e *Engine) formatDateFromString(dateStr, pattern string) string {
	t, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return dateStr
	}
	return e.formatDate(&t, pattern)
}

func newSimpleTagRegistry() map[string]tagResolver {
	registry := make(map[string]tagResolver)

	registry["ID"] = func(ctx *Context) (string, error) { return ctx.ID, nil }
	registry["CONTENTID"] = func(ctx *Context) (string, error) { return ctx.ContentID, nil }
	registry["FILENAME"] = func(ctx *Context) (string, error) {
		name := ctx.OriginalFilename
		if ext := filepath.Ext(name); ext != "" && len(ext) < len(name) {
			name = strings.TrimSuffix(name, ext)
		}
		return name, nil
	}
	registry["FILENAME_EXT"] = func(ctx *Context) (string, error) { return ctx.OriginalFilename, nil }
	registry["FILENAMEEXT"] = registry["FILENAME_EXT"]
	registry["FIRSTNAME"] = func(ctx *Context) (string, error) { return ctx.FirstName, nil }
	registry["LASTNAME"] = func(ctx *Context) (string, error) { return ctx.LastName, nil }
	registry["PARTSUFFIX"] = func(ctx *Context) (string, error) { return ctx.PartSuffix, nil }

	registry["TITLE"] = func(ctx *Context) (string, error) {
		return ctx.Title, nil
	}
	registry["ORIGINALTITLE"] = func(ctx *Context) (string, error) { return ctx.OriginalTitle, nil }
	registry["DIRECTOR"] = func(ctx *Context) (string, error) { return ctx.Director, nil }
	registry["DESCRIPTION"] = func(ctx *Context) (string, error) { return ctx.Description, nil }
	registry["STUDIO"] = func(ctx *Context) (string, error) { return ctx.Maker, nil }
	registry["MAKER"] = func(ctx *Context) (string, error) { return ctx.Maker, nil }
	registry["LABEL"] = func(ctx *Context) (string, error) { return ctx.Label, nil }
	registry["SERIES"] = func(ctx *Context) (string, error) { return ctx.Series, nil }
	registry["SET"] = func(ctx *Context) (string, error) { return ctx.Series, nil }

	return registry
}

func newComputedTagRegistry() map[string]tagResolver {
	registry := make(map[string]tagResolver)

	registry["YEAR"] = func(ctx *Context) (string, error) {
		if ctx.ReleaseDate != nil {
			return fmt.Sprintf("%d", ctx.ReleaseDate.Year()), nil
		}
		if ctx.ReleaseYear > 0 {
			return fmt.Sprintf("%d", ctx.ReleaseYear), nil
		}
		return "", nil
	}

	registry["RELEASEDATE"] = func(ctx *Context) (string, error) {
		if ctx.ReleaseDate != nil {
			return ctx.ReleaseDate.Format("2006-01-02"), nil
		}
		return "", nil
	}

	registry["RUNTIME"] = func(ctx *Context) (string, error) {
		if ctx.Runtime > 0 {
			return fmt.Sprintf("%d", ctx.Runtime), nil
		}
		return "", nil
	}

	registry["RATING"] = func(ctx *Context) (string, error) {
		if ctx.Rating > 0 {
			return fmt.Sprintf("%.1f", ctx.Rating), nil
		}
		return "", nil
	}

	registry["MULTIPART"] = func(ctx *Context) (string, error) {
		if ctx.IsMultiPart {
			return "true", nil
		}
		return "", nil
	}

	registry["INDEX"] = func(ctx *Context) (string, error) {
		if ctx.Index > 0 {
			return fmt.Sprintf("%d", ctx.Index), nil
		}
		return "", nil
	}

	registry["PART"] = func(ctx *Context) (string, error) {
		if ctx.PartNumber > 0 {
			return fmt.Sprintf("%d", ctx.PartNumber), nil
		}
		return "", nil
	}
	registry["DISC"] = registry["PART"]

	registry["RESOLUTION"] = func(ctx *Context) (string, error) {
		info := ctx.getMediaInfo()
		if info != nil {
			return info.GetResolution(), nil
		}
		return "", nil
	}

	return registry
}

func newListTagRegistry() map[string]tagResolver {
	registry := make(map[string]tagResolver)

	registry["GENRES"] = func(ctx *Context) (string, error) {
		if len(ctx.Genres) > 0 {
			return strings.Join(ctx.Genres, listDelimiterSentinel), nil
		}
		return "", nil
	}

	return registry
}

func newTagRegistry() map[string]tagResolver {
	registry := make(map[string]tagResolver)
	for k, v := range newSimpleTagRegistry() {
		registry[k] = v
	}
	for k, v := range newComputedTagRegistry() {
		registry[k] = v
	}
	for k, v := range newListTagRegistry() {
		registry[k] = v
	}
	return registry
}

// TruncateTitle smartly truncates a title to maxLen characters
func (e *Engine) TruncateTitle(title string, maxLen int) string {
	if maxLen <= 0 {
		return title
	}
	runes := []rune(title)
	if len(runes) <= maxLen {
		return title
	}

	marker := "..."

	isCJK := e.containsCJK(title)

	if isCJK {
		if maxLen > 3 {
			return string(runes[:maxLen-3]) + marker
		}
		return string(runes[:maxLen])
	}

	if maxLen > 3 {
		truncated := runes[:maxLen-3]
		truncStr := string(truncated)
		lastSpace := strings.LastIndex(truncStr, " ")
		if lastSpace > 0 {
			return truncStr[:lastSpace] + marker
		}
		return truncStr + marker
	}

	return string(runes[:maxLen])
}

// TruncateTitleBytes smartly truncates a title to fit within maxBytes (byte length)
func (e *Engine) TruncateTitleBytes(title string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(title) <= maxBytes {
		return title
	}

	marker := "..."
	markerReserve := 3

	if maxBytes <= markerReserve {
		runes := []rune(title)
		currentBytes := 0
		endIdx := 0
		for i, r := range runes {
			runeSize := len(string(r))
			if currentBytes+runeSize > maxBytes {
				break
			}
			currentBytes += runeSize
			endIdx = i + 1
		}
		return string(runes[:endIdx])
	}

	budget := maxBytes - markerReserve
	runes := []rune(title)
	currentBytes := 0
	endIdx := 0

	for i, r := range runes {
		runeSize := len(string(r))
		if currentBytes+runeSize > budget {
			break
		}
		currentBytes += runeSize
		endIdx = i + 1
	}

	if endIdx == 0 {
		return marker
	}

	truncated := string(runes[:endIdx])

	if !e.containsCJK(title) {
		lastSpacePos := strings.LastIndex(truncated, " ")
		if lastSpacePos > 0 {
			truncated = truncated[:lastSpacePos]
		}
	}

	truncated = strings.TrimRight(truncated, " ")

	return truncated + marker
}

// ValidatePathLength returns an error if the length of path exceeds maxLen.
func (e *Engine) ValidatePathLength(path string, maxLen int) error {
	if maxLen <= 0 {
		return nil
	}
	if len(path) > maxLen {
		return fmt.Errorf("path length %d exceeds limit %d", len(path), maxLen)
	}
	return nil
}

func (e *Engine) containsCJK(s string) bool {
	return cjkRegex.MatchString(s)
}

func (e *Engine) formatDate(date *time.Time, pattern string) string {
	pattern = strings.ReplaceAll(pattern, "YYYY", "2006")
	pattern = strings.ReplaceAll(pattern, "YY", "06")
	pattern = strings.ReplaceAll(pattern, "MM", "01")
	pattern = strings.ReplaceAll(pattern, "DD", "02")
	pattern = strings.ReplaceAll(pattern, "HH", "15")
	pattern = strings.ReplaceAll(pattern, "mm", "04")
	pattern = strings.ReplaceAll(pattern, "ss", "05")

	return date.Format(pattern)
}

func (e *Engine) applyCaseModifier(value, modifier string) string {
	switch strings.ToUpper(modifier) {
	case "UPPERCASE", "UPPER":
		return strings.ToUpper(value)
	case "LOWERCASE", "LOWER":
		return strings.ToLower(value)
	default:
		return value
	}
}

func (e *Engine) resolveActressListTag(modifier string, ctx *Context) string {
	if len(ctx.Actresses) == 0 && len(ctx.ActressDetails) == 0 {
		if ctx.GroupActress {
			if ctx.skipUnknownActress() {
				return ""
			}
			return resolveGroupUnknownName(ctx.GroupUnknownActressName)
		}
		return ""
	}

	pm := e.parseActressModifier(modifier)
	preferJa := ctx.ActressLanguageJa
	if pm.isLanguage {
		preferJa = languageSpecPrefersJapanese(pm.languageSpec)
	}
	names := ctx.formatActressNamesLang(preferJa, pm.firstNameOrder)

	delimiter := ctx.ActressDelimiter
	if delimiter == "" {
		delimiter = ", "
	}
	if pm.delimSet {
		delimiter = pm.delimiter
	}

	if ctx.GroupActress {
		if len(names) == 0 || (len(names) == 1 && isUnknownActressName(names[0])) {
			if ctx.skipUnknownActress() {
				return ""
			}
			return resolveGroupUnknownName(ctx.GroupUnknownActressName)
		}
		if len(names) >= ctx.groupActressMin() {
			groupName := ctx.GroupActressName
			if groupName == "" {
				groupName = "@Group"
			}
			return groupName
		}
	}

	visibleNames := make([]string, 0, len(names))
	for _, name := range names {
		if strings.TrimSpace(name) != "" {
			visibleNames = append(visibleNames, name)
		}
	}
	return strings.Join(visibleNames, delimiter)
}

func (e *Engine) resolveActressNameTag(modifier string, ctx *Context) string {
	if ctx.ActressName != "" {
		return ctx.ActressName
	}
	pm := e.parseActressModifier(modifier)
	preferJa := ctx.ActressLanguageJa
	if pm.isLanguage {
		preferJa = languageSpecPrefersJapanese(pm.languageSpec)
	}
	if len(ctx.ActressDetails) > 0 {
		return ctx.formatActressNameLang(ctx.ActressDetails[0], preferJa, pm.firstNameOrder)
	}
	if len(ctx.Actresses) > 0 {
		return ctx.Actresses[0]
	}
	return ""
}

func (e *Engine) parseActressModifier(modifier string) parsedModifier {
	if modifier == "" {
		return parsedModifier{}
	}

	var delimited string
	delimSet := false
	prefix := modifier
	if idx := indexDelimKeyword(modifier); idx >= 0 {
		delimSet = true
		delimited = modifier[idx+len("DELIM="):]
		prefix = modifier[:idx]
		prefix = strings.TrimRight(prefix, ",")
	}

	var parts []string
	if prefix != "" {
		if strings.Contains(prefix, ",") {
			parts = strings.Split(prefix, ",")
		} else {
			parts = []string{prefix}
		}
	}

	var (
		languageSpec   string
		firstNameOrder *bool
		sawKeyword     bool
	)
	for _, raw := range parts {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if order := parseActressOrderModifier(trimmed); order != nil {
			firstNameOrder = order
			sawKeyword = true
			continue
		}
		if e.translationResolver.looksLikeLanguageSpec(trimmed) {
			normalized := normalizeLanguageCode(trimmed)
			if normalized == "" {
				chainParts := strings.Split(trimmed, "|")
				valid := true
				for _, p := range chainParts {
					if normalizeLanguageCode(p) == "" {
						valid = false
						break
					}
				}
				if !valid {
					continue
				}
				normalized = trimmed
			}
			if normalized != "" {
				if languageSpec != "" {
					languageSpec = languageSpec + "|" + normalized
				} else {
					languageSpec = normalized
				}
				sawKeyword = true
			}
		}
	}

	if !sawKeyword && !delimSet {
		return parsedModifier{}
	}

	pm := parsedModifier{firstNameOrder: firstNameOrder, delimSet: delimSet}
	if languageSpec != "" {
		pm.isLanguage = true
		pm.languageSpec = languageSpec
	}
	pm.delimiter = delimited
	return pm
}

func parseActressOrderModifier(part string) *bool {
	switch strings.ToLower(strings.TrimSpace(part)) {
	case "first", "firstnameorder":
		b := true
		return &b
	case "last", "lastnameorder":
		b := false
		return &b
	}
	return nil
}

func languageSpecPrefersJapanese(languageSpec string) bool {
	for _, lang := range strings.Split(languageSpec, "|") {
		if strings.EqualFold(strings.TrimSpace(lang), "ja") {
			return true
		}
	}
	return false
}

func resolveGroupUnknownName(configured string) string {
	if configured == "" {
		return "@Unknown"
	}
	return configured
}

func isUnknownActressName(name string) bool {
	if name == "" {
		return true
	}
	return strings.Contains(strings.ToLower(name), "unknown")
}

func indexDelimKeyword(s string) int {
	const keyword = "DELIM="
	if len(s) < len(keyword) {
		return -1
	}
	for i := 0; i <= len(s)-len(keyword); i++ {
		match := true
		for j := 0; j < len(keyword); j++ {
			b := s[i+j]
			if b >= 'a' && b <= 'z' {
				b -= 'a' - 'A'
			}
			if b != keyword[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
