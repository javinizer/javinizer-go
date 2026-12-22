package system

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

const (
	maxConfigBodySize = 10 << 20
	configInvalidCode = "CONFIG_INVALID"
)

// UpdateConfigRequest represents a configuration update request with proxy verification.
type UpdateConfigRequest struct {
	config.Config
	ProxyVerificationTokens map[string]string `json:"proxy_verification_tokens,omitempty"`
}

// @Summary Get configuration
// @Description Retrieve the current server configuration including all settings for scrapers, output, database, and API. Returns the active configuration with runtime file path.
// @Tags system
// @Produce json
// @Success 200 {object} map[string]any
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/config [get]
func getConfig(deps *core.APIDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, struct {
			*config.Config
			ConfigFilePath string `json:"config_file_path"`
		}{
			Config:         deps.CoreDeps.GetConfig().Redact(),
			ConfigFilePath: deps.ConfigFile,
		})
	}
}

// @Summary Update configuration
// @Description Update and save the server configuration. The server will reload scrapers and aggregator with the new settings.
// @Tags system
// @Accept json
// @Produce json
// @Param config body UpdateConfigRequest true "Full configuration object with optional proxy verification tokens"
// @Success 200 {object} map[string]any "message: Configuration saved and reloaded successfully"
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 500 {object} contracts.ErrorResponse
// @Router /api/v1/config [put]
func updateConfig(rt *core.APIRuntime) gin.HandlerFunc {
	deps := rt.Deps()
	svc := NewConfigUpdateService(rt, deps.ConfigFile)

	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxConfigBodySize)
		var req UpdateConfigRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				core.WriteCodedError(c, http.StatusRequestEntityTooLarge, configInvalidCode, "Configuration request is too large")
				return
			}
			core.WriteCodedError(c, http.StatusBadRequest, configInvalidCode, "Invalid configuration format")
			return
		}

		rt.EnsureRuntime().WithConfigUpdateLock(func() {
			if err := svc.ValidateAndApply(deps.CoreDeps.GetConfig(), &req.Config, req.ProxyVerificationTokens); err != nil {
				status, msg := mapConfigErrorToHTTP(err)
				c.JSON(status, configErrorResponse(status, msg))
				return
			}
			core.WriteOKMessage(c, "Configuration saved and reloaded successfully")
		})
	}
}

func reloadComponents(rt *core.APIRuntime, deps *core.APIDeps, newCfg *config.Config) error {
	logging.Info("Reloading components with new configuration...")
	if rt == nil {
		logging.Warn("No existing APIRuntime found, creating a new one")
		rt = core.NewAPIRuntime(deps)
	}
	if err := rt.ReloadConfig(newCfg); err != nil {
		return err
	}
	logging.Info("✓ All components reloaded successfully")
	logging.Debug("Reinitializing logging configuration...")
	loggingCfg := &logging.Config{
		Level: newCfg.Logging.Level, Format: newCfg.Logging.Format, Output: newCfg.Logging.Output,
		MaxSizeMB: newCfg.Logging.MaxSizeMB, MaxBackups: newCfg.Logging.MaxBackups,
		MaxAgeDays: newCfg.Logging.MaxAgeDays, Compress: newCfg.Logging.Compress,
	}
	if err := logging.InitLogger(loggingCfg); err != nil {
		logging.Warnf("Failed to reload logging configuration, keeping current logger: %v", err)
	} else {
		logging.Info("Logging configuration reloaded successfully")
	}
	return nil
}

func configErrorResponse(status int, msg string) contracts.ErrorResponse {
	resp := contracts.ErrorResponse{Error: msg}
	if status == http.StatusBadRequest {
		resp.Code = configInvalidCode
	}
	return resp
}

func normalizeProxyDefaultProfile(proxy *models.ProxyConfig) {
	if proxy.DefaultProfile == "" && proxy.Profile != "" {
		proxy.DefaultProfile = proxy.Profile
		proxy.Profile = ""
	}
}

func validateProxySaveConfig(deps *core.APIDeps, newCfg *config.Config, tokens map[string]string) error {
	if deps.TokenStore == nil {
		return nil
	}
	oldCfg := deps.CoreDeps.GetConfig()
	normalizedProxy, oldProxy := newCfg.Scrapers.Proxy, oldCfg.Scrapers.Proxy
	normalizeProxyDefaultProfile(&normalizedProxy)
	normalizeProxyDefaultProfile(&oldProxy)

	globalChanged := oldProxy.Enabled != normalizedProxy.Enabled ||
		oldProxy.DefaultProfile != normalizedProxy.DefaultProfile ||
		!proxyProfilesEqual(oldProxy.Profiles, normalizedProxy.Profiles)
	if globalChanged && normalizedProxy.Enabled {
		if err := verifyChangedProxySettings(deps.TokenStore, tokens, "global", "proxy", normalizedProxy); err != nil {
			return err
		}
	}

	oldFS, newFS := oldCfg.Scrapers.FlareSolverr, newCfg.Scrapers.FlareSolverr
	if newFS.Enabled && (oldFS.Enabled != newFS.Enabled || oldFS.URL != newFS.URL || oldFS.Timeout != newFS.Timeout) {
		return verifyChangedProxySettings(deps.TokenStore, tokens, "flaresolverr", "flaresolverr", newFS)
	}
	return nil
}

