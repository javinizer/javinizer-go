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
	return New(cfg, NewOpenAIProvider(cfg, c), NewOpenAICompatibleProvider(cfg, c), NewDeepLProvider(cfg, c), NewGoogleProvider(cfg, c), NewAnthropicProvider(cfg, c))
}

func boolPtr(v bool) *bool { return &v }

type mockHTTPClient struct {
	called bool
	doFunc func(*http.Request) (*http.Response, error)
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
func (m *coverageMockProvider) Translate(context.Context, string, string, []string) (*translationResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.result, nil
}

func newTestServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return srv
}

func TestTranslateWithGoogleFree(t *testing.T) {
	enc := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	single := []any{[]any{[]any{"translated text", nil, "en", nil, nil, nil, "gtx"}}}
	short := []any{[]any{[]any{"translated", nil, "en", nil, nil, nil, "gtx"}}}
	for _, tc := range []struct {
		name, source, wantErr, wantNotErr string
		texts, want                       []string
		handler                           func(*testing.T, http.ResponseWriter, *http.Request)
	}{
		{"success", "ja", "", "", []string{"test"}, []string{"translated text"}, func(t *testing.T, w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			assert.Equal(t, []string{"gtx", "ja", "en"}, []string{q.Get("client"), q.Get("sl"), q.Get("tl")})
			enc(w, single)
		}},
		{"error sanitized", "ja", "google free translation failed", "Internal Server Error", []string{"test"}, nil, func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("Internal Server Error"))
		}},
		{"multiple", "ja", "", "", []string{"t1", "t2"}, []string{"translated", "translated"}, func(_ *testing.T, w http.ResponseWriter, _ *http.Request) { enc(w, short) }},
		{"empty source auto", "", "", "", []string{"test"}, []string{"translated"}, func(t *testing.T, w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "auto", r.URL.Query().Get("sl"))
			enc(w, short)
		}},
		{"empty array", "ja", "unexpected google free response shape", "", []string{"test"}, nil, func(_ *testing.T, w http.ResponseWriter, _ *http.Request) { enc(w, []any{}) }},
		{"empty nested", "ja", "google free translation returned empty text", "", []string{"test"}, nil, func(_ *testing.T, w http.ResponseWriter, _ *http.Request) { enc(w, []any{[]any{}}) }},
		{"non-string segment", "ja", "google free translation returned empty text", "", []string{"test"}, nil, func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
			enc(w, []any{[]any{[]any{123, nil, "en"}}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/translate_a/single", func(w http.ResponseWriter, r *http.Request) { tc.handler(t, w, r) })
			srv := newTestServer(t, mux.ServeHTTP)
			cfg := Config{Provider: "google", TargetLanguage: "en", SourceLanguage: tc.source, Google: googleConfig{Mode: "free", BaseURL: srv.URL}}
			got, err := newAllProvidersService(cfg, srv.Client()).translateTexts(context.Background(), tc.source, "en", tc.texts)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				if tc.wantNotErr != "" {
					assert.NotContains(t, err.Error(), tc.wantNotErr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestTranslateMovie_ContextCancellation(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		started, done := make(chan struct{}), make(chan struct{})
		srv := newTestServer(t, func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-done:
			}
		})
		cfg := Config{Enabled: true, Provider: "openai", TargetLanguage: "en", SourceLanguage: "ja", ApplyToPrimary: true, Fields: fieldsConfig{Title: true}, OpenAI: openAIConfig{BaseURL: srv.URL, APIKey: "k"}}
		var ctx context.Context
		var cancel context.CancelFunc
		if deadline {
			ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
		} else {
			ctx, cancel = context.WithCancel(context.Background())
			go func() { <-started; cancel() }()
		}
		_, warning, code, err := newAllProvidersService(cfg, srv.Client()).TranslateMovie(ctx, &models.Movie{Title: "テスト"}, "")
		close(done)
		require.Error(t, err)
		if deadline {
			assert.True(t, code == TranslationWarningUnavailable && strings.Contains(warning, "translation timed out") && !strings.Contains(warning, "deadline exceeded"))
		} else {
			assert.True(t, warning == "" && code == "")
		}
	}
}

func TestTranslateWithOpenAICompatible_ThinkingControls(t *testing.T) {
	okPayload := map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "<<<JZ_0>>>\ntranslated\n"}}}}
	for _, tc := range []struct {
		backend  string
		thinking bool
		check    func(*testing.T, map[string]any)
	}{
		{"vllm", false, func(t *testing.T, b map[string]any) {
			assert.NotContains(t, b, "reasoning_effort")
			assert.NotContains(t, b, "enable_thinking")
			kw := b["chat_template_kwargs"].(map[string]any)
			assert.Equal(t, []any{false, false}, []any{kw["enable_thinking"], kw["thinking"]})
		}},
		{"ollama", true, func(t *testing.T, b map[string]any) {
			assert.Equal(t, "medium", b["reasoning_effort"])
			assert.NotContains(t, b, "chat_template_kwargs")
			assert.NotContains(t, b, "enable_thinking")
		}},
		{"llama.cpp", false, func(t *testing.T, b map[string]any) {
			assert.Equal(t, false, b["enable_thinking"])
			assert.NotContains(t, b, "chat_template_kwargs")
			assert.NotContains(t, b, "reasoning_effort")
		}},
	} {
		var captured map[string]any
		srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&captured))
			_ = json.NewEncoder(w).Encode(okPayload)
		})
		thinking := tc.thinking
		cfg := Config{Provider: "openai-compatible", OpenAICompatible: openAICompatibleConfig{BaseURL: srv.URL, Model: "test-model", EnableThinking: &thinking, BackendType: tc.backend}}
		got, err := newAllProvidersService(cfg, srv.Client()).translateTexts(context.Background(), "ja", "en", []string{"test"})
		require.True(t, err == nil && reflect.DeepEqual(got, []string{"translated"}))
		tc.check(t, captured)
	}

	var kinds []string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		switch {
		case body["chat_template_kwargs"] != nil:
			kinds = append(kinds, "chat_template_kwargs")
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"unknown field chat_template_kwargs"}`))
		case body["reasoning_effort"] != nil:
			kinds = append(kinds, "reasoning_effort")
			_ = json.NewEncoder(w).Encode(okPayload)
		default:
			t.Fatalf("unexpected body: %#v", body)
		}
	})
	thinking := false
	got, err := newAllProvidersService(Config{Provider: "openai-compatible", OpenAICompatible: openAICompatibleConfig{BaseURL: srv.URL, Model: "m", EnableThinking: &thinking}}, srv.Client()).translateTexts(context.Background(), "ja", "en", []string{"test"})
	require.True(t, err == nil && reflect.DeepEqual(got, []string{"translated"}) && reflect.DeepEqual(kinds, []string{"chat_template_kwargs", "reasoning_effort"}))
}

func TestTranslateWithAnthropic(t *testing.T) {
	ok := func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": `["translated text"]`}}})
	}
	for _, tc := range []struct {
		key, model, errSub string
		handler            http.HandlerFunc
	}{
		{"test-key", "", "", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			assert.Equal(t, []any{"/v1/messages", "test-key", "2023-06-01", "claude-sonnet-4-20250514"}, []any{r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), body["model"]})
			ok(w)
		}},
		{"test-key", "claude-3-5-sonnet-20241022", "", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			assert.Equal(t, "claude-3-5-sonnet-20241022", body["model"])
			ok(w)
		}},
		{"", "", "anthropic api_key is required", nil},
		{"test-key", "", "anthropic translation failed", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(401)
			_, _ = w.Write([]byte("Invalid API key"))
		}},
		{"test-key", "", "failed to decode anthropic response", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not valid json")) }},
		{"test-key", "", "anthropic response contained no content blocks", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{}})
		}},
	} {
		cfg := Config{Provider: "anthropic", TargetLanguage: "en", SourceLanguage: "ja", Anthropic: anthropicConfig{APIKey: tc.key, Model: tc.model}}
		var c httpclient.HTTPClient = &http.Client{}
		if tc.handler != nil {
			srv := newTestServer(t, tc.handler)
			cfg.Anthropic.BaseURL, c = srv.URL, srv.Client()
		}
		got, err := newAllProvidersService(cfg, c).translateTexts(context.Background(), "ja", "en", []string{"test"})
		if tc.errSub != "" {
			require.ErrorContains(t, err, tc.errSub)
		} else {
			require.True(t, err == nil && len(got) == 1)
		}
	}
}

func TestClassifyTranslationWarningAndError(t *testing.T) {
	deadlineCtx, dlCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer dlCancel()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		ctx            context.Context
		provider, mode string
		err            error
		code           TranslationWarningCode
		has, not       []string
	}{
		{nil, "google", "free", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, TranslationWarningRateLimited, []string{"rate limited", "Google Translate (free)", "paid mode"}, nil},
		{nil, "google", "paid", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, TranslationWarningRateLimited, []string{"rate limited", "Google Translate (paid)"}, nil},
		{nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 401}, TranslationWarningUnauthorized, []string{"unauthorized", "check API key"}, nil},
		{nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 403}, TranslationWarningForbidden, []string{"access denied", "check API key"}, nil},
		{nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500}, TranslationWarningServiceError, []string{"external service error"}, nil},
		{nil, "anthropic", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 502}, TranslationWarningServiceError, []string{"external service error"}, nil},
		{nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 400}, TranslationWarningRequestError, []string{"request error"}, nil},
		{nil, "deepl", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 422}, TranslationWarningRequestError, []string{"request error"}, nil},
		{nil, "google", "free", &translationError{Kind: TranslationErrorParse, Message: "bad json"}, TranslationWarningUnavailable, []string{"unavailable"}, []string{"rate limited", "retry later"}},
		{nil, "google", "", &translationError{Kind: TranslationErrorCountMismatch}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{nil, "google", "", &translationError{Kind: TranslationErrorProvider}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{nil, "google", "", errors.New("untyped"), TranslationWarningUnknown, []string{"internal error"}, nil},
		{nil, "google", "", fmt.Errorf("w: %w", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}), TranslationWarningRateLimited, []string{"rate limited"}, nil},
		{nil, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 0}, TranslationWarningUnavailable, []string{"unavailable"}, nil},
		{deadlineCtx, "google", "free", &translationError{Kind: TranslationErrorProvider}, TranslationWarningUnavailable, []string{"translation timed out"}, []string{"context deadline exceeded"}},
		{canceledCtx, "google", "", &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, "", nil, nil},
	} {
		ctx := tc.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		code, msg := classifyTranslationWarning(ctx, tc.provider, tc.mode, tc.err)
		assert.Equal(t, tc.code, code)
		if tc.code == "" {
			assert.Empty(t, msg)
			continue
		}
		assert.NotEmpty(t, msg)
		for _, s := range tc.has {
			assert.Contains(t, msg, s)
		}
		for _, s := range tc.not {
			assert.NotContains(t, msg, s)
		}
	}

	var nilErr *translationError
	cause := errors.New("root cause")
	assert.Equal(t, []any{"", nil, "too many requests (status 429)", "bad json", "count_mismatch", cause}, []any{
		nilErr.Error(), nilErr.Unwrap(),
		(&translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429, Message: "too many requests"}).Error(),
		(&translationError{Kind: TranslationErrorParse, Message: "bad json"}).Error(),
		(&translationError{Kind: TranslationErrorCountMismatch}).Error(),
		(&translationError{Kind: TranslationErrorProvider, Cause: cause}).Unwrap(),
	})
}

func TestTranslateMovie_EmptyCountMismatchAndProviderContracts(t *testing.T) {
	gSrv := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{[]any{[]any{""}}})
	})
	movie := &models.Movie{Title: "テスト"}
	out, warning, _, err := newAllProvidersService(Config{Enabled: true, Provider: "google", TargetLanguage: "en", SourceLanguage: "ja", ApplyToPrimary: true, Fields: fieldsConfig{Title: true}, Google: googleConfig{Mode: "free", BaseURL: gSrv.URL}}, gSrv.Client()).TranslateMovie(context.Background(), movie, "")
	require.True(t, err == nil && out.Movie != nil && strings.Contains(warning, "title: empty translation, kept original") && movie.Title == "テスト")

	oSrv := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": `["only_one"]`}}}})
	})
	_, warning, _, err = newAllProvidersService(Config{Enabled: true, Provider: "openai", TargetLanguage: "en", SourceLanguage: "ja", Fields: fieldsConfig{Title: true, Description: true}, OpenAI: openAIConfig{BaseURL: oSrv.URL, APIKey: "k"}}, oSrv.Client()).TranslateMovie(context.Background(), &models.Movie{Title: "テスト", Description: "説明"}, "")
	require.True(t, err != nil && warning != "")

	for _, build := range []func(httpclient.HTTPClient) TranslatorProvider{
		func(c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "k"}}, c)
		},
		func(c httpclient.HTTPClient) TranslatorProvider {
			return NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "k"}}, c)
		},
		func(c httpclient.HTTPClient) TranslatorProvider {
			return NewGoogleProvider(Config{Google: googleConfig{APIKey: "k", Mode: "paid"}}, c)
		},
		func(c httpclient.HTTPClient) TranslatorProvider {
			return NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "k"}}, c)
		},
		func(c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{Model: "m"}}, c)
		},
	} {
		mock := &mockHTTPClient{doFunc: func(*http.Request) (*http.Response, error) { return nil, errors.New("injected mock") }}
		_, err := build(mock).Translate(context.Background(), "ja", "en", []string{"test"})
		var te *translationError
		require.True(t, err != nil && mock.called && errors.As(err, &te) && te.Kind == TranslationErrorProvider)
	}

	rawSrv := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not-json-response"}}]}`))
	})
	res, err := NewOpenAICompatibleProvider(ConfigFromApp(config.TranslationConfig{Provider: "openai-compatible", OpenAICompatible: config.OpenAICompatibleTranslationConfig{BaseURL: rawSrv.URL, Model: "test-model"}}), rawSrv.Client()).Translate(context.Background(), "ja", "en", []string{"テスト"})
	require.True(t, err != nil && res != nil && res.RawLLM == "not-json-response")

	adapter := &anthropicChatAdapter{apiKey: "test-key"}
	payload, _ := json.Marshal(map[string]any{"content": []map[string]any{{"type": "thinking", "text": "reason"}, {"type": "text", "text": `{"translations":["Hello"]}`}}})
	res, err = adapter.DecodeResponse("anthropic", payload, 1)
	require.True(t, err == nil && reflect.DeepEqual(res.Texts, []string{"Hello"}))
	thinkingOnly, _ := json.Marshal(map[string]any{"content": []map[string]any{{"type": "thinking", "text": "only"}}})
	_, err = adapter.DecodeResponse("anthropic", thinkingOnly, 1)
	require.ErrorContains(t, err, "no text content blocks")
}

