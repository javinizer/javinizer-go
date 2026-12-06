package httpclient

import (
	"context"
	"fmt"
	"image"
	_ "image/jpeg" // register the JPEG decoder for image.DecodeConfig
	"io"
	"net/http"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
)

// imageProbeBytes is how much of an image ProbeImageSize requests; JPEG
// dimensions sit in the first few kilobytes.
const imageProbeBytes = 64 << 10

// NewImageClient builds the client a scraper uses to probe images on its
// media hosts. Probes fetch the files the downloader fetches next, so they
// follow the same routing: the scraper's download_proxy when set, otherwise
// its proxy.
func NewImageClient(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, downloadProxy ...*models.ProxyConfig) *resty.Client {
	imageSettings := settings.Clone()
	var globalDownloadProxy *models.ProxyConfig
	if len(downloadProxy) > 0 {
		globalDownloadProxy = downloadProxy[0]
	}
	switch {
	case globalDownloadProxy != nil:
		imageSettings.Proxy = globalDownloadProxy
	case settings.DownloadProxy != nil:
		imageSettings.Proxy = settings.DownloadProxy
	}
	return InitScraperClient(&imageSettings, globalProxy, models.FlareSolverrConfig{},
		WithScraperHeaders(UserAgentHeader(settings.UserAgent)),
	).Client
}

// ProbeImageSize reads the start of an image with a Range request and returns
// its dimensions. status is the HTTP status, or 0 when no response arrived;
// any status other than 200 or 206 is returned as an error. A server that
// ignores Range answers 200 with the whole file, of which only the first
// imageProbeBytes are decoded.
func ProbeImageSize(ctx context.Context, client *resty.Client, imageURL string) (width, height, status int, err error) {
	resp, err := client.R().SetContext(ctx).SetDoNotParseResponse(true).
		SetHeader("Range", fmt.Sprintf("bytes=0-%d", imageProbeBytes-1)).
		Get(imageURL)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = DrainAndClose(resp.RawBody()) }()
	status = resp.StatusCode()
	if status != http.StatusOK && status != http.StatusPartialContent {
		return 0, 0, status, fmt.Errorf("image %s returned status %d", imageURL, status)
	}
	cfg, _, err := image.DecodeConfig(io.LimitReader(resp.RawBody(), imageProbeBytes))
	if err != nil {
		return 0, 0, status, fmt.Errorf("decode image header: %w", err)
	}
	return cfg.Width, cfg.Height, status, nil
}
