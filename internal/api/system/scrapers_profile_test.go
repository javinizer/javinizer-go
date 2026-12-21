package system

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
)

func TestGetAvailableScrapers_ProfileOverrideAndNotFound(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev", "dmm"}
	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	require.NoError(t, rt.ReloadConfig(cfg))

	disabled := false
	enabled := true
	prio := []string{"dmm", "r18dev"}
	m, err := profile.EncodeModel(&profile.Profile{
		ID:   "prof-scrapers",
		Slug: "scrapers-custom",
		Name: "Scrapers Custom",
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Priority: &prio,
				Overrides: map[string]*profile.ScraperSettingsOverride{
					"r18dev": {Enabled: &disabled},
					"dmm":    {Enabled: &enabled},
				},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))

	router := newTestRouter(http.MethodGet, "/scrapers", getAvailableScrapers(rt))

	wProfile := performRequest(router, http.MethodGet, "/scrapers?profile_id=scrapers-custom", nil)
	require.Equal(t, http.StatusOK, wProfile.Code, wProfile.Body.String())

	var profResp contracts.AvailableScrapersResponse
	require.NoError(t, json.Unmarshal(wProfile.Body.Bytes(), &profResp))
	require.GreaterOrEqual(t, len(profResp.Scrapers), 2)
	assert.Equal(t, "dmm", profResp.Scrapers[0].Name)
	assert.True(t, profResp.Scrapers[0].Enabled)
	assert.Equal(t, "r18dev", profResp.Scrapers[1].Name)
	assert.False(t, profResp.Scrapers[1].Enabled)

	wDefault := performRequest(router, http.MethodGet, "/scrapers", nil)
	require.Equal(t, http.StatusOK, wDefault.Code)
	var defResp contracts.AvailableScrapersResponse
	require.NoError(t, json.Unmarshal(wDefault.Body.Bytes(), &defResp))
	require.GreaterOrEqual(t, len(defResp.Scrapers), 2)
	assert.Equal(t, "r18dev", defResp.Scrapers[0].Name)

	wMissing := performRequest(router, http.MethodGet, "/scrapers?profile_id=does-not-exist", nil)
	assert.Equal(t, http.StatusNotFound, wMissing.Code)

	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{
		ID:        "prof-scrapers-corrupt",
		Slug:      "scrapers-corrupt",
		Name:      "Scrapers Corrupt",
		Overrides: "{bad",
	}))
	wCorrupt := performRequest(router, http.MethodGet, "/scrapers?profile_id=scrapers-corrupt", nil)
	assert.Equal(t, http.StatusBadRequest, wCorrupt.Code)
}
