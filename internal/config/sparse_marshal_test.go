package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func mustParseYAML(t *testing.T, data string) *yaml.Node {
	t.Helper()
	doc, err := parseYAMLDocument([]byte(data))
	require.NoError(t, err)
	return doc
}

func schemaDoc(t *testing.T) *yaml.Node {
	t.Helper()
	doc, err := configToYAMLDocument(DefaultConfig(nil, nil))
	require.NoError(t, err)
	return doc
}

func TestReconcileSparse_SourceOnlyKeyAdded(t *testing.T) {
	dst := mustParseYAML(t, "ui:\n    theme: dark\n")
	sparse := mustParseYAML(t, "config_version: 3\n")

	reconcileSparse(dst, sparse, schemaDoc(t), nil)

	root := mappingRoot(dst)
	require.NotNil(t, root)
	idx := findMappingValueIndex(root, "config_version")
	require.NotEqual(t, -1, idx)
	assert.Equal(t, "3", root.Content[idx].Value)
	assert.NotEqual(t, -1, findMappingValueIndex(root, "ui"))
}

func TestDiffYAMLDocuments_EmptyMappingSkipped(t *testing.T) {
	actual := mustParseYAML(t, "scrapers: {}\nconfig_version: 3\n")
	defaults := mustParseYAML(t, "scrapers:\n    request_timeout_seconds: 30\nconfig_version: 3\n")
	out := &yaml.Node{Kind: yaml.MappingNode}

	diffMappings(mappingRoot(actual), mappingRoot(defaults), out, "")

	assert.Equal(t, -1, findMappingValueIndex(out, "scrapers"))
}

func TestDiffYAMLDocuments_NilActualReturnsNil(t *testing.T) {
	doc, err := diffYAMLDocumentsWith(nil, nil, configToYAMLDocument)
	require.NoError(t, err)
	assert.Nil(t, doc)
}

func TestNodesEqual_BothNil(t *testing.T) {
	assert.True(t, nodesEqual(nil, nil))
}

func TestReconcileMappings_NilNodes(t *testing.T) {
	out := &yaml.Node{Kind: yaml.MappingNode}
	reconcileMappings(nil, nil, nil, nil, "")
	assert.Equal(t, 0, len(out.Content))

	dst := &yaml.Node{Kind: yaml.MappingNode}
	reconcileMappings(dst, nil, nil, nil, "")
	assert.Equal(t, 0, len(dst.Content))
}

func TestReconcileSparse_NilRootsNoPanic(t *testing.T) {
	reconcileSparse(nil, nil, nil, nil)
	reconcileSparse(&yaml.Node{Kind: yaml.DocumentNode}, nil, nil, nil)
}

func TestMappingRoot_NonMappingReturnsNil(t *testing.T) {
	assert.Nil(t, mappingRoot(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
	assert.Nil(t, mappingRoot(&yaml.Node{Kind: yaml.SequenceNode}))
	assert.Nil(t, mappingRoot(&yaml.Node{Kind: yaml.DocumentNode, Content: nil}))
	root := mappingRoot(mustParseYAML(t, "foo: bar\n"))
	require.NotNil(t, root)
	assert.Equal(t, yaml.MappingNode, root.Kind)
	// Top-level MappingNode (not wrapped in a DocumentNode).
	bareMap := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "k"},
		{Kind: yaml.ScalarNode, Value: "v"},
	}}
	assert.Same(t, bareMap, mappingRoot(bareMap))
}

func TestDiffMappings_NilOrNonMappingActualNoOp(t *testing.T) {
	out := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(nil, mustParseYAML(t, "foo: bar\n"), out, "")
	assert.Equal(t, 0, len(out.Content))

	diffMappings(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}, mustParseYAML(t, "foo: bar\n"), out, "")
	assert.Equal(t, 0, len(out.Content))
}

func TestDiffMappings_DuplicateKeyEmittedOnce(t *testing.T) {
	actual := mustParseYAML(t, "foo: 1\nfoo: 2\n")
	defaults := mustParseYAML(t, "foo: 9\n")
	out := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(mappingRoot(actual), mappingRoot(defaults), out, "")
	count := 0
	for i := 0; i+1 < len(out.Content); i += 2 {
		if out.Content[i].Value == "foo" {
			count++
		}
	}
	assert.Equal(t, 1, count)
}

