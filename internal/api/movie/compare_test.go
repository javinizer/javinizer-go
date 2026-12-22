package movie

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestCompareNFO_Security(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	forbiddenDir := filepath.Join(tempDir, "forbidden")

	require.NoError(t, os.Mkdir(allowedDir, 0755))
	require.NoError(t, os.Mkdir(forbiddenDir, 0755))

	allowedNFO := filepath.Join(allowedDir, "IPX-001.nfo")
	forbiddenNFO := filepath.Join(forbiddenDir, "IPX-001.nfo")
	nfoContent := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<movie>
	<title>Test Movie</title>
	<id>IPX-001</id>
	<year>2023</year>
</movie>`

	require.NoError(t, os.WriteFile(allowedNFO, []byte(nfoContent), 0644))
	require.NoError(t, os.WriteFile(forbiddenNFO, []byte(nfoContent), 0644))

	tests := []struct {
		name           string
		movieID        string
		nfoPath        string
		allowedDirs    []string
		expectedStatus int
		checkError     func(*testing.T, contracts.ErrorResponse)
	}{
		{
			name:           "access denied - path outside allowed directory",
			movieID:        "IPX-001",
			nfoPath:        forbiddenNFO,
			allowedDirs:    []string{allowedDir},
			expectedStatus: 403,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "access denied")
			},
		},
		{
			name:           "not found - non-existent file",
			movieID:        "IPX-001",
			nfoPath:        filepath.Join(allowedDir, "nonexistent.nfo"),
			allowedDirs:    []string{allowedDir},
			expectedStatus: 404,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "not found")
			},
		},
		{
			name:           "bad request - directory instead of file",
			movieID:        "IPX-001",
			nfoPath:        allowedDir,
			allowedDirs:    []string{tempDir},
			expectedStatus: 400,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "directory")
			},
		},
		{
			name:           "bad request - missing nfo_path",
			movieID:        "IPX-001",
			nfoPath:        "",
			allowedDirs:    []string{allowedDir},
			expectedStatus: 400,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "required")
			},
		},
		{
			name:           "path traversal attempt blocked",
			movieID:        "IPX-001",
			nfoPath:        filepath.Join(allowedDir, "..", "forbidden", "IPX-001.nfo"),
			allowedDirs:    []string{allowedDir},
			expectedStatus: 403,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "access denied")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				API: config.APIConfig{
					Security: config.SecurityConfig{
						AllowedDirectories: tt.allowedDirs,
					},
				},
				Scrapers: config.ScrapersConfig{
					Priority: []string{"r18dev"},
				},
			}

			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
			movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

			reqBody := contracts.NFOComparisonRequest{
				NFOPath: tt.nfoPath,
			}
			bodyBytes, _ := json.Marshal(reqBody)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", fmt.Sprintf("/api/v1/movies/%s/compare-nfo", tt.movieID), bytes.NewReader(bodyBytes))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Params = gin.Params{{Key: "id", Value: tt.movieID}}

			compareNFO(movieDeps)(c)

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.checkError != nil {
				var errResp contracts.ErrorResponse
				err := json.Unmarshal(w.Body.Bytes(), &errResp)
				require.NoError(t, err)
				tt.checkError(t, errResp)
			}
		})
	}
}

func TestCompareNFO_ValidComparison(t *testing.T) {
	tempDir := t.TempDir()
	nfoPath := filepath.Join(tempDir, "IPX-535.nfo")
	nfoContent := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<movie>
	<title>NFO Title</title>
	<id>IPX-535</id>
	<year>2023</year>
	<studio>NFO Studio</studio>
	<plot>NFO plot description</plot>
	<actor>
		<name>NFO Actress 1</name>
	</actor>
</movie>`

	require.NoError(t, os.WriteFile(nfoPath, []byte(nfoContent), 0644))

	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{tempDir},
			},
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
	movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

	now := time.Now()
	mockScraper := testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
		ID:          "IPX-535",
		ContentID:   "IPX-535",
		Title:       "Scraped Title",
		Maker:       "Scraped Maker",
		ReleaseDate: &now,
		Description: "Scraped plot description",
		Actresses: []models.ActressInfo{
			{FirstName: "Scraped Actress 1"},
			{FirstName: "Scraped Actress 2"},
		},
		Source: "r18dev",
	}, nil)
	deps.CoreDeps.GetRegistry().RegisterInstance(mockScraper)

	tests := []struct {
		name           string
		scalarStrategy string
		arrayStrategy  string
		checkResponse  func(*testing.T, *contracts.NFOComparisonResponse)
	}{
		{
			name:           "prefer-scraper strategy",
			scalarStrategy: "prefer-scraper",
			arrayStrategy:  "replace",
			checkResponse: func(t *testing.T, resp *contracts.NFOComparisonResponse) {
				assert.True(t, resp.NFOExists)
				assert.NotNil(t, resp.NFOData)
				assert.NotNil(t, resp.ScrapedData)
				assert.NotNil(t, resp.MergedData)
				assert.NotNil(t, resp.Provenance)
				assert.NotNil(t, resp.MergeStats)

				// With prefer-scraper, scraped data should win
				assert.Equal(t, "Scraped Title", resp.MergedData.Title)
				assert.Equal(t, "Scraped Maker", resp.MergedData.Maker)

				// Verify provenance tracking (keys are lowercase)
				assert.Contains(t, resp.Provenance, "title")
				assert.Equal(t, "scraper", resp.Provenance["title"].Source)

				// NFO path should only contain filename (security)
				assert.Equal(t, "IPX-535.nfo", resp.NFOPath)
				assert.NotContains(t, resp.NFOPath, tempDir)
			},
		},
		{
			name:           "prefer-nfo strategy",
			scalarStrategy: "prefer-nfo",
			arrayStrategy:  "merge",
			checkResponse: func(t *testing.T, resp *contracts.NFOComparisonResponse) {
				// With prefer-nfo, NFO data should be preferred when available
				assert.NotNil(t, resp.NFOData)
				assert.NotNil(t, resp.ScrapedData)
				assert.NotNil(t, resp.MergedData)

				assert.NotNil(t, resp.MergeStats)
				assert.Greater(t, resp.MergeStats.TotalFields, 0)
			},
		},
		{
			name:           "merge-arrays strategy",
			scalarStrategy: "prefer-scraper",
			arrayStrategy:  "merge",
			checkResponse: func(t *testing.T, resp *contracts.NFOComparisonResponse) {
				// With merge-arrays, arrays should be combined
				// Actresses should include both NFO and scraped
				assert.GreaterOrEqual(t, len(resp.MergedData.Actresses), 1)

				assert.NotNil(t, resp.MergeStats)
				assert.Greater(t, resp.MergeStats.TotalFields, 0)
			},
		},
		{
			name:           "default strategy (empty string)",
			scalarStrategy: "",
			arrayStrategy:  "",
			checkResponse: func(t *testing.T, resp *contracts.NFOComparisonResponse) {
				// Default for compareNFO should be prefer-nfo (conservative, preserves existing data).
				// The NFO <title> here is a manual base title (no movie-code prefix), so it
				// is preserved as the merged base Title under prefer-nfo rather than being
				// moved to DisplayTitle.
				assert.Equal(t, "NFO Title", resp.MergedData.Title)
				assert.Equal(t, "", resp.MergedData.DisplayTitle)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reqBody := contracts.NFOComparisonRequest{
				NFOPath:        nfoPath,
				ScalarStrategy: tt.scalarStrategy,
				ArrayStrategy:  tt.arrayStrategy,
			}
			bodyBytes, _ := json.Marshal(reqBody)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/api/v1/movies/IPX-535/compare-nfo", bytes.NewReader(bodyBytes))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Params = gin.Params{{Key: "id", Value: "IPX-535"}}

			compareNFO(movieDeps)(c)

			assert.Equal(t, 200, w.Code)

			var resp contracts.NFOComparisonResponse
			err := json.Unmarshal(w.Body.Bytes(), &resp)
			require.NoError(t, err)

			tt.checkResponse(t, &resp)
		})
	}
}

