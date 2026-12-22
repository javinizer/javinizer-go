package testutil

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildersAndHelpers(t *testing.T) {
	dt := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
	m := NewMovieBuilder().WithID("ABC-456").WithContentID("abc00456").WithTitle("Chained").WithActresses([]string{"A", "B"}).WithGenres([]string{"Drama"}).WithReleaseDate(dt).WithCoverURL("https://example.com/c.jpg").WithDescription("Desc").WithStudio("Studio").Build()
	assert.True(t, m.ID == "ABC-456" && m.ContentID == "abc00456" && m.Title == "Chained" && len(m.Actresses) == 2 && len(m.Genres) == 1 && *m.ReleaseDate == dt && m.Poster.CoverURL == "https://example.com/c.jpg" && m.Description == "Desc" && m.Maker == "Studio")
	assert.Nil(t, NewMovieBuilder().WithActresses(nil).WithGenres(nil).Build().Actresses)
	assert.Empty(t, NewMovieBuilder().WithActresses([]string{}).WithGenres([]string{}).Build().Genres)

	out, errOut := CaptureOutput(t, func() { _, _ = os.Stdout.Write([]byte("out")); _, _ = os.Stderr.Write([]byte("err")) })
	assert.True(t, out == "out" && errOut == "err")

	cfgPath, cfg := CreateTestConfig(t, func(c *config.Config) { c.Scrapers.Priority = []string{"r18dev"} })
	assert.FileExists(t, cfgPath)
	assert.Equal(t, []string{"r18dev"}, cfg.Scrapers.Priority)

	vid := CreateTestVideoFile(t, t.TempDir(), "IPX-123.mp4")
	data, err := os.ReadFile(vid)
	require.True(t, err == nil && filepath.Base(vid) == "IPX-123.mp4" && string(data) == "dummy video content")

	for _, fn := range []func(*testing.T) string{InvalidConfigPath, UnreachableConfigPath} {
		p := fn(t)
		before, err := os.ReadFile(p)
		require.NoError(t, err)
		loaded, err := config.LoadOrCreate(p)
		require.ErrorContains(t, err, "yaml")
		require.Nil(t, loaded)
		after, err := os.ReadFile(p)
		require.True(t, err == nil && string(before) == string(after))
	}
}

type fixtureFailureRecorder struct{ messages []string }

func (r *fixtureFailureRecorder) Errorf(f string, a ...any) {
	r.messages = append(r.messages, fmt.Sprintf(f, a...))
}

func TestConfigureLocalScraper(t *testing.T) {
	for _, withMedia := range []bool{false, true} {
		cfg := config.DefaultConfig(nil, nil)
		fixture := ConfigureLocalScraper(t, cfg, withMedia)
		reg := scraperutil.NewScraperRegistry()
		scraper.RegisterAll(reg)
		for name := range reg.GetAllDefaults() {
			assert.Equal(t, name == "libredmm", cfg.Scrapers.Override(name).Enabled)
		}
		baseURL := cfg.Scrapers.Override("libredmm").BaseURL
		resp, err := http.Get(baseURL + "/api/v1/movies/TEST-001")
		require.NoError(t, err)
		var env map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&env))
		_ = resp.Body.Close()
		assert.Equal(t, "TEST-001", env["movie"].(map[string]any)["base_code"])
		assert.Equal(t, []string{"TEST-001"}, fixture.SearchIDs())
		if !withMedia {
			assert.Zero(t, fixture.ImageRequests())
			continue
		}
		head, err := http.Head(baseURL + "/synthetic.jpg")
		require.NoError(t, err)
		_ = head.Body.Close()
		assert.Zero(t, fixture.ImageRequests())
		art, err := http.Get(baseURL + "/synthetic.jpg")
		require.NoError(t, err)
		body, err := io.ReadAll(art.Body)
		_ = art.Body.Close()
		require.True(t, err == nil && string(body) == string(fixture.ImageData) && fixture.ImageRequests() == 1)
	}
	rec := &fixtureFailureRecorder{}
	rr := httptest.NewRecorder()
	(&LocalScraperFixture{}).serveHTTP(rec, false, "http://127.0.0.1", rr, httptest.NewRequest(http.MethodGet, "/unexpected?x=1", nil))
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, []string{"unexpected local scraper request: /unexpected?x=1"}, rec.messages)
}
