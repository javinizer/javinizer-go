package scraperconfig

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func seedProxyConfig() ProxyConfig {
	return ProxyConfig{
		Enabled: true, Profile: "seed", DefaultProfile: "seed-default",
		Profiles: map[string]ProxyProfile{"main": {URL: "seed-main"}, "backup": {URL: "seed-backup"}},
	}
}

func assertProfiles(t *testing.T, p ProxyConfig, wantKeys, notKeys []string, wantURL map[string]string) {
	t.Helper()
	for _, k := range wantKeys {
		assert.Contains(t, p.Profiles, k)
	}
	for _, k := range notKeys {
		assert.NotContains(t, p.Profiles, k)
	}
	for k, u := range wantURL {
		assert.Equal(t, u, p.Profiles[k].URL)
	}
}

func assertProxyErrUnchanged(t *testing.T, wantSub string, unmarshal func(*ProxyConfig) error) {
	t.Helper()
	p := seedProxyConfig()
	err := unmarshal(&p)
	require.Error(t, err)
	if wantSub != "" {
		assert.Contains(t, err.Error(), wantSub)
	}
	assert.Equal(t, seedProxyConfig(), p)
}

func TestProxyConfig_UnmarshalYAML(t *testing.T) {
	t.Parallel()

	pNil := seedProxyConfig()
	require.NoError(t, (&pNil).UnmarshalYAML(nil))
	assert.Equal(t, seedProxyConfig(), pNil)

	var pNull ProxyConfig
	require.NoError(t, yaml.Unmarshal([]byte("proxy:\n"), &pNull))

	var prof ProxyProfile
	require.NoError(t, yaml.Unmarshal([]byte("url: http://x\nfuture_field: value\n"), &prof))
	assert.Equal(t, "http://x", prof.URL)

	seeded := func() *ProxyConfig {
		return &ProxyConfig{Profile: "seed", Profiles: map[string]ProxyProfile{"main": {URL: "seed-main"}, "backup": {URL: "seed-backup"}}}
	}
	for _, tc := range []struct {
		name, input       string
		seed              bool
		wantKeys, notKeys []string
		wantURL           map[string]string
		wantEn            *bool
	}{
		{"valid_unknown", "enabled: true\nprofile: main\ndefault_profile: main\nfuture: x\nprofiles:\n  main: {url: http://proxy:8080, username: u, password: p}\n", false, []string{"main"}, nil, map[string]string{"main": "http://proxy:8080"}, boolPtr(true)},
		{"omitted_retains", "enabled: true\n", true, []string{"main", "backup"}, nil, nil, boolPtr(true)},
		{"mapping_replaces", "profiles:\n  main: {url: http://main}\n  custom: {url: http://custom}\n", true, []string{"main", "custom"}, []string{"backup"}, nil, nil},
		{"null_clears", "profiles: null\n", true, nil, []string{"main", "backup"}, nil, nil},
		{"tombstone_stripped", "profiles:\n  main: {url: http://main}\n  backup: null\n", true, []string{"main"}, []string{"backup"}, nil, nil},
		{"aliased_entries", "profiles:\n  seed: &s {url: http://seed}\n  extra: *s\n", false, []string{"seed", "extra"}, nil, map[string]string{"extra": "http://seed"}, nil},
		{"mixed_case_ignored", "Profiles:\n  main: {url: http://x}\n", false, nil, []string{"main"}, nil, nil},
		{"merge_profiles_tombstone", "<<: &b\n  enabled: true\n  profiles: {main: {url: http://main}, backup: null}\n", true, []string{"main"}, []string{"backup"}, map[string]string{"main": "http://main"}, boolPtr(true)},
		{"seq_merge_earlier_wins", "a: &a\n  profiles: {main: {url: http://main}}\nb: &b\n  profiles: {extra: {url: http://extra}}\n<<: [*a, *b]\n", true, []string{"main"}, []string{"extra", "backup"}, map[string]string{"main": "http://main"}, nil},
		{"quoted_merge_ignored", "\"<<\": &b\n  enabled: true\n  url: http://legacy\n  profiles: {custom: {url: http://m}}\n", true, []string{"main", "backup"}, []string{"custom"}, nil, boolPtr(false)},
		{"profiles_merge_null", "profiles:\n  <<: &b {main: null, backup: null}\n  custom: {url: http://c}\n", true, []string{"custom"}, []string{"main", "backup"}, nil, nil},
		{"profiles_merge_override", "profiles:\n  <<: &b {main: null, other: {url: http://in}}\n  main: {url: http://main}\n  other: {url: http://dir}\n", false, []string{"main", "other"}, nil, map[string]string{"main": "http://main", "other": "http://dir"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var p ProxyConfig
			if tc.seed {
				p = *seeded()
			}
			require.NoError(t, yaml.Unmarshal([]byte(tc.input), &p))
			assertProfiles(t, p, tc.wantKeys, tc.notKeys, tc.wantURL)
			if tc.wantEn != nil {
				assert.Equal(t, *tc.wantEn, p.Enabled)
			}
		})
	}

	for _, tc := range []struct{ name, input, wantSub string }{
		{"legacy_url", "url: http://x\n", "no longer supported"},
		{"legacy_user", "username: u\n", "no longer supported"},
		{"legacy_pass", "password: p\n", "no longer supported"},
		{"legacy_mixed", "Use_Main_Proxy: true\n", "no longer supported"},
		{"legacy_merge", "<<: &b\n  url: http://x\n", "no longer supported"},
		{"legacy_seq_merge", "a: &a\n  username: u\n<<: [*a]\n", "no longer supported"},
		{"profiles_type", "profiles:\n  main: [1, 2]\n", ""},
		{"enabled_type", "enabled: [1, 2]\n", ""},
		{"late_field", "profiles:\n  main: {url: http://m}\nenabled: [1, 2]\n", ""},
		{"merge_late_field", "<<: &b\n  profiles: {main: {url: http://m}}\nenabled: [1, 2]\n", ""},
		{"self_cycle", "<<: &a\n  enabled: true\n  <<: *a\n", "cycle"},
		{"profiles_cycle", "profiles:\n  <<: &a\n    main: null\n    <<: *a\n", "cycle"},
	} {
		t.Run("err_"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertProxyErrUnchanged(t, tc.wantSub, func(p *ProxyConfig) error { return yaml.Unmarshal([]byte(tc.input), p) })
		})
	}
}

