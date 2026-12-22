package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyProfilesReload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		yaml     string
		wantKeys []string
		notKeys  []string
	}{
		{"backup deleted", "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      main: {url: http://main}\n      custom: {url: http://custom}\n", []string{"main", "custom"}, []string{"backup"}},
		{"main deleted", "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      backup: {url: http://backup}\n", []string{"backup"}, []string{"main", "custom"}},
		{"both built-ins deleted", "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      custom: {url: http://custom}\n", []string{"custom"}, []string{"main", "backup"}},
		{"only main retained", "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      main: {url: http://main}\n", []string{"main"}, []string{"backup", "custom"}},
		{"omitted retains defaults under proxy", "config_version: 3\nscrapers:\n  proxy:\n    enabled: false\n", []string{"main", "backup"}, nil},
		{"omitted retains defaults under scrapers", "config_version: 3\nscrapers:\n  priority: [r18dev]\n", []string{"main", "backup"}, nil},
		{"empty config retains defaults", "config_version: 3\n", []string{"main", "backup"}, nil},
		{"null clears all", "config_version: 3\nscrapers:\n  proxy:\n    profiles: null\n", nil, []string{"main", "backup"}},
		{"null tombstone stripped", "config_version: 3\nscrapers:\n  proxy:\n    default_profile: main\n    profiles:\n      main: {url: http://main}\n      backup: null\n      custom: {url: http://custom}\n", []string{"main", "custom"}, []string{"backup"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := newMemStorage()
			writeConfigYAML(t, cs, "/cfg/config.yaml", tc.yaml)
			loaded, err := cs.Load("/cfg/config.yaml")
			require.NoError(t, err)
			assertProfileKeys(t, loaded.Scrapers.Proxy.Profiles, tc.wantKeys, tc.notKeys)
		})
	}

	t.Run("download_proxy null and per-scraper tombstone", func(t *testing.T) {
		t.Parallel()
		cs := newMemStorage()
		writeConfigYAML(t, cs, "/cfg/dl.yaml", "config_version: 3\noutput:\n  download_proxy:\n    profiles: null\n")
		loaded, err := cs.Load("/cfg/dl.yaml")
		require.NoError(t, err)
		assert.Empty(t, loaded.Output.Download.DownloadProxy.Profiles)

		writeConfigYAML(t, cs, "/cfg/ps.yaml", "config_version: 3\nscrapers:\n  r18dev:\n    proxy:\n      profiles:\n        seed: {url: http://seed}\n        extra: null\n")
		loaded2, err := cs.Load("/cfg/ps.yaml")
		require.NoError(t, err)
		require.NotNil(t, loaded2.Scrapers.Overrides["r18dev"].Proxy)
		assertProfileKeys(t, loaded2.Scrapers.Overrides["r18dev"].Proxy.Profiles, []string{"seed"}, []string{"extra"})
	})

	t.Run("save delete reload roundtrip and fresh JSON", func(t *testing.T) {
		t.Parallel()
		cs := newMemStorage()
		path := "/cfg/config.yaml"
		writeConfigYAML(t, cs, path, "config_version: 3\nscrapers:\n  proxy:\n    profiles:\n      main: {url: http://main}\n      backup: {url: http://backup}\n      custom: {url: http://custom}\n")
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://main"}, "custom": {URL: "http://custom"}}
		ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
		require.NoError(t, err)
		require.NoError(t, cs.SaveSparse(cfg, path, ctx))
		raw, err := afero.ReadFile(cs.fs, path)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "backup:")
		loaded, err := cs.Load(path)
		require.NoError(t, err)
		assertProfileKeys(t, loaded.Scrapers.Proxy.Profiles, []string{"main", "custom"}, []string{"backup"})

		var fresh Config
		require.NoError(t, json.Unmarshal([]byte(`{"scrapers":{"proxy":{"profiles":{"main":{"url":"http://main"}}}}}`), &fresh))
		assertProfileKeys(t, fresh.Scrapers.Proxy.Profiles, []string{"main"}, []string{"backup"})
	})
}

