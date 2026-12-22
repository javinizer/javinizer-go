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

// =============================================================================
// New tests
// =============================================================================

// =============================================================================
// TranslateMovie tests - early returns and validation
// =============================================================================

// =============================================================================
// TranslateMovie tests - ApplyToPrimary flag
// =============================================================================

// =============================================================================
// translateTexts tests - connection failure handling
// =============================================================================

// =============================================================================
// translateTexts tests - provider dispatch
// =============================================================================

// =============================================================================
// DeepL provider tests
// =============================================================================

// =============================================================================
// Google provider tests
// =============================================================================

// =============================================================================
// OpenAI provider tests
// =============================================================================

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

// =============================================================================
// Translation count mismatch tests
// =============================================================================

// =============================================================================
// Malformed response tests
// =============================================================================

// =============================================================================
// HTTP error response tests
// =============================================================================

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

// =============================================================================
// Google specific error tests
// =============================================================================

// =============================================================================
// parseStringArrayPayload additional edge case tests
// =============================================================================

// =============================================================================
// OpenAI-compatible provider tests
// =============================================================================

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

// =============================================================================
// SettingsHash storage tests
// =============================================================================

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

func TestOpenAICompatibleProvider_PreservesRawLLMOnParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not-json-response"}}]}`))
	}))
	defer srv.Close()

	cfg := ConfigFromApp(config.TranslationConfig{
		Provider: "openai-compatible",
		OpenAICompatible: config.OpenAICompatibleTranslationConfig{
			BaseURL: srv.URL,
			Model:   "test-model",
		},
	})
	p := NewOpenAICompatibleProvider(cfg, srv.Client())
	res, err := p.Translate(context.Background(), "ja", "en", []string{"テスト"})
	require.Error(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "not-json-response", res.RawLLM)
}

func TestAnthropicDecodeResponse_SkipsThinkingBlocksAndHandlesMissingText(t *testing.T) {
	adapter := &anthropicChatAdapter{apiKey: "test-key"}

	payload, err := json.Marshal(map[string]any{
		"content": []map[string]any{
			{"type": "thinking", "text": "internal reasoning"},
			{"type": "text", "text": `{"translations":["Hello"]}`},
		},
	})
	require.NoError(t, err)

	res, err := adapter.DecodeResponse("anthropic", payload, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"Hello"}, res.Texts)

	thinkingOnly, err := json.Marshal(map[string]any{
		"content": []map[string]any{
			{"type": "thinking", "text": "only thinking"},
		},
	})
	require.NoError(t, err)

	_, err = adapter.DecodeResponse("anthropic", thinkingOnly, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no text content blocks")
}

