package config

import (
	"encoding/json"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// NewTestScraperConfigResolverInterface creates a models.ScraperConfigResolverInterface for testing.
func NewTestScraperConfigResolverInterface() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{
		registered: map[string]bool{
			"r18dev": true, "dmm": true, "libredmm": true, "mgstage": true,
			"javlibrary": true, "javdb": true, "javbus": true, "jav321": true,
			"tokyohot": true, "aventertainment": true, "dlgetchu": true,
			"caribbeancom": true, "fc2": true, "javstash": true,
		},
		defaults: map[string]models.ScraperSettings{
			"r18dev":          {Enabled: true, Language: "en", UserAgent: DefaultUserAgent, RespectRetryAfter: boolPtr(true)},
			"dmm":             {Enabled: false},
			"libredmm":        {Enabled: false, RateLimit: 1000, BaseURL: "https://www.libredmm.com"},
			"mgstage":         {Enabled: false, RateLimit: 1000},
			"javlibrary":      {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "http://www.javlibrary.com"},
			"javdb":           {Enabled: false, RateLimit: 1000, BaseURL: "https://javdb.com"},
			"javbus":          {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.javbus.com"},
			"jav321":          {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://jp.jav321.com"},
			"tokyohot":        {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.tokyo-hot.com"},
			"aventertainment": {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "https://www.aventertainments.com"},
			"dlgetchu":        {Enabled: false, RateLimit: 1000, BaseURL: "http://dl.getchu.com"},
			"caribbeancom":    {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.caribbeancom.com"},
			"fc2":             {Enabled: false, RateLimit: 1000, BaseURL: "https://adult.contents.fc2.com"},
			"javstash":        {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "https://javstash.org/graphql"},
		},
		priorities: map[string]int{
			"r18dev": 100, "libredmm": 95, "dmm": 90, "javlibrary": 80,
			"javdb": 75, "javbus": 70, "jav321": 65, "mgstage": 55,
			"tokyohot": 50, "aventertainment": 45, "caribbeancom": 40,
			"dlgetchu": 40, "fc2": 35, "javstash": 10,
		},
	}
}

type staticTestConfigResolver struct {
	registered map[string]bool
	defaults   map[string]models.ScraperSettings
	priorities map[string]int
}

func (r *staticTestConfigResolver) IsRegistered(name string) bool {
	return r.registered[name]
}

func (r *staticTestConfigResolver) GetAllDefaults() map[string]models.ScraperSettings {
	result := make(map[string]models.ScraperSettings, len(r.defaults))
	for k, v := range r.defaults {
		result[k] = v
	}
	return result
}

func (r *staticTestConfigResolver) GetValidateFn(name string) func(*models.ScraperSettings) error {
	return nil
}

func enabledDefaultsForTest() map[string]models.ScraperSettings {
	return map[string]models.ScraperSettings{
		"r18dev": {Enabled: true, Language: "en"},
		"dmm":    {Enabled: false},
	}
}

func newEnabledResolver() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{
		registered: map[string]bool{"r18dev": true, "dmm": true},
		defaults:   enabledDefaultsForTest(),
	}
}

func TestScraperSettingsJSONDecode_OmittedEnabledInheritsFalseDefault(t *testing.T) {
	t.Parallel()

	input := `{"dmm":{"rate_limit":250}}`
	var sc ScrapersConfig
	sc.resolver = newEnabledResolver()
	require.NoError(t, json.Unmarshal([]byte(input), &sc))

	require.NoError(t, sc.Finalize(newEnabledResolver()))
	resolved := sc.ResolvedSettings("dmm")
	assert.False(t, resolved.Enabled, "omitted enabled must inherit default false")
	assert.Equal(t, 250, resolved.RateLimit)
}

func TestNumericPresenceRejectsUnknownAndInvalidAliases(t *testing.T) {
	for _, input := range []string{`{"r18dev":{"unknown":0}}`, `{"r18dev":{"request_delay":0,"unknown":0}}`, `{"r18dev":{"request_delay":"bad"}}`, `{"r18dev":{"max_retries":[]}}`} {
		var sc ScrapersConfig
		require.Error(t, json.Unmarshal([]byte(input), &sc))
	}
	for _, input := range []string{"r18dev: {request_delay: bad}", "r18dev: {max_retries: []}", "r18dev: {rate_limit: 0, unknown: 0}"} {
		var sc ScrapersConfig
		require.Error(t, yaml.Unmarshal([]byte(input), &sc))
	}
}

func TestFinalize_NilResolver(t *testing.T) {
	sc := &ScrapersConfig{}
	err := sc.Finalize(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil resolver")
}

func TestUnmarshalYAML_Deep_NilNode(t *testing.T) {
	sc := &ScrapersConfig{}
	require.NoError(t, sc.UnmarshalYAML(nil))
	assert.NotNil(t, sc.Overrides)
}

func TestUnmarshalYAML_Deep_InvalidProxyYAML(t *testing.T) {
	input := `
proxy:
  enabled: "not_a_bool"
`
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte(input), &sc)
	assert.Error(t, err)
}

func TestScrapersConfig_DefaultEnabled(t *testing.T) {
	sc := &ScrapersConfig{}
	sc.resolver = newEnabledResolver()
	assert.True(t, sc.defaultEnabled("r18dev"))
	assert.False(t, sc.defaultEnabled("dmm"))
	assert.False(t, sc.defaultEnabled("ghost"))
}

func TestApplyOverride_NoOptsIsNoOp(t *testing.T) {
	sc := &ScrapersConfig{Overrides: nil}
	sc.ApplyOverride("dmm")
	assert.Nil(t, sc.Overrides)
}

func TestApplyOverride_WithOptsAppliesThem(t *testing.T) {
	sc := &ScrapersConfig{}
	sc.ApplyOverride("dmm", func(s *models.ScraperSettings) {
		s.Enabled = true
		s.Language = "ja"
	})
	require.NotNil(t, sc.Overrides["dmm"])
	assert.True(t, sc.Overrides["dmm"].Enabled)
	assert.Equal(t, "ja", sc.Overrides["dmm"].Language)
}

func TestUserOverride_EntryAbsent(t *testing.T) {
	sc := &ScrapersConfig{Overrides: map[string]*models.ScraperSettings{}}
	got, ok := sc.UserOverride("dmm")
	assert.False(t, ok)
	assert.Nil(t, got)
}

func TestUserOverride_NilMap(t *testing.T) {
	sc := &ScrapersConfig{Overrides: nil}
	got, ok := sc.UserOverride("dmm")
	assert.False(t, ok)
	assert.Nil(t, got)
}

func TestResolvedSettings_NilResolverAbsentOverrideReturnsEmpty(t *testing.T) {
	sc := &ScrapersConfig{Overrides: map[string]*models.ScraperSettings{}}
	resolved := sc.ResolvedSettings("dmm")
	assert.Equal(t, models.ScraperSettings{}, resolved)
}

func TestResolvedSettings_ResolverUnknownScraperReturnsEmpty(t *testing.T) {
	resolver := &staticTestConfigResolver{
		registered: map[string]bool{},
		defaults:   map[string]models.ScraperSettings{},
	}
	sc := &ScrapersConfig{}
	require.NoError(t, sc.Finalize(resolver))
	resolved := sc.ResolvedSettings("doesnotexist")
	assert.Equal(t, models.ScraperSettings{}, resolved)
}

func TestResolvedSettings_ResolverUnknownScraperButUserOverrideReturnsClone(t *testing.T) {
	resolver := &staticTestConfigResolver{
		registered: map[string]bool{},
		defaults:   map[string]models.ScraperSettings{},
	}
	over := &models.ScraperSettings{Enabled: true}
	sc := &ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"custom": over}}
	require.NoError(t, sc.Finalize(resolver))
	resolved := sc.ResolvedSettings("custom")
	assert.True(t, resolved.Enabled)
}

func TestUnmarshalYAML_TimeoutSecondsDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("timeout_seconds: not-an-int\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout_seconds")
}

