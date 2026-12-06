package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
)

// =============================================================================
// New tests
// =============================================================================

func TestNew(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{
			name: "returns non-nil service",
			cfg:  Config{Enabled: true},
		},
		{
			name: "service has http client",
			cfg:  Config{},
		},
		{
			name: "service preserves config",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpClient := &http.Client{}
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)
			assert.NotNil(t, s)
			assert.Equal(t, tt.cfg.Enabled, s.cfg.Enabled)
		})
	}
}

// =============================================================================
// TranslateMovie tests - early returns and validation
// =============================================================================

func TestTranslateMovie_EarlyReturns(t *testing.T) {
	httpClient := &http.Client{}

	tests := []struct {
		name    string
		service *Service
		movie   *models.Movie
		wantErr bool
		wantNil bool
	}{
		{
			name:    "nil service returns error",
			service: nil,
			movie:   &models.Movie{Title: "Test"},
			wantErr: true,
		},
		{
			name: "nil movie returns nil",
			service: New(Config{
				Enabled: true,
			},
				NewOpenAIProvider(Config{
					Enabled: true,
				}, httpClient),
				NewOpenAICompatibleProvider(Config{
					Enabled: true,
				}, httpClient),
				NewDeepLProvider(Config{
					Enabled: true,
				}, httpClient),
				NewGoogleProvider(Config{
					Enabled: true,
				}, httpClient),
				NewAnthropicProvider(Config{
					Enabled: true,
				}, httpClient),
			),
			movie:   nil,
			wantNil: true,
		},
		{
			name: "disabled service returns nil",
			service: New(Config{
				Enabled: false,
			},
				NewOpenAIProvider(Config{
					Enabled: false,
				}, httpClient),
				NewOpenAICompatibleProvider(Config{
					Enabled: false,
				}, httpClient),
				NewDeepLProvider(Config{
					Enabled: false,
				}, httpClient),
				NewGoogleProvider(Config{
					Enabled: false,
				}, httpClient),
				NewAnthropicProvider(Config{
					Enabled: false,
				}, httpClient),
			),
			movie:   &models.Movie{Title: "Test"},
			wantNil: true,
		},
		{
			name: "missing target language returns error",
			service: New(Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "",
			},
				NewOpenAIProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "",
				}, httpClient),
				NewOpenAICompatibleProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "",
				}, httpClient),
				NewDeepLProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "",
				}, httpClient),
				NewGoogleProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "",
				}, httpClient),
				NewAnthropicProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					TargetLanguage: "",
				}, httpClient),
			),
			movie:   &models.Movie{Title: "Test"},
			wantErr: true,
		},
		{
			name: "same source and target language returns nil",
			service: New(Config{
				Enabled:        true,
				Provider:       "openai",
				SourceLanguage: "en",
				TargetLanguage: "en",
			},
				NewOpenAIProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					SourceLanguage: "en",
					TargetLanguage: "en",
				}, httpClient),
				NewOpenAICompatibleProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					SourceLanguage: "en",
					TargetLanguage: "en",
				}, httpClient),
				NewDeepLProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					SourceLanguage: "en",
					TargetLanguage: "en",
				}, httpClient),
				NewGoogleProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					SourceLanguage: "en",
					TargetLanguage: "en",
				}, httpClient),
				NewAnthropicProvider(Config{
					Enabled:        true,
					Provider:       "openai",
					SourceLanguage: "en",
					TargetLanguage: "en",
				}, httpClient),
			),
			movie:   &models.Movie{Title: "Test"},
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, _, _, err := tt.service.TranslateMovie(context.Background(), tt.movie, "")
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, output)
			} else {
				require.NoError(t, err)
				assert.Nil(t, output)
			}
		})
	}
}

// =============================================================================
// TranslateMovie tests - ApplyToPrimary flag
// =============================================================================

func TestTranslateMovie_ApplyToPrimary(t *testing.T) {
	t.Run("apply to primary enabled", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `["Translated Title"]`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		cfg := Config{
			Enabled:        true,
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			ApplyToPrimary: true,
			Fields: fieldsConfig{
				Title: true,
			},
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}

		httpClient := server.Client()
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)
		movie := &models.Movie{Title: "テスト"}
		output, _, _, err := s.TranslateMovie(context.Background(), movie, "")

		require.NoError(t, err)
		require.NotNil(t, output)
		require.NotNil(t, output.Movie)
		assert.Equal(t, "Translated Title", output.Movie.Title)
		// Verify movie was mutated when ApplyToPrimary is enabled
		assert.Equal(t, "Translated Title", movie.Title)
	})

	t.Run("apply to primary disabled", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `["Translated Title"]`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		cfg := Config{
			Enabled:        true,
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			ApplyToPrimary: false,
			Fields: fieldsConfig{
				Title: true,
			},
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}

		httpClient := server.Client()
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)
		movie := &models.Movie{Title: "テスト"}
		originalTitle := movie.Title
		output, _, _, err := s.TranslateMovie(context.Background(), movie, "")

		require.NoError(t, err)
		require.NotNil(t, output)
		require.NotNil(t, output.Movie)
		assert.Equal(t, "Translated Title", output.Movie.Title)
		// Verify movie was NOT mutated when ApplyToPrimary is disabled
		assert.Equal(t, originalTitle, movie.Title)
	})
}

// =============================================================================
// translateTexts tests - connection failure handling
// =============================================================================

func TestTranslateTexts_ConnectionFailure(t *testing.T) {
	t.Run("openai connection refused", func(t *testing.T) {
		// Create a test server that immediately closes to force connection refused
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		server.Close() // Close immediately to make connection fail

		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}

		httpClient := server.Client()
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)
		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

		require.Error(t, err)
		// Raw transport errors are wrapped as a typed translationError (Kind=provider)
		// so request URLs/credentials are not leaked; connection detail stays in
		// debug logs only, so assert the kind instead.
		var te *translationError
		assert.True(t, errors.As(err, &te) && te.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})

	t.Run("deepl connection refused", func(t *testing.T) {
		// Create a test server that immediately closes to force connection refused
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		server.Close() // Close immediately to make connection fail

		cfg := Config{
			Provider:       "deepl",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			DeepL: deepLConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}

		httpClient := server.Client()
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)
		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

		require.Error(t, err)
		// Verify it's a connection-related (provider) error. Raw transport errors are
		// now wrapped as a typed translationError so request URLs/credentials are
		// not leaked; the connection detail stays in debug logs only.
		errMsg := err.Error()
		assert.True(t, strings.Contains(errMsg, "connection refused") ||
			strings.Contains(errMsg, "dial tcp") ||
			strings.Contains(errMsg, "connection reset") ||
			strings.Contains(errMsg, "translation request failed"),
			"expected connection/provider error, got: %v", errMsg)
	})
}

// =============================================================================
// translateTexts tests - provider dispatch
// =============================================================================

// newProviderDispatchClient checks the selected provider's real default endpoint
// and wire format without handing that URL to any network-capable client.
func newProviderDispatchClient(t *testing.T, provider string) *mockHTTPClient {
	t.Helper()
	provider = strings.ToLower(provider)
	expectedURLs := map[string]string{
		"openai":            "https://api.openai.com/v1/chat/completions",
		"deepl":             "https://api-free.deepl.com/v2/translate",
		"openai-compatible": "http://localhost:11434/v1/chat/completions",
		"anthropic":         "https://api.anthropic.com/v1/messages",
	}
	expectedURL, sendsRequest := expectedURLs[provider]
	calls := 0
	t.Cleanup(func() {
		expectedCalls := 0
		if sendsRequest {
			expectedCalls = 1
		}
		assert.Equal(t, expectedCalls, calls, "provider dispatch request count")
	})
	return &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
		calls++
		require.True(t, sendsRequest, "validation failure must not make a request")
		assert.Equal(t, http.MethodPost, req.Method)
		assert.Equal(t, expectedURL, req.URL.String())
		assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
		var payload map[string]json.RawMessage
		require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
		if provider == "deepl" {
			assert.Equal(t, "DeepL-Auth-Key test-key", req.Header.Get("Authorization"))
			assert.JSONEq(t, `["test"]`, string(payload["text"]))
			assert.JSONEq(t, `"JA"`, string(payload["source_lang"]))
			assert.JSONEq(t, `"EN"`, string(payload["target_lang"]))
		} else {
			model := "gpt-4o-mini"
			if provider == "anthropic" {
				model = "claude-sonnet-4-20250514"
				assert.Equal(t, "test-key", req.Header.Get("x-api-key"))
				assert.Equal(t, "2023-06-01", req.Header.Get("anthropic-version"))
			} else if provider == "openai-compatible" {
				model = "llama3"
				assert.Empty(t, req.Header.Get("Authorization"))
			} else {
				assert.Equal(t, "Bearer test-key", req.Header.Get("Authorization"))
			}
			assert.JSONEq(t, `"`+model+`"`, string(payload["model"]))
			assert.Contains(t, string(payload["messages"]), "test")
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":"synthetic dispatch rejection"}`)),
			Request:    req,
		}, nil
	}}
}

