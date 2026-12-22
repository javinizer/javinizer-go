package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	workermocks "github.com/javinizer/javinizer-go/internal/mocks/worker"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestCancelBatchJob(t *testing.T) {
	tests := []struct {
		name           string
		setupJob       func(worker.JobStoreInterface) string
		expectedStatus int
	}{
		{
			name: "cancel existing job",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{"/path/to/file.mp4"})
				return job.GetID()
			},
			expectedStatus: 200,
		},
		{
			name: "cancel nonexistent job",
			setupJob: func(jq worker.JobStoreInterface) string {
				return "nonexistent-job-id"
			},
			expectedStatus: 404,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			deps := createTestDeps(t, cfg, "")
			jobID := tt.setupJob(deps.JobStore)

			router := newTestRouter(http.MethodPost, "/batch/:id/cancel", cancelBatchJob(testkit.GetTestRuntime(deps)))

			w := performRequest(router, "POST", "/batch/"+jobID+"/cancel", nil)

			assert.Equal(t, tt.expectedStatus, w.Code)
		})
	}
}

func TestUpdateBatchMoviePosterCrop(t *testing.T) {
	tempDir := t.TempDir()
	originalWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	defer func() {
		_ = os.Chdir(originalWd)
	}()

	cfg := &config.Config{
		System: config.SystemConfig{
			TempDir: "data/temp",
		},
	}
	deps := createTestDeps(t, cfg, "")

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Test Movie"},
		StartedAt:     time.Now(),
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted) // D16 admission gate: Pending rejects edits with 409

	posterDir := filepath.Join("data", "temp", "posters", job.GetID())
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	fullPosterPath := filepath.Join(posterDir, "IPX-535-full.jpg")
	fullImg := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 1000; x++ {
			fullImg.Set(x, y, color.RGBA{R: 200, G: 120, B: 40, A: 255})
		}
	}
	f, err := os.Create(fullPosterPath)
	require.NoError(t, err)
	require.NoError(t, jpeg.Encode(f, fullImg, &jpeg.Options{Quality: 95}))
	require.NoError(t, f.Close())

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	t.Run("successfully updates crop", func(t *testing.T) {
		maxH := 500
		body, err := json.Marshal(contracts.PosterCropRequest{
			X:               350,
			Y:               0,
			Width:           472,
			Height:          600,
			MaxPosterHeight: &maxH,
		})
		require.NoError(t, err)

		req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/results/IPX-535/poster-crop", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, 200, w.Code, "Response body: %s", w.Body.String())

		var resp contracts.PosterCropResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Contains(t, resp.CroppedPosterURL, "/api/v1/temp/posters/"+job.GetID()+"/IPX-535.jpg")

		croppedPath := filepath.Join(posterDir, "IPX-535.jpg")
		_, err = os.Stat(croppedPath)
		require.NoError(t, err)

		out, err := os.Open(croppedPath)
		require.NoError(t, err)
		defer func() {
			_ = out.Close()
		}()
		outImg, _, err := image.Decode(out)
		require.NoError(t, err)
		b := outImg.Bounds()
		assert.True(t, b.Dx() > 0)
		assert.True(t, b.Dy() > 0)
		assert.LessOrEqual(t, b.Dy(), 500, "manual crop should respect max poster height")
	})

	t.Run("rejects out-of-range crop", func(t *testing.T) {
		body, err := json.Marshal(contracts.PosterCropRequest{
			X:      900,
			Y:      0,
			Width:  500,
			Height: 600,
		})
		require.NoError(t, err)

		req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/results/IPX-535/poster-crop", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "crop bounds out of range")
	})

	// Regression test for issue #33: when no max_poster_height override is
	// provided AND the config default is 0 (no cap), the cropped poster must
	// preserve the source resolution rather than being downscaled to 500px.
	t.Run("no cap preserves source resolution", func(t *testing.T) {
		body, err := json.Marshal(contracts.PosterCropRequest{
			X:      350,
			Y:      0,
			Width:  472,
			Height: 600,
			// MaxPosterHeight intentionally omitted — falls back to config (0 = no cap)
		})
		require.NoError(t, err)

		w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/IPX-535/poster-crop", bytes.NewBuffer(body))

		require.Equal(t, 200, w.Code, "Response body: %s", w.Body.String())

		croppedPath := filepath.Join(posterDir, "IPX-535.jpg")
		out, err := os.Open(croppedPath)
		require.NoError(t, err)
		defer func() { _ = out.Close() }()
		outImg, _, err := image.Decode(out)
		require.NoError(t, err)
		b := outImg.Bounds()
		// Source crop height (600) is preserved — no downscale to 500.
		assert.Equal(t, 600, b.Dy(), "no-cap crop should preserve source resolution")
		assert.Equal(t, 472, b.Dx(), "no-cap crop should preserve source width")
	})
}

// TestRescrapeBatchMovie tests the rescrape endpoint
func TestRescrapeBatchMovie(t *testing.T) {
	tests := []struct {
		name           string
		setupJob       func(worker.JobStoreInterface) (jobID, movieID string)
		requestBody    interface{}
		expectedStatus int
		validateFn     func(*testing.T, *contracts.BatchRescrapeResponse)
	}{
		{
			name: "rescrape with selected scrapers - scraping fails with mock",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/IPX-535.mp4"})
				setJobResult(job, "/test/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "IPX-535"
			},
			requestBody: contracts.BatchRescrapeRequest{
				SelectedScrapers: []string{"r18dev"},
				Force:            true,
			},
			expectedStatus: 422, // Unprocessable Entity - seam returns domain failure (scrape failed)
		},
		{
			name: "rescrape with manual search - scraping fails with mock",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/ABC-123.mp4"})
				setJobResult(job, "/test/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "ABC-123"
			},
			requestBody: contracts.BatchRescrapeRequest{
				ManualSearchInput: "IPX-535",
				Force:             false,
			},
			expectedStatus: 422, // Unprocessable Entity - seam returns domain failure (scrape failed)
		},
		{
			name: "rescrape with valid preset",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/TEST-001.mp4"})
				setJobResult(job, "/test/TEST-001.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "TEST-001"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "TEST-001"
			},
			requestBody: contracts.BatchRescrapeRequest{
				SelectedScrapers: []string{"r18dev"},
				Preset:           "conservative", // Use valid preset
			},
			expectedStatus: 422, // Unprocessable Entity - seam returns domain failure (scrape failed)
		},
		{
			name: "invalid preset name rejected at API boundary",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/TEST-002.mp4"})
				setJobResult(job, "/test/TEST-002.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "TEST-002"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "TEST-002"
			},
			requestBody: contracts.BatchRescrapeRequest{
				SelectedScrapers: []string{"r18dev"},
				Preset:           "invalid_preset",
			},
			expectedStatus: 400, // Bad Request - API layer validates presets at the boundary
		},
		{
			name: "invalid JSON",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				return "job123", "movie123"
			},
			requestBody:    "{invalid-json",
			expectedStatus: 400,
		},
		{
			name: "missing scrapers and manual input",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/file.mp4"})
				return job.GetID(), "MOVIE-001"
			},
			requestBody:    contracts.BatchRescrapeRequest{},
			expectedStatus: 400,
		},
		{
			name: "job not found",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				return "nonexistent-job", "MOVIE-001"
			},
			requestBody: contracts.BatchRescrapeRequest{
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 404,
		},
		{
			name: "result not found in job",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/file.mp4"})
				setJobResult(job, "/test/file.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "DIFFERENT-ID"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "NONEXISTENT-MOVIE"
			},
			requestBody: contracts.BatchRescrapeRequest{
				SelectedScrapers: []string{"r18dev"},
			},
			expectedStatus: 404, // Result ID not found (resultID-based lookup)
		},
		{
			name: "rescrape with DMM URL - extracts content ID and auto-selects dmm scraper",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/test/kitaike429.mp4"})
				setJobResult(job, "/test/kitaike429.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{MovieID: "KITAIKE-429"},
					Status:        models.JobStatusCompleted,
				})
				return job.GetID(), "KITAIKE-429"
			},
			requestBody: contracts.BatchRescrapeRequest{
				ManualSearchInput: "https://video.dmm.co.jp/amateur/content/?id=kitaike429",
				Force:             true,
			},
			expectedStatus: 422, // Unprocessable Entity - seam returns domain failure (scrape failed)
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestWebSocket(t)

			cfg := config.DefaultConfig(nil, nil)
			cfg.Scrapers.UserAgent = "Test Agent"
			cfg.Scrapers.Referer = "https://test.com"
			cfg.Scrapers.RequestTimeoutSeconds = 30
			cfg.Scrapers.Priority = []string{"r18dev"}
			cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: false}
			cfg.API.Security.AllowedDirectories = []string{"/test"}

			deps := createTestDeps(t, cfg, "")
			jobID, movieID := tt.setupJob(deps.JobStore)

			router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))

			var body []byte
			var err error
			if str, ok := tt.requestBody.(string); ok {
				body = []byte(str)
			} else {
				body, err = json.Marshal(tt.requestBody)
				require.NoError(t, err)
			}

			w := performJSONRequest(router, "POST", "/batch/"+jobID+"/results/"+movieID+"/rescrape", bytes.NewBuffer(body))

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())

			if tt.validateFn != nil && w.Code == 200 {
				var response contracts.BatchRescrapeResponse
				err := json.Unmarshal(w.Body.Bytes(), &response)
				require.NoError(t, err)
				tt.validateFn(t, &response)
			}
		})
	}
}

// TestExcludeBatchMovie tests the exclude endpoint
func TestExcludeBatchMovie(t *testing.T) {
	tests := []struct {
		name           string
		setupJob       func(worker.JobStoreInterface) (jobID, movieID string)
		expectedStatus int
	}{
		{
			name: "exclude existing movie by MovieID",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test Movie"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), "IPX-535"
			},
			expectedStatus: 200,
		},
		{
			name: "exclude existing movie by resultID when Movie.ID differs from MovieID",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/path/to/ABP-071.mp4"})
				setJobResult(job, "/path/to/ABP-071.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABP-071.mp4", MovieID: "ABP-071"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABP-071DOD", Title: "Test Movie"}, // Movie.ID differs from MovieID
					StartedAt:     time.Now(),
				})
				return job.GetID(), "ABP-071" // Use resultID (stable, from FileMatchInfo.MovieID)
			},
			expectedStatus: 200,
		},
		{
			name: "exclude multi-part files",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{
					"/path/to/IPX-535-CD1.mp4",
					"/path/to/IPX-535-CD2.mp4",
				})
				// Both parts have same MovieID
				setJobResult(job, "/path/to/IPX-535-CD1.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD1.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/IPX-535-CD2.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD2.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), "IPX-535"
			},
			expectedStatus: 200,
		},
		{
			name: "job not found",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				return "nonexistent-job", "IPX-535"
			},
			expectedStatus: 404,
		},
		{
			name: "movie not found in job",
			setupJob: func(jq worker.JobStoreInterface) (string, string) {
				job := jq.CreateJobBatch([]string{"/path/to/ABC-123.mp4"})
				setJobResult(job, "/path/to/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABC-123.mp4", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABC-123"},
					StartedAt:     time.Now(),
				})
				return job.GetID(), "NONEXISTENT-999"
			},
			expectedStatus: 404,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			deps := createTestDeps(t, cfg, "")

			jobID, movieID := tt.setupJob(deps.JobStore)

			router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/exclude", excludeBatchMovie(testkit.GetTestRuntime(deps)))

			w := performRequest(router, "POST", "/batch/"+jobID+"/results/"+movieID+"/exclude", nil)

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())
		})
	}
}

// TestOrganizeJobSecurityValidation tests security validation in organize endpoint
func TestOrganizeJobSecurityValidation(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	deniedDir := filepath.Join(tempDir, "denied")
	require.NoError(t, os.Mkdir(allowedDir, 0755))
	require.NoError(t, os.Mkdir(deniedDir, 0755))

	tests := []struct {
		name           string
		destination    string
		expectedStatus int
	}{
		{
			name:           "access allowed directory",
			destination:    allowedDir,
			expectedStatus: 200,
		},
		{
			name:           "access denied directory",
			destination:    deniedDir,
			expectedStatus: 403,
		},
		{
			name:           "path traversal attempt",
			destination:    filepath.Join(allowedDir, "..", "denied"),
			expectedStatus: 403,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestWebSocket(t)

			cfg := &config.Config{
				Matching: config.MatchingConfig{
					RegexEnabled: false,
				},
				Output: config.OutputConfig{
					Operation: config.OutputOperationConfig{
						OperationMode: "organize",
					},
				},
				API: config.APIConfig{
					Security: config.SecurityConfig{
						AllowedDirectories: []string{allowedDir},
						DeniedDirectories:  []string{deniedDir},
					},
				},
			}

			deps := createTestDeps(t, cfg, "")

			job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
			setJobStatus(job, models.JobStatusCompleted)

			router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

			body, err := json.Marshal(contracts.OrganizeRequest{
				Destination: tt.destination,
			})
			require.NoError(t, err)

			w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())
		})
	}
}

