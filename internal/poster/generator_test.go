package poster

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScrapePosterGenerator_NilMovie(t *testing.T) {
	gen := NewScrapePosterGenerator(nil, "", "")
	err := gen.GeneratePoster(context.Background(), "test-job", nil)
	assert.NoError(t, err)
}

func TestScrapePosterGenerator_NoPosterOrCoverURL(t *testing.T) {
	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", http.DefaultClient, 0)
	gen := NewScrapePosterGenerator(pm, "", "")
	movie := &models.Movie{ID: "TEST-001"}
	err := gen.GeneratePoster(context.Background(), "test-job", movie)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no poster or cover URL available")
}

func TestScrapePosterGenerator_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 200, 300))
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })
	gen := NewScrapePosterGenerator(pm, "TestAgent", "")

	movie := &models.Movie{ID: "TEST-001", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg"}}
	err := gen.GeneratePoster(context.Background(), "test-job", movie)
	require.NoError(t, err)
	assert.Contains(t, movie.Poster.CroppedPosterURL, "/api/v1/temp/posters/test-job/TEST-001.jpg")
	// Input ShouldCropPoster was the zero value (false); GeneratePoster must
	// preserve it, so it stays false here. See PreservesShouldCropPoster for
	// the true-input case that guards the rescrape auto-crop regression.
	assert.False(t, movie.Poster.ShouldCropPoster)
}

func TestScrapePosterGenerator_DownloadError_Sanitized(t *testing.T) {
	// Isolate sanitization of the mocked download failure from DNS validation.
	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", &genFailingHTTPClient{}, 0).WithSSRFCheck(func(_ string) error { return nil })
	gen := NewScrapePosterGenerator(pm, "", "")

	movie := &models.Movie{ID: "TEST-003", Poster: models.PosterState{PosterURL: "http://example.com/poster.jpg"}}
	err := gen.GeneratePoster(context.Background(), "test-job", movie)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to download image")
	assert.Contains(t, err.Error(), "network failure")

	var se *sanitizedError
	assert.True(t, errors.As(err, &se), "error should be a sanitizedError")
}

func TestScrapePosterGenerator_SSRFCheckPropagation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 200, 300))
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })
	gen := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(func(_ string) error { return nil })

	movie := &models.Movie{ID: "TEST-004", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg"}}
	err := gen.GeneratePoster(context.Background(), "test-job", movie)
	require.NoError(t, err)
}

type genFailingHTTPClient struct{}

func (f *genFailingHTTPClient) Do(_ *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("network failure")
}

type failingPosterLogManager struct {
	PosterManagerInterface
	err error
}

func (m *failingPosterLogManager) DownloadFromURL(context.Context, string, string, string, string, string) (*cropResult, error) {
	return nil, m.err
}

func (m *failingPosterLogManager) StagePosterDownload(context.Context, StagePosterRequest) (*StagedPoster, error) {
	return nil, m.err
}

func (m *failingPosterLogManager) PromoteStagedPoster(*StagedPoster) (*cropResult, error) {
	return nil, m.err
}

func TestScrapePosterGenerator_FailureLogsIncludeMovieIDAndHostOnly(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "poster.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "text", Output: logFile}))
	t.Cleanup(func() {
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})

	mgr := &failingPosterLogManager{err: errors.New("image download failed with status 403")}
	gen := NewScrapePosterGenerator(mgr, "", "")
	movie := &models.Movie{
		ID:     "MIDV-294",
		Poster: models.PosterState{CoverURL: "https://www.javbus.com/pics/cover/b21m_b.jpg?token=secret"},
	}

	require.Error(t, gen.GeneratePoster(context.Background(), "job1", movie))
	_, err := gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	require.Error(t, gen.CommitStagedPoster(movie, &StagedPoster{}))

	badURLMovie := &models.Movie{
		ID:     "BAD-001",
		Poster: models.PosterState{CoverURL: "://bad-url"},
	}
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", badURLMovie))

	data, readErr := os.ReadFile(logFile)
	require.NoError(t, readErr)
	logOutput := string(data)

	assert.Contains(t, logOutput, "Failed to create temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to stage temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to promote temp poster for MIDV-294: image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to create temp poster for BAD-001 (unknown-host):")
	assert.NotContains(t, logOutput, "token=secret")
}