func TestTranslateTexts_Dispatch(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		cfg         Config
		wantErr     bool
		errContains string
	}{
		{
			name:     "openai provider",
			provider: "openai",
			cfg: Config{
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAI: openAIConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true, // Synthetic provider HTTP error
		},
		{
			name:     "deepl provider",
			provider: "deepl",
			cfg: Config{
				Provider:       "deepl",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				DeepL: deepLConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true, // Synthetic provider HTTP error
		},
		{
			name:     "google paid mode requires api key",
			provider: "google",
			cfg: Config{
				Provider:       "google",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Google: googleConfig{
					Mode:   "paid",
					APIKey: "",
				},
			},
			wantErr:     true,
			errContains: "google api_key is required for paid mode",
		},
		{
			name:     "unsupported provider",
			provider: "custom",
			cfg: Config{
				Provider:       "custom",
				TargetLanguage: "en",
				SourceLanguage: "ja",
			},
			wantErr:     true,
			errContains: "unsupported translation provider",
		},
		{
			name:     "uppercase provider",
			provider: "OPENAI",
			cfg: Config{
				Provider:       "OPENAI",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAI: openAIConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true,
		},
		{
			name:     "mixed case provider",
			provider: "DeePl",
			cfg: Config{
				Provider:       "DeePl",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				DeepL: deepLConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpClient := newProviderDispatchClient(t, tt.provider)
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				} else {
					var typed *translationError
					require.ErrorAs(t, err, &typed)
					assert.Equal(t, TranslationErrorHTTPStatus, typed.Kind)
					assert.Equal(t, http.StatusForbidden, typed.StatusCode)
					assert.Equal(t, strings.ToLower(tt.provider)+" translation failed with status 403", typed.Message)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// =============================================================================
// DeepL provider tests
// =============================================================================

func TestTranslateWithDeepL(t *testing.T) {
	tests := []struct {
		name            string
		mode            models.DeepLMode // "free" or "pro"
		handler         func(http.ResponseWriter, *http.Request)
		wantErr         bool
		errContains     string
		expectCount     int // Expected number of results (default 1)
		validateRequest func(t *testing.T, r *http.Request)
	}{
		{
			name: "free mode success",
			mode: "free",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"translations": []map[string]string{
						{"text": "translated text"},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr: false,
			validateRequest: func(t *testing.T, r *http.Request) {
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				assert.Equal(t, "DeepL-Auth-Key test-key", r.Header.Get("Authorization"))

				var body map[string]interface{}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.Equal(t, "EN", body["target_lang"])
				assert.Equal(t, "JA", body["source_lang"])
			},
		},
		{
			name: "pro mode success",
			mode: "pro",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"translations": []map[string]string{
						{"text": "translated text"},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr: false,
			validateRequest: func(t *testing.T, r *http.Request) {
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				assert.Equal(t, "DeepL-Auth-Key test-key", r.Header.Get("Authorization"))

				var body map[string]interface{}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.Equal(t, "EN", body["target_lang"])
			},
		},
		{
			name: "API returns error status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("Forbidden"))
			},
			wantErr:     true,
			errContains: "deepl translation failed",
		},
		{
			name: "malformed JSON response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("not valid json"))
			},
			wantErr:     true,
			errContains: "failed to decode deepl response",
		},
		{
			name: "multiple texts translated",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"translations": []map[string]string{
						{"text": "first"},
						{"text": "second"},
						{"text": "third"},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr:     false,
			expectCount: 3,
			validateRequest: func(t *testing.T, r *http.Request) {
				var body map[string]interface{}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				texts, ok := body["text"].([]interface{})
				require.True(t, ok)
				assert.Len(t, texts, 3)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/v2/translate", func(w http.ResponseWriter, r *http.Request) {
				if tt.validateRequest != nil {
					tt.validateRequest(t, r)
				}
				tt.handler(w, r)
			})

			server := httptest.NewServer(mux)
			defer server.Close()

			mode := tt.mode
			if mode == "" {
				mode = models.DeepLModeFree
			}
			cfg := Config{
				Provider:       "deepl",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				DeepL: deepLConfig{
					Mode:    mode,
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}

			httpClient := server.Client()
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)
			inputTexts := []string{"test"}
			if tt.name == "multiple texts translated" {
				inputTexts = []string{"test1", "test2", "test3"}
			}
			result, err := s.translateTexts(context.Background(), "ja", "en", inputTexts)

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				expectedCount := 1
				if tt.expectCount > 0 {
					expectedCount = tt.expectCount
				}
				assert.Len(t, result, expectedCount)
				if expectedCount == 1 {
					assert.Equal(t, "translated text", result[0])
				}
			}
		})
	}
}

func TestTranslateWithDeepL_MissingAPIKey(t *testing.T) {
	httpClient := &http.Client{}
	cfg := Config{
		Provider:       "deepl",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		DeepL: deepLConfig{
			Mode:    "free",
			BaseURL: "http://example.com",
			APIKey:  "",
		},
	}
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "deepl api_key is required")
}

func TestTranslateWithDeepL_SourceLanguage(t *testing.T) {
	var capturedSourceLang string

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/translate", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		if sl, ok := body["source_lang"].(string); ok {
			capturedSourceLang = sl
		}
		response := map[string]interface{}{
			"translations": []map[string]string{
				{"text": "translated"},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	httpClient := server.Client()
	cfg := Config{
		Provider:       "deepl",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		DeepL: deepLConfig{
			Mode:    "free",
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
	require.NoError(t, err)
	assert.Equal(t, "JA", capturedSourceLang)
	assert.Len(t, result, 1)
}

// =============================================================================
// Google provider tests
// =============================================================================

func TestTranslateWithGoogle(t *testing.T) {
	tests := []struct {
		name        string
		mode        models.GoogleMode
		handler     func(http.ResponseWriter, *http.Request)
		wantErr     bool
		errContains string
	}{
		{
			name: "free mode success",
			mode: "free",
			handler: func(w http.ResponseWriter, r *http.Request) {
				// Google free API returns nested array format: [[[translated_text, null, ...]]]
				response := []any{
					[]any{
						[]any{"translated text", nil, "en", nil, nil, nil, "gtx"},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr: false,
		},
		{
			name: "paid mode success",
			mode: "paid",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"data": map[string]interface{}{
						"translations": []map[string]string{
							{"translatedText": "translated text"},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr: false,
		},
		{
			name: "missing API key for paid mode",
			mode: "paid",
			handler: func(w http.ResponseWriter, r *http.Request) {
				// Server won't be called
			},
			wantErr:     true,
			errContains: "google api_key is required for paid mode",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			if tt.handler != nil {
				// Google free uses /translate_a/single, paid uses /language/translate/v2
				if tt.mode == models.GoogleModeFree {
					mux.HandleFunc("/translate_a/single", tt.handler)
				} else {
					mux.HandleFunc("/language/translate/v2", tt.handler)
				}
			}

			server := httptest.NewServer(mux)
			defer server.Close()

			cfg := Config{
				Provider:       "google",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Google: googleConfig{
					Mode:    tt.mode,
					BaseURL: server.URL,
					APIKey: func() string {
						if tt.name == "missing API key for paid mode" {
							return ""
						}
						return "test-key"
					}(),
				},
			}

			httpClient := server.Client()
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)
			result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				assert.Len(t, result, 1)
				assert.Equal(t, "translated text", result[0])
			}
		})
	}
}

// =============================================================================
// OpenAI provider tests
// =============================================================================

func TestTranslateWithOpenAI(t *testing.T) {
	t.Run("successful translation", func(t *testing.T) {
		var capturedBody map[string]interface{}
		var capturedAuthHeader string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Verify endpoint
			assert.Equal(t, "/chat/completions", r.URL.Path)
			// Verify auth header
			capturedAuthHeader = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&capturedBody)
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `["translated text"]`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "translated text", result[0])
		assert.Equal(t, "gpt-4o-mini", capturedBody["model"])
		// Verify request structure
		messages := capturedBody["messages"].([]interface{})
		assert.Len(t, messages, 2)
		assert.Equal(t, "system", messages[0].(map[string]interface{})["role"])
		assert.Equal(t, "user", messages[1].(map[string]interface{})["role"])
		// Verify auth header format
		assert.Equal(t, "Bearer test-key", capturedAuthHeader)
	})

	t.Run("API returns error status", func(t *testing.T) {
		var capturedAuthHeader string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Verify endpoint
			assert.Equal(t, "/chat/completions", r.URL.Path)
			// Verify auth header
			capturedAuthHeader = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("Invalid API key"))
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "openai translation failed")
		assert.NotContains(t, err.Error(), "Invalid API key",
			"HTTP-status errors must not embed the provider response body")
		// Verify auth header format
		assert.Equal(t, "Bearer test-key", capturedAuthHeader)
	})

	t.Run("malformed JSON response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not valid json"))
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to decode openai response")
	})

	t.Run("empty choices in response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response := map[string]interface{}{
				"choices": []map[string]interface{}{},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "openai response contained no choices")
	})

	t.Run("invalid JSON in content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": "not a json array",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse translated output payload")
	})
}

