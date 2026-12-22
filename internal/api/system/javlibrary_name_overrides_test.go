package system

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

const nameOverrideURL = "/api/v1/scrapers/javlibrary/name-overrides/"

var originalNameRule = scraperconfig.ActressNameOverride{SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"}

// No repositories or DB are provided: this route must only edit configuration,
// never canonical identities, existing movie credits, or existing scrape results.
func nameOverrideFixture(t *testing.T, cfg *config.Config) (*javLibraryNameOverrides, *gin.Engine) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	registry := scraperutil.NewScraperRegistry()
	registry.Register(scraperutil.ScraperRegistration{Name: "javlibrary", Defaults: models.ScraperSettings{Enabled: false, Language: "en"}})
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: registry}, ConfigFile: path}
	rt := core.NewAPIRuntime(deps)
	rt.EnsureRuntime()
	t.Cleanup(func() { rt.GetRuntime().Shutdown() })
	rt.SetInitialConfigs(cfg.Clone(), cfg)
	h := newJavLibraryNameOverrides(rt)
	h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { return nil }
	router := gin.New()
	router.GET(nameOverrideURL+":sourceID", h.get)
	router.PUT(nameOverrideURL+":sourceID", h.put)
	return h, router
}

func nameOverrideRequest(t *testing.T, router http.Handler, method, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := performJSONRequest(router, method, nameOverrideURL+id, strings.NewReader(body))
	return w
}

func nameOverrideBody(t *testing.T, rule scraperconfig.ActressNameOverride, expected *scraperconfig.ActressNameOverride) string {
	t.Helper()
	body, err := json.Marshal(JavLibraryNameOverrideRequest{SourceName: rule.SourceName, FirstName: rule.FirstName, LastName: rule.LastName, ExpectedRule: expected})
	require.NoError(t, err)
	return string(body)
}

func TestJavLibraryNameOverrides_CreateReadReplace(t *testing.T) {
	h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
	w := nameOverrideRequest(t, router, http.MethodGet, "aa6sc", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"rule":null}`, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, originalNameRule, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response JavLibraryNameOverrideResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, &originalNameRule, response.Rule)
	cfg, err := config.Load(h.updates.configFile)
	require.NoError(t, err)
	require.Equal(t, &originalNameRule, savedNameOverride(cfg, "aa6sc"))
	require.Equal(t, &originalNameRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
	require.Equal(t, &originalNameRule, savedNameOverride(h.updates.deps.CoreDeps.GetConfig(), "aa6sc"))

	reversed := originalNameRule
	reversed.FirstName, reversed.LastName = reversed.LastName, reversed.FirstName
	w = nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, reversed, &originalNameRule))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = nameOverrideRequest(t, router, http.MethodGet, "aa6sc", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, &reversed, response.Rule)
	// Fresh runtime after restart sees the durable rule without the old snapshot.
	h.updates.rt.SetInitialConfigs(cfg.Clone(), nil)
	w = nameOverrideRequest(t, router, http.MethodGet, "aa6sc", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, &reversed, response.Rule)
}

func TestJavLibraryNameOverrides_StrictRequest(t *testing.T) {
	tests := []struct {
		name, body string
		status     int
	}{
		{"missing expected", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}`, 400},
		{"missing source", `{"first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`, 400},
		{"unknown field", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"enabled":true}`, 400},
		{"unknown nested field", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","secret":"x"}}`, 400},
		{"invalid expected type", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":false}`, 400},
		{"empty expected", `{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{}}`, 400},
		{"null", `null`, 400},
		{"array", `[]`, 400},
		{"malformed", `{`, 400},
		{"trailing json", nameOverrideBody(t, originalNameRule, nil) + `{}`, 400},
		{"oversized", strings.Repeat(" ", nameOverrideBodyLimit) + nameOverrideBody(t, originalNameRule, nil), 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			before, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", tt.body)
			require.Equal(t, tt.status, w.Code, w.Body.String())
			after, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Nil(t, savedNameOverride(h.updates.deps.CoreDeps.GetConfig(), "aa6sc"))
		})
	}
}

