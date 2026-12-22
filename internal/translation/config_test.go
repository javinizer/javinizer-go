package translation

import (
	"reflect"
	"testing"

	appconfig "github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

type fieldSpec struct {
	name string
	typ  reflect.Type
}

func typeFor[T any]() reflect.Type { return reflect.TypeFor[T]() }

func assertStructShape(t *testing.T, value any, expected []fieldSpec) {
	t.Helper()
	typ := reflect.TypeOf(value)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		t.Fatalf("expected struct, got %s", typ.Kind())
	}
	if got := typ.NumField(); got != len(expected) {
		t.Fatalf("unexpected field count for %s: got %d want %d", typ.Name(), got, len(expected))
	}
	for i, want := range expected {
		field := typ.Field(i)
		if field.Name != want.name || field.Type != want.typ {
			t.Fatalf("unexpected field %d for %s: got %s %s want %s %s", i, typ.Name(), field.Name, field.Type, want.name, want.typ)
		}
	}
}

func TestConfigShapes(t *testing.T) {
	t.Parallel()

	fieldsSpec := []fieldSpec{
		{"Title", typeFor[bool]()}, {"OriginalTitle", typeFor[bool]()}, {"Description", typeFor[bool]()},
		{"Director", typeFor[bool]()}, {"Maker", typeFor[bool]()}, {"Label", typeFor[bool]()},
		{"Series", typeFor[bool]()}, {"Genres", typeFor[bool]()}, {"Actresses", typeFor[bool]()},
	}
	llmSpec := []fieldSpec{{"BaseURL", typeFor[string]()}, {"APIKey", typeFor[string]()}, {"Model", typeFor[string]()}}
	deepLSpec := []fieldSpec{{"Mode", typeFor[models.DeepLMode]()}, {"BaseURL", typeFor[string]()}, {"APIKey", typeFor[string]()}}
	googleSpec := []fieldSpec{{"Mode", typeFor[models.GoogleMode]()}, {"BaseURL", typeFor[string]()}, {"APIKey", typeFor[string]()}}
	compatSpec := []fieldSpec{
		{"BaseURL", typeFor[string]()}, {"APIKey", typeFor[string]()}, {"Model", typeFor[string]()},
		{"EnableThinking", reflect.TypeFor[*bool]()}, {"BackendType", typeFor[string]()},
	}

	tests := []struct {
		name     string
		value    any
		expected []fieldSpec
	}{
		{"Config", Config{}, []fieldSpec{
			{"Enabled", typeFor[bool]()}, {"Provider", typeFor[string]()}, {"SourceLanguage", typeFor[string]()},
			{"TargetLanguage", typeFor[string]()}, {"TimeoutSeconds", typeFor[int]()},
			{"ApplyToPrimary", typeFor[bool]()}, {"OverwriteExistingTarget", typeFor[bool]()},
			{"Fields", reflect.TypeFor[fieldsConfig]()}, {"OpenAI", reflect.TypeFor[openAIConfig]()},
			{"DeepL", reflect.TypeFor[deepLConfig]()}, {"Google", reflect.TypeFor[googleConfig]()},
			{"OpenAICompatible", reflect.TypeFor[openAICompatibleConfig]()}, {"Anthropic", reflect.TypeFor[anthropicConfig]()},
		}},
		{"fieldsConfig", fieldsConfig{}, fieldsSpec},
		{"openAIConfig", openAIConfig{}, llmSpec},
		{"deepLConfig", deepLConfig{}, deepLSpec},
		{"googleConfig", googleConfig{}, googleSpec},
		{"openAICompatibleConfig", openAICompatibleConfig{}, compatSpec},
		{"anthropicConfig", anthropicConfig{}, llmSpec},
		{"appconfig.TranslationConfig", appconfig.TranslationConfig{}, []fieldSpec{
			{"Enabled", typeFor[bool]()}, {"Provider", typeFor[string]()}, {"SourceLanguage", typeFor[string]()},
			{"TargetLanguage", typeFor[string]()}, {"TimeoutSeconds", typeFor[int]()},
			{"ApplyToPrimary", typeFor[bool]()}, {"OverwriteExistingTarget", typeFor[bool]()},
			{"Fields", reflect.TypeFor[appconfig.TranslationFieldsConfig]()},
			{"OpenAI", reflect.TypeFor[appconfig.OpenAITranslationConfig]()},
			{"DeepL", reflect.TypeFor[appconfig.DeepLTranslationConfig]()},
			{"Google", reflect.TypeFor[appconfig.GoogleTranslationConfig]()},
			{"OpenAICompatible", reflect.TypeFor[appconfig.OpenAICompatibleTranslationConfig]()},
			{"Anthropic", reflect.TypeFor[appconfig.AnthropicTranslationConfig]()},
		}},
		{"appconfig.TranslationFieldsConfig", appconfig.TranslationFieldsConfig{}, fieldsSpec},
		{"appconfig.OpenAITranslationConfig", appconfig.OpenAITranslationConfig{}, llmSpec},
		{"appconfig.DeepLTranslationConfig", appconfig.DeepLTranslationConfig{}, deepLSpec},
		{"appconfig.GoogleTranslationConfig", appconfig.GoogleTranslationConfig{}, googleSpec},
		{"appconfig.OpenAICompatibleTranslationConfig", appconfig.OpenAICompatibleTranslationConfig{}, compatSpec},
		{"appconfig.AnthropicTranslationConfig", appconfig.AnthropicTranslationConfig{}, llmSpec},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertStructShape(t, tc.value, tc.expected)
		})
	}
}

func TestConfigBridgeConstruction(t *testing.T) {
	t.Parallel()
	got := Config{
		Enabled: true, Provider: "openai-compatible", SourceLanguage: "ja", TargetLanguage: "en",
		TimeoutSeconds: 30, ApplyToPrimary: true, OverwriteExistingTarget: true,
		Fields:           fieldsConfig{Title: true, OriginalTitle: true, Description: true, Director: true, Maker: true, Label: true, Series: true, Genres: true, Actresses: true},
		OpenAI:           openAIConfig{BaseURL: "https://api.openai.com/v1", APIKey: "openai-key", Model: "gpt-4o-mini"},
		DeepL:            deepLConfig{Mode: models.DeepLModeFree, BaseURL: "https://api-free.deepl.com", APIKey: "deepl-key"},
		Google:           googleConfig{Mode: models.GoogleModePaid, BaseURL: "https://translation.googleapis.com", APIKey: "google-key"},
		OpenAICompatible: openAICompatibleConfig{BaseURL: "http://localhost:11434/v1", APIKey: "local-key", Model: "llama3.1", EnableThinking: boolPtr(true), BackendType: "llama.cpp"},
		Anthropic:        anthropicConfig{BaseURL: "https://api.anthropic.com", APIKey: "anthropic-key", Model: "claude-sonnet-4-20250514"},
	}
	if !got.Enabled || got.Provider != "openai-compatible" || !got.OpenAICompatible.EffectiveEnableThinking() ||
		!got.Fields.Actresses || got.OpenAI.Model != "gpt-4o-mini" || got.Anthropic.Model != "claude-sonnet-4-20250514" {
		t.Fatalf("unexpected bridge construction: %+v", got)
	}
}
