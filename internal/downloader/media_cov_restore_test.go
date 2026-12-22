package downloader

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

type covRestoreFailingHTTPClient struct{}

func (covRestoreFailingHTTPClient) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("boom")
}

func TestDownloadAllWarnsOnSecondaryMediaFailures(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		MediaFormatConfig: organizer.MediaFormatConfig{
			ScreenshotFolder: "extrafanart",
			ScreenshotFormat: "fanart<INDEX>.jpg",
			TrailerFormat:    "<ID>-trailer.mp4",
			ActressFolder:    ".actors",
			ActressFormat:    "<ACTORNAME>.jpg",
		},
		DownloadExtrafanart: true,
		DownloadTrailer:     true,
		DownloadActress:     true,
	}
	movie := &models.Movie{
		ID:          "IPX-999",
		Screenshots: []string{"https://example.com/shot1.jpg"},
		TrailerURL:  "https://example.com/trailer.mp4",
		Actresses: []models.Actress{
			{FirstName: "Alice", ThumbURL: "https://example.com/alice.jpg"},
		},
	}

	d := NewDownloader(covRestoreFailingHTTPClient{}, afero.NewMemMapFs(), cfg, nil)
	results, err := d.downloadAllWithExtrafanart(context.Background(), movie, "/out", nil, true)
	assert.NoError(t, err)
	assert.NotEmpty(t, results)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = d.downloadAllWithExtrafanart(cancelled, movie, "/out", nil, false)
	assert.NoError(t, err)
}
