package dmm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

// The freshly resolved counterpart: a display query resolved and verified
// this call (the resolver proved release 156 on the monthly page) whose
// selected product page (the digital page the URL finder prefers) still
// publishes a conflicting 品番 — DMM served another product there. Nothing
// is stale to invalidate, so the miss is immediate: no recursion, no honest
// retry through the verified resolver.
func TestSearchFreshResolutionConflictingPageRejected(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "searchstr=rct00156h/"):
			// The resolver's spelling finds the monthly product page.
			return 200, `<html><body><a href="/monthly/premium/-/detail/=/cid=9rct00156h/">remaster</a></body></html>`
		case strings.Contains(u, "searchstr=9rct00156h/"):
			// The URL finder's content-id spelling finds the digital page.
			return 200, `<html><body><a href="/digital/videoa/-/detail/=/cid=9rct00156h/">remaster</a></body></html>`
		case strings.Contains(u, "/monthly/"):
			return 200, `<html><body><h1 id="title" class="item">Remaster</h1>` +
				`<table><tr><td>品番：</td><td>RCT-156-HD</td></tr></table></body></html>`
		case strings.Contains(u, "/digital/"):
			return 200, `<html><body><h1 id="title" class="item">Wrong release</h1>` +
				`<table><tr><td>品番：</td><td>RCT-157-HD</td></tr></table></body></html>`
		case strings.Contains(u, "/search/="):
			return 200, `<html><body></body></html>`
		}
		return 404, ""
	}})

	res, err := s.Search(context.Background(), "RCT-156H")
	require.Error(t, err, "a freshly resolved page that numbers another release must miss honestly")
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "different release")
}

// When the unverified cached mapping cannot be invalidated (repository
// delete failure), Search must miss honestly rather than synthesize the
// query's identity onto the unverified page's metadata.
func TestCachedAIQueryInvalidateFailureMissesHonestly(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.contentIDRepo = &deleteFailingCIDRepo{cached: &models.ContentIDMapping{
		SearchID: "DV-818AI", ContentID: "dv00999ai", Source: "dmm",
	}}
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "searchstr=dv00999ai/"):
			return 200, `<html><body><a href="/digital/videoa/-/detail/=/cid=dv00999ai/">stale</a></body></html>`
		case strings.Contains(u, "cid=dv00999ai"):
			return 200, `<html><body><h1 id="title" class="item">Wrong release</h1></body></html>`
		}
		return 404, ""
	}})

	res, err := s.Search(context.Background(), "DV-818AI")
	require.Error(t, err, "an unverified mapping that cannot be invalidated must miss honestly")
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "no identity")
}

// Round 39: when the conflicting cached mapping cannot be invalidated
// (repository delete failure), Search must miss honestly instead of
// recursing on the same stale mapping — the conflict-side twin of the
// missing-品番 invalidation-failure miss above.
func TestCachedHQueryConflictInvalidateFailureMissesHonestly(t *testing.T) {
	s, _ := newRemasterTestScraper(t)
	s.contentIDRepo = &deleteFailingCIDRepo{cached: &models.ContentIDMapping{
		SearchID: "RCT-156H", ContentID: "1rct00156h", Source: "dmm",
	}}
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "/search/="):
			return 200, `<html><body><a href="/digital/videoa/-/detail/=/cid=1rct00156h/">stale</a></body></html>`
		case strings.Contains(u, "cid=1rct00156h"):
			return 200, `<html><body><h1 id="title" class="item">Wrong release</h1>` +
				`<table><tr><td>品番：</td><td>RCT-157-HD</td></tr></table></body></html>`
		}
		return 404, ""
	}})

	res, err := s.Search(context.Background(), "RCT-156H")
	require.Error(t, err, "a conflicting mapping that cannot be invalidated must miss honestly")
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "different release")
}

// deleteFailingCIDRepo serves cached lookups but fails deletes, pinning the
// miss-honestly branch of the cache self-heal.
type deleteFailingCIDRepo struct{ cached *models.ContentIDMapping }

