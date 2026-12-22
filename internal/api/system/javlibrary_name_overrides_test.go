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

func nameOverrideFixture(t *testing.T, cfg *config.Config) (*javLibraryNameOverrides, *gin.Engine) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{Name: "javlibrary", Defaults: models.ScraperSettings{Enabled: false, Language: "en"}})
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}, ConfigFile: path}
	rt := core.NewAPIRuntime(deps)
	rt.EnsureRuntime()
	t.Cleanup(func() { rt.GetRuntime().Shutdown() })
	rt.SetInitialConfigs(cfg.Clone(), cfg)
	h := newJavLibraryNameOverrides(rt)
	h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { return nil }
	r := gin.New()
	r.GET(nameOverrideURL+":sourceID", h.get)
	r.PUT(nameOverrideURL+":sourceID", h.put)
	return h, r
}

func nameOverrideBody(t *testing.T, rule scraperconfig.ActressNameOverride, expected *scraperconfig.ActressNameOverride) string {
	t.Helper()
	return string(mustJSON(t, JavLibraryNameOverrideRequest{SourceName: rule.SourceName, FirstName: rule.FirstName, LastName: rule.LastName, ExpectedRule: expected}))
}

func TestJavLibraryNameOverrides_CRUDAndValidation(t *testing.T) {
	t.Run("create read replace", func(t *testing.T) {
		h, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		w := performJSONRequest(r, http.MethodGet, nameOverrideURL+"aa6sc", strings.NewReader(""))
		require.Equal(t, 200, w.Code)
		require.JSONEq(t, `{"rule":null}`, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))

		w = performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, nil)))
		require.Equal(t, 200, w.Code, w.Body.String())
		var resp JavLibraryNameOverrideResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, &originalNameRule, resp.Rule)
		cfg, err := config.Load(h.updates.configFile)
		require.NoError(t, err)
		require.Equal(t, &originalNameRule, savedNameOverride(cfg, "aa6sc"))
		require.Equal(t, &originalNameRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
		require.Equal(t, &originalNameRule, savedNameOverride(h.updates.deps.CoreDeps.GetConfig(), "aa6sc"))

		rev := originalNameRule
		rev.FirstName, rev.LastName = rev.LastName, rev.FirstName
		require.Equal(t, 200, performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, rev, &originalNameRule))).Code)
		h.updates.rt.SetInitialConfigs(cfg.Clone(), nil)
		w = performJSONRequest(r, http.MethodGet, nameOverrideURL+"aa6sc", strings.NewReader(""))
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, &rev, resp.Rule)
	})

	t.Run("strict request and duplicate fields", func(t *testing.T) {
		for _, tc := range []struct {
			body   string
			status int
		}{
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}`, 400},
			{`{"first_name":"Shiori","last_name":"Yorimoto","expected_rule":null}`, 400},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"enabled":true}`, 400},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","secret":"x"}}`, 400},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":false}`, 400},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{}}`, 400},
			{`null`, 400},
			{`[]`, 400},
			{`{`, 400},
			{nameOverrideBody(t, originalNameRule, nil) + `{}`, 400},
			{strings.Repeat(" ", nameOverrideBodyLimit) + nameOverrideBody(t, originalNameRule, nil), 413},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":null,"expected_rule":null}`, 400},
			{`{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","source_name":"Shiori Yorimoto","first_name":"Shiori","last_name":"Yorimoto"}}`, 400},
		} {
			h, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			before, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			w := performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(tc.body))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			after, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
		}
	})

	t.Run("id and rule validation", func(t *testing.T) {
		_, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		for _, id := range []string{"aa-6sc", "aa_6sc", "a.b", strings.Repeat("x", 65), "%20", "%E6%97%A5"} {
			for _, m := range []string{http.MethodGet, http.MethodPut} {
				require.Equal(t, 400, performJSONRequest(r, m, nameOverrideURL+id, strings.NewReader(nameOverrideBody(t, originalNameRule, nil))).Code)
			}
		}
		for _, rule := range []scraperconfig.ActressNameOverride{
			{SourceName: "水卜 さくら", FirstName: "さくら", LastName: "水卜"},
			{SourceName: "Tiara", FirstName: "Tiara"},
			{SourceName: "Tia ra", FirstName: "Tia", LastName: "Other"},
			{SourceName: "Yorimoto Shiori", FirstName: "shiori", LastName: "Yorimoto"},
			{SourceName: "Yorimoto Shiori", FirstName: " ", LastName: "Yorimoto"},
			{SourceName: "Yori\x00moto Shiori", FirstName: "Shiori", LastName: "Yori\x00moto"},
			{SourceName: strings.Repeat("x", nameOverrideFieldLimit) + " Shiori", FirstName: "Shiori", LastName: strings.Repeat("x", nameOverrideFieldLimit)},
		} {
			require.Equal(t, 400, performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, rule, nil))).Code)
		}
		for _, id := range []string{"A", strings.Repeat("9", 64)} {
			_, rr := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
			require.Equal(t, 200, performJSONRequest(rr, http.MethodPut, nameOverrideURL+id, strings.NewReader(nameOverrideBody(t, originalNameRule, nil))).Code)
		}
	})

	t.Run("decode failures preserve published rule", func(t *testing.T) {
		for _, tc := range []struct{ body, msg string }{
			{`{"source_name":42,"first_name":"Shiori","last_name":"Yorimoto","expected_rule":{"source_name":"Yorimoto Shiori","first_name":"Shiori","last_name":"Yorimoto"}}`, "Invalid name correction format"},
			{`{"source_name":"Yorimoto Shiori","first_name":`, "Provide source_name, first_name, last_name and explicit expected_rule only"},
		} {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": originalNameRule}}}
			h, r := nameOverrideFixture(t, cfg)
			before, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			w := performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(tc.body))
			require.Equal(t, 400, w.Code)
			require.Contains(t, w.Body.String(), "NAME_OVERRIDE_INVALID")
			require.Contains(t, w.Body.String(), tc.msg)
			after, err := os.ReadFile(h.updates.configFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
		}
	})
}