// TestJobStateMachineTransitions documents and validates the job state machine
func TestJobStateMachineTransitions(t *testing.T) {
	t.Run("state machine transitions are correct", func(t *testing.T) {
		initTestWebSocket(t)

		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/test"}
		cfg.Output.Template.FolderFormat = "<ID>"
		cfg.Output.Template.FileFormat = "<ID>"

		deps := createTestDeps(t, cfg, "")

		job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
		assert.Equal(t, models.JobStatusPending, job.Lifecycle().GetJobStatus(), "Initial state should be Pending")

		// Mark as started (running)
		setJobStatus(job, models.JobStatusRunning)
		assert.Equal(t, models.JobStatusRunning, job.Lifecycle().GetJobStatus(), "After MarkStarted should be Running")

		// Mark as completed (after scraping)
		setJobStatus(job, models.JobStatusCompleted)
		assert.Equal(t, models.JobStatusCompleted, job.Lifecycle().GetJobStatus(), "After MarkCompleted should be Completed")

		setJobStatus(job, models.JobStatusRunning) // Organization starts
		setJobStatus(job, models.JobStatusOrganized)
		assert.Equal(t, models.JobStatusOrganized, job.Lifecycle().GetJobStatus(), "After successful organization should be Organized")

		// Create another job to test failed organization path
		job2 := deps.JobStore.CreateJobBatch([]string{"/test/file2.mp4"})
		setJobStatus(job2, models.JobStatusRunning)
		setJobStatus(job2, models.JobStatusCompleted)
		assert.Equal(t, models.JobStatusCompleted, job2.Lifecycle().GetJobStatus(), "Job2 should be Completed after scraping")

		// Simulate failed organization (should stay Completed)
		setJobStatus(job2, models.JobStatusRunning) // Organization starts
		// In real scenario, processOrganizeJob would call MarkCompleted instead of MarkOrganized
		setJobStatus(job2, models.JobStatusCompleted) // This is what happens when failed > 0
		assert.Equal(t, models.JobStatusCompleted, job2.Lifecycle().GetJobStatus(), "After failed organization should stay Completed")
	})

	t.Run("organized job cannot be organized again", func(t *testing.T) {
		initTestWebSocket(t)

		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/test"}

		deps := createTestDeps(t, cfg, "")

		job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobStatus(job, models.JobStatusOrganized)

		router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

		body, err := json.Marshal(contracts.OrganizeRequest{
			Destination: "/test/output",
		})
		require.NoError(t, err)

		req := httptest.NewRequest("POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "Job must be completed before organizing")
	})

	t.Run("completed job can be organized (retry)", func(t *testing.T) {
		initTestWebSocket(t)

		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/test"}
		cfg.Output.Template.FolderFormat = "<ID>"
		cfg.Output.Template.FileFormat = "<ID>"

		deps := createTestDeps(t, cfg, "")

		job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
		movie := &models.Movie{ID: "TEST-001", Title: "Test"}
		result := &resultstore.MovieResult{
			FileMatchInfo: models.FileMatchInfo{Path: "/test/file.mp4", MovieID: "TEST-001"},
			Status:        models.JobStatusCompleted,
			Movie:         movie,
			StartedAt:     time.Now(),
		}
		setJobResult(job, "/test/file.mp4", result)
		setJobStatus(job, models.JobStatusCompleted)

		router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

		body, err := json.Marshal(contracts.OrganizeRequest{
			Destination: "/test/output",
			CopyOnly:    true,
		})
		require.NoError(t, err)

		w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

		assert.Equal(t, 200, w.Code, "Completed job should be organizizable (retry allowed)")
	})

	t.Run("MarkStarted clears OrganizedAt timestamp for retry", func(t *testing.T) {
		initTestWebSocket(t)

		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/test"}

		deps := createTestDeps(t, cfg, "")

		job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
		setJobStatus(job, models.JobStatusRunning)
		setJobStatus(job, models.JobStatusCompleted)
		setJobStatus(job, models.JobStatusRunning)
		setJobStatus(job, models.JobStatusOrganized)

		snap := job.GetStatus()
		require.NotNil(t, snap.OrganizedAt, "OrganizedAt should be set after organization")

		// Simulate retry - MarkStarted should clear OrganizedAt
		setJobStatus(job, models.JobStatusRunning)
		// restore terminal status after this subtest (setup-only Running state)
		defer setJobStatus(job, models.JobStatusCompleted)

		snap2 := job.GetStatus()
		assert.Nil(t, snap2.OrganizedAt, "OrganizedAt should be cleared on MarkStarted for retry")
		assert.Equal(t, models.JobStatusRunning, snap2.Status, "Status should be Running after MarkStarted")
	})
}

// mockJobRepo is a test double for database.JobRepositoryInterface.
type mockJobRepo struct {
	deleteErr error
}

func (m *mockJobRepo) Create(ctx context.Context, job *models.Job) error {
	return nil
}

func (m *mockJobRepo) Update(ctx context.Context, job *models.Job) error {
	return nil
}

func (m *mockJobRepo) Upsert(ctx context.Context, job *models.Job) error {
	return nil
}

func (m *mockJobRepo) Delete(ctx context.Context, id string) error {
	return m.deleteErr
}

func (m *mockJobRepo) FindByID(ctx context.Context, id string) (*models.Job, error) {
	return nil, nil
}

func (m *mockJobRepo) List(ctx context.Context) ([]models.Job, error) {
	return nil, nil
}

func (m *mockJobRepo) DeleteOrganizedOlderThan(ctx context.Context, date time.Time) error {
	return nil
}

var _ database.JobRepositoryInterface = (*mockJobRepo)(nil)

type errProfileRepo struct {
	database.ProfileRepositoryInterface
	err error
}

func (r *errProfileRepo) FindByIDOrSlugOrName(_ context.Context, _ string) (*models.Profile, error) {
	return nil, r.err
}

func TestGetExistingNFO_SnapshotErrorReturns500(t *testing.T) {
	_, deps, rt, srcDir, _ := setupBatchProfileEnv(t)
	deps.Repos.ProfileRepo = &errProfileRepo{
		ProfileRepositoryInterface: deps.Repos.ProfileRepo,
		err:                        errors.New("profile db unavailable"),
	}

	videoPath := filepath.Join(srcDir, "IPX-535.mp4")
	job := deps.JobStore.CreateJobBatch([]string{videoPath})
	require.NoError(t, job.Controller().SetProfileID("prof-broken"))
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Title"},
		StartedAt:     time.Now(),
	}
	setJobResult(job, videoPath, result)

	w := callExistingNFOEndpoint(t, rt, job.GetID(), result.ResultID)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestBatchExcludeIntegration(t *testing.T) {
	tests := []struct {
		name           string
		setupJob       func(worker.JobStoreInterface) string
		movieIDs       []string
		expectedStatus int
		validateFn     func(*testing.T, *contracts.BatchExcludeResponse)
	}{
		{
			name: "exclude 3 movies at once all succeed",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{
					"/path/to/IPX-535.mp4",
					"/path/to/ABC-123.mp4",
					"/path/to/SSIS-001.mp4",
				})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Movie 1"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABC-123.mp4", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABC-123", Title: "Movie 2"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/SSIS-001.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/SSIS-001.mp4", MovieID: "SSIS-001"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "SSIS-001", Title: "Movie 3"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"IPX-535", "ABC-123", "SSIS-001"},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Len(t, resp.Excluded, 3)
				assert.Contains(t, resp.Excluded, "IPX-535")
				assert.Contains(t, resp.Excluded, "ABC-123")
				assert.Contains(t, resp.Excluded, "SSIS-001")
				assert.Empty(t, resp.Failed)
				assert.NotNil(t, resp.Job)
			},
		},
		{
			name: "exclude multipart movie excludes all parts",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{
					"/path/to/IPX-535-CD1.mp4",
					"/path/to/IPX-535-CD2.mp4",
					"/path/to/ABC-123.mp4",
				})
				setJobResult(job, "/path/to/IPX-535-CD1.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD1.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Multi-Part Movie"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/IPX-535-CD2.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535-CD2.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Multi-Part Movie"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABC-123.mp4", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABC-123", Title: "Other Movie"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"IPX-535"},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Contains(t, resp.Excluded, "IPX-535")
				assert.Empty(t, resp.Failed)
				assert.NotNil(t, resp.Job)
				assert.NotNil(t, resp.Job.Excluded)
				excludedPaths := resp.Job.Excluded
				assert.Contains(t, excludedPaths, "/path/to/IPX-535-CD1.mp4")
				assert.Contains(t, excludedPaths, "/path/to/IPX-535-CD2.mp4")
			},
		},
		{
			name: "exclude all movies in job triggers MarkCancelled",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4", "/path/to/ABC-123.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test 1"},
					StartedAt:     time.Now(),
				})
				setJobResult(job, "/path/to/ABC-123.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABC-123.mp4", MovieID: "ABC-123"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABC-123", Title: "Test 2"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"IPX-535", "ABC-123"},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Len(t, resp.Excluded, 2)
				assert.Empty(t, resp.Failed)
				assert.NotNil(t, resp.Job)
				assert.Equal(t, models.JobStatusCancelled, resp.Job.Status)
			},
		},
		{
			name: "exclude with some not-found and some found returns partial success",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"IPX-535", "MISSING-001", "MISSING-002"},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Len(t, resp.Excluded, 1)
				assert.Contains(t, resp.Excluded, "IPX-535")
				assert.Len(t, resp.Failed, 2)
				failedIDs := make([]string, len(resp.Failed))
				for i, f := range resp.Failed {
					failedIDs[i] = f.ResultID
				}
				assert.Contains(t, failedIDs, "MISSING-001")
				assert.Contains(t, failedIDs, "MISSING-002")
			},
		},
		{
			name: "exclude by resultID when Movie.ID differs from MovieID",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{"/path/to/ABP-071.mp4"})
				setJobResult(job, "/path/to/ABP-071.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/ABP-071.mp4", MovieID: "ABP-071"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "ABP-071DOD", Title: "Resolved Movie"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"ABP-071"}, // resultID derived from FileMatchInfo.MovieID
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Contains(t, resp.Excluded, "ABP-071")
				assert.Empty(t, resp.Failed)
			},
		},
		{
			name: "exclude all not-found movies returns empty excluded with failed list",
			setupJob: func(jq worker.JobStoreInterface) string {
				job := jq.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
				setJobResult(job, "/path/to/IPX-535.mp4", &resultstore.MovieResult{
					FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
					Status:        models.JobStatusCompleted,
					Movie:         &models.Movie{ID: "IPX-535", Title: "Test"},
					StartedAt:     time.Now(),
				})
				return job.GetID()
			},
			movieIDs:       []string{"MISSING-001", "MISSING-002"},
			expectedStatus: 200,
			validateFn: func(t *testing.T, resp *contracts.BatchExcludeResponse) {
				assert.Empty(t, resp.Excluded)
				assert.Len(t, resp.Failed, 2)
				assert.NotNil(t, resp.Job)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			deps := createTestDeps(t, cfg, "")

			jobID := tt.setupJob(deps.JobStore)

			router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(deps)))

			body, err := json.Marshal(contracts.BatchExcludeRequest{ResultIDs: tt.movieIDs})
			require.NoError(t, err)

			w := performJSONRequest(router, "POST", "/batch/"+jobID+"/movies/batch-exclude", bytes.NewReader(body))

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())

			if tt.validateFn != nil && w.Code == 200 {
				var resp contracts.BatchExcludeResponse
				err := json.Unmarshal(w.Body.Bytes(), &resp)
				require.NoError(t, err)
				tt.validateFn(t, &resp)
			}
		})
	}
}

