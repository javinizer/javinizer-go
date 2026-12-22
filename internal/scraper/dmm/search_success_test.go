package dmm

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dmmSearchSuccessRoundTripper struct {
	responses map[string]struct {
		status int
		body   string
	}
	mu        sync.Mutex // media checks run concurrently
	requested []string
}

func (rt *dmmSearchSuccessRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	rt.mu.Lock()
	rt.requested = append(rt.requested, url)
	rt.mu.Unlock()

	resp, ok := rt.responses[url]
	if !ok {
		resp = struct {
			status int
			body   string
		}{
			status: http.StatusNotFound,
			body:   "<html><body>not found</body></html>",
		}
	}

	return &http.Response{
		StatusCode: resp.status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(resp.body)),
		Request:    req,
	}, nil
}

func newDMMTestRepo(t *testing.T) database.ContentIDMappingRepositoryInterface {
	t.Helper()

	dbCfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}

	db, err := database.New(&database.Config{Type: dbCfg.Database.Type, DSN: dbCfg.Database.DSN, LogLevel: dbCfg.Database.LogLevel})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
	})
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	return database.NewContentIDMappingRepository(db)
}

func TestSearch_ReturnsStatusErrorForDetailPage(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "IPX-777",
		ContentID: "ipx00777",
		Source:    "dmm",
	}))

	settings := models.ScraperSettings{
		Enabled: true,
	}

	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})

	transport := &dmmSearchSuccessRoundTripper{
		responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("ipx777"): {
				status: http.StatusOK,
				body:   `<html><body><a href="/digital/videoa/-/detail/=/cid=ipx00777/">IPX-777 result</a></body></html>`,
			},
			digitalURLFor("ipx00777"): {
				status: http.StatusBadGateway,
				body:   "bad gateway",
			},
		},
	}
	scraper.client.SetTransport(transport)

	result, err := scraper.Search(context.Background(), "IPX-777")
	require.Error(t, err)
	assert.Nil(t, result)

	scraperErr, ok := models.AsScraperError(err)
	require.True(t, ok)
	assert.Equal(t, http.StatusBadGateway, scraperErr.StatusCode)
}

func TestGetURL_PrefersSearchResultOverDirectURL(t *testing.T) {
	repo := newDMMTestRepo(t)
	require.NoError(t, repo.Create(context.TODO(), &models.ContentIDMapping{
		SearchID:  "MDB-087",
		ContentID: "61mdb087",
		Source:    "dmm",
	}))

	settings := models.ScraperSettings{
		Enabled: true,
	}
	scraper := newScraper(&settings, &models.ProxyConfig{}, models.FlareSolverrConfig{}, dmmOptions{ScrapeActress: false, Browser: models.BrowserConfig{Enabled: false, Timeout: 30}, ContentIDRepo: repo})

	searchPage := `<html><body>
		<a href="/monthly/standard/-/detail/=/cid=61mdb087/">Low priority monthly result</a>
	</body></html>`
	monthlyPage := `
<!DOCTYPE html>
<html>
<body>
	<h1 id="title" class="item">MDB-087 Monthly Result</h1>
	<div class="mg-b20 lh4"><p class="mg-b20">Found through search.</p></div>
	<table>
		<tr><td>Release: 2024/04/05</td></tr>
		<tr><td>Runtime: 140 minutes</td></tr>
	</table>
	<a href="?maker=456">Monthly Maker</a>
</body>
</html>`

	transport := &dmmSearchSuccessRoundTripper{
		responses: map[string]struct {
			status int
			body   string
		}{
			searchURLFor("mdb087"): {
				status: http.StatusOK,
				body:   searchPage,
			},
			searchURLFor("61mdb087"): {
				status: http.StatusOK,
				body:   searchPage,
			},
			"https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/": {
				status: http.StatusOK,
				body:   monthlyPage,
			},
		},
	}
	scraper.client.SetTransport(transport)

	foundURL, err := scraper.GetURL(context.Background(), "MDB-087")
	require.NoError(t, err)
	assert.Equal(t, "https://www.dmm.co.jp/monthly/standard/-/detail/=/cid=61mdb087/", foundURL)

	result, err := scraper.Search(context.Background(), "MDB-087")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "MDB-087 Monthly Result", result.Title)
	assert.Equal(t, "Monthly Maker", result.Maker)
	assert.Equal(t, "Found through search.", result.Description)
}

func searchURLFor(query string) string {
	return "https://www.dmm.co.jp/search/=/searchstr=" + query + "/"
}

func digitalURLFor(contentID string) string {
	return "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=" + contentID + "/"
}
