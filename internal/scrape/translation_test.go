package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/translation"
)

func openAIConfig(baseURL string, fields config.TranslationFieldsConfig) *config.TranslationConfig {
	return &config.TranslationConfig{Enabled: true, Provider: "openai", SourceLanguage: "en", TargetLanguage: "ja", ApplyToPrimary: true, OverwriteExistingTarget: true, OpenAI: config.OpenAITranslationConfig{BaseURL: baseURL, APIKey: "k", Model: "m"}, Fields: fields}
}

func newOpenAIContentServer(t *testing.T, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": content}}}}))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestApplyTranslation(t *testing.T) {
	ts := &translationService{provider: "test"}
	ad := &translationAdapter{svc: ts, enabled: true, provider: "test"}
	w0, _, _ := ts.translateWithContext(t.Context(), nil)
	w1, _, tr1, _ := ad.Translate(t.Context(), nil)
	assert.True(t, w0 == "" && w1 == "" && !tr1)
	for _, pair := range []struct {
		m  *models.Movie
		tr Translator
	}{
		{nil, ad}, {&models.Movie{Title: "t"}, nil}, {&models.Movie{Title: "t"}, noOpTranslator{}},
		{&models.Movie{ID: "N1", Title: "タイトル"}, &translationAdapter{svc: newTranslationService("openai", "ja", "en", "h", 0, false, translation.New(translation.Config{Enabled: false, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en"})), enabled: true, provider: "openai"}},
		{&models.Movie{ID: "N2", Title: "タイトル"}, NewTranslatorFromApp(openAIConfig("http://127.0.0.1:1", config.TranslationFieldsConfig{}))},
	} {
		w, c, out := applyTranslation(t.Context(), pair.m, pair.tr)
		assert.True(t, w == "" && c == "" && out == nil)
	}

	m1 := &models.Movie{ID: "IPX-001", ContentID: "ipx001", Title: "Original", Description: "Desc"}
	w, _, _ := applyTranslation(t.Context(), m1, NewTranslatorFromApp(openAIConfig(newOpenAIContentServer(t, `["タイトル翻訳","説明翻訳"]`).URL, config.TranslationFieldsConfig{Title: true, Description: true})))
	require.True(t, w == "" && len(m1.Translations) == 1 && m1.Translations[0].Title == "タイトル翻訳")

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) }))
	defer errSrv.Close()
	m2 := &models.Movie{ID: "IPX-002", Title: "Original"}
	w, _, _ = applyTranslation(t.Context(), m2, NewTranslatorFromApp(openAIConfig(errSrv.URL, config.TranslationFieldsConfig{Title: true})))
	assert.True(t, w != "" && m2.Title == "Original")

	m3 := &models.Movie{ID: "IPX-004", Title: "Original"}
	w, c, _ := applyTranslation(t.Context(), m3, NewTranslatorFromApp(openAIConfig(newOpenAIContentServer(t, `[""]`).URL, config.TranslationFieldsConfig{Title: true})))
	assert.True(t, c == "degraded" && strings.Contains(w, "title: empty translation, kept original"))
	client := newTranslationHTTPClient()
	assert.True(t, client.Timeout == 0 && client.Transport.(*http.Transport).IdleConnTimeout == 30*time.Second)
}

func TestLogTranslationWarningAndMerge(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "warn.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger() })

	ts := newTranslationService("openai", "ja", "en", "hash", 60, false, translation.New(translation.Config{Provider: "openai"}))
	cfgErr := errors.New("target language is required")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	cases := []struct {
		want, absent string
		ctx          context.Context
		movie        *models.Movie
		code         translation.TranslationWarningCode
		err          error
	}{
		{`"movie_id":"CID-RL-1"`, "", t.Context(), &models.Movie{ContentID: "CID-RL-1"}, translation.TranslationWarningRateLimited, nil},
		{"[LEG-1] Metadata translation failed: target language is required", "", t.Context(), &models.Movie{ID: "LEG-1"}, "", cfgErr},
		{"[CID-LEG-9] Metadata translation failed: target language is required", "", t.Context(), &models.Movie{ContentID: "CID-LEG-9"}, "", cfgErr},
		{"", "LEG-SUP", canceled, &models.Movie{ID: "LEG-SUP"}, "", cfgErr},
		{"", "LEG-NOOP", t.Context(), &models.Movie{ID: "LEG-NOOP"}, "", nil},
	}
	wantCount := 0
	for _, tc := range cases {
		ts.logTranslationWarning(tc.ctx, tc.movie, tc.code, tc.err)
		if tc.code != "" || (tc.err != nil && tc.ctx.Err() == nil) {
			wantCount++
		}
	}
	raw, err := os.ReadFile(logPath)
	require.NoError(t, err)
	logs := string(raw)
	for _, tc := range cases {
		if tc.want != "" {
			assert.Contains(t, logs, tc.want)
		}
		if tc.absent != "" {
			assert.NotContains(t, logs, tc.absent)
		}
	}
	warnLines := 0
	for _, line := range strings.Split(logs, "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["level"] == "warning" {
			warnLines++
		}
	}
	assert.Equal(t, wantCount, warnLines)

	base := []models.MovieTranslation{{Language: "ja", Title: "Old", Description: "Keep"}}
	assert.True(t, len(mergeOrAppendTranslation(base, models.MovieTranslation{Title: "X"}, false)) == 1 && len(mergeOrAppendTranslation(base, models.MovieTranslation{Language: "en", Title: "En"}, false)) == 2 && mergeOrAppendTranslation(base, models.MovieTranslation{Language: "JA", Title: "New"}, false)[0].Title == "Old")
	over := mergeOrAppendTranslation(base, models.MovieTranslation{Language: "ja", Title: "New"}, true)
	assert.True(t, over[0].Title == "New" && over[0].Description == "Keep")
	want := models.MovieTranslation{Language: "ja", Title: "A2", OriginalTitle: "B2", Description: "C2", Director: "D2", Maker: "E2", Label: "F2", Series: "G2", SourceName: "H2", SettingsHash: "I2"}
	assert.Equal(t, want, mergeTranslationFields(models.MovieTranslation{Language: "ja", Title: "A", OriginalTitle: "B", Description: "C", Director: "D", Maker: "E", Label: "F", Series: "G", SourceName: "H", SettingsHash: "I"}, want))
}

