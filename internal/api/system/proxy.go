package system

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-resty/resty/v2"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

// ProxyTestResult holds the outcome of a proxy connectivity test, decoupled from the HTTP response layer so it can be tested independently.
type ProxyTestResult struct {
	Success           bool
	StatusCode        int
	DurationMS        int64
	Message           string
	ProxyURL          string
	FlareSolverrURL   string
	VerificationToken string
	TokenExpiresAt    int64
}

const (
	defaultProxyTestURL  = "https://httpbin.org/ip"
	proxyTrustedCIDRsEnv = ssrf.ProxyTrustedCIDRsEnv
)

var hashProxyConfig = core.HashProxyConfig

func proxyTrustedCIDRs() []*net.IPNet {
	cidrs, invalid := ssrf.ProxyTrustedCIDRsFromEnv()
	for _, entry := range invalid {
		logging.Warnf("Ignoring invalid CIDR/IP in %s: %s", proxyTrustedCIDRsEnv, entry)
	}
	return cidrs
}

// @Summary Test proxy connectivity
// @Description Test direct proxy or FlareSolverr access to a target URL using provided proxy settings
// @Tags system
// @Accept json
// @Produce json
// @Param request body contracts.ProxyTestRequest true "Proxy test request"
// @Success 200 {object} contracts.ProxyTestResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Router /api/v1/proxy/test [post]
func testProxy(rt *core.APIRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := core.BindJSONWithError[contracts.ProxyTestRequest](c, "Invalid proxy test request")
		if !ok {
			return
		}

		targetURL := strings.TrimSpace(req.TargetURL)
		if targetURL == "" {
			targetURL = defaultProxyTestURL
		}
		if !isValidHTTPURL(targetURL) {
			core.WriteError(c, http.StatusBadRequest, "target_url must be a valid http(s) URL")
			return
		}
		if core.WriteErrorIf(c, http.StatusForbidden, ssrf.CheckURL(targetURL)) {
			return
		}

		apiCfg := rt.GetAPIConfig()
		preserveRedactedProxyProfiles(apiCfg.ProxyConfig.Profiles, req.Proxy.Profiles)
		proxyProfile := resolveProxyTestProfile(apiCfg.ProxyConfig, req.Proxy)

		var result ProxyTestResult
		if req.Mode == "direct" {
			if !req.Proxy.Enabled || strings.TrimSpace(proxyProfile.URL) == "" {
				core.WriteError(c, http.StatusBadRequest, "proxy.enabled=true and proxy profile with url are required for direct proxy test")
				return
			}
			result = TestDirectProxy(c.Request.Context(), targetURL, proxyProfile, apiCfg.ScraperUserAgent)
		} else {
			if !req.FlareSolverr.Enabled || strings.TrimSpace(req.FlareSolverr.URL) == "" {
				core.WriteError(c, http.StatusBadRequest, "flaresolverr.enabled=true and flaresolverr.url are required for flaresolverr test")
				return
			}
			result = TestFlareSolverrCtx(c.Request.Context(), targetURL, req.FlareSolverr, proxyProfile)
		}

		if result.Success {
			if store := rt.Deps().TokenStore; store != nil {
				issueProxyVerificationToken(store, req, &result)
			}
		}

		c.JSON(http.StatusOK, contracts.ProxyTestResponse{
			Success: result.Success, Mode: req.Mode, TargetURL: targetURL,
			StatusCode: result.StatusCode, DurationMS: result.DurationMS, Message: result.Message,
			ProxyURL: result.ProxyURL, FlareSolverrURL: result.FlareSolverrURL,
			VerificationToken: result.VerificationToken, TokenExpiresAt: result.TokenExpiresAt,
		})
	}
}

func issueProxyVerificationToken(store core.TokenStoreInterface, req contracts.ProxyTestRequest, result *ProxyTestResult) {
	var settings any = req.FlareSolverr
	tokenScope := req.Mode
	if req.Mode == "direct" {
		normalized := req.Proxy
		normalizeProxyDefaultProfile(&normalized)
		normalized.Profile = ""
		settings = normalized
		tokenScope = "global"
	}
	configHash, err := hashProxyConfig(settings)
	if err != nil {
		logging.Warnf("failed to hash %s config: %v", req.Mode, err)
		return
	}
	token, expiresAt, err := store.Create(tokenScope, configHash)
	if err != nil {
		logging.Warnf("failed to generate verification token: %v", err)
		return
	}
	result.VerificationToken = token
	result.TokenExpiresAt = expiresAt.Unix()
}

