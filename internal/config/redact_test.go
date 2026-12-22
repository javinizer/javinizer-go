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
		assert.Equal(t, models.RedactedValue, r.Metadata.Translation.OpenAI.APIKey)
		assert.Equal(t, models.RedactedValue, r.Metadata.Translation.DeepL.APIKey)
		assert.Equal(t, models.RedactedValue, r.Metadata.Translation.Google.APIKey)
		assert.Equal(t, models.RedactedValue, r.Metadata.Translation.Anthropic.APIKey)
		assert.Equal(t, models.RedactedValue, r.Metadata.Translation.OpenAICompatible.APIKey)
		assert.Equal(t, models.RedactedValue, r.Database.DSN)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Proxy.Profiles["main"].Username)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Proxy.Profiles["main"].Password)
		assert.Equal(t, "http://proxy:8080", r.Scrapers.Proxy.Profiles["main"].URL)
		assert.Equal(t, models.RedactedValue, r.Output.Download.DownloadProxy.Profiles["dl"].Password)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Overrides["javbus"].Proxy.Profiles["custom"].Password)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Overrides["javdb"].DownloadProxy.Profiles["dlp"].Username)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Overrides["javstash"].APIKey)
		assert.Equal(t, models.RedactedValue, r.Scrapers.Overrides["javlibrary"].Cookies["cf_clearance"])
		assert.Equal(t, models.RedactedValue, r.Scrapers.Overrides["javlibrary"].Cookies["session_id"])
		assert.Equal(t, "", r.Scrapers.Overrides["javlibrary"].Cookies["empty_cookie"])
		assert.Nil(t, r.Scrapers.Overrides["nilscraper"])
		assert.Contains(t, r.Scrapers.Overrides, "noproxy")
		assert.Equal(t, "0.0.0.0", r.Server.Host)
		assert.Equal(t, 9090, r.Server.Port)
		assert.Equal(t, "sk-secret", cfg.Metadata.Translation.OpenAI.APIKey)
		assert.Equal(t, "tok", cfg.Scrapers.Overrides["javlibrary"].Cookies["cf_clearance"])
		assert.Equal(t, "secret-api", cfg.Scrapers.Overrides["javstash"].APIKey)

		r.Database.DSN = "tampered"
		p := r.Scrapers.Proxy.Profiles["main"]
		p.Username = "tampered"
		r.Scrapers.Proxy.Profiles["main"] = p
		assert.Equal(t, "user:pass@tcp(localhost)/db", cfg.Database.DSN)
		assert.Equal(t, "u", cfg.Scrapers.Proxy.Profiles["main"].Username)

		empty := DefaultConfig(nil, nil)
		empty.Metadata.Translation.OpenAI.APIKey, empty.Database.DSN = "", ""
		empty.Scrapers.Overrides = map[string]*models.ScraperSettings{"javbus": {Enabled: true}}
		er := empty.Redact()
		assert.Equal(t, "", er.Metadata.Translation.OpenAI.APIKey)
		assert.Equal(t, "", er.Database.DSN)
		assert.Equal(t, "", er.Scrapers.Overrides["javbus"].APIKey)
	})

	t.Run("deep copy of maps, slices, and pointers", func(t *testing.T) {
		scrapeActress, thinking := true, true
		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Priority.Fields = map[string][]string{"javbus": {"title", "actresses"}, "dmm": {"cover_url"}, "empty": nil}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"test": {Enabled: true, Cookies: map[string]string{"s": "orig"}, ExtraPlaceholderHashes: []string{"h1"}, ScrapeActress: &scrapeActress}}
		cfg.Metadata.Translation.OpenAICompatible.EnableThinking = &thinking
		cfg.Matching.Extensions = []string{".mp4", ".mkv"}
		cfg.Matching.ExcludePatterns = []string{"*-trailer*"}
		cfg.Output.Template.SubfolderFormat = []string{"<ID>"}
		cfg.Metadata.IgnoreGenres = []string{"g1"}
		cfg.Metadata.RequiredFields = []string{"title"}
		cfg.Metadata.NFO.Extra.Tag = []string{"t1"}
		cfg.Metadata.NFO.Extra.Credits = []string{"c1"}
		cfg.API.Security.AllowedDirectories = []string{"/media"}
		cfg.Scrapers.Priority = []string{"dmm", "r18dev"}
		cfg.Metadata.Completeness.Tiers.Essential.Fields = []string{"title"}
		cfg.Metadata.Completeness.Tiers.Important.Fields = []string{"description"}
		cfg.Metadata.Completeness.Tiers.NiceToHave.Fields = []string{"label"}

		r := cfg.Redact()
		r.Metadata.Priority.Fields["javbus"][0] = "x"
		delete(r.Metadata.Priority.Fields, "dmm")
		r.Scrapers.Overrides["test"].Cookies["s"] = "x"
		r.Scrapers.Overrides["test"].ExtraPlaceholderHashes[0] = "x"
		*r.Scrapers.Overrides["test"].ScrapeActress = false
		*r.Metadata.Translation.OpenAICompatible.EnableThinking = false
		r.Matching.Extensions[0] = "x"
		r.Matching.ExcludePatterns[0] = "x"
		r.Output.Template.SubfolderFormat[0] = "x"
		r.Metadata.IgnoreGenres[0] = "x"
		r.Metadata.RequiredFields[0] = "x"
		r.Metadata.NFO.Extra.Tag[0] = "x"
		r.Metadata.NFO.Extra.Credits[0] = "x"
		r.API.Security.AllowedDirectories[0] = "x"
		r.Scrapers.Priority[0] = "x"
		r.Metadata.Completeness.Tiers.Essential.Fields[0] = "x"
		r.Metadata.Completeness.Tiers.Important.Fields[0] = "x"
		r.Metadata.Completeness.Tiers.NiceToHave.Fields[0] = "x"

		assert.Equal(t, "title", cfg.Metadata.Priority.Fields["javbus"][0])
		assert.Contains(t, cfg.Metadata.Priority.Fields, "dmm")
		assert.Nil(t, r.Metadata.Priority.Fields["empty"])
		assert.Equal(t, "orig", cfg.Scrapers.Overrides["test"].Cookies["s"])
		assert.Equal(t, "h1", cfg.Scrapers.Overrides["test"].ExtraPlaceholderHashes[0])
		assert.True(t, *cfg.Scrapers.Overrides["test"].ScrapeActress)
		assert.True(t, *cfg.Metadata.Translation.OpenAICompatible.EnableThinking)
		assert.Equal(t, ".mp4", cfg.Matching.Extensions[0])
		assert.Equal(t, "*-trailer*", cfg.Matching.ExcludePatterns[0])
		assert.Equal(t, "<ID>", cfg.Output.Template.SubfolderFormat[0])
		assert.Equal(t, "g1", cfg.Metadata.IgnoreGenres[0])
		assert.Equal(t, "title", cfg.Metadata.RequiredFields[0])
		assert.Equal(t, "t1", cfg.Metadata.NFO.Extra.Tag[0])
		assert.Equal(t, "c1", cfg.Metadata.NFO.Extra.Credits[0])
		assert.Equal(t, "/media", cfg.API.Security.AllowedDirectories[0])
		assert.Equal(t, "dmm", cfg.Scrapers.Priority[0])
		assert.Equal(t, "title", cfg.Metadata.Completeness.Tiers.Essential.Fields[0])
		assert.Equal(t, "description", cfg.Metadata.Completeness.Tiers.Important.Fields[0])
		assert.Equal(t, "label", cfg.Metadata.Completeness.Tiers.NiceToHave.Fields[0])

		cfg.Metadata.Priority.Fields = nil
		assert.Nil(t, cfg.Redact().Metadata.Priority.Fields)
	})

	t.Run("helpers and clone", func(t *testing.T) {
		assert.Nil(t, deepCopyFieldsMap(nil))
		assert.Empty(t, deepCopyFieldsMap(map[string][]string{}))
		orig := map[string][]string{"k1": {"a", "b"}, "k2": nil}
		cp := deepCopyFieldsMap(orig)
		cp["k1"][0] = "z"
		assert.Equal(t, "a", orig["k1"][0])
		assert.Nil(t, cp["k2"])

		pc := models.ProxyConfig{Profiles: map[string]models.ProxyProfile{"main": {URL: "http://p", Username: "u", Password: "p"}, "noauth": {URL: "http://p"}}}
		pr := pc.Redact()
		assert.Equal(t, models.RedactedValue, pr.Profiles["main"].Username)
		assert.Equal(t, "", pr.Profiles["noauth"].Username)

		var nilC *Config
		assert.Nil(t, nilC.Clone())
		cfg := DefaultConfig(nil, nil)
		cfg.Metadata.Translation.OpenAICompatible.EnableThinking = nil
		cfg.Matching.Extensions = nil
		cfg.Scrapers.Priority = []string{"dmm"}
		cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"t": {Enabled: true, APIKey: "k"}}
		cfg.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {Username: "u"}}
		cl := cfg.Clone()
		assert.Nil(t, cl.Metadata.Translation.OpenAICompatible.EnableThinking)
		assert.Nil(t, cl.Matching.Extensions)
		cl.Scrapers.Priority[0] = "x"
		cl.Scrapers.Overrides["t"].APIKey = "x"
		p := cl.Scrapers.Proxy.Profiles["main"]
		p.Username = "x"
		cl.Scrapers.Proxy.Profiles["main"] = p
		assert.Equal(t, "dmm", cfg.Scrapers.Priority[0])
		assert.Equal(t, "k", cfg.Scrapers.Overrides["t"].APIKey)
		assert.Equal(t, "u", cfg.Scrapers.Proxy.Profiles["main"].Username)
	})
}