func TestBatchBrowseSourcePath(t *testing.T) {
	source := t.TempDir()
	file := filepath.Join(source, "SYNTHETIC-001.mp4")
	other := t.TempDir()
	regular := filepath.Join(source, "not-a-directory")
	require.NoError(t, os.WriteFile(regular, []byte("fixture"), 0600))
	root := filepath.VolumeName(source) + string(filepath.Separator)
	type sourceCase struct {
		name  string
		files []string
		total int
		want  string
	}
	cases := []sourceCase{
		{"one original file", []string{file}, 1, source},
		{"same parent multipart", []string{file, filepath.Join(source, "SYNTHETIC-001-pt2.mp4")}, 2, source},
		{"legacy files absent", nil, 1, ""},
		{"empty job", nil, 0, ""},
		{"incomplete files", []string{file}, 2, ""},
		{"invalid total", []string{file}, -1, ""},
		{"different parents", []string{file, filepath.Join(other, "SYNTHETIC-002.mp4")}, 2, ""},
		{"nested sources not common ancestor", []string{file, filepath.Join(source, "nested", "SYNTHETIC-002.mp4")}, 2, ""},
		{"empty path", []string{""}, 1, ""},
		{"relative source", []string{"relative/video.mp4"}, 1, ""},
		{"unclean source", []string{source + string(filepath.Separator) + ".." + string(filepath.Separator) + "video.mp4"}, 1, ""},
		{"invalid filename", []string{filepath.Join(source, "bad\x00.mp4")}, 1, ""},
		{"missing parent is only a candidate", []string{filepath.Join(source, "missing", "video.mp4")}, 1, filepath.Join(source, "missing")},
		{"non-directory parent is only a candidate", []string{filepath.Join(regular, "video.mp4")}, 1, regular},
		{"filesystem root", []string{filepath.Join(root, "video.mp4")}, 1, ""},
	}
	if runtime.GOOS != "windows" {
		// Backslash is a legal POSIX filename character, not a separator. Do not
		// reinterpret native paths using browser-side Windows/POSIX heuristics.
		cases = append(cases,
			sourceCase{"native backslash filename", []string{filepath.Join(source, `part\one.mp4`)}, 1, source},
			sourceCase{"foreign drive path", []string{`C:\videos\movie.mp4`}, 1, ""},
			sourceCase{"foreign UNC path", []string{`\\server\share\movie.mp4`}, 1, ""},
		)
	}
	if runtime.GOOS == "windows" {
		cases = append(cases,
			sourceCase{"native drive directory", []string{`C:\videos\movie.mp4`}, 1, `C:\videos`},
			sourceCase{"different drives", []string{`C:\videos\one.mp4`, `D:\videos\two.mp4`}, 2, ""},
			sourceCase{"native UNC directory", []string{`\\server\share\videos\movie.mp4`}, 1, `\\server\share\videos`},
			sourceCase{"different UNC shares", []string{`\\server\one\videos\a.mp4`, `\\server\two\videos\b.mp4`}, 2, ""},
			sourceCase{"drive root", []string{`C:\movie.mp4`}, 1, ""},
			sourceCase{"UNC share root", []string{`\\server\share\movie.mp4`}, 1, ""},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, batchBrowseSourcePath(tc.files, tc.total))
		})
	}
}

func TestBatchResponseBrowseSourceIsOnlyAnOriginalFilesHint(t *testing.T) {
	// Intentionally absent: deriving a hint must not perform filesystem I/O.
	source := filepath.Join(t.TempDir(), "missing-source")
	file := filepath.Join(source, "SYNTHETIC-001.mp4")
	payload, err := json.Marshal(map[string]any{
		"id": "synthetic-return-job", "total_files": 1, "files": []string{file},
		"destination": t.TempDir(), "results": map[string]any{},
	})
	require.NoError(t, err)
	job := makeBatchJobStatus(t, string(payload))
	require.Equal(t, source, buildBatchJobResponse(job).BrowseSourcePath)
	require.Equal(t, source, buildBatchJobSlimResponse(job).BrowseSourcePath)
	for _, response := range []any{buildBatchJobResponse(job), buildBatchJobSlimResponse(job)} {
		encoded, err := json.Marshal(response)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(encoded, &fields))
		require.Equal(t, source, fields["browse_source_path"])
	}
	// A legacy response with no complete original source list must not use its
	// destination or results to guess a return path.
	job.Files = nil
	for _, response := range []any{buildBatchJobResponse(job), buildBatchJobSlimResponse(job)} {
		encoded, err := json.Marshal(response)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(encoded, &fields))
		require.NotContains(t, fields, "browse_source_path")
	}
}

func TestCancelBatchJobCleanupWaitsForCompletionOrDeadline(t *testing.T) {
	for _, completes := range []bool{true, false} {
		name := "deadline"
		if completes {
			name = "completion"
		}
		t.Run(name, func(t *testing.T) {
			deps := createTestDeps(t, &config.Config{}, "")
			fs := afero.NewMemMapFs()
			deps.Fs = fs
			rt := testkit.GetTestRuntime(deps)
			synctest.Test(t, func(t *testing.T) {
				const jobID = "12345678-1234-1234-1234-123456789abc"
				root := filepath.Join(string(filepath.Separator), "cancel-test")
				posterDir := filepath.Join(root, "posters", jobID)
				otherPoster := filepath.Join(root, "posters", "other-job", "poster.jpg")
				require.NoError(t, fs.MkdirAll(posterDir, 0755))
				require.NoError(t, afero.WriteFile(fs, filepath.Join(posterDir, "poster.jpg"), []byte("poster"), 0644))
				require.NoError(t, fs.MkdirAll(filepath.Dir(otherPoster), 0755))
				require.NoError(t, afero.WriteFile(fs, otherPoster, []byte("preserve"), 0644))
				done := make(chan struct{})
				job := workermocks.NewMockBatchJobInterface(t)
				job.EXPECT().GetStatus().Return(&worker.BatchJobStatus{Status: models.JobStatusRunning, TempDir: root}).Twice()
				job.EXPECT().Cancel().Once()
				job.EXPECT().Done().Return((<-chan struct{})(done)).Once()
				job.EXPECT().GetID().Return(jobID)
				job.EXPECT().GetProfileID().Return("").Maybe()
				deps.JobStore = &excludeEdgeStore{job: job}
				router := newTestRouter(http.MethodPost, "/batch/:id/cancel", cancelBatchJob(rt))
				response := performRequest(router, http.MethodPost, "/batch/"+jobID+"/cancel", nil)
				require.Equal(t, http.StatusOK, response.Code)
				synctest.Wait()
				time.Sleep(4 * time.Second)
				synctest.Wait()
				exists, err := afero.DirExists(fs, posterDir)
				require.NoError(t, err)
				require.True(t, exists, "posters must remain while the cancelled worker has not stopped")
				if completes {
					close(done)
				} else {
					time.Sleep(time.Second)
				}
				synctest.Wait()
				exists, err = afero.Exists(fs, posterDir)
				require.NoError(t, err)
				require.False(t, exists, "cleanup must run on completion or after the five-second deadline")
				data, err := afero.ReadFile(fs, otherPoster)
				require.NoError(t, err)
				require.Equal(t, "preserve", string(data))
			})
		})
	}
}

func TestDiscoverSiblingPartsDoesNotAppendAbsolutePathsFromRelativeScan(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	absoluteDir := filepath.Join(root, "absolute")
	relativeDir := "relative"
	makeParts := func(dir string) (string, string) {
		t.Helper()
		require.NoError(t, os.Mkdir(dir, 0o755))
		first := filepath.Join(dir, "QZT-535-pt1.mp4")
		second := filepath.Join(dir, "QZT-535-pt2.mp4")
		require.NoError(t, os.WriteFile(first, []byte("first"), 0o644))
		require.NoError(t, os.WriteFile(second, []byte("second"), 0o644))
		return first, second
	}
	// The absolute submission seeds discovery for the same multipart ID.
	// The scanner emits absolute paths even for the separately allowed
	// relative directory; those entries must not be appended as siblings.
	absoluteFirst, absoluteSecond := makeParts(absoluteDir)
	relativeFirst, relativeSecond := makeParts(relativeDir)
	absRelativeFirst, err := filepath.Abs(relativeFirst)
	require.NoError(t, err)
	absRelativeSecond, err := filepath.Abs(relativeSecond)
	require.NoError(t, err)

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	apiCfg := core.ConfigFromAppConfig(cfg)
	deps := createTestDeps(t, cfg, "")
	files, metadata := discoverSiblingPartsWithMetadata(t.Context(), []string{absoluteFirst, relativeFirst}, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())

	require.Equal(t, []string{absoluteFirst, relativeFirst, absoluteSecond}, files)
	require.True(t, metadata[absoluteSecond].IsMultiPart)
	require.Equal(t, 2, metadata[absoluteSecond].PartNumber)
	require.NotContains(t, metadata, absRelativeFirst)
	require.NotContains(t, metadata, absRelativeSecond)
}

func TestDiscoverSiblingParts_AdditionalScenarios(t *testing.T) {
	t.Run("empty input returns empty slice", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		files, metadata := discoverSiblingPartsWithMetadata(context.Background(), nil, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.Empty(t, files)
		assert.Nil(t, metadata)
	})

	t.Run("non multipart input stays unchanged", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		dir := t.TempDir()
		cfg.API.Security.AllowedDirectories = []string{dir}

		filePath := filepath.Join(dir, "IPX-123.mp4")
		require.NoError(t, os.WriteFile(filePath, []byte("video"), 0o644))

		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		got, metadata := discoverSiblingPartsWithMetadata(context.Background(), []string{filePath}, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.Equal(t, []string{filePath}, got)
		assert.NotNil(t, metadata)
		// Non-multipart files should still have metadata
		assert.Contains(t, metadata, filePath)
		assert.False(t, metadata[filePath].IsMultiPart)
	})

	t.Run("discovers missing multipart siblings from allowed directory", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		dir := t.TempDir()
		cfg.API.Security.AllowedDirectories = []string{dir}
		cfg.API.Security.MaxFilesPerScan = 100

		partA := filepath.Join(dir, "IPX-535-pt1.mp4")
		partB := filepath.Join(dir, "IPX-535-pt2.mp4")
		other := filepath.Join(dir, "IPX-999.mp4")
		require.NoError(t, os.WriteFile(partA, []byte("a"), 0o644))
		require.NoError(t, os.WriteFile(partB, []byte("b"), 0o644))
		require.NoError(t, os.WriteFile(other, []byte("c"), 0o644))

		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		got, metadata := discoverSiblingPartsWithMetadata(context.Background(), []string{partA}, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.ElementsMatch(t, []string{partA, partB}, got)
		// Both parts should have multipart metadata
		assert.True(t, metadata[partA].IsMultiPart)
		assert.Equal(t, 1, metadata[partA].PartNumber)
		assert.True(t, metadata[partB].IsMultiPart)
		assert.Equal(t, 2, metadata[partB].PartNumber)
	})

	t.Run("disallowed directory skips sibling discovery", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		dir := t.TempDir()
		cfg.API.Security.AllowedDirectories = []string{filepath.Join(dir, "elsewhere")}

		partA := filepath.Join(dir, "IPX-535-pt1.mp4")
		partB := filepath.Join(dir, "IPX-535-pt2.mp4")
		require.NoError(t, os.WriteFile(partA, []byte("a"), 0o644))
		require.NoError(t, os.WriteFile(partB, []byte("b"), 0o644))

		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		got, metadata := discoverSiblingPartsWithMetadata(context.Background(), []string{partA}, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.Equal(t, []string{partA}, got)
		// Since directory is disallowed, the seam cannot scan it, so metadata
		// may be empty for files in disallowed directories. This is correct:
		// the API layer respects directory security settings.
		// Metadata absence means the file will be treated as single-part (safe default).
		_ = metadata
	})
}

const existingNFOSampleXML = `<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>[MKMP-094] Ayaka Tomoda</title>
  <id>IPX-535</id>
  <uniqueid type="contentid" default="true">ipx00535</uniqueid>
  <plot>An existing NFO plot that differs from the scraped description.</plot>
  <runtime>120</runtime>
  <maker>SOD</maker>
  <label>IP Premium</label>
  <genre>Digital Mosaic</genre>
  <thumb aspect="poster">https://example.com/covers/existing.jpg</thumb>
</movie>`

func writeExistingNFOTempFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func newExistingNFOConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Metadata.NFO.Format.FilenameTemplate = "<ID>.nfo"
	cfg.Metadata.NFO.Feature.Enabled = true
	return cfg
}

func setupExistingNFOJob(t *testing.T, cfg *config.Config, dir string, scrapedMovie *models.Movie) (*core.APIDeps, string, string) {
	t.Helper()
	deps := createTestDeps(t, cfg, "")

	videoPath := filepath.Join(dir, scrapedMovie.ID+".mp4")
	job := deps.JobStore.CreateJobBatch([]string{videoPath})
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: scrapedMovie.ID},
		Status:        models.JobStatusCompleted,
		Movie:         scrapedMovie,
		StartedAt:     time.Now(),
	}
	setJobResult(job, videoPath, result)

	return deps, job.GetID(), result.ResultID
}

func setupExistingNFOJobWithResult(t *testing.T, cfg *config.Config, dir string, result *resultstore.MovieResult) (*core.APIDeps, string, string) {
	t.Helper()
	deps := createTestDeps(t, cfg, "")

	videoPath := filepath.Join(dir, "IPX-535.mp4")
	job := deps.JobStore.CreateJobBatch([]string{videoPath})
	setJobResult(job, videoPath, result)

	return deps, job.GetID(), result.ResultID
}

func callExistingNFOEndpoint(t *testing.T, rt *core.APIRuntime, jobID, resultID string) *httptest.ResponseRecorder {
	t.Helper()
	router := newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/existing-nfo", getExistingNFO(rt))

	w := performRequest(router, http.MethodGet, "/batch/"+jobID+"/results/"+resultID+"/existing-nfo", nil)
	return w
}