func TestTranslateWithGoogleFree_CancelsSiblingsOnFirstError(t *testing.T) {
	var totalRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := totalRequests.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[[["ok","orig"]]]`))
		}
	}))
	defer srv.Close()

	cfg := ConfigFromApp(config.TranslationConfig{
		Provider: "google",
		Google: config.GoogleTranslationConfig{
			Mode:    "free",
			BaseURL: srv.URL,
		},
	})
	texts := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	start := time.Now()
	_, err := translateWithGoogleFree(context.Background(), srv.Client(), cfg, "ja", "en", texts)
	elapsed := time.Since(start)
	require.Error(t, err)
	assert.Less(t, elapsed, 2*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = translateWithGoogleFree(ctx, srv.Client(), cfg, "ja", "en", []string{"a"})
	require.ErrorIs(t, err, context.Canceled)
}

func boolPtr(v bool) *bool {
	return &v
}

// initHygieneLogger points the package logger at a JSON file so tests can
// assert on the exact emitted log content, and restores the default logger.
func initHygieneLogger(t *testing.T) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "translation-hygiene.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger() })
	return logPath
}

// assertHygiene pins the translation-package invariant: neither the rendered
// error nor the captured logs contain request URLs, API keys, source text, or
// provider response transcripts.
func assertHygiene(t *testing.T, logPath string, renderedErr string, secrets ...string) {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	require.NoError(t, err)
	logs := string(raw)

	for _, surface := range []string{renderedErr, logs} {
		assert.NotContains(t, surface, "http://", "no request URLs on errors/logs")
		assert.NotContains(t, surface, "https://", "no request URLs on errors/logs")
		assert.NotContains(t, surface, "key=", "no API key query params on errors/logs")
		for _, secret := range secrets {
			assert.NotContains(t, surface, secret)
		}
	}
}

// TestLogHygiene_LLMBodyReadFailures pins truncated/undelivered response
// bodies on both LLM executor pipelines: they classify as unavailable (never
// the unknown fallback) and neither the typed error nor the logs carry the
// raw transport dump.
func TestLogHygiene_LLMBodyReadFailures(t *testing.T) {
	logPath := initHygieneLogger(t)
	const sourceText = "SECRET_BODYREAD_TEXT_5qz"

	t.Run("shared pipeline", func(t *testing.T) {
		cfg := Config{
			Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en",
			Fields: fieldsConfig{Title: true},
			OpenAI: openAIConfig{BaseURL: "http://provider.invalid/v1", APIKey: "k", Model: "m"},
		}
		s := New(cfg, NewOpenAIProvider(cfg, errBodyReadClient{}))
		_, _, code, err := s.TranslateMovie(context.Background(), &models.Movie{Title: sourceText}, "")
		require.Error(t, err)
		assert.Equal(t, TranslationWarningUnavailable, code,
			"shared-pipeline body read failures are typed provider errors -> unavailable")
		assertHygiene(t, logPath, err.Error(), sourceText, bodyReadFailureDump, "SECRET_KEY")
	})

	t.Run("legacy pipeline", func(t *testing.T) {
		cfg := Config{
			Enabled: true, Provider: "openai-compatible", SourceLanguage: "ja", TargetLanguage: "en",
			Fields: fieldsConfig{Title: true},
			OpenAICompatible: openAICompatibleConfig{
				BaseURL: "http://provider.invalid/v1",
				Model:   "m",
			},
		}
		s := New(cfg, NewOpenAICompatibleProvider(cfg, errBodyReadClient{}))
		_, _, code, err := s.TranslateMovie(context.Background(), &models.Movie{Title: sourceText}, "")
		require.Error(t, err)
		assert.Equal(t, TranslationWarningUnavailable, code,
			"legacy-pipeline body read failures are typed provider errors -> unavailable")
		assertHygiene(t, logPath, err.Error(), sourceText, bodyReadFailureDump, "SECRET_KEY")
	})
}

// --- Google Paid translation with httptest.NewServer ---

func TestGooglePaid_EmptyTexts(t *testing.T) {
	cfg := Config{
		Google: googleConfig{
			Mode:   models.GoogleModePaid,
			APIKey: "test-key",
		},
	}
	p := NewGoogleProvider(cfg, nil)
	result, err := p.Translate(context.Background(), "ja", "en", []string{})
	require.NoError(t, err)
	assert.Empty(t, result.Texts)
}

func TestGooglePaid_MissingAPIKey(t *testing.T) {
	cfg := Config{
		Google: googleConfig{
			Mode:   models.GoogleModePaid,
			APIKey: "",
		},
	}
	p := NewGoogleProvider(cfg, nil)
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_key is required")
}

// --- Google Free translation with httptest.NewServer ---

func TestGoogleFree_EmptyTexts(t *testing.T) {
	cfg := Config{
		Google: googleConfig{
			Mode: models.GoogleModeFree,
		},
	}
	p := NewGoogleProvider(cfg, nil)
	result, err := p.Translate(context.Background(), "ja", "en", []string{})
	require.NoError(t, err)
	assert.Empty(t, result.Texts)
}

// --- translateWithProvider retry logic ---

// --- mockProvider for testing ---

// --- TranslateMovie with actual provider and warning on empty ---

// --- TranslateMovie count mismatch ---

// --- Google Paid: context cancellation ---

func TestGooglePaid_ContextCancelled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate a slow response that outlasts the client timeout. Use a
		// FINITE sleep (not a bare select{}): a select{} handler would never
		// return, deadlocking httptest.Server.Close() (which waits for
		// in-flight handlers). The client cancels well before this sleep
		// finishes, so Close() only waits out the remainder.
		time.Sleep(500 * time.Millisecond)
	}))
	defer server.Close()

	cfg := Config{
		Google: googleConfig{
			Mode:    models.GoogleModePaid,
			APIKey:  "test-key",
			BaseURL: server.URL,
		},
	}
	p := NewGoogleProvider(cfg, server.Client())

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := p.Translate(ctx, "ja", "en", []string{"test"})
	require.Error(t, err)
}

// This adapter deliberately violates the provider result contract. It is wired
// through New, not a private service field or helper. The package-local test is
// necessary because TranslatorProvider's result type is not exported.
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

var _ TranslatorProvider = (*missingResultContractProvider)(nil)

// This is malformed-provider containment, not a claim that the default HTTP
// providers return (nil,nil). Failure must not become a panic, successful empty
// translation, retry storm, or partial replacement of the caller's metadata.
func TestTranslateMovieContainsMissingProviderResultWithoutMutatingMovie(t *testing.T) {
	for _, applyToPrimary := range []bool{false, true} {
		name := "translation record only"
		if applyToPrimary {
			name = "apply to primary"
		}
		t.Run(name, func(t *testing.T) {
			provider := &missingResultContractProvider{}
			cfg := Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: applyToPrimary}
			cfg.Fields.Title, cfg.Fields.Description = true, true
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
			require.NotContains(t, warning, movie.Title)
			require.NotContains(t, warning, movie.Description)
			status, hasStatus := WarningStatusCode(t.Context(), err)
			require.Zero(t, status)
			require.False(t, hasStatus)
			require.Equal(t, before, movie)
			require.Equal(t, 1, provider.calls, "an unusable provider result is not a transient HTTP/LLM parse retry")
			require.Equal(t, "ja", provider.source)
			require.Equal(t, "en", provider.target)
			require.Equal(t, []string{before.Title, before.Description}, provider.texts)

			// A later well-formed result must still work on the same service; the
			// failed request must not poison its plan or consume the original text.
			provider.result = &translationResult{Texts: []string{"Translated title", "Translated description"}}
			output, warning, code, err = service.TranslateMovie(t.Context(), movie, "current-settings")
			require.NoError(t, err)
			require.NotNil(t, output)
			require.NotNil(t, output.Movie)
			require.Empty(t, warning)
			require.Empty(t, code)
			require.Equal(t, 2, provider.calls)
			require.Equal(t, []string{before.Title, before.Description}, provider.texts)
			require.Equal(t, "Translated title", output.Movie.Title)
			require.Equal(t, "Translated description", output.Movie.Description)
			require.Equal(t, "en", output.Movie.Language)
			require.Equal(t, "translation:openai", output.Movie.SourceName)
			require.Equal(t, "current-settings", output.Movie.SettingsHash)
			if applyToPrimary {
				before.Title, before.Description = "Translated title", "Translated description"
			}
			require.Equal(t, before, movie)
		})
	}
}

func failurePathProviders(base string, client *http.Client) map[string]TranslatorProvider {
	return map[string]TranslatorProvider{
		"google paid": NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "fixture-key", BaseURL: base}}, client),
		"google free": NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModeFree, BaseURL: base}}, client),
		"deepl":       NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "fixture-key", BaseURL: base}}, client),
		"openai":      NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "fixture-key", BaseURL: base, Model: "fixture-model"}}, client),
		"anthropic":   NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "fixture-key", BaseURL: base, Model: "fixture-model"}}, client),
	}
}

type failurePathTransport func(*http.Request) (*http.Response, error)

func (f failurePathTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProvidersRejectInvalidBaseBeforeTransport(t *testing.T) {
	var calls atomic.Int32
	client := &http.Client{Transport: failurePathTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, fmt.Errorf("unexpected transport")
	})}
	for name, provider := range failurePathProviders("://invalid", client) {
		t.Run(name, func(t *testing.T) {
			result, err := provider.Translate(context.Background(), "ja", "en", []string{"text"})
			require.Error(t, err)
			require.Nil(t, result)
		})
	}
	require.Zero(t, calls.Load())
}

func compatiblePreflightConfig(baseURL string) Config {
	return Config{OpenAICompatible: openAICompatibleConfig{
		BaseURL: baseURL, APIKey: "fixture-api-key", Model: "fixture-model", BackendType: "other",
	}}
}

type compatiblePreflightBody struct {
	io.Reader
	closes int
}

func (b *compatiblePreflightBody) Close() error {
	b.closes++
	return nil
}

func compatiblePreflightSuccessClient(t *testing.T) (*mockHTTPClient, *int, *compatiblePreflightBody) {
	t.Helper()
	calls := 0
	body := &compatiblePreflightBody{Reader: strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated fixture"}}]}`)}
	client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, 1, calls, "ordinary translation must issue only one request")
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "https://compatible.example/v1/chat/completions", req.URL.String())
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		require.Equal(t, "Bearer fixture-api-key", req.Header.Get("Authorization"))
		var request openAIChatRequest
		require.NoError(t, json.NewDecoder(req.Body).Decode(&request))
		require.Equal(t, "fixture-model", request.Model)
		require.NotNil(t, request.Temperature)
		require.Zero(t, *request.Temperature)
		require.Len(t, request.Messages, 2)
		require.Equal(t, "system", request.Messages[0].Role)
		require.NotEmpty(t, request.Messages[0].Content)
		require.Equal(t, "user", request.Messages[1].Role)
		require.Contains(t, request.Messages[1].Content, "source text fixture")
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}}
	return client, &calls, body
}

