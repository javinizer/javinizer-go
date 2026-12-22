package dmm

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/afero"
	"golang.org/x/sync/singleflight"
)

const (
	baseURL             = "https://www.dmm.co.jp"
	newBaseURL          = "https://video.dmm.co.jp"
	searchURL           = baseURL + "/search/=/searchstr=%s/"
	digitalURL          = baseURL + "/digital/videoa/-/detail/=/cid=%s/"
	physicalURL         = baseURL + "/mono/dvd/-/detail/=/cid=%s/"
	newDigitalURL       = newBaseURL + "/av/content/?id=%s"
	newAmateurURL       = newBaseURL + "/amateur/content/?id=%s"
	rentalURL           = baseURL + "/rental/ppr/-/detail/=/cid=%s/"
	actressLinkSelector = `a[href*='?actress='], a[href*='&actress='], a[href*='/article=actress/id=']`
)

var (
	normalizeIDRegex        = regexp.MustCompile(`^([a-z]+)(\d+)(.*)$`)
	normalizeContentIDRegex = regexp.MustCompile(`^([a-z]+)(\d+)(.*)$`)
	contentIDUnpadRegex     = regexp.MustCompile(`^([a-z]+)0*(\d+.*)$`)
	cleanPrefixRegex        = regexp.MustCompile(`^(?:\d+|[hn]_\d+)?([a-z]+\d+.*)$`)
	actressIDRegex          = regexp.MustCompile(`[?&]actress=(\d+)`)
	actressArticleIDRegex   = regexp.MustCompile(`/article=actress/id=(\d+)`)
	actressParenRegex       = regexp.MustCompile(`\(.*\)|（.*）`)
	actressJapaneseCharRe   = regexp.MustCompile(`\p{Hiragana}|\p{Katakana}|\p{Han}`)
	dmmCIDRegex             = regexp.MustCompile(`cid=([^/?&]+)`)
	dmmIDRegex              = regexp.MustCompile(`[?&]id=([^/?&]+)`)
)

type scraper struct {
	client             *resty.Client
	enabled            bool
	scrapeActress      bool
	useBrowser         bool
	browserConfig      models.BrowserConfig
	contentIDRepo      models.ContentIDMappingRepositoryInterface
	proxyProfile       *models.ProxyProfile
	rateLimiter        *ratelimit.Limiter
	videoSearchLimiter *ratelimit.Limiter
	settings           models.ScraperSettings
	envLookup          func(string) string
	fs                 afero.Fs
	browserFetch       func(context.Context, string) (pageSnapshot, error)
	thumbnailClient    *resty.Client
	mediaClient        *resty.Client

	actressLookup       models.ActressDMMIDLookup
	actressThumbs       sync.Map
	actressThumbFlight  singleflight.Group
	videoSearchEndpoint string
}

const actressThumbProbeTimeout = 5 * time.Second

func newMediaClient(settings *models.ScraperSettings, globalProxy, downloadProxy *models.ProxyConfig) *resty.Client {
	mediaSettings := settings.Clone()
	switch {
	case downloadProxy != nil:
		mediaSettings.Proxy = downloadProxy
	case settings.DownloadProxy != nil:
		mediaSettings.Proxy = settings.DownloadProxy
	}
	return httpclient.InitScraperClient(&mediaSettings, globalProxy, models.FlareSolverrConfig{},
		httpclient.WithHeaders(httpclient.UserAgentHeader(settings.UserAgent)),
	).Client
}

func (s *scraper) imageClient(c *resty.Client) *resty.Client {
	if c != nil {
		return c
	}
	return s.client
}

type dmmOptions struct {
	ScrapeActress bool
	Browser       models.BrowserConfig
	ContentIDRepo models.ContentIDMappingRepositoryInterface
	ActressLookup models.ActressDMMIDLookup
	DownloadProxy *models.ProxyConfig
}

func newScraper(settings *models.ScraperSettings, globalProxy *models.ProxyConfig, globalFlareSolverr models.FlareSolverrConfig, opts dmmOptions) *scraper {
	result := httpclient.InitScraperClient(settings, globalProxy, globalFlareSolverr,
		httpclient.WithHeaders(httpclient.CombineHeaders(
			httpclient.DMMHeaders(),
			httpclient.UserAgentHeader(settings.UserAgent),
		)),
	)
	client := result.Client
	proxyProfile := result.ProxyProfile

	s := &scraper{
		client:             client,
		enabled:            settings.Enabled,
		scrapeActress:      settings.ShouldScrapeActress(opts.ScrapeActress),
		useBrowser:         settings.ShouldUseBrowser(opts.Browser.Enabled),
		browserConfig:      opts.Browser,
		contentIDRepo:      opts.ContentIDRepo,
		proxyProfile:       proxyProfile,
		rateLimiter:        ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		videoSearchLimiter: ratelimit.NewLimiter(time.Duration(settings.RateLimit) * time.Millisecond),
		settings:           *settings,
		envLookup:          os.Getenv,
		fs:                 afero.NewOsFs(),
		thumbnailClient: newMediaClient(settings, globalProxy, opts.DownloadProxy).
			SetTimeout(actressThumbProbeTimeout).
			SetRetryCount(0).
			SetRedirectPolicy(httpclient.KeepRedirectResponse),
		mediaClient: newMediaClient(settings, globalProxy, opts.DownloadProxy),
	}
	if settings.ActressThumbFromDB {
		s.actressLookup = opts.ActressLookup
	}
	return s
}

func (s *scraper) Name() string {
	return "dmm"
}

func (s *scraper) getEnvLookup() func(string) string {
	if s.envLookup != nil {
		return s.envLookup
	}
	return os.Getenv
}

func (s *scraper) getFs() afero.Fs {
	if s.fs != nil {
		return s.fs
	}
	return afero.NewOsFs()
}

func (s *scraper) IsEnabled() bool {
	return s.enabled
}

func (s *scraper) Config() *models.ScraperSettings {
	cloned := s.settings.Clone()
	return &cloned
}

func (s *scraper) Close() error {
	return nil
}

func (s *scraper) CanHandleURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasPrefix(host, "pics.") || strings.HasPrefix(host, "awsimgsrc.") {
		return false
	}
	return scraperutil.MatchesHostSuffix(host, "dmm.co.jp", "dmm.com")
}

func (s *scraper) ExtractIDFromURL(urlStr string) (string, error) {
	matches := dmmCIDRegex.FindStringSubmatch(urlStr)
	if len(matches) > 1 {
		return matches[1], nil
	}

	matches = dmmIDRegex.FindStringSubmatch(urlStr)
	if len(matches) > 1 {
		return matches[1], nil
	}

	return "", fmt.Errorf("failed to extract content ID from DMM URL")
}

func (s *scraper) ResolveDownloadProxyForHost(host string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return scraperutil.ResolveDownloadProxyForHost(host, &s.settings, "dmm.co.jp", "dmm.com")
}
