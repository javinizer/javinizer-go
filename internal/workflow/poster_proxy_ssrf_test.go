package workflow

import (
	"context"
	"net"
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

type stubDMMProxyResolver struct {
	scraperProxy *models.ProxyConfig
}

func (s stubDMMProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, "dmm.co.jp", "dmm.com") {
		return nil, s.scraperProxy, true
	}
	return nil, nil, false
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
