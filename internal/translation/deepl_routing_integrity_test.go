package translation_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/translation"
	"github.com/stretchr/testify/require"
)

const deepLContractKey = "synthetic-deepl-routing-key"

type deepLContractTransport struct {
	endpoint, response string
	requests           []*http.Request
	payloads           []map[string]json.RawMessage
	closed             int
}

func (f *deepLContractTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req.Clone(req.Context()))
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.Method != http.MethodPost || req.URL.String() != f.endpoint {
		return nil, errors.New("unexpected offline DeepL request")
	}
	var payload map[string]json.RawMessage
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		return nil, err
	}
	f.payloads = append(f.payloads, payload)
	return &http.Response{
		StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: req,
		Body: &deepLContractBody{strings.NewReader(f.response), &f.closed},
	}, nil
}

type deepLContractBody struct {
	io.Reader
	closed *int
}

func (b *deepLContractBody) Close() error { (*b.closed)++; return nil }

func preparedDeepLContractConfig(t *testing.T, source string) translation.Config {
	t.Helper()
	app := config.DefaultConfig(nil, nil)
	app.Metadata.Translation = config.TranslationConfig{
		Enabled: true, Provider: "deepl", SourceLanguage: source, TargetLanguage: "en",
		Fields: config.TranslationFieldsConfig{Title: true, Actresses: true},
		DeepL:  config.DeepLTranslationConfig{Mode: models.DeepLModePro, APIKey: deepLContractKey},
	}
	_, err := config.Prepare(app)
	require.NoError(t, err)
	return translation.ConfigFromApp(app.Metadata.Translation)
}

func TestTranslateMovie_SparseActressIndices(t *testing.T) {
	cfg := preparedDeepLContractConfig(t, "ja")
	tr := &deepLContractTransport{endpoint: "https://api.deepl.com/v2/translate", response: `{"translations":[{"text":"Translated film"},{"text":"Japanese Cast"},{"text":"Romanized Cast"}]}`}
	movie := models.Movie{
		ID: "SPARSE-001", Title: "  映画の題名  ",
		Actresses: []models.Actress{
			{}, {ID: 11, DMMID: 101, JapaneseName: "  架空女優  ", Aliases: "source alias", Verified: true},
			{ID: 22, DMMID: 202, FirstName: " \t", LastName: "\n ", JapaneseName: " \t ", NameKey: "blank-source"},
			{ID: 33, DMMID: 303, FirstName: " Hana ", LastName: " Example ", Origin: "fixture"},
		},
	}
	orig := movie
	orig.Actresses = append([]models.Actress(nil), movie.Actresses...)
	out, warning, code, err := translation.New(cfg, translation.NewDeepLProvider(cfg, &http.Client{Transport: tr})).TranslateMovie(context.Background(), &movie, "sparse-settings")
	require.True(t, err == nil && warning == "" && code == "" && tr.closed == 1)
	require.Equal(t, &translation.TranslationOutput{
		Movie: &models.MovieTranslation{Title: "Translated film", Language: "en", SourceName: "translation:deepl", SettingsHash: "sparse-settings"},
		ActressTranslations: []models.ActressTranslationData{
			{ActressIndex: 1, Language: "en", JapaneseName: "Japanese Cast", DisplayName: "Japanese Cast", SourceName: "translation:deepl"},
			{ActressIndex: 3, Language: "en", FirstName: "Romanized", LastName: "Cast", DisplayName: "Romanized Cast", SourceName: "translation:deepl"},
		},
	}, out)
	require.Equal(t, orig, movie)
	require.True(t, len(tr.requests) == 1 && len(tr.payloads) == 1)
	req := tr.requests[0]
	require.Equal(t, []any{http.MethodPost, tr.endpoint, true, "", "DeepL-Auth-Key " + deepLContractKey, "application/json"}, []any{req.Method, req.URL.String(), req.URL.User == nil, req.URL.RawQuery, req.Header.Get("Authorization"), req.Header.Get("Content-Type")})
	var gotTexts []string
	require.NoError(t, json.Unmarshal(tr.payloads[0]["text"], &gotTexts))
	require.Equal(t, []string{"映画の題名", "架空女優", "Example Hana"}, gotTexts)
	require.JSONEq(t, `"EN"`, string(tr.payloads[0]["target_lang"]))
	require.JSONEq(t, `"JA"`, string(tr.payloads[0]["source_lang"]))
	require.Len(t, tr.payloads[0], 3)

	cfgBlank, trBlank := preparedDeepLContractConfig(t, "auto"), &deepLContractTransport{}
	mBlank := models.Movie{ID: "SPARSE-002", Title: " \t ", Actresses: []models.Actress{{}, {ID: 44, DMMID: 404, FirstName: " ", LastName: "\t", JapaneseName: "\n"}}}
	origBlank := mBlank
	origBlank.Actresses = append([]models.Actress(nil), mBlank.Actresses...)
	out, warning, code, err = translation.New(cfgBlank, translation.NewDeepLProvider(cfgBlank, &http.Client{Transport: trBlank})).TranslateMovie(context.Background(), &mBlank, "blank-settings")
	require.True(t, err == nil && warning == "" && code == "" && len(trBlank.requests) == 0 && trBlank.closed == 0)
	require.Equal(t, &translation.TranslationOutput{}, out)
	require.Equal(t, origBlank, mBlank)
}