func TestOpenAICompatiblePreflightEmptyWork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
	}{
		{name: "nil"}, {name: "empty", texts: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := compatiblePreflightConfig("https://compatible.example/v1")
			originalConfig := cfg
			client, calls, body := compatiblePreflightSuccessClient(t)
			provider := NewOpenAICompatibleProvider(cfg, client)
			assertEmpty := func() {
				t.Helper()
				result, err := provider.Translate(context.Background(), "ja", "en", tc.texts)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Empty(t, result.Texts)
				require.Empty(t, result.RawLLM)
				require.Empty(t, tc.texts)
			}
			assertEmpty()
			require.Zero(t, *calls)
			require.Zero(t, body.closes)
			texts := []string{"source text fixture"}
			result, err := provider.Translate(context.Background(), "ja", "en", texts)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, []string{"translated fixture"}, result.Texts)
			require.Equal(t, []string{"source text fixture"}, texts)
			require.Equal(t, 1, body.closes)
			assertEmpty()
			require.Equal(t, 1, *calls)
			require.Equal(t, originalConfig, cfg)
		})
	}
}

func TestOpenAITemperatureRequests(t *testing.T) {
	reasoningModels := []string{
		"gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5.5",
		"gpt-5.6", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
		"gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-6.1-sol",
		"o1", "o1-mini", "o1-preview", "o3", "o3-mini", "o4-mini",
	}
	legacyModels := []string{"gpt-5.1", "gpt-5.2", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "", "gpt-4o-mini", "gpt-4.1", "gpt-3.5-turbo", "custom-model",
		"gpt-50", "gpt-5-custom", "gpt-5-chat-latest", "gpt-6-custom", "gpt-6.2-sol",
		"gpt-5-2026-02-30", "gpt-5-2026-1-01", "gpt-5-2026-01-01-extra", "o10", "o3-custom"}
	type testCase struct {
		model      string
		omit       bool
		compatible bool
	}
	var cases []testCase
	// Synthetic valid date suffixes test snapshot matching for every alias.
	for _, model := range reasoningModels {
		cases = append(cases, testCase{model, true, false}, testCase{model + "-2026-01-01", true, false}, testCase{model, false, true})
	}
	for _, model := range legacyModels {
		cases = append(cases, testCase{model, false, false}, testCase{model + "-2026-01-01", false, false})
	}
	cases = append(cases, testCase{"  gpt-5.6-luna  ", true, false}, testCase{"gpt-5-2025-08-07", true, false}, testCase{"gpt-5.1-2025-11-13", false, false})
	for _, tt := range cases {
		name := tt.model
		if tt.compatible {
			name += "/compatible"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "/v1/chat/completions", req.URL.Path)
				require.Equal(t, "application/json", req.Header.Get("Content-Type"))
				require.Equal(t, "Bearer synthetic-key", req.Header.Get("Authorization"))
				var body map[string]json.RawMessage
				require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
				model := strings.TrimSpace(tt.model)
				if model == "" {
					model = "gpt-4o-mini"
				}
				require.JSONEq(t, `"`+model+`"`, string(body["model"]))
				temperature, present := body["temperature"]
				require.Equal(t, !tt.omit, present, "temperature presence for %s: %s", model, temperature)
				if present {
					require.Equal(t, "0", string(temperature))
				}
				require.NotContains(t, body, "reasoning_effort")
				var messages []openAIChatMessage
				require.NoError(t, json.Unmarshal(body["messages"], &messages))
				require.Len(t, messages, 2)
				require.Equal(t, "system", messages[0].Role)
				require.Contains(t, messages[1].Content, "source")
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated"}}]}`))}, nil
			}}
			cfg := Config{OpenAI: openAIConfig{APIKey: "synthetic-key", Model: tt.model}, OpenAICompatible: openAICompatibleConfig{BaseURL: "https://compatible.example/v1", APIKey: "synthetic-key", Model: tt.model, BackendType: "other"}}
			var result *translationResult
			var err error
			if tt.compatible {
				result, err = NewOpenAICompatibleProvider(cfg, client).Translate(context.Background(), "ja", "en", []string{"source"})
			} else {
				result, err = NewOpenAIProvider(cfg, client).Translate(context.Background(), "ja", "en", []string{"source"})
			}
			require.NoError(t, err)
			require.Equal(t, []string{"translated"}, result.Texts)
			require.Equal(t, 1, calls)
		})
	}
}

