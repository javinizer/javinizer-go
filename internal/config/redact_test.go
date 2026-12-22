package config

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedact(t *testing.T) {
	var nilCfg *Config
	assert.Nil(t, nilCfg.Redact())
	assert.Equal(t, "", redactString(""))
	assert.Equal(t, models.RedactedValue, redactString("secret"))

	t.Run("secrets and cookies redacted without mutating original", func(t *testing.T) {
		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Translation.OpenAI.APIKey = "sk-secret"
		cfg.Metadata.Translation.DeepL.APIKey = "deepl-secret"
		cfg.Metadata.Translation.Google.APIKey = "google-secret"
		cfg.Metadata.Translation.Anthropic.APIKey = "anthropic-secret"
		cfg.Metadata.Translation.OpenAICompatible.APIKey = "compat-secret"
		cfg.Database.DSN = "user:pass@tcp(localhost)/db"
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://proxy:8080", Username: "u", Password: "p"}}
		cfg.Output.Download.DownloadProxy.Profiles = map[string]models.ProxyProfile{"dl": {URL: "http://dl:8080", Username: "du", Password: "dp"}}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
			"javbus":     {Enabled: true, Proxy: &models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"custom": {URL: "http://c:8080", Username: "cu", Password: "cp"}}}},
			"javdb":      {Enabled: true, DownloadProxy: &models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"dlp": {URL: "http://d:8080", Username: "du", Password: "dp"}}}},
			"javstash":   {Enabled: true, APIKey: "secret-api"},
			"javlibrary": {Cookies: map[string]string{"cf_clearance": "tok", "session_id": "sid", "empty_cookie": ""}},
			"noproxy":    {Enabled: true},
			"nilscraper": nil,
		}
		cfg.Server.Host, cfg.Server.Port, cfg.Scrapers.TimeoutSeconds, cfg.Logging.Level = "0.0.0.0", 9090, 60, "debug"

		r := cfg.Redact()
		require.NotNil(t, r)
		for _, got := range []string{
			r.Metadata.Translation.OpenAI.APIKey, r.Metadata.Translation.DeepL.APIKey,
			r.Metadata.Translation.Google.APIKey, r.Metadata.Translation.Anthropic.APIKey,
			r.Metadata.Translation.OpenAICompatible.APIKey, r.Database.DSN,
			r.Scrapers.Proxy.Profiles["main"].Username, r.Scrapers.Proxy.Profiles["main"].Password,
			r.Output.Download.DownloadProxy.Profiles["dl"].Password,
			r.Scrapers.Overrides["javbus"].Proxy.Profiles["custom"].Password,
			r.Scrapers.Overrides["javdb"].DownloadProxy.Profiles["dlp"].Username,
			r.Scrapers.Overrides["javstash"].APIKey,
			r.Scrapers.Overrides["javlibrary"].Cookies["cf_clearance"],
			r.Scrapers.Overrides["javlibrary"].Cookies["session_id"],
		} {
			assert.Equal(t, models.RedactedValue, got)
		}
		assert.Equal(t, "http://proxy:8080", r.Scrapers.Proxy.Profiles["main"].URL)
		assert.Equal(t, "", r.Scrapers.Overrides["javlibrary"].Cookies["empty_cookie"])
		assert.Nil(t, r.Scrapers.Overrides["nilscraper"])
		assert.Contains(t, r.Scrapers.Overrides, "noproxy")
		assert.True(t, r.Server.Host == "0.0.0.0" && r.Server.Port == 9090)
		assert.True(t, cfg.Metadata.Translation.OpenAI.APIKey == "sk-secret" && cfg.Scrapers.Overrides["javlibrary"].Cookies["cf_clearance"] == "tok" && cfg.Scrapers.Overrides["javstash"].APIKey == "secret-api")

		r.Database.DSN = "tampered"
		p := r.Scrapers.Proxy.Profiles["main"]
		p.Username = "tampered"
		r.Scrapers.Proxy.Profiles["main"] = p
		assert.True(t, cfg.Database.DSN == "user:pass@tcp(localhost)/db" && cfg.Scrapers.Proxy.Profiles["main"].Username == "u")

		empty := DefaultConfig(nil, nil)
		empty.Metadata.Translation.OpenAI.APIKey, empty.Database.DSN = "", ""
		empty.Scrapers.Overrides = map[string]*models.ScraperSettings{"javbus": {Enabled: true}}
		er := empty.Redact()
		assert.True(t, er.Metadata.Translation.OpenAI.APIKey == "" && er.Database.DSN == "" && er.Scrapers.Overrides["javbus"].APIKey == "")
	})

	t.Run("deep copy of maps, slices, and pointers", func(t *testing.T) {
		scrapeActress, thinking := true, true
		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Priority.Fields = map[string][]string{"javbus": {"title", "actresses"}, "dmm": {"cover_url"}, "empty": nil}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"test": {Enabled: true, Cookies: map[string]string{"s": "orig"}, ExtraPlaceholderHashes: []string{"h1"}, ScrapeActress: &scrapeActress}}
		cfg.Metadata.Translation.OpenAICompatible.EnableThinking = &thinking
		cfg.Matching.Extensions, cfg.Matching.ExcludePatterns = []string{".mp4", ".mkv"}, []string{"*-trailer*"}
		cfg.Output.Template.SubfolderFormat = []string{"<ID>"}
		cfg.Metadata.IgnoreGenres, cfg.Metadata.RequiredFields = []string{"g1"}, []string{"title"}
		cfg.Metadata.NFO.Extra.Tag, cfg.Metadata.NFO.Extra.Credits = []string{"t1"}, []string{"c1"}
		cfg.API.Security.AllowedDirectories, cfg.Scrapers.Priority = []string{"/media"}, []string{"dmm", "r18dev"}
		cfg.Metadata.Completeness.Tiers.Essential.Fields = []string{"title"}
		cfg.Metadata.Completeness.Tiers.Important.Fields = []string{"description"}
		cfg.Metadata.Completeness.Tiers.NiceToHave.Fields = []string{"label"}

		r := cfg.Redact()
		for _, pair := range []struct {
			dst, orig []string
			want      string
		}{
			{r.Metadata.Priority.Fields["javbus"], cfg.Metadata.Priority.Fields["javbus"], "title"},
			{r.Scrapers.Overrides["test"].ExtraPlaceholderHashes, cfg.Scrapers.Overrides["test"].ExtraPlaceholderHashes, "h1"},
			{r.Matching.Extensions, cfg.Matching.Extensions, ".mp4"},
			{r.Matching.ExcludePatterns, cfg.Matching.ExcludePatterns, "*-trailer*"},
			{r.Output.Template.SubfolderFormat, cfg.Output.Template.SubfolderFormat, "<ID>"},
			{r.Metadata.IgnoreGenres, cfg.Metadata.IgnoreGenres, "g1"},
			{r.Metadata.RequiredFields, cfg.Metadata.RequiredFields, "title"},
			{r.Metadata.NFO.Extra.Tag, cfg.Metadata.NFO.Extra.Tag, "t1"},
			{r.Metadata.NFO.Extra.Credits, cfg.Metadata.NFO.Extra.Credits, "c1"},
			{r.API.Security.AllowedDirectories, cfg.API.Security.AllowedDirectories, "/media"},
			{r.Scrapers.Priority, cfg.Scrapers.Priority, "dmm"},
			{r.Metadata.Completeness.Tiers.Essential.Fields, cfg.Metadata.Completeness.Tiers.Essential.Fields, "title"},
			{r.Metadata.Completeness.Tiers.Important.Fields, cfg.Metadata.Completeness.Tiers.Important.Fields, "description"},
			{r.Metadata.Completeness.Tiers.NiceToHave.Fields, cfg.Metadata.Completeness.Tiers.NiceToHave.Fields, "label"},
		} {
			pair.dst[0] = "x"
			assert.Equal(t, pair.want, pair.orig[0])
		}
		delete(r.Metadata.Priority.Fields, "dmm")
		r.Scrapers.Overrides["test"].Cookies["s"] = "x"
		*r.Scrapers.Overrides["test"].ScrapeActress = false
		*r.Metadata.Translation.OpenAICompatible.EnableThinking = false
		assert.Contains(t, cfg.Metadata.Priority.Fields, "dmm")
		assert.Nil(t, r.Metadata.Priority.Fields["empty"])
		assert.True(t, cfg.Scrapers.Overrides["test"].Cookies["s"] == "orig" && *cfg.Scrapers.Overrides["test"].ScrapeActress && *cfg.Metadata.Translation.OpenAICompatible.EnableThinking)

		cfg.Metadata.Priority.Fields = nil
		assert.Nil(t, cfg.Redact().Metadata.Priority.Fields)
	})

	t.Run("helpers and clone", func(t *testing.T) {
		assert.Nil(t, deepCopyFieldsMap(nil))
		assert.Empty(t, deepCopyFieldsMap(map[string][]string{}))
		orig := map[string][]string{"k1": {"a", "b"}, "k2": nil}
		cp := deepCopyFieldsMap(orig)
		cp["k1"][0] = "z"
		assert.True(t, orig["k1"][0] == "a" && cp["k2"] == nil)

		pr := (models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://p", Username: "u", Password: "p"}, "noauth": {URL: "http://p"}}}).Redact()
		assert.True(t, pr.Profiles["main"].Username == models.RedactedValue && pr.Profiles["noauth"].Username == "")

		var nilC *Config
		assert.Nil(t, nilC.Clone())
		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Translation.OpenAICompatible.EnableThinking, cfg.Matching.Extensions = nil, nil
		cfg.Scrapers.Priority = []string{"dmm"}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"t": {Enabled: true, APIKey: "k"}}
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: "u"}}
		cl := cfg.Clone()
		assert.True(t, cl.Metadata.Translation.OpenAICompatible.EnableThinking == nil && cl.Matching.Extensions == nil)
		cl.Scrapers.Priority[0], cl.Scrapers.Overrides["t"].APIKey = "x", "x"
		p := cl.Scrapers.Proxy.Profiles["main"]
		p.Username = "x"
		cl.Scrapers.Proxy.Profiles["main"] = p
		assert.True(t, cfg.Scrapers.Priority[0] == "dmm" && cfg.Scrapers.Overrides["t"].APIKey == "k" && cfg.Scrapers.Proxy.Profiles["main"].Username == "u")
	})
}
