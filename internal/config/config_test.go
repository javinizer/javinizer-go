package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func init() { RegisterMigration(NewLegacyMigration()) }

type failingYAMLEncoder struct{ encodeErr error }

func (f *failingYAMLEncoder) Encode(any) error { return f.encodeErr }
func (f *failingYAMLEncoder) Close() error     { return nil }

type stubResolver struct {
	defaults map[string]models.ScraperSettings
}

func (s stubResolver) GetAllDefaults() map[string]models.ScraperSettings        { return s.defaults }
func (s stubResolver) GetValidateFn(string) func(*models.ScraperSettings) error { return nil }
func (s stubResolver) IsRegistered(name string) bool                            { _, ok := s.defaults[name]; return ok }

func TestBasicConfigHelpersAndLegacyShims(t *testing.T) {
	assert.Equal(t, "Custom-UA", ResolveScraperUserAgent("Custom-UA"))
	assert.Equal(t, DefaultScraperUserAgent, ResolveScraperUserAgent(""))

	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte("config_version: 3\noutput:\n  delimiter: ' | '\n"), 0o644))
	cfg, err := LoadOrCreate(p)
	require.NoError(t, err)
	assert.Equal(t, " | ", cfg.Output.Template.ActressDelimiter)

	p2 := filepath.Join(t.TempDir(), "ov.yaml")
	require.NoError(t, os.WriteFile(p2, []byte("scrapers:\n  javlibrary:\n    enabled: true\n    actress_name_overrides:\n      aa6sc:\n        source_name: Yorimoto Shiori\n        first_name: Shiori\n        last_name: Yorimoto\n"), 0o600))
	ovCfg, err := Load(p2)
	require.NoError(t, err)
	ovCfg.Scrapers.Overrides["javlibrary"].ActressNameOverrides["jnka"] = scraperconfig.ActressNameOverride{SourceName: "Jenna Jameson", FirstName: "Jenna", LastName: "Jameson"}
	want := ovCfg.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides
	ovCfg.Logging.Level = "debug"
	require.NoError(t, Save(ovCfg, p2))
	reloaded, err := Load(p2)
	require.NoError(t, err)
	require.Equal(t, want, reloaded.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides)
	delete(reloaded.Scrapers.Overrides["javlibrary"].ActressNameOverrides, "jnka")
	require.NoError(t, Save(reloaded, p2))
	part, err := Load(p2)
	require.NoError(t, err)
	require.Len(t, part.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides, 1)
	reloaded.Scrapers.Overrides["javlibrary"].ActressNameOverrides = nil
	require.NoError(t, Save(reloaded, p2))
	cleared, err := Load(p2)
	require.NoError(t, err)
	require.Empty(t, cleared.Scrapers.ResolvedSettings("javlibrary").ActressNameOverrides)

	for _, docStr := range []string{"{}", "scrapers: {javlibrary: null}", "scrapers: {javlibrary: {language: en}}"} {
		doc := mustParseYAML(t, docStr)
		before, _ := yaml.Marshal(doc)
		reconcileJavLibraryNameOverrides(doc, nil)
		after, _ := yaml.Marshal(doc)
		assert.Equal(t, before, after)
	}

	ac := DefaultConfig(nil, nil)
	assert.Equal(t, "original", ac.Output.Template.ActressSortOrder)
	for _, order := range []string{"", "original", "alphabetical_asc", "alphabetical_desc"} {
		require.NoError(t, yaml.Unmarshal([]byte("output:\n  actress_sort_order: '"+order+"'\n"), ac))
		require.NoError(t, ac.Validate())
		raw, err := json.Marshal(ac.Output)
		require.NoError(t, err)
		var out OutputConfig
		require.NoError(t, json.Unmarshal(raw, &out))
		assert.Equal(t, order, out.Template.ActressSortOrder)
	}
	ac.Output.Template.ActressSortOrder = "manual"
	require.ErrorContains(t, ac.Validate(), "output.actress_sort_order")

	origUmask := cachedUmask.Load()
	defer cachedUmask.Store(origUmask)
	for _, u := range []int{0o002, 0o022, 0} {
		StoreUmask(u)
		assert.Equal(t, int32(u), cachedUmask.Load())
	}

	for _, tc := range []struct {
		in   string
		want operationmode.OperationMode
	}{
		{"organize", operationmode.OperationModeOrganize}, {"in-place", operationmode.OperationModeInPlace},
		{"metadata-artwork", operationmode.OperationModeMetadataArtwork}, {"preview", operationmode.OperationModePreview},
		{"", operationmode.OperationModeOrganize}, {"invalid", operationmode.OperationModeOrganize},
	} {
		assert.Equal(t, tc.want, GetOperationMode(tc.in))
	}
	oc := DefaultConfig(nil, nil)
	oc.Output.Operation.OperationMode = operationmode.OperationModeInPlace
	assert.Equal(t, operationmode.OperationModeInPlace, oc.Output.GetOperationMode())
	oc.Output.Operation.OperationMode = ""
	assert.Equal(t, operationmode.OperationModeOrganize, oc.Output.GetOperationMode())
}

