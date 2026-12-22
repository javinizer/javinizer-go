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
	name       string
	enabled    bool
	canHandle  bool
	extractID  string
	extractErr error
}

func (m *mockScraper) Name() string { return m.name }
func (m *mockScraper) Search(_ context.Context, _ string) (*models.ScraperResult, error) {
	return nil, nil
}
func (m *mockScraper) GetURL(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockScraper) IsEnabled() bool                                    { return m.enabled }
func (m *mockScraper) Config() *models.ScraperSettings                    { return nil }
func (m *mockScraper) Close() error                                       { return nil }
func (m *mockScraper) CanHandleURL(_ string) bool                         { return m.canHandle }
func (m *mockScraper) ExtractIDFromURL(_ string) (string, error) {
	if m.extractErr != nil {
		return "", m.extractErr
	}
	return m.extractID, nil
}
func (m *mockScraper) ScrapeURL(_ context.Context, _ string) (*models.ScraperResult, error) {
	return nil, nil
}

func regWith(scrapers ...*mockScraper) *scraperutil.ScraperRegistry {
	reg := scraperutil.NewScraperRegistry()
	for _, s := range scrapers {
		reg.RegisterInstance(s)
	}
	return reg
}

func TestIsNilInterface(t *testing.T) {
	var nilPtr *int
	var nilMap map[string]int
	var nilSlice []int
	s := "ok"
	assert.True(t, isNilInterface(nil))
	assert.True(t, isNilInterface(nilPtr))
	assert.True(t, isNilInterface(nilMap))
	assert.True(t, isNilInterface(nilSlice))
	assert.False(t, isNilInterface(42))
	assert.False(t, isNilInterface("x"))
	assert.False(t, isNilInterface(&s))
}

func TestParseInput(t *testing.T) {
	tests := []struct {
		name, input, wantID, wantHint string
		wantURL, wantErr              bool
	}{
		{"plain", "IPX-535", "IPX-535", "", false, false},
		{"spaces", "  IPX-535  ", "IPX-535", "", false, false},
		{"lowercase", "ipx-535", "ipx-535", "", false, false},
		{"no hyphen", "IPX535", "IPX535", "", false, false},
		{"empty", "", "", "", false, true},
		{"whitespace", "   ", "", "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ParseInput(tt.input, nil)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantID, res.ID)
			assert.Equal(t, tt.wantHint, res.ScraperHint)
			assert.Equal(t, tt.wantURL, res.IsURL)
		})
	}
}

func TestParseInputWithRegistry(t *testing.T) {
	dmmURL := "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ipx00535/"
	tests := []struct {
		name, input      string
		reg              *scraperutil.ScraperRegistry
		wantID, wantHint string
		wantURL, wantErr bool
		wantErrContains  string
	}{
		{
			name: "DMM handles URL", input: dmmURL,
			reg:    regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractID: "ipx00535"}),
			wantID: "ipx00535", wantHint: "dmm", wantURL: true,
		},
		{
			name: "disabled scraper falls through", input: "https://javbus.com/IPX-535",
			reg:    regWith(&mockScraper{name: "javbus", enabled: false, canHandle: true, extractID: "IPX-535"}),
			wantID: "https://javbus.com/IPX-535",
		},
		{
			name: "cannot handle URL treats as plain ID", input: dmmURL,
			reg:    regWith(&mockScraper{name: "javbus", enabled: true, canHandle: false}),
			wantID: dmmURL,
		},
		{
			name: "multiple scrapers first match wins", input: "https://javbus.com/IPX-535",
			reg: regWith(
				&mockScraper{name: "javbus", enabled: true, canHandle: true, extractID: "IPX-535"},
				&mockScraper{name: "javdb", enabled: true, canHandle: true, extractID: "IPX-535-DB"},
			),
			wantID: "IPX-535", wantHint: "javbus", wantURL: true,
		},
		{
			name: "empty registry", input: dmmURL, reg: regWith(), wantID: dmmURL,
		},
		{
			name: "nil registry", input: dmmURL, reg: nil, wantID: dmmURL,
		},
		{
			name: "malformed URL returns error", input: "https://www.dmm.co.jp/cid=INVALID/",
			reg:             regWith(&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("failed to extract ID")}),
			wantErr:         true,
			wantErrContains: "failed to extract ID",
		},
		{
			name: "first fails second succeeds", input: "https://javbus.com/IPX-535",
			reg: regWith(
				&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("dmm failed")},
				&mockScraper{name: "javbus", enabled: true, canHandle: true, extractID: "IPX-535"},
			),
			wantID: "IPX-535", wantHint: "javbus", wantURL: true,
		},
		{
			name: "all compatible fail", input: "https://www.dmm.co.jp/cid=INVALID/",
			reg: regWith(
				&mockScraper{name: "dmm", enabled: true, canHandle: true, extractErr: fmt.Errorf("dmm extraction failed")},
				&mockScraper{name: "r18dev", enabled: true, canHandle: true, extractErr: fmt.Errorf("r18dev extraction failed")},
			),
			wantErr:         true,
			wantErrContains: "extraction failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ParseInput(tt.input, tt.reg)
			if tt.wantErr {
				require.Error(t, err)
				if tt.wantErrContains != "" {
					assert.Contains(t, err.Error(), tt.wantErrContains)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantID, res.ID)
			assert.Equal(t, tt.wantHint, res.ScraperHint)
			assert.Equal(t, tt.wantURL, res.IsURL)
		})
	}
}