func (f *deleteFailingCIDRepo) FindBySearchID(ctx context.Context, searchID string) (*models.ContentIDMapping, error) {
	return f.cached, nil
}

func (f *deleteFailingCIDRepo) Create(ctx context.Context, mapping *models.ContentIDMapping) error {
	return nil
}

func (f *deleteFailingCIDRepo) Delete(ctx context.Context, searchID string) error {
	return errors.New("delete failed")
}

func (f *deleteFailingCIDRepo) GetAll(ctx context.Context) ([]models.ContentIDMapping, error) {
	return nil, nil
}

// Round-25b: a cached H query whose page serves a markerless 品番 must miss
// honestly: the row names the base release (cid=1rct00156h under RCT-157),
// not the queried remaster, so returning its metadata would publish release
// 157's content under RCT-156H's identity. Round 39 routes that miss through
// the conflicting-cache self-heal: the mapping is invalidated, the retry
// resolves freshly, and the miss comes from the failed fresh resolution.
func TestCachedHQueryMarkerlessPageRejected(t *testing.T) {
	s, repo := newRemasterTestScraper(t)
	s.cacheContentID(context.Background(), "RCT-156H", "1rct00156h")
	s.client.SetTransport(&remasterRoundTripper{serve: func(u string) (int, string) {
		switch {
		case strings.Contains(u, "cid=1rct00156h"):
			return 200, `<html><body><h1 id="title" class="item">Base release</h1>` +
				`<table><tr><td>品番：</td><td>RCT-157</td></tr></table></body></html>`
		case strings.Contains(u, "/search/="):
			return 200, `<html><body></body></html>`
		}
		return 404, ""
	}})
	res, err := s.Search(context.Background(), "RCT-156H")
	require.Error(t, err, "the markerless 品番 names the base release and must miss honestly")
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "movie not found")
	_, lookupErr := repo.FindBySearchID(context.Background(), "RCT-156H")
	assert.Error(t, lookupErr, "the conflicting mapping is invalidated before the retry misses")
}

// The identity guard publishes nothing authoritative to compare for nil
// documents, unparseable display ids, or unparseable queries, and must keep
// the existing behavior in those cases rather than reject the page. A
// nonempty markerless 品番 — plain or E/Z-suffixed — is the exception: on a
// marker-bearing query it names the base release, never the remaster, and
// rejects the page.
func TestPageDisplayIdentityMatchesQueryGuards(t *testing.T) {
	page := func(display string) *goquery.Document {
		t.Helper()
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(
			"<html><body><table><tr><td>品番：</td><td>" + display + "</td></tr></table></body></html>"))
		require.NoError(t, err)
		return doc
	}
	for _, tc := range []struct {
		name  string
		doc   *goquery.Document
		query string
		want  bool
	}{
		{"nil document keeps existing behavior", nil, "DV-818AI", true},
		{"missing display value keeps existing behavior", page("???"), "DV-818AI", true},
		{"unparseable display keeps existing behavior", page("12345"), "DV-818AI", true},
		{"unparseable query keeps existing behavior", page("DV-818-AI"), "remastered", true},
		{"markerless display rejects a marker-bearing query", page("RCT-157"), "RCT-156H", false},
		{"compact markerless display rejects a marker-bearing query", page("RCT157"), "RCT-156H", false},
		{"e-suffixed markerless display rejects a marker-bearing query", page("RCT-157E"), "RCT-156H", false},
		{"z-suffixed markerless display rejects a marker-bearing query", page("RCT-157Z"), "RCT-156H", false},
		{"markerless display with unparseable query keeps existing behavior", page("RCT-157"), "remastered", true},
		{"mismatched release rejects", page("DV-819-AI"), "DV-818AI", false},
		{"matching release accepts", page("DV-818-AI"), "DV-818AI", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, pageDisplayIdentityMatchesQuery(tc.doc, tc.query))
		})
	}
}
