package scraperconfig

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func overrideFixture() ActressNameOverrides {
	return ActressNameOverrides{"aa6sc": {SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"}}
}

func TestScraperSettings_CloneAndMerge(t *testing.T) {
	t.Parallel()

	var zero ScraperSettings
	assert.Equal(t, zero, zero.Clone())

	s := ScraperSettings{
		Enabled: true, Language: "ja", Timeout: 30, RateLimit: 1000, RetryCount: 3, UserAgent: "ua",
		BaseURL: "https://example.com", UseFlareSolverr: true, UseBrowser: true,
		Proxy:                  &ProxyConfig{Enabled: true, Profile: "p", Profiles: map[string]ProxyProfile{"p1": {URL: "http://p1"}}},
		DownloadProxy:          &ProxyConfig{Enabled: true, Profile: "dl", Profiles: map[string]ProxyProfile{"d1": {URL: "http://d1"}}},
		ScrapeActress:          boolPtr(true),
		RespectRetryAfter:      boolPtr(true),
		Cookies:                map[string]string{"k": "v"},
		ActressNameOverrides:   overrideFixture(),
		ExtraPlaceholderHashes: []string{"h1"},
	}
	cp := s.Clone()
	cp.Proxy.Profile, cp.Proxy.Profiles["p1"], cp.DownloadProxy.Profile = "mod", ProxyProfile{URL: "mod"}, "mod"
	*cp.ScrapeActress, *cp.RespectRetryAfter = false, false
	cp.Cookies["k"], cp.ExtraPlaceholderHashes[0] = "mod", "mod"
	delete(cp.ActressNameOverrides, "aa6sc")
	assert.Equal(t, "p", s.Proxy.Profile)
	assert.Equal(t, "http://p1", s.Proxy.Profiles["p1"].URL)
	assert.Equal(t, "dl", s.DownloadProxy.Profile)
	assert.True(t, *s.ScrapeActress && *s.RespectRetryAfter)
	assert.Equal(t, "v", s.Cookies["k"])
	assert.Len(t, s.ActressNameOverrides, 1)
	assert.Equal(t, "h1", s.ExtraPlaceholderHashes[0])

	defaults := ScraperSettings{
		Enabled: true, Language: "en", UserAgent: "Javinizer/1.0", BaseURL: "https://default.com", APIKey: "key",
		RateLimit: 500, Timeout: 30, RetryCount: 3, PlaceholderThresholdKB: 10,
		ScrapeActress: boolPtr(true), RespectRetryAfter: boolPtr(true),
		Proxy: &ProxyConfig{Enabled: true}, DownloadProxy: &ProxyConfig{Enabled: true},
		UseFlareSolverr: true, UseBrowser: true, ScrapeBonusScreens: true,
		Cookies: map[string]string{"a": "b"}, ExtraPlaceholderHashes: []string{"h"}, ActressNameOverrides: overrideFixture(),
	}
	var merged ScraperSettings
	merged.MergeDefaultsFrom(defaults)
	assert.Equal(t, "en", merged.Language)
	assert.Equal(t, "Javinizer/1.0", merged.UserAgent)
	assert.Equal(t, "https://default.com", merged.BaseURL)
	assert.Equal(t, "key", merged.APIKey)
	assert.Equal(t, [4]int{500, 30, 3, 10}, [4]int{merged.RateLimit, merged.Timeout, merged.RetryCount, merged.PlaceholderThresholdKB})
	assert.True(t, *merged.ScrapeActress && *merged.RespectRetryAfter)
	*merged.ScrapeActress, *merged.RespectRetryAfter = false, false
	assert.True(t, *defaults.ScrapeActress && *defaults.RespectRetryAfter)
	assert.False(t, merged.Enabled || merged.UseFlareSolverr || merged.UseBrowser || merged.ScrapeBonusScreens)
	assert.Nil(t, merged.Proxy)
	assert.Nil(t, merged.DownloadProxy)
	assert.Nil(t, merged.Cookies)
	assert.Nil(t, merged.ExtraPlaceholderHashes)
	assert.Empty(t, merged.ActressNameOverrides)

	override := ScraperSettings{
		Language: "ja", UserAgent: "c", BaseURL: "https://c", APIKey: "k",
		RateLimit: 100, Timeout: 10, RetryCount: 1, PlaceholderThresholdKB: 5,
		ScrapeActress: boolPtr(false), RespectRetryAfter: boolPtr(false),
	}
	override.MergeDefaultsFrom(defaults)
	assert.Equal(t, "ja", override.Language)
	assert.Equal(t, 100, override.RateLimit)
	assert.False(t, *override.ScrapeActress || *override.RespectRetryAfter)

	rl := ScraperSettings{Enabled: true}
	rl.SetRateLimit(0)
	rl.MergeDefaultsFrom(defaults)
	assert.Zero(t, rl.RateLimit)
	out, err := yaml.Marshal(&rl)
	require.NoError(t, err)
	assert.Contains(t, string(out), "rate_limit: 0")

	for _, tc := range []struct {
		name                   string
		setPres                *bool
		initEn, defEn, wantEff bool
	}{
		{"prog_false", nil, false, true, false},
		{"prog_true", nil, true, false, true},
		{"omitted_true", boolPtr(false), false, true, true},
		{"omitted_false", boolPtr(false), false, false, false},
		{"explicit_false", boolPtr(true), false, true, false},
		{"explicit_true", boolPtr(true), true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := ScraperSettings{Enabled: tc.initEn}
			if tc.setPres != nil {
				st.SetEnabledPresence(*tc.setPres)
			}
			assert.Equal(t, tc.wantEff, st.EffectiveEnabled(tc.defEn))
			cloned := st.Clone()
			cloned.MergeEnabledDefault(ScraperSettings{Enabled: tc.defEn})
			assert.Equal(t, tc.wantEff, cloned.Enabled)
		})
	}
}

func TestScraperSettings_AccessorsAndValidate(t *testing.T) {
	t.Parallel()

	var nilS *ScraperSettings
	assert.True(t, nilS.ShouldScrapeActress(true) && !nilS.ShouldScrapeActress(false))
	assert.True(t, nilS.ShouldRespectRetryAfter(true) && !nilS.ShouldRespectRetryAfter(false))
	assert.False(t, nilS.ShouldUseBrowser(true) || nilS.HasExplicitRetryCount())
	assert.ErrorContains(t, nilS.Validate("r18dev"), "r18dev: config is nil")

	empty := &ScraperSettings{}
	assert.True(t, empty.ShouldScrapeActress(true) && !empty.ShouldRespectRetryAfter(false) && !empty.ShouldUseBrowser(true))
	WithScrapeActress(true)(empty)
	WithBrowser(true)(empty)
	assert.True(t, empty.ShouldScrapeActress(false) && !empty.ShouldUseBrowser(false) && empty.ShouldUseBrowser(true))
	empty.ScrapeActress, empty.RespectRetryAfter = boolPtr(false), boolPtr(true)
	assert.True(t, !empty.ShouldScrapeActress(true) && empty.ShouldRespectRetryAfter(false))

	assert.NoError(t, (&ScraperSettings{Enabled: false}).Validate("r18dev"))
	valid := &ScraperSettings{Enabled: true, Language: "  JA  ", RateLimit: 100, RetryCount: 3}
	require.NoError(t, valid.Validate("r18dev"))
	assert.Equal(t, "ja", valid.Language)
	assert.ErrorContains(t, (&ScraperSettings{Enabled: true, RateLimit: -1}).Validate("r18dev"), "rate_limit must be non-negative")
	assert.ErrorContains(t, (&ScraperSettings{Enabled: true, RetryCount: -1}).Validate("javbus"), "retry_count must be non-negative")
	assert.ErrorContains(t, (&ScraperSettings{Enabled: true, Timeout: -1}).Validate("dmm"), "timeout must be non-negative")

	for _, tc := range []struct {
		name, id string
		rule     ActressNameOverride
		valid    bool
	}{
		{"valid", "aa6sc", overrideFixture()["aa6sc"], true},
		{"whitespace", "aa6sc", ActressNameOverride{" Yorimoto　 Shiori ", " Shiori ", "Yorimoto"}, true},
		{"given_first", "jnka", ActressNameOverride{"Jenna Jameson", "Jenna", "Jameson"}, true},
		{"empty_id", "", overrideFixture()["aa6sc"], false},
		{"long_id", strings.Repeat("a", 65), overrideFixture()["aa6sc"], false},
		{"missing_first", "aa6sc", ActressNameOverride{"Yorimoto Shiori", "", "Yorimoto Shiori"}, false},
		{"native", "aa6sc", ActressNameOverride{"依本 しおり", "しおり", "依本"}, false},
		{"rename", "aa6sc", ActressNameOverride{"Yorimoto Shiori", "Other", "Person"}, false},
	} {
		err := (&ScraperSettings{Enabled: true, ActressNameOverrides: ActressNameOverrides{tc.id: tc.rule}}).Validate("javlibrary")
		if tc.valid {
			require.NoError(t, err, tc.name)
		} else {
			require.ErrorContains(t, err, "actress_name_overrides", tc.name)
		}
	}
	require.ErrorContains(t, (&ScraperSettings{ActressNameOverrides: overrideFixture()}).Validate("dmm"), "only by javlibrary")
	require.NoError(t, ActressNameOverrides(nil).Validate("dmm"))
}

func TestScraperSettings_PresenceAndSerialization(t *testing.T) {
	t.Parallel()

	defaults := ScraperSettings{RateLimit: 500, Timeout: 30, RetryCount: 3}
	codecs := []struct {
		name   string
		decode func([]byte, any) error
		encode func(any) ([]byte, error)
	}{
		{"json", json.Unmarshal, json.Marshal},
		{"yaml", yaml.Unmarshal, yaml.Marshal},
	}

	for _, tc := range []struct {
		name, j, y string
		want       [3]int
	}{
		{"omitted", `{}`, `{}`, [3]int{500, 30, 3}},
		{"zero", `{"rate_limit":0,"timeout":0,"retry_count":0}`, "rate_limit: 0\ntimeout: 0\nretry_count: 0", [3]int{}},
		{"nonzero", `{"rate_limit":100,"timeout":20,"retry_count":2}`, "rate_limit: 100\ntimeout: 20\nretry_count: 2", [3]int{100, 20, 2}},
		{"null", `{"rate_limit":null,"timeout":null,"retry_count":null}`, "rate_limit: null\ntimeout: null\nretry_count: null", [3]int{500, 30, 3}},
		{"legacy_zero", `{"request_delay":0,"max_retries":0}`, "request_delay: 0\nmax_retries: 0", [3]int{0, 30, 0}},
		{"canonical_wins", `{"rate_limit":0,"request_delay":100,"retry_count":null,"max_retries":2}`, "request_delay: 100\nrate_limit: 0\nmax_retries: 2\nretry_count: null", [3]int{0, 30, 3}},
	} {
		for _, c := range codecs {
			in := tc.j
			if c.name == "yaml" {
				in = tc.y
			}
			var orig ScraperSettings
			require.NoError(t, c.decode([]byte(in), &orig))
			data, err := c.encode(map[string]ScraperSettings{"t": orig})
			require.NoError(t, err)
			var rt map[string]ScraperSettings
			require.NoError(t, c.decode(data, &rt))
			v := rt["t"]
			got := v.Clone()
			got.MergeDefaultsFrom(defaults)
			assert.Equal(t, tc.want, [3]int{got.RateLimit, got.Timeout, got.RetryCount}, tc.name+"/"+c.name)
		}
	}

	var ym ScraperSettings
	require.NoError(t, yaml.Unmarshal([]byte("<<: &d {timeout: 0, request_delay: 0, max_retries: 0}\nrate_limit: 12"), &ym))
	ym.MergeDefaultsFrom(defaults)
	assert.Equal(t, [3]int{12, 0, 0}, [3]int{ym.RateLimit, ym.Timeout, ym.RetryCount})
	assert.True(t, ym.HasExplicitRetryCount())

	for _, in := range []string{`{"timeout":"bad"}`, `{"retry_count":0,"request_delay":"bad"}`, `{"max_retries":[]}`, `[]`} {
		orig := ScraperSettings{Timeout: 20, RetryCount: 2}
		before := orig.Clone()
		require.Error(t, json.Unmarshal([]byte(in), &orig))
		assert.Equal(t, before, orig)
	}
	for _, in := range []string{"timeout: bad", "request_delay: bad", "max_retries: []", "&loop {<<: *loop}", "<<: [2]"} {
		orig := ScraperSettings{Timeout: 20, RetryCount: 2}
		before := orig.Clone()
		require.Error(t, yaml.Unmarshal([]byte(in), &orig))
		assert.Equal(t, before, orig)
	}

	for _, c := range codecs {
		for _, tc := range []struct {
			j, y    string
			count   int
			wantErr bool
		}{
			{`{}`, `{}`, 1, false},
			{`{"actress_name_overrides":{}}`, `actress_name_overrides: {}`, 0, false},
			{`{"actress_name_overrides":null}`, `actress_name_overrides: null`, 0, false},
			{`{"actress_name_overrides":42}`, `actress_name_overrides: 42`, 1, true},
		} {
			s := ScraperSettings{ActressNameOverrides: overrideFixture()}
			in := tc.j
			if c.name == "yaml" {
				in = tc.y
			}
			err := c.decode([]byte(in), &s)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, s.ActressNameOverrides, tc.count)
		}
	}

	full := ScraperSettings{
		Enabled: true, Language: "ja", Proxy: &ProxyConfig{Enabled: true, Profile: "main"},
		DownloadProxy: &ProxyConfig{Enabled: true, Profile: "dl"}, BaseURL: "https://example.com", APIKey: "secret",
		ScrapeActress: boolPtr(false), RespectRetryAfter: boolPtr(false), Cookies: map[string]string{"s": "1"},
		PlaceholderThresholdKB: 4, ExtraPlaceholderHashes: []string{"h1"}, ScrapeBonusScreens: true,
		FallbackOnly: true, ActressThumbFromDB: true, ActressNameOverrides: overrideFixture(),
	}
	full.SetEnabledPresence(true)
	require.NoError(t, json.Unmarshal([]byte(`{"timeout":0,"rate_limit":0,"retry_count":0}`), &full))
	jb, err := json.Marshal(full)
	require.NoError(t, err)
	yb, err := yaml.Marshal(full)
	require.NoError(t, err)
	assert.NotContains(t, string(yb), "enabledDecoded")
	var ymMap map[string]any
	require.NoError(t, yaml.Unmarshal(yb, &ymMap))
	yAsJ, err := json.Marshal(ymMap)
	require.NoError(t, err)
	require.JSONEq(t, string(jb), string(yAsJ))

	var nilPtr *ScraperSettings
	nb, err := yaml.Marshal(nilPtr)
	require.NoError(t, err)
	assert.Equal(t, "null\n", string(nb))
	nb, err = json.Marshal(nilPtr)
	require.NoError(t, err)
	assert.Equal(t, "null", string(nb))
}

