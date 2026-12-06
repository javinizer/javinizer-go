package poster

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestDownloadFromURL_PopulatesSourceDimensionsAndStagePropagates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(800, 538))
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp/poster-dims", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	res, err := pm.DownloadFromURL(context.Background(), "job1", "IPX-123", srv.URL+"/cover.jpg", "", "")
	require.NoError(t, err)
	assert.Equal(t, 800, res.SourceWidth)
	assert.Equal(t, 538, res.SourceHeight)

	staged, err := pm.StagePosterDownload(context.Background(), StagePosterRequest{
		JobID:    "job1",
		PosterID: "IPX-456",
		URL:      srv.URL + "/cover.jpg",
	})
	require.NoError(t, err)
	w, h := staged.SourceDimensions()
	assert.Equal(t, 800, w)
	assert.Equal(t, 538, h)
}

func TestScrapePosterGenerator_WithSSRFCheckEnforced(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes(400, 600))
	}))
	defer srv.Close()

	fs := afero.NewMemMapFs()
	pm := NewPosterManager(fs, "/tmp/ssrf-gen", srv.Client(), 0).WithSSRFCheck(func(_ string) error { return nil })

	blockAll := func(rawURL string) error {
		return errors.New("blocked by ssrf: " + rawURL)
	}

	gen := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(blockAll)
	movie := &models.Movie{
		ID: "IPX-123",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}

	err := gen.GeneratePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	assert.Equal(t, 0, hits, "SSRF check must prevent manager download on both poster and cover fallback")

	staged, err := gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	assert.Nil(t, staged)
	assert.Equal(t, 0, hits, "SSRF check must prevent manager stage download on both poster and cover fallback")

	allowCoverOnly := func(rawURL string) error {
		if rawURL == srv.URL+"/poster.jpg" {
			return errors.New("poster blocked")
		}
		return nil
	}
	genFallback := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(allowCoverOnly)
	movie2 := &models.Movie{
		ID: "IPX-124",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	require.NoError(t, genFallback.GeneratePoster(context.Background(), "job1", movie2))
	assert.Equal(t, 1, hits)
	assert.True(t, movie2.Poster.ShouldCropPoster)

	movie3 := &models.Movie{
		ID: "IPX-125",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	staged3, err := genFallback.StagePoster(context.Background(), "job1", movie3)
	require.NoError(t, err)
	require.NotNil(t, staged3)
	assert.Equal(t, 2, hits)
}