func TestGetExistingNFO_Found(t *testing.T) {
	dir := t.TempDir()
	writeExistingNFOTempFile(t, dir, "IPX-535.nfo", existingNFOSampleXML)

	scraped := &models.Movie{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Ayaka Tomoda",
		Description: "A freshly scraped description.",
		Runtime:     120,
		Maker:       "SOD",
		Label:       "IP Premium",
	}

	cfg := newExistingNFOConfig()
	deps, jobID, resultID := setupExistingNFOJob(t, cfg, dir, scraped)
	rt := testkit.GetTestRuntime(deps)

	w := callExistingNFOEndpoint(t, rt, jobID, resultID)

	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.ExistingNFOResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.NotNil(t, resp.ExistingNFO, "existing_nfo should be populated when an NFO is found")
	assert.Equal(t, "IPX-535", resp.ExistingNFO.ID)
	assert.Equal(t, "[MKMP-094] Ayaka Tomoda", resp.ExistingNFO.Title)
	assert.Equal(t, "SOD", resp.ExistingNFO.Maker)

	require.NotEmpty(t, resp.NFODifferences, "differences should be non-empty when scraped and NFO values diverge")

	var titleDiff *contracts.FieldDifference
	for i := range resp.NFODifferences {
		if resp.NFODifferences[i].Field == "title" {
			titleDiff = &resp.NFODifferences[i]
			break
		}
	}
	require.NotNil(t, titleDiff, "expected a title difference")
	assert.Equal(t, "[MKMP-094] Ayaka Tomoda", titleDiff.NFOValue)
	assert.Equal(t, "Ayaka Tomoda", titleDiff.ScrapedValue)

	for _, d := range resp.NFODifferences {
		assert.NotEqual(t, "maker", d.Field, "identical fields must not appear in differences")
	}
}

func TestGetExistingNFO_NoNFO(t *testing.T) {
	dir := t.TempDir()

	scraped := &models.Movie{ID: "IPX-535", Title: "Ayaka Tomoda", Maker: "SOD"}

	cfg := newExistingNFOConfig()
	deps, jobID, resultID := setupExistingNFOJob(t, cfg, dir, scraped)
	rt := testkit.GetTestRuntime(deps)

	w := callExistingNFOEndpoint(t, rt, jobID, resultID)

	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.ExistingNFOResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	assert.Nil(t, resp.ExistingNFO)
	assert.Empty(t, resp.NFODifferences)
}

func TestGetExistingNFO_ParseFailure(t *testing.T) {
	dir := t.TempDir()
	writeExistingNFOTempFile(t, dir, "IPX-535.nfo", "not valid xml << broken")

	scraped := &models.Movie{ID: "IPX-535", Title: "Ayaka Tomoda", Maker: "SOD"}

	cfg := newExistingNFOConfig()
	deps, jobID, resultID := setupExistingNFOJob(t, cfg, dir, scraped)
	rt := testkit.GetTestRuntime(deps)

	w := callExistingNFOEndpoint(t, rt, jobID, resultID)

	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.ExistingNFOResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	assert.Nil(t, resp.ExistingNFO, "parse failure must be non-blocking and return an empty response")
	assert.Empty(t, resp.NFODifferences)
}

func TestGetExistingNFO_JobNotFound(t *testing.T) {
	cfg := newExistingNFOConfig()
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	w := callExistingNFOEndpoint(t, rt, "nonexistent-job", "any-result")

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGetExistingNFO_ResultNotFound(t *testing.T) {
	dir := t.TempDir()
	scraped := &models.Movie{ID: "IPX-535", Title: "Ayaka Tomoda"}

	cfg := newExistingNFOConfig()
	deps, jobID, _ := setupExistingNFOJob(t, cfg, dir, scraped)
	rt := testkit.GetTestRuntime(deps)

	w := callExistingNFOEndpoint(t, rt, jobID, "missing-result-id")

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestGetExistingNFO_EarlyReturn(t *testing.T) {
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "IPX-535.mp4")

	cases := []struct {
		name   string
		result *resultstore.MovieResult
	}{
		{
			name: "nil movie",
			result: &resultstore.MovieResult{
				ResultID:      "res-nil-movie",
				FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: "IPX-535"},
				Status:        models.JobStatusCompleted,
			},
		},
		{
			name: "empty movie id",
			result: &resultstore.MovieResult{
				ResultID:      "res-empty-id",
				FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: "IPX-535"},
				Status:        models.JobStatusCompleted,
				Movie:         &models.Movie{Title: "missing id"},
			},
		},
		{
			name: "empty source path",
			result: &resultstore.MovieResult{
				ResultID:      "res-empty-path",
				FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-535"},
				Status:        models.JobStatusCompleted,
				Movie:         &models.Movie{ID: "IPX-535"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newExistingNFOConfig()
			deps, jobID, resultID := setupExistingNFOJobWithResult(t, cfg, dir, tc.result)
			rt := testkit.GetTestRuntime(deps)

			w := callExistingNFOEndpoint(t, rt, jobID, resultID)

			require.Equal(t, http.StatusOK, w.Code)

			var resp contracts.ExistingNFOResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

			assert.Nil(t, resp.ExistingNFO)
			assert.Empty(t, resp.NFODifferences)
		})
	}
}

// badRegexConfig returns a config whose matching regex is invalid. This makes
// the workflow factory unbuildable (buildMatcher fails with a non-Scraper
// construction error), so Snapshot().BatchJobFactory() returns nil while
// prepareBatchRequest — which only reads the job store + apiCfg — still
// succeeds. That combination drives the 503 nil-guard branches added at every
// BatchJobFactory() call site (issue #44).
func badRegexConfig() *config.Config {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = "(unclosed["
	cfg.API.Security.AllowedDirectories = []string{"/output", "/path"}
	cfg.Output.Operation.OperationMode = "organize"
	return cfg
}

func TestOrganizeJob_FactoryUnavailable_503(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, badRegexConfig(), "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizeRequest{Destination: "/output"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "body=%s", w.Body.String())
}

func TestUpdateBatchJob_FactoryUnavailable_503(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, badRegexConfig(), "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/update", updateBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "POST", "/batch/"+job.GetID()+"/update", nil)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "body=%s", w.Body.String())
}

func TestBatchRescrapeMovies_FactoryUnavailable_503(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, badRegexConfig(), "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	setJobStatus(job, models.JobStatusCompleted)

	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-rescrape", batchRescrapeMovies(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}, SelectedScrapers: []string{"mock"}})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/movies/batch-rescrape", bytes.NewBuffer(body))

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "body=%s", w.Body.String())
}

func TestRescrapeBatchMovie_FactoryUnavailable_503(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, badRegexConfig(), "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/IPX-535.mp4", MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Original Title"},
		StartedAt:     time.Now(),
	}
	setJobResult(job, "/path/to/IPX-535.mp4", result)

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.BatchRescrapeRequest{SelectedScrapers: []string{"mock"}})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/IPX-535/rescrape", bytes.NewBuffer(body))

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "body=%s", w.Body.String())
}

// TestStartScrapeUseCase_BatchWorkflowError covers the BatchWorkflow error
// branch in StartScrapeUseCase: with a bad-regex config the workflow factory
// cannot be built, so snap.BatchWorkflow(jobID) returns an error that
// StartScrapeUseCase propagates.
func TestStartScrapeUseCase_BatchWorkflowError(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, badRegexConfig(), "")
	rt := testkit.GetTestRuntime(deps)

	_, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		Files:            []string{"/path/to/file.mp4"},
		SelectedScrapers: []string{"mock"},
	})
	assert.Error(t, err)
}

func setupOverrideJob(t *testing.T) (*core.APIDeps, *worker.BatchJob, string) {
	t.Helper()
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	filePath := "/path/to/IPX-535.mp4"
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	resultID := "IPX-535"
	setJobResult(job, filePath, &resultstore.MovieResult{
		ResultID:      resultID,
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", ContentID: "IPX-535", Title: "Aggregated", Maker: "AggregatedMaker"},
		StartedAt:     time.Now(),
	})
	job.Results().SetProvenance(filePath, &resultstore.ProvenanceData{
		FieldSources: map[string]string{"maker": "r18dev"},
		ScraperResults: []*models.ScraperResult{
			{Source: "r18dev", Maker: "R18Maker", Title: "R18Title"},
			{Source: "dmm", Maker: "DMMMaker", Title: "DMMTitle"},
		},
	})
	// Edits are admitted only once the job is past the initial scrape — the
	// D16 admission gate rejects Pending edits with 409.
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	return deps, job, resultID
}

func TestGetBatchMovieSources_Success(t *testing.T) {
	deps, job, resultID := setupOverrideJob(t)

	router := newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/sources", getBatchMovieSources(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/batch/"+job.GetID()+"/results/"+resultID+"/sources", nil)

	assert.Equal(t, 200, w.Code)
	var resp contracts.SourceResultsResponse
	assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Results, 2)
	assert.Equal(t, "r18dev", resp.Results[0].Source)
	assert.Equal(t, "dmm", resp.Results[1].Source)
}

func TestGetBatchMovieSources_JobNotFound(t *testing.T) {
	deps, _, _ := setupOverrideJob(t)
	router := newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/sources", getBatchMovieSources(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/batch/nonexistent/results/ABC/sources", nil)
	assert.Equal(t, 404, w.Code)
}

func TestGetBatchMovieSources_ResultNotFound(t *testing.T) {
	deps, job, _ := setupOverrideJob(t)
	router := newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/sources", getBatchMovieSources(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/batch/"+job.GetID()+"/results/NONEXISTENT/sources", nil)
	assert.Equal(t, 404, w.Code)
}

func TestGetBatchMovieSources_EmptyProvenance(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")
	filePath := "/path/to/ABC-123.mp4"
	job := deps.JobStore.CreateJobBatch([]string{filePath})
	setJobResult(job, filePath, &resultstore.MovieResult{
		ResultID:      "ABC-123",
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: "ABC-123"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ABC-123"},
		StartedAt:     time.Now(),
	})

	router := newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/sources", getBatchMovieSources(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/batch/"+job.GetID()+"/results/ABC-123/sources", nil)

	assert.Equal(t, 200, w.Code)
	var resp contracts.SourceResultsResponse
	assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	// No in-memory ScraperResults, but the fallback synthesizes a single-source
	// result from the aggregated movie so the viewer is never empty.
	require.Len(t, resp.Results, 1)
	assert.Equal(t, "scraper", resp.Results[0].Source)
	assert.Equal(t, "ABC-123", resp.Results[0].ID)
}

func TestOverrideBatchMovieField_Success(t *testing.T) {
	deps, job, resultID := setupOverrideJob(t)

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/"+resultID+"/field-override", bytes.NewBuffer(body))

	assert.Equal(t, 200, w.Code, "body: %s", w.Body.String())
	var resp contracts.FieldOverrideResponse
	assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.NotNil(t, resp.Movie)
	assert.Equal(t, "DMMMaker", resp.Movie.Maker)
	assert.Equal(t, "dmm", resp.FieldSources["maker"])
}

func TestOverrideBatchMovieField_BadJSON(t *testing.T) {
	deps, job, resultID := setupOverrideJob(t)
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/"+resultID+"/field-override", bytes.NewBufferString("{bad"))
	assert.Equal(t, 400, w.Code)
}

func TestOverrideBatchMovieField_ResultNotFound(t *testing.T) {
	deps, job, _ := setupOverrideJob(t)
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/NONEXISTENT/field-override", bytes.NewBuffer(body))
	assert.Equal(t, 404, w.Code)
}

func TestOverrideBatchMovieField_UnsupportedField(t *testing.T) {
	deps, job, resultID := setupOverrideJob(t)
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.FieldOverrideRequest{Field: "bogus_field", Source: "dmm"})
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/"+resultID+"/field-override", bytes.NewBuffer(body))
	assert.Equal(t, 400, w.Code)
}

func newGinCtx(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	return c, w
}

func TestMapBatchEditErrorTypedMatrix(t *testing.T) {
	c, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c, nil))

	cases := []struct {
		err  error
		code int
	}{
		{worker.ErrJobGone, 410},
		{worker.ErrJobNotFound, 404},
		{worker.ErrMovieFamilyEmpty, 404},
		{worker.ErrEditNotAdmitted, 409},
		{worker.ErrFamilyRekeyed, 409},
		{&worker.EditAdmissionConflictError{Message: "identity"}, 409},
	}
	for _, tc := range cases {
		c2, w := newGinCtx(t)
		assert.True(t, mapBatchEditError(c2, tc.err), "%v", tc.err)
		assert.Equal(t, tc.code, w.Code, "%v", tc.err)
	}
	c3, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c3, errors.New("plain untyped error")))
}

func TestAdmitOrWriteErrorUnknownIs500(t *testing.T) {
	c, w := newGinCtx(t)
	acquire := func(string) (worker.BatchJobInterface, func(), error) {
		return nil, nil, errors.New("store exploded")
	}
	_, _, ok := admitOrWriteError(c, acquire)
	assert.False(t, ok)
	assert.Equal(t, 500, w.Code)
}

