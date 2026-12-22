package translation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
)

type openAIChatRequest struct {
	Model              string              `json:"model"`
	Temperature        *float64            `json:"temperature,omitempty"`
	Messages           []openAIChatMessage `json:"messages"`
	ChatTemplateKwargs map[string]any      `json:"chat_template_kwargs,omitempty"`
	ReasoningEffort    string              `json:"reasoning_effort,omitempty"`
	EnableThinking     *bool               `json:"enable_thinking,omitempty"`
}

type openAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

type llmChatAdapter interface {
	BuildRequest(ctx context.Context, baseURL, model string, systemPrompt, userPrompt string, textCount int) (*http.Request, error)
	DecodeResponse(providerName string, respBody []byte, textCount int) (*translationResult, error)
}

func buildLLMTranslationPrompts(sourceLang, targetLang string, texts []string) (string, string) {
	systemPrompt := fmt.Sprintf("You are a translation engine. Translate each input item to the requested target language. Preserve order and return ONLY the indexed output markers in ascending order. Do not use JSON. Do not add commentary. Do not omit any index. Keep each translation on a single logical line; if needed, replace internal newlines with spaces. Source language: %s. Target language: %s.", sourceLang, targetLang)

	payloadBytes, _ := json.Marshal(texts)

	var userPrompt strings.Builder
	userPrompt.WriteString("Translate this JSON array of strings: ")
	userPrompt.Write(payloadBytes)
	userPrompt.WriteString("\nReturn output in this exact pattern:\n")
	for i := range texts {
		userPrompt.WriteString(translationCompactOutputMarker(i))
		userPrompt.WriteString("\ntranslated text\n")
	}

	return systemPrompt, strings.TrimSpace(userPrompt.String())
}

func translationCompactOutputMarker(i int) string {
	return fmt.Sprintf("<<<JZ_%d>>>", i)
}

func buildLLMTranslationResult(content string, textCount int) (*translationResult, error) {
	parsed, err := parseLLMTranslationPayload(content, textCount)
	if err != nil {
		return &translationResult{RawLLM: content}, &translationError{
			Kind:    TranslationErrorParse,
			Message: err.Error(),
		}
	}
	return &translationResult{Texts: parsed, RawLLM: content}, nil
}

func decodeOpenAIChatTranslation(provider string, respBody []byte, textCount int) (*translationResult, error) {
	var decoded openAIChatResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return nil, &translationError{Kind: TranslationErrorParse, Message: fmt.Sprintf("failed to decode %s response", provider)}
	}
	if len(decoded.Choices) == 0 {
		return nil, &translationError{Kind: TranslationErrorParse, Message: fmt.Sprintf("%s response contained no choices", provider)}
	}

	return buildLLMTranslationResult(extractContentString(decoded.Choices[0].Message.Content), textCount)
}

func executeLLMChatTranslation(ctx context.Context, httpClient httpclient.HTTPClient, adapter llmChatAdapter, providerName, baseURL, model string, systemPrompt, userPrompt string, textCount int) (*translationResult, error) {
	req, err := adapter.BuildRequest(ctx, baseURL, model, systemPrompt, userPrompt, textCount)
	if err != nil {
		return nil, err
	}

	logging.Debugf("Translation (%s): POST chat completion model=%s texts=%d", providerName, model, textCount)

	respBody, err := executeTranslationRequest(httpClient, req, providerName)
	if err != nil {
		return nil, err
	}
	return adapter.DecodeResponse(providerName, respBody, textCount)
}

func executeTranslationRequest(httpClient httpclient.HTTPClient, req *http.Request, provider string) ([]byte, error) {
	start := time.Now()
	resp, err := httpClient.Do(req)
	if err != nil {
		logging.Debugf("Translation (%s): request failed after %v", provider, time.Since(start))
		return nil, &translationError{
			Kind:    TranslationErrorProvider,
			Message: fmt.Sprintf("%s translation request failed", provider),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxTranslationResponseSize))
	if err != nil {
		logging.Debugf("Translation (%s): response read failed after %v", provider, time.Since(start))
		return nil, &translationError{
			Kind:    TranslationErrorProvider,
			Message: fmt.Sprintf("%s translation response read failed", provider),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logging.Debugf("Translation (%s): HTTP %d after %v (body length=%d)", provider, resp.StatusCode, time.Since(start), len(respBody))
		return nil, &translationError{
			Kind:       TranslationErrorHTTPStatus,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("%s translation failed with status %d", provider, resp.StatusCode),
		}
	}

	logging.Debugf("Translation (%s): response received in %v (body length=%d)", provider, time.Since(start), len(respBody))
	return respBody, nil
}

type openAIChatAdapter struct {
	headers          map[string]string
	omitTemperature  bool
	thinkingStrategy openAICompatibleThinkingStrategy
	thinkingEnabled  bool
}

func resolveBaseURL(raw, fallback string) string {
	if baseURL := strings.TrimRight(strings.TrimSpace(raw), "/"); baseURL != "" {
		return baseURL
	}
	return fallback
}

func newJSONPostRequest(ctx context.Context, targetURL string, payload any, headers map[string]string) (*http.Request, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (a *openAIChatAdapter) BuildRequest(ctx context.Context, baseURL, model string, systemPrompt, userPrompt string, textCount int) (*http.Request, error) {
	request := openAIChatRequest{
		Model:       model,
		Temperature: new(float64),
		Messages: []openAIChatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
	}
	if a.omitTemperature {
		request.Temperature = nil
	}
	if a.thinkingStrategy != "" {
		request = applyOpenAICompatibleThinkingStrategy(request, a.thinkingStrategy, a.thinkingEnabled)
	}
	return newJSONPostRequest(ctx, baseURL+"/chat/completions", request, a.headers)
}

func (a *openAIChatAdapter) DecodeResponse(providerName string, respBody []byte, textCount int) (*translationResult, error) {
	return decodeOpenAIChatTranslation(providerName, respBody, textCount)
}

func extractContentString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}
