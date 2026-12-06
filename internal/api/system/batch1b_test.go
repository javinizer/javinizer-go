package system

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type blockingBodyReader struct {
	data    []byte
	offset  int
	reading chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingBodyReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		close(r.reading)
		<-r.release
	})
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	return n, nil
}

func TestConfigUpdateService_ScraperResolverConcurrentWithReload(t *testing.T) {
	var nilSvc ConfigUpdateService
	assert.Nil(t, nilSvc.scraperResolver())

	emptyCoreSvc := &ConfigUpdateService{deps: &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}}
	assert.Nil(t, emptyCoreSvc.scraperResolver())

	cfg := config.DefaultConfig(nil, nil)
	coreDeps := &commandutil.CoreDeps{}
	coreDeps.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	t.Cleanup(func() { _ = coreDeps.Close() })

	svc := &ConfigUpdateService{deps: &core.APIDeps{CoreDeps: coreDeps}}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			coreDeps.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			assert.NotNil(t, svc.scraperResolver())
		}
	}()
	wg.Wait()
}

func TestUpdateSecurityConfig_RejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, configFile))
	deps := createTestDeps(t, cfg, configFile)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)

	router := gin.New()
	router.PUT("/api/v1/config/security", updateSecurityConfig(rt))

	oversized := `{"allowed_directories":["` + strings.Repeat("a", maxSecurityConfigBodySize+1024) + `"],"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config/security", strings.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, configInvalidCode, resp.Code)
}

func TestUpdateConfig_RejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, configFile))
	deps := createTestDeps(t, cfg, configFile)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)

	router := gin.New()
	router.PUT("/api/v1/config", updateConfig(rt))

	oversized := append(append([]byte(`{"system":{"temp_dir":"`), bytes.Repeat([]byte("a"), maxConfigBodySize+1024)...), []byte(`"}}`)...)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	var resp contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, configInvalidCode, resp.Code)
}

func TestUpdateConfig_ReadsBodyBeforeAcquiringConfigLock(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, configFile))
	deps := createTestDeps(t, cfg, configFile)
	rt := core.NewAPIRuntime(deps)
	t.Cleanup(rt.Shutdown)
	rt.SetConfig(cfg)
	rt.EnsureRuntime()

	router := gin.New()
	router.PUT("/api/v1/config", updateConfig(rt))

	body := &blockingBodyReader{
		data:    []byte("{invalid json"),
		reading: make(chan struct{}),
		release: make(chan struct{}),
	}

	reqDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		reqDone <- w.Code
	}()

	select {
	case <-body.reading:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PUT /api/v1/config to begin reading body")
	}

	lockAcquired := make(chan struct{}, 1)
	go func() {
		rt.EnsureRuntime().WithConfigUpdateLock(func() {
			lockAcquired <- struct{}{}
		})
	}()

	select {
	case <-lockAcquired:
	case <-time.After(2 * time.Second):
		close(body.release)
		t.Fatal("config update lock was held while PUT /api/v1/config was reading request body")
	}

	close(body.release)
	assert.Equal(t, http.StatusBadRequest, <-reqDone)
}

func TestSystemHandlers_NilRuntimeInitializedSafely(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := config.DefaultConfig(nil, nil)
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, config.Save(cfg, configFile))
	deps := createTestDeps(t, cfg, configFile)

	t.Run("updateSecurityConfig with nil runtime", func(t *testing.T) {
		rt := core.NewAPIRuntime(deps)
		t.Cleanup(rt.Shutdown)
		rt.SetConfig(cfg)
		require.Nil(t, rt.GetRuntime())

		router := gin.New()
		router.PUT("/api/v1/config/security", updateSecurityConfig(rt))

		payload := `{"allowed_directories":[],"denied_directories":[],"allow_unc":false,"allowed_unc_servers":[]}`
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config/security", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.NotNil(t, rt.GetRuntime())
	})

	t.Run("javlibrary name overrides get with nil runtime", func(t *testing.T) {
		rt := core.NewAPIRuntime(deps)
		t.Cleanup(rt.Shutdown)
		rt.SetConfig(cfg)
		require.Nil(t, rt.GetRuntime())

		h := newJavLibraryNameOverrides(rt)
		router := gin.New()
		router.GET("/api/v1/scrapers/javlibrary/name-overrides/:sourceID", h.get)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/scrapers/javlibrary/name-overrides/abc123", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.NotNil(t, rt.GetRuntime())
	})
}
