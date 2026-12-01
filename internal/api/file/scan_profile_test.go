package file

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
)

func TestScanDirectory_WithProfileFileMatchingAndNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	scanDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(scanDir, "custom_tag_999.custom"), []byte("video"), 0600))

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{scanDir}
	cfg.Matching.Extensions = []string{".mp4"}
	cfg.Matching.RegexEnabled = false

	deps := testkit.CreateTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	exts := []string{".custom"}
	regexEnabled := true
	regexPattern := `(custom_tag_\d+)`
	m, err := profile.EncodeModel(&profile.Profile{
		ID:   "prof-scan",
		Slug: "custom-scan",
		Name: "Custom Scan",
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{
				Extensions:   &exts,
				RegexEnabled: &regexEnabled,
				RegexPattern: &regexPattern,
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), m))

	router := gin.New()
	router.POST("/scan", scanDirectory(rt))

	defBody, err := json.Marshal(contracts.ScanRequest{Path: scanDir})
	require.NoError(t, err)
	wDef := httptest.NewRecorder()
	reqDef := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(defBody))
	reqDef.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wDef, reqDef)
	require.Equal(t, http.StatusOK, wDef.Code, wDef.Body.String())
	var defResp contracts.ScanResponse
	require.NoError(t, json.Unmarshal(wDef.Body.Bytes(), &defResp))
	assert.Equal(t, 0, defResp.Count)

	profBody, err := json.Marshal(contracts.ScanRequest{Path: scanDir, ProfileID: "custom-scan"})
	require.NoError(t, err)
	wProf := httptest.NewRecorder()
	reqProf := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(profBody))
	reqProf.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wProf, reqProf)
	require.Equal(t, http.StatusOK, wProf.Code, wProf.Body.String())
	var profResp contracts.ScanResponse
	require.NoError(t, json.Unmarshal(wProf.Body.Bytes(), &profResp))
	require.Equal(t, 1, profResp.Count)
	assert.True(t, profResp.Files[0].Matched)
	assert.Equal(t, "CUSTOM_TAG_999", profResp.Files[0].MovieID)

	missingBody, err := json.Marshal(contracts.ScanRequest{Path: scanDir, ProfileID: "missing-profile"})
	require.NoError(t, err)
	wMissing := httptest.NewRecorder()
	reqMissing := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(missingBody))
	reqMissing.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wMissing, reqMissing)
	assert.Equal(t, http.StatusNotFound, wMissing.Code)

	require.NoError(t, deps.Repos.ProfileRepo.Create(context.Background(), &models.Profile{
		ID:        "prof-scan-corrupt",
		Slug:      "scan-corrupt",
		Name:      "Scan Corrupt",
		Overrides: "{bad",
	}))
	corruptBody, err := json.Marshal(contracts.ScanRequest{Path: scanDir, ProfileID: "scan-corrupt"})
	require.NoError(t, err)
	wCorrupt := httptest.NewRecorder()
	reqCorrupt := httptest.NewRequest(http.MethodPost, "/scan", bytes.NewReader(corruptBody))
	reqCorrupt.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wCorrupt, reqCorrupt)
	assert.Equal(t, http.StatusBadRequest, wCorrupt.Code)
}
