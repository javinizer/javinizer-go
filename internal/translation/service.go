package translation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

const maxTranslationResponseSize = 10 * 1024 * 1024

// Service translates movie metadata fields via configured translator providers, retrying transient failures with exponential backoff.
type Service struct {
	cfg       Config
	providers map[string]TranslatorProvider
	randMu    sync.Mutex
	rand      *rand.Rand
}

// New constructs a translation Service from the given config and providers, keyed by provider name.
func New(cfg Config, providers ...TranslatorProvider) *Service {
	m := make(map[string]TranslatorProvider, len(providers))
	for _, p := range providers {
		m[p.Name()] = p
	}
	return &Service{
		cfg:       cfg,
		providers: m,
		rand:      rand.New(rand.NewSource(time.Now().UnixNano())), //nolint:gosec // non-crypto rand is fine for retry jitter
	}
}

// TranslationOutput holds all translation data produced by TranslateMovie.
type TranslationOutput struct {
	Movie               *models.MovieTranslation
	GenreTranslations   []models.GenreTranslationData
	ActressTranslations []models.ActressTranslationData
}

// TranslationPlan captures the fields to translate as data (no closures), enabling inspection, batching, and deterministic application.
type TranslationPlan struct {
	TargetLang     string
	SourceLang     string
	SourceLabel    string
	ApplyToPrimary bool
	Fields         []TranslationField
}

// TranslationField describes a single field to translate, identified by name and index.
type TranslationField struct {
	FieldName string
	Index     int
	Text      string
}

// TranslationResultMap maps each field key (FieldName or FieldName[idx]) to its translated text, enabling deterministic ApplyPlan without closures.
type TranslationResultMap map[string]string

func fieldKey(f TranslationField) string {
	if f.Index >= 0 {
		return fmt.Sprintf("%s[%d]", f.FieldName, f.Index)
	}
	return f.FieldName
}

type translationStringFieldSpec struct {
	name      string
	enabled   func(Config) bool
	moviePtr  func(*models.Movie) *string
	recordPtr func(*models.MovieTranslation) *string
}

var translationStringFieldSpecs = []translationStringFieldSpec{
	{"title", func(c Config) bool { return c.Fields.Title }, func(m *models.Movie) *string { return &m.Title }, func(r *models.MovieTranslation) *string { return &r.Title }},
	{"original_title", func(c Config) bool { return c.Fields.OriginalTitle }, func(m *models.Movie) *string { return &m.OriginalTitle }, func(r *models.MovieTranslation) *string { return &r.OriginalTitle }},
	{"description", func(c Config) bool { return c.Fields.Description }, func(m *models.Movie) *string { return &m.Description }, func(r *models.MovieTranslation) *string { return &r.Description }},
	{"director", func(c Config) bool { return c.Fields.Director }, func(m *models.Movie) *string { return &m.Director }, func(r *models.MovieTranslation) *string { return &r.Director }},
	{"maker", func(c Config) bool { return c.Fields.Maker }, func(m *models.Movie) *string { return &m.Maker }, func(r *models.MovieTranslation) *string { return &r.Maker }},
	{"label", func(c Config) bool { return c.Fields.Label }, func(m *models.Movie) *string { return &m.Label }, func(r *models.MovieTranslation) *string { return &r.Label }},
	{"series", func(c Config) bool { return c.Fields.Series }, func(m *models.Movie) *string { return &m.Series }, func(r *models.MovieTranslation) *string { return &r.Series }},
}

// BuildTranslationPlan creates a TranslationPlan from the movie based on config.
func (s *Service) BuildTranslationPlan(scraped *models.Movie, targetLang, sourceLang, sourceLabel string) TranslationPlan {
	fields := s.cfg.Fields
	var planFields []TranslationField

	queue := func(fieldName, text string, idx int) {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			planFields = append(planFields, TranslationField{FieldName: fieldName, Index: idx, Text: trimmed})
		}
	}

	for _, spec := range translationStringFieldSpecs {
		if spec.enabled(s.cfg) {
			queue(spec.name, *spec.moviePtr(scraped), -1)
		}
	}
	if fields.Genres {
		for i := range scraped.Genres {
			queue("genre", scraped.Genres[i].Name, i)
		}
	}
	if fields.Actresses {
		for i := range scraped.Actresses {
			queue("actress", actressDisplayTitle(scraped.Actresses[i]), i)
		}
	}

	return TranslationPlan{
		TargetLang:     targetLang,
		SourceLang:     sourceLang,
		SourceLabel:    sourceLabel,
		ApplyToPrimary: s.cfg.ApplyToPrimary,
		Fields:         planFields,
	}
}