func TestTranslateWithOpenAI_DefaultValues(t *testing.T) {
	t.Run("default model when not specified", func(t *testing.T) {
		var capturedBody map[string]interface{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&capturedBody)
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `["translated"]`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
				Model:   "",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "gpt-4o-mini", capturedBody["model"])
	})
}

func TestTranslateWithGooglePaid(t *testing.T) {
	tests := []struct {
		name            string
		handler         func(http.ResponseWriter, *http.Request)
		validateRequest func(t *testing.T, r *http.Request)
		wantErr         bool
		errContains     string
	}{
		{
			name: "successful paid translation",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"data": map[string]interface{}{
						"translations": []map[string]string{
							{"translatedText": "translated text"},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			validateRequest: func(t *testing.T, r *http.Request) {
				// Verify endpoint
				assert.Equal(t, "/language/translate/v2", r.URL.Path)
				// Verify key query parameter
				assert.Contains(t, r.URL.RawQuery, "key=")
			},
			wantErr: false,
		},
		{
			name: "API returns error status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("Unauthorized"))
			},
			validateRequest: func(t *testing.T, r *http.Request) {
				// Verify endpoint
				assert.Equal(t, "/language/translate/v2", r.URL.Path)
			},
			wantErr:     true,
			errContains: "google paid translation failed",
		},
		{
			name: "malformed JSON response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("not valid json"))
			},
			validateRequest: func(t *testing.T, r *http.Request) {
				// Verify endpoint
				assert.Equal(t, "/language/translate/v2", r.URL.Path)
			},
			wantErr:     true,
			errContains: "failed to decode google paid response",
		},
		{
			name: "HTML entity unescaping",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"data": map[string]interface{}{
						"translations": []map[string]string{
							{"translatedText": "&lt;hello&gt;"},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			validateRequest: func(t *testing.T, r *http.Request) {
				// Verify endpoint
				assert.Equal(t, "/language/translate/v2", r.URL.Path)
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/language/translate/v2", func(w http.ResponseWriter, r *http.Request) {
				if tt.validateRequest != nil {
					tt.validateRequest(t, r)
				}
				tt.handler(w, r)
			})

			server := httptest.NewServer(mux)
			defer server.Close()

			httpClient := server.Client()
			cfg := Config{
				Provider:       "google",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Google: googleConfig{
					Mode:    "paid",
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				assert.Len(t, result, 1)
			}
		})
	}
}

func TestTranslateWithGooglePaid_EndpointAndAuth(t *testing.T) {
	var capturedKey string
	mux := http.NewServeMux()
	mux.HandleFunc("/language/translate/v2", func(w http.ResponseWriter, r *http.Request) {
		// Extract key from query string
		capturedKey = r.URL.Query().Get("key")
		// Verify endpoint path
		assert.Equal(t, "/language/translate/v2", r.URL.Path)
		response := map[string]interface{}{
			"data": map[string]interface{}{
				"translations": []map[string]string{
					{"translatedText": "translated text"},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	httpClient := server.Client()
	cfg := Config{
		Provider:       "google",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		Google: googleConfig{
			Mode:    "paid",
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
	require.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, "translated text", result[0])
	// Verify key query parameter contains the API key
	assert.Equal(t, "test-key", capturedKey)
}

func TestTranslateWithGoogleFree(t *testing.T) {
	t.Run("successful free translation", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			// Verify query parameters directly in handler
			assert.Equal(t, "gtx", r.URL.Query().Get("client"))
			assert.Equal(t, "ja", r.URL.Query().Get("sl"))
			assert.Equal(t, "en", r.URL.Query().Get("tl"))
			// Google free API returns nested array: [[[translated_text, null, "en", ...]]]
			response := []any{
				[]any{
					[]any{"translated text", nil, "en", nil, nil, nil, "gtx"},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "translated text", result[0])
	})

	t.Run("API returns error status", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("Internal Server Error"))
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "google free translation failed")
		// Raw provider response body is no longer embedded in the error (redaction);
		// only the status is conveyed.
		assert.NotContains(t, err.Error(), "Internal Server Error")
	})

	t.Run("multiple texts translated sequentially", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			response := []any{
				[]any{
					[]any{"translated", nil, "en", nil, nil, nil, "gtx"},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test1", "test2"})
		require.NoError(t, err)
		assert.Len(t, result, 2)
	})

	t.Run("source language auto when empty", func(t *testing.T) {
		var capturedSL string
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			capturedSL = r.URL.Query().Get("sl")
			response := []any{
				[]any{
					[]any{"translated", nil, "en", nil, nil, nil, "gtx"},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "", // Empty should become "auto"
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, "auto", capturedSL)
	})

	t.Run("malformed response - empty array", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			response := []any{}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "unexpected google free response shape")
	})

	t.Run("malformed response - nested array without segments", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			response := []any{
				[]any{},
			}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "google free translation returned empty text")
	})

	t.Run("malformed response - non-string segment", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) {
			response := []any{
				[]any{
					[]any{123, nil, "en"}, // Number instead of string
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		})

		server := httptest.NewServer(mux)
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider:       "google",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			Google: googleConfig{
				Mode:    "free",
				BaseURL: server.URL,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "google free translation returned empty text")
	})
}

// =============================================================================
// TranslateMovie full flow tests
// =============================================================================

func TestTranslateMovie_FullFlow(t *testing.T) {
	tests := []struct {
		name                string
		cfg                 Config
		movie               *models.Movie
		mockResponse        []string
		wantErr             bool
		wantTitle           string
		wantPrimarySet      bool
		wantTranslatedCount int
	}{
		{
			name: "happy_path_translates_and_updates_fields",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Title: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "テスト",
			},
			mockResponse:        []string{"Translated Title"},
			wantErr:             false,
			wantTitle:           "Translated Title",
			wantPrimarySet:      true,
			wantTranslatedCount: 1,
		},
		{
			name: "apply_to_primary_false_does_not_modify_movie",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: false,
				Fields: fieldsConfig{
					Title: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "テスト",
			},
			mockResponse:        []string{"Translated Title"},
			wantErr:             false,
			wantTitle:           "Translated Title",
			wantPrimarySet:      false,
			wantTranslatedCount: 1,
		},
		{
			name: "translates_multiple_fields",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Title:       true,
					Description: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title:       "テスト",
				Description: "説明",
			},
			mockResponse:        []string{"Translated Title", "Translated Description"},
			wantErr:             false,
			wantTitle:           "Translated Title",
			wantPrimarySet:      true,
			wantTranslatedCount: 2,
		},
		{
			name: "translates_actresses",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Actresses: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "Test",
				Actresses: []models.Actress{
					{JapaneseName: "田中香", FirstName: "Yui", LastName: "Tanaka"},
				},
			},
			mockResponse:        []string{"Yui Tanaka"},
			wantErr:             false,
			wantPrimarySet:      true,
			wantTranslatedCount: 1,
		},
		{
			name: "translates_genres",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Genres: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "Test",
				Genres: []models.Genre{
					{Name: "ジャンル 1"},
					{Name: "ジャンル 2"},
				},
			},
			mockResponse:        []string{"Genre 1", "Genre 2"},
			wantErr:             false,
			wantPrimarySet:      true,
			wantTranslatedCount: 2,
		},
		{
			name: "empty_fields_are_skipped",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Title: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "",
			},
			wantErr:        false,
			wantPrimarySet: false,
		},
		{
			name: "provider_error_returns_error",
			cfg: Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields: fieldsConfig{
					Title: true,
				},
				OpenAI: openAIConfig{
					APIKey: "key",
				},
			},
			movie: &models.Movie{
				Title: "テスト",
			},
			mockResponse:   nil,
			wantErr:        true,
			wantPrimarySet: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var server *httptest.Server

			if tt.mockResponse == nil {
				// Error case - return 500
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte("Internal Server Error"))
				}))
			} else {
				// Success case - return mock response
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					response := map[string]interface{}{
						"choices": []map[string]interface{}{
							{
								"message": map[string]string{
									"content": mustMarshal(t, tt.mockResponse),
								},
							},
						},
					}
					_ = json.NewEncoder(w).Encode(response)
				}))
			}
			defer server.Close()

			tt.cfg.OpenAI.BaseURL = server.URL
			httpClient := server.Client()
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)

			movieCopy := &models.Movie{}
			*movieCopy = *tt.movie
			if len(tt.movie.Actresses) > 0 {
				movieCopy.Actresses = make([]models.Actress, len(tt.movie.Actresses))
				copy(movieCopy.Actresses, tt.movie.Actresses)
			}
			if len(tt.movie.Genres) > 0 {
				movieCopy.Genres = make([]models.Genre, len(tt.movie.Genres))
				copy(movieCopy.Genres, tt.movie.Genres)
			}

			originalTitle := movieCopy.Title

			result, _, _, err := s.TranslateMovie(context.Background(), movieCopy, "")

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)

			if tt.wantTranslatedCount > 0 {
				require.NotNil(t, result)
			}

			if tt.wantTitle != "" {
				require.NotNil(t, result)
				require.NotNil(t, result.Movie)
				assert.Equal(t, tt.wantTitle, result.Movie.Title)
			}

			// Verify that the appropriate fields were translated based on config
			if tt.cfg.Fields.Title {
				if tt.wantPrimarySet {
					assert.NotEqual(t, originalTitle, movieCopy.Title)
				} else {
					assert.Equal(t, originalTitle, movieCopy.Title)
				}
			}

			// Verify actresses translation if configured
			if tt.cfg.Fields.Actresses && len(tt.movie.Actresses) > 0 {
				originalActressName := actressDisplayTitle(tt.movie.Actresses[0])
				assert.NotEqual(t, originalActressName, actressDisplayTitle(movieCopy.Actresses[0]))
			}

			// Verify genres translation if configured
			if tt.cfg.Fields.Genres && len(tt.movie.Genres) > 0 {
				for i := range tt.movie.Genres {
					assert.NotEqual(t, tt.movie.Genres[i].Name, movieCopy.Genres[i].Name)
				}
			}
		})
	}
}

