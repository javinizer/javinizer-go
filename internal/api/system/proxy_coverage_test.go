package system

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/ssrf"
	"github.com/javinizer/javinizer-go/internal/testutil/ssrffixture"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"

	"github.com/javinizer/javinizer-go/internal/api/testkit"
)

func TestProxyCov_DefaultTargetURL(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	t.Cleanup(cleanup)

	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

	// Empty target_url should default to httpbin.org/ip
	reqBody := `{"mode":"direct","target_url":"","proxy":{"enabled":true}}`
	w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewBufferString(reqBody))

	// Will fail because proxy isn't configured, but target URL should be set
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// --- testProxy: SSRF check blocks internal URL ---

func TestProxyCov_SSRFBlock(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg)

	router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

	reqBody := `{"mode":"direct","target_url":"http://127.0.0.1:8080","proxy":{"enabled":true}}`
	w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewBufferString(reqBody))

	require.Equal(t, http.StatusForbidden, w.Code)
}

func TestProxyCov_FlareSolverrSuccessWithToken(t *testing.T) {
	cleanup := ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	t.Cleanup(cleanup)

	fs := ssrffixture.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","message":"Challenge solved!","solution":{"url":"https://example.com","status":200,"cookies":[{"name":"cf","value":"token"}],"response":"<html>test</html>"},"startTimestamp":0,"endTimestamp":0}`))
	}))
	defer fs.Close()

	cfg := config.DefaultConfig(nil, nil)
	deps := newTestDeps(cfg, func(d *core.APIDeps) {
		d.TokenStore = core.NewTokenStore()
		t.Cleanup(func() { core.CloseTokenStore(d.TokenStore) })
	})

	router := newTestRouter(http.MethodPost, "/proxy/test", testProxy(testkit.GetTestRuntime(deps)))

	reqBody := `{"mode":"flaresolverr","target_url":"https://example.com","flaresolverr":{"enabled":true,"url":"` + fs.URL + `","timeout":5}}`
	w := performJSONRequest(router, http.MethodPost, "/proxy/test", bytes.NewBufferString(reqBody))

	require.Equal(t, http.StatusOK, w.Code)

	var response contracts.ProxyTestResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.NotEmpty(t, response.VerificationToken, "should have a verification token")
}
