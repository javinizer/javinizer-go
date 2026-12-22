package translation

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAllProvidersService(cfg Config, c httpclient.HTTPClient) *Service {
	return New(cfg,
		NewOpenAIProvider(cfg, c),
		NewOpenAICompatibleProvider(cfg, c),
		NewDeepLProvider(cfg, c),
		NewGoogleProvider(cfg, c),
		NewAnthropicProvider(cfg, c),
	)
}

func boolPtr(v bool) *bool { return &v }

type mockHTTPClient struct {
	called bool
	doFunc func(req *http.Request) (*http.Response, error)
}

func (m *mockHTTPClient) Do(req *http.Request) (*http.Response, error) {
	m.called = true
	if m.doFunc != nil {
		return m.doFunc(req)
	}
	return nil, fmt.Errorf("mockHTTPClient: no Do function configured")
}

type failurePathTransport func(*http.Request) (*http.Response, error)

func (f failurePathTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type coverageMockProvider struct {
	name   string
	result *translationResult
	err    error
}

func (m *coverageMockProvider) Name() string { return m.name }
func (m *coverageMockProvider) Translate(_ context.Context, _, _ string, _ []string) (*translationResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.result, nil
}

func TestTranslateWithGoogleFree(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		texts      []string
		handler    func(t *testing.T, w http.ResponseWriter, r *http.Request)
		want       []string
		wantErr    string
		wantNotErr string
	}{
		{
			name: "success", source: "ja", texts: []string{"test"},
			handler: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "gtx", r.URL.Query().Get("client"))
				assert.Equal(t, "ja", r.URL.Query().Get("sl"))
				assert.Equal(t, "en", r.URL.Query().Get("tl"))
				_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"translated text", nil, "en", nil, nil, nil, "gtx"}}})
			},
			want: []string{"translated text"},
		},
		{
			name: "error status sanitized", source: "ja", texts: []string{"test"},
			handler: func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("Internal Server Error"))
			},
			wantErr: "google free translation failed", wantNotErr: "Internal Server Error",
		},
		{
			name: "multiple texts", source: "ja", texts: []string{"test1", "test2"},
			handler: func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"translated", nil, "en", nil, nil, nil, "gtx"}}})
			},
			want: []string{"translated", "translated"},
		},
		{
			name: "empty source defaults to auto", source: "", texts: []string{"test"},
			handler: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "auto", r.URL.Query().Get("sl"))
				_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"translated", nil, "en", nil, nil, nil, "gtx"}}})
			},
			want: []string{"translated"},
		},
		{
			name: "malformed empty array", source: "ja", texts: []string{"test"},
			handler: func(_ *testing.T, w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode([]any{}) },
			wantErr: "unexpected google free response shape",
		},
		{
			name: "malformed empty nested", source: "ja", texts: []string{"test"},
			handler: func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode([]any{[]any{}})
			},
			wantErr: "google free translation returned empty text",
		},
		{
			name: "malformed non-string segment", source: "ja", texts: []string{"test"},
			handler: func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode([]any{[]any{[]any{123, nil, "en"}}})
			},
			wantErr: "google free translation returned empty text",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) { tt.handler(t, w, r) })
			srv := httptest.NewServer(mux)
			defer srv.Close()

			cfg := Config{Provider: "google", TargetLanguage: "en", SourceLanguage: tt.source, Google: googleConfig{Mode: "free", BaseURL: srv.URL}}
			got, err := newAllProvidersService(cfg, srv.Client()).translateTexts(context.Background(), tt.source, "en", tt.texts)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				if tt.wantNotErr != "" {
					assert.NotContains(t, err.Error(), tt.wantNotErr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTranslateMovie_ContextCancellation(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancels_during_request"
		if deadline {
			name = "deadline_exceeded"
		}
		t.Run(name, func(t *testing.T) {
			started, done := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				close(started)
				select {
				case <-r.Context().Done():
				case <-done:
				}
			}))
			defer srv.Close()

			cfg := Config{
				Enabled: true, Provider: "openai", TargetLanguage: "en", SourceLanguage: "ja", ApplyToPrimary: true,
				Fields: fieldsConfig{Title: true}, OpenAI: openAIConfig{BaseURL: srv.URL, APIKey: "test-key"},
			}
			s := newAllProvidersService(cfg, srv.Client())
			var ctx context.Context
			var cancel context.CancelFunc
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
			} else {
				ctx, cancel = context.WithCancel(context.Background())
				go func() { <-started; cancel() }()
			}
			_, warning, code, err := s.TranslateMovie(ctx, &models.Movie{Title: "テスト"}, "")
			close(done)
			require.Error(t, err)
			if deadline {
				assert.Equal(t, TranslationWarningUnavailable, code)
				assert.Contains(t, warning, "translation timed out")
				assert.NotContains(t, warning, "deadline exceeded")
			} else {
				assert.Empty(t, warning)
				assert.Empty(t, string(code))
			}
		})
	}
}