func TestYAMLHelpers(t *testing.T) {
	t.Parallel()

	assert.Nil(t, resolveAlias(nil))
	scalar := &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}
	assert.Equal(t, scalar, resolveAlias(scalar))
	target := &yaml.Node{Kind: yaml.MappingNode}
	assert.Equal(t, target, resolveAlias(&yaml.Node{Kind: yaml.AliasNode, Alias: &yaml.Node{Kind: yaml.AliasNode, Alias: target}}))
	assert.Nil(t, resolveAlias(&yaml.Node{Kind: yaml.AliasNode, Alias: nil}))

	parseNode := func(s string) *yaml.Node {
		var root yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(s), &root))
		return root.Content[0]
	}
	keys, err := effectiveMappingKeys(nil)
	require.NoError(t, err)
	assert.Nil(t, keys)
	keys, err = effectiveMappingKeys(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str"})
	require.NoError(t, err)
	assert.Nil(t, keys)

	keys, err = effectiveMappingKeys(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "<<", Tag: "!!str"},
		{Kind: yaml.AliasNode, Alias: &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "enabled", Tag: "!!str"},
			{Kind: yaml.ScalarNode, Value: "true", Tag: "!!bool"},
		}}},
		{Kind: yaml.ScalarNode, Value: "<<", Tag: "!!merge"},
		{Kind: yaml.AliasNode, Alias: nil},
	}})
	require.NoError(t, err)
	assert.Contains(t, keys, "<<")
	assert.NotContains(t, keys, "enabled")

	keys, err = effectiveMappingKeys(parseNode("inner: &i\n  x: in\nouter: &o\n  <<: *i\n  x: out\n<<: *o\n"))
	require.NoError(t, err)
	assert.Equal(t, "out", keys["x"].Value)
	keys, err = effectiveMappingKeys(parseNode("a: &a\n  s: a\nb: &b\n  s: b\n<<: [*a, *b]\n"))
	require.NoError(t, err)
	assert.Equal(t, "a", keys["s"].Value)
	keys, err = effectiveMappingKeys(parseNode("<<: scalar\nenabled: true\n"))
	require.NoError(t, err)
	assert.Contains(t, keys, "enabled")
	_, err = effectiveMappingKeys(parseNode("<<: &a\n  <<: *a\n"))
	require.ErrorContains(t, err, "cycle")
	_, err = effectiveMappingKeys(parseNode("seq: &s\n  - *s\n<<: *s\n"))
	require.ErrorContains(t, err, "cycle")

	profs := map[string]ProxyProfile{"main": {URL: "http://m"}, "backup": {}}
	stripNullProfileEntries(nil, profs)
	stripNullProfileEntries(map[string]*yaml.Node{"backup": {Kind: yaml.ScalarNode, Tag: "!!null"}}, nil)
	stripNullProfileEntries(map[string]*yaml.Node{"main": {Kind: yaml.MappingNode}, "backup": {Kind: yaml.ScalarNode, Tag: "!!null"}}, profs)
	assert.Contains(t, profs, "main")
	assert.NotContains(t, profs, "backup")
}

