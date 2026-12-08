package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/profile"
)

func TestEffectiveProfileConfig_AgreesWithCLIRecipe(t *testing.T) {
	tr := true
	openai := "openai"
	fr := "fr"
	empty := []string{}
	cases := []struct {
		name      string
		overrides profile.ProfileOverrides
		wantErr   string
	}{
		{"translation enabled without credentials", profile.ProfileOverrides{Metadata: &profile.MetadataOverride{Translation: &profile.TranslationOverride{Enabled: &tr, Provider: &openai}}}, "api_key is required"},
		{"enabled javbus with unsupported language", profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{"javbus": {Enabled: &tr, Language: &fr}}}}, "javbus: language must be"},
		{"empty scraper priority inherits the base order", profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Priority: &empty}}, ""},
		{"no overrides", profile.ProfileOverrides{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			rt, repo, _ := setupProfileRuntime(t, cfg)
			p := &profile.Profile{ID: "x", Slug: "x", Name: "X", Overrides: tc.overrides}

			_, apiErr := rt.EffectiveProfileConfig(p)
			_, _, cliErr := commandutil.ResolveEffectiveConfig(cfg, p, nil, "ctx")
			if tc.wantErr == "" {
				require.NoError(t, apiErr)
				require.NoError(t, cliErr)
				return
			}
			require.Error(t, apiErr)
			require.Error(t, cliErr)
			assert.Contains(t, apiErr.Error(), tc.wantErr)
			assert.Contains(t, cliErr.Error(), tc.wantErr)

			createTestProfile(t, repo, p)
			_, snapErr := rt.SnapshotForProfile(context.Background(), "x")
			require.Error(t, snapErr)
			assert.Contains(t, snapErr.Error(), tc.wantErr)
		})
	}
}