func TestTranslateWithOpenAICompatible_ThinkingControls(t *testing.T) {
	okPayload := map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "<<<JZ_0>>>\ntranslated\n"}}}}

	for _, tc := range []struct {
		backend  string
		thinking bool
		check    func(t *testing.T, body map[string]any)
	}{
		{"vllm", false, func(t *testing.T, body map[string]any) {
			assert.NotContains(t, body, "reasoning_effort")
			assert.NotContains(t, body, "enable_thinking")
			kwargs := body["chat_template_kwargs"].(map[string]any)
			assert.Equal(t, false, kwargs["enable_thinking"])
			assert.Equal(t, false, kwargs["thinking"])
		}},
		{"ollama", true, func(t *testing.T, body map[string]any) {
			assert.Equal(t, "medium", body["reasoning_effort"])
			assert.NotContains(t, body, "chat_template_kwargs")
			assert.NotContains(t, body, "enable_thinking")
		}},
		{"llama.cpp", false, func(t *testing.T, body map[string]any) {
			assert.Equal(t, false, body["enable_thinking"])
			assert.NotContains(t, body, "chat_template_kwargs")
			assert.NotContains(t, body, "reasoning_effort")
		}},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.NoError(t, json.NewDecoder(r.Body).Decode(&captured))
				_ = json.NewEncoder(w).Encode(okPayload)
			}))
			defer srv.Close()

			thinking := tc.thinking
			cfg := Config{Provider: "openai-compatible", OpenAICompatible: openAICompatibleConfig{
				BaseURL: srv.URL, Model: "test-model", EnableThinking: &thinking, BackendType: tc.backend,
			}}
			got, err := newAllProvidersService(cfg, srv.Client()).translateTexts(context.Background(), "ja", "en", []string{"test"})
			require.NoError(t, err)
			assert.Equal(t, []string{"translated"}, got)
			tc.check(t, captured)
		})
	}

	t.Run("auto fallback", func(t *testing.T) {
		var kinds []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			switch {
			case body["chat_template_kwargs"] != nil:
				kinds = append(kinds, "chat_template_kwargs")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"unknown field chat_template_kwargs"}`))
			case body["reasoning_effort"] != nil:
				kinds = append(kinds, "reasoning_effort")
				_ = json.NewEncoder(w).Encode(okPayload)
			default:
				t.Fatalf("unexpected request body: %#v", body)
			}
		}))
		defer srv.Close()

		thinking := false
		cfg := Config{Provider: "openai-compatible", OpenAICompatible: openAICompatibleConfig{
			BaseURL: srv.URL, Model: "test-model", EnableThinking: &thinking,
		}}
		got, err := newAllProvidersService(cfg, srv.Client()).translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, got)
		assert.Equal(t, []string{"chat_template_kwargs", "reasoning_effort"}, kinds)
	})
}

func TestTranslateWithAnthropic(t *testing.T) {
	anthropicOK := func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": `["translated text"]`}}})
	}
	tests := []struct {
		name        string
		apiKey      string
		model       string
		handler     func(http.ResponseWriter, *http.Request)
		errContains string
	}{
		{
			name: "success and default model", apiKey: "test-key",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/messages", r.URL.Path)
				assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
				assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				assert.Equal(t, "claude-sonnet-4-20250514", body["model"])
				anthropicOK(w)
			},
		},
		{
			name: "custom model", apiKey: "test-key", model: "claude-3-5-sonnet-20241022",
			handler: func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				assert.Equal(t, "claude-3-5-sonnet-20241022", body["model"])
				anthropicOK(w)
			},
		},
		{name: "missing api key", apiKey: "", errContains: "anthropic api_key is required"},
		{
			name: "upstream error", apiKey: "test-key", errContains: "anthropic translation failed",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("Invalid API key"))
			},
		},
		{
			name: "malformed json", apiKey: "test-key", errContains: "failed to decode anthropic response",
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not valid json")) },
		},
		{
			name: "empty content blocks", apiKey: "test-key", errContains: "anthropic response contained no content blocks",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{}})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{Provider: "anthropic", TargetLanguage: "en", SourceLanguage: "ja", Anthropic: anthropicConfig{APIKey: tt.apiKey, Model: tt.model}}
			var client httpclient.HTTPClient = &http.Client{}
			if tt.handler != nil {
				srv := httptest.NewServer(http.HandlerFunc(tt.handler))
				defer srv.Close()
				cfg.Anthropic.BaseURL = srv.URL
				client = srv.Client()
			}
			got, err := newAllProvidersService(cfg, client).translateTexts(context.Background(), "ja", "en", []string{"test"})
			if tt.errContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Len(t, got, 1)
		})
	}
}

func TestClassifyTranslationWarning(t *testing.T) {
	deadlineCtx, deadlineCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer deadlineCancel()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name            string
		ctx             context.Context
		provider, mode  string
		err             error
		wantCode        TranslationWarningCode
		wantContains    []string
		wantNotContains []string
	}{
		{"429 google free", nil, "google", "free", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, TranslationWarningRateLimited, []string{"rate limited", "Google Translate (free)", "paid mode"}, nil},
		{"429 google paid", nil, "google", "paid", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, TranslationWarningRateLimited, []string{"rate limited", "Google Translate (paid)"}, nil},
		{"401", nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 401}, TranslationWarningUnauthorized, []string{"unauthorized", "check API key"}, nil},
		{"403", nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 403}, TranslationWarningForbidden, []string{"access denied", "check API key"}, nil},
		{"500", nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500}, TranslationWarningServiceError, []string{"external service error"}, nil},
		{"502", nil, "anthropic", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 502}, TranslationWarningServiceError, []string{"external service error"}, nil},
		{"400", nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 400}, TranslationWarningRequestError, []string{"request error"}, nil},
		{"422", nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 422}, TranslationWarningRequestError, []string{"request error"}, nil},
		{"parse", nil, "google", "free", &translationError{Kind: TranslationErrorParse, Message: "bad json"}, TranslationWarningUnavailable, []string{"unavailable"}, []string{"rate limited", "retry later"}},
		{"count mismatch", nil, "google", "", &translationError{Kind: TranslationErrorCountMismatch}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{"provider", nil, "google", "", &translationError{Kind: TranslationErrorProvider}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{"untyped", nil, "google", "", errors.New("untyped"), TranslationWarningUnknown, []string{"internal error"}, nil},
		{"wrapped", nil, "google", "", fmt.Errorf("w: %w", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}), TranslationWarningRateLimited, []string{"rate limited"}, nil},
		{"status 0", nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 0}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{"deadline", deadlineCtx, "google", "free", &translationError{Kind: TranslationErrorProvider}, TranslationWarningUnavailable, []string{"translation timed out"}, []string{"context deadline exceeded"}},
		{"canceled", canceledCtx, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, "", nil, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			code, msg := classifyTranslationWarning(ctx, tt.provider, tt.mode, tt.err)
			assert.Equal(t, tt.wantCode, code)
			if tt.wantCode == "" {
				assert.Empty(t, msg)
				return
			}
			assert.NotEmpty(t, msg)
			for _, s := range tt.wantContains {
				assert.Contains(t, msg, s)
			}
			for _, s := range tt.wantNotContains {
				assert.NotContains(t, msg, s)
			}
		})
	}
}

func TestTranslationError(t *testing.T) {
	var nilErr *translationError
	assert.Equal(t, "", nilErr.Error())
	assert.Nil(t, nilErr.Unwrap())
	assert.Equal(t, "too many requests (status 429)", (&translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429, Message: "too many requests"}).Error())
	assert.Equal(t, "bad json", (&translationError{Kind: TranslationErrorParse, Message: "bad json"}).Error())
	assert.Equal(t, "count_mismatch", (&translationError{Kind: TranslationErrorCountMismatch}).Error())
	cause := errors.New("root cause")
	assert.Equal(t, cause, (&translationError{Kind: TranslationErrorProvider, Cause: cause}).Unwrap())
}

func TestTranslateMovie_EmptyAndCountMismatchWarnings(t *testing.T) {
	t.Run("empty translation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]any{[]any{[]any{""}}})
		}))
		defer srv.Close()
		cfg := Config{Enabled: true, Provider: "google", TargetLanguage: "en", SourceLanguage: "ja", ApplyToPrimary: true, Fields: fieldsConfig{Title: true}, Google: googleConfig{Mode: "free", BaseURL: srv.URL}}
		movie := &models.Movie{Title: "テスト"}
		out, warning, _, err := newAllProvidersService(cfg, srv.Client()).TranslateMovie(context.Background(), movie, "")
		require.NoError(t, err)
		require.NotNil(t, out.Movie)
		assert.Contains(t, warning, "title: empty translation, kept original")
		assert.Equal(t, "テスト", movie.Title)
	})

	t.Run("count mismatch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": `["only_one"]`}}}})
		}))
		defer srv.Close()
		cfg := Config{Enabled: true, Provider: "openai", TargetLanguage: "en", SourceLanguage: "ja", Fields: fieldsConfig{Title: true, Description: true}, OpenAI: openAIConfig{BaseURL: srv.URL, APIKey: "k"}}
		_, warning, _, err := newAllProvidersService(cfg, srv.Client()).TranslateMovie(context.Background(), &models.Movie{Title: "テスト", Description: "説明"}, "")
		require.Error(t, err)
		assert.NotEmpty(t, warning)
	})
}

func TestProviderAcceptsHTTPClientInterface(t *testing.T) {
	builders := []struct {
		name  string
		build func(httpclient.HTTPClient) TranslatorProvider
	}{
		{"openai", func(c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "k"}}, c)
		}},
		{"deepl", func(c httpclient.HTTPClient) TranslatorProvider {
			return NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "k"}}, c)
		}},
		{"google", func(c httpclient.HTTPClient) TranslatorProvider {
			return NewGoogleProvider(Config{Google: googleConfig{APIKey: "k", Mode: "paid"}}, c)
		}},
		{"anthropic", func(c httpclient.HTTPClient) TranslatorProvider {
			return NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "k"}}, c)
		}},
		{"openai-compatible", func(c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{Model: "m"}}, c)
		}},
	}
	for _, b := range builders {
		t.Run(b.name, func(t *testing.T) {
			mock := &mockHTTPClient{doFunc: func(*http.Request) (*http.Response, error) { return nil, errors.New("injected mock") }}
			_, err := b.build(mock).Translate(context.Background(), "ja", "en", []string{"test"})
			require.Error(t, err)
			assert.True(t, mock.called)
			var te *translationError
			require.ErrorAs(t, err, &te)
			assert.Equal(t, TranslationErrorProvider, te.Kind)
		})
	}
}

func TestOpenAICompatibleProvider_PreservesRawLLMOnParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not-json-response"}}]}`))
	}))
	defer srv.Close()
	cfg := ConfigFromApp(config.TranslationConfig{Provider: "openai-compatible", OpenAICompatible: config.OpenAICompatibleTranslationConfig{BaseURL: srv.URL, Model: "test-model"}})
	res, err := NewOpenAICompatibleProvider(cfg, srv.Client()).Translate(context.Background(), "ja", "en", []string{"テスト"})
	require.Error(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "not-json-response", res.RawLLM)
}

