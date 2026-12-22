package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func priorityValueAt(t *testing.T, doc *yaml.Node, key string) (any, bool) {
	t.Helper()
	prio := navigateToMapping(doc, "metadata", "priority")
	if prio == nil || prio.Kind != yaml.MappingNode {
		return nil, false
	}
	idx := findMappingValueIndex(prio, key)
	if idx == -1 {
		return nil, false
	}
	var out any
	require.NoError(t, prio.Content[idx].Decode(&out))
	return out, true
}

func TestSparseMarshal_YAMLNodesAndDiff(t *testing.T) {
	schemaDoc, err := configToYAMLDocument(DefaultConfig(nil, nil))
	require.NoError(t, err)

	dst := mustParseYAML(t, "ui:\n    theme: dark\n")
	reconcileSparse(dst, mustParseYAML(t, "config_version: 3\n"), schemaDoc, nil)
	root := mappingRoot(dst)
	require.NotNil(t, root)
	assert.True(t, root.Content[findMappingValueIndex(root, "config_version")].Value == "3" && findMappingValueIndex(root, "ui") != -1)

	out := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(mappingRoot(mustParseYAML(t, "scrapers: {}\nconfig_version: 3\n")), mappingRoot(mustParseYAML(t, "scrapers:\n    request_timeout_seconds: 30\nconfig_version: 3\n")), out, "")
	assert.Equal(t, -1, findMappingValueIndex(out, "scrapers"))

	doc, err := diffYAMLDocumentsWith(nil, nil, configToYAMLDocument)
	require.NoError(t, err)
	assert.True(t, doc == nil && nodesEqual(nil, nil))
	assert.False(t, nodesEqual(&yaml.Node{Kind: yaml.AliasNode}, &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
	assert.False(t, nodesEqual(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}, &yaml.Node{Kind: yaml.AliasNode}))

	reconcileMappings(nil, nil, nil, nil, "")
	reconcileMappings(&yaml.Node{Kind: yaml.MappingNode}, nil, nil, nil, "")
	reconcileSparse(nil, nil, nil, nil)
	reconcileSparse(&yaml.Node{Kind: yaml.DocumentNode}, nil, nil, nil)
	assert.True(t, mappingRoot(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}) == nil && mappingRoot(&yaml.Node{Kind: yaml.SequenceNode}) == nil && mappingRoot(&yaml.Node{Kind: yaml.DocumentNode}) == nil)
	bareMap := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "k"}, {Kind: yaml.ScalarNode, Value: "v"}}}
	assert.Same(t, bareMap, mappingRoot(bareMap))

	diffOut := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(nil, mustParseYAML(t, "foo: bar\n"), diffOut, "")
	diffMappings(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}, mustParseYAML(t, "foo: bar\n"), diffOut, "")
	assert.Empty(t, diffOut.Content)

	dupOut := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(mappingRoot(mustParseYAML(t, "foo: 1\nfoo: 2\n")), mappingRoot(mustParseYAML(t, "foo: 9\n")), dupOut, "")
	cnt := 0
	for i := 0; i+1 < len(dupOut.Content); i += 2 {
		if dupOut.Content[i].Value == "foo" {
			cnt++
		}
	}
	assert.Equal(t, 1, cnt)

	skipOut := &yaml.Node{Kind: yaml.MappingNode}
	diffMappings(mappingRoot(mustParseYAML(t, "foo: bar\n")), mappingRoot(mustParseYAML(t, "config_version: 3\nfoo: bar\n")), skipOut, "")
	assert.Equal(t, -1, findMappingValueIndex(skipOut, "config_version"))
	assert.True(t, len(indexKeys(nil)) == 0 && len(indexKeys(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"})) == 0)

	nonMapDst := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	reconcileMappings(nonMapDst, mappingRoot(mustParseYAML(t, "main:\n    url: http://main\nbackup: null\ncustom:\n    url: http://custom\n")), nil, nil, "scrapers.proxy.profiles")
	assert.True(t, nonMapDst.Kind == yaml.MappingNode && findMappingValueIndex(nonMapDst, "main") != -1 && findMappingValueIndex(nonMapDst, "custom") != -1 && findMappingValueIndex(nonMapDst, "backup") == -1)

	cookieDst := mustParseYAML(t, "a: one\nb: two\n")
	reconcileMappings(mappingRoot(cookieDst), mappingRoot(mustParseYAML(t, "a: null\nb: updated\n")), nil, nil, "scrapers.dmm.cookies")
	cb, err := yaml.Marshal(cookieDst)
	require.NoError(t, err)
	assert.True(t, !strings.Contains(string(cb), "a:") && strings.Contains(string(cb), "b: updated"))
}

func TestSparseSave_AndErrors(t *testing.T) {
	_, err := BuildSparseSaveContextWithNames([]string{"user_agent"})
	require.ErrorContains(t, err, "collides with static config key")
	_, err = BuildSparseSaveContextWithNames([]string{"priority"})
	require.Error(t, err)

	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Level = "debug"
	require.NoError(t, SaveSparse(cfg, path, BuildSparseSaveContext()))
	loaded, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "debug", loaded.Logging.Level)

	t.Run("r18dev dump validation and sparse save", func(t *testing.T) {
		c := DefaultConfig(nil, nil)
		require.True(t, c.Metadata.R18DevDump.LookupStrategy == "balanced" && c.Metadata.R18DevDump.MaxAgeDays == 0)
		for _, tc := range []struct {
			strategy string
			age      int
			invalid  string
		}{{"", 0, ""}, {"balanced", 1, ""}, {"legacy", 0, ""}, {"unknown", 0, "lookup_strategy"}, {"balanced", -1, "max_age_days"}} {
			c.Metadata.R18DevDump.LookupStrategy, c.Metadata.R18DevDump.MaxAgeDays = tc.strategy, tc.age
			if tc.invalid == "" {
				require.NoError(t, c.Validate())
			} else {
				require.ErrorContains(t, c.Validate(), "metadata.r18dev_dump."+tc.invalid)
			}
		}
		cs := newMemStorage()
		c.Metadata.R18DevDump.LookupStrategy, c.Metadata.R18DevDump.MaxAgeDays = "legacy", 30
		require.NoError(t, cs.SaveSparse(c, "/cfg/config.yaml", BuildSparseSaveContext()))
		l, err := cs.Load("/cfg/config.yaml")
		require.NoError(t, err)
		require.Equal(t, c.Metadata.R18DevDump, l.Metadata.R18DevDump)
		l.Metadata.R18DevDump.LookupStrategy, l.Metadata.R18DevDump.MaxAgeDays = "", 0
		require.NoError(t, cs.SaveSparse(l, "/cfg/config.yaml", BuildSparseSaveContext()))
		r, err := cs.Load("/cfg/config.yaml")
		require.NoError(t, err)
		require.True(t, r.Metadata.R18DevDump.LookupStrategy == "balanced" && r.Metadata.R18DevDump.MaxAgeDays == 0)
	})

	t.Run("no-op and storage errors", func(t *testing.T) {
		cs, ctx, c := newMemStorage(), BuildSparseSaveContext(), DefaultConfig(nil, nil)
		c.Logging.Level = "info"
		require.NoError(t, cs.SaveSparse(c, "/cfg/config.yaml", ctx))
		before, _ := afero.ReadFile(cs.fs, "/cfg/config.yaml")
		require.NoError(t, cs.SaveSparse(c, "/cfg/config.yaml", ctx))
		after, _ := afero.ReadFile(cs.fs, "/cfg/config.yaml")
		assert.Equal(t, before, after)

		writeConfigYAML(t, cs, "/cfg/bad.yaml", "foo: bar\n\tbad: tab\n")
		assert.ErrorContains(t, cs.SaveSparse(c, "/cfg/bad.yaml", ctx), "failed to parse existing config")
		writeConfigYAML(t, cs, "/cfg/list.yaml", "- just\n- a\n- list\n")
		assert.ErrorContains(t, cs.SaveSparse(c, "/cfg/list.yaml", ctx), "not a YAML mapping")
		assert.ErrorContains(t, NewConfigStorage(&hookFS{Fs: afero.NewMemMapFs(), onOpen: func(string) (afero.File, error) { return nil, errors.New("boom") }}, noopLockFactory).SaveSparse(c, "/cfg/config.yaml", ctx), "failed to read config")
		assert.ErrorContains(t, NewConfigStorage(&hookFS{Fs: afero.NewMemMapFs(), onMkdirAll: func(string, os.FileMode) error { return errors.New("mkdir boom") }}, noopLockFactory).SaveSparse(c, "/cfg/config.yaml", ctx), "failed to create config directory")
		assert.ErrorContains(t, NewConfigStorage(newCountingOpenRenameFS(afero.NewMemMapFs(), -1, 0), noopLockFactory).SaveSparse(c, "/cfg/config.yaml", ctx), "failed to write sparse config")

		sentinel, calls := errors.New("injected"), 0
		assert.ErrorIs(t, cs.saveSparseWith(c, "/cfg/x.yaml", ctx, func(*Config) (*yaml.Node, error) { return nil, sentinel }, encodeYAMLDocument), sentinel)
		assert.ErrorIs(t, cs.saveSparseWith(c, "/cfg/x.yaml", ctx, configToYAMLDocument, func(*yaml.Node) ([]byte, error) { return nil, sentinel }), sentinel)
		_, err := diffYAMLDocumentsWith(c, c, func(cc *Config) (*yaml.Node, error) {
			if calls++; calls == 2 {
				return nil, sentinel
			}
			return configToYAMLDocument(cc)
		})
		assert.ErrorIs(t, err, sentinel)
		_, err = diffYAMLDocumentsWith(c, c, func(*Config) (*yaml.Node, error) { return &yaml.Node{Kind: yaml.ScalarNode, Value: "t"}, nil })
		assert.ErrorContains(t, err, "expected mapping document roots")
		_, err = buildSparseSaveContextWithScrapers(nil, nil, func(*Config) (*yaml.Node, error) { return nil, sentinel })
		assert.ErrorIs(t, err, sentinel)
		assert.Nil(t, buildScraperSettingsSchemaWith(func(any) ([]byte, error) { return nil, sentinel }, func([]byte) (*yaml.Node, error) { return nil, nil }))
		assert.Nil(t, buildScraperSettingsSchemaWith(yaml.Marshal, func([]byte) (*yaml.Node, error) { return nil, sentinel }))
		assert.PanicsWithValue(t, sentinel, func() { mustSparseSaveContext(SparseSaveContext{}, sentinel) })
		_, err = configToYAMLDocumentWith(c, func(any) ([]byte, error) { return nil, sentinel }, yaml.Unmarshal)
		assert.ErrorContains(t, err, "failed to marshal config")
		_, err = configToYAMLDocumentWith(c, yaml.Marshal, func([]byte, any) error { return sentinel })
		assert.ErrorContains(t, err, "failed to parse marshaled config")
		_, err = configToYAMLDocumentWith(c, yaml.Marshal, func([]byte, any) error { return nil })
		assert.ErrorContains(t, err, "invalid marshaled YAML document")
	})
}

func TestSparseSave_ProfileDeletionAndMarshal(t *testing.T) {
	for _, tc := range []struct {
		name, initial, want, absent string
		names                       []string
		defs                        map[string]models.ScraperSettings
		edit                        func(*Config)
	}{
		{"custom global proxy deleted", "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      main: {url: http://main}\n      custom: {url: http://custom}\n", "main:", "custom:", nil, nil, func(c *Config) {
			c.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://main"}}
		}},
		{"custom download proxy deleted", "config_version: 3\noutput:\n  download_proxy:\n    profiles:\n      main: {url: http://dl-main}\n      custom-dl: {url: http://dl-custom}\n", "main:", "custom-dl:", nil, nil, func(c *Config) {
			c.Output.Download.DownloadProxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://dl-main"}}
		}},
		{"per-scraper proxy deleted", "config_version: 3\nscrapers:\n  r18dev:\n    proxy:\n      profiles:\n        main: {url: http://scraper-main}\n        custom-scraper: {url: http://scraper-custom}\n", "scraper-main", "custom-scraper:", []string{"r18dev"}, scraperDefaultsForTest(), func(c *Config) {
			c.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://scraper-main"}}}}}
		}},
		{"per-scraper seeded proxy deleted", "config_version: 3\nscrapers:\n  r18dev:\n    proxy:\n      profiles:\n        seed: {url: http://seed}\n        extra: {url: http://extra}\n", "http://seed", "extra:", []string{"r18dev"}, map[string]models.ScraperSettings{"r18dev": {Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"seed": {}, "extra": {}}}}}, func(c *Config) {
			c.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Proxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"seed": {URL: "http://seed"}}}}}
		}},
		{"per-scraper download proxy deleted", "config_version: 3\nscrapers:\n  r18dev:\n    download_proxy:\n      profiles:\n        main: {url: http://dl-scraper-main}\n        custom-dl-scraper: {url: http://dl-scraper-custom}\n", "dl-scraper-main", "custom-dl-scraper:", []string{"r18dev"}, scraperDefaultsForTest(), func(c *Config) {
			c.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://dl-scraper-main"}}}}}
		}},
		{"unknown top-level preserved", "config_version: 2\nmy_custom_key: custom_value\nscrapers:\n  proxy:\n    profiles:\n      main: {url: http://main}\n      gone: {url: http://gone}\n", "my_custom_key: custom_value", "gone:", nil, nil, func(c *Config) {
			c.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://main"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := sparseSaveTest(t, tc.initial, tc.names, tc.defs, tc.edit)
			assert.True(t, strings.Contains(got, tc.want) && !strings.Contains(got, tc.absent))
		})
	}

	t.Run("default empty profiles round-trip", func(t *testing.T) {
		cs := newMemStorage()
		c1 := DefaultConfig(nil, nil)
		c1.Scrapers.Proxy.Profiles["work"] = models.ProxyProfile{URL: "http://127.0.0.1:8080"}
		require.NoError(t, cs.SaveSparse(c1, "/cfg/1.yaml", SparseSaveContext{}))
		l1, err := cs.Load("/cfg/1.yaml")
		require.NoError(t, err)
		_, err = Prepare(l1)
		require.NoError(t, err)
		assertProfileKeys(t, l1.Scrapers.Proxy.Profiles, []string{"main", "backup"}, nil)

		c2 := DefaultConfig(nil, nil)
		delete(c2.Scrapers.Proxy.Profiles, "backup")
		require.NoError(t, cs.SaveSparse(c2, "/cfg/2.yaml", SparseSaveContext{}))
		l2, err := cs.Load("/cfg/2.yaml")
		require.NoError(t, err)
		_, err = Prepare(l2)
		require.NoError(t, err)
		assertProfileKeys(t, l2.Scrapers.Proxy.Profiles, []string{"main"}, []string{"backup"})

		c3 := DefaultConfig(nil, nil)
		c3.Scrapers.Proxy.DefaultProfile, c3.Scrapers.Proxy.Profiles = "", map[string]models.ProxyProfile{}
		require.NoError(t, cs.SaveSparse(c3, "/cfg/3.yaml", SparseSaveContext{}))
		l3, err := cs.Load("/cfg/3.yaml")
		require.NoError(t, err)
		assert.Empty(t, l3.Scrapers.Proxy.Profiles)
	})

	t.Run("redact marshal and unregistered scraper", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {RateLimit: 500}}
		cfg.Scrapers.Overrides["r18dev"].SetEnabledPresence(false)
		require.NoError(t, cfg.Scrapers.Finalize(newEnabledResolver()))
		data, err := json.Marshal(cfg.Redact())
		require.NoError(t, err)
		var raw, scrapers, fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &raw))
		require.NoError(t, json.Unmarshal(raw["scrapers"], &scrapers))
		require.NoError(t, json.Unmarshal(scrapers["r18dev"], &fields))
		assert.JSONEq(t, "true", string(fields["enabled"]))
		assert.False(t, cfg.Scrapers.Overrides["r18dev"].Enabled)

		sc := ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"nil": nil, "custom": {Enabled: true}}, resolver: newEnabledResolver()}
		jd, err := json.Marshal(&sc)
		require.NoError(t, err)
		assert.True(t, !strings.Contains(string(jd), `"nil"`) && strings.Contains(string(jd), `"custom"`))
		assert.Nil(t, (&ScrapersConfig{}).effectiveOverrideForMarshal("r18dev", nil, nil))

		cs, uc := newMemStorage(), DefaultConfig(nil, nil)
		uc.Scrapers.Overrides = map[string]*models.ScraperSettings{"customscraper": {Enabled: true, Language: "ja"}}
		ctx, err := BuildSparseSaveContextWithScrapers(scraperNamesForTest(), scraperDefaultsForTest())
		require.NoError(t, err)
		require.NoError(t, cs.SaveSparse(uc, "/cfg/u.yaml", ctx))
		rawU, _ := afero.ReadFile(cs.fs, "/cfg/u.yaml")
		assert.Contains(t, string(rawU), "customscraper:")

		dc, defs := DefaultConfig(nil, nil), DefaultConfig(nil, nil)
		dc.Scrapers.Overrides, defs.Scrapers.Overrides = map[string]*models.ScraperSettings{"dmm": nil, "r18dev": {Enabled: false}}, nil
		diffCfg, seeded := resolveScraperOverridesForDiff(dc, defs, scraperDefaultsForTest())
		require.True(t, seeded.Scrapers.Overrides != nil && defs.Scrapers.Overrides == nil)
		assert.True(t, diffCfg.Scrapers.Overrides["r18dev"].Language == "en" && *diffCfg.Scrapers.Overrides["r18dev"].RespectRetryAfter)
	})
}