func TestDiffMappings_DefaultAlwaysEmitKeyMissingInActualSkipped(t *testing.T) {
	actual := mustParseYAML(t, "foo: bar\n")
	defaults := mustParseYAML(t, "config_version: 3\nfoo: bar\n")
	out := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(mappingRoot(actual), mappingRoot(defaults), out, "")
	// config_version is always-emit and missing from actual → skipped (no null).
	assert.Equal(t, -1, findMappingValueIndex(out, "config_version"))
}

func TestIndexKeys_NilOrNonMapping(t *testing.T) {
	assert.Equal(t, 0, len(indexKeys(nil)))
	assert.Equal(t, 0, len(indexKeys(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"})))
}

func TestReconcileSparse_NullMarkerPerScraperProxyProfileDeleted(t *testing.T) {
	t.Parallel()

	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 3",
		"scrapers:",
		"    r18dev:",
		"        proxy:",
		"            profiles:",
		"                seed:",
		"                    url: http://seed",
		"                extra:",
		"                    url: http://extra",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	scraperDefaults := map[string]models.ScraperSettings{
		"r18dev": {
			Proxy: &models.ProxyConfig{
				Profiles: map[string]models.ProxyProfile{
					"seed":  {URL: ""},
					"extra": {URL: ""},
				},
			},
		},
	}
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {
			Proxy: &models.ProxyConfig{
				Profiles: map[string]models.ProxyProfile{"seed": {URL: "http://seed"}},
			},
		},
	}
	ctx, err := BuildSparseSaveContextWithScrapers([]string{"r18dev"}, scraperDefaults)
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	result := string(got)
	assert.Contains(t, result, "http://seed", "retained seeded per-scraper profile must remain")
	assert.NotContains(t, result, "extra:", "removed per-scraper profile must be deleted")
	assert.NotContains(t, result, "extra: null", "removed built-in default per-scraper profile must not be emitted as null")
}

func TestReconcileMappings_NonMappingDestinationStripsFreeFormNulls(t *testing.T) {
	t.Parallel()

	dst := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	src := mustParseYAML(t, "main:\n    url: http://main\nbackup: null\ncustom:\n    url: http://custom\n")
	reconcileMappings(dst, mappingRoot(src), nil, nil, "scrapers.proxy.profiles")

	require.Equal(t, yaml.MappingNode, dst.Kind)
	assert.NotEqual(t, -1, findMappingValueIndex(dst, "main"))
	assert.NotEqual(t, -1, findMappingValueIndex(dst, "custom"))
	assert.Equal(t, -1, findMappingValueIndex(dst, "backup"))
}

func TestReconcileMappings_SourceAuthoritativeFreeFormNullEntryDropped(t *testing.T) {
	t.Parallel()

	dstDoc, err := parseYAMLDocument([]byte("a: one\nb: two\n"))
	require.NoError(t, err)
	srcDoc, err := parseYAMLDocument([]byte("a: null\nb: updated\n"))
	require.NoError(t, err)

	reconcileMappings(mappingRoot(dstDoc), mappingRoot(srcDoc), nil, nil, "scrapers.dmm.cookies")

	out, err := yaml.Marshal(dstDoc)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "a:")
	assert.Contains(t, string(out), "b: updated")
}

func TestConfig_RedactThenMarshal_OmittedEnabledExposesEffectiveDefaultTrue(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {RateLimit: 500},
	}
	cfg.Scrapers.Overrides["r18dev"].SetEnabledPresence(false)
	require.NoError(t, cfg.Scrapers.Finalize(newEnabledResolver()))

	redacted := cfg.Redact()
	require.NotNil(t, redacted)

	data, err := json.Marshal(redacted)
	require.NoError(t, err)

	raw := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(data, &raw))
	var scrapers map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw["scrapers"], &scrapers))
	r18, ok := scrapers["r18dev"]
	require.True(t, ok, "r18dev override must be present in API config output")
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(r18, &fields))
	assert.JSONEq(t, "true", string(fields["enabled"]), "API config output must expose effective default true for omitted enabled")
	assert.JSONEq(t, "500", string(fields["rate_limit"]))

	override := cfg.Scrapers.Overrides["r18dev"]
	require.NotNil(t, override)
	assert.False(t, override.Enabled, "stored override must not be mutated by marshal")
}