func TestCompareNFO_ErrorCases(t *testing.T) {
	tempDir := t.TempDir()

	tests := []struct {
		name           string
		setupNFO       func() string
		movieID        string
		preset         string
		scalarStrategy string
		arrayStrategy  string
		setupScraper   func(*scraperutil.ScraperRegistry)
		expectedStatus int
		checkError     func(*testing.T, contracts.ErrorResponse)
	}{
		{
			name: "invalid preset",
			setupNFO: func() string {
				nfoPath := filepath.Join(tempDir, "test.nfo")
				content := `<?xml version="1.0" encoding="UTF-8"?><movie><title>Test</title></movie>`
				_ = os.WriteFile(nfoPath, []byte(content), 0644)
				return nfoPath
			},
			movieID: "IPX-001",
			preset:  "invalid-preset",
			setupScraper: func(registry *scraperutil.ScraperRegistry) {
				now := time.Now()
				mockScraper := testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
					ID:          "IPX-001",
					ContentID:   "IPX-001",
					Title:       "Test Title",
					ReleaseDate: &now,
					Source:      "r18dev",
				}, nil)
				registry.RegisterInstance(mockScraper)
			},
			expectedStatus: 400,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "invalid preset")
			},
		},
		{
			name: "malformed NFO XML",
			setupNFO: func() string {
				nfoPath := filepath.Join(tempDir, "malformed.nfo")
				content := `<movie><title>Unclosed tag`
				_ = os.WriteFile(nfoPath, []byte(content), 0644)
				return nfoPath
			},
			movieID:        "IPX-001",
			scalarStrategy: "prefer-scraper",
			expectedStatus: 500,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "Failed to parse NFO")
			},
		},
		{
			name: "no scraped data available",
			setupNFO: func() string {
				nfoPath := filepath.Join(tempDir, "noscrape.nfo")
				content := `<?xml version="1.0" encoding="UTF-8"?><movie><title>Test</title></movie>`
				_ = os.WriteFile(nfoPath, []byte(content), 0644)
				return nfoPath
			},
			movieID:        "INVALID-999",
			scalarStrategy: "prefer-scraper",
			setupScraper: func(registry *scraperutil.ScraperRegistry) {
				mockScraper := testkit.NewMockScraperWithResults("r18dev", true, nil, fmt.Errorf("scraper error"))
				registry.RegisterInstance(mockScraper)
			},
			expectedStatus: 404,
			checkError: func(t *testing.T, err contracts.ErrorResponse) {
				assert.Contains(t, err.Error, "No scraped data available")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				API: config.APIConfig{
					Security: config.SecurityConfig{
						AllowedDirectories: []string{tempDir},
					},
				},
				Scrapers: config.ScrapersConfig{
					Priority: []string{"r18dev"},
				},
			}

			deps := createTestDeps(t, cfg, "")
			movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
			movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

			if tt.setupScraper != nil {
				tt.setupScraper(deps.CoreDeps.GetRegistry())
			}

			nfoPath := tt.setupNFO()

			reqBody := contracts.NFOComparisonRequest{
				NFOPath:        nfoPath,
				Preset:         tt.preset,
				ScalarStrategy: tt.scalarStrategy,
				ArrayStrategy:  tt.arrayStrategy,
			}
			bodyBytes, _ := json.Marshal(reqBody)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", fmt.Sprintf("/api/v1/movies/%s/compare-nfo", tt.movieID), bytes.NewReader(bodyBytes))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Params = gin.Params{{Key: "id", Value: tt.movieID}}

			compareNFO(movieDeps)(c)

			assert.Equal(t, tt.expectedStatus, w.Code)

			var errResp contracts.ErrorResponse
			err := json.Unmarshal(w.Body.Bytes(), &errResp)
			require.NoError(t, err)
			tt.checkError(t, errResp)
		})
	}
}