// ApplyPlan applies translated results back to the movie and builds translation records.
func ApplyPlan(scraped *models.Movie, plan TranslationPlan, results TranslationResultMap, translatedRecord *models.MovieTranslation, state *translationState) string {
	var warnings []string
	for _, field := range plan.Fields {
		key := fieldKey(field)
		translated, ok := results[key]
		if !ok || strings.TrimSpace(translated) == "" {
			logging.Debugf("Translation: empty result for %s (text length=%d), falling back to original", key, len(field.Text))
			warnings = append(warnings, fmt.Sprintf("%s: empty translation, kept original", key))
			translated = field.Text
		}

		applyTranslatedField(scraped, field, translated, translatedRecord, state, plan)
	}

	if len(warnings) > 0 {
		return strings.Join(warnings, "; ")
	}
	return ""
}

func applyTranslatedField(scraped *models.Movie, field TranslationField, translated string, translatedRecord *models.MovieTranslation, state *translationState, plan TranslationPlan) {
	if plan.SourceLabel != "" {
		translatedRecord.SourceName = plan.SourceLabel
	}

	for _, spec := range translationStringFieldSpecs {
		if spec.name == field.FieldName {
			*spec.recordPtr(translatedRecord) = translated
			if plan.ApplyToPrimary {
				*spec.moviePtr(scraped) = translated
			}
			return
		}
	}

	switch field.FieldName {
	case "genre":
		state.genreTranslations = append(state.genreTranslations, models.GenreTranslationData{
			GenreIndex: field.Index,
			Language:   plan.TargetLang,
			Name:       translated,
			SourceName: plan.SourceLabel,
		})
		if plan.ApplyToPrimary {
			scraped.Genres[field.Index].Name = translated
		}
	case "actress":
		first, last := models.SplitFullName(translated)
		jName := ""
		if strings.TrimSpace(scraped.Actresses[field.Index].JapaneseName) != "" || (strings.TrimSpace(scraped.Actresses[field.Index].FirstName) == "" && strings.TrimSpace(scraped.Actresses[field.Index].LastName) == "") {
			jName = translated
			first = ""
			last = ""
		}
		state.actressTranslations = append(state.actressTranslations, models.ActressTranslationData{
			ActressIndex: field.Index,
			Language:     plan.TargetLang,
			FirstName:    first,
			LastName:     last,
			JapaneseName: jName,
			DisplayName:  translated,
			SourceName:   plan.SourceLabel,
		})
		if plan.ApplyToPrimary {
			replaceActressName(&scraped.Actresses[field.Index], translated)
		}
	}
}

type translationState struct {
	genreTranslations   []models.GenreTranslationData
	actressTranslations []models.ActressTranslationData
}

// TranslateMovie translates selected movie metadata fields from source to target language.
func (s *Service) TranslateMovie(ctx context.Context, scraped *models.Movie, settingsHash string) (*TranslationOutput, string, TranslationWarningCode, error) {
	if s == nil {
		return nil, "", "", fmt.Errorf("translation: TranslateMovie called on nil Service")
	}
	if scraped == nil || !s.cfg.Enabled {
		return (*TranslationOutput)(nil), "", "", nil
	}

	targetLang := normalizeLanguage(s.cfg.TargetLanguage)
	sourceLang := normalizeLanguage(s.cfg.SourceLanguage)
	if targetLang == "" {
		return (*TranslationOutput)(nil), "", "", fmt.Errorf("target language is required")
	}
	if sourceLang == "" {
		sourceLang = sourceLangAuto
	}

	if sourceLang != sourceLangAuto && sourceLang == targetLang {
		return (*TranslationOutput)(nil), "", "", nil
	}

	sourceLabel := "translation:" + normalizeProvider(s.cfg.Provider)
	translatedRecord := &models.MovieTranslation{
		Language:     targetLang,
		SourceName:   sourceLabel,
		SettingsHash: settingsHash,
	}

	plan := s.BuildTranslationPlan(scraped, targetLang, sourceLang, sourceLabel)

	if len(plan.Fields) == 0 {
		return &TranslationOutput{}, "", "", nil
	}

	texts := make([]string, 0, len(plan.Fields))
	for _, f := range plan.Fields {
		texts = append(texts, f.Text)
	}

	provider := normalizeProvider(s.cfg.Provider)
	mode := s.ProviderMode()

	translatedTexts, err := s.translateTexts(ctx, sourceLang, targetLang, texts)
	if err != nil {
		logging.Debugf("Translation: translateTexts failed (provider=%s, texts=%d)", provider, len(texts))
		code, message := classifyTranslationWarning(ctx, provider, mode, err)
		if code == "" {
			return nil, "", "", err
		}
		return nil, message, code, err
	}
	results := make(TranslationResultMap, len(plan.Fields))
	for i, f := range plan.Fields {
		results[fieldKey(f)] = translatedTexts[i]
	}

	state := &translationState{}
	warningDetail := ApplyPlan(scraped, plan, results, translatedRecord, state)

	var warning string
	var warningCode TranslationWarningCode
	if warningDetail != "" && !errors.Is(ctx.Err(), context.Canceled) {
		warning = fmt.Sprintf("Translation (%s): %s", providerWarningLabel(provider, mode), warningDetail)
		warningCode = TranslationWarningDegraded
	}

	return &TranslationOutput{
		Movie:               translatedRecord,
		GenreTranslations:   state.genreTranslations,
		ActressTranslations: state.actressTranslations,
	}, warning, warningCode, nil
}

