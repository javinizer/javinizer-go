package dmm

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"
)

const videoSearchAPIURL = "https://api.video.dmm.co.jp/graphql"

const videoSearchQuery = `query AvSearch($queryWord: String, $limit: Int!) {
  legacySearchPPV(floor: AV, sort: RECOMMENDED, queryWord: $queryWord, limit: $limit, includeExplicit: true, excludeUndelivered: false) {
    result { contents { id title packageImage { largeUrl } } }
  }
}`

const videoSearchLimit = 30

var (
	avContentIDRegex     = regexp.MustCompile(`^(?:\d+|[hn]_\d+)?[a-z]+\d{5}$`)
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
	Title        string `json:"title"`
	PackageImage struct {
		LargeURL string `json:"largeUrl"`
	} `json:"packageImage"`
}

func videoAVCID(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !isVideoDMMURL(raw) || u.Path != "/av/content/" {
		return ""
	}
	ids := u.Query()["id"]
	if len(ids) != 1 || !avContentIDRegex.MatchString(ids[0]) || ids[0] != extractContentIDFromURL(raw) {
		return ""
	}
	return ids[0]
}

func (s *scraper) findVideoProduct(ctx context.Context, sourceURL string, finalURL *url.URL) videoSearchContent {
	cid := videoAVCID(sourceURL)
	if cid == "" || finalURL == nil || videoAVCID(finalURL.String()) != cid {
		return videoSearchContent{}
	}
	for _, hit := range s.searchVideo(ctx, normalizeID(cid)) {
		if hit.ID == cid && strings.TrimSpace(hit.Title) != "" {
			return hit
		}
	}
	return videoSearchContent{}
}

func (s *scraper) searchVideo(ctx context.Context, displayID string) []videoSearchContent {
	m := plainDisplayIDRegex.FindStringSubmatch(displayID)
	if m == nil {
		return nil
	}
	if err := s.videoSearchLimiter.Wait(ctx); err != nil {
		return nil
	}

	resp, err := s.client.R().SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("Origin", newBaseURL).
		SetBody(map[string]any{
			"operationName": "AvSearch",
			"query":         videoSearchQuery,
			"variables":     map[string]any{"queryWord": strings.ToLower(m[1]) + " " + m[2], "limit": videoSearchLimit},
		}).
		Post(s.videoSearchURL())
	if err != nil {
		logging.Debugf("DMM: video search for %s failed: %v", displayID, err)
		return nil
	}
	if resp.StatusCode() != 200 {
		logging.Debugf("DMM: video search for %s returned status %d", displayID, resp.StatusCode())
		return nil
	}
	var out videoSearchResponse
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		logging.Debugf("DMM: video search for %s returned invalid JSON: %v", displayID, err)
		return nil
	}

	return out.Data.LegacySearchPPV.Result.Contents
}

func (s *scraper) findDigitalCoverURL(ctx context.Context, displayID, pageContentID string) string {
	want := normalizedContentIDWithoutPadding(normalizeContentID(displayID))
	wantPrefix := contentIDPrefix(pageContentID)
	for _, c := range s.searchVideo(ctx, displayID) {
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

func contentIDPrefix(contentID string) string {
	if m := contentIDPrefixRegex.FindStringSubmatch(strings.ToLower(contentID)); m != nil {
		return m[1]
	}
	return ""
}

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