func TestOutputNFOAndPriorityJSONYAML(t *testing.T) {
	var o OutputConfig
	require.NoError(t, json.Unmarshal([]byte(`{"Template":{"folder_format":"X","actress_delimiter":"; "},"Operation":{"rename_file":false},"MediaFormat":{"poster_format":"p.jpg"},"Download":{"download_cover":false,"download_poster":true,"download_extrafanart":true,"download_trailer":true,"download_actress":true,"download_timeout":30}}`), &o))
	assert.Equal(t, "X", o.Template.FolderFormat)
	assert.Equal(t, "; ", o.Template.ActressDelimiter)
	assert.False(t, o.Operation.RenameFile)
	assert.Equal(t, 30, o.Download.DownloadTimeout)

	for _, tc := range []struct{ raw, want string }{
		{`{"delimiter": "; "}`, "; "}, {`{"delimiter": "; ", "actress_delimiter": ", "}`, ", "}, {`{"actress_delimiter": " / "}`, " / "}, {`{}`, ""},
	} {
		var oo OutputConfig
		require.NoError(t, json.Unmarshal([]byte(tc.raw), &oo))
		assert.Equal(t, tc.want, oo.Template.ActressDelimiter)
	}
	for _, bad := range []string{"{not json", "[]", "42", `{"Template":"not-an-object"}`, `{"max_title_length":"not-int"}`, `{"rename_file":"not-bool"}`, `{"screenshot_padding":"not-int"}`, `{"download_timeout":"not-int"}`} {
		var oo OutputConfig
		assert.Error(t, json.Unmarshal([]byte(bad), &oo), bad)
	}

	orig := NFOConfig{
		Feature: NFOFeatureConfig{Enabled: true, PerFile: true, IncludeTrailer: true, IncludeStreamDetails: true, IncludeOriginalPath: true, AddGenericRole: true, UseCreditedName: true},
		Format:  NFOFormatConfig{DisplayTitle: "<TITLE>", FilenameTemplate: "<ID>.nfo", ActressLanguageJA: true, RatingSource: "dmm", UnknownActressMode: "fallback", UnknownActressText: "Unknown Actress"},
		Extra:   NFOExtraConfig{Tag: []string{"tag1"}, Credits: []string{"dir"}},
	}
	b, err := json.Marshal(&orig)
	require.NoError(t, err)
	var rest NFOConfig
	require.NoError(t, json.Unmarshal(b, &rest))
	assert.Equal(t, orig, rest)
	for _, bad := range []string{"}bad json{", "[]", "42", `{"Feature":"not-an-object"}`, `{"enabled":"not-bool"}`, `{"first_name_order":"not-bool"}`, `{"tag":"not-an-array"}`} {
		var nn NFOConfig
		assert.Error(t, json.Unmarshal([]byte(bad), &nn), bad)
	}

	var nDef NFOConfig
	require.NoError(t, json.Unmarshal([]byte(`{"enabled":true}`), &nDef))
	assert.True(t, nDef.Feature.IncludeFanart && nDef.Feature.IncludeTrailer && nDef.Feature.IncludeActressImages)
	assert.False(t, nDef.Feature.IncludeStreamDetails)
	var nExp, nOmit NFOConfig
	require.NoError(t, json.Unmarshal([]byte(`{"Feature":{"enabled":false,"include_actress_images":false}}`), &nExp))
	assert.False(t, nExp.Feature.IncludeActressImages)
	require.NoError(t, json.Unmarshal([]byte(`{"Feature":{"enabled":false}}`), &nOmit))
	assert.True(t, nOmit.Feature.IncludeActressImages && nOmit.Feature.IncludeFanart && nOmit.Feature.IncludeTrailer)
	assert.True(t, (&NFOConfig{Format: NFOFormatConfig{UnknownActressMode: models.UnknownActressModeFallback}}).IsUnknownActressFallback())
	assert.False(t, (&NFOConfig{Format: NFOFormatConfig{UnknownActressMode: models.UnknownActressModeSkip}}).IsUnknownActressFallback())
	assert.False(t, (&NFOConfig{}).IsUnknownActressFallback())

	var pc PriorityConfig
	assert.Error(t, json.Unmarshal([]byte(`"not an object"`), &pc))
	require.NoError(t, json.Unmarshal([]byte(`{"priority":null,"title":null}`), &pc))
	assert.Nil(t, pc.Priority)
	_, ok := pc.Fields["title"]
	assert.False(t, ok)
	pc = PriorityConfig{}
	require.NoError(t, json.Unmarshal([]byte(`{"priority":[123],"title":"not-array","series":[123,"r18dev"]}`), &pc))
	assert.Empty(t, pc.Priority)
	assert.Equal(t, []string{"r18dev"}, pc.Fields["series"])
	pc = PriorityConfig{}
	require.NoError(t, json.Unmarshal([]byte(`{"priority":"notanarray"}`), &pc))
	assert.Nil(t, pc.Priority)
	assert.Error(t, pc.UnmarshalYAML(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
	assert.NoError(t, pc.UnmarshalYAML(nil))
	assert.NoError(t, (&Config{}).UnmarshalYAML(&yaml.Node{Kind: 0}))

	pf := &PriorityConfig{Priority: []string{"r18dev", "dmm"}, Fields: map[string][]string{"series": {}, "title": {"dmm"}, "genre": nil}}
	require.NotNil(t, pf.PerFieldOverride("series"))
	assert.Equal(t, []string{"dmm"}, pf.PerFieldOverride("title"))
	assert.Nil(t, pf.PerFieldOverride("genre"))
	assert.Nil(t, pf.PerFieldOverride("maker"))
	var nilP *PriorityConfig
	assert.Nil(t, nilP.PerFieldOverride("series"))

	jp, err := json.Marshal(PriorityConfig{Priority: []string{"r18dev"}, Fields: map[string][]string{"series": {}, "title": {"dmm"}}})
	require.NoError(t, err)
	assert.Contains(t, string(jp), `"series":[]`)
	var rt PriorityConfig
	require.NoError(t, json.Unmarshal(jp, &rt))
	require.NotNil(t, rt.Fields["series"])
	assert.Equal(t, []string{"dmm"}, rt.PerFieldOverride("title"))
}

func TestScrapersConfigJSONYAMLAndHelpers(t *testing.T) {
	t.Run("JSON decode errors and defaults", func(t *testing.T) {
		var sc ScrapersConfig
		sc.resolver = newEnabledResolver()
		require.NoError(t, json.Unmarshal([]byte(`{"dmm":{"rate_limit":250}}`), &sc))
		require.NoError(t, sc.Finalize(newEnabledResolver()))
		assert.False(t, sc.ResolvedSettings("dmm").Enabled)
		assert.Equal(t, 250, sc.ResolvedSettings("dmm").RateLimit)

		for _, bad := range []string{
			`[]`, `{"user_agent":123}`, `{"referer":123}`, `{"timeout_seconds":"nope"}`,
			`{"request_timeout_seconds":"nope"}`, `{"priority":"not-array"}`, `{"proxy":"x"}`,
			`{"flaresolverr":"x"}`, `{"scrape_actress":"x"}`, `{"browser":"x"}`,
			`{"r18dev":"request_delay"}`, `{"r18dev":{"unknown":0}}`,
			`{"r18dev":{"request_delay":0,"unknown":0}}`, `{"r18dev":{"request_delay":"bad"}}`,
			`{"r18dev":{"max_retries":[]}}`,
		} {
			var s ScrapersConfig
			assert.Error(t, json.Unmarshal([]byte(bad), &s), bad)
		}
		var su ScrapersConfig
		su.resolver = &staticTestConfigResolver{registered: map[string]bool{"r18dev": true}}
		assert.ErrorContains(t, json.Unmarshal([]byte(`{"mystery_scraper":{"enabled":true}}`), &su), "unknown scraper")

		var sn ScrapersConfig
		require.NoError(t, json.Unmarshal([]byte(`{"r18dev":null,"dmm":{}}`), &sn))
		assert.Empty(t, sn.Overrides)
	})

	t.Run("YAML decode errors and helpers", func(t *testing.T) {
		for _, bad := range []string{
			"proxy:\n  enabled: \"not_a_bool\"\n", "timeout_seconds: x\n", "request_timeout_seconds: x\n",
			"priority:\n  - foo: bar\n", "flaresolverr:\n  enabled: \"x\"\n", "scrape_actress: x\n",
			"browser:\n  timeout: x\n", "r18dev: {request_delay: bad}", "r18dev: {max_retries: []}", "r18dev: {rate_limit: 0, unknown: 0}",
		} {
			var s ScrapersConfig
			assert.Error(t, yaml.Unmarshal([]byte(bad), &s), bad)
		}
		var sy ScrapersConfig
		require.NoError(t, sy.UnmarshalYAML(nil))
		require.NoError(t, yaml.Unmarshal([]byte("priority: \"\"\n"), &sy))
		assert.Nil(t, sy.Priority)
		require.NoError(t, yaml.Unmarshal([]byte("r18dev: {}\n"), &sy))
		require.NoError(t, yaml.Unmarshal([]byte("r18dev: null\n"), &sy))
		assert.Error(t, sy.UnmarshalYAML(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
		su := ScrapersConfig{resolver: &staticTestConfigResolver{registered: map[string]bool{"r18dev": true}}}
		assert.ErrorContains(t, yaml.Unmarshal([]byte("mystery_scraper:\n  enabled: true\n"), &su), "unknown scraper")
		assert.NoError(t, sy.validateYAMLScraperKeys("r18dev", &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
		assert.False(t, scraperYAMLHasEnabledKey(nil))
		assert.False(t, scraperYAMLHasEnabledKey(&yaml.Node{Kind: yaml.ScalarNode, Value: "x"}))
		assert.True(t, scraperYAMLHasEnabledKey(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Value: "enabled"}, {Value: "true"}}}))
		assert.False(t, scraperYAMLHasEnabledKey(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Value: "rate_limit"}, {Value: "500"}}}))
	})

	t.Run("overrides, finalize, marshal, and WithScraperDefaults", func(t *testing.T) {
		assert.ErrorContains(t, (&ScrapersConfig{}).Finalize(nil), "nil resolver")
		sc := &ScrapersConfig{resolver: newEnabledResolver()}
		assert.True(t, sc.defaultEnabled("r18dev"))
		assert.False(t, sc.defaultEnabled("dmm"))
		assert.False(t, sc.defaultEnabled("ghost"))
		sc.ApplyOverride("dmm")
		assert.Nil(t, sc.Overrides)
		sc.ApplyOverride("dmm", func(s *models.ScraperSettings) { s.Enabled, s.Language = true, "ja" })
		assert.True(t, sc.Overrides["dmm"].Enabled)
		g, ok := (&ScrapersConfig{}).UserOverride("dmm")
		assert.False(t, ok)
		assert.Nil(t, g)
		g, ok = (&ScrapersConfig{Overrides: map[string]*models.ScraperSettings{}}).UserOverride("dmm")
		assert.False(t, ok)
		assert.Nil(t, g)
		assert.Equal(t, models.ScraperSettings{}, (&ScrapersConfig{Overrides: map[string]*models.ScraperSettings{}}).ResolvedSettings("dmm"))
		sc2 := &ScrapersConfig{Overrides: map[string]*models.ScraperSettings{"custom": {Enabled: true}}}
		require.NoError(t, sc2.Finalize(&staticTestConfigResolver{registered: map[string]bool{}, defaults: map[string]models.ScraperSettings{}}))
		assert.Equal(t, models.ScraperSettings{}, sc2.ResolvedSettings("missing"))
		assert.True(t, sc2.ResolvedSettings("custom").Enabled)

		jm, err := json.Marshal(&ScrapersConfig{UserAgent: "ua", Priority: []string{"dmm"}, Overrides: map[string]*models.ScraperSettings{"dmm": {Enabled: true, RateLimit: 2000}}})
		require.NoError(t, err)
		assert.Contains(t, string(jm), `"dmm"`)
		assert.Contains(t, string(jm), `"enabled":true`)

		var nilCfg *Config
		assert.Nil(t, nilCfg.WithScraperDefaults())
		plain := DefaultConfig(nil, nil)
		assert.NotSame(t, plain, plain.WithScraperDefaults())
		c1 := DefaultConfig(nil, nil)
		c1.Scrapers.Overrides = nil
		require.NoError(t, c1.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{"alpha": {Enabled: true, Language: "en"}}}))
		assert.Equal(t, "en", c1.WithScraperDefaults().Scrapers.Overrides["alpha"].Language)
		assert.Empty(t, c1.Scrapers.Overrides)
		c2 := DefaultConfig(nil, nil)
		c2.Scrapers.Overrides = map[string]*models.ScraperSettings{"alpha": {Language: "ja"}}
		require.NoError(t, c2.Scrapers.Finalize(stubResolver{defaults: map[string]models.ScraperSettings{"alpha": {Enabled: true, Language: "en", RateLimit: 5}, "beta": {Enabled: true, Language: "en"}}}))
		got2 := c2.WithScraperDefaults()
		assert.Equal(t, "ja", got2.Scrapers.Overrides["alpha"].Language)
		assert.Equal(t, 5, got2.Scrapers.Overrides["alpha"].RateLimit)
		assert.Equal(t, "en", got2.Scrapers.Overrides["beta"].Language)
		assert.Len(t, c2.Scrapers.Overrides, 1)
	})
}

