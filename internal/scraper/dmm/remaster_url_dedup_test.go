package dmm

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveRemasterContentIDKeepsPrefixDistinctCandidates(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	rt := &remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "/search/="):
			return 200, `<a href="/mono/dvd/-/detail/=/cid=1rct00156h/">first prefix</a>` +
				`<a href="/mono/dvd/-/detail/=/cid=9rct00156h/">second prefix</a>`
		case strings.Contains(u, "cid=1rct00156h"):
			return 200, `<table><tr><td>品番：</td><td>RCT-999-HD</td></tr></table>`
		case strings.Contains(u, "cid=9rct00156h"):
			return 200, `<table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table>`
		}
		return 404, ""
	}}
	s.client.SetTransport(rt)

	cid, err := s.ResolveContentIDCtx(context.Background(), "RCT-156H")
	require.NoError(t, err)
	assert.Equal(t, "9rct00156h", cid)
}

func TestRemasterVerificationDeduplicatesURLs(t *testing.T) {
	for _, browser := range []bool{false, true} {
		t.Run(map[bool]string{false: "http", true: "browser"}[browser], func(t *testing.T) {
			s, _ := newRemasterTestScraper(t)
			s.useBrowser = browser
			hits := map[string]int{}
			urls := []string{"https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=1rct00156h/", "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=1rct00156h/"}
			if browser {
				urls = []string{"https://video.dmm.co.jp/av/content/?id=1rct00156h"}
			}
			page := `<table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table>`
			s.browserFetch = func(ctx context.Context, u string) (pageSnapshot, error) {
				hits[u]++
				return pageSnapshot{HTML: page, URL: u}, nil
			}
			s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
				if strings.Contains(u, "/search/=") {
					html := ""
					for _, url := range urls {
						html += `<a href="` + url + `">Product</a><a href="` + url + `">Duplicate</a>`
					}
					return 200, html
				}
				hits[u]++
				return 200, page
			}})
			cid, err := s.ResolveContentID("RCT-156H")
			require.NoError(t, err)
			assert.Equal(t, "1rct00156h", cid)
			for _, url := range urls {
				assert.Equal(t, 1, hits[url], url)
			}
		})
	}
}