func TestAnthropicDecodeResponse_ThinkingBlocks(t *testing.T) {
	adapter := &anthropicChatAdapter{apiKey: "test-key"}
	payload, err := json.Marshal(map[string]any{"content": []map[string]any{{"type": "thinking", "text": "reason"}, {"type": "text", "text": `{"translations":["Hello"]}`}}})
	require.NoError(t, err)
	res, err := adapter.DecodeResponse("anthropic", payload, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"Hello"}, res.Texts)

	thinkingOnly, err := json.Marshal(map[string]any{"content": []map[string]any{{"type": "thinking", "text": "only"}}})
	require.NoError(t, err)
	_, err = adapter.DecodeResponse("anthropic", thinkingOnly, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no text content blocks")
}

func TestTranslateWithGoogleFree_CancelsSiblingsOnFirstError(t *testing.T) {
	var total atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if total.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			_, _ = w.Write([]byte(`[[["ok","orig"]]]`))
		}
	}))
	defer srv.Close()

	cfg := ConfigFromApp(config.TranslationConfig{Provider: "google", Google: config.GoogleTranslationConfig{Mode: "free", BaseURL: srv.URL}})
	start := time.Now()
	_, err := translateWithGoogleFree(context.Background(), srv.Client(), cfg, "ja", "en", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"})
	require.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = translateWithGoogleFree(ctx, srv.Client(), cfg, "ja", "en", []string{"a"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestLogHygiene_LLMBodyReadFailures(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "translation-hygiene.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger() })

	const sourceText = "SECRET_BODYREAD_TEXT_5qz"
	cases := []struct {
		name string
		svc  *Service
	}{
		{"shared pipeline", New(Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", Fields: fieldsConfig{Title: true}, OpenAI: openAIConfig{BaseURL: "http://provider.invalid/v1", APIKey: "k", Model: "m"}}, NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: "http://provider.invalid/v1", APIKey: "k", Model: "m"}}, errBodyReadClient{}))},
		{"legacy pipeline", New(Config{Enabled: true, Provider: "openai-compatible", SourceLanguage: "ja", TargetLanguage: "en", Fields: fieldsConfig{Title: true}, OpenAICompatible: openAICompatibleConfig{BaseURL: "http://provider.invalid/v1", Model: "m"}}, NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "http://provider.invalid/v1", Model: "m"}}, errBodyReadClient{}))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, code, err := tc.svc.TranslateMovie(context.Background(), &models.Movie{Title: sourceText}, "")
			require.Error(t, err)
			assert.Equal(t, TranslationWarningUnavailable, code)
			raw, rerr := os.ReadFile(logPath)
			require.NoError(t, rerr)
			for _, surface := range []string{err.Error(), string(raw)} {
				for _, secret := range []string{"http://", "https://", "key=", sourceText, bodyReadFailureDump, "SECRET_KEY"} {
					assert.NotContains(t, surface, secret)
				}
			}
		})
	}
}

func TestGooglePaid_ContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(500 * time.Millisecond) }))
	defer srv.Close()
	cfg := Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "k", BaseURL: srv.URL}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := NewGoogleProvider(cfg, srv.Client()).Translate(ctx, "ja", "en", []string{"test"})
	require.Error(t, err)
}