func mustMarshal(t *testing.T, v interface{}) string {
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("failed to marshal %T: %v", v, err)
	}
	return string(data)
}

// =============================================================================
// Translation count mismatch tests
// =============================================================================

func TestTranslateMovie_TranslationCountMismatch(t *testing.T) {
	tests := []struct {
		name          string
		inputCount    int
		responseCount int
		wantErr       bool
		errContains   string
	}{
		{
			name:          "returns_error_when_fewer_translations_than_inputs",
			inputCount:    3,
			responseCount: 2,
			wantErr:       true,
			errContains:   "returned 2 items for 3 inputs",
		},
		{
			name:          "returns_error_when_more_translations_than_inputs",
			inputCount:    2,
			responseCount: 4,
			wantErr:       true,
			errContains:   "returned 4 items for 2 inputs",
		},
		{
			name:          "exact_match_succeeds",
			inputCount:    3,
			responseCount: 3,
			wantErr:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				translations := make([]string, tt.responseCount)
				for i := 0; i < tt.responseCount; i++ {
					translations[i] = fmt.Sprintf("Translation %d", i+1)
				}
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": mustMarshal(t, translations),
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()

			// Configure fields based on inputCount
			fields := fieldsConfig{}
			if tt.inputCount >= 1 {
				fields.Title = true
			}
			if tt.inputCount >= 2 {
				fields.Description = true
			}
			if tt.inputCount >= 3 {
				fields.Director = true
			}

			httpClient := server.Client()
			cfg := Config{
				Enabled:        true,
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				ApplyToPrimary: true,
				Fields:         fields,
				OpenAI: openAIConfig{
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			// Create movie with multiple fields to match inputCount
			movie := &models.Movie{
				Title:       "Test Title",
				Description: "Test Description",
			}
			if tt.inputCount >= 3 {
				movie.Director = "Test Director"
			}

			_, _, _, err := s.TranslateMovie(context.Background(), movie, "")

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestTranslateTexts_RetryOnLLMCountMismatch(t *testing.T) {
	t.Run("openai-compatible retries and succeeds after mismatch", func(t *testing.T) {
		requestCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			content := `["too-many","items"]`
			if requestCount == 2 {
				content = `["translated"]`
			}
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": content,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL: server.URL,
				Model:   "test-model",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, result)
		assert.Equal(t, 2, requestCount)
	})

	t.Run("openai-compatible stops after max retries", func(t *testing.T) {
		requestCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `["too-many","items"]`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL: server.URL,
				Model:   "test-model",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "translation provider returned 2 items for 1 inputs")
		assert.Equal(t, maxTranslationRetries, requestCount)
	})
}

// =============================================================================
// Malformed response tests
// =============================================================================

func TestTranslateWithOpenAI_MalformedResponses(t *testing.T) {
	tests := []struct {
		name        string
		handler     func(http.ResponseWriter, *http.Request)
		wantErr     bool
		errContains string
	}{
		{
			name: "returns_error_for_missing_choices_field",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"not_choices": []interface{}{},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr:     true,
			errContains: "openai response contained no choices",
		},
		{
			name: "returns_error_for_null_choices",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"choices": nil,
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr:     true,
			errContains: "openai response contained no choices",
		},
		{
			name: "returns_error_for_missing_message_field",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{"not_message": "data"},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr:     true,
			errContains: "failed to parse translated output payload",
		},
		{
			name: "returns_error_for_empty_content",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": "",
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			wantErr:     true,
			errContains: "failed to parse translated output payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(tt.handler))
			defer server.Close()

			httpClient := server.Client()
			cfg := Config{
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAI: openAIConfig{
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// =============================================================================
// HTTP error response tests
// =============================================================================

func TestTranslateWithOpenAI_HTTPErrorResponses(t *testing.T) {
	tests := []struct {
		name           string
		statusCode     int
		body           string
		wantErr        bool
		errContains    string
		bodyNotContain string
	}{
		{
			name:           "returns_error_for_401_unauthorized",
			statusCode:     http.StatusUnauthorized,
			body:           "Invalid API key",
			wantErr:        true,
			errContains:    "openai translation failed",
			bodyNotContain: "Invalid API key",
		},
		{
			name:           "returns_error_for_429_rate_limit",
			statusCode:     http.StatusTooManyRequests,
			body:           "Rate limit exceeded",
			wantErr:        true,
			errContains:    "openai translation failed",
			bodyNotContain: "Rate limit exceeded",
		},
		{
			name:           "returns_error_for_500_internal_server_error",
			statusCode:     http.StatusInternalServerError,
			body:           "Internal server error",
			wantErr:        true,
			errContains:    "openai translation failed",
			bodyNotContain: "Internal server error",
		},
		{
			name:           "returns_error_for_503_service_unavailable",
			statusCode:     http.StatusServiceUnavailable,
			body:           "Service temporarily unavailable",
			wantErr:        true,
			errContains:    "openai translation failed",
			bodyNotContain: "Service temporarily unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			httpClient := server.Client()
			cfg := Config{
				Provider:       "openai",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAI: openAIConfig{
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			require.Error(t, err)
			if tt.errContains != "" {
				assert.Contains(t, err.Error(), tt.errContains)
			}
			if tt.bodyNotContain != "" {
				assert.NotContains(t, err.Error(), tt.bodyNotContain,
					"HTTP-status errors must not embed the provider response body")
			}
		})
	}
}

// =============================================================================
// Context cancellation tests
// =============================================================================

func TestTranslateMovie_ContextCancellation(t *testing.T) {
	t.Run("cancels_during_request", func(t *testing.T) {
		started := make(chan struct{})
		done := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			// Wait for either context cancellation or done signal
			select {
			case <-r.Context().Done():
				// Client disconnected or context canceled
				return
			case <-done:
			}
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Enabled:        true,
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			ApplyToPrimary: true,
			Fields: fieldsConfig{
				Title: true,
			},
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		ctx, cancel := context.WithCancel(context.Background())

		// Start a goroutine to cancel after the request has started
		go func() {
			<-started
			cancel()
		}()

		movie := &models.Movie{Title: "テスト"}
		_, warning, code, err := s.TranslateMovie(ctx, movie, "")

		close(done) // Unblock the server handler
		require.Error(t, err)
		assert.Empty(t, warning, "user-initiated cancellation attaches no per-file warning")
		assert.Empty(t, string(code), "user-initiated cancellation suppresses the warning code")
	})

	t.Run("deadline_exceeded", func(t *testing.T) {
		started := make(chan struct{})
		done := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			// Wait for either context cancellation or done signal
			select {
			case <-r.Context().Done():
				// Client disconnected or context canceled
				return
			case <-done:
			}
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Enabled:        true,
			Provider:       "openai",
			TargetLanguage: "en",
			SourceLanguage: "ja",
			ApplyToPrimary: true,
			Fields: fieldsConfig{
				Title: true,
			},
			OpenAI: openAIConfig{
				BaseURL: server.URL,
				APIKey:  "test-key",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		movie := &models.Movie{Title: "テスト"}
		_, warning, code, err := s.TranslateMovie(ctx, movie, "")

		close(done) // Unblock the server handler
		require.Error(t, err)
		assert.Equal(t, TranslationWarningUnavailable, code)
		assert.Contains(t, warning, "translation timed out")
		assert.NotContains(t, warning, "deadline exceeded", "warning must not contain the Go sentinel")
	})
}

// =============================================================================
// DeepL specific error tests
// =============================================================================

func TestTranslateWithDeepL_ErrorResponses(t *testing.T) {
	tests := []struct {
		name        string
		statusCode  int
		body        string
		wantErr     bool
		errContains string
	}{
		{
			name:        "returns_error_for_403_forbidden",
			statusCode:  http.StatusForbidden,
			body:        "Invalid auth key",
			wantErr:     true,
			errContains: "deepl translation failed",
		},
		{
			name:        "returns_error_for_400_bad_request",
			statusCode:  http.StatusBadRequest,
			body:        "Invalid text parameter",
			wantErr:     true,
			errContains: "deepl translation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			httpClient := server.Client()
			cfg := Config{
				Provider:       "deepl",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				DeepL: deepLConfig{
					Mode:    "free",
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			require.Error(t, err)
			if tt.errContains != "" {
				assert.Contains(t, err.Error(), tt.errContains)
			}
		})
	}
}

// =============================================================================
// Google specific error tests
// =============================================================================

func TestTranslateWithGooglePaid_ErrorResponses(t *testing.T) {
	tests := []struct {
		name        string
		statusCode  int
		body        string
		wantErr     bool
		errContains string
	}{
		{
			name:        "returns_error_for_401_unauthorized",
			statusCode:  http.StatusUnauthorized,
			body:        `{"error":{"message":"Invalid API key"}}`,
			wantErr:     true,
			errContains: "google paid translation failed",
		},
		{
			name:        "returns_error_for_403_quota_exceeded",
			statusCode:  http.StatusForbidden,
			body:        `{"error":{"message":"Quota exceeded"}}`,
			wantErr:     true,
			errContains: "google paid translation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			httpClient := server.Client()
			cfg := Config{
				Provider:       "google",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Google: googleConfig{
					Mode:    "paid",
					BaseURL: server.URL,
					APIKey:  "test-key",
				},
			}
			s := New(cfg,
				NewOpenAIProvider(cfg, httpClient),
				NewOpenAICompatibleProvider(cfg, httpClient),
				NewDeepLProvider(cfg, httpClient),
				NewGoogleProvider(cfg, httpClient),
				NewAnthropicProvider(cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			require.Error(t, err)
			if tt.errContains != "" {
				assert.Contains(t, err.Error(), tt.errContains)
			}
		})
	}
}

// =============================================================================
// parseStringArrayPayload additional edge case tests
// =============================================================================

func TestParseStringArrayPayload_EdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:    "whitespace only",
			input:   "   ",
			wantErr: true,
		},
		{
			name:    "empty string",
			input:   "",
			wantErr: true,
		},
		{
			name:    "invalid json",
			input:   "not a json array",
			wantErr: true,
		},
		{
			name:    "json with markdown fences",
			input:   "```json[\"hello\",\"world\"]```",
			wantErr: false,
		},
		{
			name:    "json with newlines",
			input:   "```json\n[\"hello\",\"world\"]\n```",
			wantErr: false,
		},
		{
			name:    "text before array",
			input:   "Here is the translation: [\"hello\"]",
			wantErr: false,
		},
		{
			name:    "unicode characters",
			input:   `["こんにちは","世界"]`,
			wantErr: false,
		},
		{
			name:    "single element",
			input:   `["single"]`,
			wantErr: false,
		},
		{
			name:    "escaped quotes in strings",
			input:   `["hello \"world\"","test"]`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseStringArrayPayload(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.NotEmpty(t, got, "should extract some strings")
			}
		})
	}
}

// =============================================================================
// OpenAI-compatible provider tests
// =============================================================================

func TestTranslateWithOpenAICompatible(t *testing.T) {
	tests := []struct {
		name        string
		handler     func(http.ResponseWriter, *http.Request)
		cfg         Config
		wantErr     bool
		errContains string
	}{
		{
			name: "success with api key",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/chat/completions", r.URL.Path)
				assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": `["translated text"]`,
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					APIKey: "test-key",
					Model:  "llama3",
				},
			},
			wantErr: false,
		},
		{
			name: "success without api key",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "", r.Header.Get("Authorization"))
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": `["translated"]`,
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					Model: "llama3",
				},
			},
			wantErr: false,
		},
		{
			name: "missing model returns error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				// Should not be called
				t.Error("handler should not be called")
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					APIKey: "test-key",
				},
			},
			wantErr:     true,
			errContains: "openai-compatible model is required",
		},
		{
			name: "upstream error status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("Invalid key"))
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					APIKey: "test-key",
					Model:  "llama3",
				},
			},
			wantErr:     true,
			errContains: "openai-compatible translation failed",
		},
		{
			name: "malformed json response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("not valid json"))
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					APIKey: "test-key",
					Model:  "llama3",
				},
			},
			wantErr:     true,
			errContains: "failed to decode openai-compatible response",
		},
		{
			name: "empty choices in response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"choices": []map[string]interface{}{},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					APIKey: "test-key",
					Model:  "llama3",
				},
			},
			wantErr:     true,
			errContains: "openai-compatible response contained no choices",
		},
		{
			name: "uses default base url when empty",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": `["translated"]`,
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					Model: "llama3",
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wantErr && tt.errContains == "openai-compatible model is required" {
				httpClient := &http.Client{}
				s := New(tt.cfg,
					NewOpenAIProvider(tt.cfg, httpClient),
					NewOpenAICompatibleProvider(tt.cfg, httpClient),
					NewDeepLProvider(tt.cfg, httpClient),
					NewGoogleProvider(tt.cfg, httpClient),
					NewAnthropicProvider(tt.cfg, httpClient),
				)
				_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}

			server := httptest.NewServer(http.HandlerFunc(tt.handler))
			defer server.Close()

			tt.cfg.OpenAICompatible.BaseURL = server.URL
			httpClient := server.Client()
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)

			result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				assert.Len(t, result, 1)
			}
		})
	}
}

