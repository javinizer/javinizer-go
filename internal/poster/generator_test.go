package poster

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestStripSensitivePathsAndSanitizedError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil error", nil, ""},
		{"strips absolute path", fmt.Errorf("failed to create temp file in /tmp/posters/scrape/ABC-001-full.jpg"), "failed to create temp file in [path]"},
		{"strips relative path", fmt.Errorf("failed to write to /data/temp/posters/scrape/ABC-001.jpg"), "failed to write to [path]"},
		{"strips URL", fmt.Errorf("failed to download poster from https://example.com/images/poster.jpg"), "failed to download poster from [url]"},
		{"no paths or URLs", fmt.Errorf("no poster or cover URL available"), "no poster or cover URL available"},
		{"multiple paths and URLs", fmt.Errorf("download from https://cdn.example.com/img.jpg to /var/tmp/poster.jpg failed"), "download from [url] to [path] failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripSensitivePaths(tt.err))
		})
	}
	t.Run("sanitizedError behavior", func(t *testing.T) {
		assert.Nil(t, sanitizedErrorFrom(nil))
		var nilErr *sanitizedError
		assert.Equal(t, "", nilErr.Error())
		assert.Nil(t, nilErr.Unwrap())
		orig := fmt.Errorf("failed to write /tmp/posters/scrape/ABC-001.jpg")
		seErr := sanitizedErrorFrom(orig)
		require.NotNil(t, seErr)
		assert.Contains(t, seErr.Error(), "[path]")
		assert.NotContains(t, seErr.Error(), "/tmp/posters")
		assert.Equal(t, orig, errors.Unwrap(seErr))
		assert.True(t, errors.Is(seErr, orig))
		var se *sanitizedError
		assert.True(t, errors.As(seErr, &se))
	})
}

func TestScrapePosterGenerator_Basics(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(200, 300))
	t.Run("nil movie", func(t *testing.T) {
		assert.NoError(t, NewScrapePosterGenerator(nil, "", "").GeneratePoster(context.Background(), "test-job", nil))
	})
	t.Run("no URLs", func(t *testing.T) {
		pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", http.DefaultClient, 0)
		err := NewScrapePosterGenerator(pm, "", "").GeneratePoster(context.Background(), "test-job", &models.Movie{ID: "TEST-001"})
		assert.ErrorContains(t, err, "no poster or cover URL available")
	})
	t.Run("success and ssrf propagation", func(t *testing.T) {
		pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
		gen := NewScrapePosterGenerator(pm, "TestAgent", "").WithSSRFCheck(allowAllSSRF)
		m := &models.Movie{ID: "TEST-001", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg"}}
		require.NoError(t, gen.GeneratePoster(context.Background(), "test-job", m))
		assert.Contains(t, m.Poster.CroppedPosterURL, "/api/v1/temp/posters/test-job/TEST-001.jpg")
		assert.False(t, m.Poster.ShouldCropPoster)
	})
	t.Run("download error sanitized", func(t *testing.T) {
		pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", &failingHTTPClient{}, 0).WithSSRFCheck(allowAllSSRF)
		err := NewScrapePosterGenerator(pm, "", "").GeneratePoster(context.Background(), "test-job", &models.Movie{ID: "TEST-003", Poster: models.PosterState{PosterURL: "http://example.com/poster.jpg"}})
		require.ErrorContains(t, err, "failed to download image")
		require.ErrorContains(t, err, "network failure")
		var se *sanitizedError
		assert.True(t, errors.As(err, &se))
	})
}