func TestGoogleFreeCancellationAndLogHygiene(t *testing.T) {
	var total atomic.Int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if total.Add(1) == 1 {
			w.WriteHeader(429)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			_, _ = w.Write([]byte(`[[["ok","orig"]]]`))
		}
	})
	cfg := ConfigFromApp(config.TranslationConfig{Provider: "google", Google: config.GoogleTranslationConfig{Mode: "free", BaseURL: srv.URL}})
	start := time.Now()
	_, err := translateWithGoogleFree(context.Background(), srv.Client(), cfg, "ja", "en", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"})
	require.True(t, err != nil && time.Since(start) < 2*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = translateWithGoogleFree(ctx, srv.Client(), cfg, "ja", "en", []string{"a"})
	require.ErrorIs(t, err, context.Canceled)

	slow := newTestServer(t, func(http.ResponseWriter, *http.Request) { time.Sleep(500 * time.Millisecond) })
	tctx, tcancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer tcancel()
	_, err = NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "k", BaseURL: slow.URL}}, slow.Client()).Translate(tctx, "ja", "en", []string{"test"})
	require.Error(t, err)

	logPath := filepath.Join(t.TempDir(), "translation-hygiene.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger() })
	const secretText = "SECRET_BODYREAD_TEXT_5qz"
	for _, svc := range []*Service{
		New(Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", Fields: fieldsConfig{Title: true}, OpenAI: openAIConfig{BaseURL: "http://provider.invalid/v1", APIKey: "k", Model: "m"}}, NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: "http://provider.invalid/v1", APIKey: "k", Model: "m"}}, errBodyReadClient{})),
		New(Config{Enabled: true, Provider: "openai-compatible", SourceLanguage: "ja", TargetLanguage: "en", Fields: fieldsConfig{Title: true}, OpenAICompatible: openAICompatibleConfig{BaseURL: "http://provider.invalid/v1", Model: "m"}}, NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "http://provider.invalid/v1", Model: "m"}}, errBodyReadClient{})),
	} {
		_, _, code, err := svc.TranslateMovie(context.Background(), &models.Movie{Title: secretText}, "")
		require.True(t, err != nil && code == TranslationWarningUnavailable)
		raw, rerr := os.ReadFile(logPath)
		require.NoError(t, rerr)
		for _, surf := range []string{err.Error(), string(raw)} {
			for _, s := range []string{"http://", "https://", "key=", secretText, bodyReadFailureDump, "SECRET_KEY"} {
				assert.NotContains(t, surf, s)
			}
		}
	}
}