func TestTryCache_RetranslationWarnings(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN, cfg.Metadata.Translation.Enabled, cfg.Metadata.Translation.TargetLanguage, cfg.Metadata.Translation.Provider, cfg.Metadata.Translation.DeepL.APIKey = ":memory:", true, "en", "deepl", "dummy-test-key"
	_, err := config.Prepare(cfg)
	require.NoError(t, err)
	db := newMemDB(t)
	repo := database.NewMovieRepository(db)
	_, err = repo.Upsert(t.Context(), &models.Movie{ID: "ABC-001", Title: "Cached", Translations: []models.MovieTranslation{{Language: "en", Title: "Old", SettingsHash: "stale"}}})
	require.NoError(t, err)
	res := New(nil, nil, database.NewActressRepository(db), repo, &Config{TranslationEnabled: true, TranslationTargetLang: "en", TranslationSettingsHash: "current"}, &stubTranslator{warning: "partial timeout", code: "degraded", translated: true}).tryCache(t.Context(), ScrapeCmd{MovieID: "ABC-001"}, nil, time.Now())
	require.True(t, res != nil && res.NeedsPersistence && res.TranslationWarning == "partial timeout" && res.TranslationWarningCode == "degraded")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte("rate limited"))
	}))
	defer srv.Close()
	logPath := filepath.Join(t.TempDir(), "cache-429.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
	t.Cleanup(func() { logging.CloseLogger() })
	c2 := config.DefaultConfig(nil, nil)
	c2.Database.DSN, c2.Metadata.Translation.Enabled, c2.Metadata.Translation.Provider, c2.Metadata.Translation.SourceLanguage, c2.Metadata.Translation.TargetLanguage, c2.Metadata.Translation.Fields.Title = ":memory:", true, "openai", "ja", "en", true
	c2.Metadata.Translation.OpenAI = config.OpenAITranslationConfig{BaseURL: srv.URL, APIKey: "k", Model: "m"}
	_, err = config.Prepare(c2)
	require.NoError(t, err)
	db2 := newMemDB(t)
	repo2 := database.NewMovieRepository(db2)
	_, err = repo2.Upsert(t.Context(), &models.Movie{ID: "ABC-429", Title: "タイトル", Translations: []models.MovieTranslation{{Language: "en", Title: "Old", SettingsHash: "stale"}}})
	require.NoError(t, err)
	r2 := New(nil, nil, database.NewActressRepository(db2), repo2, &Config{TranslationEnabled: true, TranslationTargetLang: "en", TranslationSettingsHash: "current"}, NewTranslatorFromApp(&c2.Metadata.Translation)).tryCache(t.Context(), ScrapeCmd{MovieID: "ABC-429"}, nil, time.Now())
	entries := warningLogEntries(t, logPath, "ABC-429")
	require.True(t, r2 != nil && r2.TranslationWarningCode == "rate_limited" && len(entries) == 1)
	assert.EqualValues(t, 429, entries[0]["status_code"])
}