func TestTranslateWithOpenAICompatible_UsesCompactMarkerPromptAndResponse(t *testing.T) {
	var capturedBody map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `<<<JZ_0>>>
Karen
<<<JZ_1>>>
She says "It's forceful..." but looks happy while being teased.
`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	httpClient := server.Client()
	cfg := Config{
		Provider:       "openai-compatible",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		OpenAICompatible: openAICompatibleConfig{
			BaseURL: server.URL,
			Model:   "llama3",
		},
	}
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	result, err := s.translateTexts(context.Background(), "ja", "en", []string{"かれん", "強引って言いながら嬉しそう"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"Karen",
		`She says "It's forceful..." but looks happy while being teased.`,
	}, result)

	messages := capturedBody["messages"].([]interface{})
	require.Len(t, messages, 2)

	systemPrompt := messages[0].(map[string]interface{})["content"].(string)
	userPrompt := messages[1].(map[string]interface{})["content"].(string)

	assert.Contains(t, systemPrompt, "Do not use JSON")
	assert.Contains(t, userPrompt, "Translate this JSON array of strings:")
	assert.Contains(t, userPrompt, "<<<JZ_0>>>")
	assert.Contains(t, userPrompt, "<<<JZ_1>>>")
	assert.NotContains(t, userPrompt, "<<<JAVINIZER_INPUT_0>>>")
}