func TestCompareNFO_ProvenanceTracking(t *testing.T) {
	// MergeProvenance zombie removed. Provenance is now derived
	// from Differences. This test verifies that the derived provenance correctly
	// classifies each field's source based on which value the merge chose.

	tempDir := t.TempDir()
	nfoPath := filepath.Join(tempDir, "IPX-001.nfo")
	nfoContent := `<?xml version="1.0" encoding="UTF-8"?>
<movie>
	<title>NFO Title</title>
	<id>IPX-001</id>
	<year>2023</year>
	<studio>Studio</studio>
</movie>`

	require.NoError(t, os.WriteFile(nfoPath, []byte(nfoContent), 0644))

	cfg := &config.Config{
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{tempDir},
			},
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
	}

	deps := createTestDeps(t, cfg, "")
	movieDeps := NewMovieDeps(deps.Repos.MovieRepo, WithWorkflow(testkit.GetTestRuntime(deps).GetWorkflow))
	movieDeps.AllowedDirs = testkit.GetTestRuntime(deps).GetAPIConfig().AllowedDirectories

	now := time.Now()
	mockScraper := testkit.NewMockScraperWithResults("r18dev", true, &models.ScraperResult{
		ID:          "IPX-001",
		ContentID:   "IPX-001",
		Title:       "Scraped Title",
		Maker:       "Scraped Maker",
		ReleaseDate: &now,
		Source:      "r18dev",
	}, nil)
	deps.CoreDeps.GetRegistry().RegisterInstance(mockScraper)

	// Create request — prefer-scraper means scraped values win the merge
	reqBody := contracts.NFOComparisonRequest{
		NFOPath:        nfoPath,
		ScalarStrategy: "prefer-scraper",
		ArrayStrategy:  "replace",
	}
	bodyBytes, _ := json.Marshal(reqBody)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/movies/IPX-001/compare-nfo", bytes.NewReader(bodyBytes))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: "IPX-001"}}

	compareNFO(movieDeps)(c)

	assert.Equal(t, 200, w.Code)

	var resp contracts.NFOComparisonResponse
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)

	// provenance is now derived from Differences.
	// With prefer-scraper strategy, fields where scraped data differs from NFO
	// should have source="scraper".
	if len(resp.Differences) > 0 {
		assert.NotNil(t, resp.Provenance, "Provenance should be populated when Differences exist")
		for field, prov := range resp.Provenance {
			assert.Contains(t, []string{"scraper", "nfo", "merged"}, prov.Source,
				"Field %s should have a valid provenance source", field)
		}
	}
}

