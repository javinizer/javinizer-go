package translation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

const sourceLangAuto = "auto"

type deepLTranslateResponse struct {
	Translations []struct {
		Text string `json:"text"`
	} `json:"translations"`
}

// DeepLProvider translates text via the DeepL API.
type DeepLProvider struct {
	cfg        Config
	httpClient httpclient.HTTPClient
}

// NewDeepLProvider returns a DeepL translation provider using cfg and httpClient.
func NewDeepLProvider(cfg Config, httpClient httpclient.HTTPClient) *DeepLProvider {
	return &DeepLProvider{cfg: cfg, httpClient: httpClient}
}

// Name returns the provider identifier "deepl".
func (p *DeepLProvider) Name() string { return "deepl" }

// Translate sends texts to the DeepL translate API and returns the translated strings.
func (p *DeepLProvider) Translate(ctx context.Context, sourceLang, targetLang string, texts []string) (*translationResult, error) {
	if p == nil {
		return nil, fmt.Errorf("nil receiver: *DeepLProvider")
	}
	mode := models.DeepLMode(strings.ToLower(strings.TrimSpace(string(p.cfg.DeepL.Mode))))
	if mode == "" {
		mode = models.DeepLModeFree
	}

	defaultBase := "https://api-free.deepl.com"
	if mode == models.DeepLModePro {
		defaultBase = "https://api.deepl.com"
	}
	baseURL := resolveBaseURL(p.cfg.DeepL.BaseURL, defaultBase)

	apiKey := strings.TrimSpace(p.cfg.DeepL.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("deepl api_key is required")
	}

	if len(texts) == 0 {
		return &translationResult{}, nil
	}

	type deepLRequest struct {
		Text       []string `json:"text"`
		TargetLang string   `json:"target_lang"`
		SourceLang string   `json:"source_lang,omitempty"`
	}

	reqBody := deepLRequest{
		Text:       texts,
		TargetLang: strings.ToUpper(targetLang),
	}
	normalizedSourceLang := strings.ToLower(strings.TrimSpace(sourceLang))
	if normalizedSourceLang != "" && normalizedSourceLang != sourceLangAuto {
		reqBody.SourceLang = strings.ToUpper(normalizedSourceLang)
	}

	req, err := newJSONPostRequest(ctx, baseURL+"/v2/translate", reqBody, map[string]string{
		"Authorization": "DeepL-Auth-Key " + apiKey,
	})
	if err != nil {
		return nil, &translationError{Kind: TranslationErrorProvider, Message: "deepl translation: failed to build request"}
	}

	respBody, err := executeTranslationRequest(p.httpClient, req, "deepl")
	if err != nil {
		return nil, err
	}

	var decoded deepLTranslateResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		logging.Debugf("deepl translation response decode failed (body length=%d)", len(respBody))
		return nil, &translationError{Kind: TranslationErrorParse, Message: "failed to decode deepl response"}
	}

	result := make([]string, 0, len(decoded.Translations))
	for _, item := range decoded.Translations {
		result = append(result, item.Text)
	}

	return &translationResult{Texts: result}, nil
}