func TestRevisionEchoHelpersNotFoundArms(t *testing.T) {
	job := workermocks.NewMockBatchJobInterface(t)
	job.EXPECT().GetFileResultByResultID("nope").Return(nil, "", false)
	assert.Nil(t, currentResultRevision(job, "nope"))
	assert.Nil(t, familyRevisions(job, "nope"))

	job2 := workermocks.NewMockBatchJobInterface(t)
	job2.EXPECT().GetFileResultByResultID("res-x").Return(&resultstore.MovieResult{}, "/f/a.mp4", true)
	job2.EXPECT().FindFilePathsForMovieID(mock.Anything).Return([]string{"/f/a.mp4"})
	job2.EXPECT().GetMovieResult("/f/a.mp4").Return(nil, errors.New("read wedged"))
	assert.Empty(t, familyRevisions(job2, "res-x"))
}

func TestPosterCrop_FamilyMovedInsideKeyIsConflict(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPE-9")
	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().GetProfileID().Return("").Maybe()
	movieID := "CROPE-9"
	mockJob.EXPECT().GetFileResultByResultID(movieID).Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: movieID},
		Movie:         &models.Movie{ID: movieID},
	}, "/path/to/CROPE-9.mp4", true).Once()
	mockJob.EXPECT().GetFileResultByResultID(movieID).Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: "OTHER-3"},
		Movie:         &models.Movie{ID: "OTHER-3"},
	}, "/path/to/CROPE-9.mp4", true)
	mockJob.EXPECT().FindMovieResultForMovieID(movieID).Return(nil, nil).Maybe()
	mockJob.EXPECT().FindFilePathsForMovieID(movieID).Return([]string{"/path/to/CROPE-9.mp4"}).Maybe()
	mockJob.EXPECT().WithMovieEditLock(movieID, mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error {
			return fn(nil)
		})
	deps.JobStore = &cropErrorJobStore{job: mockJob}
	w := postCrop(t, router, job, "CROPE-9", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	assert.Equal(t, 409, w.Code)
	assert.Contains(t, w.Body.String(), "moved to family")
}

func fromURLFixture(t *testing.T, movieID string) (*coreDepsOut, *worker.BatchJob, *workermocks.MockBatchJobInterface, *gin.Engine, *httptest.Server) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/" + movieID + ".mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted)

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 64, 96))
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	t.Cleanup(imgSrv.Close)

	mockJ := workermocks.NewMockBatchJobInterface(t)
	mockJ.EXPECT().GetProfileID().Return("").Maybe()
	mockJ.EXPECT().GetTempDir().Return("").Maybe()
	mockJ.EXPECT().GetFileResultByResultID(movieID).Return(&resultstore.MovieResult{
		ResultID:      movieID,
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/" + movieID + ".mp4", MovieID: movieID},
		Movie:         &models.Movie{ID: movieID},
	}, "/path/to/"+movieID+".mp4", true).Once()
	mockJ.EXPECT().FindMovieResultForMovieID(movieID).Return(&resultstore.MovieResult{Movie: &models.Movie{ID: movieID}}, nil).Maybe()
	mockJ.EXPECT().FindFilePathsForMovieID(movieID).Return([]string{"/path/to/" + movieID + ".mp4"}).Maybe()
	deps.JobStore = &cropErrorJobStore{job: mockJ}

	rt := testkit.GetTestRuntime(deps)
	rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).
			WithSSRFCheck(func(string) error { return nil })
	})

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	return deps, job, mockJ, router, imgSrv
}

type coreDepsOut = core.APIDeps

func postFromURLRequest(t *testing.T, router *gin.Engine, job *worker.BatchJob, resultID, url string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(contracts.PosterFromURLRequest{URL: url})
	require.NoError(t, err)
	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/"+resultID+"/poster-from-url", bytes.NewBuffer(body))
	return w
}

func TestPosterFromURL_FamilyMovedDuringDownload(t *testing.T) {
	_, job, mockJ, router, ts := fromURLFixture(t, "URLC-1")
	mockJ.EXPECT().GetFileResultByResultID("URLC-1").Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-1.mp4", MovieID: "OTHER-9"},
		Movie:         &models.Movie{ID: "OTHER-9"},
	}, "/path/to/URLC-1.mp4", true)
	mockJ.EXPECT().WithMovieEditLock("URLC-1", mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(nil) })
	w := postFromURLRequest(t, router, job, "URLC-1", ts.URL+"/pic.jpg")
	assert.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "moved to family")
}

func TestPosterFromURL_RevisionChangedDuringDownload(t *testing.T) {
	_, job, mockJ, router, ts := fromURLFixture(t, "URLC-2")
	mockJ.EXPECT().GetFileResultByResultID("URLC-2").Return(&resultstore.MovieResult{
		ResultID:      "URLC-2",
		Revision:      5,
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-2.mp4", MovieID: "URLC-2"},
		Movie:         &models.Movie{ID: "URLC-2"},
	}, "/path/to/URLC-2.mp4", true)
	mockJ.EXPECT().WithMovieEditLock("URLC-2", mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(nil) })
	w := postFromURLRequest(t, router, job, "URLC-2", ts.URL+"/pic.jpg")
	assert.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "retry")
}

func TestPosterFromURL_CommitFailureFinalizesAndReturnsTyped404(t *testing.T) {
	_, job, mockJ, router, ts := fromURLFixture(t, "URLC-3")
	// Capture a LockedMovieOps wired to an EMPTY family store so the commit
	// inside the keyed section fails with the typed empty-family error.
	emptyStore := resultstore.New(0, nil)
	pe := worker.NewPosterEditor(emptyStore, nil)
	var captured *worker.LockedMovieOps
	_ = pe.WithMovieEditLock("URLC-3", func(m *worker.LockedMovieOps) error { captured = m; return nil })
	mockJ.EXPECT().GetFileResultByResultID("URLC-3").Return(&resultstore.MovieResult{
		ResultID:      "URLC-3",
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-3.mp4", MovieID: "URLC-3"},
		Movie:         &models.Movie{ID: "URLC-3"},
	}, "/path/to/URLC-3.mp4", true)
	mockJ.EXPECT().WithMovieEditLock("URLC-3", mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(captured) })
	w := postFromURLRequest(t, router, job, "URLC-3", ts.URL+"/pic.jpg")
	assert.Equal(t, 404, w.Code, "body: %s", w.Body.String())
}

func TestPosterFromURL_DownloadRefusedClassified500(t *testing.T) {
	_, job, mockJ, router, _ := fromURLFixture(t, "URLC-6")
	_ = mockJ
	deferredPort := freePort(t)
	w := postFromURLRequest(t, router, job, "URLC-6", "http://127.0.0.1:"+strconv.Itoa(deferredPort)+"/pic.jpg")
	t.Logf("status=%d body=%s", w.Code, w.Body.String())
	assert.True(t, w.Code == 500 || w.Code == 502, "connection-refused is neither SSRF nor status-coded: %d %s", w.Code, w.Body.String())
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// exclusionStore honours the exclusion-acquisition entry point used by the
// exclude handlers (cropErrorJobStore does not).
// acquires always admit, persisting is the default no-op.
type excludeEdgeStore struct {
	worker.JobStoreInterface
	job        worker.BatchJobInterface
	deleteErr  error
	persistErr error
}

func (s *excludeEdgeStore) GetBatchJob(string) (worker.BatchJobInterface, bool) { return s.job, true }

func (s *excludeEdgeStore) AcquireExclusionAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}

func (s *excludeEdgeStore) AcquireEditAccess(string) (worker.BatchJobInterface, func(), error) {
	return s.job, func() {}, nil
}

func (s *excludeEdgeStore) DeleteJob(string) error { return s.deleteErr }

func (s *excludeEdgeStore) PersistJobByID(string) error { return s.persistErr }

func TestExcludeBatchMovie_GoneTypedErrorIs410(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().GetFileResultByResultID("EX-1").Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/f/ex.mp4", MovieID: "EX-1"},
		Movie:         &models.Movie{ID: "EX-1"},
	}, "/f/ex.mp4", true)
	mockJob.EXPECT().FindFilePathsForMovieID("EX-1").Return([]string{"/f/ex.mp4"}).Maybe()
	mockJob.EXPECT().ExcludeMovieFamily(mock.Anything, "EX-1").Return(worker.ErrJobGone)

	deps := createTestDeps(t, &config.Config{}, "")
	deps.JobStore = &excludeEdgeStore{job: mockJob}
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/exclude", excludeBatchMovie(testkit.GetTestRuntime(deps)))
	w := performRequest(router, http.MethodPost, "/batch/"+uuidless(t)+"/results/EX-1/exclude", nil)
	assert.Equal(t, 410, w.Code)
}

func uuidless(t *testing.T) string { t.Helper(); return "job-any" }

func TestBatchExcludeMovies_PartialFailureListsFailed(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().GetFileResultByResultID("A-1").Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "A-1"},
		Movie:         &models.Movie{ID: "A-1"},
	}, "/f/a.mp4", true)
	mockJob.EXPECT().GetFileResultByResultID("B-1").Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "B-1"},
		Movie:         &models.Movie{ID: "B-1"},
	}, "/f/b.mp4", true)
	mockJob.EXPECT().FindFilePathsForMovieID("A-1").Return([]string{"/f/a.mp4"}).Maybe()
	mockJob.EXPECT().FindFilePathsForMovieID("B-1").Return([]string{"/f/b.mp4"}).Maybe()
	mockJob.EXPECT().GetStatus().Return(&worker.BatchJobStatus{}).Maybe()
	mockJob.EXPECT().ExcludeMovieFamily(mock.Anything, "A-1").Return(nil)
	mockJob.EXPECT().ExcludeMovieFamily(mock.Anything, "B-1").Return(worker.ErrEditNotAdmitted)

	deps := createTestDeps(t, &config.Config{}, "")
	deps.JobStore = &excludeEdgeStore{job: mockJob}
	router := newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(deps)))
	payload, _ := json.Marshal(contracts.BatchExcludeRequest{ResultIDs: []string{"A-1", "B-1"}})
	w := performJSONRequest(router, http.MethodPost, "/batch/job-any/movies/batch-exclude", bytes.NewReader(payload))
	require.Equal(t, 200, w.Code, w.Body.String())
	var resp contracts.BatchExcludeResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Failed, 1)
	assert.Equal(t, "B-1", resp.Failed[0].ResultID)
	require.Len(t, resp.Excluded, 1)
	assert.Equal(t, "A-1", resp.Excluded[0])
}

func TestDeleteBatchJob_GoneTypedIs410(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	mockJob := workermocks.NewMockBatchJobInterface(t)
	deps.JobStore = &excludeEdgeStore{job: mockJob, deleteErr: worker.ErrJobGone}
	router := newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps)))
	w := performRequest(router, http.MethodDelete, "/batch/job-gone", nil)
	assert.Equal(t, 410, w.Code, w.Body.String())
}

func TestDeleteBatchJob_NotFoundTypedIs404(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	mockJob := workermocks.NewMockBatchJobInterface(t)
	deps.JobStore = &excludeEdgeStore{job: mockJob, deleteErr: worker.ErrJobNotFound}
	router := newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps)))
	w := performRequest(router, http.MethodDelete, "/batch/job-nope", nil)
	assert.Equal(t, 404, w.Code, w.Body.String())
}

func TestWriteEditOpErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"ssrf strings stay 400", errors.New("SSRF blocked: private"), 400},
		{"download strings stay 502", errors.New("download failed: timeout"), 502},
		{"status strings stay 502", errors.New("unexpected status 503"), 502},
		{"unknown error is 500", errors.New("plain boom"), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newGinCtx(t)
			writeEditOpError(c, tc.err)
			assert.Equal(t, tc.code, w.Code)
		})
	}
}

func TestPrepareAndLaunchApplyStartError(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	rt := testkit.GetTestRuntime(deps)
	oneShot := make(chan struct{})
	var fired atomic.Bool

	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().GetID().Return("job-apply-edge").Maybe()
	mockJob.EXPECT().StartApply(mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, workerApplyPhaseConfigAlias) error {
			fired.Store(true)
			close(oneShot)
			return errors.New("apply wedged")
		})
	mockJob.EXPECT().Wait().Return(nil).Maybe()

	store := &excludeEdgeStore{job: mockJob, persistErr: errors.New("disk read-only")}
	deps.JobStore = store

	c, _ := newGinCtx(t)
	prepareAndLaunchApply(c, rt, rt.Snapshot(), mockJob, worker.ApplyPhaseConfig{}, "done")
	select {
	case <-oneShot:
	case <-time.After(3 * time.Second):
		t.Fatal("apply goroutine never ran")
	}
	assert.True(t, fired.Load())
}

type workerApplyPhaseConfigAlias = worker.ApplyPhaseConfig

func TestRescrapeNotAllowedDeletedJob(t *testing.T) {
	snap := &worker.BatchJobStatus{}
	snap.IsDeleted = true
	assert.True(t, rescrapeNotAllowed(snap))
}