func TestReconcileSparse_RemovedCustomProxyProfileDeleted(t *testing.T) {
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 3",
		"scrapers:",
		"    proxy:",
		"        profiles:",
		"            main:",
		"                url: http://main",
		"            custom:",
		"                url: http://custom",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
		"main": {URL: "http://main"},
	}
	ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "custom:", "removed custom proxy profile must be deleted from disk")
	assert.Contains(t, string(got), "main:", "retained profile must remain")
}

func TestReconcileSparse_RemovedDownloadProxyProfileDeleted(t *testing.T) {
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 3",
		"output:",
		"    download_proxy:",
		"        profiles:",
		"            main:",
		"                url: http://dl-main",
		"            custom-dl:",
		"                url: http://dl-custom",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	cfg := DefaultConfig(nil, nil)
	cfg.Output.Download.DownloadProxy.Profiles = map[string]models.ProxyProfile{
		"main": {URL: "http://dl-main"},
	}
	ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "custom-dl:", "removed download proxy profile must be deleted from disk")
	assert.Contains(t, string(got), "main:", "retained download profile must remain")
}

func TestReconcileSparse_RemovedPerScraperProxyProfileDeleted(t *testing.T) {
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 3",
		"scrapers:",
		"    r18dev:",
		"        proxy:",
		"            profiles:",
		"                main:",
		"                    url: http://scraper-main",
		"                custom-scraper:",
		"                    url: http://scraper-custom",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {
			Proxy: &models.ProxyConfig{
				Profiles: map[string]models.ProxyProfile{
					"main": {URL: "http://scraper-main"},
				},
			},
		},
	}
	ctx, err := BuildSparseSaveContextWithScrapers([]string{"r18dev"}, scraperDefaultsForTest())
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "custom-scraper:", "removed per-scraper proxy profile must be deleted from disk")
	assert.Contains(t, string(got), "scraper-main", "retained per-scraper profile url must remain")
}

func TestReconcileSparse_RemovedPerScraperDownloadProxyProfileDeleted(t *testing.T) {
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 3",
		"scrapers:",
		"    r18dev:",
		"        download_proxy:",
		"            profiles:",
		"                main:",
		"                    url: http://dl-scraper-main",
		"                custom-dl-scraper:",
		"                    url: http://dl-scraper-custom",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {
			DownloadProxy: &models.ProxyConfig{
				Profiles: map[string]models.ProxyProfile{
					"main": {URL: "http://dl-scraper-main"},
				},
			},
		},
	}
	ctx, err := BuildSparseSaveContextWithScrapers([]string{"r18dev"}, scraperDefaultsForTest())
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "custom-dl-scraper:", "removed per-scraper download proxy profile must be deleted from disk")
	assert.Contains(t, string(got), "dl-scraper-main", "retained per-scraper download profile url must remain")
}

func TestReconcileSparse_UnknownKeysStillPreservedWithProxyProfileDeletion(t *testing.T) {
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	initial := strings.Join([]string{
		"config_version: 2",
		"my_custom_key: custom_value",
		"scrapers:",
		"    proxy:",
		"        profiles:",
		"            main:",
		"                url: http://main",
		"            gone:",
		"                url: http://gone",
	}, "\n")
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(initial), 0o644))

	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
		"main": {URL: "http://main"},
	}
	ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))

	got, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	assert.Contains(t, string(got), "my_custom_key: custom_value", "unrelated unknown top-level key must be preserved")
	assert.NotContains(t, string(got), "gone:", "removed custom proxy profile must still be deleted")
}

func TestScrapersConfig_MarshalJSON_SkipsNilAndUnknownOverrides(t *testing.T) {
	t.Parallel()

	sc := ScrapersConfig{Overrides: map[string]*models.ScraperSettings{
		"nil":    nil,
		"custom": {Enabled: true},
	}}
	sc.resolver = newEnabledResolver()
	data, err := json.Marshal(&sc)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw, "nil")
	assert.Contains(t, raw, "custom")
}

func TestEffectiveOverrideForMarshal_NilSettings(t *testing.T) {
	assert.Nil(t, (&ScrapersConfig{}).effectiveOverrideForMarshal("r18dev", nil, nil))
}

