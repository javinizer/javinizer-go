package dmm

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/spf13/afero"
)

// redactLogURL strips userinfo and secret query parameters from a URL for
// safe logging. Non-secret identifiers are preserved.
func redactLogURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.User = nil
	u.Fragment = ""
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if lk == "keyword" {
			continue
		}
		for _, frag := range []string{"sign", "secret", "token", "pass", "pwd", "cred", "auth", "session", "oauth", "key"} {
			if strings.Contains(lk, frag) {
				q.Del(k)
				break
			}
		}
	}
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	} else {
		u.RawQuery = ""
	}
	return u.String()
}

func validateBrowserURL(rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("browser URL is required")
	}

	parsedURL, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return fmt.Errorf("invalid browser URL: %w", err)
	}

	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("invalid browser URL scheme: %s", parsedURL.Scheme)
	}

	if parsedURL.Host == "" || parsedURL.Hostname() == "" {
		return fmt.Errorf("invalid browser URL: missing host")
	}

	if port := parsedURL.Port(); port != "" {
		portNum, err := strconv.Atoi(port)
		if err != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("invalid browser URL port: %s", port)
		}
	}

	return nil
}

func resolveBrowserBinaryPath(configuredPath string, envLookup func(string) string) string {
	if bin := strings.TrimSpace(configuredPath); bin != "" {
		return bin
	}
	if bin := strings.TrimSpace(envLookup("CHROME_BIN")); bin != "" {
		return bin
	}
	return strings.TrimSpace(envLookup("CHROME_PATH"))
}

func buildBrowserProxyURL(proxyProfile *models.ProxyProfile) (string, error) {
	if proxyProfile == nil || strings.TrimSpace(proxyProfile.URL) == "" {
		return "", nil
	}
	raw := strings.TrimSpace(proxyProfile.URL)
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid proxy URL %s", httpclient.SanitizeProxyURL(proxyProfile.URL))
	}
	if proxyProfile.Username != "" || proxyProfile.Password != "" {
		u.User = url.UserPassword(proxyProfile.Username, proxyProfile.Password)
	}
	return u.String(), nil
}

func fetchWithBrowserConfig(parentCtx context.Context, targetURL string, browserCfg models.BrowserConfig, proxyProfile *models.ProxyProfile, envLookup func(string) string, fs afero.Fs) (pageSnapshot, error) {
	timeout := browserCfg.Timeout
	if timeout <= 0 {
		timeout = 30
	}

	if err := validateBrowserURL(targetURL); err != nil {
		return pageSnapshot{}, err
	}

	logging.Debugf("DMM Browser: Starting browser for %s (timeout: %ds)", redactLogURL(targetURL), timeout)

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("disable-extensions", true),
	)

	if system.IsRunningInContainer(fs) {
		logging.Debug("DMM Browser: Detected container environment, disabling Chrome sandbox and crashpad")
		opts = append(opts,
			chromedp.Flag("no-sandbox", true),
			chromedp.Flag("disable-setuid-sandbox", true),
			chromedp.Flag("disable-crashpad", true),
		)
	}

	if chromeBin := resolveBrowserBinaryPath(browserCfg.BinaryPath, envLookup); chromeBin != "" {
		logging.Debugf("DMM Browser: Using explicit Chrome binary: %s", chromeBin)
		opts = append(opts, chromedp.ExecPath(chromeBin))
	}

	if proxyProfile != nil && strings.TrimSpace(proxyProfile.URL) != "" {
		proxyURL, err := buildBrowserProxyURL(proxyProfile)
		if err != nil {
			logging.Warnf("DMM Browser: %v", err)
		} else {
			logging.Debugf("DMM Browser: Using proxy %s", httpclient.SanitizeProxyURL(proxyURL))
			opts = append(opts, chromedp.ProxyServer(proxyURL))
		}
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(parentCtx, opts...)
	defer allocCancel()

	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()

	ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	var page pageSnapshot

	actions := []chromedp.Action{
		chromedp.ActionFunc(setAgeVerificationCookies),
		chromedp.Navigate(targetURL),
		chromedp.WaitReady("body"),
		chromedp.Sleep(3 * time.Second),
		chromedp.Evaluate(`({html: document.documentElement.outerHTML, url: location.href})`, &page),
	}

	err := chromedp.Run(ctx, actions...)
	if err != nil {
		return pageSnapshot{}, fmt.Errorf("browser automation failed: %w", err)
	}

	logging.Debugf("DMM Browser: ✓ Successfully fetched %d characters", len(page.HTML))
	return page, nil
}

// fetchBrowserPage uses the configured browser fetcher, or Chrome in production.
func (s *scraper) fetchBrowserPage(ctx context.Context, url string) (pageSnapshot, error) {
	if s.browserFetch != nil {
		return s.browserFetch(ctx, url)
	}
	return fetchWithBrowserConfig(ctx, url, s.browserConfig, s.proxyProfile, s.getEnvLookup(), s.getFs())
}

// setAgeVerificationCookies configures the two browser session cookies before
// navigation. Stop on the first protocol failure so its provenance is preserved.
func setAgeVerificationCookies(ctx context.Context) error {
	// Set cookies for age verification
	logging.Debug("DMM Browser: Setting age verification cookies")
	expr := network.SetCookie("age_check_done", "1").
		WithDomain(".dmm.co.jp")
	if err := expr.Do(ctx); err != nil {
		return fmt.Errorf("failed to set age_check_done cookie: %w", err)
	}
	expr = network.SetCookie("cklg", "ja").
		WithDomain(".dmm.co.jp")
	if err := expr.Do(ctx); err != nil {
		return fmt.Errorf("failed to set cklg cookie: %w", err)
	}
	return nil
}