func TestTranslateWithOpenAICompatible_ThinkingControls(t *testing.T) {
	t.Run("vllm uses chat_template_kwargs", func(t *testing.T) {
		var capturedBody map[string]interface{}
		thinkingEnabled := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `<<<JZ_0>>>
translated
`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL:        server.URL,
				Model:          "test-model",
				EnableThinking: &thinkingEnabled,
				BackendType:    "vllm",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, result)

		assert.NotContains(t, capturedBody, "reasoning_effort")
		assert.NotContains(t, capturedBody, "enable_thinking")
		kwargs := capturedBody["chat_template_kwargs"].(map[string]interface{})
		assert.Equal(t, false, kwargs["enable_thinking"])
		assert.Equal(t, false, kwargs["thinking"])
	})

	t.Run("ollama uses reasoning_effort", func(t *testing.T) {
		var capturedBody map[string]interface{}
		thinkingEnabled := true

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `<<<JZ_0>>>
translated
`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL:        server.URL,
				Model:          "test-model",
				EnableThinking: &thinkingEnabled,
				BackendType:    "ollama",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, result)

		assert.Equal(t, "medium", capturedBody["reasoning_effort"])
		assert.NotContains(t, capturedBody, "chat_template_kwargs")
		assert.NotContains(t, capturedBody, "enable_thinking")
	})

	t.Run("llama.cpp uses enable_thinking field", func(t *testing.T) {
		var capturedBody map[string]interface{}
		thinkingEnabled := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))
			response := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"message": map[string]string{
							"content": `<<<JZ_0>>>
translated
`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(response)
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL:        server.URL,
				Model:          "test-model.gguf",
				EnableThinking: &thinkingEnabled,
				BackendType:    "llama.cpp",
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, result)

		assert.Equal(t, false, capturedBody["enable_thinking"])
		assert.NotContains(t, capturedBody, "chat_template_kwargs")
		assert.NotContains(t, capturedBody, "reasoning_effort")
	})

	t.Run("auto fallback tries another backend control", func(t *testing.T) {
		requestKinds := make([]string, 0, 2)
		thinkingEnabled := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]interface{}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))

			switch {
			case body["chat_template_kwargs"] != nil:
				requestKinds = append(requestKinds, "chat_template_kwargs")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"unknown field chat_template_kwargs"}`))
			case body["reasoning_effort"] != nil:
				requestKinds = append(requestKinds, "reasoning_effort")
				response := map[string]interface{}{
					"choices": []map[string]interface{}{
						{
							"message": map[string]string{
								"content": `<<<JZ_0>>>
translated
`,
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			default:
				t.Fatalf("unexpected request body: %#v", body)
			}
		}))
		defer server.Close()

		httpClient := server.Client()
		cfg := Config{
			Provider: "openai-compatible",
			OpenAICompatible: openAICompatibleConfig{
				BaseURL:        server.URL,
				Model:          "test-model",
				EnableThinking: &thinkingEnabled,
			},
		}
		s := New(cfg,
			NewOpenAIProvider(cfg, httpClient),
			NewOpenAICompatibleProvider(cfg, httpClient),
			NewDeepLProvider(cfg, httpClient),
			NewGoogleProvider(cfg, httpClient),
			NewAnthropicProvider(cfg, httpClient),
		)

		result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.NoError(t, err)
		assert.Equal(t, []string{"translated"}, result)
		assert.Equal(t, []string{"chat_template_kwargs", "reasoning_effort"}, requestKinds)
	})
}

// =============================================================================
// Anthropic provider tests
// =============================================================================

func TestTranslateWithAnthropic(t *testing.T) {
	tests := []struct {
		name        string
		handler     func(http.ResponseWriter, *http.Request)
		cfg         Config
		wantErr     bool
		errContains string
	}{
		{
			name: "success with valid response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/messages", r.URL.Path)
				assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
				assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
				response := map[string]interface{}{
					"content": []map[string]string{
						{"type": "text", "text": `["translated text"]`},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr: false,
		},
		{
			name: "missing api key returns error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				t.Error("handler should not be called")
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "",
				},
			},
			wantErr:     true,
			errContains: "anthropic api_key is required",
		},
		{
			name: "upstream error status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("Invalid API key"))
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr:     true,
			errContains: "anthropic translation failed",
		},
		{
			name: "malformed json response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("not valid json"))
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr:     true,
			errContains: "failed to decode anthropic response",
		},
		{
			name: "empty content blocks",
			handler: func(w http.ResponseWriter, r *http.Request) {
				response := map[string]interface{}{
					"content": []map[string]string{},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr:     true,
			errContains: "anthropic response contained no content blocks",
		},
		{
			name: "uses default model when not specified",
			handler: func(w http.ResponseWriter, r *http.Request) {
				var body map[string]interface{}
				_ = json.NewDecoder(r.Body).Decode(&body)
				assert.Equal(t, "claude-sonnet-4-20250514", body["model"])
				response := map[string]interface{}{
					"content": []map[string]string{
						{"type": "text", "text": `["translated"]`},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr: false,
		},
		{
			name: "uses custom model when specified",
			handler: func(w http.ResponseWriter, r *http.Request) {
				var body map[string]interface{}
				_ = json.NewDecoder(r.Body).Decode(&body)
				assert.Equal(t, "claude-3-5-sonnet-20241022", body["model"])
				response := map[string]interface{}{
					"content": []map[string]string{
						{"type": "text", "text": `["translated"]`},
					},
				}
				_ = json.NewEncoder(w).Encode(response)
			},
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
					Model:  "claude-3-5-sonnet-20241022",
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wantErr && tt.errContains == "anthropic api_key is required" {
				httpClient := &http.Client{}
				s := New(tt.cfg,
					NewOpenAIProvider(tt.cfg, httpClient),
					NewOpenAICompatibleProvider(tt.cfg, httpClient),
					NewDeepLProvider(tt.cfg, httpClient),
					NewGoogleProvider(tt.cfg, httpClient),
					NewAnthropicProvider(tt.cfg, httpClient),
				)
				_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}

			server := httptest.NewServer(http.HandlerFunc(tt.handler))
			defer server.Close()

			tt.cfg.Anthropic.BaseURL = server.URL
			httpClient := server.Client()
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)

			result, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				assert.Len(t, result, 1)
			}
		})
	}
}

// =============================================================================
// Dispatch tests for new providers
// =============================================================================

func TestTranslateTexts_Dispatch_NewProviders(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		cfg         Config
		wantErr     bool
		errContains string
	}{
		{
			name:     "openai-compatible provider dispatch",
			provider: "openai-compatible",
			cfg: Config{
				Provider:       "openai-compatible",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					Model: "llama3",
				},
			},
			wantErr: true, // Synthetic provider HTTP error
		},
		{
			name:     "anthropic provider dispatch",
			provider: "anthropic",
			cfg: Config{
				Provider:       "anthropic",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true, // Synthetic provider HTTP error
		},
		{
			name:     "uppercase openai-compatible provider",
			provider: "OPENAI-COMPATIBLE",
			cfg: Config{
				Provider:       "OPENAI-COMPATIBLE",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				OpenAICompatible: openAICompatibleConfig{
					Model: "llama3",
				},
			},
			wantErr: true,
		},
		{
			name:     "uppercase anthropic provider",
			provider: "ANTHROPIC",
			cfg: Config{
				Provider:       "ANTHROPIC",
				TargetLanguage: "en",
				SourceLanguage: "ja",
				Anthropic: anthropicConfig{
					APIKey: "test-key",
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpClient := newProviderDispatchClient(t, tt.provider)
			s := New(tt.cfg,
				NewOpenAIProvider(tt.cfg, httpClient),
				NewOpenAICompatibleProvider(tt.cfg, httpClient),
				NewDeepLProvider(tt.cfg, httpClient),
				NewGoogleProvider(tt.cfg, httpClient),
				NewAnthropicProvider(tt.cfg, httpClient),
			)

			_, err := s.translateTexts(context.Background(), "ja", "en", []string{"test"})

			if tt.wantErr {
				require.Error(t, err)
				if tt.errContains != "" {
					assert.Contains(t, err.Error(), tt.errContains)
				} else {
					var typed *translationError
					require.ErrorAs(t, err, &typed)
					assert.Equal(t, TranslationErrorHTTPStatus, typed.Kind)
					assert.Equal(t, http.StatusForbidden, typed.StatusCode)
					assert.Equal(t, strings.ToLower(tt.provider)+" translation failed with status 403", typed.Message)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// =============================================================================
// SettingsHash storage tests
// =============================================================================

func TestService_TranslateMovie_StoresHash(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `["Translated Title"]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	cfg := &Config{
		Enabled:        true,
		Provider:       "openai",
		SourceLanguage: "ja",
		TargetLanguage: "en",
		Fields: fieldsConfig{
			Title: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			Model:   "gpt-4",
			APIKey:  "test-key",
		},
	}

	movie := &models.Movie{
		ContentID:   "test001",
		Title:       "テストタイトル",
		Description: "テスト説明",
	}

	httpClient := server.Client()
	service := New(*cfg,
		NewOpenAIProvider(*cfg, httpClient),
		NewOpenAICompatibleProvider(*cfg, httpClient),
		NewDeepLProvider(*cfg, httpClient),
		NewGoogleProvider(*cfg, httpClient),
		NewAnthropicProvider(*cfg, httpClient),
	)
	translation, _, _, err := service.TranslateMovie(context.Background(), movie, "abc123def456")

	require.NoError(t, err)
	require.NotNil(t, translation)
	require.NotNil(t, translation.Movie)
	assert.Equal(t, "abc123def456", translation.Movie.SettingsHash, "hash should be stored in translation")
}