func TestMigrationsSaveFreshAndLoadForMigration(t *testing.T) {
	t.Run("legacy migration versions and backup", func(t *testing.T) {
		assert.Contains(t, NewLegacyMigration().Description(), "v0/v1/v2")
		dir := t.TempDir()

		lp := filepath.Join(dir, "legacy.yaml")
		legacyYAML := "config_version: 2\nserver:\n  port: 9999\nscrapers:\n  dmm:\n    enabled: false\n    removed_legacy_key: true\n    proxy:\n      url: \"http://legacy-proxy:8080\"\n  r18dev:\n    enabled: false\n"
		require.NoError(t, os.WriteFile(lp, []byte(legacyYAML), 0o644))
		cfg, err := LoadOrCreate(lp)
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
		assert.Equal(t, DefaultConfig(nil, nil).Server.Port, cfg.Server.Port)
		saved, _ := os.ReadFile(lp)
		assert.NotContains(t, string(saved), "removed_legacy_key")
		baks, _ := filepath.Glob(lp + ".bak-*")
		require.Len(t, baks, 1)

		cp := filepath.Join(dir, "cur.yaml")
		require.NoError(t, os.WriteFile(cp, []byte("config_version: 3\nserver:\n  port: 9090\nscrapers:\n  priority:\n    - dmm\n"), 0o644))
		cc, err := LoadOrCreate(cp)
		require.NoError(t, err)
		assert.Equal(t, 9090, cc.Server.Port)
		assert.Equal(t, []string{"dmm"}, cc.Scrapers.Priority)

		np := filepath.Join(dir, "newer.yaml")
		require.NoError(t, os.WriteFile(np, []byte("config_version: 999\nserver:\n  port: 8080\n"), 0o644))
		_, err = LoadOrCreate(np)
		require.ErrorContains(t, err, "newer than supported version")

		fs := afero.NewMemMapFs()
		require.NoError(t, fs.MkdirAll("/mem", DirPerm))
		require.NoError(t, afero.WriteFile(fs, "/mem/config.yaml", []byte("config_version: 2\n"), FilePerm))
		_, err = NewConfigStorage(fs, noopLockFactory).LoadOrCreate("/mem/config.yaml")
		require.NoError(t, err)
		entries, _ := afero.ReadDir(fs, "/mem")
		assert.GreaterOrEqual(t, len(entries), 2)

		resetMigrations()
		defer restoreRealMigrations()
		assert.ErrorContains(t, MigrateToCurrent(nil), "config is nil")
		assert.ErrorContains(t, MigrateToCurrent(&Config{ConfigVersion: 5}), "no migration from version 5")
		boom := errors.New("boom")
		RegisterMigration(&mockMigration{fromVersions: []int{0}, toVersion: 3, migrateFn: func(*Config) error { return boom }})
		assert.ErrorIs(t, MigrateToCurrent(&Config{ConfigVersion: 0}), boom)

		resetMigrations()
		var seen string
		RegisterMigration(&mockMigration{fromVersions: []int{2}, toVersion: 3, migrateFn: func(*Config) error { seen = GetMigrationContext().ConfigPath; return nil }})
		c := DefaultConfig(nil, nil)
		c.ConfigVersion = 2
		ctx := MigrationContext{ConfigPath: "/custom/path.yaml"}
		require.NoError(t, migrateToCurrentWithContext(c, &ctx))
		assert.Equal(t, "/custom/path.yaml", seen)

		resetMigrations()
		restoreRealMigrations()
		bp := filepath.Join(t.TempDir(), "b.yaml")
		require.NoError(t, os.WriteFile(bp, []byte("server:\n  host: localhost\n"), 0o644))
		SetMigrationContext(MigrationContext{ConfigPath: bp})
		require.NoError(t, NewLegacyMigration().Migrate(&Config{ConfigVersion: 0}))
		assert.FileExists(t, GetMigrationContext().BackupPath)

		prev := GetMigrationContext()
		t.Cleanup(func() { SetMigrationContext(prev) })
		dp := filepath.Join(t.TempDir(), "dir.yaml")
		require.NoError(t, os.Mkdir(dp, 0o700))
		SetMigrationContext(MigrationContext{ConfigPath: dp})
		require.ErrorContains(t, (&LegacyMigration{}).Migrate(DefaultConfig(nil, nil)), "failed to read config for backup")

		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("config_version: 2\n"), 0o644))
		mctx := MigrationContext{ConfigPath: "/cfg/c.yaml", fs: newFailFileFS(base, errors.New("disk full"), nil, nil)}
		mc := DefaultConfig(nil, nil)
		mc.ConfigVersion = 2
		require.ErrorContains(t, NewLegacyMigration().migrateWithContext(mc, &mctx), "failed to create backup")
	})

	t.Run("LoadForMigration and SaveFresh", func(t *testing.T) {
		cs := NewConfigStorage(afero.NewMemMapFs(), noopLockFactory)
		cfg, err := cs.LoadForMigration("/missing/config.yaml")
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
		csErr := NewConfigStorage(&hookFS{Fs: afero.NewMemMapFs(), onOpen: func(string) (afero.File, error) { return nil, errors.New("read boom") }}, noopLockFactory)
		_, err = csErr.LoadForMigration("/cfg/config.yaml")
		require.ErrorContains(t, err, "failed to read config file")

		dir := t.TempDir()
		for _, tc := range []struct{ name, body, want string }{
			{"mal.yaml", "invalid: [yaml", "failed to parse config file"},
			{"v3.yaml", "config_version: 3\nscrapers:\n  dmm:\n    bogus: 1\n", "unknown field"},
		} {
			p := filepath.Join(dir, tc.name)
			require.NoError(t, os.WriteFile(p, []byte(tc.body), 0o644))
			_, err = LoadForMigration(p)
			require.ErrorContains(t, err, tc.want)
		}
		v2p := filepath.Join(dir, "v2.yaml")
		require.NoError(t, os.WriteFile(v2p, []byte("config_version: 2\nscrapers:\n  dmm:\n    bogus: 1\n"), 0o644))
		v2c, err := LoadForMigration(v2p)
		require.NoError(t, err)
		assert.Equal(t, 2, v2c.ConfigVersion)

		fp := filepath.Join(dir, "fresh.yaml")
		require.NoError(t, os.WriteFile(fp, []byte("config_version: 2\nlegacy_orphan: true\n"), 0o644))
		require.NoError(t, SaveFresh(DefaultConfig(nil, nil), fp))
		fd, _ := os.ReadFile(fp)
		assert.NotContains(t, string(fd), "legacy_orphan")
		require.ErrorContains(t, SaveFresh(DefaultConfig(nil, nil), unreachableConfigPath(t)), "failed to create config directory")
		require.ErrorContains(t, NewConfigStorage(afero.NewMemMapFs(), errLockFactory).SaveFresh(DefaultConfig(nil, nil), "/c.yaml"), "lock boom")
		require.ErrorContains(t, cs.writeConfigFreshLocked(DefaultConfig(nil, nil), "/c.yaml", func(*Config) (*yaml.Node, error) { return nil, errors.New("doc boom") }, defaultYAMLEncoderFactory), "doc boom")
		require.ErrorContains(t, cs.writeConfigFreshLocked(DefaultConfig(nil, nil), "/c.yaml", configToYAMLDocument, func(io.Writer) yamlEncoder { return &failingYAMLEncoder{encodeErr: errors.New("enc boom")} }), "enc boom")
	})

	t.Run("migrateExistingConfig and CreateFromEmbedded edges", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("config_version: 2\n"), 0o644))
		_, err := NewConfigStorage(newCountingOpenRenameFS(base, 1, -1), noopLockFactory).LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to read config file")
		require.NoError(t, afero.WriteFile(base, "/cfg/neg.yaml", []byte("config_version: -1\n"), 0o644))
		_, err = NewConfigStorage(base, noopLockFactory).LoadOrCreate("/cfg/neg.yaml")
		require.ErrorContains(t, err, "migration failed")

		lockW := func(p string) (func(), error) {
			doc, _ := configToYAMLDocument(DefaultConfig(nil, nil))
			enc, _ := encodeYAMLDocument(doc)
			_ = afero.WriteFile(base, p, enc, 0o644)
			return func() {}, nil
		}
		cfg, err := NewConfigStorage(base, lockW).LoadOrCreate("/cfg/c.yaml")
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)

		_, err = NewConfigStorage(newCountingOpenRenameFS(afero.NewMemMapFs(), 0, -1), noopLockFactory).createFromEmbedded("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to load newly created config")
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		_, err = NewConfigStorage(newCountingOpenRenameFS(afero.NewMemMapFs(), 2, -1), noopLockFactory).createFromEmbedded("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to re-load config")

		invalid := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(invalid, "/cfg/config.yaml", []byte("config_version: "+strconv.Itoa(CurrentConfigVersion)+"\ndatabase:\n    type: postgres\n"), 0o644))
		b2 := afero.NewMemMapFs()
		cnt := 0
		_, err = NewConfigStorage(&hookFS{Fs: b2, onOpen: func(n string) (afero.File, error) {
			cnt++
			if cnt == 3 {
				return invalid.Open("/cfg/config.yaml")
			}
			return b2.Open(n)
		}}, noopLockFactory).createFromEmbedded("/cfg/config.yaml")
		require.ErrorContains(t, err, "database.type must be 'sqlite'")

		dir := t.TempDir()
		p1, p2 := filepath.Join(dir, "s.yaml"), filepath.Join(dir, "o.yaml")
		require.NoError(t, os.WriteFile(p1, []byte("config_version: 2\nscrapers:\n  dmm:\n    removed_key: true\n"), 0o644))
		require.NoError(t, os.WriteFile(p2, []byte("config_version: 1\nserver:\n  port: 7777\n"), 0o644))
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := range 4 {
			wg.Add(2)
			go func(idx int) {
				defer wg.Done()
				_, err := LoadOrCreate(p1)
				errs <- err
				SetMigrationContext(MigrationContext{ConfigPath: "c.yaml", DryRun: idx%2 == 0})
				_ = GetMigrationContext()
				_, _ = lookupMigration(2)
			}(i)
			go func() {
				defer wg.Done()
				_, err := LoadOrCreate(p2)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}

		if runtime.GOOS != "windows" {
			wp := filepath.Join(t.TempDir(), "conc.yaml")
			werr := make(chan error, 8)
			for i := range 8 {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					c := DefaultConfig(nil, nil)
					c.Server.Port, c.Logging.Level = 9000+idx, "debug"
					werr <- Save(c, wp)
				}(i)
			}
			wg.Wait()
			close(werr)
			for err := range werr {
				require.NoError(t, err)
			}
			raw, _ := os.ReadFile(wp)
			assert.False(t, bytes.Contains(raw, []byte("\x00")))
			assert.NoFileExists(t, wp+".lock")
		}
		lp := filepath.Join(t.TempDir(), "stale.yaml")
		require.NoError(t, os.WriteFile(lp+".lock", []byte("corrupt"), 0o600))
		stale := time.Now().Add(-configLockStaleAge - time.Minute)
		require.NoError(t, os.Chtimes(lp+".lock", stale, stale))
		u, err := acquireConfigFileLock(lp)
		require.NoError(t, err)
		u()
	})
}

