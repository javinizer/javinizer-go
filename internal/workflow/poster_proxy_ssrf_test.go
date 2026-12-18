package workflow

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/ssrf"
)

type stubPosterHTTPClient struct {
	body []byte
}

func (c stubPosterHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
		Body:       io.NopCloser(bytes.NewReader(c.body)),
		Request:    req,
	}, nil
}

type stubDMMProxyResolver struct {
	scraperProxy *models.ProxyConfig
}

func (s stubDMMProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, "dmm.co.jp", "dmm.com") {
		return nil, s.scraperProxy, true
	}
	return nil, nil, false
}

func TestBuildPosterGenerator_AllowsProxiedScraperDomainWithPoisonedLocalDNS(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	img := image.NewRGBA(image.Rect(0, 0, 100, 150))
	for y := 0; y < 150; y++ {
		for x := 0; x < 100; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))

	fs := afero.NewMemMapFs()
	globalProxy := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"jp": {URL: "http://jp.example:8080"},
		},
	}
	resolvers := []models.DownloadProxyResolver{
		stubDMMProxyResolver{scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "jp"}},
	}

	gen := buildPosterGenerator(
		fs,
		&scrape.Config{TempDir: "/tmp/javinizer-test"},
		stubPosterHTTPClient{body: buf.Bytes()},
		5*time.Second,
		globalProxy,
		models.ProxyConfig{},
		resolvers,
	)

	movie := &models.Movie{
		ID: "FSVSS-004",
	}
	movie.Poster.PosterURL = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"
	err := gen.GeneratePoster(context.Background(), "00000000-0000-0000-0000-000000000001", movie)
	require.NoError(t, err)
	require.NotEmpty(t, movie.Poster.CroppedPosterURL)
}

func TestBuildPosterGenerator_InvalidProxyPreservesSSRFOnDirectFallback(t *testing.T) {
	t.Cleanup(ssrf.SetLookupIPForTest(func(host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("10.0.4.41")}, nil
	}))

	fs := afero.NewMemMapFs()
	globalProxy := models.ProxyConfig{
		Enabled: true,
		Profiles: map[string]models.ProxyProfile{
			"bad": {URL: "://bad"},
		},
	}
	resolvers := []models.DownloadProxyResolver{
		stubDMMProxyResolver{scraperProxy: &models.ProxyConfig{Enabled: true, Profile: "bad"}},
	}

	posterHTTPClient := httpclient.NewAdaptiveMediaProxyHTTPClient(globalProxy, models.ProxyConfig{}, resolvers, 0, 5*time.Second)
	gen := buildPosterGenerator(
		fs,
		&scrape.Config{TempDir: "/tmp/javinizer-test"},
		posterHTTPClient,
		5*time.Second,
		globalProxy,
		models.ProxyConfig{},
		resolvers,
	)

	movie := &models.Movie{ID: "FSVSS-004"}
	movie.Poster.PosterURL = "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"
	err := gen.GeneratePoster(context.Background(), "00000000-0000-0000-0000-000000000001", movie)
	require.ErrorContains(t, err, "SSRF")
}