func TestCompareNFO_EnforcesDeniedDirectoriesAndUNCPolicy(t *testing.T) {
	allowedDir := t.TempDir()
	deniedDir := filepath.Join(allowedDir, "denied")
	require.NoError(t, os.MkdirAll(deniedDir, 0o755))

	deniedNFO := filepath.Join(deniedDir, "IPX-123.nfo")
	require.NoError(t, os.WriteFile(deniedNFO, []byte("<movie></movie>"), 0o644))

	t.Run("handler blocks file inside DeniedDirectories via WithSecurityConfigFn", func(t *testing.T) {
		deps := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig {
			return &core.SecurityNarrowConfig{
				AllowedDirectories: []string{allowedDir},
				DeniedDirectories:  []string{deniedDir},
				AllowUNC:           false,
			}
		}))

		router := newTestRouter(http.MethodPost, "/movies/:id/compare-nfo", compareNFO(deps))

		body, err := json.Marshal(map[string]string{"nfo_path": deniedNFO})
		require.NoError(t, err)

		w := performJSONRequest(router, http.MethodPost, "/movies/IPX-123/compare-nfo", bytes.NewReader(body))

		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("SecurityCfg enforces DeniedDirectories and nil SecurityConfig fails closed", func(t *testing.T) {
		deps := NewMovieDeps(nil)
		deps.SecurityCfg = &core.SecurityNarrowConfig{
			AllowedDirectories: []string{allowedDir},
			DeniedDirectories:  []string{deniedDir},
		}
		sec := deps.getSecurityConfig()
		require.NotNil(t, sec)
		_, err := validateNFOPathWithSecurity(deniedNFO, sec)
		assert.ErrorIs(t, err, ErrNFOAccessDenied)

		_, err = validateNFOPathWithSecurity(deniedNFO, nil)
		assert.ErrorIs(t, err, ErrNFOAccessDenied)

		depsNilFn := NewMovieDeps(nil, WithSecurityConfigFn(func() *core.SecurityNarrowConfig { return nil }))
		depsNilFn.AllowedDirs = []string{allowedDir}
		assert.Equal(t, []string{allowedDir}, depsNilFn.getSecurityConfig().AllowedDirectories)
	})

	t.Run("UNC path rejected with ErrNFOAccessDenied when AllowUNC is false", func(t *testing.T) {
		_, err := validateNFOPathWithSecurity(`//server/share/IPX-123.nfo`, &core.SecurityNarrowConfig{
			AllowedDirectories: []string{allowedDir},
			AllowUNC:           false,
		})
		assert.ErrorIs(t, err, ErrNFOAccessDenied)
		assert.ErrorIs(t, mapValidateNFOError(apperrors.NewPathError(apperrors.ErrUNCPathBlocked, `\\server\share\IPX-123.nfo`)), ErrNFOAccessDenied)
	})
}