type missingResultContractProvider struct {
	calls          int
	source, target string
	texts          []string
	result         *translationResult
}

func (*missingResultContractProvider) Name() string { return "openai" }
func (p *missingResultContractProvider) Translate(_ context.Context, source, target string, texts []string) (*translationResult, error) {
	p.calls++
	p.source, p.target = source, target
	p.texts = append([]string(nil), texts...)
	return p.result, nil
}

func TestTranslateMovieContainsMissingProviderResultWithoutMutatingMovie(t *testing.T) {
	for _, applyToPrimary := range []bool{false, true} {
		t.Run(fmt.Sprintf("apply_%v", applyToPrimary), func(t *testing.T) {
			provider := &missingResultContractProvider{}
			cfg := Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: applyToPrimary, Fields: fieldsConfig{Title: true, Description: true}}
			service := New(cfg, provider)
			movie := &models.Movie{
				ContentID: "provider-contract", ID: "PROVIDER-001", Title: "Private original title", Description: "Private original description",
				Genres:       []models.Genre{{ID: 12, Name: "Original genre"}},
				Actresses:    []models.Actress{{ID: 13, JapaneseName: "原名"}},
				Translations: []models.MovieTranslation{{Language: "en", Title: "Existing translation", SettingsHash: "previous"}},
			}
			before := movie.Clone()
			output, warning, code, err := service.TranslateMovie(t.Context(), movie, "current-settings")
			require.Nil(t, output)
			require.EqualError(t, err, "translation provider returned no result")
			require.Equal(t, TranslationWarningUnavailable, code)
			require.Equal(t, "Translation (openai): provider unavailable or unusable response", warning)
			status, hasStatus := WarningStatusCode(t.Context(), err)
			require.Zero(t, status)
			require.False(t, hasStatus)
			require.Equal(t, before, movie)
			require.Equal(t, 1, provider.calls)

			provider.result = &translationResult{Texts: []string{"Translated title", "Translated description"}}
			output, warning, code, err = service.TranslateMovie(t.Context(), movie, "current-settings")
			require.NoError(t, err)
			require.Empty(t, warning)
			require.Empty(t, code)
			require.Equal(t, 2, provider.calls)
			require.Equal(t, "Translated title", output.Movie.Title)
			require.Equal(t, "Translated description", output.Movie.Description)
			require.Equal(t, "translation:openai", output.Movie.SourceName)
			require.Equal(t, "current-settings", output.Movie.SettingsHash)
			if applyToPrimary {
				before.Title, before.Description = "Translated title", "Translated description"
			}
			require.Equal(t, before, movie)
		})
	}
}

