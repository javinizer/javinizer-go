package matcher

import (
	"context"
	"fmt"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockScraper struct {
	name, extractID    string
	enabled, canHandle bool
	extractErr         error
}

func (m *mockScraper) Name() string                                                  { return m.name }
func (m *mockScraper) Search(context.Context, string) (*models.ScraperResult, error) { return nil, nil }
func (m *mockScraper) GetURL(context.Context, string) (string, error)                { return "", nil }
func (m *mockScraper) IsEnabled() bool                                               { return m.enabled }
func (m *mockScraper) Config() *models.ScraperSettings                               { return nil }
func (m *mockScraper) Close() error                                                  { return nil }
func (m *mockScraper) CanHandleURL(string) bool                                      { return m.canHandle }
func (m *mockScraper) ScrapeURL(context.Context, string) (*models.ScraperResult, error) {
	return nil, nil
}
func (m *mockScraper) ExtractIDFromURL(string) (string, error) {
	if m.extractErr != nil {
		return "", m.extractErr
	}
	return m.extractID, nil
}

func regWith(scrapers ...*mockScraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	for _, s := range scrapers {
		reg.RegisterInstance(s)
	}
	return reg
}

func TestIsNilInterface(t *testing.T) {
	var p *int
	var m map[string]int
	var s []int
	v := "ok"
	for _, tc := range []struct {
		v    any
		want bool
	}{{nil, true}, {p, true}, {m, true}, {s, true}, {42, false}, {"x", false}, {&v, false}} {
		assert.Equal(t, tc.want, isNilInterface(tc.v))
	}
}

func TestParseInputAndRegistry(t *testing.T) {
	dmmURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/"
	for _, tc := range []struct {
		name, in, id, hint, errSub string
		reg                        *scraperutil.ScraperRegistry
		isURL, wantErr             bool
	}{
		{"plain", "IPX-535", "IPX-535", "", "", nil, false, false},
		{"spaces", "  IPX-535  ", "IPX-535", "", "", nil, false, false},
		{"lowercase", "ipx-535", "ipx-535", "", "", nil, false, false},
		{"no hyphen", "IPX535", "IPX535", "", "", nil, false, false},
		{"empty", "", "", "", "", nil, false, true},
		{"whitespace", "   ", "", "", "", nil, false, true},
		{"DMM handles", dmmURL, "ipx00535", "dmm", "", regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractID: "ipx00535"}), true, false},
		{"disabled falls through", "https://javbus.com/IPX-535", "https://javbus.com/IPX-535", "", "", regWith(&mockScraper{name: "javbus", canHandle: true, extractID: "IPX-535"}), false, false},
		{"cannot handle", dmmURL, dmmURL, "", "", regWith(&mockScraper{name: "javbus", enabled: true}), false, false},
		{"first match wins", "https://javbus.com/IPX-535", "IPX-535", "javbus", "", regWith(&mockScraper{name: "javbus", enabled: true, canHandle: true, extractID: "IPX-535"}, &mockScraper{name: "javdb", enabled: true, canHandle: true, extractID: "IPX-535-DB"}), true, false},
		{"empty registry", dmmURL, dmmURL, "", "", regWith(), false, false},
		{"nil registry", dmmURL, dmmURL, "", "", nil, false, false},
		{"malformed URL", "https://www.dmm.co.jp/cid=INVALID/", "", "", "failed to extract ID", regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("failed to extract ID")}), false, true},
		{"first fails second wins", "https://javbus.com/IPX-535", "IPX-535", "javbus", "", regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("dmm failed")}, &mockScraper{name: "javbus", enabled: true, canHandle: true, extractID: "IPX-535"}), true, false},
		{"all fail", "https://www.dmm.co.jp/cid=INVALID/", "", "", "extraction failed", regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("dmm extraction failed")}, &mockScraper{name: "r18dev", enabled: true, canHandle: true, extractErr: fmt.Errorf("r18dev extraction failed")}), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := ParseInput(tc.in, tc.reg)
			if tc.wantErr {
				require.Error(t, err)
				if tc.errSub != "" {
					assert.Contains(t, err.Error(), tc.errSub)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []any{tc.id, tc.hint, tc.isURL}, []any{res.ID, res.ScraperHint, res.IsURL})
		})
	}
}

