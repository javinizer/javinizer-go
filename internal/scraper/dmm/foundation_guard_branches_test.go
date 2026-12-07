package dmm

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/stretchr/testify/require"
)

// These pins keep the guard-only extraction independently covered before
// the marker query resolver is introduced in the dependent slice.
func TestFoundationIdentityGuardBranches(t *testing.T) {
	tail, ok := remasterid.ParseTail("h_003rct00156h")
	require.True(t, ok)
	require.Equal(t, "00156", tail.Number)
	_, _, ok = remasterid.SplitSeparatorSeriesTail("???-156H")
	require.False(t, ok)
}

func TestFoundationSearchRejectsConflictingDisplay(t *testing.T) {
	s, repo := newRemasterTestScraper(t)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
		SearchID: "RCT-156H", ContentID: "1rct00156h", Source: s.Name(),
	}))
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		if strings.Contains(u, "/search/=") {
			return 200, `<a href="/mono/dvd/-/detail/=/cid=1rct00156h/">candidate</a>`
		}
		if strings.Contains(u, "cid=1rct00156h") {
			return 200, `<h1 id="title" class="item">Wrong release</h1><table><tr><td>品番：</td><td>RCT-157-HD</td></tr></table>`
		}
		return 404, ""
	}})
	result, err := s.Search(context.Background(), "RCT-156H")
	require.Error(t, err)
	require.Nil(t, result)
}

type staticSearchTransport struct{}

func (t *staticSearchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `<a href="https://www.dmm.co.jp/mono/dvd/-/detail/=/cid=abc/">candidate</a>`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestSearch_RateLimitWaitCanceledReturnsError(t *testing.T) {
	s, repo := newRemasterTestScraper(t)
	s.useBrowser = false
	s.rateLimiter = ratelimit.NewLimiter(time.Hour)
	require.NoError(t, repo.Create(context.Background(), &models.ContentIDMapping{
		SearchID: "ABC", ContentID: "abc", Source: s.Name(),
	}))
	s.client.SetTransport(&staticSearchTransport{})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	result, err := s.Search(ctx, "abc")
	require.Error(t, err)
	require.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), "rate limit wait failed")
}