func TestJavLibraryNameOverrides_ConcurrencyRollbackAndReload(t *testing.T) {
	t.Run("stale and concurrent writes", func(t *testing.T) {
		h, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		body := nameOverrideBody(t, originalNameRule, nil)
		start, statuses := make(chan struct{}), make(chan int, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				statuses <- performRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(body)).Code
			}()
		}
		close(start)
		wg.Wait()
		close(statuses)
		var got []int
		for s := range statuses {
			got = append(got, s)
		}
		require.ElementsMatch(t, []int{200, 409}, got)
		stale := originalNameRule
		stale.SourceName = "Shiori Yorimoto"
		require.Equal(t, 409, performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, &stale))).Code)
		require.Equal(t, 409, performJSONRequest(r, http.MethodPut, nameOverrideURL+"missing", strings.NewReader(nameOverrideBody(t, originalNameRule, &originalNameRule))).Code)
		require.Equal(t, &originalNameRule, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))

		h2, r2 := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		st2 := make(chan int, 2)
		for _, id := range []string{"first", "second"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st2 <- performRequest(r2, http.MethodPut, nameOverrideURL+id, strings.NewReader(body)).Code
			}()
		}
		wg.Wait()
		close(st2)
		for s := range st2 {
			require.Equal(t, 200, s)
		}
		saved, err := config.Load(h2.updates.configFile)
		require.NoError(t, err)
		require.Equal(t, &originalNameRule, savedNameOverride(saved, "first"))
		require.Equal(t, &originalNameRule, savedNameOverride(saved, "second"))
	})

	t.Run("failure rollback and safe errors", func(t *testing.T) {
		for _, failure := range []string{"persist", "reload", "validation", "rollback"} {
			t.Run(failure, func(t *testing.T) {
				h, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
				origBytes, err := os.ReadFile(h.updates.configFile)
				require.NoError(t, err)
				save := h.updates.saveSparse
				saves, reloads := 0, 0
				secretErr := errors.New("private-password /private/config.yaml")
				h.updates.saveSparse = func(c *config.Config, p string, ctx config.SparseSaveContext) error {
					saves++
					if failure == "persist" || (failure == "rollback" && saves == 2) {
						return secretErr
					}
					return save(c, p, ctx)
				}
				h.updates.reload = func(*core.APIRuntime, *core.APIDeps, *config.Config) error { reloads++; return secretErr }
				if failure == "validation" {
					h.updates.finalize = func(*config.ScrapersConfig, models.ScraperConfigResolverInterface) error { return secretErr }
				}
				w := performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, nil)))
				wantStatus := 500
				if failure == "validation" {
					wantStatus = 400
				}
				require.Equal(t, wantStatus, w.Code)
				require.NotContains(t, w.Body.String(), "private-password")
				require.NotContains(t, w.Body.String(), "/private/config.yaml")
				require.Nil(t, savedNameOverride(h.updates.rt.DiskConfigSnapshot(), "aa6sc"))
				switch failure {
				case "persist", "validation":
					require.Zero(t, reloads)
					after, _ := os.ReadFile(h.updates.configFile)
					require.Equal(t, origBytes, after)
				case "reload":
					require.Equal(t, 2, saves)
					require.Contains(t, w.Body.String(), "NAME_OVERRIDE_RELOAD_FAILED")
				case "rollback":
					require.Equal(t, 2, saves)
					require.Contains(t, w.Body.String(), "NAME_OVERRIDE_ROLLBACK_FAILED")
				}
			})
		}

		h, r := nameOverrideFixture(t, config.DefaultConfig(nil, nil))
		h.updates.rt.SetInitialConfigs(h.updates.deps.CoreDeps.GetConfig(), nil)
		h.updates.configFile = t.TempDir()
		for _, m := range []string{http.MethodGet, http.MethodPut} {
			w := performJSONRequest(r, m, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, nil)))
			require.Equal(t, 500, w.Code)
			require.Contains(t, w.Body.String(), "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
		}
		require.Equal(t, 400, performRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", &failedNameOverrideBody{}).Code)
	})

	t.Run("verifies exact target rule on disk", func(t *testing.T) {
		for _, change := range []string{"split", "source guard", "removed", "malformed", "unreadable"} {
			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"javlibrary": {ActressNameOverrides: scraperconfig.ActressNameOverrides{"aa6sc": originalNameRule}}}
			h, r := nameOverrideFixture(t, cfg)
			disk := cfg.Clone()
			ch := originalNameRule
			switch change {
			case "split":
				ch.FirstName, ch.LastName = ch.LastName, ch.FirstName
				disk.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = ch
				require.NoError(t, config.Save(disk, h.updates.configFile))
			case "source guard":
				ch.SourceName = " Yorimoto Shiori "
				disk.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"] = ch
				require.NoError(t, config.Save(disk, h.updates.configFile))
			case "removed":
				require.NoError(t, os.Remove(h.updates.configFile))
			case "malformed":
				require.NoError(t, os.WriteFile(h.updates.configFile, []byte("private: [invalid yaml"), 0600))
			case "unreadable":
				h.updates.configFile = t.TempDir()
			}
			for _, m := range []string{http.MethodGet, http.MethodPut} {
				w := performJSONRequest(r, m, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, &originalNameRule)))
				require.Equal(t, 500, w.Code)
				require.Contains(t, w.Body.String(), "NAME_OVERRIDE_CONFIG_UNAVAILABLE")
				require.NotContains(t, w.Body.String(), "private")
			}
		}
	})

	t.Run("reloads active scraper", func(t *testing.T) {
		var reqs atomic.Int32
		var unexpected atomic.Bool
		var fixture *httptest.Server
		fixture = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			if r.Host != fixture.Listener.Addr().String() || r.Method != http.MethodGet || r.URL.Path != "/en/vl_searchbyid.php" || r.URL.Query().Get("keyword") != "TEST-001" {
				unexpected.Store(true)
				http.Error(w, "unexpected", 400)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>TEST-001 Fixture - JAVLibrary</title></head><body><div id="video_info"></div><span class="star"><a href="vl_star.php?s=aa6sc">Yorimoto Shiori</a></span></body></html>`))
		}))
		fixture.Start()
		t.Cleanup(fixture.Close)
		cfg := config.DefaultConfig(nil, nil)
		require.NoError(t, json.Unmarshal([]byte(`{"scrapers":{"priority":["javlibrary"],"javlibrary":{"enabled":true,"language":"en","base_url":"http://www.javlibrary.com","rate_limit":0,"retry_count":0,"timeout":2}}}`), cfg))
		h, r := nameOverrideFixture(t, cfg)
		h.updates.reload = reloadComponents
		require.Equal(t, 200, performJSONRequest(r, http.MethodPut, nameOverrideURL+"aa6sc", strings.NewReader(nameOverrideBody(t, originalNameRule, nil))).Code)
		check := func() {
			t.Helper()
			reg := h.updates.deps.CoreDeps.GetRegistry()
			loaded, ok := reg.GetInstance("javlibrary")
			require.True(t, ok)
			settings := loaded.Config().Clone()
			settings.BaseURL = fixture.URL
			ctor, ok := reg.GetScraperConstructor("javlibrary")
			require.True(t, ok)
			inst, err := ctor(scraperutil.ScraperDeps{Settings: settings})
			require.NoError(t, err)
			reg.RegisterInstance(inst)
			require.NoError(t, loaded.Close())
			res, err := inst.Search(t.Context(), "TEST-001")
			require.NoError(t, err)
			require.Equal(t, []models.ActressInfo{{FirstName: "Shiori", LastName: "Yorimoto"}}, res.Actresses)
			require.Equal(t, []models.CastNameProvenance{{Source: "javlibrary", SourceID: "aa6sc", DisplayName: "Yorimoto Shiori", State: models.CastNameUserCorrected}}, res.CastNameProvenance)
			all := h.updates.deps.CoreDeps.GetRegistry().GetAllInstances()
			t.Cleanup(func() {
				for _, s := range all {
					_ = s.Close()
				}
			})
		}
		check()
		disk, err := config.Load(h.updates.configFile)
		require.NoError(t, err)
		require.NoError(t, h.updates.rt.ReloadConfig(disk))
		check()
		require.False(t, unexpected.Load())
		require.EqualValues(t, 2, reqs.Load())
	})
}

type failedNameOverrideBody struct{}

func (*failedNameOverrideBody) Read([]byte) (int, error) {
	return 0, errors.New("private read failure")
}
