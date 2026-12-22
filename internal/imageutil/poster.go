package imageutil

import (
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
)

// MinPosterWidth and MinPosterHeight are the minimum pixel dimensions for a usable portrait poster.
const (
	MinPosterWidth = 600

	MinPosterHeight = 800

	maxDimensionReadBytes = 256 * 1024
)

// GetOptimalPosterURL attempts to find the highest quality poster URL.
func GetOptimalPosterURL(coverURL string, client *http.Client) (posterURL string, shouldCrop bool) {
	return GetOptimalPosterURLWithContext(context.Background(), coverURL, client)
}

// GetOptimalPosterURLWithContext finds the highest-quality poster URL using ctx.
func GetOptimalPosterURLWithContext(ctx context.Context, coverURL string, client *http.Client) (posterURL string, shouldCrop bool) {
	if coverURL == "" {
		return "", false
	}

	awsimgsrcPosterURL := constructAwsimgsrcPosterURL(coverURL)
	if awsimgsrcPosterURL == "" {
		logging.Debug("ImageUtil: Could not construct awsimgsrc poster URL, will crop cover")
		return coverURL, true
	}

	width, height, err := GetImageDimensionsWithContext(ctx, awsimgsrcPosterURL, client)
	if err != nil {
		logging.Debugf("ImageUtil: Failed to check awsimgsrc poster dimensions: %v, will crop cover", err)
		return coverURL, true
	}

	if width >= MinPosterWidth && height >= MinPosterHeight {
		logging.Debugf("ImageUtil: Using high-quality awsimgsrc poster (%dx%d): %s", width, height, awsimgsrcPosterURL)
		return awsimgsrcPosterURL, false
	}

	logging.Debugf("ImageUtil: Awsimgsrc poster too small (%dx%d), will crop cover", width, height)
	return coverURL, true
}

func constructAwsimgsrcPosterURL(coverURL string) string {
	return constructAwsimgsrcURL(coverURL, "ps.jpg")
}

func constructAwsimgsrcURL(coverURL, suffix string) string {
	if coverURL == "" {
		return ""
	}

	u, err := url.Parse(coverURL)
	if err != nil {
		return ""
	}

	if isAwsimgsrcHost(u.Hostname()) {
		return swapDMMCoverSuffix(coverURL, suffix)
	}

	if u.Hostname() != picsDMMHost {
		return ""
	}

	re := regexp.MustCompile(`/([\w\d]+)/([\w\d]+)pl\.jpg$`)
	matches := re.FindStringSubmatch(coverURL)
	if len(matches) < 3 {
		return ""
	}

	contentID := matches[2]

	var awsimgsrcPath string
	switch {
	case strings.Contains(coverURL, "/digital/video/"):
		awsimgsrcPath = fmt.Sprintf("dig/digital/video/%s/%s%s", contentID, contentID, suffix)
	case strings.Contains(coverURL, "/digital/amateur/"):
		awsimgsrcPath = fmt.Sprintf("dig/digital/amateur/%s/%s%s", contentID, contentID, suffix)
	case strings.Contains(coverURL, "/mono/movie/"):
		awsimgsrcPath = fmt.Sprintf("dig/mono/movie/%s/%s%s", contentID, contentID, suffix)
	default:
		return ""
	}

	return fmt.Sprintf("https://awsimgsrc.dmm.com/%s", awsimgsrcPath)
}

func isAwsimgsrcHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "awsimgsrc.dmm.com" || host == "awsimgsrc.dmm.co.jp"
}

func swapDMMCoverSuffix(url, suffix string) string {
	switch {
	case strings.HasSuffix(url, "pl.jpg"):
		return url[:len(url)-len("pl.jpg")] + suffix
	case strings.HasSuffix(url, "ps.jpg"):
		return url[:len(url)-len("ps.jpg")] + suffix
	default:
		return url
	}
}

func defaultNoProxyClient() *http.Client {
	transport := http.DefaultTransport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := base.Clone()
		tr.Proxy = nil
		transport = tr
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
	}
}

// GetImageDimensions fetches an image and returns its pixel dimensions.
func GetImageDimensions(imageURL string, client *http.Client) (width, height int, err error) {
	return GetImageDimensionsWithContext(context.Background(), imageURL, client)
}

// GetImageDimensionsWithContext fetches an image using ctx and returns its pixel dimensions.
func GetImageDimensionsWithContext(ctx context.Context, imageURL string, client *http.Client) (width, height int, err error) {
	if client == nil {
		client = defaultNoProxyClient()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", "Javinizer (+https://github.com/javinizer/javinizer-go)")
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	req.Header.Set("Referer", "https://www.dmm.co.jp/")

	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to fetch image: %w", err)
	}
	defer func() { _ = httpclient.DrainAndClose(resp.Body) }()

	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("image not found (status %d)", resp.StatusCode)
	}

	lr := io.LimitReader(resp.Body, maxDimensionReadBytes)
	img, _, err := image.DecodeConfig(lr)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to decode image: %w", err)
	}

	return img.Width, img.Height, nil
}