func TestFlareSolverrAndBrowserConfigValidate(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&FlareSolverrConfig{Enabled: false}).Validate("fs"))
	for _, tc := range []struct {
		name string
		cfg  FlareSolverrConfig
		err  string
	}{
		{"missing url", FlareSolverrConfig{Enabled: true, Timeout: 30, MaxRetries: 1, SessionTTL: 60}, "fs.url"},
		{"bad timeout", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 0, MaxRetries: 1, SessionTTL: 60}, "fs.timeout"},
		{"bad retries", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 11, SessionTTL: 60}, "fs.max_retries"},
		{"bad ttl", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 1, SessionTTL: 10}, "fs.session_ttl"},
		{"valid", FlareSolverrConfig{Enabled: true, URL: "http://x", Timeout: 30, MaxRetries: 1, SessionTTL: 60}, ""},
	} {
		t.Run("flaresolverr_"+tc.name, func(t *testing.T) {
			err := tc.cfg.Validate("fs")
			if tc.err == "" {
				assert.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
		})
	}
	validBrowser := BrowserConfig{Enabled: true, Timeout: 30, MaxRetries: 1, WindowWidth: 1280, WindowHeight: 720, SlowMo: 10}
	assert.NoError(t, (&BrowserConfig{Enabled: false}).Validate("br"))
	assert.NoError(t, validBrowser.Validate("br"))
	for _, tc := range []struct {
		name string
		mod  func(*BrowserConfig)
		err  string
	}{
		{"bad timeout", func(c *BrowserConfig) { c.Timeout = 0 }, "br.timeout"},
		{"bad retries", func(c *BrowserConfig) { c.MaxRetries = 11 }, "br.max_retries"},
		{"bad width", func(c *BrowserConfig) { c.WindowWidth = 100 }, "br.window_width"},
		{"bad height", func(c *BrowserConfig) { c.WindowHeight = 100 }, "br.window_height"},
		{"bad slowmo", func(c *BrowserConfig) { c.SlowMo = 6000 }, "br.slow_mo"},
		{"missing binary", func(c *BrowserConfig) { c.BinaryPath = filepath.Join(t.TempDir(), "missing") }, "br.binary_path"},
	} {
		t.Run("browser_"+tc.name, func(t *testing.T) {
			cfg := validBrowser
			tc.mod(&cfg)
			require.ErrorContains(t, cfg.Validate("br"), tc.err)
		})
	}
}