func TestSaveSparse_ProxyProfilesRoundTripPreservesDefaultEmptyProfiles(t *testing.T) {
	t.Parallel()

	t.Run("adding custom profile keeps empty default main profile loadable", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Profiles["work"] = models.ProxyProfile{URL: "http://127.0.0.1:8080"}

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		_, err = Prepare(loaded)
		require.NoError(t, err, "reloaded config must pass Prepare without unknown default_profile error")
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "main")
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "backup")
		assert.Equal(t, "http://127.0.0.1:8080", loaded.Scrapers.Proxy.Profiles["work"].URL)
	})

	t.Run("deleting backup while keeping empty default main preserves main", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		delete(cfg.Scrapers.Proxy.Profiles, "backup")

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		_, err = Prepare(loaded)
		require.NoError(t, err)
		assert.Contains(t, loaded.Scrapers.Proxy.Profiles, "main")
		assert.NotContains(t, loaded.Scrapers.Proxy.Profiles, "backup")
	})

	t.Run("clearing all profiles persists empty map instead of resurrecting defaults", func(t *testing.T) {
		t.Parallel()
		fs := afero.NewMemMapFs()
		cs := NewConfigStorage(fs, func(string) (func(), error) { return func() {}, nil })
		cfgPath := filepath.Join("/cfg", "config.yaml")

		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.DefaultProfile = ""
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{}

		require.NoError(t, cs.SaveSparse(cfg, cfgPath, SparseSaveContext{}))

		loaded, err := cs.Load(cfgPath)
		require.NoError(t, err)
		assert.Empty(t, loaded.Scrapers.Proxy.Profiles)
	})
}

func scraperDefaultsForTest() map[string]models.ScraperSettings {
	return map[string]models.ScraperSettings{
		"r18dev":   {Enabled: true, Language: "en", UserAgent: DefaultUserAgent, RespectRetryAfter: boolPtr(true)},
		"dmm":      {Enabled: false},
		"javdb":    {Enabled: false, RateLimit: 1000, BaseURL: "https://javdb.com"},
		"libredmm": {Enabled: false, RateLimit: 1000, BaseURL: "https://www.libredmm.com"},
	}
}

func scraperNamesForTest() []string {
	return []string{"r18dev", "dmm", "javdb", "libredmm"}
}

func saveSparseScraperConfig(t *testing.T, cfg *Config) (*ConfigStorage, string) {
	t.Helper()
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	ctx, err := BuildSparseSaveContextWithScrapers(scraperNamesForTest(), scraperDefaultsForTest())
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))
	return cs, path
}

func readPersistedScraperYAML(t *testing.T, cs *ConfigStorage, path string) string {
	t.Helper()
	data, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	return string(data)
}

func TestSaveSparseScraperDefaults_UnregisteredScraperPreserved(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"customscraper": {Enabled: true, Language: "ja"},
	}

	cs, path := saveSparseScraperConfig(t, cfg)
	got := readPersistedScraperYAML(t, cs, path)

	assert.Contains(t, got, "customscraper:")
}

func TestResolveScraperOverridesForDiff_NilDefaultsOverridesSeeded(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": {Enabled: false},
	}
	defaults := DefaultConfig(nil, nil)
	defaults.Scrapers.Overrides = nil

	diffCfg, seeded := resolveScraperOverridesForDiff(cfg, defaults, scraperDefaultsForTest())

	require.NotNil(t, seeded.Scrapers.Overrides)
	assert.Nil(t, defaults.Scrapers.Overrides)
	assert.Equal(t, "", cfg.Scrapers.Overrides["r18dev"].Language)

	expected := scraperDefaultsForTest()["r18dev"]
	seededR18 := seeded.Scrapers.Overrides["r18dev"]
	require.NotNil(t, seededR18)
	assert.Equal(t, expected, *seededR18)

	resolvedR18 := diffCfg.Scrapers.Overrides["r18dev"]
	require.NotNil(t, resolvedR18)
	assert.False(t, resolvedR18.Enabled)
	assert.Equal(t, "en", resolvedR18.Language)
	assert.Equal(t, DefaultUserAgent, resolvedR18.UserAgent)
	require.NotNil(t, resolvedR18.RespectRetryAfter)
	assert.True(t, *resolvedR18.RespectRetryAfter)
}
