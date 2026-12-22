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
	return &config.TranslationConfig{
		Enabled: true, Provider: "openai", SourceLanguage: "en", TargetLanguage: "ja",
		ApplyToPrimary: true, OverwriteExistingTarget: true,
		OpenAI: config.OpenAITranslationConfig{BaseURL: baseURL, APIKey: "k", Model: "m"},
		Fields: fields,
	}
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
	w, _, _ := ts.translateWithContext(t.Context(), nil)
	assert.Empty(t, w)
	ad := &translationAdapter{svc: ts, enabled: true, provider: "test"}
	w, _, tr, _ := ad.Translate(t.Context(), nil)
	assert.Empty(t, w)
	assert.False(t, tr)
	for _, pair := range []struct {
		m  *models.Movie
		tr Translator
	}{
		{nil, ad},
		{&models.Movie{Title: "t"}, nil},
		{&models.Movie{Title: "t"}, noOpTranslator{}},
		{&models.Movie{ID: "N1", Title: "タイトル"}, &translationAdapter{svc: newTranslationService("openai", "ja", "en", "h", 0, false, translation.New(translation.Config{Enabled: false, Provider: "openai", SourceLanguage: "ja", TargetLanguage: "en"})), enabled: true, provider: "openai"}},
		{&models.Movie{ID: "N2", Title: "タイトル"}, NewTranslatorFromApp(openAIConfig("http://127.0.0.1:1", config.TranslationFieldsConfig{}))},
	} {
		w, c, out := applyTranslation(t.Context(), pair.m, pair.tr)
		assert.Empty(t, w)
		assert.Empty(t, c)
		assert.Nil(t, out)
	}

	okSrv := newOpenAIContentServer(t, `["タイトル翻訳","説明翻訳"]`)
	m1 := &models.Movie{ID: "IPX-001", ContentID: "ipx001", Title: "Original", Description: "Desc"}
	w, _, _ = applyTranslation(t.Context(), m1, NewTranslatorFromApp(openAIConfig(okSrv.URL, config.TranslationFieldsConfig{Title: true, Description: true})))
	assert.Empty(t, w)
	require.Len(t, m1.Translations, 1)
	assert.Equal(t, "タイトル翻訳", m1.Translations[0].Title)

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }))
	defer errSrv.Close()
	m2 := &models.Movie{ID: "IPX-002", Title: "Original"}
	w, _, _ = applyTranslation(t.Context(), m2, NewTranslatorFromApp(openAIConfig(errSrv.URL, config.TranslationFieldsConfig{Title: true})))
	assert.NotEmpty(t, w)
	assert.Equal(t, "Original", m2.Title)

	emptySrv := newOpenAIContentServer(t, `[""]`)
	m3 := &models.Movie{ID: "IPX-004", Title: "Original"}
	w, c, _ := applyTranslation(t.Context(), m3, NewTranslatorFromApp(openAIConfig(emptySrv.URL, config.TranslationFieldsConfig{Title: true})))
	assert.Equal(t, "degraded", c)
	assert.Contains(t, w, "title: empty translation, kept original")

	client := newTranslationHTTPClient()
	assert.Zero(t, client.Timeout)
	assert.Equal(t, 30*time.Second, client.Transport.(*http.Transport).IdleConnTimeout)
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
	assert.Len(t, mergeOrAppendTranslation(base, models.MovieTranslation{Language: "", Title: "X"}, false), 1)
	assert.Len(t, mergeOrAppendTranslation(base, models.MovieTranslation{Language: "en", Title: "En"}, false), 2)
	assert.Equal(t, "Old", mergeOrAppendTranslation(base, models.MovieTranslation{Language: "JA", Title: "New"}, false)[0].Title)
	over := mergeOrAppendTranslation(base, models.MovieTranslation{Language: "ja", Title: "New"}, true)
	assert.Equal(t, "New", over[0].Title)
	assert.Equal(t, "Keep", over[0].Description)

	full := mergeTranslationFields(
		models.MovieTranslation{Language: "ja", Title: "A", OriginalTitle: "B", Description: "C", Director: "D", Maker: "E", Label: "F", Series: "G", SourceName: "H", SettingsHash: "I"},
		models.MovieTranslation{Language: "ja", Title: "A2", OriginalTitle: "B2", Description: "C2", Director: "D2", Maker: "E2", Label: "F2", Series: "G2", SourceName: "H2", SettingsHash: "I2"},
	)
	assert.Equal(t, models.MovieTranslation{Language: "ja", Title: "A2", OriginalTitle: "B2", Description: "C2", Director: "D2", Maker: "E2", Label: "F2", Series: "G2", SourceName: "H2", SettingsHash: "I2"}, full)
}