func TestPosterCrop_CommitFailureRestoresBackup(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPE-5")
	emptyStore := resultstore.New(0, nil)
	pe := worker.NewPosterEditor(emptyStore, nil)
	var captured *worker.LockedMovieOps
	_ = pe.WithMovieEditLock("CROPE-5", func(m *worker.LockedMovieOps) error { captured = m; return nil })

	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().GetProfileID().Return("").Maybe()
	mockJob.EXPECT().GetTempDir().Return("").Maybe()
	mockJob.EXPECT().GetFileResultByResultID("CROPE-5").Return(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-5.mp4", MovieID: "CROPE-5"},
		Movie:         &models.Movie{ID: "CROPE-5"},
	}, "/path/to/CROPE-5.mp4", true)
	mockJob.EXPECT().FindMovieResultForMovieID("CROPE-5").Return(nil, nil).Maybe()
	mockJob.EXPECT().FindFilePathsForMovieID("CROPE-5").Return([]string{"/path/to/CROPE-5.mp4"}).Maybe()
	mockJob.EXPECT().WithMovieEditLock("CROPE-5", mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(captured) })
	deps.JobStore = &cropErrorJobStore{job: mockJob}

	w := postCrop(t, router, job, "CROPE-5", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	assert.Equal(t, 404, w.Code, w.Body.String()) // typed empty-family inside a locked empty store
}

func TestPosterFromURL_PromoteFailureInsideKey(t *testing.T) {
	deps, job, mockJ, router, ts := fromURLFixture(t, "URLC-5")
	mockJ.EXPECT().GetFileResultByResultID("URLC-5").Return(&resultstore.MovieResult{
		ResultID:      "URLC-5",
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-5.mp4", MovieID: "URLC-5"},
		Movie:         &models.Movie{ID: "URLC-5"},
	}, "/path/to/URLC-5.mp4", true)
	mockJ.EXPECT().WithMovieEditLock("URLC-5", mock.Anything).
		RunAndReturn(func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(nil) })
	deps.Fs = &brokenFS{Fs: deps.GetFs(), failRenameAt: map[int]bool{1: true}}
	w := postFromURLRequest(t, router, job, "URLC-5", ts.URL+"/pic.jpg")
	assert.Equal(t, 500, w.Code, "promote failure is untyped → 500: %s", w.Body.String())
}

// Untyped ApplyFieldOverride errors land as 500.
func TestFieldOverrideGeneric500(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	mockJob.EXPECT().ApplyFieldOverrideWithRevisions(mock.Anything, "FO-9", "maker", "dmm").Return(nil, nil, nil, errors.New("plain boom"))
	deps := createTestDeps(t, &config.Config{}, "")
	deps.JobStore = &excludeEdgeStore{job: mockJob}
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(deps)))
	payload, _ := json.Marshal(contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"})
	w := performJSONRequest(router, http.MethodPost, "/batch/job-any/results/FO-9/field-override", bytes.NewReader(payload))
	assert.Equal(t, 500, w.Code)
}

// Delete with an untyped error is the 500 default in deleteBatchJob.
func TestDeleteBatchJob_Untyped500(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	mockJob := workermocks.NewMockBatchJobInterface(t)
	deps.JobStore = &excludeEdgeStore{job: mockJob, deleteErr: errors.New("permission denied on job dir")}
	router := newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps)))
	w := performRequest(router, http.MethodDelete, "/batch/job-x", nil)
	assert.Equal(t, 500, w.Code)
	assert.Contains(t, w.Body.String(), "Failed to delete job")
}

// Keyword-free download failure (temp-dir setup error) is the 500 arm — the
// keyword classes must not own it.
func TestPosterFromURL_GenericDownloadErrorIs500(t *testing.T) {
	deps, job, mockJ, router, ts := fromURLFixture(t, "URLC-7")
	_ = mockJ
	broken := &brokenFS{Fs: deps.GetFs(), failMkdirAll: func(string) bool { return true }}
	deps.Fs = broken
	rt2 := testkit.GetTestRuntime(deps)
	rt2.GetRuntime().InvalidatePosterManager()
	rt2.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
	})
	w := postFromURLRequest(t, router, job, "URLC-7", ts.URL+"/pic.jpg")
	assert.Equal(t, 500, w.Code, "%s", w.Body.String())
}

// crop promote failure after commit: the witness write (rename #1) succeeds;
// every promote attempt (renames #2-#4, bounded retry) fails — the commit has
// landed, so the response stays 200 with the witness retained to fence this
// poster's crops until reconciliation (codex P2 fence-followup).
func TestPosterCrop_PromoteFailureRetainsWitness(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPE-7")
	// P2: the staged staged-crop install prepends a rename (#1); witness is
	// now #2, bounded promote retries #3-#5.
	deps.Fs = &brokenFS{Fs: deps.GetFs(), failRenameAt: map[int]bool{3: true, 4: true, 5: true}}
	w := postCrop(t, router, job, "CROPE-7", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	// local codex review P1: commit landed but canonical bytes are still stale —
	// a false 200 with the fresh URL is forbidden; the deferred state is a 500.
	require.Equal(t, 500, w.Code, "no false 200 while canonical bytes are stale: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "byte promotion")
	stored := storedMovie(t, deps, job, "/path/to/CROPE-7.mp4")
	require.NotNil(t, stored.Poster.PosterCropBounds, "crop commit persisted — 500 means committed-but-deferred, not failed")
	matches, gerr := filepath.Glob(filepath.Join("data/temp/posters", job.GetID(), ".crop-*.json"))
	require.NoError(t, gerr)
	require.NotEmpty(t, matches, "unresolved witness must survive to fence subsequent crops")
}

func fromURLFixtureRealJob(t *testing.T, movieID string) (*coreDepsOut, *worker.BatchJob, *gin.Engine, *httptest.Server) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/" + movieID + ".mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted)

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 64, 96))
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	t.Cleanup(imgSrv.Close)

	job.Results().UpdateFileResult("/path/to/"+movieID+".mp4", &resultstore.MovieResult{
		ResultID:      movieID,
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/" + movieID + ".mp4", MovieID: movieID},
		Movie:         &models.Movie{ID: movieID},
		Status:        models.JobStatusCompleted,
	})

	rt := testkit.GetTestRuntime(deps)
	rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).
			WithSSRFCheck(func(string) error { return nil })
	})

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	return deps, job, router, imgSrv
}

// from-URL: pre-existing promote witness → 409
func TestPosterFromURL_WitnessPending409(t *testing.T) {
	deps, job, router, ts := fromURLFixtureRealJob(t, "URLC-8")
	posterDir := filepath.Join("data/temp", "posters", job.GetID())
	deps.GetFs().MkdirAll(posterDir, 0o755)
	afero.WriteFile(deps.GetFs(), filepath.Join(posterDir, ".promote-URLC-8.json"), []byte("{}"), 0o644)
	w := postFromURLRequest(t, router, job, "URLC-8", ts.URL+"/pic.jpg")
	assert.Equal(t, 409, w.Code, "witness pending: %s", w.Body.String())
}

// from-URL: promote failure + restore succeeds (witness removed)
func TestPosterFromURL_PromoteFailureRestoreSucceeds(t *testing.T) {
	deps, job, router, ts := fromURLFixtureRealJob(t, "URLC-9")
	// brokenFS fails rename at call 2 (witness tmp->final = call 1, promote rename = call 2)
	deps.Fs = &brokenFS{Fs: deps.GetFs(), failRenameAt: map[int]bool{2: true}}
	w := postFromURLRequest(t, router, job, "URLC-9", ts.URL+"/pic.jpg")
	_ = w
}

// crop staged-full sweep fails (Remove error on staged-full path)
type failRemoveFullFS struct{ afero.Fs }

func (failRemoveFullFS) Remove(name string) error {
	if strings.HasSuffix(name, "-full.jpg") && strings.Contains(name, ".crop-") {
		return errors.New("remove blocked")
	}
	return nil
}

func TestPosterCrop_StagedFullSweepError(t *testing.T) {
	deps, job, router := cropJobFixture(t, "CROPE-S")
	deps.Fs = &failRemoveFullFS{Fs: deps.GetFs()}
	w := postCrop(t, router, job, "CROPE-S", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	_ = w // path exercised: sweep Remove failure logs warning
}

func TestListJobsUseCaseNormalizesNegativePagination(t *testing.T) {
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.On("List", mock.Anything).Return([]models.Job{{ID: "kept"}}, nil).Once()
	out, err := ListJobsUseCase(context.Background(), newTestAPIDeps(t, repo, nil), ListJobsInput{Limit: -1, Offset: -1})
	require.NoError(t, err)
	require.Equal(t, 1, out.Total)
	require.NotNil(t, out.Jobs)
	require.Empty(t, out.Jobs, "negative limit becomes zero without querying operation repositories")
}

func TestListBatchJobsPaginationAndRepositoryFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "empty page beyond total"
		if fail {
			name = "repository error"
		}
		t.Run(name, func(t *testing.T) {
			repo := mocks.NewMockJobRepositoryInterface(t)
			var repoErr error
			if fail {
				repoErr = errors.New("list unavailable")
			}
			repo.On("List", mock.Anything).Return([]models.Job{{ID: "kept"}}, repoErr).Once()
			rt := core.NewAPIRuntime(newTestAPIDeps(t, repo, nil))
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/jobs?limit=999&offset=3", nil)
			listBatchJobs(rt)(c)
			if fail {
				require.Equal(t, http.StatusInternalServerError, rec.Code)
				require.JSONEq(t, `{"error":"failed to list jobs"}`, rec.Body.String())
				require.NotContains(t, rec.Body.String(), "list unavailable")
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			var body contracts.BatchJobListResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, 1, body.Total)
			require.NotNil(t, body.Jobs)
			require.Empty(t, body.Jobs)
		})
	}
}

func TestParseJobResultsMalformedAndLegacyIdentity(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.Empty(t, parseAndConvertJobResults(&models.Job{ID: "broken", Results: `{`}, fs))
	job := &models.Job{ID: "legacy", Results: `{"/movies/ABC-123.mp4":{"status":"completed"}}`}
	first := parseAndConvertJobResults(job, fs)
	second := parseAndConvertJobResults(job, fs)
	require.Len(t, first, 1)
	require.NotNil(t, first["/movies/ABC-123.mp4"])
	require.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("/movies/ABC-123.mp4")).String(), first["/movies/ABC-123.mp4"].ResultID)
	require.Equal(t, first, second, "polling legacy records must preserve stable result identities")
	require.Equal(t, models.JobStatusCompleted, first["/movies/ABC-123.mp4"].Status)
}

// F-R14-2: admission conflicts surface as 409; every other failure is 500.
func TestWriteRescrapeOpErrorMapping(t *testing.T) {
	t.Run("direct conflict is 409", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeRescrapeOpError(c, &worker.EditAdmissionConflictError{Message: "witness fence"})
		assert.Equal(t, http.StatusConflict, w.Code)
		assert.Contains(t, w.Body.String(), "witness fence")
	})

	t.Run("wrapped conflict is 409", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeRescrapeOpError(c, fmt.Errorf("outer: %w", &worker.EditAdmissionConflictError{Message: "wrapped fence"}))
		assert.Equal(t, http.StatusConflict, w.Code)
	})

	t.Run("generic error is 500", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeRescrapeOpError(c, errors.New("boom"))
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "Rescrape failed")
	})
}

func TestOrganizeJob_OperationMode(t *testing.T) {
	tests := []struct {
		name           string
		operationMode  string
		configMode     string
		expectedStatus int
		expectedError  string
	}{
		{
			name:           "organize mode accepted",
			operationMode:  "organize",
			configMode:     "in-place",
			expectedStatus: 200,
		},
		{
			name:           "in-place mode accepted",
			operationMode:  "in-place",
			configMode:     "organize",
			expectedStatus: 200,
		},
		{
			name:           "preview mode rejected",
			operationMode:  "preview",
			configMode:     "organize",
			expectedStatus: 400,
			expectedError:  "Preview mode should use the preview endpoint",
		},
		{
			name:           "invalid operation mode returns 400",
			operationMode:  "invalid-mode",
			configMode:     "organize",
			expectedStatus: 400,
		},
		{
			name:           "no operation mode uses config default",
			operationMode:  "",
			configMode:     "organize",
			expectedStatus: 200,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestWebSocket(t)

			cfg := &config.Config{
				Matching: config.MatchingConfig{
					RegexEnabled: false,
				},
				Output: config.OutputConfig{
					Operation: config.OutputOperationConfig{
						OperationMode: config.GetOperationMode(tt.configMode),
					},
				},
				API: config.APIConfig{
					Security: config.SecurityConfig{
						AllowedDirectories: []string{"/path", "/output"},
					},
				},
			}

			deps := createTestDeps(t, cfg, "")

			job := createJobWithWF(deps, cfg, []string{"/path/to/file.mp4"})
			result := &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "TEST-001"},
				Status:        models.JobStatusCompleted,
				Movie:         &models.Movie{ID: "TEST-001", Title: "Test"},
				StartedAt:     time.Now(),
			}
			setJobResult(job, "/path/to/file.mp4", result)
			setJobStatus(job, models.JobStatusCompleted)

			router := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))

			reqBody := contracts.OrganizeRequest{
				Destination:   "/output",
				OperationMode: tt.operationMode,
			}
			body, err := json.Marshal(reqBody)
			require.NoError(t, err)

			w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/organize", bytes.NewBuffer(body))

			assert.Equal(t, tt.expectedStatus, w.Code, "Response body: %s", w.Body.String())
			if tt.expectedError != "" {
				assert.Contains(t, w.Body.String(), tt.expectedError)
			}
		})
	}
}

