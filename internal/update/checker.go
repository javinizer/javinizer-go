package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"golang.org/x/mod/semver"
)

const maxUpdateResponseSize = 1024 * 1024

const defaultRepo = "javinizer/javinizer-go"

// ErrNotModified is returned by CheckLatestVersion when GitHub responds 304 (the cached ETag is still valid).
var ErrNotModified = errors.New("release data not modified since last check")

type versionInfo struct {
	Version        string `json:"version"`
	TagName        string `json:"tag_name"`
	Prerelease     bool   `json:"prerelease"`
	PublishedAt    string `json:"published_at"`
	ETag           string `json:"-"`
	NoStableLatest bool   `json:"-"`
}

// VersionInfo is the exported alias for versionInfo, enabling external callers (and tests in other packages) to construct values returned by a stub Checker.
type VersionInfo = versionInfo

// Checker is the interface for checking the latest released version.
type Checker interface {
	CheckLatestVersion(ctx context.Context) (*VersionInfo, error)
}

// ConditionalChecker is an OPTIONAL capability a Checker may implement to support rate-limit-friendly conditional requests.
type ConditionalChecker interface {
	SetIfNoneMatch(etag string)
	SetSkipLatest(skip bool)
}

// PreReleaseChecker is an OPTIONAL capability a Checker may implement to opt into prerelease discovery.
type PreReleaseChecker interface {
	SetPreRelease(enable bool)
}

type checker = Checker

type githubChecker struct {
	repo        string
	httpClient  *http.Client
	apiBaseURL  string
	envLookup   func(string) string
	ifNoneMatch string
	skipLatest  bool
	preRelease  bool
}

func (c *githubChecker) SetIfNoneMatch(etag string) { c.ifNoneMatch = etag }

func (c *githubChecker) SetSkipLatest(skip bool) { c.skipLatest = skip }

func (c *githubChecker) SetPreRelease(enable bool) { c.preRelease = enable }

// NewChecker returns a Checker that consults the GitHub releases API for the given owner/repo (e.g., "javinizer/javinizer-go").
func NewChecker(repo string) Checker {
	return newGitHubChecker(repo)
}

func newGitHubChecker(repo string) *githubChecker {
	return &githubChecker{
		repo:       repo,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		apiBaseURL: "https://api.github.com",
		envLookup:  os.Getenv,
	}
}

func newGitHubCheckerWithBaseURL(repo, baseURL string) *githubChecker {
	return &githubChecker{
		repo:       repo,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		apiBaseURL: baseURL,
		envLookup:  os.Getenv,
	}
}

func (c *githubChecker) CheckLatestVersion(ctx context.Context) (*versionInfo, error) {
	if c.preRelease {
		releases, etag, err := c.getRecentReleaseInfos(ctx, 1)
		if err != nil {
			return nil, fmt.Errorf("prerelease release lookup failed: %w", err)
		}
		if len(releases) == 0 {
			return nil, fmt.Errorf("no releases found")
		}
		latest := releases[0]
		latest.ETag = etag
		return &latest, nil
	}
	if c.skipLatest {
		return c.latestFromReleaseList(ctx)
	}

	url := fmt.Sprintf("%s/repos/%s/releases/latest", c.apiBaseURL, c.repo)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	c.setCommonHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch releases: %w", err)
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("rate limited by GitHub API (status: %d)", resp.StatusCode)
	}

	if resp.StatusCode == http.StatusNotModified {
		return nil, ErrNotModified
	}

	if resp.StatusCode == http.StatusNotFound {
		return c.latestFromReleaseList(ctx)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateResponseSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var release struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		Prerelease  bool   `json:"prerelease"`
		PublishedAt string `json:"published_at"`
	}

	if err := json.Unmarshal(body, &release); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	version := release.TagName
	if version == "" && release.Name != "" {
		version = release.Name
	}

	return &versionInfo{
		Version:        version,
		TagName:        release.TagName,
		Prerelease:     release.Prerelease,
		PublishedAt:    release.PublishedAt,
		ETag:           resp.Header.Get("ETag"),
		NoStableLatest: false,
	}, nil
}