func TestClassifyTranslationWarning(t *testing.T) {
	deadlineCtx, deadlineCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer deadlineCancel()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name            string
		ctx             context.Context
		provider        string
		mode            string
		err             error
		wantCode        TranslationWarningCode
		wantContains    []string
		wantNotContains []string
	}{
		{
			name:         "HTTP 429 google free",
			provider:     "google",
			mode:         "free",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429, Message: "too many requests"},
			wantCode:     TranslationWarningRateLimited,
			wantContains: []string{"rate limited", "Google Translate (free)", "retry later", "paid mode"},
		},
		{
			name:         "HTTP 429 google paid",
			provider:     "google",
			mode:         "paid",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429},
			wantCode:     TranslationWarningRateLimited,
			wantContains: []string{"rate limited", "Google Translate (paid)"},
		},
		{
			name:         "HTTP 401",
			provider:     "deepl",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 401},
			wantCode:     TranslationWarningUnauthorized,
			wantContains: []string{"unauthorized", "check API key"},
		},
		{
			name:         "HTTP 403",
			provider:     "deepl",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 403},
			wantCode:     TranslationWarningForbidden,
			wantContains: []string{"access denied", "check API key"},
		},
		{
			name:         "HTTP 500",
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500},
			wantCode:     TranslationWarningServiceError,
			wantContains: []string{"external service error"},
		},
		{
			name:         "HTTP 502",
			provider:     "anthropic",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 502},
			wantCode:     TranslationWarningServiceError,
			wantContains: []string{"external service error"},
		},
		{
			name:         "HTTP 400",
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 400},
			wantCode:     TranslationWarningRequestError,
			wantContains: []string{"request error"},
		},
		{
			name:         "HTTP 422",
			provider:     "deepl",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 422},
			wantCode:     TranslationWarningRequestError,
			wantContains: []string{"request error"},
		},
		{
			name:            "parse error",
			provider:        "google",
			mode:            "free",
			err:             &translationError{Kind: TranslationErrorParse, Message: "bad json"},
			wantCode:        TranslationWarningUnavailable,
			wantContains:    []string{"unavailable"},
			wantNotContains: []string{"rate limited", "retry later"},
		},
		{
			name:         "typed count mismatch",
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorCountMismatch, Message: "3 vs 5"},
			wantCode:     TranslationWarningUnavailable,
			wantContains: []string{"unavailable"},
		},
		{
			name:         "provider error",
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorProvider, Message: "failed after 3 attempts"},
			wantCode:     TranslationWarningUnavailable,
			wantContains: []string{"unavailable"},
		},
		{
			name:         "untyped residual error",
			provider:     "google",
			err:          fmt.Errorf("translation provider returned %d items for %d inputs", 2, 3),
			wantCode:     TranslationWarningUnknown,
			wantContains: []string{"internal error"},
		},
		{
			name:         "wrapped translationError",
			provider:     "google",
			err:          fmt.Errorf("wrapper: %w", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}),
			wantCode:     TranslationWarningRateLimited,
			wantContains: []string{"rate limited"},
		},
		{
			name:         "HTTP status kind with status 0 falls through to typed mapping",
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 0},
			wantCode:     TranslationWarningUnavailable,
			wantContains: []string{"unavailable"},
		},
		{
			name:            "deadline exceeded after provider discards ctx cause",
			ctx:             deadlineCtx,
			provider:        "google",
			mode:            "free",
			err:             &translationError{Kind: TranslationErrorProvider, Message: "google free translation request failed"},
			wantCode:        TranslationWarningUnavailable,
			wantContains:    []string{"translation timed out"},
			wantNotContains: []string{"context deadline exceeded"},
		},
		{
			name:         "context canceled is suppressed",
			ctx:          canceledCtx,
			provider:     "google",
			err:          &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429},
			wantCode:     "",
			wantContains: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			code, message := classifyTranslationWarning(ctx, tt.provider, tt.mode, tt.err)
			assert.Equal(t, tt.wantCode, code)
			if tt.wantCode == "" {
				assert.Empty(t, message)
				return
			}
			assert.NotEmpty(t, message)
			for _, want := range tt.wantContains {
				assert.Contains(t, message, want)
			}
			for _, notWant := range tt.wantNotContains {
				assert.NotContains(t, message, notWant)
			}
		})
	}
}

func TestTranslateMovie_ReturnsWarningOnEmptyFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]interface{}{[]interface{}{[]interface{}{"translated text"}}})
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "google",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: true,
		Fields: fieldsConfig{
			Title: true,
		},
		Google: googleConfig{
			Mode:    "free",
			BaseURL: server.URL,
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)
	movie := &models.Movie{
		Title: "テストタイトル",
	}
	translation, warning, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, translation)
	require.NotNil(t, translation.Movie)
	assert.Empty(t, warning, "no warning when all translations succeed")
	assert.Equal(t, "translated text", movie.Title)
}

func TestTranslateMovie_ReturnsWarningOnProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte("rate limited"))
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "google",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		Fields: fieldsConfig{
			Title: true,
		},
		Google: googleConfig{
			Mode:    "free",
			BaseURL: server.URL,
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)
	movie := &models.Movie{Title: "テスト"}
	_, warning, code, err := s.TranslateMovie(context.Background(), movie, "")
	require.Error(t, err)
	assert.Equal(t, TranslationWarningRateLimited, code)
	assert.Contains(t, warning, "rate limited")
	assert.Contains(t, warning, "Google Translate (free)")
}

func TestTranslationError_Error(t *testing.T) {
	t.Run("with status code", func(t *testing.T) {
		e := &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429, Message: "too many requests"}
		assert.Equal(t, "too many requests (status 429)", e.Error())
	})
	t.Run("without status code", func(t *testing.T) {
		e := &translationError{Kind: TranslationErrorParse, Message: "bad json"}
		assert.Equal(t, "bad json", e.Error())
	})
	t.Run("nil message falls back to kind", func(t *testing.T) {
		e := &translationError{Kind: TranslationErrorCountMismatch}
		assert.Equal(t, "count_mismatch", e.Error())
	})
	t.Run("nil error", func(t *testing.T) {
		var e *translationError
		assert.Equal(t, "", e.Error())
	})
}

func TestTranslationError_Unwrap(t *testing.T) {
	t.Run("with cause", func(t *testing.T) {
		cause := fmt.Errorf("root cause")
		e := &translationError{Kind: TranslationErrorProvider, Cause: cause}
		assert.Equal(t, cause, e.Unwrap())
	})
	t.Run("nil error", func(t *testing.T) {
		var e *translationError
		assert.Nil(t, e.Unwrap())
	})
}

func TestTranslateMovie_EmptyTranslationWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]interface{}{[]interface{}{[]interface{}{""}}})
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "google",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: true,
		Fields: fieldsConfig{
			Title: true,
		},
		Google: googleConfig{
			Mode:    "free",
			BaseURL: server.URL,
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)
	movie := &models.Movie{Title: "テスト"}
	translation, warning, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, translation)
	require.NotNil(t, translation.Movie)
	assert.Contains(t, warning, "title: empty translation, kept original")
	assert.Equal(t, "テスト", movie.Title, "original text preserved on empty translation")
}

func TestTranslateMovie_CountMismatchWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"message": map[string]interface{}{"content": `["only_one"]`}},
			},
		})
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "openai",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		Fields: fieldsConfig{
			Title:       true,
			Description: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)
	movie := &models.Movie{Title: "テスト", Description: "説明"}
	_, warning, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.Error(t, err)
	assert.NotEmpty(t, warning, "count mismatch produces a sanitized warning")
}

// =============================================================================
// translationOutput genre/actress translation data tests
// =============================================================================