func TestMergeYAMLNode_PruneMetadataPriority(t *testing.T) {
	e1 := mustParseYAML(t, "metadata:\n  priority:\n    series: [dmm]\n    priority: [dmm, r18dev]\n")
	mergeYAMLNode(e1, mustParseYAML(t, "metadata:\n  priority:\n    priority: [dmm, r18dev]\n"))
	_, hasSeries := priorityValueAt(t, e1, "series")
	prio, hasPrio := priorityValueAt(t, e1, "priority")
	assert.True(t, !hasSeries && hasPrio)
	assert.Equal(t, []any{"dmm", "r18dev"}, prio)

	e2 := mustParseYAML(t, "metadata:\n  priority:\n    # series comment\n    series: [dmm]\n    title: [r18dev]\n    priority: [dmm]\n")
	mergeYAMLNode(e2, mustParseYAML(t, "metadata:\n  priority:\n    series: [r18dev]\n    priority: [dmm]\n"))
	s2, ok := priorityValueAt(t, e2, "series")
	_, hasTitle := priorityValueAt(t, e2, "title")
	assert.True(t, ok && !hasTitle)
	assert.Equal(t, []any{"r18dev"}, s2)
	pn := navigateToMapping(e2, "metadata", "priority")
	assert.Equal(t, "# series comment", pn.Content[findMappingValueIndex(pn, "series")-1].HeadComment)

	e3 := mustParseYAML(t, "scrapers:\n  user_agent: keepme\nmetadata:\n  priority:\n    series: [dmm]\n    priority: [dmm]\n")
	mergeYAMLNode(e3, mustParseYAML(t, "metadata:\n  priority:\n    priority: [dmm]\n"))
	_, hasS3 := priorityValueAt(t, e3, "series")
	assert.True(t, findMappingValueIndex(navigateToMapping(e3, "scrapers"), "user_agent") != -1 && !hasS3)

	e4 := mustParseYAML(t, "server:\n  port: 8080\n")
	mergeYAMLNode(e4, mustParseYAML(t, "metadata:\n  priority:\n    priority: [dmm]\n"))
	assert.NotNil(t, navigateToMapping(e4, "metadata", "priority"))

	e5 := mustParseYAML(t, "metadata:\n  priority:\n    series: [dmm]\n    priority: [dmm]\n")
	mergeYAMLNode(e5, mustParseYAML(t, "metadata:\n  some_other_field: keep\n"))
	assert.True(t, navigateToMapping(e5, "metadata", "priority") == nil && findMappingValueIndex(navigateToMapping(e5, "metadata"), "some_other_field") != -1)

	for _, tc := range []struct{ dst, src string }{
		{"metadata:\n  other: value\n", "metadata:\n  another: value2\n"},
		{"metadata: justastring\nserver:\n  port: 8080\n", "server:\n  port: 8080\n"},
		{"metadata:\n  priority: notamapping\nserver:\n  port: 8080\n", "server:\n  port: 8080\n"},
	} {
		d := mustParseYAML(t, tc.dst)
		mergeYAMLNode(d, mustParseYAML(t, tc.src))
		assert.NotNil(t, navigateToMapping(d, "metadata"))
		if strings.Contains(tc.dst, "notamapping") {
			assert.Equal(t, "notamapping", navigateToMapping(d, "metadata", "priority").Value)
		}
	}
	assert.True(t, navigateToMapping(&yaml.Node{Kind: yaml.DocumentNode}, "metadata") == nil && navigateToMapping(mustParseYAML(t, "justastring\n"), "metadata") == nil && navigateToMapping(nil, "metadata") == nil)

	path := filepath.Join(t.TempDir(), "config.yaml")
	initial := DefaultConfig(nil, nil)
	initial.Metadata.Priority.Priority, initial.Metadata.Priority.Fields = []string{"dmm"}, map[string][]string{"series": {"dmm"}}
	require.NoError(t, Save(initial, path))
	loaded, err := Load(path)
	require.NoError(t, err)
	delete(loaded.Metadata.Priority.Fields, "series")
	require.NoError(t, Save(loaded, path))
	reloaded, err := Load(path)
	require.NoError(t, err)
	assert.NotContains(t, reloaded.Metadata.Priority.Fields, "series")
	assert.Equal(t, []string{"dmm"}, reloaded.Metadata.Priority.Priority)
}