func TestJavLibraryNameOverrides_Validation(t *testing.T) {
	for _, id := range []string{"aa-6sc", "aa_6sc", "a.b", strings.Repeat("x", 65), "%20", "%E6%97%A5"} {
		t.Run("id "+id, func(t *testing.T) {
			_, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				w := nameOverrideRequest(t, router, method, id, nameOverrideBody(t, originalNameRule, nil))
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			}
		})
	}
	rules := []scraperconfig.ActressNameOverride{
		{SourceName: "水卜 さくら", FirstName: "さくら", LastName: "水卜"},
		{SourceName: "Tiara", FirstName: "Tiara"},
		{SourceName: "Tia ra", FirstName: "Tia", LastName: "Other"},
		{SourceName: "Yorimoto Shiori", FirstName: "shiori", LastName: "Yorimoto"},
		{SourceName: "Yorimoto Shiori", FirstName: " ", LastName: "Yorimoto"},
		{SourceName: "Yori\x00moto Shiori", FirstName: "Shiori", LastName: "Yori\x00moto"},
		{SourceName: strings.Repeat("x", nameOverrideFieldLimit) + " Shiori", FirstName: "Shiori", LastName: strings.Repeat("x", nameOverrideFieldLimit)},
	}
	for _, rule := range rules {
		t.Run(rule.SourceName, func(t *testing.T) {
			h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, rule, nil))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Nil(t, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
		})
	}
	for _, id := range []string{"A", strings.Repeat("9", 64)} {
		t.Run("valid id "+id, func(t *testing.T) {
			_, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			w := nameOverrideRequest(t, router, http.MethodPut, id, nameOverrideBody(t, originalNameRule, nil))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		})
	}
}

func TestJavLibraryNameOverrides_StaleAndConcurrentWrites(t *testing.T) {
	h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
	body := nameOverrideBody(t, originalNameRule, nil)
	start := make(chan struct{})
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := performRequest(router, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(body))
			statuses <- w.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)
	got := []int{}
	for code := range statuses {
		got = append(got, code)
	}
	require.ElementsMatch(t, []int{http.StatusOK, http.StatusConflict}, got)
	stale := originalNameRule
	stale.SourceName = "Shiori Yorimoto" // Same field split but a different source guard.
	w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, originalNameRule, &stale))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = nameOverrideRequest(t, router, http.MethodPut, "missing", nameOverrideBody(t, originalNameRule, &originalNameRule))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, &originalNameRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
}

func TestJavLibraryNameOverrides_ConcurrentDifferentRulesPreserved(t *testing.T) {
	h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
	body := nameOverrideBody(t, originalNameRule, nil)
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for _, id := range []string{"first", "second"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := performRequest(router, http.MethodPut, nameOverrideURL+id, strings.NewReader(body))
			statuses <- w.Code
		}()
	}
	wg.Wait()
	close(statuses)
	for code := range statuses {
		require.Equal(t, http.StatusOK, code)
	}
	saved, err := config.Load(h.updates.configFile)
	require.NoError(t, err)
	require.Equal(t, &originalNameRule, savedNameOverride(saved, "first"))
	require.Equal(t, &originalNameRule, savedNameOverride(saved, "second"))
}

func TestJavLibraryNameOverrides_FailureRollbackAndSafeErrors(t *testing.T) {
	for _, failure := range []string{"persist", "reload", "validation", "rollback"} {
		t.Run(failure, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			h, router := nameOverrideFixture(t, cfg)
			originalBytes, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			save := h.updates.saveSparse
			saves, reloads := 0, 0
			secretError := errors.New("private-password /private/config.yaml")
			h.updates.saveSparse = func(cfg *config.Config, path string, ctx config.SparseSaveContext) error {
				saves++
				if failure == "persist" || (failure == "rollback" && saves == 2) {
					return secretError
				}
				return save(cfg, path, ctx)
			}
			h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { reloads++; return secretError }
			if failure == "validation" {
				h.updates.finalize = func(*config.ScrapersConfig, models.ScraperConfigResolverInterface) error { return secretError }
			}
			w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, originalNameRule, nil))
			status := http.StatusInternalServerError
			if failure == "validation" {
				status = http.StatusBadRequest
			}
			require.Equal(t, status, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "private-password")
			require.NotContains(t, w.Body.String(), "/private/config.yaml")
			require.Nil(t, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
			require.Nil(t, savedNameOverride(h.updates.deps.CoreDeps.GetConfig(), "aa6sc"))
			switch failure {
			case "persist", "validation":
				require.Zero(t, reloads)
				after, err := os.ReadFile(h.updates.configFile)
				require.NoError(t, err)
				require.Equal(t, originalBytes, after)
			case "reload":
				require.Equal(t, 2, saves)
				require.Equal(t, 1, reloads)
				disk, err := config.Load(h.updates.configFile)
				require.NoError(t, err)
				require.Nil(t, savedNameOverride(disk, "aa6sc"))
				require.Contains(t, w.Body.String(), "NAME_OVERRIDE_RELOAD_FAILED")
			case "rollback":
				require.Equal(t, 2, saves)
				require.Contains(t, w.Body.String(), "NAME_OVERRIDE_ROLLBACK_FAILED")
			}
		})
	}
}

