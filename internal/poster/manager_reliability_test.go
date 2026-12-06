package poster

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

func TestDownloadFromURL_UsesResolveMediaRefererForKnownHosts(t *testing.T) {
	payload := encodePosterTestJPEG(t, 400, 300)
	tests := []struct {
		name              string
		rawURL            string
		configuredReferer string
		wantReferer       string
	}{
		{
			name:              "javbus overrides default dmm referer",
			rawURL:            "https://pics.javbus.com/cover/abc_b.jpg",
			configuredReferer: "https://www.dmm.co.jp",
			wantReferer:       "https://www.javbus.com/",
		},
		{
			name:              "javdb overrides default dmm referer",
			rawURL:            "https://c0.jdbstatic.com/covers/ab/abc.jpg",
			configuredReferer: "https://www.dmm.co.jp",
			wantReferer:       "https://javdb.com/",
		},
		{
			name:              "dmm image host uses www.dmm.co.jp when referer empty",
			rawURL:            "https://pics.dmm.co.jp/digital/video/ipx001/ipx001pl.jpg",
			configuredReferer: "",
			wantReferer:       "https://www.dmm.co.jp/",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotReferer string
			client := &scriptedHTTPClient{
				doFn: func(_ int32, req *http.Request) (*http.Response, error) {
					gotReferer = req.Header.Get("Referer")
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: int64(len(payload)),
						Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
						Body:          io.NopCloser(bytes.NewReader(payload)),
					}, nil
				},
			}
			pm := newTestManagerBypassSSRF(client)
			_, err := pm.DownloadFromURL(context.Background(), "job1", "REF-1", tc.rawURL, "", tc.configuredReferer)
			require.NoError(t, err)
			assert.Equal(t, tc.wantReferer, gotReferer)
		})
	}
}

func TestDownloadFromURL_RejectsEmptyTruncatedAndHTMLChallengeBodies(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)

	t.Run("retries 0-byte body then succeeds", func(t *testing.T) {
		client := &scriptedHTTPClient{
			doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
				if attempt == 1 {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
						Body:       io.NopCloser(bytes.NewReader(nil)),
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(payload)),
					Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
				}, nil
			},
		}
		pm := newTestManagerBypassSSRF(client)
		res, err := pm.DownloadFromURL(context.Background(), "job1", "EMPTY-1", "http://example.com/img.jpg", "", "")
		require.NoError(t, err)
		assert.NotEmpty(t, res.CroppedPath)
		assert.Equal(t, int32(2), client.attempts.Load())
	})

	t.Run("retries truncated Content-Length then succeeds", func(t *testing.T) {
		client := &scriptedHTTPClient{
			doFn: func(attempt int32, _ *http.Request) (*http.Response, error) {
				if attempt == 1 {
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: 5000,
						Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
						Body:          io.NopCloser(bytes.NewReader([]byte("short"))),
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(payload)),
					Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
				}, nil
			},
		}
		pm := newTestManagerBypassSSRF(client)
		res, err := pm.DownloadFromURL(context.Background(), "job1", "TRUNC-1", "http://example.com/img.jpg", "", "")
		require.NoError(t, err)
		assert.NotEmpty(t, res.CroppedPath)
		assert.Equal(t, int32(2), client.attempts.Load())
	})

	t.Run("rejects HTML challenge without overwriting healthy poster", func(t *testing.T) {
		client := &scriptedHTTPClient{
			doFn: func(_ int32, _ *http.Request) (*http.Response, error) {
				html := []byte("<!DOCTYPE html><html><body>Just a moment...</body></html>")
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(html)),
					Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:          io.NopCloser(bytes.NewReader(html)),
				}, nil
			},
		}
		fs := afero.NewMemMapFs()
		dir := "/tmp/posters/job1"
		require.NoError(t, fs.MkdirAll(dir, 0o755))
		require.NoError(t, afero.WriteFile(fs, dir+"/HTML-1-full.jpg", []byte("healthy-full"), 0o644))
		require.NoError(t, afero.WriteFile(fs, dir+"/HTML-1.jpg", []byte("healthy-crop"), 0o644))

		pm := NewPosterManager(fs, "/tmp", client, 0).WithSSRFCheck(func(_ string) error { return nil })
		_, err := pm.DownloadFromURL(context.Background(), "job1", "HTML-1", "http://example.com/img.jpg", "", "")
		require.Error(t, err)
		assert.Equal(t, int32(1), client.attempts.Load())

		fullBytes, readErr := afero.ReadFile(fs, dir+"/HTML-1-full.jpg")
		require.NoError(t, readErr)
		assert.Equal(t, "healthy-full", string(fullBytes))
		cropBytes, cropErr := afero.ReadFile(fs, dir+"/HTML-1.jpg")
		require.NoError(t, cropErr)
		assert.Equal(t, "healthy-crop", string(cropBytes))
	})
}

func TestScrapePosterGenerator_FallsBackToCoverURLWhenPosterURLFails(t *testing.T) {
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

	pm := newTestManagerBypassSSRF(srv.Client())
	gen := NewScrapePosterGenerator(pm, "", "")

	movie := &models.Movie{
		ID: "FALLBACK-1",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	require.NoError(t, gen.GeneratePoster(context.Background(), "job1", movie))
	assert.NotEmpty(t, movie.Poster.CroppedPosterURL)
	assert.Empty(t, movie.Poster.PosterURL)
	assert.True(t, movie.Poster.ShouldCropPoster)
	assert.Equal(t, int32(1), posterHits.Load())
	assert.Equal(t, int32(1), coverHits.Load())

	stagedMovie := &models.Movie{
		ID: "FALLBACK-2",
		Poster: models.PosterState{
			PosterURL: srv.URL + "/poster.jpg",
			CoverURL:  srv.URL + "/cover.jpg",
		},
	}
	staged, err := gen.StagePoster(context.Background(), "job1", stagedMovie)
	require.NoError(t, err)
	require.NotNil(t, staged)
	require.NoError(t, gen.CommitStagedPoster(stagedMovie, staged))
	assert.Empty(t, stagedMovie.Poster.PosterURL)
	assert.True(t, stagedMovie.Poster.ShouldCropPoster)
	assert.Equal(t, int32(2), posterHits.Load())
	assert.Equal(t, int32(2), coverHits.Load())
}

type measureOpenFailFS struct {
	afero.Fs
	suffix string
}

func (f measureOpenFailFS) Open(name string) (afero.File, error) {
	if bytes.HasSuffix([]byte(name), []byte(f.suffix)) {
		return nil, io.ErrUnexpectedEOF
	}
	return f.Fs.Open(name)
}

func TestDownloadFromURL_MeasureFailureAfterInstallReturnsError(t *testing.T) {
	payload := encodePosterTestJPEG(t, 400, 300)
	client := &scriptedHTTPClient{
		doFn: func(_ int32, _ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(payload)),
				Header:        http.Header{"Content-Type": []string{"image/jpeg"}},
				Body:          io.NopCloser(bytes.NewReader(payload)),
			}, nil
		},
	}
	fs := measureOpenFailFS{Fs: afero.NewMemMapFs(), suffix: "-full.jpg"}
	pm := NewPosterManager(fs, "/tmp", client, 0).WithSSRFCheck(func(_ string) error { return nil })
	_, err := pm.DownloadFromURL(context.Background(), "job1", "MEAS-1", "http://example.com/img.jpg", "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to measure downloaded poster")
}
