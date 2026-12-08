package profile_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestProfileImport_RejectsWhatTheAPIRejects(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "enabled scraper with unsupported setting",
			yaml:    "slug: bad-lang\nname: Bad Lang\noverrides:\n  scrapers:\n    overrides:\n      javbus:\n        enabled: true\n        language: fr\n",
			wantErr: "javbus: language must be",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath, _ := setupProfileCmdEnv(t, nil)
			_, err := execProfileCmd(t, configPath, tc.yaml, "import", "-")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)

			out, err := execProfileCmd(t, configPath, "", "list")
			require.NoError(t, err)
			assert.Contains(t, out, "No profiles configured.", "a rejected profile must not be saved")
		})
	}
}

func TestProfileShowEffective_PrintsFinalizedConfig(t *testing.T) {
	configPath, _ := setupProfileCmdEnv(t, nil)
	_, err := execProfileCmd(t, configPath, "", "create", "Plain")
	require.NoError(t, err)

	out, err := execProfileCmd(t, configPath, "", "show", "plain", "--effective")
	require.NoError(t, err)
	assert.NotContains(t, out, "super-secret-openai-key")
	assert.NotContains(t, out, "secretpass")

	var parsed config.Config
	require.NoError(t, yaml.Unmarshal([]byte(out), &parsed))
	for _, name := range parsed.Scrapers.Priority {
		require.NotNil(t, parsed.Scrapers.Overrides[name], "scraper %q defaults missing from --effective output", name)
	}
	r18 := parsed.Scrapers.Overrides["r18dev"]
	require.NotNil(t, r18)
	assert.True(t, r18.Enabled, "r18dev is enabled by default")
	assert.Equal(t, "en", r18.Language, "registered default language")
}

func TestProfileImport_EmptyScraperPriorityInheritsBaseOrder(t *testing.T) {
	configPath, _ := setupProfileCmdEnv(t, nil)
	_, err := execProfileCmd(t, configPath, "slug: no-prio\nname: No Prio\noverrides:\n  scrapers:\n    priority: []\n", "import", "-")
	require.NoError(t, err)

	out, err := execProfileCmd(t, configPath, "", "show", "no-prio", "--effective")
	require.NoError(t, err)
	var parsed config.Config
	require.NoError(t, yaml.Unmarshal([]byte(out), &parsed))
	assert.Equal(t, config.DefaultConfig(nil, nil).Scrapers.Priority, parsed.Scrapers.Priority)
}