func TestProxyProfilesRoundTrip_DownloadAndPerScraper(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		initial string
		keep    map[string]models.ProxyProfile
		want    []string
		absent  []string
		alias   bool
	}{
		{"mapping replaces built-ins", "config_version: 3\noutput:\n  download_proxy:\n    profiles:\n      main: {url: http://dl-main}\n      backup: {url: http://dl-backup}\n", map[string]models.ProxyProfile{"main": {URL: "http://dl-main"}, "custom": {URL: "http://dl-custom"}}, []string{"main", "custom"}, []string{"backup"}, false},
		{"tombstone stripped", "config_version: 3\noutput:\n  download_proxy:\n    profiles:\n      main: {url: http://dl-main}\n      backup: null\n      custom: {url: http://dl-custom}\n", map[string]models.ProxyProfile{"main": {URL: "http://dl-main"}, "custom": {URL: "http://dl-custom"}}, []string{"main", "custom"}, []string{"backup"}, false},
		{"aliased resolved", "config_version: 3\noutput:\n  download_proxy:\n    profiles:\n      main: &main\n        url: http://dl-main\n      backup: *main\n", map[string]models.ProxyProfile{"main": {URL: "http://dl-main"}}, []string{"main"}, []string{"backup"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := newMemStorage()
			path := "/cfg/config.yaml"
			writeConfigYAML(t, cs, path, tc.initial)
			cfg := DefaultConfig(nil, nil)
			cfg.Output.Download.DownloadProxy.Profiles = tc.keep
			ctx, err := BuildSparseSaveContextWithScrapers(nil, nil)
			require.NoError(t, err)
			require.NoError(t, cs.SaveSparse(cfg, path, ctx))
			raw, err := afero.ReadFile(cs.fs, path)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "backup:")
			if tc.alias {
				assert.Equal(t, 1, strings.Count(string(raw), "main:"))
			}
			loaded, err := cs.Load(path)
			require.NoError(t, err)
			assertProfileKeys(t, loaded.Output.Download.DownloadProxy.Profiles, tc.want, tc.absent)
		})
	}

	t.Run("per-scraper download_proxy partial", func(t *testing.T) {
		t.Parallel()
		cs := newMemStorage()
		path := "/cfg/config.yaml"
		writeConfigYAML(t, cs, path, "config_version: 3\nscrapers:\n  r18dev:\n    download_proxy:\n      profiles:\n        seed: {url: http://dl-seed}\n        extra: {url: http://dl-extra}\n")
		defaults := map[string]models.ScraperSettings{"r18dev": {DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"seed": {}, "extra": {}}}}}
		cfg := DefaultConfig(nil, nil)
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {DownloadProxy: &models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"seed": {URL: "http://dl-seed"}}}}}
		ctx, err := BuildSparseSaveContextWithScrapers([]string{"r18dev"}, defaults)
		require.NoError(t, err)
		require.NoError(t, cs.SaveSparse(cfg, path, ctx))
		raw, err := afero.ReadFile(cs.fs, path)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "extra:")
		loaded, err := cs.Load(path)
		require.NoError(t, err)
		assertProfileKeys(t, loaded.Scrapers.Overrides["r18dev"].DownloadProxy.Profiles, []string{"seed"}, []string{"extra"})
	})

	t.Run("JSON reused struct matrix", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			body     string
			wantKeys []string
			notKeys  []string
		}{
			{"omitted", `{"enabled":true}`, []string{"main", "backup"}, nil},
			{"mapping", `{"profiles":{"main":{"url":"http://x"},"custom":{"url":"http://c"}}}`, []string{"main", "custom"}, []string{"backup"}},
			{"null", `{"profiles":null}`, nil, []string{"main", "backup"}},
			{"tombstone", `{"profiles":{"main":{"url":"http://x"},"backup":null}}`, []string{"main"}, []string{"backup"}},
		}
		for _, tc := range cases {
			t.Run("global/"+tc.name, func(t *testing.T) {
				cfg := DefaultConfig(nil, nil)
				require.NoError(t, json.Unmarshal([]byte(`{"scrapers":{"proxy":`+tc.body+`}}`), cfg))
				assertProfileKeys(t, cfg.Scrapers.Proxy.Profiles, tc.wantKeys, tc.notKeys)
			})
			t.Run("output/"+tc.name, func(t *testing.T) {
				cfg := DefaultConfig(nil, nil)
				cfg.Output.Download.DownloadProxy.Profiles = map[string]models.ProxyProfile{"main": {}, "backup": {}}
				require.NoError(t, json.Unmarshal([]byte(`{"output":{"download_proxy":`+tc.body+`}}`), cfg))
				assertProfileKeys(t, cfg.Output.Download.DownloadProxy.Profiles, tc.wantKeys, tc.notKeys)
			})
			for _, key := range []string{"proxy", "download_proxy"} {
				t.Run(key+"/"+tc.name, func(t *testing.T) {
					seed := map[string]models.ProxyProfile{"main": {URL: "s1"}, "backup": {URL: "s2"}}
					var ss models.ScraperSettings
					if key == "proxy" {
						ss.Proxy = &models.ProxyConfig{Profiles: seed}
					} else {
						ss.DownloadProxy = &models.ProxyConfig{Profiles: seed}
					}
					require.NoError(t, json.Unmarshal([]byte(`{"`+key+`":`+tc.body+`}`), &ss))
					got := ss.Proxy
					if key == "download_proxy" {
						got = ss.DownloadProxy
					}
					assertProfileKeys(t, got.Profiles, tc.wantKeys, tc.notKeys)
				})
			}
		}
	})
}

