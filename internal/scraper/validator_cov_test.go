package scraper_test

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScraperValidatorsAndBrowserConfig_CoverageEdges(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	scraper.RegisterAll(reg)
	for _, tc := range []struct {
		name      string
		bad, good models.ScraperSettings
	}{
		{"aventertainment", models.ScraperSettings{Language: "xx"}, models.ScraperSettings{Language: "en", BaseURL: "https://example.com"}},
		{"caribbeancom", models.ScraperSettings{Language: "xx"}, models.ScraperSettings{Language: "ja", BaseURL: "https://example.com"}},
		{"tokyohot", models.ScraperSettings{Language: "xx"}, models.ScraperSettings{Language: "en", BaseURL: "https://example.com"}},
		{"dlgetchu", models.ScraperSettings{BaseURL: "ftp://bad"}, models.ScraperSettings{BaseURL: "http://dl.getchu.com"}},
		{"jav321", models.ScraperSettings{BaseURL: "ftp://bad"}, models.ScraperSettings{BaseURL: "https://jp.jav321.com"}},
	} {
		fn := reg.GetValidateFn(tc.name)
		require.NotNil(t, fn, tc.name)
		assert.Error(t, fn(&tc.bad), tc.name)
		assert.NoError(t, fn(&tc.good), tc.name)
	}
	assert.Error(t, (&scraperconfig.BrowserConfig{Enabled: true, Timeout: 10, MaxRetries: 1, WindowWidth: 1280, WindowHeight: 720, SlowMo: -1}).Validate("browser"))
	assert.Error(t, (&scraperconfig.BrowserConfig{Enabled: true, Timeout: 10, MaxRetries: 1, WindowWidth: 1280, WindowHeight: 720, BinaryPath: "/nonexistent/javinizer-browser-bin"}).Validate("browser"))
}