func TestGooglePaidRequestWireContract(t *testing.T) {
	for _, source := range []string{"", "auto", "ja"} {
		t.Run(source, func(t *testing.T) {
			calls := 0
			client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "https://provider.invalid/language/translate/v2?key=synthetic%2B%26key", req.URL.String())
				require.Equal(t, "application/json", req.Header.Get("Content-Type"))
				raw, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				want := `{"q":["first\n\"\\日本語","\u003c\u0026\u003e\u2029"],"target":"en","format":"text"}`
				if source == "ja" {
					want = `{"q":["first\n\"\\日本語","\u003c\u0026\u003e\u2029"],"target":"en","source":"ja","format":"text"}`
				}
				require.Equal(t, want, string(raw))
				require.Equal(t, int64(len(raw)), req.ContentLength)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"translations":[{"translatedText":"first &amp;"},{"translatedText":"second"}]}}`))}, nil
			}}
			cfg := Config{Google: googleConfig{APIKey: " synthetic+&key ", BaseURL: " https://provider.invalid/ "}}
			texts := []string{"first\n\"\\日本語", "<&>\u2029"}
			before := append([]string(nil), texts...)
			result, err := translateWithGooglePaid(t.Context(), client, cfg, source, "en", texts)
			require.NoError(t, err)
			require.Equal(t, []string{"first &", "second"}, result.Texts)
			require.Equal(t, 1, calls)
			require.Equal(t, before, texts)
		})
	}
}

func TestGooglePaidRequestErrorsRemainRedacted(t *testing.T) {
	cfg := Config{Google: googleConfig{APIKey: "synthetic-secret", BaseURL: "http://["}}
	client := &mockHTTPClient{doFunc: func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached transport")
		return nil, nil
	}}
	result, err := translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.Nil(t, result)
	require.EqualError(t, err, "google paid translation request construction failed")
	require.NotContains(t, err.Error(), cfg.Google.APIKey)
	cfg.Google.BaseURL = "https://provider.invalid"
	client.doFunc = func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(req.URL.String() + " private text")
	}
	result, err = translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.Nil(t, result)
	require.EqualError(t, err, "google paid translation request failed")
	require.NotContains(t, err.Error(), cfg.Google.APIKey)
	require.NotContains(t, err.Error(), "private text")
}

func TestGooglePaidRequestPrimitiveEncodingContract(t *testing.T) {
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

// This package-local adapter uses the ordinary provider interface and no HTTP
// client. Its retryable parse failure represents a provider response, not a
// cancellation synthesized by the provider itself.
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
	return &translationResult{RawLLM: "incomplete provider response"}, &translationError{
		Kind: TranslationErrorParse, Message: "provider response lacks output markers",
	}
}

var _ TranslatorProvider = (*retryCancellationContractProvider)(nil)

func TestTranslateMovieCancellationDuringRetryBackoffPreservesAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &retryCancellationContractProvider{}
		cfg := Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true}
		cfg.Fields.Title, cfg.Fields.Description = true, true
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
		// Bound cleanup even if a regression prevents cancellation from joining.
		// This timeout is virtual inside the bubble, never a wall-clock sleep.
		join := func() bool {
			select {
			case <-done:
				return true
			case <-time.After(time.Second):
				t.Error("translation did not join after cancellation")
				return false
			}
		}
		defer func() { cancel(); join() }()
		started := time.Now()
		go func() {
			defer close(done)
			output, warning, code, err = service.TranslateMovie(ctx, movie, "new-settings")
		}()
		// Wait for durable blocking, not elapsed wall time. The provider cannot
		// block; the service's retry timer is the only outstanding operation.
		// synctest also fixes New's time-based jitter seed without private writes.
		synctest.Wait()
		require.Equal(t, started, time.Now(), "no backoff timer should have elapsed")
		require.Equal(t, [][]string{{before.Title, before.Description}}, provider.inputs)
		select {
		case <-done:
			t.Fatal("translation returned instead of waiting for retry backoff")
		default:
		}
		cancel()
		synctest.Wait()
		require.True(t, join())
		require.Equal(t, started, time.Now(), "cancellation must join before any virtual timeout or retry")
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, output)
		require.Empty(t, warning, "user cancellation must not attach a provider warning")
		require.Empty(t, code)
		require.Equal(t, before, movie)
		require.Len(t, provider.inputs, 1, "cancellation must prevent the second provider call")

		provider.success = true
		output, warning, code, err = service.TranslateMovie(t.Context(), movie, "recovered-settings")
		require.NoError(t, err)
		require.Empty(t, warning)
		require.Empty(t, code)
		require.NotNil(t, output)
		require.NotNil(t, output.Movie)
		require.Equal(t, [][]string{{before.Title, before.Description}, {before.Title, before.Description}}, provider.inputs)
		require.Equal(t, "Recovered title", output.Movie.Title)
		require.Equal(t, "Recovered description", output.Movie.Description)
		require.Equal(t, "recovered-settings", output.Movie.SettingsHash)
		before.Title, before.Description = "Recovered title", "Recovered description"
		require.Equal(t, before, movie, "retry must alter only the selected primary fields")
	})
}

func TestCompactParserRequiresInitialMarkerAndRetainsOrderOnRetry(t *testing.T) {
	// Direct helper validation is intentional: the higher-level parser only
	// selects compact mode after finding marker zero. Do not claim that caller
	// exercises this missing-initial-marker branch.
	for _, payload := range []string{"", "plain provider prose", "<<<JZ_1>>>later item"} {
		got, err := parseCompactTranslationPayload(payload, 2)
		require.EqualError(t, err, "failed to parse compact translation payload: missing output marker 0")
		require.Nil(t, got, "never publish a partial translation from a malformed response")
	}
	got, err := parseCompactTranslationPayload("<<<JZ_0>>> 日本語 🌸 \n<<<JZ_1>>> deuxième élément ", 2)
	require.NoError(t, err)
	require.Equal(t, []string{"日本語 🌸", "deuxième élément"}, got)
}

func TestTranslateMovie_WithAllFields(t *testing.T) {
	svc := New(Config{
		Enabled:        true,
		Provider:       "deepl",
		SourceLanguage: "ja",
		TargetLanguage: "en",
		ApplyToPrimary: true,
		Fields: fieldsConfig{
			Title: true, OriginalTitle: true, Description: true,
			Director: true, Maker: true, Label: true, Series: true,
			Genres: true, Actresses: true,
		},
	}, &coverageMockProvider{name: "deepl", result: &translationResult{Texts: []string{
		"translated title", "translated orig", "translated desc",
		"translated dir", "translated maker", "translated label", "translated series",
		"genre1", "actress1",
	}}})

	movie := &models.Movie{
		Title: "タイトル", OriginalTitle: "オリジナル", Description: "説明",
		Director: "監督", Maker: "メーカー", Label: "レーベル", Series: "シリーズ",
		Genres:    []models.Genre{{Name: "ジャンル1"}},
		Actresses: []models.Actress{{JapaneseName: "女優1"}},
	}

	out, _, _, err := svc.TranslateMovie(context.Background(), movie, "hash123")
	require.NoError(t, err)
	require.NotNil(t, out)
	assert.Equal(t, "translated title", movie.Title)
	assert.Equal(t, "genre1", movie.Genres[0].Name)
}

func TestLooksLikeOllamaBaseURL_InvalidURL(t *testing.T) {
	assert.False(t, looksLikeOllamaBaseURL("://not-a-url"))
}

func TestExtractContentString_Empty(t *testing.T) {
	assert.Equal(t, "", extractContentString(nil))
	assert.Equal(t, "", extractContentString(json.RawMessage{}))
}

func TestExtractContentString_NonString(t *testing.T) {
	raw := json.RawMessage("{\"thinking\":\"...\",\"content\":\"text\"}")
	assert.Equal(t, "{\"thinking\":\"...\",\"content\":\"text\"}", extractContentString(raw))
}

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

func TestTranslateMovie_UnsupportedProvider(t *testing.T) {
	svc := New(Config{Enabled: true, Provider: "nonexistent", TargetLanguage: "en", Fields: fieldsConfig{Title: true}})
	_, _, _, err := svc.TranslateMovie(context.Background(), &models.Movie{Title: "hello"}, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported")
}

func TestBuildOpenAICompatibleThinkingStrategies_LlamaCppAutoDetect(t *testing.T) {
	strategies := buildOpenAICompatibleThinkingStrategies("http://llama-host:8080", "model", openAICompatibleConfig{})
	assert.NotEmpty(t, strategies)
	assert.Equal(t, openAICompatibleThinkingStrategyEnableThinking, strategies[0])
}

func TestParseLLMTranslationPayload_CompactMissingMarker(t *testing.T) {
	payload := "<<<JZ_0>>>\nhello"
	_, err := parseLLMTranslationPayload(payload, 2)
	assert.Error(t, err)
}

func TestOpenAICompatibleProvider_Translate_MissingModel(t *testing.T) {
	p := NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "http://localhost"}}, http.DefaultClient)
	_, err := p.Translate(context.Background(), "en", "ja", []string{"hello"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "model is required")
}

// --- service.go uncovered ---

func TestService_NilReceiver_Uncovered(t *testing.T) {
	var s *Service
	_, _, _, err := s.TranslateMovie(context.Background(), &models.Movie{}, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil Service")
}

func TestService_TranslateMovie_NoTargetLanguage_Uncovered(t *testing.T) {
	s := New(Config{Enabled: true, TargetLanguage: ""})
	_, _, _, err := s.TranslateMovie(context.Background(), &models.Movie{Title: "test"}, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "target language")
}

func TestWarningStatusCode_Uncovered(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		_, ok := WarningStatusCode(context.Background(), nil)
		assert.False(t, ok)
	})

	t.Run("typed HTTP status", func(t *testing.T) {
		status, ok := WarningStatusCode(context.Background(), &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429})
		assert.True(t, ok)
		assert.Equal(t, 429, status)
	})

	t.Run("typed non-HTTP error", func(t *testing.T) {
		_, ok := WarningStatusCode(context.Background(), &translationError{Kind: TranslationErrorProvider, Message: "failed"})
		assert.False(t, ok)
	})

	t.Run("untyped error", func(t *testing.T) {
		_, ok := WarningStatusCode(context.Background(), errors.New("generic"))
		assert.False(t, ok)
	})

	t.Run("done context never yields a status", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, ok := WarningStatusCode(ctx, &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429})
		assert.False(t, ok)
	})
}

func TestIsRetryableError_Uncovered(t *testing.T) {
	t.Run("nil error with raw LLM", func(t *testing.T) {
		assert.True(t, isRetryableError(nil, &translationResult{RawLLM: "some output", Texts: []string{}}))
	})

	t.Run("nil error without raw LLM", func(t *testing.T) {
		assert.False(t, isRetryableError(nil, &translationResult{Texts: []string{"ok"}}))
	})

	t.Run("count mismatch with raw LLM", func(t *testing.T) {
		err := &translationError{Kind: TranslationErrorCountMismatch}
		assert.True(t, isRetryableError(err, &translationResult{RawLLM: "output"}))
	})

	t.Run("parse error with raw LLM", func(t *testing.T) {
		err := &translationError{Kind: TranslationErrorParse}
		assert.True(t, isRetryableError(err, &translationResult{RawLLM: "output"}))
	})

	t.Run("HTTP error is not retryable", func(t *testing.T) {
		err := &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500}
		assert.False(t, isRetryableError(err, nil))
	})

	t.Run("generic error is not retryable", func(t *testing.T) {
		assert.False(t, isRetryableError(errors.New("generic"), nil))
	})
}

// --- provider_deepl.go uncovered ---

func TestDeepLProvider_NilReceiver_Uncovered(t *testing.T) {
	var p *DeepLProvider
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil receiver")
}

func TestDeepLProvider_MissingAPIKey_Uncovered(t *testing.T) {
	p := NewDeepLProvider(Config{}, nil)
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "api_key is required")
}

func TestDeepLProvider_EmptyTexts_Uncovered(t *testing.T) {
	p := NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "test-key"}}, nil)
	result, err := p.Translate(context.Background(), "ja", "en", []string{})
	require.NoError(t, err)
	assert.Empty(t, result.Texts)
}

// --- provider_google.go uncovered ---

func TestGoogleProvider_NilReceiver_Uncovered(t *testing.T) {
	var p *GoogleProvider
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil receiver")
}

// --- provider_anthropic.go uncovered ---

func TestAnthropicProvider_NilReceiver_Uncovered(t *testing.T) {
	var p *AnthropicProvider
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil receiver")
}

func TestAnthropicProvider_EmptyTexts_Uncovered(t *testing.T) {
	p := NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "test-key"}}, nil)
	result, err := p.Translate(context.Background(), "ja", "en", []string{})
	require.NoError(t, err)
	assert.Empty(t, result.Texts)
}

// --- provider_openai.go uncovered ---

func TestOpenAIProvider_NilReceiver_Uncovered(t *testing.T) {
	var p *OpenAIProvider
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil receiver")
}

func TestOpenAIProvider_MissingAPIKey_Uncovered(t *testing.T) {
	p := NewOpenAIProvider(Config{}, nil)
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "api_key is required")
}

func TestOpenAIProvider_EmptyTexts_Uncovered(t *testing.T) {
	p := NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "key"}}, nil)
	result, err := p.Translate(context.Background(), "ja", "en", []string{})
	require.NoError(t, err)
	assert.Empty(t, result.Texts)
}

func TestOpenAICompatibleProvider_NilReceiver_Uncovered(t *testing.T) {
	var p *OpenAICompatibleProvider
	_, err := p.Translate(context.Background(), "ja", "en", []string{"test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil receiver")
}

// --- parse.go uncovered ---

// --- errors.go uncovered ---

func TestParseGoogleFreeResponse_TypedParseErrors(t *testing.T) {
	tests := []struct {
		name    string
		payload string
	}{
		{"invalid json", "not json"},
		{"non-array root", `{"a":1}`},
		{"empty array root", `[]`},
		{"root[0] not an array", `[1]`},
		{"no string parts", `[[[1]]]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseGoogleFreeResponse([]byte(tt.payload))
			require.Error(t, err)
			var te *translationError
			require.True(t, errors.As(err, &te), "expected typed translationError, got %T", err)
			assert.Equal(t, TranslationErrorParse, te.Kind,
				"decode failures classify as parse errors -> unavailable (not unknown)")
		})
	}
}