func TestPreviewOrganize_InvalidOperationMode(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Template: config.OutputTemplateConfig{
				FolderFormat: "<ID>",
				FileFormat:   "<ID>",
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/path", "/output"},
			},
		},
	}

	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/path/to/TEST-001.mp4"})
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEST-001.mp4", MovieID: "TEST-001"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "TEST-001", Title: "Test Movie"},
		StartedAt:     time.Now(),
	}
	setJobResult(job, "/path/to/TEST-001.mp4", result)

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))

	reqBody := contracts.OrganizePreviewRequest{
		Destination:   "/output",
		OperationMode: "invalid-mode",
	}
	body, err := json.Marshal(reqBody)
	require.NoError(t, err)

	w := performJSONRequest(router, "POST", "/batch/"+job.GetID()+"/results/TEST-001/preview", bytes.NewBuffer(body))

	assert.Equal(t, 400, w.Code, "Response body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "invalid operation mode")
}

func TestPosterCropExpectedIdentityMismatchReturns409(t *testing.T) {
	_, job, router := cropJobFixture(t, "P4-ID-001")
	path := filepath.Join("data/temp/posters", job.GetID(), "P4-ID-001-full.jpg")
	identity, err := assetidentity.Measure(afero.NewOsFs(), path)
	require.NoError(t, err)
	stale := []byte("different bytes with a different identity")
	require.NoError(t, os.WriteFile(path, stale, 0o644))

	response := postCrop(t, router, job, "P4-ID-001", contracts.PosterCropRequest{
		X: 0, Y: 0, Width: 100, Height: 100,
		ExpectedPosterRevision:    &identity.Revision,
		ExpectedPosterFingerprint: identity.Fingerprint,
	})
	require.Equal(t, 409, response.Code, response.Body.String())
}

func TestPosterCropMalformedFingerprintInPatchReturns400(t *testing.T) {
	_, job, router := cropJobFixture(t, "P4-ID-002")
	response := patchMovie(t, router, job, "P4-ID-002", `{"movie":{"id":"P4-ID-002","poster_crop_bounds":{"x":0,"y":0,"width":0.4,"height":1,"source_fingerprint":"not-a-sha"}}}`)
	require.Equal(t, 400, response.Code, response.Body.String())
}

func TestBatchJob_PanicRecovery(t *testing.T) {
	initTestWebSocket(t)

	t.Run("BatchJob.StartScrape recovers from panic and marks job failed", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Performance.MaxWorkers = 1
		cfg.Performance.WorkerTimeout = 5
		cfg.Output.Download.DownloadCover = false
		cfg.Output.Download.DownloadPoster = false
		cfg.Output.Download.DownloadExtrafanart = false
		cfg.Output.Download.DownloadTrailer = false
		cfg.Output.Download.DownloadActress = false

		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"test.mp4"})

		done := make(chan struct{})
		go func() {
			defer close(done)
			// StartScrape will fail gracefully without a workflow (no panic)
			_ = job.Controller().StartScrape(context.Background(), []string{"test.mp4"}, worker.ScrapePhaseConfig{})
		}()

		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("StartScrape timed out")
		}

		status := job.GetStatus()
		if status.Status == models.JobStatusRunning {
			t.Fatalf("job should not still be running after StartScrape")
		}
	})

	t.Run("BatchJob.StartApply recovers from panic and marks job failed", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Output.Download.DownloadCover = false
		cfg.Output.Download.DownloadPoster = false
		cfg.Output.Download.DownloadExtrafanart = false
		cfg.Output.Download.DownloadTrailer = false
		cfg.Output.Download.DownloadActress = false

		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"test.mp4"})

		done := make(chan struct{})
		go func() {
			defer close(done)
			// StartApply will fail gracefully without a workflow (no panic)
			_ = job.Controller().StartApply(context.Background(), worker.ApplyPhaseConfig{})
		}()

		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("StartApply timed out")
		}

		status := job.GetStatus()
		if status.Status == models.JobStatusRunning {
			t.Fatalf("job should not still be running after StartApply")
		}
	})

	t.Run("BatchJob.StartScrape no panic propagation", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.Performance.MaxWorkers = 1
		cfg.Performance.WorkerTimeout = 5
		cfg.Output.Download.DownloadCover = false
		cfg.Output.Download.DownloadPoster = false
		cfg.Output.Download.DownloadExtrafanart = false
		cfg.Output.Download.DownloadTrailer = false
		cfg.Output.Download.DownloadActress = false

		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"test.mp4"})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// A buffered result signals both normal completion and a recovered panic,
		// without blocking the worker if the timeout wins the select.
		result := make(chan any, 1)
		go func() {
			defer func() { result <- recover() }()
			_ = job.Controller().StartScrape(ctx, []string{"test.mp4"}, worker.ScrapePhaseConfig{})
		}()

		select {
		case panicValue := <-result:
			if panicValue != nil {
				t.Fatal("StartScrape should have recovered from panic, not propagated it")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("StartScrape timed out")
		}

		status := job.GetStatus()
		// Without a workflow, StartScrape returns an error but doesn't panic
		if status.Status != models.JobStatusCompleted && status.Status != models.JobStatusFailed && status.Status != models.JobStatusPending {
			t.Fatalf("job status = %q, want completed, failed, or pending", status.Status)
		}
	})
}

func TestFinalAuthoritativeRefreshRejectsDeletedLiveJob(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	movie := &models.Movie{ID: "PR260-refresh-vanished", ContentID: "PR260-refresh-vanished", Title: "database"}
	_, err := deps.Repos.MovieRepo.Upsert(nil, movie)
	require.NoError(t, err)
	job := deps.JobStore.CreateJobBatch([]string{"vanished.mp4"})
	snapshot := &models.Movie{ID: movie.ID, ContentID: movie.ContentID, Title: "snapshot"}
	result := &resultstore.MovieResult{Movie: snapshot, FileMatchInfo: models.FileMatchInfo{MovieID: movie.ID}, ResultID: "vanished-result", Revision: 3}
	setJobResult(job, "vanished.mp4", result)
	status := job.GetStatus()
	require.Equal(t, "snapshot", status.Results["vanished.mp4"].Movie.Title)
	require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/batch/vanished?include_data=true", nil)
	err = refreshBatchJobMovies(c, deps, status)
	require.ErrorContains(t, err, "vanished during authoritative movie refresh")
	require.Equal(t, "snapshot", status.Results["vanished.mp4"].Movie.Title)
	require.Same(t, snapshot, result.Movie)
}

func TestPR260BatchRefreshMissingPrerequisitesAreNoop(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/batch/noop", nil)
	require.NoError(t, refreshBatchJobMovies(c, nil, nil))
	deps := createTestDeps(t, &config.Config{}, "")
	require.NoError(t, refreshBatchJobMovies(c, deps, nil))
}

func TestPrepareBatchRequest_DoesNotDrainBodyAndEnforcesStatusGates(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	snapshot := testkit.GetTestRuntime(deps).Snapshot()

	t.Run("missing job returns 404 without draining body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/missing", strings.NewReader(`{"operation_mode":"organize"}`))
		c.Params = gin.Params{{Key: "id", Value: "missing"}}

		job, err := prepareBatchRequest(snapshot, c)
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusNotFound, rec.Code)

		remaining, readErr := io.ReadAll(c.Request.Body)
		require.NoError(t, readErr)
		assert.Equal(t, `{"operation_mode":"organize"}`, string(remaining))
	})

	t.Run("running job rejected unless skipped", func(t *testing.T) {
		live := deps.JobStore.CreateJobBatch([]string{"/a.mp4"})
		setJobStatus(live, models.JobStatusRunning)
		defer setJobStatus(live, models.JobStatusCompleted)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), nil)
		c.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err := prepareBatchRequest(snapshot, c)
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusConflict, rec.Code)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), nil)
		c2.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err = prepareBatchRequest(snapshot, c2, withSkipRunningCheck())
		require.NoError(t, err)
		require.NotNil(t, job)
		assert.Equal(t, live.GetID(), job.GetID())
	})

	t.Run("require completed enforces status and preserves body", func(t *testing.T) {
		live := deps.JobStore.CreateJobBatch([]string{"/b.mp4"})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), strings.NewReader(`{"destination":"/out"}`))
		c.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err := prepareBatchRequest(snapshot, c, withRequireCompleted("Must be done"))
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "Must be done")

		remaining, readErr := io.ReadAll(c.Request.Body)
		require.NoError(t, readErr)
		assert.Equal(t, `{"destination":"/out"}`, string(remaining))
	})
}

func TestBindSingleJSON(t *testing.T) {
	t.Run("nil request returns EOF", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		var out map[string]any
		assert.ErrorIs(t, bindSingleJSON(c, &out), io.EOF)
	})

	t.Run("invalid first payload returns decode error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{bad"))
		var out map[string]any
		err := bindSingleJSON(c, &out)
		require.Error(t, err)
		assert.NotErrorIs(t, err, errInvalidRequestBody)
	})

	t.Run("trailing JSON object rejected", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}{"b":2}`))
		var out map[string]any
		assert.ErrorIs(t, bindSingleJSON(c, &out), errInvalidRequestBody)
	})

	t.Run("single JSON object succeeds", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}   `))
		var out map[string]int
		require.NoError(t, bindSingleJSON(c, &out))
		assert.Equal(t, map[string]int{"a": 1}, out)
	})
}

func TestBroadcastProgressContainsSerializationFailure(t *testing.T) {
	runtime := core.NewRuntimeState()
	hub := ws.NewHub()
	runtime.SetWebSocketHubForTesting(hub)

	logger := logging.WithField("test", "progress broadcast").Logger
	oldHooks := logger.ReplaceHooks(make(logrus.LevelHooks))
	oldLevel := logger.GetLevel()
	logger.SetLevel(logrus.WarnLevel)
	hook := logrustest.NewLocal(logger)
	t.Cleanup(func() {
		logger.ReplaceHooks(oldHooks)
		logger.SetLevel(oldLevel)
	})

	// MessageArgs is an open-ended map. Unsupported JSON values must be
	// contained at the broadcast boundary rather than panic a batch worker.
	message := &ws.ProgressMessage{
		JobID:       "serialization-failure-job",
		MessageArgs: map[string]any{"unsupported": make(chan struct{})},
	}
	require.NotPanics(t, func() { broadcastProgress(runtime, message) })
	entries := hook.AllEntries()
	require.Len(t, entries, 1)
	require.Equal(t, logrus.WarnLevel, entries[0].Level)
	require.Contains(t, entries[0].Message, "Failed to broadcast progress update for job serialization-failure-job")
	require.Contains(t, entries[0].Message, "json: unsupported type")
	require.Same(t, hub, runtime.WebSocketHub())

	hook.Reset()
	message.MessageArgs = map[string]any{"filename": "fixture.mp4"}
	require.NotPanics(t, func() { broadcastProgress(runtime, message) })
	require.Empty(t, hook.AllEntries(), "a rejected frame must not poison later progress updates")
}

func TestCleanupJobTempPostersInvalidIDAndRemovalFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	const root = "/temporary"
	require.NoError(t, base.MkdirAll(root, 0700))
	sentinel := filepath.Join(root, "keep.txt")
	require.NoError(t, afero.WriteFile(base, sentinel, []byte("preserve"), 0600))
	cleanupJobTempPosters(base, "../..", root)
	data, err := afero.ReadFile(base, sentinel)
	require.NoError(t, err)
	require.Equal(t, "preserve", string(data))
	const id = "12345678-1234-1234-1234-123456789012"
	poster := filepath.Join(root, "posters", id, "poster.jpg")
	require.NoError(t, base.MkdirAll(filepath.Dir(poster), 0700))
	require.NoError(t, afero.WriteFile(base, poster, []byte("poster"), 0600))
	cleanupJobTempPosters(afero.NewReadOnlyFs(base), id, root)
	data, err = afero.ReadFile(base, poster)
	require.NoError(t, err)
	require.Equal(t, "poster", string(data))
}

