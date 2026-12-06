package downloader

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

func TestIsRetryableStatusCode_Includes408And504(t *testing.T) {
	assert.True(t, IsRetryableStatusCode(http.StatusRequestTimeout))
	assert.True(t, IsRetryableStatusCode(http.StatusGatewayTimeout))
}

func TestValidateMediaFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/ok.jpg", encodeTestJPEG(t, 100, 100), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/bad.jpg", []byte("<!DOCTYPE html><html></html>"), 0o644))

	assert.NoError(t, ValidateMediaFile(fs, "/ok.jpg", "image/jpeg", "ok.jpg"))
	assert.Error(t, ValidateMediaFile(fs, "/bad.jpg", "image/jpeg", "bad.jpg"))
}

func TestDownloadPoster_FallsBackToCoverWhenPosterURLFails(t *testing.T) {
	payload := encodeTestJPEG(t, 600, 400)

	t.Run("direct poster 403 falls back to cover and crops", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-DIRECT",
			Poster: models.PosterState{
				PosterURL: server.URL + "/poster.jpg",
				CoverURL:  server.URL + "/cover.jpg",
			},
		}

		res, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, res.Downloaded)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(1), coverHits.Load())
	})

	t.Run("auto-cropped poster 404 falls back to cover under same reservation", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-CROP",
			Poster: models.PosterState{
				PosterURL:        server.URL + "/poster.jpg",
				CoverURL:         server.URL + "/cover.jpg",
				ShouldCropPoster: true,
			},
		}

		res, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, res.Downloaded)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(1), coverHits.Load())
	})

	t.Run("manual crop does not silently fall back to cover", func(t *testing.T) {
		var posterHits, coverHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/poster.jpg" {
				posterHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			coverHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{
			ID: "FB-MANUAL",
			Poster: models.PosterState{
				PosterURL:            server.URL + "/poster.jpg",
				CoverURL:             server.URL + "/cover.jpg",
				PosterCropSourceFull: true,
				PosterCropBounds: &models.CropBounds{
					X: 0, Y: 0, Width: 0.4, Height: 1.0, SourceAspect: 1.5, SourceFingerprint: strings.Repeat("a", 64),
				},
			},
		}

		_, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.Error(t, err)
		assert.Equal(t, int32(1), posterHits.Load())
		assert.Equal(t, int32(0), coverHits.Load())
	})
}