func (c *githubChecker) setCommonHeaders(req *http.Request) {
	req.Header.Set("User-Agent", "Javinizer-Updater")
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	if token := c.envLookup("GH_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if token := c.envLookup("GITHUB_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if c.ifNoneMatch != "" {
		req.Header.Set("If-None-Match", c.ifNoneMatch)
	}
}

// IsPrerelease checks if a version string represents a prerelease.
func IsPrerelease(version string) bool {
	v := strings.TrimPrefix(version, "v")
	return strings.Contains(v, "-")
}

// CompareVersions compares two version strings.
func CompareVersions(current, latest string) int {
	if cmp, ok := compareSemver(current, latest); ok {
		return cmp
	}

	return compareLegacyVersions(current, latest)
}

func compareSemver(current, latest string) (int, bool) {
	c := normalizeSemver(current)
	l := normalizeSemver(latest)
	if !semver.IsValid(c) || !semver.IsValid(l) {
		return 0, false
	}

	cmp := semver.Compare(c, l)
	if cmp < 0 {
		return -1, true
	}
	if cmp > 0 {
		return 1, true
	}
	return 0, true
}

func normalizeSemver(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return v
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

func compareLegacyVersions(current, latest string) int {
	c := strings.TrimPrefix(current, "v")
	l := strings.TrimPrefix(latest, "v")

	cParts := strings.Split(c, ".")
	lParts := strings.Split(l, ".")

	for len(cParts) < 3 {
		cParts = append(cParts, "0")
	}
	for len(lParts) < 3 {
		lParts = append(lParts, "0")
	}

	for i := 0; i < 3; i++ {
		cNum, _ := parseInt(cParts[i])
		lNum, _ := parseInt(lParts[i])

		if cNum < lNum {
			return -1
		}
		if cNum > lNum {
			return 1
		}
	}

	cPre := IsPrerelease(c)
	lPre := IsPrerelease(l)
	if cPre && !lPre {
		return -1
	}
	if !cPre && lPre {
		return 1
	}

	return 0
}

func parseInt(s string) (int, error) {
	re := regexp.MustCompile(`^\d+`)
	match := re.FindString(s)
	if match == "" {
		return 0, fmt.Errorf("no numeric prefix in %s", s)
	}
	return parseStringToInt(match)
}

func parseStringToInt(s string) (int, error) {
	var n int
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

func (c *githubChecker) latestFromReleaseList(ctx context.Context) (*versionInfo, error) {
	releases, etag, err := c.getRecentReleaseInfos(ctx, 1)
	if err != nil {
		return nil, fmt.Errorf("no stable latest release (404) and list lookup failed: %w", err)
	}
	if len(releases) == 0 {
		return nil, fmt.Errorf("GitHub API returned 404 for latest release and no releases were listed")
	}
	latest := releases[0]
	latest.ETag = etag
	latest.NoStableLatest = true
	return &latest, nil
}

func (c *githubChecker) getRecentReleaseInfos(ctx context.Context, limit int) ([]versionInfo, string, error) {
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=%d", c.apiBaseURL, c.repo, limit)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create request: %w", err)
	}

	c.setCommonHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to fetch releases: %w", err)
	}
	defer func() {
		_ = httpclient.DrainAndClose(resp.Body)
	}()

	if resp.StatusCode == http.StatusNotModified {
		return nil, "", ErrNotModified
	}

	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, "", fmt.Errorf("rate limited by GitHub API (status: %d)", resp.StatusCode)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateResponseSize))
	if err != nil {
		return nil, "", fmt.Errorf("failed to read response: %w", err)
	}

	var releases []struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		Draft       bool   `json:"draft"`
		Prerelease  bool   `json:"prerelease"`
		PublishedAt string `json:"published_at"`
	}

	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, "", fmt.Errorf("failed to parse response: %w", err)
	}

	var infos []versionInfo
	for _, r := range releases {
		if r.Draft {
			continue
		}
		version := r.TagName
		if version == "" && r.Name != "" {
			version = r.Name
		}
		if version == "" {
			continue
		}
		tagName := r.TagName
		if tagName == "" {
			tagName = version
		}
		infos = append(infos, versionInfo{
			Version:     version,
			TagName:     tagName,
			Prerelease:  r.Prerelease || IsPrerelease(version),
			PublishedAt: r.PublishedAt,
		})
	}

	return infos, resp.Header.Get("ETag"), nil
}