func TestTryCache_RetranslationWarnings(t *testing.T) {
	t.Run("stale settings hash propagates warning and code", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.DSN = ":memory:"
		cfg.Metadata.Translation.Enabled = true
		cfg.Metadata.Translation.TargetLanguage = "en"
		cfg.Metadata.Translation.Provider = "deepl"
		cfg.Metadata.Translation.DeepL.APIKey = "dummy-test-key"
		_, err := config.Prepare(cfg)
		require.NoError(t, err)

		db := newMemDB(t)
		repo := database.NewMovieRepository(db)
		_, err = repo.Upsert(t.Context(), &models.Movie{ID: "ABC-001", Title: "Cached", Translations: []models.MovieTranslation{{Language: "en", Title: "Old", SettingsHash: "stale"}}})
		require.NoError(t, err)

		s := New(nil, nil, database.NewActressRepository(db), repo, &Config{TranslationEnabled: true, TranslationTargetLang: "en", TranslationSettingsHash: "current"}, &stubTranslator{warning: "partial timeout", code: "degraded", translated: true})
		res := s.tryCache(t.Context(), ScrapeCmd{MovieID: "ABC-001"}, nil, time.Now())
		require.NotNil(t, res)
		assert.True(t, res.NeedsPersistence)
		assert.Equal(t, "partial timeout", res.TranslationWarning)
		assert.Equal(t, "degraded", res.TranslationWarningCode)
	})

	t.Run("real 429 on cache retranslation emits single structured warn with status_code", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("rate limited"))
		}))
		defer srv.Close()

		logPath := filepath.Join(t.TempDir(), "cache-429.log")
		require.NoError(t, logging.InitLogger(&logging.Config{Level: "debug", Format: "json", Output: logPath}))
		t.Cleanup(func() { logging.CloseLogger() })

		cfg := config.DefaultConfig(nil, nil)
		cfg.Database.DSN = ":memory:"
		cfg.Metadata.Translation.Enabled = true
		cfg.Metadata.Translation.Provider = "openai"
		cfg.Metadata.Translation.SourceLanguage = "ja"
		cfg.Metadata.Translation.TargetLanguage = "en"
		cfg.Metadata.Translation.Fields.Title = true
		cfg.Metadata.Translation.OpenAI = config.OpenAITranslationConfig{BaseURL: srv.URL, APIKey: "k", Model: "m"}
		_, err := config.Prepare(cfg)
		require.NoError(t, err)

		db := newMemDB(t)
		repo := database.NewMovieRepository(db)
		_, err = repo.Upsert(t.Context(), &models.Movie{ID: "ABC-429", Title: "タイトル", Translations: []models.MovieTranslation{{Language: "en", Title: "Old", SettingsHash: "stale"}}})
		require.NoError(t, err)

		s := New(nil, nil, database.NewActressRepository(db), repo, &Config{TranslationEnabled: true, TranslationTargetLang: "en", TranslationSettingsHash: "current"}, NewTranslatorFromApp(&cfg.Metadata.Translation))
		res := s.tryCache(t.Context(), ScrapeCmd{MovieID: "ABC-429"}, nil, time.Now())
		require.NotNil(t, res)
		assert.Equal(t, "rate_limited", res.TranslationWarningCode)
		entries := warningLogEntries(t, logPath, "ABC-429")
		require.Len(t, entries, 1)
		assert.EqualValues(t, 429, entries[0]["status_code"])
	})
}