type missingResultContractProvider struct {
	calls  int
	result *translationResult
}

func (*missingResultContractProvider) Name() string { return "openai" }
func (p *missingResultContractProvider) Translate(context.Context, string, string, []string) (*translationResult, error) {
	p.calls++
	return p.result, nil
}

func TestTranslateMovieMissingResultAndInvalidBase(t *testing.T) {
	for _, apply := range []bool{false, true} {
		p := &missingResultContractProvider{}
		svc := New(Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: apply, Fields: fieldsConfig{Title: true, Description: true}}, p)
		movie := &models.Movie{
			ContentID: "provider-contract", ID: "PROVIDER-001", Title: "Private original title", Description: "Private original description",
			Genres: []models.Genre{{ID: 12, Name: "Original genre"}}, Actresses: []models.Actress{{ID: 13, JapaneseName: "原名"}},
			Translations: []models.MovieTranslation{{Language: "en", Title: "Existing translation", SettingsHash: "previous"}},
		}
		before := movie.Clone()
		out, warning, code, err := svc.TranslateMovie(t.Context(), movie, "current-settings")
		require.True(t, out == nil && err.Error() == "translation provider returned no result" && code == TranslationWarningUnavailable && warning == "Translation (openai): provider unavailable or unusable response" && p.calls == 1)
		st, has := WarningStatusCode(t.Context(), err)
		require.True(t, st == 0 && !has && reflect.DeepEqual(before, movie))

		p.result = &translationResult{Texts: []string{"Translated title", "Translated description"}}
		out, warning, code, err = svc.TranslateMovie(t.Context(), movie, "current-settings")
		require.True(t, err == nil && warning == "" && code == "" && p.calls == 2)
		require.Equal(t, []string{"Translated title", "Translated description", "translation:openai", "current-settings"}, []string{out.Movie.Title, out.Movie.Description, out.Movie.SourceName, out.Movie.SettingsHash})
		if apply {
			before.Title, before.Description = "Translated title", "Translated description"
		}
		require.Equal(t, before, movie)
	}

	var calls atomic.Int32
	client := &http.Client{Transport: failurePathTransport(func(*http.Request) (*http.Response, error) { calls.Add(1); return nil, errors.New("unexpected") })}
	const base = "://invalid"
	for _, p := range []TranslatorProvider{
		NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModePaid, APIKey: "k", BaseURL: base}}, client),
		NewGoogleProvider(Config{Google: googleConfig{Mode: models.GoogleModeFree, BaseURL: base}}, client),
		NewDeepLProvider(Config{DeepL: deepLConfig{APIKey: "k", BaseURL: base}}, client),
		NewOpenAIProvider(Config{OpenAI: openAIConfig{APIKey: "k", BaseURL: base, Model: "m"}}, client),
		NewAnthropicProvider(Config{Anthropic: anthropicConfig{APIKey: "k", BaseURL: base, Model: "m"}}, client),
	} {
		res, err := p.Translate(context.Background(), "ja", "en", []string{"text"})
		require.True(t, err != nil && res == nil)
	}
	require.Zero(t, calls.Load())
}

