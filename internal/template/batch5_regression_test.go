package template

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNumericPaddingWidthCapped(t *testing.T) {
	engine := NewEngine()
	ctx := &Context{
		ID:          "IPX-123",
		Index:       5,
		PartNumber:  2,
		IsMultiPart: true,
	}

	cases := []struct {
		name string
		tmpl string
		want string
	}{
		{name: "huge PART width capped to 9", tmpl: "<PART:999999999>", want: "000000002"},
		{name: "huge DISC width capped to 9", tmpl: "<DISC:999999999999999999999>", want: "000000002"},
		{name: "huge INDEX width capped to 9", tmpl: "<INDEX:10>", want: "000000005"},
		{name: "zero padding ignored", tmpl: "<INDEX:0>", want: "5"},
		{name: "leading zeros valid width", tmpl: "<INDEX:03>", want: "005"},
		{name: "signed format injection rejected", tmpl: "<PART:+999999999>", want: "2"},
		{name: "alpha suffix rejected", tmpl: "<PART:999999999x>", want: "2"},
		{name: "normal width preserved", tmpl: "<PART:2>", want: "02"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := engine.Execute(tc.tmpl, ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	w, ok := parsePaddingWidth("")
	assert.False(t, ok)
	assert.Equal(t, 0, w)
}

func TestParseActressModifier_UnicodeCaseLengthMismatch(t *testing.T) {
	engine := NewEngine()
	ctx := &Context{
		Actresses: []string{"Yua Mikami", "Ai Uehara"},
	}

	cases := []struct {
		name     string
		modifier string
		wantSet  bool
		wantDel  string
	}{
		{
			name:     "expanding unicode before DELIM does not panic",
			modifier: "\u023f\u023f\u023f\u023f,DELIM= | ",
			wantSet:  true,
			wantDel:  " | ",
		},
		{
			name:     "shrinking unicode before lowercase delim",
			modifier: "\u0131\u0131,delim= + ",
			wantSet:  true,
			wantDel:  " + ",
		},
		{
			name:     "short modifier without delim",
			modifier: "JA",
			wantSet:  false,
			wantDel:  "",
		},
		{
			name:     "no delim longer than keyword",
			modifier: "FIRSTNAMEORDER",
			wantSet:  false,
			wantDel:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := engine.parseActressModifier(tc.modifier)
			assert.Equal(t, tc.wantSet, parsed.delimSet)
			assert.Equal(t, tc.wantDel, parsed.delimiter)
		})
	}

	got, err := engine.Execute("<ACTORS:\u023f\u023f\u023f\u023f,DELIM= / >", ctx)
	require.NoError(t, err)
	assert.Equal(t, "Yua Mikami / Ai Uehara", got)
}

func TestSanitizeWindowsReservedDeviceNames(t *testing.T) {
	reserved := []string{
		"CON", "con", "PRN", "AUX", "NUL",
		"COM1", "com9", "LPT1", "lpt9",
		"CON.txt", "nul.jpg", "COM1.tar.gz", "AUX .nfo",
	}

	for _, name := range reserved {
		t.Run("filename_"+name, func(t *testing.T) {
			got := SanitizeFilename(name)
			assert.Equal(t, "_"+name, got)
		})
		t.Run("folder_"+name, func(t *testing.T) {
			got := SanitizeFolderPath(name)
			assert.Equal(t, "_"+name, got)
		})
	}

	assert.Equal(t, "CONSOLE.jpg", SanitizeFilename("CONSOLE.jpg"))
	assert.Equal(t, "COM10", SanitizeFilename("COM10"))
	assert.Equal(t, "", SanitizeFilename(""))
	assert.Equal(t, "", SanitizeFolderPath(""))
}