func TestScrapePosterGenerator_FailureLogsIncludeMovieIDAndHostOnly(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "poster.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "text", Output: logFile}))
	t.Cleanup(func() { _ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"}) })
	gen := NewScrapePosterGenerator(&failingPosterLogManager{err: errors.New("image download failed with status 403")}, "", "")
	movie := &models.Movie{ID: "MIDV-294", Poster: models.PosterState{CoverURL: "https://www.javbus.com/pics/cover/b21m_b.jpg?token=secret"}}
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", movie))
	_, err := gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	require.Error(t, gen.CommitStagedPoster(movie, &StagedPoster{}))
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", &models.Movie{ID: "BAD-001", Poster: models.PosterState{CoverURL: "://bad-url"}}))
	data, readErr := os.ReadFile(logFile)
	require.NoError(t, readErr)
	logOutput := string(data)
	assert.Contains(t, logOutput, "Failed to create temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to stage temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to promote temp poster for MIDV-294: image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to create temp poster for BAD-001 (unknown-host):")
	assert.NotContains(t, logOutput, "token=secret")
}

func TestScrapePosterGenerator_SSRFCheckAndFallback(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)
	var posterHits, coverHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/poster.jpg" {
			posterHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		coverHits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp/ssrf-gen", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
	blockAll := func(u string) error { return errors.New("blocked by ssrf: " + u) }
	genBlock := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(blockAll)
	m := &models.Movie{ID: "IPX-123", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	require.Error(t, genBlock.GeneratePoster(context.Background(), "job1", m))
	staged, err := genBlock.StagePoster(context.Background(), "job1", m)
	require.Error(t, err)
	assert.Nil(t, staged)
	assert.Zero(t, posterHits.Load()+coverHits.Load())

	allowCover := func(u string) error {
		if u == srv.URL+"/poster.jpg" {
			return errors.New("poster blocked")
		}
		return nil
	}
	genCover := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(allowCover)
	m2 := &models.Movie{ID: "IPX-124", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	require.NoError(t, genCover.GeneratePoster(context.Background(), "job1", m2))
	assert.True(t, m2.Poster.ShouldCropPoster)
	m3 := &models.Movie{ID: "IPX-125", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	staged3, err := genCover.StagePoster(context.Background(), "job1", m3)
	require.NoError(t, err)
	require.NotNil(t, staged3)
	assert.Equal(t, int32(2), coverHits.Load())

	gen := NewScrapePosterGenerator(pm, "", "")
	m4 := &models.Movie{ID: "FALLBACK-1", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	require.NoError(t, gen.GeneratePoster(context.Background(), "job1", m4))
	assert.Empty(t, m4.Poster.PosterURL)
	assert.True(t, m4.Poster.ShouldCropPoster)
	m5 := &models.Movie{ID: "FALLBACK-2", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	staged5, err := gen.StagePoster(context.Background(), "job1", m5)
	require.NoError(t, err)
	require.NoError(t, gen.CommitStagedPoster(m5, staged5))
	assert.Empty(t, m5.Poster.PosterURL)
	assert.True(t, m5.Poster.ShouldCropPoster)
	assert.Equal(t, int32(2), posterHits.Load())
	assert.Equal(t, int32(4), coverHits.Load())
}

func TestScrapePosterGeneratorStageSplitAndMatrix(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(200, 300))
	base := afero.NewMemMapFs()
	pm := NewPosterManager(base, "/tmp/p2", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
	gen := NewScrapePosterGenerator(pm, "", "")

	movie := &models.Movie{ID: "G-1", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg"}}
	staged, err := gen.StagePoster(context.Background(), "job1", movie)
	require.NoError(t, err)
	require.NoError(t, gen.CommitStagedPoster(movie, staged))
	assert.Contains(t, movie.Poster.CroppedPosterURL, "G-1.jpg")
	assert.NotContains(t, movie.Poster.CroppedPosterURL, ".stage-")
	_, serr := base.Stat("/tmp/p2/posters/job1/G-1.jpg")
	assert.NoError(t, serr)
	_, err = gen.StagePoster(context.Background(), "job1", &models.Movie{ID: "G-2"})
	require.Error(t, err)

	g0 := NewScrapePosterGenerator(nil, "", "")
	for _, m := range []*models.Movie{{ID: "X"}, nil} {
		h, err := g0.StagePoster(context.Background(), "j", m)
		assert.NoError(t, err)
		assert.Nil(t, h)
	}
	assert.NoError(t, g0.CommitStagedPoster(nil, nil))
	g0.DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", ""))

	wedge := errors.New("assert manager wedge")
	_, err = NewScrapePosterGenerator(&fakePosterManager{stageErr: wedge}, "", "").StagePoster(context.Background(), "j", &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}})
	require.ErrorIs(t, err, wedge)

	m := &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}}
	require.ErrorIs(t, NewScrapePosterGenerator(&fakePosterManager{promoteErr: wedge}, "", "").CommitStagedPoster(m, NewStagedPosterHandleForTest("j", "s", "t", "")), wedge)
	assert.Empty(t, m.Poster.CroppedPosterURL)
	require.NoError(t, NewScrapePosterGenerator(&fakePosterManager{cropRes: &cropResult{CroppedURL: "/api/x/P-9.jpg"}}, "", "").CommitStagedPoster(m, NewStagedPosterHandleForTest("j", "s", "t", "")))
	assert.Equal(t, "/api/x/P-9.jpg", m.Poster.CroppedPosterURL)

	fd := &fakePosterManager{}
	NewScrapePosterGenerator(fd, "", "").DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", ""))
	assert.Equal(t, 1, fd.discarded)
}
