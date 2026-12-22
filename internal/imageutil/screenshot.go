package imageutil

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	dmmImageExtRegex = regexp.MustCompile(`(?i)\.jpe?g$`)
)

const picsDMMHost = "pics.dmm.co.jp"

// IsDMMHost returns true if the hostname belongs to a DMM-owned domain (dmm.co.jp, dmm.com, and their subdomains).
func IsDMMHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "dmm.co.jp" || strings.HasSuffix(host, ".dmm.co.jp") ||
		host == "dmm.com" || strings.HasSuffix(host, ".dmm.com")
}

// NormalizeDMMScreenshotURL normalizes a DMM-hosted screenshot URL for consistent deduplication and higher-quality image retrieval.
func NormalizeDMMScreenshotURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}

	raw = strings.Replace(raw, "awsimgsrc.dmm.co.jp/pics_dig", picsDMMHost, 1)

	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	if !IsDMMHost(u.Hostname()) {
		return u.String()
	}

	u.Host = strings.ToLower(u.Host)

	if strings.Contains(u.Path, "/digital/amateur/") {
		u.Path = strings.ToLower(u.Path)
	}

	u.RawQuery = ""
	u.Fragment = ""

	base := path.Base(u.Path)
	lowerBase := strings.ToLower(base)
	if dmmImageExtRegex.MatchString(lowerBase) &&
		strings.Contains(base, "-") &&
		!strings.Contains(lowerBase, "jp-") &&
		!strings.HasSuffix(lowerBase, "pl.jpg") &&
		!strings.HasSuffix(lowerBase, "ps.jpg") {
		base = strings.Replace(base, "-", "jp-", 1)
		u.Path = strings.TrimSuffix(u.Path, path.Base(u.Path)) + base
	}

	return u.String()
}

// DiscoverScreenshots probes pics.dmm.co.jp for screenshot URLs based on a cover URL pattern.
func DiscoverScreenshots(coverURL string, client *http.Client) []string {
	return DiscoverScreenshotsCtx(context.Background(), coverURL, client)
}

// DiscoverScreenshotsCtx probes pics.dmm.co.jp for screenshot URLs derived from coverURL, stopping early if ctx is cancelled.
func DiscoverScreenshotsCtx(ctx context.Context, coverURL string, client *http.Client) []string {
	if coverURL == "" || ctx.Err() != nil {
		return nil
	}

	u, err := url.Parse(coverURL)
	if err != nil {
		return nil
	}

	if !IsDMMHost(u.Hostname()) {
		return nil
	}

	if u.Hostname() != picsDMMHost {
		return nil
	}

	if !strings.Contains(u.Path, "/digital/video/") {
		return nil
	}

	dir := path.Dir(u.Path)
	base := path.Base(u.Path)

	if !strings.HasSuffix(strings.ToLower(base), "pl.jpg") {
		return nil
	}

	contentID := base[:len(base)-len("pl.jpg")]
	if contentID == "" {
		return nil
	}

	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	candidates := []string{contentID}
	if depadded := depadContentID(contentID); depadded != contentID {
		candidates = append(candidates, depadded)
	}

	for _, cid := range candidates {
		cidDir := dir
		if cid != contentID {
			cidDir = strings.Replace(dir, contentID, cid, 1)
		}
		if screenshots := probeScreenshots(ctx, cidDir, cid, client); len(screenshots) > 0 {
			return screenshots
		}
	}

	return nil
}

func depadContentID(contentID string) string {
	re := regexp.MustCompile(`^(\d+[a-zA-Z]+)(\d+)$`)
	m := re.FindStringSubmatch(contentID)
	if len(m) != 3 {
		return contentID
	}
	prefix := m[1]
	num, err := strconv.Atoi(m[2])
	if err != nil {
		return contentID
	}
	depadded := fmt.Sprintf("%s%03d", prefix, num)
	if depadded == contentID {
		return contentID
	}
	return depadded
}

func probeScreenshots(ctx context.Context, dir, contentID string, client *http.Client) []string {
	checkClient := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if client != nil {
		if client.Timeout > 0 {
			checkClient.Timeout = client.Timeout
		}
		if client.Transport != nil {
			checkClient.Transport = client.Transport
		}
	}

	var screenshots []string
	for i := 1; i <= 50; i++ {
		if ctx.Err() != nil {
			break
		}
		screenshotURL := fmt.Sprintf("https://pics.dmm.co.jp%s/%sjp-%d.jpg", dir, contentID, i)

		req, err := http.NewRequestWithContext(ctx, http.MethodHead, screenshotURL, nil)
		if err != nil {
			break
		}
		resp, err := checkClient.Do(req)
		if err != nil {
			break
		}
		_ = resp.Body.Close()

		if resp.StatusCode != 200 {
			break
		}

		screenshots = append(screenshots, screenshotURL)
	}
	return screenshots
}

// UpgradeCoverResolution upgrades cover image filenames to their highest-resolution suffix variant.
func UpgradeCoverResolution(rawURL string) string {
	if strings.HasSuffix(rawURL, "ps.jpg") {
		rawURL = rawURL[:len(rawURL)-len("ps.jpg")] + "pl.jpg"
	}
	if !strings.Contains(rawURL, "/amateur/") && strings.HasSuffix(rawURL, "jp.jpg") {
		rawURL = rawURL[:len(rawURL)-len("jp.jpg")] + "pl.jpg"
	}
	return rawURL
}

// UpgradeDMMCoverCDN rewrites a pics.dmm.co.jp cover URL to its higher-resolution equivalent on the awsimgsrc.dmm.com CDN (e.g. 800×501 → 2184×1368 for SONE-560).
func UpgradeDMMCoverCDN(rawURL string) string {
	if upgraded := constructAwsimgsrcURL(rawURL, "pl.jpg"); upgraded != "" {
		return upgraded
	}
	return rawURL
}
