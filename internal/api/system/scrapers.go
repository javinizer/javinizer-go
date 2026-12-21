package system

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/models"
)

// getAvailableScrapers godoc
// @Summary Get available scrapers
// @Description Get list of all available scrapers with their display names, enabled status, and configuration options. Scrapers are ordered by priority from config.
// @Tags system
// @Produce json
// @Success 200 {object} contracts.AvailableScrapersResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/scrapers [get]
func getAvailableScrapers(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		profileID := strings.TrimSpace(c.Query("profile_id"))
		snap, err := rt.SnapshotForProfile(c.Request.Context(), profileID)
		if err != nil {
			if errors.Is(err, core.ErrProfileNotFound) {
				c.JSON(http.StatusNotFound, contracts.ErrorResponse{Error: "profile not found"})
				return
			}
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: err.Error()})
			return
		}

		scrapers := []contracts.ScraperInfo{}
		apiCfg := snap.APIConfig()
		batchCfg := apiCfg.BatchConfig()
		profileChoices := proxyProfileChoices(apiCfg)
		downloadProfileChoices := downloadProxyProfileChoices(apiCfg)

		registry := snap.Registry()
		registered := registry.GetAllInstances()
		scraperByName := make(map[string]models.Scraper, len(registered))
		for _, scraper := range registered {
			if scraper != nil {
				scraperByName[scraper.Name()] = scraper
			}
		}

		// Build deterministic order:
		// 1) config scrapers.priority order
		// 2) any remaining registered scrapers (sorted by name)
		orderedNames := make([]string, 0, len(scraperByName))
		seen := make(map[string]bool, len(scraperByName))
		for _, name := range batchCfg.ScraperPriority {
			if _, ok := scraperByName[name]; !ok || seen[name] {
				continue
			}
			orderedNames = append(orderedNames, name)
			seen[name] = true
		}
		remainingNames := make([]string, 0, len(scraperByName))
		for name := range scraperByName {
			if !seen[name] {
				remainingNames = append(remainingNames, name)
			}
		}
		sort.Strings(remainingNames)
		orderedNames = append(orderedNames, remainingNames...)

		for _, name := range orderedNames {
			scraper := scraperByName[name]
			displayName, options := scraperDisplayTitleAndOptionsFromLister(registry, name, profileChoices, downloadProfileChoices)

			scrapers = append(scrapers, contracts.ScraperInfo{
				Name:         name,
				DisplayTitle: displayName,
				Enabled:      scraper.IsEnabled(),
				Options:      options,
			})
		}

		c.JSON(http.StatusOK, contracts.AvailableScrapersResponse{
			Scrapers: scrapers,
		})
	}
}

func proxyOptions(keyPrefix, enabledLabel, enabledDesc, profileLabel, profileDesc string, profileChoices []contracts.ScraperChoice) []contracts.ScraperOption {
	return []contracts.ScraperOption{
		{
			Key:         keyPrefix + ".enabled",
			Label:       enabledLabel,
			Description: enabledDesc,
			Type:        "boolean",
		},
		{
			Key:         keyPrefix + ".profile",
			Label:       profileLabel,
			Description: profileDesc,
			Type:        "select",
			Choices:     profileChoices,
		},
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
		{
			Key:         "user_agent",
			Label:       "User-Agent",
			Description: "Custom User-Agent (uses default browser UA if empty)",
			Type:        "string",
		},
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

// downloadProxyProfileChoices returns the selectable profile names for the
// download proxy (cfg.Output.Download.DownloadProxy). Surfacing these lets the
// scrapers response assemble download_proxy.profile choices from the
// download-proxy profiles rather than reusing the scrape-proxy profiles.
func downloadProxyProfileChoices(apiCfg core.APIConfig) []contracts.ScraperChoice {
	return proxyProfileChoicesFrom(apiCfg.DownloadProxyConfig)
}

// proxyProfileChoicesFrom builds the choice list (Inherit Default + sorted
// profile names) for a single ProxyConfig. Shared by the scrape- and
// download-proxy choice builders to avoid duplicating the assembly logic.
func proxyProfileChoicesFrom(sysCfg models.ProxyConfig) []contracts.ScraperChoice {
	choices := []contracts.ScraperChoice{
		{Value: "", Label: "Inherit Default"},
	}
	if len(sysCfg.Profiles) == 0 {
		return choices
	}

	names := make([]string, 0, len(sysCfg.Profiles))
	for name := range sysCfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		choices = append(choices, contracts.ScraperChoice{
			Value: name,
			Label: name,
		})
	}

	return choices
}
