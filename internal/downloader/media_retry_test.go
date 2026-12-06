package downloader

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

func encodeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func TestDownloadCover_RetriesTransientError(t *testing.T) {
	payload := encodeTestJPEG(t, 400, 300)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadCover:     true,
		MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"},
	}, nil)
	movie := &models.Movie{ID: "RETRY-001", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}}

	result, err := d.downloadCover(context.Background(), movie, "/output", nil)
	require.NoError(t, err)
	assert.True(t, result.Downloaded)
	assert.Equal(t, int32(2), requests.Load())
}

func TestDownloadCover_DoesNotRetryNonRetryableStatus(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadCover:     true,
		MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"},
	}, nil)
	movie := &models.Movie{ID: "RETRY-404", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}}

	result, err := d.downloadCover(context.Background(), movie, "/output", nil)
	require.Error(t, err)
	assert.False(t, result.Downloaded)
	assert.Equal(t, int32(1), requests.Load())
}

func TestDownloadPoster_DirectAndCroppedRetryTransientError(t *testing.T) {
	payload := encodeTestJPEG(t, 600, 400)

	t.Run("direct poster", func(t *testing.T) {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{ID: "RETRY-P1", Poster: models.PosterState{PosterURL: server.URL + "/poster.jpg"}}

		result, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, result.Downloaded)
		assert.Equal(t, int32(2), requests.Load())
	})

	t.Run("cropped poster", func(t *testing.T) {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		fs := afero.NewMemMapFs()
		d := NewDownloader(server.Client(), fs, &Config{
			DownloadPoster:    true,
			MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: "<ID>-poster.jpg"},
		}, nil)
		movie := &models.Movie{ID: "RETRY-P2", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg", ShouldCropPoster: true}}

		result, err := d.downloadPoster(context.Background(), movie, "/output", nil)
		require.NoError(t, err)
		assert.True(t, result.Downloaded)
		assert.Equal(t, int32(2), requests.Load())
	})
}

func TestDownloadExtrafanartAndActress_RetryTransientError(t *testing.T) {
	payload := encodeTestJPEG(t, 300, 200)
	var extraRequests, actressRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/screen.jpg":
			if extraRequests.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		case "/actress.jpg":
			if actressRequests.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	fs := afero.NewMemMapFs()
	d := NewDownloader(server.Client(), fs, &Config{
		DownloadExtrafanart: true,
		DownloadActress:     true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			ScreenshotFolder:  "extrafanart",
			ScreenshotFormat:  "fanart<INDEX>.jpg",
			ScreenshotPadding: 1,
			ActressFolder:     ".actors",
			ActressFormat:     "<ACTORNAME>.jpg",
		},
	}, nil)
	movie := &models.Movie{
		ID:          "RETRY-003",
		Screenshots: []string{server.URL + "/screen.jpg"},
		Actresses:   []models.Actress{{FirstName: "Yui", LastName: "Hatano", ThumbURL: server.URL + "/actress.jpg"}},
	}

	extraRes, err := d.downloadExtrafanart(context.Background(), movie, "/output", nil, true)
	require.NoError(t, err)
	require.Len(t, extraRes, 1)
	assert.NoError(t, extraRes[0].Error)
	assert.True(t, extraRes[0].Downloaded)
	assert.Equal(t, int32(2), extraRequests.Load())

	actressRes, err := d.downloadActressImages(context.Background(), movie, "/output")
	require.NoError(t, err)
	require.Len(t, actressRes, 1)
	assert.NoError(t, actressRes[0].Error)
	assert.True(t, actressRes[0].Downloaded)
	assert.Equal(t, int32(2), actressRequests.Load())
}

func TestIsRetryableHelpers(t *testing.T) {
	assert.True(t, IsRetryableStatusCode(http.StatusServiceUnavailable))
	assert.True(t, IsRetryableStatusCode(http.StatusInternalServerError))
	assert.True(t, IsRetryableStatusCode(http.StatusTooManyRequests))
	assert.False(t, IsRetryableStatusCode(http.StatusNotFound))
	assert.True(t, IsRetryableError(&statusError{statusCode: http.StatusServiceUnavailable}))
	assert.False(t, IsRetryableError(&statusError{statusCode: http.StatusNotFound}))
}