func TestEnvOverridesNormalizeAndSettingsHash(t *testing.T) {
	t.Run("env overrides", func(t *testing.T) {
		for _, tc := range []struct {
			env, val string
			check    func(*Config)
		}{
			{"JAVINIZER_TEMP_DIR", "/tmp/custom", func(c *Config) { assert.Equal(t, "/tmp/custom", c.System.TempDir) }},
			{"TRANSLATION_PROVIDER", "deepl", func(c *Config) { assert.Equal(t, "deepl", c.Metadata.Translation.Provider) }},
			{"TRANSLATION_SOURCE_LANGUAGE", "zh", func(c *Config) { assert.Equal(t, "zh", c.Metadata.Translation.SourceLanguage) }},
			{"TRANSLATION_TARGET_LANGUAGE", "ko", func(c *Config) { assert.Equal(t, "ko", c.Metadata.Translation.TargetLanguage) }},
			{"OPENAI_API_KEY", "sk-test", func(c *Config) { assert.Equal(t, "sk-test", c.Metadata.Translation.OpenAI.APIKey) }},
			{"OPENAI_BASE_URL", "https://custom.openai.com/v1", func(c *Config) {
				assert.Equal(t, "https://custom.openai.com/v1", c.Metadata.Translation.OpenAI.BaseURL)
			}},
			{"OPENAI_MODEL", "gpt-4o", func(c *Config) { assert.Equal(t, "gpt-4o", c.Metadata.Translation.OpenAI.Model) }},
			{"OPENAI_COMPATIBLE_API_KEY", "ckey", func(c *Config) { assert.Equal(t, "ckey", c.Metadata.Translation.OpenAICompatible.APIKey) }},
			{"METADATA_TRANSLATION_PROVIDER", "google", func(c *Config) { assert.Equal(t, "google", c.Metadata.Translation.Provider) }},
			{"METADATA_TRANSLATION_SOURCE_LANGUAGE", "fr", func(c *Config) { assert.Equal(t, "fr", c.Metadata.Translation.SourceLanguage) }},
			{"METADATA_TRANSLATION_TARGET_LANGUAGE", "de", func(c *Config) { assert.Equal(t, "de", c.Metadata.Translation.TargetLanguage) }},
			{"METADATA_TRANSLATION_TIMEOUT_SECONDS", "120", func(c *Config) { assert.Equal(t, 120, c.Metadata.Translation.TimeoutSeconds) }},
			{"METADATA_TRANSLATION_TIMEOUT_SECONDS", "abc", func(c *Config) { assert.Equal(t, 60, c.Metadata.Translation.TimeoutSeconds) }},
			{"METADATA_TRANSLATION_APPLY_TO_PRIMARY", "true", func(c *Config) { assert.True(t, c.Metadata.Translation.ApplyToPrimary) }},
			{"METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET", "true", func(c *Config) { assert.True(t, c.Metadata.Translation.OverwriteExistingTarget) }},
		} {
			t.Run(tc.env+"="+tc.val, func(t *testing.T) {
				t.Setenv(tc.env, tc.val)
				cfg := DefaultConfig(nil, nil)
				ApplyEnvironmentOverrides(cfg)
				tc.check(cfg)
			})
		}

		for _, tc := range []struct{ orig, env, want string }{
			{"data/logs/javinizer.log", "/var/log/javinizer", "/var/log/javinizer/javinizer.log"},
			{"stdout", "/custom/logs", "stdout"},
			{"stdout,data/logs/javinizer.log", "/var/log", "stdout,/var/log/javinizer.log"},
			{"stderr", "/logs", "stderr"},
		} {
			t.Setenv("JAVINIZER_LOG_DIR", tc.env)
			cfg := DefaultConfig(nil, nil)
			cfg.Logging.Output = tc.orig
			ApplyEnvironmentOverrides(cfg)
			assert.Equal(t, tc.want, cfg.Logging.Output)
		}

		t.Setenv("LOG_LEVEL", "debug")
		t.Setenv("UMASK", "0077")
		t.Setenv("JAVINIZER_DB", "/custom/db.sqlite")
		t.Setenv("JAVINIZER_LOG_DIR", "/var/log/javinizer")
		mc := DefaultConfig(nil, nil)
		mc.Logging.Output = "data/logs/app.log"
		ApplyEnvironmentOverrides(mc)
		assert.Equal(t, "debug", mc.Logging.Level)
		assert.Equal(t, "0077", mc.System.Umask)
		assert.Equal(t, "/custom/db.sqlite", mc.Database.DSN)
		assert.Equal(t, "/var/log/javinizer/app.log", mc.Logging.Output)

		dc := DefaultConfig(nil, nil)
		dp := filepath.Join(t.TempDir(), "offline-dump.json")
		ApplyEnvironmentOverrides(dc, func(k string) string {
			if k == "JAVINIZER_R18DEV_DUMP_PATH" {
				return dp
			}
			return ""
		})
		assert.Equal(t, dp, dc.Metadata.R18DevDump.Path)
		assert.NoFileExists(t, dp)

		ap := filepath.Join(t.TempDir(), "api_security.yaml")
		require.NoError(t, os.WriteFile(ap, []byte("api:\n  security:\n    allowed_directories: [/home/user/videos, /media/storage]\n    denied_directories: [/tmp, /var]\n    max_files_per_scan: 5000\n    scan_timeout_seconds: 60\n    allowed_origins: [\"http://localhost:3000\"]\n"), 0o644))
		ac, err := Load(ap)
		require.NoError(t, err)
		assert.Equal(t, 5000, ac.API.Security.MaxFilesPerScan)
		assert.Equal(t, 60, ac.API.Security.ScanTimeoutSeconds)
	})

	t.Run("normalize and prepare", func(t *testing.T) {
		assert.False(t, normalize(nil))
		assert.False(t, normalizeTranslationConfig(nil))
		assert.False(t, normalizeField(nil, "d", true))
		emptyField := "  "
		assert.True(t, normalizeField(&emptyField, "d", false))
		assert.Equal(t, "d", emptyField)
		ch, err := Prepare(nil)
		assert.NoError(t, err)
		assert.False(t, ch)
		ch, err = PrepareForPersistence(nil)
		assert.NoError(t, err)
		assert.False(t, ch)
		ch, err = PrepareRuntime(nil)
		assert.NoError(t, err)
		assert.False(t, ch)

		var nilMode *models.DeepLMode
		assert.False(t, normalizeTranslationMode(nilMode, models.DeepLModeFree))
		m := models.DeepLMode("PRO")
		assert.True(t, normalizeTranslationMode(&m, models.DeepLModeFree))
		assert.Equal(t, models.DeepLModePro, m)
		assert.False(t, normalizeTranslationMode(&m, models.DeepLModeFree))
		m2 := models.DeepLMode("  ")
		assert.True(t, normalizeTranslationMode(&m2, models.DeepLModeFree))
		assert.Equal(t, models.DeepLModeFree, m2)

		cfg := DefaultConfig(nil, nil)
		require.NoError(t, cfg.Scrapers.Finalize(NewTestScraperConfigResolverInterface()))
		cfg.Database.Type, cfg.Scrapers.Referer = " SQLITE ", ""
		cfg.Scrapers.Overrides["r18dev"] = &models.ScraperSettings{}
		cfg.Scrapers.Overrides["javlibrary"] = &models.ScraperSettings{Language: " JA "}
		cfg.Metadata.Translation.Provider, cfg.Metadata.Translation.TimeoutSeconds = " OpenAI ", 0
		assert.True(t, normalize(cfg))
		assert.False(t, normalize(cfg))

		pe := DefaultConfig(nil, nil)
		pe.Scrapers.Priority = []string{}
		_, err = Prepare(pe)
		assert.ErrorContains(t, err, "scrapers.priority")
		pe.Scrapers.Priority = nil
		_, err = Prepare(pe)
		assert.ErrorContains(t, err, "scrapers.priority")
		pe.Scrapers.Priority = []string{"r18dev"}
		_, err = Prepare(pe)
		assert.NoError(t, err)
		pe.Metadata.Translation.Enabled, pe.Metadata.Translation.Provider, pe.Metadata.Translation.OpenAI.APIKey = true, "openai", ""
		_, err = Prepare(pe)
		assert.ErrorContains(t, err, "invalid configuration")
	})

	t.Run("settings hash and translation helpers", func(t *testing.T) {
		var zero TranslationConfig
		require.Equal(t, "14ebbacaedd97a45", zero.SettingsHash())
		thinking := true
		base := TranslationConfig{
			SourceLanguage: "  JA\t", TargetLanguage: " EN\n", ApplyToPrimary: true, OverwriteExistingTarget: true,
			Fields:           TranslationFieldsConfig{Title: true, Description: true, Maker: true, Series: true, Actresses: true},
			OpenAI:           OpenAITranslationConfig{Model: "model<&>\u2028"},
			OpenAICompatible: OpenAICompatibleTranslationConfig{Model: "model<&>\u2028", EnableThinking: &thinking},
			Anthropic:        AnthropicTranslationConfig{Model: "model<&>\u2028"},
			DeepL:            DeepLTranslationConfig{Mode: models.DeepLMode("pro")},
			Google:           GoogleTranslationConfig{Mode: models.GoogleMode("paid")},
		}
		for _, tc := range []struct{ provider, want string }{
			{"openai", "91d57144915f50f0"}, {"openai-compatible", "c75bac9e2cc74ada"},
			{"openai_compatible", "c965269be85ecdb0"}, {"anthropic", "3398faf30abfee92"},
			{"deepl", "c375744c7becfd2c"}, {"google", "6c09594a174a4604"}, {"custom", "554a42905cb48508"},
		} {
			c := base
			c.Provider = tc.provider
			require.Equal(t, tc.want, c.SettingsHash())
			c.Enabled, c.TimeoutSeconds, c.OpenAI.APIKey = true, 999, "k"
			require.Equal(t, tc.want, c.SettingsHash())
		}
		inv := base
		inv.Provider, inv.OpenAI.Model = "openai", "model\xff"
		enc, err := json.Marshal(settingsHashInput{Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true, OverwriteExistingTarget: true, Fields: base.Fields, OpenAIModel: "model\xff"})
		require.NoError(t, err)
		sum := sha256.Sum256(enc)
		require.Equal(t, hex.EncodeToString(sum[:8]), inv.SettingsHash())

		for _, tc := range []struct{ in, want string }{
			{"", ""}, {"auto", ""}, {" Auto ", ""}, {"vllm", "vllm"}, {"VLLM", "vllm"}, {"ollama", "ollama"},
			{"llama.cpp", "llama.cpp"}, {"llamacpp", "llama.cpp"}, {"llama_cpp", "llama.cpp"}, {"other", "other"},
			{"generic", "other"}, {"MyBackend", "mybackend"}, {"  vllm  ", "vllm"},
		} {
			assert.Equal(t, tc.want, (OpenAICompatibleTranslationConfig{BackendType: tc.in}).NormalizedBackendType())
		}
		for _, tc := range []struct {
			in   models.GoogleMode
			want models.GoogleMode
		}{{"", models.GoogleModeFree}, {"  ", models.GoogleModeFree}, {" FREE ", models.GoogleModeFree}, {" PaId ", models.GoogleModePaid}} {
			assert.Equal(t, tc.want, (TranslationConfig{Google: GoogleTranslationConfig{Mode: tc.in}}).EffectiveGoogleMode())
		}
		assert.False(t, (OpenAICompatibleTranslationConfig{}).EffectiveEnableThinking())
		tr, fa := true, false
		assert.True(t, (OpenAICompatibleTranslationConfig{EnableThinking: &tr}).EffectiveEnableThinking())
		assert.False(t, (OpenAICompatibleTranslationConfig{EnableThinking: &fa}).EffectiveEnableThinking())
	})
}
