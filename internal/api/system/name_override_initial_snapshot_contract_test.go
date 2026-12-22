package system_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/system"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperconfig"
)

func TestNameOverrideInitialSnapshotAllocatesAbsentMap(t *testing.T) {
	t.Cleanup(func() { logging.CloseLogger(); require.NoError(t, logging.InitLogger(nil)) })
	for _, k := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_LOG_DIR", "TRANSLATION_PROVIDER", "TRANSLATION_SOURCE_LANGUAGE", "TRANSLATION_TARGET_LANGUAGE", "OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL", "DEEPL_API_KEY", "GOOGLE_TRANSLATE_API_KEY", "OPENAI_COMPATIBLE_API_KEY", "ANTHROPIC_API_KEY", "METADATA_TRANSLATION_PROVIDER", "METADATA_TRANSLATION_SOURCE_LANGUAGE", "METADATA_TRANSLATION_TARGET_LANGUAGE", "METADATA_TRANSLATION_TIMEOUT_SECONDS", "METADATA_TRANSLATION_APPLY_TO_PRIMARY", "METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENAI_API_KEY", "runtime-only-secret")
	t.Setenv("LOG_LEVEL", "debug")
	for _, tc := range []struct {
		name   string
		absent bool
	}{{"nil map", true}, {"empty map control", false}} {
		t.Run(tc.name, func(t *testing.T) {
			root, disk := t.TempDir(), config.DefaultConfig(nil, nil)
			path := filepath.Join(root, "config.yaml")
			disk.Logging.Output, disk.Logging.Level, disk.Server.Port = "stdout", "warn", 9031
			disk.System.TempDir, disk.Database.DSN = filepath.Join(root, "scratch"), filepath.Join(root, "unused.db")
			disk.Metadata.R18DevDump.Enabled, disk.Metadata.R18DevDump.Path = false, filepath.Join(root, "unused-dump.db")
			disk.Metadata.Translation.OpenAI.APIKey = "disk-only-secret"
			if tc.absent {
				disk.Scrapers.Overrides = nil
			} else {
				disk.Scrapers.Overrides = map[string]*models.ScraperSettings{}
			}
			require.NoError(t, config.Save(disk, path))
			before, live := disk.Clone(), disk.Clone()
			config.ApplyEnvironmentOverrides(live)
			deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}, ConfigFile: path}
			rt := core.NewAPIRuntime(deps)
			rt.EnsureRuntime()
			t.Cleanup(func() { rt.Shutdown(); rt.GetRuntime().Shutdown(); require.NoError(t, deps.CoreDeps.Close()) })
			require.NoError(t, rt.ReloadConfig(live))
			rt.SetInitialConfigs(live, disk)
			if tc.absent {
				require.Nil(t, rt.DiskConfigSnapshot().Scrapers.Overrides)
			}
			initReg, router := deps.CoreDeps.GetRegistry(), gin.New()
			v1 := router.Group("/api/v1")
			system.RegisterRoutes(v1, v1, rt)
			rule := scraperconfig.ActressNameOverride{SourceName: "Yorimoto Shiori", FirstName: "Shiori", LastName: "Yorimoto"}
			doReq := func(method string, exp *scraperconfig.ActressNameOverride, next scraperconfig.ActressNameOverride) *httptest.ResponseRecorder {
				body, err := json.Marshal(system.JavLibraryNameOverrideRequest{SourceName: next.SourceName, FirstName: next.FirstName, LastName: next.LastName, ExpectedRule: exp})
				require.NoError(t, err)
				req := httptest.NewRequest(method, "/api/v1/scrapers/javlibrary/name-overrides/aa6sc", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			var resp system.JavLibraryNameOverrideResponse
			out := doReq(http.MethodPut, nil, rule)
			require.Equal(t, 200, out.Code, out.Body.String())
			require.NoError(t, json.Unmarshal(out.Body.Bytes(), &resp))
			require.Equal(t, &rule, resp.Rule)
			require.NotSame(t, initReg, deps.CoreDeps.GetRegistry())
			require.Equal(t, before, disk)
			loaded, err := config.Load(path)
			require.NoError(t, err)
			require.Equal(t, rule, loaded.Scrapers.Overrides["javlibrary"].ActressNameOverrides["aa6sc"])
			require.Equal(t, [2]string{"disk-only-secret", "warn"}, [2]string{loaded.Metadata.Translation.OpenAI.APIKey, loaded.Logging.Level})
			require.Equal(t, [2]string{"runtime-only-secret", "debug"}, [2]string{deps.CoreDeps.GetConfig().Metadata.Translation.OpenAI.APIKey, deps.CoreDeps.GetConfig().Logging.Level})
			persisted, _ := os.ReadFile(path)
			rev := rule
			rev.FirstName, rev.LastName = rule.LastName, rule.FirstName
			out = doReq(http.MethodPut, nil, rev)
			require.Equal(t, 409, out.Code)
			require.Contains(t, out.Body.String(), "NAME_OVERRIDE_CONFLICT")
			after, _ := os.ReadFile(path)
			require.Equal(t, persisted, after)
			require.Equal(t, 200, doReq(http.MethodPut, &rule, rev).Code)
			out = doReq(http.MethodGet, nil, rule)
			require.Equal(t, 200, out.Code)
			require.NoError(t, json.Unmarshal(out.Body.Bytes(), &resp))
			require.Equal(t, &rev, resp.Rule)
			require.NoFileExists(t, disk.Database.DSN)
			require.NoFileExists(t, disk.Metadata.R18DevDump.Path)
		})
	}
}