func TestProviderDecodeFailures_TypedParseErrors(t *testing.T) {
	garbageServer := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("not valid json"))
		}))
	}

	t.Run("google paid decode", func(t *testing.T) {
		server := garbageServer()
		defer server.Close()
		cfg := Config{Google: googleConfig{Mode: "paid", BaseURL: server.URL, APIKey: "k"}}
		p := NewGoogleProvider(cfg, server.Client())
		_, err := p.Translate(context.Background(), "ja", "en", []string{"x"})
		require.Error(t, err)
		var te *translationError
		require.True(t, errors.As(err, &te))
		assert.Equal(t, TranslationErrorParse, te.Kind)
	})

	t.Run("deepl decode", func(t *testing.T) {
		server := garbageServer()
		defer server.Close()
		cfg := Config{DeepL: deepLConfig{BaseURL: server.URL, APIKey: "k"}}
		p := NewDeepLProvider(cfg, server.Client())
		_, err := p.Translate(context.Background(), "ja", "en", []string{"x"})
		require.Error(t, err)
		var te *translationError
		require.True(t, errors.As(err, &te))
		assert.Equal(t, TranslationErrorParse, te.Kind)
	})

	t.Run("openai decode", func(t *testing.T) {
		server := garbageServer()
		defer server.Close()
		cfg := Config{OpenAI: openAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"}}
		p := NewOpenAIProvider(cfg, server.Client())
		_, err := p.Translate(context.Background(), "ja", "en", []string{"x"})
		require.Error(t, err)
		var te *translationError
		require.True(t, errors.As(err, &te))
		assert.Equal(t, TranslationErrorParse, te.Kind)
	})

	t.Run("anthropic decode", func(t *testing.T) {
		server := garbageServer()
		defer server.Close()
		cfg := Config{Anthropic: anthropicConfig{BaseURL: server.URL, APIKey: "k", Model: "m"}}
		p := NewAnthropicProvider(cfg, server.Client())
		_, err := p.Translate(context.Background(), "ja", "en", []string{"x"})
		require.Error(t, err)
		var te *translationError
		require.True(t, errors.As(err, &te))
		assert.Equal(t, TranslationErrorParse, te.Kind)
	})

	t.Run("openai no choices", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"choices":[]}`))
		}))
		defer server.Close()
		cfg := Config{OpenAI: openAIConfig{BaseURL: server.URL, APIKey: "k", Model: "m"}}
		p := NewOpenAIProvider(cfg, server.Client())
		_, err := p.Translate(context.Background(), "ja", "en", []string{"x"})
		require.Error(t, err)
		var te *translationError
		require.True(t, errors.As(err, &te))
		assert.Equal(t, TranslationErrorParse, te.Kind)
	})
}

// errBodyReadClient is an HTTPClient whose 200 responses fail mid-body,
// standing in for a truncated provider response (connection reset, abrupt EOF).
type errBodyReadClient struct{}

// bodyReadFailureDump is the raw transport dump embedded in the simulated read
// error. Tests assert it never leaks onto typed errors, warning messages, or logs.
const bodyReadFailureDump = "BODY_DUMP_SECRET_7xk"

func (errBodyReadClient) Do(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		Status:     "200 OK",
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       &failingReadCloser{},
	}, nil
}

type failingReadCloser struct{}

func (*failingReadCloser) Read([]byte) (int, error) {
	return 0, errors.New("read tcp: connection reset by peer; dump=" + bodyReadFailureDump + " url=http://leaked.invalid/endpoint?key=SECRET_KEY")
}

func (*failingReadCloser) Close() error { return nil }

// TestTranslateMovie_GracefulNoWarningPaths pins the no-warning surfaces: fully
// successful translation and disabled/skipped paths carry neither warning nor code.
func TestTranslateMovie_GracefulNoWarningPaths(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		s := New(Config{Enabled: false})
		_, warning, code, err := s.TranslateMovie(context.Background(), &models.Movie{Title: "x"}, "")
		require.NoError(t, err)
		assert.Empty(t, warning)
		assert.Empty(t, string(code))
	})

	t.Run("same source and target", func(t *testing.T) {
		s := New(Config{Enabled: true, Provider: "google", SourceLanguage: "en", TargetLanguage: "en"})
		_, warning, code, err := s.TranslateMovie(context.Background(), &models.Movie{Title: "x"}, "")
		require.NoError(t, err)
		assert.Empty(t, warning)
		assert.Empty(t, string(code))
	})
}