func resolveProxyTestProfile(persisted, requested models.ProxyConfig) *models.ProxyProfile {
	if requested.Profiles != nil {
		if requested.DefaultProfile == "" {
			requested.DefaultProfile = requested.Profile
		}
		return models.ResolveScraperProxy(requested, &requested)
	}
	persisted.Enabled = requested.Enabled
	if requested.DefaultProfile != "" {
		persisted.DefaultProfile = requested.DefaultProfile
	}
	return models.ResolveScraperProxy(persisted, &requested)
}

// TestDirectProxy tests direct proxy connectivity to a target URL.
func TestDirectProxy(ctx context.Context, targetURL string, proxyProfile *models.ProxyProfile, userAgent string) ProxyTestResult {
	start := time.Now()
	result := ProxyTestResult{ProxyURL: httpclient.SanitizeProxyURL(proxyProfile.URL)}

	transport, err := httpclient.NewSSRFSafeTransport(proxyProfile, proxyTrustedCIDRs(), 30*time.Second)
	if err != nil {
		result.DurationMS = time.Since(start).Milliseconds()
		result.Message = fmt.Sprintf("failed to create proxy transport: %v", err)
		return result
	}
	defer transport.CloseIdleConnections()

	client := resty.New()
	client.SetTimeout(30 * time.Second)
	client.SetTransport(ssrf.NewPinnedProxyRoundTripper(transport, nil))
	client.SetRedirectPolicy(resty.NoRedirectPolicy())
	if userAgent == "" {
		userAgent = config.DefaultUserAgent
	}

	httpResp, err := client.R().
		SetContext(ctx).
		SetHeader("User-Agent", userAgent).
		SetHeader("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8").
		Get(targetURL)

	result.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		result.Message = formatDirectProxyError(err)
		return result
	}

	result.StatusCode = httpResp.StatusCode()
	result.Success = httpResp.StatusCode() >= 200 && httpResp.StatusCode() < 400
	if result.Success {
		result.Message = fmt.Sprintf("direct proxy request succeeded with status %d", httpResp.StatusCode())
	} else {
		result.Message = fmt.Sprintf("direct proxy request returned status %d", httpResp.StatusCode())
	}
	return result
}

// TestFlareSolverr tests FlareSolverr connectivity to a target URL.
func TestFlareSolverr(targetURL string, flareCfg models.FlareSolverrConfig, proxyProfile *models.ProxyProfile) ProxyTestResult {
	return TestFlareSolverrCtx(context.Background(), targetURL, flareCfg, proxyProfile)
}

// TestFlareSolverrCtx tests FlareSolverr connectivity to a target URL using ctx.
func TestFlareSolverrCtx(ctx context.Context, targetURL string, flareCfg models.FlareSolverrConfig, proxyProfile *models.ProxyProfile) ProxyTestResult {
	start := time.Now()
	result := ProxyTestResult{
		ProxyURL:        httpclient.SanitizeProxyURL(proxyProfile.URL),
		FlareSolverrURL: flareCfg.URL,
	}

	restyResult, err := httpclient.NewRestyClientWithFlareSolverr(proxyProfile, flareCfg, 45*time.Second, 0)
	if err != nil {
		result.DurationMS = time.Since(start).Milliseconds()
		result.Message = fmt.Sprintf("failed to create flaresolverr client: %v", err)
		return result
	}
	if restyResult.FlareSolverr == nil {
		result.DurationMS = time.Since(start).Milliseconds()
		result.Message = "flaresolverr client is not enabled in proxy config"
		return result
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	ssrf.WrapTransportWithAllowedCIDRs(transport, proxyTrustedCIDRs(), 45*time.Second)
	defer transport.CloseIdleConnections()
	restyResult.FlareSolverr.SetTransport(transport)

	html, cookies, err := restyResult.FlareSolverr.ResolveURLCtx(ctx, targetURL)
	result.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		result.Message = fmt.Sprintf("flaresolverr request failed: %v", err)
		return result
	}

	result.Success = true
	result.Message = fmt.Sprintf("flaresolverr resolved page successfully (%d bytes, %d cookies)", len(html), len(cookies))
	return result
}

func isValidHTTPURL(rawURL string) bool { return core.IsValidHTTPURL(rawURL) }

func formatDirectProxyError(err error) string {
	base := fmt.Sprintf("direct proxy request failed: %v", err)
	if err == nil {
		return base
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "ssrf blocked") {
		return base + ". Private/LAN proxy addresses are blocked by default. To allow a proxy on your local network, set the " + proxyTrustedCIDRsEnv + " environment variable (for example, " + proxyTrustedCIDRsEnv + "=192.168.1.0/24,172.16.0.0/12)."
	}
	if strings.Contains(msg, "method not allowed") || strings.Contains(msg, "proxyconnect") {
		return base + ". The proxy URL appears to be a regular HTTP endpoint, not a forward proxy. Use an HTTP/SOCKS5 proxy host:port; use FlareSolverr only in FlareSolverr test mode."
	}
	return base
}