func TestProxyConfig_UnmarshalJSON(t *testing.T) {
	t.Parallel()

	pNull := seedProxyConfig()
	require.NoError(t, json.Unmarshal([]byte(`null`), &pNull))
	require.NoError(t, (&pNull).UnmarshalJSON([]byte(`  null  `)))
	assert.Equal(t, seedProxyConfig(), pNull)

	var prof ProxyProfile
	require.NoError(t, json.Unmarshal([]byte(`{"URL":"http://x","username":"u","password":"p","future":1}`), &prof))
	assert.Equal(t, ProxyProfile{URL: "http://x", Username: "u", Password: "p"}, prof)

	for _, tc := range []struct {
		name, input       string
		seed              map[string]ProxyProfile
		wantKeys, notKeys []string
		wantURL           map[string]string
	}{
		{"omitted_retains", `{"enabled":true,"future":1}`, map[string]ProxyProfile{"seed": {URL: "http://s"}}, []string{"seed"}, nil, nil},
		{"mapping_replaces", `{"profiles":{"a":{"url":"http://a"}}}`, map[string]ProxyProfile{"seed": {URL: "http://s"}}, []string{"a"}, []string{"seed"}, nil},
		{"null_clears", `{"profiles":null}`, map[string]ProxyProfile{"seed": {URL: "http://s"}}, nil, []string{"seed"}, nil},
		{"tombstone", `{"profiles":{"a":{"url":"http://a"},"b":null}}`, nil, []string{"a"}, []string{"b"}, map[string]string{"a": "http://a"}},
		{"dup_case_merge", `{"profiles":{"a":{"url":"http://1"}},"Profiles":{"a":{"url":"http://2"},"b":{"url":"http://b"}},"PROFILES":{"c":{"url":"http://c"}}}`, nil, []string{"a", "b", "c"}, nil, map[string]string{"a": "http://2"}},
		{"null_then_map", `{"profiles":null,"profiles":{"a":{"url":"http://a"}}}`, nil, []string{"a"}, nil, nil},
		{"map_then_null", `{"profiles":{"a":{"url":"http://a"}},"profiles":null}`, nil, nil, []string{"a"}, nil},
		{"tombstone_order", `{"profiles":{"a":null,"a":{"url":"http://a"},"b":{"url":"http://b"},"b":null}}`, nil, []string{"a"}, []string{"b"}, map[string]string{"a": "http://a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := ProxyConfig{Enabled: true, Profile: "seed", DefaultProfile: "seed-default", Profiles: tc.seed}
			require.NoError(t, json.Unmarshal([]byte(tc.input), &p))
			assert.Equal(t, "seed", p.Profile)
			assertProfiles(t, p, tc.wantKeys, tc.notKeys, tc.wantURL)
		})
	}

	for _, tc := range []struct{ name, input, wantSub string }{
		{"invalid", `{invalid`, ""},
		{"profiles_arr", `{"profiles":[1,2]}`, ""},
		{"profiles_str", `{"profiles":"x"}`, ""},
		{"profiles_bad", `{"profiles":{"a":{malformed}}}`, ""},
		{"enabled_type", `{"enabled":[1,2]}`, ""},
		{"late_field", `{"profiles":{"main":{"url":"http://m"}},"enabled":[1,2]}`, ""},
		{"legacy_url", `{"url":"x"}`, "no longer supported"},
		{"legacy_mixed", `{"Use_Main_Proxy":"x"}`, "no longer supported"},
	} {
		t.Run("err_"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertProxyErrUnchanged(t, tc.wantSub, func(p *ProxyConfig) error { return p.UnmarshalJSON([]byte(tc.input)) })
		})
	}

	for _, bad := range []string{`[1,2]`, `"x"`, `malformed`, `{invalid`, `{"profiles":[1,2]}`, `{"profiles":{malformed}}`} {
		_, _, err := resolveProfilesJSON([]byte(bad))
		require.Error(t, err)
	}
	profs := map[string]ProxyProfile{"main": {URL: "http://m"}}
	require.NoError(t, stripNullProfileEntriesJSON(nil, &profs))
	assert.Len(t, profs, 1)
	require.NoError(t, stripNullProfileEntriesJSON(json.RawMessage(`null`), &profs))
	assert.Nil(t, profs)
	require.NoError(t, stripNullProfileEntriesJSON(json.RawMessage(`{"a":{}}`), &profs))
	assert.Contains(t, profs, "a")
	for _, bad := range []string{`malformed`, `{malformed`, `[1,2]`, `"x"`, `{"a":{malformed}}`, `{"a":[1,2]}`} {
		require.Error(t, stripNullProfileEntriesJSON(json.RawMessage(bad), &profs))
	}
}