func TestUnmarshalYAML_RequestTimeoutSecondsDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("request_timeout_seconds: not-an-int\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "request_timeout_seconds")
}

func TestUnmarshalYAML_PriorityEmptyScalar(t *testing.T) {
	var sc ScrapersConfig
	require.NoError(t, yaml.Unmarshal([]byte("priority: \"\"\n"), &sc))
	assert.Nil(t, sc.Priority)
}

func TestUnmarshalYAML_PriorityDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("priority:\n  - foo: bar\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "priority")
}

func TestUnmarshalYAML_FlareSolverrDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("flaresolverr:\n  enabled: \"definitely-not-a-bool\"\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "flaresolverr")
}

func TestUnmarshalYAML_ScrapeActressDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("scrape_actress: not-a-bool\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scrape_actress")
}

func TestUnmarshalYAML_BrowserDecodeError(t *testing.T) {
	var sc ScrapersConfig
	err := yaml.Unmarshal([]byte("browser:\n  timeout: not-an-int\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "browser")
}

func TestUnmarshalYAML_ScraperEntryEmptyMapping(t *testing.T) {
	var sc ScrapersConfig
	require.NoError(t, yaml.Unmarshal([]byte("r18dev: {}\n"), &sc))
	assert.Nil(t, sc.Overrides["r18dev"])
}

func TestUnmarshalYAML_ScraperEntryNull(t *testing.T) {
	var sc ScrapersConfig
	require.NoError(t, yaml.Unmarshal([]byte("r18dev: null\n"), &sc))
	assert.Nil(t, sc.Overrides["r18dev"])
}

func TestUnmarshalYAML_UnknownScraperNameWithResolver(t *testing.T) {
	resolver := &staticTestConfigResolver{registered: map[string]bool{"r18dev": true}}
	var sc ScrapersConfig
	sc.resolver = resolver
	err := yaml.Unmarshal([]byte("mystery_scraper:\n  enabled: true\n"), &sc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown scraper")
}

func TestValidateYAMLScraperKeys_NonMappingNoOp(t *testing.T) {
	sc := &ScrapersConfig{}
	assert.NoError(t, sc.validateYAMLScraperKeys("r18dev", &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
}

func TestScraperYAMLHasEnabledKey(t *testing.T) {
	assert.False(t, scraperYAMLHasEnabledKey(nil))
	assert.False(t, scraperYAMLHasEnabledKey(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
	assert.True(t, scraperYAMLHasEnabledKey(&yaml.Node{
		Kind: yaml.MappingNode,
		Content: []*yaml.Node{
			{Value: "enabled"},
			{Value: "true"},
		},
	}))
	assert.False(t, scraperYAMLHasEnabledKey(&yaml.Node{
		Kind: yaml.MappingNode,
		Content: []*yaml.Node{
			{Value: "rate_limit"},
			{Value: "500"},
		},
	}))
}