func TestReorderCalculateAndFilterScrapers(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		pri  string
		want []string
	}{
		{[]string{"r18dev", "dmm", "javlibrary"}, "r18dev", []string{"r18dev", "dmm", "javlibrary"}},
		{[]string{"r18dev", "dmm", "javlibrary"}, "dmm", []string{"dmm", "r18dev", "javlibrary"}},
		{[]string{"r18dev", "dmm", "javlibrary"}, "javlibrary", []string{"javlibrary", "r18dev", "dmm"}},
		{[]string{"r18dev", "dmm"}, "javlibrary", []string{"javlibrary", "r18dev", "dmm"}},
		{[]string{}, "r18dev", []string{"r18dev"}}, {[]string{"r18dev"}, "r18dev", []string{"r18dev"}},
		{[]string{"r18dev", "dmm"}, "", []string{"r18dev", "dmm"}},
	} {
		assert.Equal(t, tc.want, reorderWithPriority(tc.in, tc.pri))
	}
	for _, tc := range []struct {
		req, cfg, want []string
		parsed         *parsedInput
	}{
		{[]string{"javdb", "javbus"}, []string{"dmm", "r18dev"}, []string{"javdb", "javbus"}, nil},
		{[]string{}, []string{"dmm", "r18dev"}, []string{"dmm", "r18dev"}, nil},
		{[]string{}, []string{"dmm", "r18dev", "javlibrary"}, []string{"dmm", "r18dev", "javlibrary"}, &parsedInput{ID: "IPX-123"}},
		{[]string{"javdb", "javbus"}, []string{"dmm", "r18dev"}, []string{"javdb", "javbus"}, &parsedInput{ID: "IPX-123"}},
		{[]string{}, []string{"dmm", "r18dev", "javlibrary", "javdb"}, []string{"dmm", "javdb"}, &parsedInput{ID: "k", IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}, ScraperHint: "dmm"}},
		{[]string{"dmm", "r18dev", "javlibrary"}, []string{"dmm", "javdb"}, []string{"dmm"}, &parsedInput{ID: "k", IsURL: true, CompatibleScrapers: []string{"dmm"}, ScraperHint: "dmm"}},
		{[]string{"javlibrary"}, []string{"dmm", "r18dev"}, []string{"javlibrary"}, &parsedInput{ID: "u", IsURL: true, CompatibleScrapers: []string{}}},
		{[]string{}, []string{"dmm", "r18dev", "javlibrary"}, []string{"dmm", "r18dev", "javlibrary"}, &parsedInput{ID: "u", IsURL: true, CompatibleScrapers: []string{}}},
		{[]string{}, []string{"bbb", "aaa", "ccc"}, []string{"bbb", "aaa", "ccc"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb", "ccc"}, ScraperHint: "aaa"}},
		{[]string{}, []string{"xxx", "bbb", "aaa"}, []string{"bbb", "aaa"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb"}, ScraperHint: "aaa"}},
		{[]string{"aaa", "bbb"}, []string{"bbb", "aaa", "ccc"}, []string{"aaa", "bbb"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb", "ccc"}, ScraperHint: "aaa"}},
	} {
		assert.Equal(t, tc.want, CalculateOptimalScrapers(tc.req, tc.cfg, tc.parsed))
	}
	for _, tc := range []struct {
		user, want []string
		parsed     *parsedInput
	}{
		{[]string{"dmm", "r18dev"}, []string{"dmm", "r18dev"}, nil},
		{[]string{"dmm", "r18dev"}, []string{"dmm", "r18dev"}, &parsedInput{IsURL: false}},
		{[]string{"dmm", "r18dev"}, []string{"dmm", "r18dev"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{}}},
		{[]string{"dmm", "r18dev"}, []string{"dmm", "r18dev"}, &parsedInput{IsURL: true}},
		{[]string{}, []string{"dmm", "javdb"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}},
		{[]string{"dmm", "r18dev", "javlibrary"}, []string{"dmm"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}},
		{[]string{"javlibrary", "javbus"}, []string{"dmm", "javdb"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}},
		{[]string{"dmm", "r18dev", "javdb"}, []string{"dmm", "javdb"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb", "libredmm"}}},
	} {
		assert.Equal(t, tc.want, filterScrapersForURL(tc.user, tc.parsed))
	}
}
