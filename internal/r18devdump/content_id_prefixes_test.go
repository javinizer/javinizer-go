package r18devdump

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentIDPrefixLookup_Parity(t *testing.T) {
	require.Len(t, ContentIDPrefixLookup, 24271)
	keys := make([]string, 0, len(ContentIDPrefixLookup))
	for k := range ContentIDPrefixLookup {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	total := 0
	var buf bytes.Buffer
	for _, k := range keys {
		p := ContentIDPrefixLookup[k]
		require.NotEmpty(t, p, "series %q", k)
		total += len(p)
		buf.WriteString(k + "\t" + strings.Join(p, ",") + "\n")
	}
	assert.Equal(t, 36205, total)
	sum := sha256.Sum256(buf.Bytes())
	assert.Equal(t, "da206a140fa34fba77f2e1349f8132d10f3530b8569ef54e3d3457ee003d41eb", hex.EncodeToString(sum[:]))
}

func TestContentIDPrefixLookup_SpotChecks(t *testing.T) {
	for _, tc := range []struct {
		series string
		want   []string
	}{
		{"aacv", []string{""}},
		{"aa", []string{"", "13", "n_600", "n_605", "n_949"}},
		{"abf", []string{"118", "436"}},
		{"san", []string{"118", "h_259", "h_796"}},
		{"aajb", []string{"", "2", "3", "4", "5", "6", "9", "12", "13", "17", "18", "23", "24", "28", "29", "33", "41", "49", "55", "59", "76", "83", "140", "143", "434", "483", "504", "764", "766", "769", "h_021", "h_068", "h_093", "h_108", "h_175", "h_229", "h_246", "h_308", "h_327", "h_480", "h_491", "h_618"}},
		{"zzzm", []string{"h_1617"}},
	} {
		t.Run(tc.series, func(t *testing.T) {
			got, ok := ContentIDPrefixLookup[tc.series]
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLoadContentIDPrefixLookup(t *testing.T) {
	got, err := loadContentIDPrefixLookup(gzipped(t, "aacv\t\n\naa\t,13,n_600\nabf\t118,436\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"aacv": {""}, "aa": {"", "13", "n_600"}, "abf": {"118", "436"}}, got)

	valid := gzipped(t, "abf\t118,436\n")
	for _, tc := range []struct {
		name    string
		data    []byte
		wantErr string
	}{
		{"invalid gzip header", []byte("not-gzip-data"), ""},
		{"truncated gzip payload", valid[:len(valid)-4], ""},
		{"malformed line without tab", gzipped(t, "abf\t118\nmissing-tab\n"), "malformed content ID prefix entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadContentIDPrefixLookup(tc.data)
			require.Error(t, err)
			if tc.wantErr != "" {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
		})
	}
}

func TestMustLoadContentIDPrefixLookup(t *testing.T) {
	assert.Equal(t, map[string][]string{"abf": {"118", "436"}}, mustLoadContentIDPrefixLookup(gzipped(t, "abf\t118,436\n")))
	assert.PanicsWithValue(t, "r18devdump: failed to load embedded content ID prefixes: gzip: invalid header", func() {
		mustLoadContentIDPrefixLookup([]byte("not-a-valid-gzip-header"))
	})
}