func TestJavLibraryNameOverrides_ReadFailureAndBodyReadFailure(t *testing.T) {
	h, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
	h.updates.rt.SetInitialConfigs(h.updates.deps.CoreDeps.GetConfig(), nil)
	h.updates.configFile = t.TempDir() // A directory cannot be read as YAML.
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := nameOverrideRequest(t, router, method, "aa6sc", nameOverrideBody(t, originalNameRule, nil))
		require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
		require.NotContains(t, w.Body.String(), h.updates.configFile)
	}
	w := performRequest(router, http.MethodPut, nameOverrideURL+"aa6sc", &failedNameOverrideBody{})
	require.Equal(t, http.StatusBadRequest, w.Code)
}

type failedNameOverrideBody struct{}

func (*failedNameOverrideBody) Read([]byte) (int, error) {
	return 0, errors.New("private read failure")
}

// Covers real reload/config publication plus the real parser over loopback HTTP.
// Network destination injection is test-only; production network wiring and
// allowed-host validation remain unchanged.
func TestJavLibraryNameOverrides_ReloadsActiveScraper(t *testing.T) {
	var requests atomic.Int32
	var unexpected atomic.Bool
	var fixture *httptest.Server
	fixture = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Host != fixture.Listener.Addr().String() || r.Method != http.MethodGet || r.URL.IsAbs() || r.URL.Path != "/en/vl_searchbyid.php" || r.URL.Query().Get("keyword") != "TEST-001" {
			unexpected.Store(true)
			http.Error(w, "unexpected request, including performer-profile fetch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>TEST-001 Fixture - JAVLibrary</title></head><body><div id="video_info"></div><span class="star"><a href="vl_star.php?s=aa6sc">Yorimoto Shiori</a></span></body></html>`))
	}))
	fixture.Start()
	t.Cleanup(fixture.Close)
	cfg := config.DefaultConfig(nil, nil)
	require.NoError(t, json.Unmarshal([]byte(`{"scrapers":{"priority":["javlibrary"],"javlibrary":{"enabled":true,"language":"en","base_url":"http://www.javlibrary.com","rate_limit":0,"retry_count":0,"timeout":2}}}`), cfg))
	h, router := nameOverrideFixture(t, cfg)
	h.updates.reload = reloadComponents
	w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", nameOverrideBody(t, originalNameRule, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkScrape := func() {
		t.Helper()
		registry := h.updates.deps.CoreDeps.GetRegistry()
		loaded, ok := registry.GetInstance("javlibrary")
		require.True(t, ok)
		require.Equal(t, originalNameRule, loaded.Config().ActressNameOverrides["aa6sc"])
		// Keep the real configuration validation and reload above. At the
		// existing constructor boundary, copy the published scraper settings
		// and point only the HTTP destination at this loopback fixture. A local
		// proxy is insufficient: the offline guard rejects external ultimate
		// URLs before proxy selection, even when no upstream would be contacted.
		settings := loaded.Config().Clone()
		settings.BaseURL = fixture.URL
		constructor, ok := registry.GetScraperConstructor("javlibrary")
		require.True(t, ok)
		instance, err := constructor(scraperutil.ScraperDeps{Settings: settings})
		require.NoError(t, err)
		registry.RegisterInstance(instance)
		require.NoError(t, loaded.Close())
		require.Equal(t, originalNameRule, instance.Config().ActressNameOverrides["aa6sc"])
		result, err := instance.Search(t.Context(), "TEST-001")
		require.NoError(t, err)
		require.Equal(t, []models.ActressInfo{{FirstName: "Shiori", LastName: "Yorimoto"}}, result.Actresses)
		require.Equal(t, []models.CastNameProvenance{{Source: "javlibrary", SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", State: models.CastNameUserCorrected}}, result.CastNameProvenance)
		// Own each generation, including the old registry replaced below.
		instances := h.updates.deps.CoreDeps.GetRegistry().GetAllInstances()
		t.Cleanup(func() {
			for _, s := range instances {
				_ = s.Close()
			}
		})
	}
	checkScrape()
	// Rebuild directly from the saved file, as on restart, not the live config.
	disk, err := config.Load(h.updates.configFile)
	require.NoError(t, err)
	require.Equal(t, &originalNameRule, savedNameOverride(disk, "aa6sc"))
	require.NoError(t, h.updates.rt.ReloadConfig(disk))
	checkScrape()
	require.False(t, unexpected.Load(), "no performer-profile or other requests")
	require.EqualValues(t, 2, requests.Load(), "exactly one detail request per scrape")
}

func TestJavLibraryNameOverrides_RejectsDuplicateFields(t *testing.T) {
	for _, body := range []string{
		`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"expected_rule":null}`,
		`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","source_name":"Shiori Yorimoto","first_name":"Shiori","last_name":"Yorimoto"}}`,
	} {
		_, router := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		w := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", body)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
}

func TestJavLibraryNameOverrides_DecodeFailuresPreservePublishedRule(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		message string
	}{
		{
			name:    "recognized field has wrong value type",
			body:    `{"source_name":42,"first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}}`,
			message: "Invalid name correction format",
		},
		{
			name:    "recognized field has truncated value",
			body:    `{"source_name":"Yorimoto Shiori","first_name":`,
			message: "Provide source_name, first_name, last_name and explicit expected_rule only",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
				"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": originalNameRule}},
			}
			h, router := nameOverrideFixture(t, cfg)
			before, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			beforeSnapshot := h.updates.rt.DiskConfigSnapshot().Clone()
			beforeRuntime := h.updates.deps.CoreDeps.GetConfig().Clone()

			response := nameOverrideRequest(t, router, http.MethodPut, "aa6sc", tc.body)
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), "NAME_OVERRIDE_INVALID")
			require.Contains(t, response.Body.String(), tc.message)
			after, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			require.Equal(t, before, after, "malformed requests must not rewrite even unrelated settings")
			require.Equal(t, beforeSnapshot, h.updates.rt.DiskConfigSnapshot())
			require.Equal(t, beforeRuntime, h.updates.deps.CoreDeps.GetConfig())

			response = nameOverrideRequest(t, router, http.MethodGet, "aa6sc", "")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.JSONEq(t, `{"rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}}`, response.Body.String())
		})
	}
}