func TestProvidersRejectInvalidBaseBeforeTransport(t *testing.T) {
	var calls atomic.Int32
	client := &http.Client{Transport: failurePathTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected transport")
	})}
	const base = "://invalid"
	providers := map[string]TranslatorProvider{
		"google paid": NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "k", BaseURL: base}}, client),
		"google free": NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModeFree, BaseURL: base}}, client),
		"deepl":       NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "k", BaseURL: base}}, client),
		"openai":      NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "k", BaseURL: base, Model: "m"}}, client),
		"anthropic":   NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "k", BaseURL: base, Model: "m"}}, client),
	}
	for name, provider := range providers {
		t.Run(name, func(t *testing.T) {
			res, err := provider.Translate(context.Background(), "ja", "en", []string{"text"})
			require.Error(t, err)
			require.Nil(t, res)
		})
	}
	require.Zero(t, calls.Load())
}

type compatiblePreflightBody struct {
	io.Reader
	closes int
}

func (b *compatiblePreflightBody) Close() error { b.closes++; return nil }

func TestOpenAICompatiblePreflightEmptyWork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
	}{{name: "nil"}, {name: "empty", texts: []string{}}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "https://compatible.example/v1", APIKey: "fixture-api-key", Model: "fixture-model", BackendType: "other"}}
			calls := 0
			body := &compatiblePreflightBody{Reader: strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated fixture"}}]}`)}
			client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "https://compatible.example/v1/chat/completions", req.URL.String())
				require.Equal(t, "Bearer fixture-api-key", req.Header.Get("Authorization"))
				var reqBody openAIChatRequest
				require.NoError(t, json.NewDecoder(req.Body).Decode(&reqBody))
				require.Equal(t, "fixture-model", reqBody.Model)
				require.NotNil(t, reqBody.Temperature)
				require.Zero(t, *reqBody.Temperature)
				return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
			}}
			provider := NewOpenAICompatibleProvider(cfg, client)
			res, err := provider.Translate(context.Background(), "ja", "en", tc.texts)
			require.NoError(t, err)
			require.Empty(t, res.Texts)
			require.Zero(t, calls)
			res, err = provider.Translate(context.Background(), "ja", "en", []string{"source text fixture"})
			require.NoError(t, err)
			require.Equal(t, []string{"translated fixture"}, res.Texts)
			require.Equal(t, 1, body.closes)
			require.Equal(t, 1, calls)
		})
	}
}

