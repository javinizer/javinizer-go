package system

import (
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

// @Summary Get available scrapers
// @Description Get list of all available scrapers with their display names, enabled status, and configuration options. Scrapers are ordered by priority from config.
// @Tags system
// @Produce json
// @Success 200 {object} contracts.AvailableScrapersResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/scrapers [get]
func getAvailableScrapers(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		snap, ok := core.SnapshotProfileOrError(c, rt, strings.TrimSpace(c.Query("profile_id")))
		if !ok {
			return
		}

		apiCfg := snap.APIConfig()
		profileChoices := proxyProfileChoices(apiCfg)
		downloadProfileChoices := proxyProfileChoicesFrom(apiCfg.DownloadProxyConfig)

		registry := snap.Registry()
		scraperByName := make(map[string]models.Scraper)
		for _, s := range registry.GetAllInstances() {
			if s != nil {
				scraperByName[s.Name()] = s
			}
		}

		orderedNames := make([]string, 0, len(scraperByName))
		seen := make(map[string]bool, len(scraperByName))
		for _, name := range apiCfg.BatchConfig().ScraperPriority {
			if _, exists := scraperByName[name]; exists && !seen[name] {
				orderedNames = append(orderedNames, name)
				seen[name] = true
			}
		}
		remainingNames := make([]string, 0, len(scraperByName))
		for name := range scraperByName {
			if !seen[name] {
				remainingNames = append(remainingNames, name)
			}
		}
		sort.Strings(remainingNames)
		orderedNames = append(orderedNames, remainingNames...)

		scrapers := core.MapSlice(orderedNames, func(name string) contracts.ScraperInfo {
			displayName, options := scraperDisplayTitleAndOptionsFromLister(registry, name, profileChoices, downloadProfileChoices)
			return contracts.ScraperInfo{
				Name: name, DisplayTitle: displayName, Enabled: scraperByName[name].IsEnabled(), Options: options,
			}
		})
		c.JSON(http.StatusOK, contracts.AvailableScrapersResponse{Scrapers: scrapers})
	}
}

func proxyOptions(keyPrefix, enabledLabel, enabledDesc, profileLabel, profileDesc string, profileChoices []contracts.ScraperChoice) []contracts.ScraperOption {
	return []contracts.ScraperOption{
		{Key: keyPrefix + ".enabled", Label: enabledLabel, Description: enabledDesc, Type: "boolean"},
		{Key: keyPrefix + ".profile", Label: profileLabel, Description: profileDesc, Type: "select", Choices: profileChoices},
	}
}

func scraperProxyOptions(profileChoices []contracts.ScraperChoice) []contracts.ScraperOption {
	return proxyOptions(
		"proxy",
		"Enable proxy for this scraper",
		"Use proxy for this scraper (inherits global proxy profile when no scraper profile is selected)",
		"Proxy profile",
		"Optional scraper-specific proxy profile (leave empty to inherit global default profile)",
		profileChoices,
	)
}

func scraperUserAgentOptions() []contracts.ScraperOption {
	return []contracts.ScraperOption{
		{Key: "user_agent", Label: "User-Agent", Description: "Custom User-Agent (uses default browser UA if empty)", Type: "string"},
	}
}

func scraperDownloadProxyOptions(profileChoices []contracts.ScraperChoice) []contracts.ScraperOption {
	return proxyOptions(
		"download_proxy",
		"Download proxy enabled",
		"Enable scraper-specific download proxy override",
		"Download proxy profile",
		"Optional scraper-specific download proxy profile (leave empty to inherit scraper/global proxy profile)",
		profileChoices,
	)
}

func proxyProfileChoices(apiCfg core.APIConfig) []contracts.ScraperChoice {
	return proxyProfileChoicesFrom(apiCfg.ProxyConfig)
}

func proxyProfileChoicesFrom(sysCfg models.ProxyConfig) []contracts.ScraperChoice {
	choices := []contracts.ScraperChoice{{Value: "", Label: "Inherit Default"}}
	if len(sysCfg.Profiles) == 0 {
		return choices
	}
	names := make([]string, 0, len(sysCfg.Profiles))
	for name := range sysCfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		choices = append(choices, contracts.ScraperChoice{Value: name, Label: name})
	}
	return choices
}