// ProviderMode returns the effective sub-mode of the configured provider, used to label warning messages and structured log fields.
func (s *Service) ProviderMode() string {
	if s == nil || normalizeProvider(s.cfg.Provider) != "google" {
		return ""
	}
	return string(s.cfg.EffectiveGoogleMode())
}

func normalizeProvider(provider string) string {
	return strings.ToLower(strings.TrimSpace(provider))
}

func normalizeLanguage(language string) string {
	return strings.ToLower(strings.TrimSpace(language))
}

func actressDisplayTitle(actress models.Actress) string {
	if strings.TrimSpace(actress.JapaneseName) != "" {
		return actress.JapaneseName
	}
	return strings.TrimSpace(strings.TrimSpace(actress.LastName) + " " + strings.TrimSpace(actress.FirstName))
}

func replaceActressName(actress *models.Actress, translated string) {
	translated = strings.TrimSpace(translated)
	if actress == nil || translated == "" {
		return
	}

	if strings.TrimSpace(actress.JapaneseName) != "" || (strings.TrimSpace(actress.FirstName) == "" && strings.TrimSpace(actress.LastName) == "") {
		actress.JapaneseName = translated
		actress.FirstName = ""
		actress.LastName = ""
		return
	}

	actress.FirstName = translated
	actress.LastName = ""
}

const maxTranslationRetries = 3

type translationResult struct {
	Texts  []string
	RawLLM string
}

func (s *Service) translateTexts(ctx context.Context, sourceLang, targetLang string, texts []string) ([]string, error) {
	providerName := normalizeProvider(s.cfg.Provider)
	provider, ok := s.providers[providerName]
	if !ok {
		return nil, fmt.Errorf("unsupported translation provider: %s", s.cfg.Provider)
	}
	return s.translateWithProvider(ctx, provider, sourceLang, targetLang, texts)
}

func (s *Service) translateWithProvider(ctx context.Context, provider TranslatorProvider, sourceLang, targetLang string, texts []string) ([]string, error) {
	var lastResult *translationResult
	var lastErr error
	expectedCount := len(texts)

	for attempt := 1; attempt <= maxTranslationRetries; attempt++ {
		result, err := provider.Translate(ctx, sourceLang, targetLang, texts)

		if err == nil {
			if result == nil {
				err = &translationError{Kind: TranslationErrorProvider, Message: "translation provider returned no result"}
			} else if len(result.Texts) != expectedCount {
				err = &translationError{
					Kind:    TranslationErrorCountMismatch,
					Message: fmt.Sprintf("translation provider returned %d items for %d inputs", len(result.Texts), expectedCount),
				}
			}
		}

		if err == nil && result != nil {
			return result.Texts, nil
		}

		lastResult = result
		lastErr = err

		if attempt < maxTranslationRetries {
			if isRetryableError(err, result) {
				logging.Debugf("Translation: attempt %d/%d failed (%s), retrying...", attempt, maxTranslationRetries, safeErrorDetail(err))
				expBackoff := math.Min(float64(100*time.Millisecond)*math.Pow(2, float64(attempt-1)), float64(2*time.Second))
				s.randMu.Lock()
				sleep := time.Duration(s.rand.Float64() * expBackoff) //nolint:gosec // non-crypto rand is fine for retry jitter
				s.randMu.Unlock()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(sleep):
				}
			} else {
				logging.Debugf("Translation: attempt %d/%d failed with non-retryable error (%s), giving up", attempt, maxTranslationRetries, safeErrorDetail(err))
				break
			}
		}
	}

	if lastResult != nil && lastResult.RawLLM != "" {
		logging.Debugf("Translation: all %d attempts failed (last LLM output length=%d)", maxTranslationRetries, len(lastResult.RawLLM))
	}

	return nil, lastErr
}

func isRetryableError(err error, result *translationResult) bool {
	if err == nil {
		return result != nil && len(result.Texts) == 0 && result.RawLLM != ""
	}

	var te *translationError
	if errors.As(err, &te) {
		switch te.Kind {
		case TranslationErrorCountMismatch, TranslationErrorParse:
			return result != nil && result.RawLLM != ""
		default:
			return false
		}
	}

	return false
}