func TestTranslateMovie_GenreTranslationData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `["Action", "Drama"]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "openai",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: false,
		Fields: fieldsConfig{
			Genres: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	movie := &models.Movie{
		Genres: []models.Genre{
			{Name: "アクション"},
			{Name: "ドラマ"},
		},
	}

	output, _, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, output)

	// Verify genre translation data is captured regardless of ApplyToPrimary
	require.Len(t, output.GenreTranslations, 2)
	assert.Equal(t, 0, output.GenreTranslations[0].GenreIndex)
	assert.Equal(t, "en", output.GenreTranslations[0].Language)
	assert.Equal(t, "Action", output.GenreTranslations[0].Name)
	assert.Equal(t, "translation:openai", output.GenreTranslations[0].SourceName)
	assert.Equal(t, 1, output.GenreTranslations[1].GenreIndex)
	assert.Equal(t, "Drama", output.GenreTranslations[1].Name)

	// Verify primary fields NOT mutated (ApplyToPrimary=false)
	assert.Equal(t, "アクション", movie.Genres[0].Name)
	assert.Equal(t, "ドラマ", movie.Genres[1].Name)
}

func TestTranslateMovie_ActressTranslationData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `["Jane Smith"]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "openai",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: false,
		Fields: fieldsConfig{
			Actresses: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	movie := &models.Movie{
		Actresses: []models.Actress{
			{FirstName: "花子", LastName: "山田"},
		},
	}

	output, _, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, output)

	// Verify actress translation data is captured regardless of ApplyToPrimary
	require.Len(t, output.ActressTranslations, 1)
	assert.Equal(t, 0, output.ActressTranslations[0].ActressIndex)
	assert.Equal(t, "en", output.ActressTranslations[0].Language)
	assert.Equal(t, "Jane", output.ActressTranslations[0].FirstName)
	assert.Equal(t, "Smith", output.ActressTranslations[0].LastName)
	assert.Equal(t, "Jane Smith", output.ActressTranslations[0].DisplayName)
	assert.Equal(t, "translation:openai", output.ActressTranslations[0].SourceName)

	// Verify primary fields NOT mutated (ApplyToPrimary=false)
	assert.Equal(t, "花子", movie.Actresses[0].FirstName)
	assert.Equal(t, "山田", movie.Actresses[0].LastName)
}

func TestTranslateMovie_ActressTranslationData_JapaneseName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `["ヤマダハナコ"]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "openai",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: true,
		Fields: fieldsConfig{
			Actresses: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	// Actress with JapaneseName — translation should map to JapaneseName field
	movie := &models.Movie{
		Actresses: []models.Actress{
			{JapaneseName: "山田花子"},
		},
	}

	output, _, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, output)

	require.Len(t, output.ActressTranslations, 1)
	assert.Equal(t, "ヤマダハナコ", output.ActressTranslations[0].JapaneseName)
	assert.Empty(t, output.ActressTranslations[0].FirstName)
	assert.Empty(t, output.ActressTranslations[0].LastName)
	assert.Equal(t, "ヤマダハナコ", output.ActressTranslations[0].DisplayName)

	// Verify primary fields ARE mutated (ApplyToPrimary=true)
	assert.Equal(t, "ヤマダハナコ", movie.Actresses[0].JapaneseName)
}

func TestSplitActressName(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantFirst string
		wantLast  string
	}{
		{"empty", "", "", ""},
		{"single word", "Hanako", "Hanako", ""},
		{"two words", "Jane Smith", "Jane", "Smith"},
		{"multiple spaces", "Mary Jane Watson", "Mary", "Jane Watson"},
		{"whitespace only", "   ", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, last := models.SplitFullName(tt.input)
			assert.Equal(t, tt.wantFirst, first)
			assert.Equal(t, tt.wantLast, last)
		})
	}
}

func TestTranslateMovie_GenreAndActressTranslationData_ApplyToPrimary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"content": `["Action", "Jane Smith"]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	cfg := Config{
		Enabled:        true,
		Provider:       "openai",
		TargetLanguage: "en",
		SourceLanguage: "ja",
		ApplyToPrimary: true,
		Fields: fieldsConfig{
			Genres:    true,
			Actresses: true,
		},
		OpenAI: openAIConfig{
			BaseURL: server.URL,
			APIKey:  "test-key",
		},
	}

	httpClient := server.Client()
	s := New(cfg,
		NewOpenAIProvider(cfg, httpClient),
		NewOpenAICompatibleProvider(cfg, httpClient),
		NewDeepLProvider(cfg, httpClient),
		NewGoogleProvider(cfg, httpClient),
		NewAnthropicProvider(cfg, httpClient),
	)

	movie := &models.Movie{
		Genres: []models.Genre{
			{Name: "アクション"},
		},
		Actresses: []models.Actress{
			{FirstName: "花子", LastName: "山田"},
		},
	}

	output, _, _, err := s.TranslateMovie(context.Background(), movie, "")
	require.NoError(t, err)
	require.NotNil(t, output)

	// Translation data captured
	require.Len(t, output.GenreTranslations, 1)
	require.Len(t, output.ActressTranslations, 1)

	// Primary fields ARE mutated (ApplyToPrimary=true)
	assert.Equal(t, "Action", movie.Genres[0].Name)
	assert.Equal(t, "Jane Smith", movie.Actresses[0].FirstName)
	assert.Empty(t, movie.Actresses[0].LastName)
}

// =============================================================================
// HTTPClient interface mock injection test
// =============================================================================

// mockHTTPClient is a test double for httpclient.HTTPClient that records calls.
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

// TestProviderAcceptsHTTPClientInterface proves that provider constructors
// accept httpclient.HTTPClient instead of *http.Client, enabling mock injection.
func TestProviderAcceptsHTTPClientInterface(t *testing.T) {
	t.Run("OpenAIProvider accepts HTTPClient interface", func(t *testing.T) {
		mock := &mockHTTPClient{
			doFunc: func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("injected mock called")
			},
		}

		cfg := Config{
			OpenAI: openAIConfig{APIKey: "test-key"},
		}

		var client httpclient.HTTPClient = mock
		provider := NewOpenAIProvider(cfg, client)

		_, err := provider.Translate(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.True(t, mock.called, "mock HTTPClient should have been called")
		var te *translationError
		assert.True(t, errors.As(err, &te) && te.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})

	t.Run("DeepLProvider accepts HTTPClient interface", func(t *testing.T) {
		mock := &mockHTTPClient{
			doFunc: func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("injected mock called")
			},
		}

		cfg := Config{
			DeepL: deepLConfig{APIKey: "test-key"},
		}

		var client httpclient.HTTPClient = mock
		provider := NewDeepLProvider(cfg, client)

		_, err := provider.Translate(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.True(t, mock.called, "mock HTTPClient should have been called")
		// Raw transport error is wrapped as a typed translationError (Kind=provider);
		// the mock's message is kept in debug logs only, so assert the kind instead.
		var te *translationError
		assert.True(t, errors.As(err, &te) && te.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})

	t.Run("GoogleProvider accepts HTTPClient interface", func(t *testing.T) {
		mock := &mockHTTPClient{
			doFunc: func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("injected mock called")
			},
		}

		cfg := Config{
			Google: googleConfig{APIKey: "test-key", Mode: "paid"},
		}

		var client httpclient.HTTPClient = mock
		provider := NewGoogleProvider(cfg, client)

		_, err := provider.Translate(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.True(t, mock.called, "mock HTTPClient should have been called")
		var te2 *translationError
		assert.True(t, errors.As(err, &te2) && te2.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})

	t.Run("AnthropicProvider accepts HTTPClient interface", func(t *testing.T) {
		mock := &mockHTTPClient{
			doFunc: func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("injected mock called")
			},
		}

		cfg := Config{
			Anthropic: anthropicConfig{APIKey: "test-key"},
		}

		var client httpclient.HTTPClient = mock
		provider := NewAnthropicProvider(cfg, client)

		_, err := provider.Translate(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.True(t, mock.called, "mock HTTPClient should have been called")
		var te *translationError
		assert.True(t, errors.As(err, &te) && te.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})

	t.Run("OpenAICompatibleProvider accepts HTTPClient interface", func(t *testing.T) {
		mock := &mockHTTPClient{
			doFunc: func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("injected mock called")
			},
		}

		cfg := Config{
			OpenAICompatible: openAICompatibleConfig{Model: "test-model"},
		}

		var client httpclient.HTTPClient = mock
		provider := NewOpenAICompatibleProvider(cfg, client)

		_, err := provider.Translate(context.Background(), "ja", "en", []string{"test"})
		require.Error(t, err)
		assert.True(t, mock.called, "mock HTTPClient should have been called")
		var te *translationError
		assert.True(t, errors.As(err, &te) && te.Kind == TranslationErrorProvider,
			"expected provider translationError, got: %v", err)
	})
}