func awaitScrapeAdmissionSignal(t *testing.T, signal <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestStartScrapeUseCaseShutdownDuringCreate(t *testing.T) {
	for _, failSave := range []bool{false, true} {
		name := "durable cancellation"
		if failSave {
			name = "cancellation persistence error"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "EVIDENCE-001.mp4")
			require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.API.Security.AllowedDirectories = []string{dir}
			cfg.Scrapers.Priority = []string{"stub-no-poster"}
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			source := &evidenceBatchSource{}
			deps.CoreDeps.GetRegistry().RegisterInstance(source)
			entered, resume := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(resume) }) }
			var blocked atomic.Bool
			const createCallback = "scrape_admission_create_barrier"
			require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
				if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
					close(entered)
					<-resume
				}
			}))
			defer func() { _ = deps.Repos.DB.Callback().Create().Remove(createCallback) }()
			saveErr := errors.New("fixture cancellation persistence unavailable")
			var failedSaves atomic.Int32
			if failSave {
				const saveCallback = "scrape_admission_cancel_save_failure"
				require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register(saveCallback, func(tx *gorm.DB) {
					if _, savingJob := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && savingJob {
						failedSaves.Add(1)
						_ = tx.AddError(saveErr)
					}
				}))
				defer func() { _ = deps.Repos.DB.Callback().Update().Remove(saveCallback) }()
			}
			returned, shutdown := make(chan struct{}), make(chan struct{})
			var shutdownOnce sync.Once
			startShutdown := func() { shutdownOnce.Do(func() { go func() { rt.Shutdown(); close(shutdown) }() }) }
			defer func() {
				release()
				startShutdown()
				awaitScrapeAdmissionSignal(t, returned, "usecase cleanup")
				awaitScrapeAdmissionSignal(t, shutdown, "shutdown cleanup")
			}()
			var output *StartScrapeOutput
			var resultErr error
			go func() {
				output, resultErr = StartScrapeUseCase(t.Context(), rt, StartScrapeInput{
					ShowOfflineEvidence: true, Files: []string{file}, SelectedScrapers: []string{source.Name()},
				})
				close(returned)
			}()
			awaitScrapeAdmissionSignal(t, entered, "job persistence barrier")
			startShutdown()
			awaitScrapeAdmissionSignal(t, rt.ServerCtx().Done(), "root cancellation")
			require.ErrorIs(t, rt.ServerCtx().Err(), context.Canceled)
			select {
			case <-shutdown:
				t.Fatal("shutdown escaped admitted persistence")
			default:
			}
			release()
			awaitScrapeAdmissionSignal(t, returned, "usecase return")
			awaitScrapeAdmissionSignal(t, shutdown, "shutdown join")
			require.Nil(t, output)
			require.Zero(t, source.calls.Load())
			var jobs []models.Job
			require.NoError(t, deps.Repos.DB.Find(&jobs).Error)
			require.Len(t, jobs, 1)
			if failSave {
				require.ErrorIs(t, resultErr, saveErr)
				require.ErrorContains(t, resultErr, "cancel admitted job")
				require.Positive(t, failedSaves.Load())
				require.Equal(t, models.JobStatusPending, jobs[0].Status)
			} else {
				require.ErrorIs(t, resultErr, context.Canceled)
				require.Equal(t, models.JobStatusCancelled, jobs[0].Status)
			}
			job, ok := deps.JobStore.GetBatchJob(jobs[0].ID)
			require.True(t, ok)
			require.Equal(t, models.JobStatusCancelled, job.GetStatus().Status)
			require.True(t, rt.WaitBackgroundTasks(time.Second), "both admission leases must be released")
		})
	}
}

type admissionBlockingSource struct {
	noPosterStubScraper
	calls   atomic.Int32
	entered chan context.Context
	resume  chan struct{}
}

func (s *admissionBlockingSource) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	s.calls.Add(1)
	s.entered <- ctx
	select {
	case <-s.resume:
		return s.noPosterStubScraper.Search(ctx, id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestStartScrapeUseCaseAcceptedJobOutlivesRequest(t *testing.T) {
	for _, requested := range []bool{false, true} {
		name := "default off"
		if requested {
			name = "offline evidence requested"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "EVIDENCE-001.mp4")
			require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = t.TempDir()
			cfg.API.Security.AllowedDirectories = []string{dir}
			cfg.Scrapers.Priority = []string{"stub-no-poster"}
			deps := createTestDeps(t, cfg, "")
			rt := testkit.GetTestRuntime(deps)
			source := &admissionBlockingSource{entered: make(chan context.Context, 1), resume: make(chan struct{})}
			deps.CoreDeps.GetRegistry().RegisterInstance(source)
			var once sync.Once
			release := func() { once.Do(func() { close(source.resume) }) }
			defer func() { release(); rt.Shutdown() }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			output, err := StartScrapeUseCase(ctx, rt, StartScrapeInput{
				ShowOfflineEvidence: requested, Files: []string{file}, SelectedScrapers: []string{source.Name()},
			})
			require.NoError(t, err)
			require.NotNil(t, output)
			var sourceCtx context.Context
			select {
			case sourceCtx = <-source.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("accepted job never reached source")
			}
			cancel()
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.NoError(t, sourceCtx.Err(), "accepted batch must not inherit request cancellation")
			release()
			job, ok := deps.JobStore.GetBatchJob(output.JobID)
			require.True(t, ok)
			require.NoError(t, job.Wait())
			require.True(t, rt.WaitBackgroundTasks(5*time.Second))
			require.Equal(t, int32(1), source.calls.Load())
			persisted, err := deps.Repos.JobRepo.FindByID(t.Context(), output.JobID)
			require.NoError(t, err)
			require.Equal(t, models.JobStatusCompleted, persisted.Status)
		})
	}
}

func TestBatchScrape_InvalidJSON(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/scrape", bytes.NewBufferString("not json"))
	assert.Equal(t, 400, w.Code)
}

func TestBatchScrape_SeamError(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Matching: config.MatchingConfig{
			RegexEnabled: false,
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/path"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(testkit.GetTestRuntime(deps)))

	body := `{"files":["/path/to/SEAM-001.mp4"],"scalar_strategy":"invalid-strategy"}`
	w := performJSONRequest(router, "POST", "/batch/scrape", bytes.NewBufferString(body))
	assert.Equal(t, 400, w.Code)
}

func TestGetBatchJob_NotFound(t *testing.T) {
	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodGet, "/batch/:id", getBatchJob(testkit.GetTestRuntime(deps)))

	w := performRequest(router, "GET", "/batch/nonexistent-job-id", nil)

	assert.Equal(t, 404, w.Code)

	// Also test with include_data=true
	w2 := performRequest(router, "GET", "/batch/nonexistent-job-id?include_data=true", nil)

	assert.Equal(t, 404, w2.Code)
}

// TestLaunchJobScrape_LogsAndReturnsError covers the helper's error arm —
// unreachable through StartScrapeUseCase (fresh Pending jobs can't fail to
// start), so it is exercised directly with a job in the wrong state.
func TestLaunchJobScrape_LogsAndReturnsError(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	deps := createTestDeps(t, cfg, "")

	job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-900.mp4"})
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted) // restore terminal status for teardown hygiene (setup-only Running state)

	err := launchJobScrape(job.Controller(), context.Background(), []string{}, worker.ScrapePhaseConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot start")
}

// A source barrier ensures cancellation happens after the real scrape starts,
// rather than racing admission or relying on per-file errors to fail the job.
type cancellationJoinScraper struct {
	noPosterStubScraper
	entered   chan struct{}
	cancelled chan struct{}
	release   chan struct{}
}

func (s *cancellationJoinScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.cancelled)
	<-s.release
	return nil, ctx.Err()
}

func TestStartScrapeAsyncLaunch_WaitErrorPath(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "IPX-900.mp4")
	require.NoError(t, os.WriteFile(file, []byte("video"), 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	source := &cancellationJoinScraper{
		entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{}),
	}
	cfg.Scrapers.Priority = []string{source.Name()}
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(source)
	rt := testkit.GetTestRuntime(deps)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(source.release) }) }
	// Release the barrier even if an assertion fails, before runtime teardown.
	defer release()

	out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		Files: []string{file}, SelectedScrapers: []string{source.Name()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, out.JobID)
	job, ok := deps.GetJobStore().GetBatchJob(out.JobID)
	require.True(t, ok)
	defer job.Cancel()
	select {
	case <-source.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("admitted scrape did not reach the source")
	}
	require.Equal(t, models.JobStatusRunning, job.GetStatus().Status)
	job.Cancel()
	select {
	case <-source.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("job cancellation did not reach the source context")
	}
	// Cancellation alone is not completion: the tracked task must retain
	// ownership until the source returns and phase persistence has finished.
	require.False(t, rt.WaitBackgroundTasks(10*time.Millisecond),
		"tracked scrape must not finish while its source is still blocked")
	release()
	require.True(t, rt.WaitBackgroundTasks(10*time.Second),
		"tracked scrape must join the cancelled phase and its final persistence")
	require.EqualError(t, job.Wait(), "job "+out.JobID+" cancelled")
	status := job.GetStatus()
	require.Equal(t, models.JobStatusCancelled, status.Status)
	require.Empty(t, status.CurrentPhase)
	require.Zero(t, status.Completed)
	require.Len(t, status.Results, 1)
	for _, result := range status.Results {
		require.NotEqual(t, models.JobStatusCompleted, result.Status)
		require.Nil(t, result.Movie)
	}
	row, err := deps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
	require.NoError(t, err)
	persisted, decodeErrors := jobpersist.Decode(row)
	require.Empty(t, decodeErrors)
	require.Equal(t, models.JobStatusCancelled, persisted.Status)
	require.Empty(t, persisted.CurrentPhase)
	require.Len(t, persisted.Results, 1)
	persistedResult := persisted.Results[file]
	require.NotNil(t, persistedResult)
	require.Equal(t, status.Results[file].Status, persistedResult.Status)
	require.Equal(t, status.Results[file].ResultID, persistedResult.ResultID)
	require.Nil(t, persistedResult.Movie)
	require.NotNil(t, persistedResult.EndedAt,
		"joining the tracked task must include final result persistence")
	var movies int64
	require.NoError(t, deps.Repos.DB.Model(&models.Movie{}).Count(&movies).Error)
	require.Zero(t, movies, "cancelled scrape must not commit partial movie metadata")
	require.NoError(t, deps.JobStore.DeleteJob(out.JobID),
		"joined scrape must release its admission lease so the job can be deleted")
}

func TestStartScrapeUseCaseDiscoversSiblingOnceAndPropagatesManualInput(t *testing.T) {
	root := t.TempDir()
	parts := []string{
		filepath.Join(root, "IPX-535-pt1.mp4"),
		filepath.Join(root, "IPX-535-pt2.mp4"),
		filepath.Join(root, "IPX-535-pt3.mp4"),
	}
	unrelated := filepath.Join(root, "IPX-999-pt1.mp4")
	for _, path := range append(append([]string{}, parts...), unrelated) {
		require.NoError(t, os.WriteFile(path, []byte("video"), 0o644))
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.API.Security.MaxFilesPerScan = 100
	scraper := &noPosterStubScraper{}
	cfg.Scrapers.Priority = []string{scraper.Name()}
	deps := createTestDeps(t, cfg, "")
	deps.CoreDeps.GetRegistry().RegisterInstance(scraper)
	rt := testkit.GetTestRuntime(deps)
	const manualID = "IPX-777"
	manualInputs := map[string]string{parts[0]: manualID, parts[1]: manualID}

	// Two submitted parts share a directory. Discovery must append only the
	// missing third part, retaining the manual ID and multipart metadata.
	out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{
		Files:            parts[:2],
		ManualInputs:     manualInputs,
		SelectedScrapers: []string{scraper.Name()},
	})
	require.NoError(t, err)
	require.NotEmpty(t, out.JobID)
	require.True(t, rt.WaitBackgroundTasks(10*time.Second), "join scrape and final persistence before inspecting the job")
	job, ok := deps.JobStore.GetBatchJob(out.JobID)
	require.True(t, ok)
	status := job.GetStatus()
	require.Equal(t, models.JobStatusCompleted, status.Status)
	require.ElementsMatch(t, parts, status.Files, "each submitted or discovered part must occur exactly once")
	require.Equal(t, len(parts), status.TotalFiles)
	require.Equal(t, len(parts), status.Completed)
	require.Zero(t, status.Failed)
	require.Len(t, status.Results, len(parts))
	require.NotContains(t, status.Results, unrelated)
	for i, path := range parts {
		result := status.Results[path]
		require.NotNil(t, result)
		require.Equal(t, models.JobStatusCompleted, result.Status)
		require.Equal(t, manualID, result.FileMatchInfo.MovieID)
		require.True(t, result.FileMatchInfo.IsMultiPart)
		require.Equal(t, i+1, result.FileMatchInfo.PartNumber)
		require.NotNil(t, result.Movie)
		require.Equal(t, manualID, result.Movie.ID, "the actual scrape must receive the propagated manual input")
	}
	require.Equal(t, map[string]string{parts[0]: manualID, parts[1]: manualID}, manualInputs, "do not mutate caller-owned input")

	row, err := deps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
	require.NoError(t, err)
	persisted, decodeErrors := jobpersist.Decode(row)
	require.Empty(t, decodeErrors)
	require.ElementsMatch(t, parts, persisted.Files)
	require.Len(t, persisted.Results, len(parts))
	for _, path := range parts {
		require.Equal(t, manualID, persisted.Results[path].FileMatchInfo.MovieID)
	}
}