type compatiblePreflightBody struct {
	io.Reader
	closes int
}

func (b *compatiblePreflightBody) Close() error { b.closes++; return nil }

func TestOpenAICompatiblePreflightAndTemperature(t *testing.T) {
	for _, texts := range [][]string{nil, {}} {
		calls := 0
		body := &compatiblePreflightBody{Reader: strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated fixture"}}]}`)}
		client := &mockHTTPClient{doFunc: func(req *http.Request) (*http.Response, error) {
			calls++
			var rb openAIChatRequest
			require.NoError(t, json.NewDecoder(req.Body).Decode(&rb))
			require.True(t, req.URL.String() == "https://compatible.example/v1/chat/completions" && req.Header.Get("Authorization") == "Bearer fixture-api-key" && rb.Model == "fixture-model" && rb.Temperature != nil && *rb.Temperature == 0)
			return &http.Response{StatusCode: 200, Body: body}, nil
		}}
		p := NewOpenAICompatibleProvider(Config{OpenAICompatible: openAICompatibleConfig{BaseURL: "https://compatible.example/v1", APIKey: "fixture-api-key", Model: "fixture-model", BackendType: "other"}}, client)
		res, err := p.Translate(context.Background(), "ja", "en", texts)
		require.True(t, err == nil && len(res.Texts) == 0 && calls == 0)
		res, err = p.Translate(context.Background(), "ja", "en", []string{"source text fixture"})
		require.True(t, err == nil && reflect.DeepEqual(res.Texts, []string{"translated fixture"}) && body.closes == 1 && calls == 1)
	}

	reasoning := []string{"gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5.5", "gpt-5.6", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-6.1-sol", "o1", "o1-mini", "o1-preview", "o3", "o3-mini", "o4-mini"}
	legacy := []string{"gpt-5.1", "gpt-5.2", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "", "gpt-4o-mini", "gpt-4.1", "gpt-3.5-turbo", "custom-model", "gpt-50", "gpt-5-custom", "gpt-5-chat-latest", "gpt-6-custom", "gpt-6.2-sol", "gpt-5-2026-02-30", "gpt-5-2026-1-01", "gpt-5-2026-01-01-extra", "o10", "o3-custom"}
	type tc struct {
		model            string
		omit, compatible bool
	}
	cases := []tc{{"  gpt-5.6-luna  ", true, false}, {"gpt-5-2025-08-07", true, false}, {"gpt-5.1-2025-11-13", false, false}}
	for _, m := range reasoning {
		cases = append(cases, tc{m, true, false}, tc{m + "-2026-01-01", true, false}, tc{m, false, true})
	}
	for _, m := range legacy {
		cases = append(cases, tc{m, false, false}, tc{m + "-2026-01-01", false, false})
	}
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
			temp, ok := body["temperature"]
			require.True(t, ok == !tt.omit && (!ok || string(temp) == "0"))
			require.NotContains(t, body, "reasoning_effort")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"<<<JZ_0>>>translated"}}]}`))}, nil
		}}
		cfg := Config{OpenAI: openAIConfig{APIKey: "k", Model: tt.model}, OpenAICompatible: openAICompatibleConfig{BaseURL: "https://compatible.example/v1", APIKey: "k", Model: tt.model, BackendType: "other"}}
		var p TranslatorProvider = NewOpenAIProvider(cfg, client)
		if tt.compatible {
			p = NewOpenAICompatibleProvider(cfg, client)
		}
		res, err := p.Translate(context.Background(), "ja", "en", []string{"source"})
		require.True(t, err == nil && reflect.DeepEqual(res.Texts, []string{"translated"}) && calls == 1, tt.model)
	}
}

func TestGooglePaidRequestWireAndRedaction(t *testing.T) {
	for _, source := range []string{"", "auto", "ja"} {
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
		res, err := translateWithGooglePaid(t.Context(), client, Config{Google: googleConfig{APIKey: " synthetic+&key ", BaseURL: " https://provider.invalid/ "}}, source, "en", []string{"first\n\"\\日本語", "<&>\u2029"})
		require.True(t, err == nil && reflect.DeepEqual(res.Texts, []string{"first &", "second"}))
	}

	cfg := Config{Google: googleConfig{APIKey: "synthetic-secret", BaseURL: "http://["}}
	client := &mockHTTPClient{doFunc: func(*http.Request) (*http.Response, error) { t.Fatal("reached transport"); return nil, nil }}
	res, err := translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.True(t, res == nil && err.Error() == "google paid translation request construction failed" && !strings.Contains(err.Error(), cfg.Google.APIKey))
	cfg.Google.BaseURL = "https://provider.invalid"
	client.doFunc = func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(req.URL.String() + " private text")
	}
	res, err = translateWithGooglePaid(t.Context(), client, cfg, "ja", "en", []string{"private text"})
	require.True(t, res == nil && err.Error() == "google paid translation request failed" && !strings.Contains(err.Error(), cfg.Google.APIKey) && !strings.Contains(err.Error(), "private text"))

	ifaces := []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()}
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		for _, iface := range ifaces {
			require.False(t, typ.Implements(iface) || reflect.PointerTo(typ).Implements(iface))
		}
		switch typ.Kind() {
		case reflect.String:
		case reflect.Slice:
			check(typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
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
		p := &retryCancellationContractProvider{}
		svc := New(Config{Enabled: true, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true, Fields: fieldsConfig{Title: true, Description: true}}, p)
		movie := &models.Movie{
			ID: "RETRY-001", ContentID: "retry00001", Title: "原題", Description: "元の説明",
			Genres: []models.Genre{{ID: 31, Name: "Original genre"}}, Actresses: []models.Actress{{ID: 32, JapaneseName: "元の名前"}},
			Translations: []models.MovieTranslation{{Language: "en", Title: "Existing title", SettingsHash: "old"}},
		}
		before := movie.Clone()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		var out *TranslationOutput
		var warning string
		var code TranslationWarningCode
		var err error
		defer func() { cancel(); <-done }()
		started := time.Now()
		go func() { defer close(done); out, warning, code, err = svc.TranslateMovie(ctx, movie, "new-settings") }()
		synctest.Wait()
		require.True(t, time.Now().Equal(started) && reflect.DeepEqual(p.inputs, [][]string{{before.Title, before.Description}}))
		cancel()
		synctest.Wait()
		<-done
		require.True(t, time.Now().Equal(started) && errors.Is(err, context.Canceled) && out == nil && warning == "" && code == "" && len(p.inputs) == 1 && reflect.DeepEqual(before, movie))

		p.success = true
		out, warning, code, err = svc.TranslateMovie(t.Context(), movie, "recovered-settings")
		require.True(t, err == nil && warning == "" && code == "" && out.Movie.Title == "Recovered title" && out.Movie.Description == "Recovered description")
		before.Title, before.Description = "Recovered title", "Recovered description"
		require.Equal(t, before, movie)
	})
}

func TestCompactParserHelpersAndAllFields(t *testing.T) {
	for _, payload := range []string{"", "plain provider prose", "<<<JZ_1>>>later item"} {
		got, err := parseCompactTranslationPayload(payload, 2)
		require.True(t, got == nil && err.Error() == "failed to parse compact translation payload: missing output marker 0")
	}
	got, err := parseCompactTranslationPayload("<<<JZ_0>>> 日本語 🌸 \n<<<JZ_1>>> deuxième élément ", 2)
	require.True(t, err == nil && reflect.DeepEqual(got, []string{"日本語 🌸", "deuxième élément"}))
	_, err = parseLLMTranslationPayload("<<<JZ_0>>>\nhello", 2)
	assert.Error(t, err)
	raw := json.RawMessage(`{"thinking":"...","content":"text"}`)
	assert.Equal(t, []any{false, "", "", string(raw)}, []any{looksLikeOllamaBaseURL("://not-a-url"), extractContentString(nil), extractContentString(json.RawMessage{}), extractContentString(raw)})
	strategies := buildOpenAICompatibleThinkingStrategies("http://llama-host:8080", "model", openAICompatibleConfig{})
	require.True(t, len(strategies) > 0 && strategies[0] == openAICompatibleThinkingStrategyEnableThinking)

	svc := New(Config{Enabled: true, Provider: "deepl", SourceLanguage: "ja", TargetLanguage: "en", ApplyToPrimary: true, Fields: fieldsConfig{Title: true, OriginalTitle: true, Description: true, Director: true, Maker: true, Label: true, Series: true, Genres: true, Actresses: true}},
		&coverageMockProvider{name: "deepl", result: &translationResult{Texts: []string{"translated title", "translated orig", "translated desc", "translated dir", "translated maker", "translated label", "translated series", "genre1", "actress1"}}})
	movie := &models.Movie{Title: "タイトル", OriginalTitle: "オリジナル", Description: "説明", Director: "監督", Maker: "メーカー", Label: "レーベル", Series: "シリーズ", Genres: []models.Genre{{Name: "ジャンル1"}}, Actresses: []models.Actress{{JapaneseName: "女優1"}}}
	out, _, _, err := svc.TranslateMovie(context.Background(), movie, "hash123")
	require.True(t, err == nil && out != nil && movie.Title == "translated title" && movie.Genres[0].Name == "genre1")

	var nilSvc *Service
	_, _, _, err = nilSvc.TranslateMovie(context.Background(), &models.Movie{}, "")
	assert.ErrorContains(t, err, "nil Service")
	_, _, _, err = New(Config{Enabled: true}).TranslateMovie(context.Background(), &models.Movie{Title: "t"}, "")
	assert.ErrorContains(t, err, "target language")
	_, _, _, err = New(Config{Enabled: true, Provider: "nonexistent", TargetLanguage: "en", Fields: fieldsConfig{Title: true}}).TranslateMovie(context.Background(), &models.Movie{Title: "h"}, "")
	assert.ErrorContains(t, err, "unsupported")
	for _, cfg := range []Config{{Enabled: false}, {Enabled: true, Provider: "google", SourceLanguage: "en", TargetLanguage: "en"}} {
		_, w, c, err := New(cfg).TranslateMovie(context.Background(), &models.Movie{Title: "x"}, "")
		require.True(t, err == nil && w == "" && c == "")
	}
}

func TestWarningStatusRetryableGuardsAndDecodeErrors(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		ctx        context.Context
		err        error
		wantStatus int
		wantOK     bool
	}{
		{context.Background(), nil, 0, false},
		{context.Background(), &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, 429, true},
		{context.Background(), &translationError{Kind: TranslationErrorProvider}, 0, false},
		{context.Background(), errors.New("generic"), 0, false},
		{canceledCtx, &translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 429}, 0, false},
	} {
		st, ok := WarningStatusCode(tc.ctx, tc.err)
		assert.Equal(t, []any{tc.wantOK, tc.wantStatus}, []any{ok, st})
	}
	assert.Equal(t, []bool{true, false, true, true, false, false}, []bool{
		isRetryableError(nil, &translationResult{RawLLM: "out"}),
		isRetryableError(nil, &translationResult{Texts: []string{"ok"}}),
		isRetryableError(&translationError{Kind: TranslationErrorCountMismatch}, &translationResult{RawLLM: "out"}),
		isRetryableError(&translationError{Kind: TranslationErrorParse}, &translationResult{RawLLM: "out"}),
		isRetryableError(&translationError{Kind: TranslationErrorHTTPStatus, StatusCode: 500}, nil),
		isRetryableError(errors.New("generic"), nil),
	})

	var nD *DeepLProvider
	var nG *GoogleProvider
	var nA *AnthropicProvider
	var nO *OpenAIProvider
	var nC *OpenAICompatibleProvider
	for _, p := range []TranslatorProvider{nD, nG, nA, nO, nC} {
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
		require.True(t, err == nil && len(res.Texts) == 0)
	}

	for _, payload := range []string{"not json", `{"a":1}`, `[]`, `[1]`, `[[[1]]]`} {
		_, err := parseGoogleFreeResponse([]byte(payload))
		var te *translationError
		require.True(t, errors.As(err, &te) && te.Kind == TranslationErrorParse, payload)
	}
	for _, tc := range []struct {
		body  string
		build func(string, httpclient.HTTPClient) TranslatorProvider
	}{
		{"not valid json", func(b string, c httpclient.HTTPClient) TranslatorProvider {
			return NewGoogleProvider(Config{Google: googleConfig{Mode: "paid", BaseURL: b, APIKey: "k"}}, c)
		}},
		{"not valid json", func(b string, c httpclient.HTTPClient) TranslatorProvider {
			return NewDeepLProvider(Config{DeepL: deepLConfig{BaseURL: b, APIKey: "k"}}, c)
		}},
		{"not valid json", func(b string, c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: b, APIKey: "k", Model: "m"}}, c)
		}},
		{"not valid json", func(b string, c httpclient.HTTPClient) TranslatorProvider {
			return NewAnthropicProvider(Config{Anthropic: anthropicConfig{BaseURL: b, APIKey: "k", Model: "m"}}, c)
		}},
		{`{"choices":[]}`, func(b string, c httpclient.HTTPClient) TranslatorProvider {
			return NewOpenAIProvider(Config{OpenAI: openAIConfig{BaseURL: b, APIKey: "k", Model: "m"}}, c)
		}},
	} {
		srv := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tc.body))
		})
		_, err := tc.build(srv.URL, srv.Client()).Translate(context.Background(), "ja", "en", []string{"x"})
		var te *translationError
		require.True(t, errors.As(err, &te) && te.Kind == TranslationErrorParse)
	}
}

type errBodyReadClient struct{}

const bodyReadFailureDump = "BODY_DUMP_SECRET_7xk"

func (errBodyReadClient) Do(*http.Request) (*http.Response, error) {
	return &http.Response{Status: "200 OK", StatusCode: 200, Header: make(http.Header), Body: &failingReadCloser{}}, nil
}

type failingReadCloser struct{}

func (*failingReadCloser) Read([]byte) (int, error) {
	return 0, errors.New("read tcp: connection reset by peer; dump=" + bodyReadFailureDump + " url=http://leaked.invalid/endpoint?key=SECRET_KEY")
}
func (*failingReadCloser) Close() error { return nil }