func TestOpenAITemperatureRequests(t *testing.T) {
	reasoning := []string{
		"gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5.5",
		"gpt-5.6", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
		"gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-6.1-sol",
		"o1", "o1-mini", "o1-preview", "o3", "o3-mini", "o4-mini",
	}
	legacy := []string{
		"gpt-5.1", "gpt-5.2", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "", "gpt-4o-mini", "gpt-4.1",
		"gpt-3.5-turbo", "custom-model", "gpt-50", "gpt-5-custom", "gpt-5-chat-latest", "gpt-6-custom",
		"gpt-6.2-sol", "gpt-5-2026-02-30", "gpt-5-2026-1-01", "gpt-5-2026-01-01-extra", "o10", "o3-custom",
	}
	type testCase struct {
		model      string
		omit       bool
		compatible bool
	}
	var cases []testCase
	for _, m := range reasoning {
		cases = append(cases, testCase{m, true, false}, testCase{m + "-2026-01-01", true, false}, testCase{m, false, true})
	}
	for _, m := range legacy {
		cases = append(cases, testCase{m, false, false}, testCase{m + "-2026-01-01", false, false})
	}
	cases = append(cases, testCase{"  gpt-5.6-luna  ", true, false}, testCase{"gpt-5-2025-08-07", true, false}, testCase{"gpt-5.1-2025-11-13", false, false})

	for _, tt := range cases {
		calls := 0
		client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
			calls++
			var body map[string]json.RawMessage
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			model := strings.TrimSpace(tt.model)
			if model == "" {
				model = "gpt-4o-mini"
			}
			require.JSONEq(t, `"`+model+`"`, string(body["model"]))
			temp, present := body["temperature"]
			require.Equal(t, !tt.omit, present, model)
			if present {
				require.Equal(t, "0", string(temp))
			}
			require.NotContains(t, body, "reasoning_effort")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated"}}]}`))}, nil
		}}
		cfg := Config{OpenAI: openAIConfig{APIKey: "k", Model: tt.model}, OpenAICompatible: openAICompatibleConfig{BaseURL: "https://compatible.example/v1", APIKey: "k", Model: tt.model, BackendType: "other"}}
		var p TranslatorProvider = NewOpenAIProvider(cfg, client)
		if tt.compatible {
			p = NewOpenAICompatibleProvider(cfg, client)
		}
		res, err := p.Translate(context.Background(), "ja", "en", []string{"source"})
		require.NoError(t, err, tt.model)
		require.Equal(t, []string{"translated"}, res.Texts)
		require.Equal(t, 1, calls)
	}
}

