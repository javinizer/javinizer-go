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

type g4StubDMMProxyResolver struct{ p *models.ProxyConfig }

func (s g4StubDMMProxyResolver) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	if scraperutil.MatchesHostSuffix(host, "dmm.co.jp", "dmm.com") {
		return nil, s.p, true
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
	gp := models.ProxyConfig{Enabled: true, Profiles: map[string]models.ProxyProfile{"bad": {URL: "://bad"}}}
	res := []models.DownloadProxyResolver{g4StubDMMProxyResolver{&models.ProxyConfig{Enabled: true, Profile: "bad"}}}
	gen := buildPosterGenerator(afero.NewMemMapFs(), &scrape.Config{TempDir: "/tmp/javinizer-test"}, httpclient.NewAdaptiveMediaProxyHTTPClient(gp, models.ProxyConfig{}, res, 0, 5*time.Second), 5*time.Second, gp, models.ProxyConfig{}, res)
	mv := &models.Movie{ID: "FSVSS-004", Poster: models.PosterState{PosterURL: "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/1fsvss00004/1fsvss00004ps.jpg"}}
	require.ErrorContains(t, gen.GeneratePoster(context.Background(), "00000000-0000-0000-0000-000000000001", mv), "SSRF")
}
