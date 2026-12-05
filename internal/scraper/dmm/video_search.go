package dmm

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// videoSearchAPIURL is the GraphQL endpoint behind video.dmm.co.jp/av/list.
// It lists digital (streaming) releases, which www.dmm.co.jp search no longer
// returns, and needs no login: only a JP egress and the age_check_done cookie
// already sent by the DMM client.
const videoSearchAPIURL = "https://api.video.dmm.co.jp/graphql"

const videoSearchQuery = `query AvSearch($queryWord: String, $limit: Int!) {
  legacySearchPPV(floor: AV, sort: RECOMMENDED, queryWord: $queryWord, limit: $limit, includeExplicit: true, excludeUndelivered: false) {
    result { contents { id packageImage { largeUrl } } }
  }
}`

// videoSearchLimit bounds the fuzzy result list; "<label> <number>" queries
// rank the exact title within the first few hits.
const videoSearchLimit = 30

var (
	plainDisplayIDRegex  = regexp.MustCompile(`^([A-Za-z]+)-(\d+)$`)
	contentIDPrefixRegex = regexp.MustCompile(`^(\d+|[hn]_\d+)[a-z]`)
)

type videoSearchResponse struct {
	Data struct {
		LegacySearchPPV struct {
			Result struct {
				Contents []videoSearchContent `json:"contents"`
			} `json:"result"`
		} `json:"legacySearchPPV"`
	} `json:"data"`
}

type videoSearchContent struct {
	ID           string `json:"id"`
	PackageImage struct {
		LargeURL string `json:"largeUrl"`
	} `json:"packageImage"`
}

// findDigitalCoverURL returns the cover of the digital release matching
// displayID (e.g. "SONE-042" -> .../sone00042pl.jpg), or "" when the title has
// no digital release (DVD-only labels such as ABF) or the lookup fails. Only
// plain LABEL-NUMBER IDs are looked up; remaster and suffixed IDs keep the
// page's own images. pageContentID is the www page's content ID; when it has a
// DMM channel prefix (e.g. "1" in "1star835"), releases with another prefix
// are a different studio's title and are skipped.
func (s *scraper) findDigitalCoverURL(ctx context.Context, displayID, pageContentID string) string {
	m := plainDisplayIDRegex.FindStringSubmatch(displayID)
	if m == nil {
		return ""
	}
	if err := s.videoSearchLimiter.Wait(ctx); err != nil {
		return ""
	}

	resp, err := s.client.R().SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("Origin", newBaseURL).
		SetBody(map[string]any{
			"operationName": "AvSearch",
			"query":         videoSearchQuery,
			// The search only matches "<label> <number>"; the hyphenated
			// display ID returns no results.
			"variables": map[string]any{"queryWord": strings.ToLower(m[1]) + " " + m[2], "limit": videoSearchLimit},
		}).
		Post(s.videoSearchURL())
	if err != nil {
		logging.Debugf("DMM: video search for %s failed: %v", displayID, err)
		return ""
	}
	if resp.StatusCode() != 200 {
		logging.Debugf("DMM: video search for %s returned status %d", displayID, resp.StatusCode())
		return ""
	}
	var out videoSearchResponse
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		logging.Debugf("DMM: video search for %s returned invalid JSON: %v", displayID, err)
		return ""
	}

	want := normalizedContentIDWithoutPadding(normalizeContentID(displayID))
	wantPrefix := contentIDPrefix(pageContentID)
	for _, c := range out.Data.LegacySearchPPV.Result.Contents {
		if normalizedContentIDWithoutPadding(normalizeContentID(c.ID)) != want {
			continue
		}
		if prefix := contentIDPrefix(c.ID); wantPrefix != "" && prefix != "" && prefix != wantPrefix {
			continue
		}
		if !isDigitalCoverURL(c.PackageImage.LargeURL) {
			continue
		}
		logging.Debugf("DMM: digital release %s found for %s", c.ID, displayID)
		return c.PackageImage.LargeURL
	}
	return ""
}

// contentIDPrefix returns a content ID's DMM channel prefix ("1" in
// "1star00835", "h_1472" in "h_1472smkcx003"), or "" when it has none.
func contentIDPrefix(contentID string) string {
	if m := contentIDPrefixRegex.FindStringSubmatch(strings.ToLower(contentID)); m != nil {
		return m[1]
	}
	return ""
}

// isDigitalCoverURL accepts only https package images ("...pl.jpg") on DMM
// image hosts, so an unexpected API value never becomes the cover.
func isDigitalCoverURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(raw, "https://") {
		return false
	}
	switch u.Host {
	case "awsimgsrc.dmm.co.jp", "awsimgsrc.dmm.com", "pics.dmm.co.jp":
		return strings.HasSuffix(u.Path, "pl.jpg")
	}
	return false
}

func (s *scraper) videoSearchURL() string {
	if s.videoSearchEndpoint != "" {
		return s.videoSearchEndpoint
	}
	return videoSearchAPIURL
}