func TestReorderWithPriority(t *testing.T) {
	tests := []struct {
		name     string
		scrapers []string
		priority string
		expected []string
	}{
		{"at start", []string{"r18dev", "dmm", "javlibrary"}, "r18dev", []string{"r18dev", "dmm", "javlibrary"}},
		{"in middle", []string{"r18dev", "dmm", "javlibrary"}, "dmm", []string{"dmm", "r18dev", "javlibrary"}},
		{"at end", []string{"r18dev", "dmm", "javlibrary"}, "javlibrary", []string{"javlibrary", "r18dev", "dmm"}},
		{"not in list", []string{"r18dev", "dmm"}, "javlibrary", []string{"javlibrary", "r18dev", "dmm"}},
		{"empty list", []string{}, "r18dev", []string{"r18dev"}},
		{"single same", []string{"r18dev"}, "r18dev", []string{"r18dev"}},
		{"empty priority", []string{"r18dev", "dmm"}, "", []string{"r18dev", "dmm"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, reorderWithPriority(tt.scrapers, tt.priority))
		})
	}
}

func TestCalculateOptimalScrapers(t *testing.T) {
	tests := []struct {
		name            string
		requestScrapers []string
		configPriority  []string
		parsed          *parsedInput
		expected        []string
	}{
		{"nil parsed user override", []string{"javdb", "javbus"}, []string{"dmm", "r18dev"}, nil, []string{"javdb", "javbus"}},
		{"nil parsed config priority", []string{}, []string{"dmm", "r18dev"}, nil, []string{"dmm", "r18dev"}},
		{"no URL config priority", []string{}, []string{"dmm", "r18dev", "javlibrary"}, &parsedInput{ID: "IPX-123"}, []string{"dmm", "r18dev", "javlibrary"}},
		{"no URL user override", []string{"javdb", "javbus"}, []string{"dmm", "r18dev"}, &parsedInput{ID: "IPX-123"}, []string{"javdb", "javbus"}},
		{"URL filters and prioritizes hint", []string{}, []string{"dmm", "r18dev", "javlibrary", "javdb"}, &parsedInput{ID: "k", IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}, ScraperHint: "dmm"}, []string{"dmm", "javdb"}},
		{"URL user selection filtered", []string{"dmm", "r18dev", "javlibrary"}, []string{"dmm", "javdb"}, &parsedInput{ID: "k", IsURL: true, CompatibleScrapers: []string{"dmm"}, ScraperHint: "dmm"}, []string{"dmm"}},
		{"URL no compatible user fallback", []string{"javlibrary"}, []string{"dmm", "r18dev"}, &parsedInput{ID: "u", IsURL: true, CompatibleScrapers: []string{}}, []string{"javlibrary"}},
		{"URL no compatible config fallback", []string{}, []string{"dmm", "r18dev", "javlibrary"}, &parsedInput{ID: "u", IsURL: true, CompatibleScrapers: []string{}}, []string{"dmm", "r18dev", "javlibrary"}},
		{"multi-compatible config priority hint", []string{}, []string{"bbb", "aaa", "ccc"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb", "ccc"}, ScraperHint: "aaa"}, []string{"bbb", "aaa", "ccc"}},
		{"priority skips non-compatible", []string{}, []string{"xxx", "bbb", "aaa"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb"}, ScraperHint: "aaa"}, []string{"bbb", "aaa"}},
		{"user selection overrides priority hint", []string{"aaa", "bbb"}, []string{"bbb", "aaa", "ccc"}, &parsedInput{ID: "t", IsURL: true, CompatibleScrapers: []string{"aaa", "bbb", "ccc"}, ScraperHint: "aaa"}, []string{"aaa", "bbb"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, CalculateOptimalScrapers(tt.requestScrapers, tt.configPriority, tt.parsed))
		})
	}
}

func TestFilterScrapersForURL(t *testing.T) {
	tests := []struct {
		name         string
		userScrapers []string
		parsed       *parsedInput
		expected     []string
	}{
		{"nil parsed", []string{"dmm", "r18dev"}, nil, []string{"dmm", "r18dev"}},
		{"not a URL", []string{"dmm", "r18dev"}, &parsedInput{IsURL: false}, []string{"dmm", "r18dev"}},
		{"no compatible", []string{"dmm", "r18dev"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{}}, []string{"dmm", "r18dev"}},
		{"nil compatible", []string{"dmm", "r18dev"}, &parsedInput{IsURL: true}, []string{"dmm", "r18dev"}},
		{"empty user uses compatible", []string{}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}, []string{"dmm", "javdb"}},
		{"filters to compatible", []string{"dmm", "r18dev", "javlibrary"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}, []string{"dmm"}},
		{"no overlap falls back to compatible", []string{"javlibrary", "javbus"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb"}}, []string{"dmm", "javdb"}},
		{"partial overlap", []string{"dmm", "r18dev", "javdb"}, &parsedInput{IsURL: true, CompatibleScrapers: []string{"dmm", "javdb", "libredmm"}}, []string{"dmm", "javdb"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, filterScrapersForURL(tt.userScrapers, tt.parsed))
		})
	}
}