func TestProxyResolutionAndRedact(t *testing.T) {
	t.Parallel()

	global := ProxyConfig{
		Enabled: true, DefaultProfile: "main",
		Profiles: map[string]ProxyProfile{
			"main":     {URL: "http://main:8080", Username: "u1", Password: "p1"},
			"backup":   {URL: "http://backup:8080", Username: "u2", Password: "p2"},
			"partial":  {URL: "http://partial:9090"},
			"url_only": {},
		},
	}
	mainP := &ProxyProfile{URL: "http://main:8080", Username: "u1", Password: "p1"}

	assert.Equal(t, ScraperProxyModeDirect, ResolveScraperProxyMode(ProxyConfig{}, &ProxyConfig{Enabled: true, Profile: "main"}))
	assert.Equal(t, ScraperProxyModeInherit, ResolveScraperProxyMode(global, nil))
	assert.Equal(t, ScraperProxyModeDirect, ResolveScraperProxyMode(global, &ProxyConfig{Enabled: false}))
	assert.Equal(t, ScraperProxyModeInherit, ResolveScraperProxyMode(global, &ProxyConfig{Enabled: true}))
	assert.Equal(t, ScraperProxyModeSpecific, ResolveScraperProxyMode(global, &ProxyConfig{Enabled: true, Profile: "backup"}))

	assert.Equal(t, &ProxyProfile{}, ResolveGlobalProxy(ProxyConfig{}))
	assert.Equal(t, &ProxyProfile{}, ResolveGlobalProxy(ProxyConfig{Enabled: true, DefaultProfile: "missing"}))
	assert.Equal(t, &ProxyProfile{}, ResolveGlobalProxy(ProxyConfig{Enabled: true}))
	assert.Equal(t, mainP, ResolveGlobalProxy(global))

	assert.Equal(t, &ProxyProfile{}, ResolveScraperProxy(ProxyConfig{}, &ProxyConfig{Enabled: true, Profile: "main"}))
	assert.Equal(t, &ProxyProfile{}, ResolveScraperProxy(global, &ProxyConfig{Enabled: false, Profile: "backup"}))
	assert.Equal(t, mainP, ResolveScraperProxy(global, nil))
	assert.Equal(t, mainP, ResolveScraperProxy(global, &ProxyConfig{Enabled: true}))
	assert.Equal(t, &ProxyProfile{URL: "http://backup:8080", Username: "u2", Password: "p2"}, ResolveScraperProxy(global, &ProxyConfig{Enabled: true, Profile: "backup"}))
	assert.Equal(t, &ProxyProfile{URL: "http://partial:9090", Username: "u1", Password: "p1"}, ResolveScraperProxy(global, &ProxyConfig{Enabled: true, Profile: "partial"}))
	assert.Equal(t, mainP, ResolveScraperProxy(global, &ProxyConfig{Enabled: true, Profile: "url_only"}))
	assert.Equal(t, mainP, ResolveScraperProxy(global, &ProxyConfig{Enabled: true, Profile: "missing"}))

	r1 := (ProxyProfile{URL: "http://user:pass@proxy.example.com:8080", Username: "a", Password: "s"}).Redact()
	assert.Equal(t, RedactedValue, r1.Username)
	assert.Equal(t, RedactedValue, r1.Password)
	assert.NotContains(t, r1.URL, "user")
	assert.True(t, strings.Contains(r1.URL, "@proxy.example.com:8080"))
	assert.Equal(t, "http://proxy.example.com:8080", (ProxyProfile{URL: "http://proxy.example.com:8080"}).Redact().URL)
	assert.Equal(t, RedactedValue, (ProxyProfile{URL: "://bad"}).Redact().URL)
	assert.Equal(t, "", (ProxyProfile{URL: ""}).Redact().URL)
}
