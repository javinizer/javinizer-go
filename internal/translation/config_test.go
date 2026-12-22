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

func assertStructShape(t *testing.T, v any, want []fieldSpec) {
	t.Helper()
	typ := reflect.TypeOf(v)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || typ.NumField() != len(want) {
		t.Fatalf("unexpected struct shape for %s: kind=%s fields=%d want=%d", typ.Name(), typ.Kind(), typ.NumField(), len(want))
	}
	for i, w := range want {
		f := typ.Field(i)
		if f.Name != w.name || f.Type != w.typ {
			t.Fatalf("unexpected field %d for %s: got %s %s want %s %s", i, typ.Name(), f.Name, f.Type, w.name, w.typ)
		}
	}
}

func TestConfigShapesAndBridge(t *testing.T) {
	t.Parallel()
	b, s, i := reflect.TypeFor[bool](), reflect.TypeFor[string](), reflect.TypeFor[int]()
	fieldsSpec := []fieldSpec{{"Title", b}, {"OriginalTitle", b}, {"Description", b}, {"Director", b}, {"Maker", b}, {"Label", b}, {"Series", b}, {"Genres", b}, {"Actresses", b}}
	llmSpec := []fieldSpec{{"BaseURL", s}, {"APIKey", s}, {"Model", s}}
	deepLSpec := []fieldSpec{{"Mode", reflect.TypeFor[models.DeepLMode]()}, {"BaseURL", s}, {"APIKey", s}}
	googleSpec := []fieldSpec{{"Mode", reflect.TypeFor[models.GoogleMode]()}, {"BaseURL", s}, {"APIKey", s}}
	compatSpec := []fieldSpec{{"BaseURL", s}, {"APIKey", s}, {"Model", s}, {"EnableThinking", reflect.TypeFor[*bool]()}, {"BackendType", s}}
	top := func(f, o, d, g, c, a reflect.Type) []fieldSpec {
		return []fieldSpec{
			{"Enabled", b}, {"Provider", s}, {"SourceLanguage", s}, {"TargetLanguage", s}, {"TimeoutSeconds", i},
			{"ApplyToPrimary", b}, {"OverwriteExistingTarget", b},
			{"Fields", f}, {"OpenAI", o}, {"DeepL", d}, {"Google", g}, {"OpenAICompatible", c}, {"Anthropic", a},
		}
	}
	for _, tc := range []struct {
		v    any
		want []fieldSpec
	}{
		{Config{}, top(reflect.TypeFor[fieldsConfig](), reflect.TypeFor[openAIConfig](), reflect.TypeFor[deepLConfig](), reflect.TypeFor[googleConfig](), reflect.TypeFor[openAICompatibleConfig](), reflect.TypeFor[anthropicConfig]())},
		{fieldsConfig{}, fieldsSpec}, {openAIConfig{}, llmSpec}, {deepLConfig{}, deepLSpec}, {googleConfig{}, googleSpec}, {openAICompatibleConfig{}, compatSpec}, {anthropicConfig{}, llmSpec},
		{appconfig.TranslationConfig{}, top(reflect.TypeFor[appconfig.TranslationFieldsConfig](), reflect.TypeFor[appconfig.OpenAITranslationConfig](), reflect.TypeFor[appconfig.DeepLTranslationConfig](), reflect.TypeFor[appconfig.GoogleTranslationConfig](), reflect.TypeFor[appconfig.OpenAICompatibleTranslationConfig](), reflect.TypeFor[appconfig.AnthropicTranslationConfig]())},
		{appconfig.TranslationFieldsConfig{}, fieldsSpec}, {appconfig.OpenAITranslationConfig{}, llmSpec}, {appconfig.DeepLTranslationConfig{}, deepLSpec}, {appconfig.GoogleTranslationConfig{}, googleSpec}, {appconfig.OpenAICompatibleTranslationConfig{}, compatSpec}, {appconfig.AnthropicTranslationConfig{}, llmSpec},
	} {
		assertStructShape(t, tc.v, tc.want)
	}

	got := Config{
		Enabled: true, Provider: "openai-compatible", SourceLanguage: "ja", TargetLanguage: "en", TimeoutSeconds: 30, ApplyToPrimary: true, OverwriteExistingTarget: true,
		Fields:           fieldsConfig{Title: true, OriginalTitle: true, Description: true, Director: true, Maker: true, Label: true, Series: true, Genres: true, Actresses: true},
		OpenAI:           openAIConfig{BaseURL: "https://api.openai.com/v1", APIKey: "openai-key", Model: "gpt-4o-mini"},
		DeepL:            deepLConfig{Mode: models.DeepLModeFree, BaseURL: "https://api-free.deepl.com", APIKey: "deepl-key"},
		Google:           googleConfig{Mode: models.GoogleModePaid, BaseURL: "https://translation.googleapis.com", APIKey: "google-key"},
		OpenAICompatible: openAICompatibleConfig{BaseURL: "http://localhost:11434/v1", APIKey: "local-key", Model: "llama3.1", EnableThinking: boolPtr(true), BackendType: "llama.cpp"},
		Anthropic:        anthropicConfig{BaseURL: "https://api.anthropic.com", APIKey: "anthropic-key", Model: "claude-sonnet-4-20250514"},
	}
	if !got.Enabled || got.Provider != "openai-compatible" || !got.OpenAICompatible.EffectiveEnableThinking() || !got.Fields.Actresses || got.OpenAI.Model != "gpt-4o-mini" || got.Anthropic.Model != "claude-sonnet-4-20250514" {
		t.Fatalf("unexpected bridge construction: %+v", got)
	}
}
