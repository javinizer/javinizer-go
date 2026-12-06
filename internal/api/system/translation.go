package system

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

const maxTranslationAPIResponseSize = 10 * 1024 * 1024 // 10MB

// DeepLUsageResponse mirrors the DeepL usage API response (character counts and limits).
type DeepLUsageResponse struct {
	CharacterCount int64  `json:"character_count"`
	CharacterLimit int64  `json:"character_limit"`
	StartTime      string `json:"start_time,omitempty"`
	EndTime        string `json:"end_time,omitempty"`
	APIKeyCount    int64  `json:"api_key_character_count,omitempty"`
	APIKeyLimit    int64  `json:"api_key_character_limit,omitempty"`
}

// DeepLUsageRequest carries the mode, base URL, and API key for a DeepL usage lookup.
type DeepLUsageRequest struct {
	Mode    string `json:"mode"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
}

// getTranslationModels godoc
// @Summary Get translation models
// @Description Fetch available models from an OpenAI-compatible base URL
// @Tags system
// @Accept json
// @Produce json
// @Param request body contracts.TranslationModelsRequest true "Translation model lookup request"
// @Success 200 {object} contracts.TranslationModelsResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 502 {object} contracts.ErrorResponse
// @Router /api/v1/translation/models [post]
func getTranslationModels(deps *core.APIDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req contracts.TranslationModelsRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid request format"})
			return
		}

		provider := strings.ToLower(strings.TrimSpace(req.Provider))
		baseURL := strings.TrimSpace(req.BaseURL)
		apiKey := resolveTranslationAPIKey(deps, provider, req.APIKey)

		switch provider {
		case "openai", "openai-compatible":
			if !isValidBaseHTTPURL(baseURL) {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "base_url must be a valid http(s) URL"})
				return
			}
			if provider == "openai" && apiKey == "" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "api_key is required for model discovery"})
				return
			}
			models, err := fetchOpenAICompatibleModels(c.Request.Context(), baseURL, apiKey)
			if err != nil {
				c.JSON(http.StatusBadGateway, contracts.ErrorResponse{Error: "Failed to fetch models: " + err.Error()})
				return
			}
			c.JSON(http.StatusOK, contracts.TranslationModelsResponse{Models: models})
		case "anthropic":
			if !isValidBaseHTTPURL(baseURL) {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "base_url must be a valid http(s) URL"})
				return
			}
			if apiKey == "" {
				c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "api_key is required for model discovery"})
				return
			}
			models, err := fetchAnthropicModels(c.Request.Context(), baseURL, apiKey)
			if err != nil {
				c.JSON(http.StatusBadGateway, contracts.ErrorResponse{Error: "Failed to fetch models: " + err.Error()})
				return
			}
			c.JSON(http.StatusOK, contracts.TranslationModelsResponse{Models: models})
		default:
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Only provider=openai, openai-compatible, or anthropic are supported for model discovery"})
			return
		}
	}
}

func fetchOpenAICompatibleModels(ctx context.Context, baseURL, apiKey string) ([]string, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/models"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	httpReq.Header.Set("Content-Type", "application/json")

	client := newTranslationHTTPClient(20 * time.Second)
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTranslationAPIResponseSize))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}

	var decoded struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("invalid upstream response payload")
	}

	modelSet := make(map[string]struct{})
	for _, item := range decoded.Data {
		model := strings.TrimSpace(item.ID)
		if model == "" {
			continue
		}
		modelSet[model] = struct{}{}
	}

	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		models = append(models, model)
	}
	sort.Strings(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("no models found")
	}

	return models, nil
}

func fetchAnthropicModels(ctx context.Context, baseURL, apiKey string) ([]string, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/v1/models"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("x-api-key", strings.TrimSpace(apiKey))
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpReq.Header.Set("Content-Type", "application/json")

	client := newTranslationHTTPClient(20 * time.Second)
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTranslationAPIResponseSize))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}

	var decoded struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("invalid upstream response payload")
	}

	modelSet := make(map[string]struct{})
	for _, item := range decoded.Data {
		model := strings.TrimSpace(item.ID)
		if model == "" {
			continue
		}
		modelSet[model] = struct{}{}
	}

	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		models = append(models, model)
	}
	sort.Strings(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("no models found")
	}

	return models, nil
}

// getDeepLUsage godoc
// @Summary Get DeepL usage information
// @Description Fetch current character usage and limits from DeepL API
// @Tags system
// @Accept json
// @Produce json
// @Param request body DeepLUsageRequest true "DeepL usage lookup request"
// @Success 200 {object} DeepLUsageResponse
// @Failure 400 {object} contracts.ErrorResponse
// @Failure 502 {object} contracts.ErrorResponse
// @Router /api/v1/translation/deepl/usage [post]
func getDeepLUsage(deps *core.APIDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req DeepLUsageRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "Invalid request format"})
			return
		}

		mode := models.DeepLMode(strings.ToLower(strings.TrimSpace(req.Mode)))
		if mode == "" {
			mode = models.DeepLModeFree
		}
		if mode != models.DeepLModeFree && mode != models.DeepLModePro {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "mode must be either 'free' or 'pro'"})
			return
		}

		baseURL := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
		if baseURL == "" {
			if mode == models.DeepLModePro {
				baseURL = "https://api.deepl.com"
			} else {
				baseURL = "https://api-free.deepl.com"
			}
		} else if !isValidBaseHTTPURL(baseURL) {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "base_url must be a valid http(s) URL"})
			return
		}

		apiKey := resolveTranslationAPIKey(deps, "deepl", req.APIKey)
		if apiKey == "" {
			c.JSON(http.StatusBadRequest, contracts.ErrorResponse{Error: "api_key is required"})
			return
		}

		usage, err := fetchDeepLUsage(c.Request.Context(), baseURL, apiKey)
		if err != nil {
			c.JSON(http.StatusBadGateway, contracts.ErrorResponse{Error: "Failed to fetch usage: " + err.Error()})
			return
		}

		c.JSON(http.StatusOK, usage)
	}
}

func resolveTranslationAPIKey(deps *core.APIDeps, provider, requestedKey string) string {
	trimmed := strings.TrimSpace(requestedKey)
	if trimmed != models.RedactedValue {
		return trimmed
	}
	if deps == nil || deps.CoreDeps == nil || !deps.CoreDeps.HasConfig() {
		return ""
	}
	cfg := deps.CoreDeps.GetConfig()
	switch provider {
	case "openai":
		return strings.TrimSpace(cfg.Metadata.Translation.OpenAI.APIKey)
	case "openai-compatible":
		return strings.TrimSpace(cfg.Metadata.Translation.OpenAICompatible.APIKey)
	case "anthropic":
		return strings.TrimSpace(cfg.Metadata.Translation.Anthropic.APIKey)
	case "deepl":
		return strings.TrimSpace(cfg.Metadata.Translation.DeepL.APIKey)
	default:
		return ""
	}
}

func fetchDeepLUsage(ctx context.Context, baseURL, apiKey string) (*DeepLUsageResponse, error) {
	endpoint := baseURL + "/v2/usage"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "DeepL-Auth-Key "+strings.TrimSpace(apiKey))
	httpReq.Header.Set("Content-Type", "application/json")

	client := newTranslationHTTPClient(15 * time.Second)
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTranslationAPIResponseSize))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("deepl returned status %d", resp.StatusCode)
	}

	var decoded DeepLUsageResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("invalid deepl usage response: %w", err)
	}

	return &decoded, nil
}

func isValidBaseHTTPURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return false
	}
	return parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
}

func newTranslationHTTPClient(timeout time.Duration) *http.Client {
	var rt http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport := base.Clone()
		transport.Proxy = nil
		ssrf.WrapTransportWithAllowedCIDRs(transport, proxyTrustedCIDRs(), timeout)
		rt = transport
	} else {
		rt = http.DefaultTransport
	}
	return &http.Client{
		Transport: rt,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("SSRF blocked: non-http(s) redirect scheme %q", req.URL.Scheme)
			}
			if len(via) >= 10 {
				return fmt.Errorf("SSRF blocked: too many redirects (>10)")
			}
			return nil
		},
	}
}