func verifyChangedProxySettings(store core.TokenStoreInterface, tokens map[string]string, scope, settingName string, settings any) error {
	hash, err := core.HashProxyConfig(settings)
	if err != nil {
		return fmt.Errorf("failed to hash %s settings: %w", settingName, err)
	}
	token := tokens[scope]
	if token == "" {
		return fmt.Errorf("%s settings changed but no test verification token provided - please test %s before saving", settingName, settingName)
	}
	if !store.Validate(token, scope, hash) {
		return fmt.Errorf("%s verification token is invalid or expired - please test %s again", settingName, settingName)
	}
	return nil
}

func proxyProfilesEqual(a, b map[string]models.ProxyProfile) bool {
	return maps.Equal(a, b)
}

func restoreIfRedacted(dst *string, oldVal string) {
	if *dst == models.RedactedValue {
		*dst = oldVal
	}
}

func preserveRedactedSecrets(old, new *config.Config) {
	if old == nil || new == nil {
		return
	}
	restoreIfRedacted(&new.Database.DSN, old.Database.DSN)
	restoreIfRedacted(&new.Metadata.Translation.OpenAI.APIKey, old.Metadata.Translation.OpenAI.APIKey)
	restoreIfRedacted(&new.Metadata.Translation.DeepL.APIKey, old.Metadata.Translation.DeepL.APIKey)
	restoreIfRedacted(&new.Metadata.Translation.Google.APIKey, old.Metadata.Translation.Google.APIKey)
	restoreIfRedacted(&new.Metadata.Translation.OpenAICompatible.APIKey, old.Metadata.Translation.OpenAICompatible.APIKey)
	restoreIfRedacted(&new.Metadata.Translation.Anthropic.APIKey, old.Metadata.Translation.Anthropic.APIKey)

	preserveRedactedProxyProfiles(old.Scrapers.Proxy.Profiles, new.Scrapers.Proxy.Profiles)
	preserveRedactedProxyProfiles(old.Output.Download.DownloadProxy.Profiles, new.Output.Download.DownloadProxy.Profiles)

	for name, oldSettings := range old.Scrapers.Overrides {
		if oldSettings == nil {
			continue
		}
		newSettings, ok := new.Scrapers.UserOverride(name)
		if !ok || newSettings == nil {
			continue
		}
		if oldSettings.Proxy != nil && newSettings.Proxy != nil {
			preserveRedactedProxyProfiles(oldSettings.Proxy.Profiles, newSettings.Proxy.Profiles)
		}
		if oldSettings.DownloadProxy != nil && newSettings.DownloadProxy != nil {
			preserveRedactedProxyProfiles(oldSettings.DownloadProxy.Profiles, newSettings.DownloadProxy.Profiles)
		}
		restoreIfRedacted(&newSettings.APIKey, oldSettings.APIKey)
		for cookieName, cookieVal := range newSettings.Cookies {
			if cookieVal == models.RedactedValue {
				if oldVal, exists := oldSettings.Cookies[cookieName]; exists {
					newSettings.Cookies[cookieName] = oldVal
				}
			}
		}
	}
}

func preserveRedactedProxyProfiles(old, new map[string]models.ProxyProfile) {
	if old == nil || new == nil {
		return
	}
	for k, newProfile := range new {
		oldProfile, ok := old[k]
		if !ok {
			continue
		}
		restoreIfRedacted(&newProfile.Username, oldProfile.Username)
		restoreIfRedacted(&newProfile.Password, oldProfile.Password)
		if isRedactedProxyURLMatch(oldProfile, newProfile) {
			newProfile.URL = oldProfile.URL
		}
		new[k] = newProfile
	}
}

func isRedactedProxyURLMatch(oldProfile, newProfile models.ProxyProfile) bool {
	if newProfile.URL == "" || oldProfile.URL == "" {
		return false
	}
	oldRedactedURL := oldProfile.Redact().URL
	if newProfile.URL == oldRedactedURL {
		return true
	}
	if !strings.Contains(newProfile.URL, models.RedactedValue) {
		return false
	}
	return strings.ReplaceAll(newProfile.URL, models.RedactedValue, url.PathEscape(models.RedactedValue)) == oldRedactedURL
}