func TestGooglePaidRequestWireAndRedaction(t *testing.T) {
	for _, source := range []string{"", "auto", "ja"} {
		t.Run("wire_"+source, func(t *testing.T) {
			client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "https://provider.invalid/language/translate/v2?key=synthetic%2B%26key", req.URL.String())
				raw, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				want := `{"q":["first\n\"\\日本語","\u003c\u0026\u003e\u2029"],"target":"en","format":"text"}`
				if source == "ja" {
					want = `{"q":["first\n\"\\日本語","\u003c\u0026\u003e\u2029"],"target":"en","source":"ja","format":"text"}`
				}
				require.Equal(t, want, string(raw))
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"translations":[{"translatedText":"first &amp;"},{"translatedText":"second"}]}}`))}, nil
			}}
			cfg := Config{Google: googleConfig{APIKey: " synthetic+&key ", BaseURL: " https://provider.invalid/ "}}
			res, err := translateWithGooglePaid(t.Context(), client, cfg, source, "en", []string{"first\n\"\\日本語", "<&>\u2029"})
			require.NoError(t, err)
			require.Equal(t, []string{"first &", "second"}, res.Texts)
		})
	}

	cfg := Config{Google: googleConfig{APIKey: "synthetic-secret", BaseURL: "http://["}}
	client := &mockHTTPClient{doFunc: func(*http.Request) (*http.Response, error) { t.Fatal("reached transport"); return nil, nil }}
	res, err := translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.Nil(t, res)
	require.EqualError(t, err, "google paid translation request construction failed")
	require.NotContains(t, err.Error(), cfg.Google.APIKey)

	cfg.Google.BaseURL = "https://provider.invalid"
	client.doFunc = func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(req.URL.String() + " private text")
	}
	res, err = translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.Nil(t, res)
	require.EqualError(t, err, "google paid translation request failed")
	require.NotContains(t, err.Error(), cfg.Google.APIKey)
	require.NotContains(t, err.Error(), "private text")

	interfaces := []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()}
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		for _, iface := range interfaces {
			require.False(t, typ.Implements(iface))
			require.False(t, reflect.PointerTo(typ).Implements(iface))
		}
		switch typ.Kind() {
		case reflect.String:
		case reflect.Slice:
			check(typ.Elem())
		case reflect.Struct:
			for i := 0; i < typ.NumField(); i++ {
				check(typ.Field(i).Type)
			}
		default:
			t.Fatalf("unexpected JSON input type: %v", typ)
		}
	}
	check(reflect.TypeFor[googlePaidTranslateRequest]())
}

type retryCancellationContractProvider struct {
	success bool
	inputs  [][]string
}

func (*retryCancellationContractProvider) Name() string { return "openai" }
func (p *retryCancellationContractProvider) Translate(_ context.Context, _, _ string, texts []string) (*translationResult, error) {
	p.inputs = append(p.inputs, append([]string(nil), texts...))
	if p.success {
		return &translationResult{Texts: []string{"Recovered title", "Recovered description"}}, nil
	}
	return &translationResult{RawLLM: "incomplete"}, &translationError{Kind: TranslationErrorParse, Message: "missing markers"}
}

func TestTranslateMovieCancellationDuringRetryBackoffPreservesAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &retryCancellationContractProvider{}
		cfg := Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true, Fields: fieldsConfig{Title: true, Description: true}}
		service := New(cfg, provider)
		movie := &models.Movie{
			ID: "RETRY-001", ContentID: "retry00001", Title: "原題", Description: "元の説明",
			Genres:       []models.Genre{{ID: 31, Name: "Original genre"}},
			Actresses:    []models.Actress{{ID: 32, JapaneseName: "元の名前"}},
			Translations: []models.MovieTranslation{{Language: "en", Title: "Existing title", SettingsHash: "old"}},
		}
		before := movie.Clone()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		var output *TranslationOutput
		var warning string
		var code TranslationWarningCode
		var err error
		defer func() { cancel(); <-done }()

		started := time.Now()
		go func() {
			defer close(done)
			output, warning, code, err = service.TranslateMovie(ctx, movie, "new-settings")
		}()
		synctest.Wait()
		require.Equal(t, started, time.Now())
		require.Equal(t, [][]string{{before.Title, before.Description}}, provider.inputs)
		cancel()
		synctest.Wait()
		<-done
		require.Equal(t, started, time.Now())
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, output)
		require.Empty(t, warning)
		require.Empty(t, code)
		require.Equal(t, before, movie)
		require.Len(t, provider.inputs, 1)

		provider.success = true
		output, warning, code, err = service.TranslateMovie(t.Context(), movie, "recovered-settings")
		require.NoError(t, err)
		require.Empty(t, warning)
		require.Empty(t, code)
		require.Equal(t, "Recovered title", output.Movie.Title)
		require.Equal(t, "Recovered description", output.Movie.Description)
		before.Title, before.Description = "Recovered title", "Recovered description"
		require.Equal(t, before, movie)
	})
}

func TestCompactParserAndHelpers(t *testing.T) {
	for _, payload := range []string{"", "plain provider prose", "<<<JZ_1>>>later item"} {
		got, err := parseCompactTranslationPayload(payload, 2)
		require.EqualError(t, err, "failed to parse compact translation payload: missing output marker 0")
		require.Nil(t, got)
	}
	got, err := parseCompactTranslationPayload("<<<JZ_0>>> 日本語 🌸 \n<<<JZ_1>>> deuxième élément ", 2)
	require.NoError(t, err)
	require.Equal(t, []string{"日本語 🌸", "deuxième élément"}, got)

	_, err = parseLLMTranslationPayload("<<<JZ_0>>>\nhello", 2)
	assert.Error(t, err)
	assert.False(t, looksLikeOllamaBaseURL("://not-a-url"))
	assert.Equal(t, "", extractContentString(nil))
	assert.Equal(t, "", extractContentString(json.RawMessage{}))
	raw := json.RawMessage(`{"thinking":"...","content":"text"}`)
	assert.Equal(t, string(raw), extractContentString(raw))

	strategies := buildOpenAICompatibleThinkingStrategies("http://llama-host:8080", "model", openAICompatibleConfig{})
	require.NotEmpty(t, strategies)
	assert.Equal(t, openAICompatibleThinkingStrategyEnableThinking, strategies[0])
}

func TestTranslateMovie_AllFieldsAndGuards(t *testing.T) {
	svc := New(Config{
		Enabled: true, Provider: "deepl", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true,
		Fields: fieldsConfig{Title: true, OriginalTitle: true, Description: true, Director: true, Maker: true, Label: true, Series: true, Genres: true, Actresses: true},
	}, &coverageMockProvider{name: "deepl", result: &translationResult{Texts: []string{
		"translated title", "translated orig", "translated desc", "translated dir", "translated maker",
		"translated label", "translated series", "genre1", "actress1",
	}}})
	movie := &models.Movie{
		Title: "タイトル", OriginalTitle: "オリジナル", Description: "説明", Director: "監督",
		Maker: "メーカー", Label: "レーベル", Series: "シリーズ",
		Genres: []models.Genre{{Name: "ジャンル1"}}, Actresses: []models.Actress{{JapaneseName: "女優1"}},
	}
	out, _, _, err := svc.TranslateMovie(context.Background(), movie, "hash123")
	require.NoError(t, err)
	require.NotNil(t, out)
	assert.Equal(t, "translated title", movie.Title)
	assert.Equal(t, "genre1", movie.Genres[0].Name)

	var nilSvc *Service
	_, _, _, err = nilSvc.TranslateMovie(context.Background(), &models.Movie{}, "")
	assert.ErrorContains(t, err, "nil Service")

	_, _, _, err = New(Config{Enabled: true, TargetLanguage: ""}).TranslateMovie(context.Background(), &models.Movie{Title: "t"}, "")
	assert.ErrorContains(t, err, "target language")

	_, _, _, err = New(Config{Enabled: true, Provider: "nonexistent", TargetLanguage: "en", Fields: fieldsConfig{Title: true}}).TranslateMovie(context.Background(), &models.Movie{Title: "h"}, "")
	assert.ErrorContains(t, err, "unsupported")

	for _, cfg := range []Config{{Enabled: false}, {Enabled: true, Provider: "google", SourceLanguage: "en", TargetLanguage: "en"}} {
		_, warning, code, err := New(cfg).TranslateMovie(context.Background(), &models.Movie{Title: "x"}, "")
		require.NoError(t, err)
		assert.Empty(t, warning)
		assert.Empty(t, string(code))
	}
}

func TestWarningStatusCodeAndRetryable(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	for _, tc := range []struct {
		name       string
		ctx        context.Context
		err        error
		wantStatus int
		wantOK     bool
	}{
		{"nil", context.Background(), nil, 0, false},
		{"typed 429", context.Background(), &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, 429, true},
		{"non-HTTP", context.Background(), &translationError{Kind: TranslationErrorProvider}, 0, false},
		{"untyped", context.Background(), errors.New("generic"), 0, false},
		{"done ctx", canceledCtx, &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, 0, false},
	} {
		status, ok := WarningStatusCode(tc.ctx, tc.err)
		assert.Equal(t, tc.wantOK, ok, tc.name)
		assert.Equal(t, tc.wantStatus, status, tc.name)
	}

	assert.True(t, isRetryableError(nil, &translationResult{RawLLM: "out"}))
	assert.False(t, isRetryableError(nil, &translationResult{Texts: []string{"ok"}}))
	assert.True(t, isRetryableError(&translationError{Kind: TranslationErrorCountMismatch}, &translationResult{RawLLM: "out"}))
	assert.True(t, isRetryableError(&translationError{Kind: TranslationErrorParse}, &translationResult{RawLLM: "out"}))
	assert.False(t, isRetryableError(&translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500}, nil))
	assert.False(t, isRetryableError(errors.New("generic"), nil))
}

func TestProviderGuardsNilEmptyAndMissingConfig(t *testing.T) {
	var nilDeepL *DeepLProvider
	var nilGoogle *GoogleProvider
	var nilAnthropic *AnthropicProvider
	var nilOpenAI *OpenAIProvider
	var nilCompat *OpenAICompatibleProvider

	for _, p := range []TranslatorProvider{nilDeepL, nilGoogle, nilAnthropic, nilOpenAI, nilCompat} {
		_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
		assert.ErrorContains(t, err, "nil receiver")
	}

	for _, tc := range []struct {
		p       TranslatorProvider
		wantErr string
	}{
		{NewDeepLProvider(Config{}, nil), "api_key is required"},
		{NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid}}, nil), "api_key is required"},
		{NewOpenAIProvider(Config{}, nil), "api_key is required"},
		{NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "http://localhost"}}, http.DefaultClient), "model is required"},
	} {
		_, err := tc.p.Translate(context.Background(), "ja", "en", []string{"test"})
		assert.ErrorContains(t, err, tc.wantErr)
	}

	for _, p := range []TranslatorProvider{
		NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "k"}}, nil),
		NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "k"}}, nil),
		NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModeFree}}, nil),
		NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "k"}}, nil),
		NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "k"}}, nil),
	} {
		res, err := p.Translate(context.Background(), "ja", "en", []string{})
		require.NoError(t, err)
		assert.Empty(t, res.Texts)
	}
}

func TestParseAndProviderDecodeFailures_TypedParseErrors(t *testing.T) {
	for _, payload := range []string{"not json", `{"a":1}`, `[]`, `[1]`, `[[[1]]]`} {
		_, err := parseGoogleFreeResponse([]byte(payload))
		var te *translationError
		require.ErrorAs(t, err, &te, payload)
		assert.Equal(t, TranslationErrorParse, te.Kind)
	}

	for _, tc := range []struct {
		name  string
		body  string
		build func(base string, c httpclient.HTTPClient) TranslatorProvider
	}{
		{"google paid", "not valid json", func(base string, c httpclient.HTTPClient) TranslatorProvider {
			return NewGoogleProvider(Config{Google: googleConfig{Mode: "paid", BaseURL: base, APIKey: "k"}}, c)
		}},
		{"deepl", "not valid json", func(base string, c httpclient.HTTPClient) TranslatorProvider {
			return NewDeepLProvider(Config{DeepL: deepLConfig{BaseURL: base, APIKey: "k"}}, c)
		}},
		{"openai", "not valid json", func(base string, c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: base, APIKey: "k", Model: "m"}}, c)
		}},
		{"anthropic", "not valid json", func(base string, c httpclient.HTTPClient) TranslatorProvider {
			return NewAnthropicProvider(Config{Anthropic: anthropicConfig{BaseURL: base, APIKey: "k", Model: "m"}}, c)
		}},
		{"openai no choices", `{"choices":[]}`, func(base string, c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: base, APIKey: "k", Model: "m"}}, c)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := tc.build(srv.URL, srv.Client()).Translate(context.Background(), "ja", "en", []string{"x"})
			var te *translationError
			require.ErrorAs(t, err, &te)
			assert.Equal(t, TranslationErrorParse, te.Kind)
		})
	}
}

type errBodyReadClient struct{}

const bodyReadFailureDump = "BODY_DUMP_SECRET_7xk"

func (errBodyReadClient) Do(_ *http.Request) (*http.Response, error) {
	return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Header: make(http.Header), Body: &failingReadCloser{}}, nil
}

type failingReadCloser struct{}

func (*failingReadCloser) Read([]byte) (int, error) {
	return 0, errors.New("read tcp: connection reset by peer; dump=" + bodyReadFailureDump + " url=http://leaked.invalid/endpoint?key=SECRET_KEY")
}
func (*failingReadCloser) Close() error { return nil }
