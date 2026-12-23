package file_test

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

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	fileapi "github.com/javinizer/javinizer-go/internal/api/file"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestConfigureBrowseRootHasNoParentWithoutBroadeningScanAccess(t *testing.T) {
	owned := t.TempDir()
	denied, sentinel := filepath.Join(owned, "denied"), filepath.Join(owned, "sentinel")
	require.NoError(t, os.Mkdir(denied, 0o700))
	require.NoError(t, os.WriteFile(sentinel, []byte("preserved"), 0o600))
	beforeFile, err := os.Stat(sentinel)
	require.NoError(t, err)
	root := filepath.VolumeName(owned) + string(os.PathSeparator)
	rootInfo, err := os.Stat(root)
	require.NoError(t, err)
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir, cfg.API.Security.AllowedDirectories, cfg.API.Security.DeniedDirectories = filepath.Join(owned, "work"), []string{owned}, []string{denied}
	rt := testkit.GetTestRuntime(testkit.CreateTestDeps(t, cfg, ""))
	beforeConfig, err := json.Marshal(rt.Deps().CoreDeps.GetConfig())
	require.NoError(t, err)
	router := gin.New()
	g := router.Group("/api/v1")
	fileapi.RegisterRoutes(g, g, rt)
	browse := func(path, scope string) *httptest.ResponseRecorder {
		body, err := json.Marshal(contracts.BrowseRequest{Path: path, Scope: scope})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/browse", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 403, browse(root, "").Code)
	w := browse(root, "configure")
	require.Equal(t, 200, w.Code)
	var result contracts.BrowseResponse
	var env map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	require.Empty(t, result.ParentPath)
	require.NotContains(t, env, "parent_path")
	require.True(t, filepath.IsAbs(result.CurrentPath))
	require.Equal(t, result.CurrentPath, filepath.Dir(result.CurrentPath))
	actualRoot, err := os.Stat(result.CurrentPath)
	require.NoError(t, err)
	require.True(t, os.SameFile(rootInfo, actualRoot))
	require.Equal(t, 403, browse(denied, "configure").Code)
	if os.PathSeparator == '/' {
		require.Equal(t, 403, browse("/dev", "configure").Code)
	}
	afterConfig, err := json.Marshal(rt.Deps().CoreDeps.GetConfig())
	require.NoError(t, err)
	require.Equal(t, beforeConfig, afterConfig)
	afterFile, err := os.Stat(sentinel)
	require.NoError(t, err)
	require.True(t, os.SameFile(beforeFile, afterFile))
	data, err := os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "preserved", string(data))
}