func TestProxyResolutionRegressions(t *testing.T) {
	global := models.ProxyConfig{
		Enabled:        true,
		DefaultProfile: "main",
		Profiles: map[string]models.ProxyProfile{
			"main":     {URL: "http://main:8080", Username: "u", Password: "p"},
			"specific": {URL: "http://spec:9090"},
			"backup":   {URL: "http://back:8080"},
		},
	}
	assert.Equal(t, models.ScraperProxyModeDirect, models.ResolveScraperProxyMode(global, &models.ProxyConfig{Enabled: false}))
	assert.Equal(t, models.ScraperProxyModeDirect, models.ResolveScraperProxyMode(models.ProxyConfig{Enabled: false}, &models.ProxyConfig{Enabled: true, Profile: "main"}))
	assert.Equal(t, models.ScraperProxyModeInherit, models.ResolveScraperProxyMode(global, nil))
	assert.Equal(t, "http://main:8080", models.ResolveScraperProxy(global, nil).URL)
	assert.Equal(t, models.ScraperProxyModeDirect, models.ResolveScraperProxyMode(global, &models.ProxyConfig{Profile: "backup"}))
	assert.Equal(t, models.ScraperProxyModeSpecific, models.ResolveScraperProxyMode(global, &models.ProxyConfig{Enabled: true, Profile: "backup"}))

	resolved := models.ResolveScraperProxy(global, &models.ProxyConfig{Enabled: true, Profile: "specific"})
	assert.Equal(t, "http://spec:9090", resolved.URL)
	assert.Equal(t, "u", resolved.Username)
	assert.Equal(t, "p", resolved.Password)

	assert.NoError(t, validateProxyProfileRef("scrapers.javlibrary.proxy", &models.ProxyConfig{Enabled: true}, global.Profiles))
	assert.NoError(t, validateProxyProfileRef("scrapers.javlibrary.proxy", &models.ProxyConfig{Enabled: true, Profile: "main"}, global.Profiles))
	assert.Error(t, validateProxyProfileRef("scrapers.javlibrary.proxy", &models.ProxyConfig{Enabled: true, Profile: "nonexistent"}, global.Profiles))
}
