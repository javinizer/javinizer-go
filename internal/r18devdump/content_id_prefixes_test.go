package r18devdump

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func compressTestTSV(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func TestContentIDPrefixLookup_Parity(t *testing.T) {
	const (
		wantKeyCount      = 24271
		wantTotalPrefixes = 36205
		wantSHA256        = "da206a140fa34fba77f2e1349f8132d10f3530b8569ef54e3d3457ee003d41eb"
	)

	require.Len(t, ContentIDPrefixLookup, wantKeyCount)

	keys := make([]string, 0, len(ContentIDPrefixLookup))
	for k := range ContentIDPrefixLookup {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	totalPrefixes := 0
	var buf bytes.Buffer
	for _, k := range keys {
		prefixes := ContentIDPrefixLookup[k]
		require.NotEmpty(t, prefixes, "series %q should have at least one prefix", k)
		totalPrefixes += len(prefixes)
		buf.WriteString(k)
		buf.WriteByte('\t')
		buf.WriteString(strings.Join(prefixes, ","))
		buf.WriteByte('\n')
	}

	assert.Equal(t, wantTotalPrefixes, totalPrefixes)
	sum := sha256.Sum256(buf.Bytes())
	assert.Equal(t, wantSHA256, hex.EncodeToString(sum[:]))
}

func TestContentIDPrefixLookup_SpotChecks(t *testing.T) {
	testCases := []struct {
		series string
		want   []string
	}{
		{
			series: "aacv",
			want:   []string{""},
		},
		{
			series: "aa",
			want:   []string{"", "13", "n_600", "n_605", "n_949"},
		},
		{
			series: "abf",
			want:   []string{"118", "436"},
		},
		{
			series: "san",
			want:   []string{"118", "h_259", "h_796"},
		},
		{
			series: "aajb",
			want: []string{
				"", "2", "3", "4", "5", "6", "9", "12", "13", "17", "18",
				"23", "24", "28", "29", "33", "41", "49", "55", "59", "76",
				"83", "140", "143", "434", "483", "504", "764", "766", "769",
				"h_021", "h_068", "h_093", "h_108", "h_175", "h_229", "h_246",
				"h_308", "h_327", "h_480", "h_491", "h_618",
			},
		},
		{
			series: "zzzm",
			want:   []string{"h_1617"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.series, func(t *testing.T) {
			got, ok := ContentIDPrefixLookup[tc.series]
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLoadContentIDPrefixLookup(t *testing.T) {
	t.Run("valid TSV with empty and multiple prefixes", func(t *testing.T) {
		gz := compressTestTSV(t, "aacv\t\n\naa\t,13,n_600\nabf\t118,436\n")
		got, err := loadContentIDPrefixLookup(gz)
		require.NoError(t, err)
		assert.Equal(t, map[string][]string{
			"aacv": {""},
			"aa":   {"", "13", "n_600"},
			"abf":  {"118", "436"},
		}, got)
	})

	t.Run("invalid gzip header", func(t *testing.T) {
		_, err := loadContentIDPrefixLookup([]byte("not-gzip-data"))
		require.Error(t, err)
	})

	t.Run("truncated gzip payload", func(t *testing.T) {
		gz := compressTestTSV(t, "abf\t118,436\n")
		truncated := gz[:len(gz)-4]
		_, err := loadContentIDPrefixLookup(truncated)
		require.Error(t, err)
	})

	t.Run("malformed line without tab", func(t *testing.T) {
		gz := compressTestTSV(t, "abf\t118\nmissing-tab\n")
		_, err := loadContentIDPrefixLookup(gz)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "malformed content ID prefix entry")
	})
}

func TestMustLoadContentIDPrefixLookup(t *testing.T) {
	t.Run("valid payload", func(t *testing.T) {
		gz := compressTestTSV(t, "abf\t118,436\n")
		got := mustLoadContentIDPrefixLookup(gz)
		assert.Equal(t, map[string][]string{"abf": {"118", "436"}}, got)
	})

	t.Run("corrupt payload panics", func(t *testing.T) {
		assert.PanicsWithValue(
			t,
			"r18devdump: failed to load embedded content ID prefixes: gzip: invalid header",
			func() {
				mustLoadContentIDPrefixLookup([]byte("not-a-valid-gzip-header"))
			},
		)
	})
}
