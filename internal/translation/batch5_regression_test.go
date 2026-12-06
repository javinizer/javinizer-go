package translation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
)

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

func TestReplaceActressName_ClearsFirstAndLastWhenOverwritingJapaneseName(t *testing.T) {
	actress := &models.Actress{
		JapaneseName: "波多野結衣",
		FirstName:    "Yui",
		LastName:     "Hatano",
	}
	replaceActressName(actress, "Yui Hatano Translated")
	assert.Equal(t, "Yui Hatano Translated", actress.JapaneseName)
	assert.Equal(t, "", actress.FirstName)
	assert.Equal(t, "", actress.LastName)
}