func TestJavLibraryNameOverrides_VerifiesExactTargetRuleOnDisk(t *testing.T) {
	for _, change := range []string{"split", "source guard", "removed", "malformed", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": originalNameRule}}}
			h, router := nameOverrideFixture(t, cfg)
			disk := cfg.Clone()
			changed := originalNameRule
			switch change {
			case "split":
				changed.FirstName, changed.LastName = changed.LastName, changed.FirstName
				disk.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = changed
				require.NoError(t, config.Save(disk, h.updates.configFile))
			case "source guard":
				// Whitespace-equivalent labels are still distinct full CAS values.
				changed.SourceName = " Yorimoto Shiori "
				disk.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = changed
				require.NoError(t, config.Save(disk, h.updates.configFile))
			case "removed":
				require.NoError(t, os.Remove(h.updates.configFile))
			case "malformed":
				require.NoError(t, os.WriteFile(h.updates.configFile, []byte("private: [invalid yaml"), 0600))
			case "unreadable":
				h.updates.configFile = t.TempDir()
			}
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				response := nameOverrideRequest(t, router, method, "aa6sc", nameOverrideBody(t, originalNameRule, &originalNameRule))
				require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
				require.NotContains(t, response.Body.String(), "private")
				require.NotContains(t, response.Body.String(), h.updates.configFile)
			}
			require.Equal(t, &originalNameRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
			require.Equal(t, &originalNameRule, savedNameOverride(h.updates.deps.CoreDeps.GetConfig(), "aa6sc"))
		})
	}
}
