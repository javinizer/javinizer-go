package localization

import (
	"runtime"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

func TestLocaleDetection(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"ja", "ja"}, {"ja_JP", "ja-JP"}, {"ja_JP.UTF-8", "ja-JP"}, {"en_us.utf-8", "en-us"},
		{"de_DE@euro", "de-DE"}, {"de_DE.UTF-8@euro", "de-DE"}, {"pt-BR", "pt-BR"}, {"", ""},
	} {
		assert.Equal(t, tc.want, normalizeOne(tc.raw))
	}

	for _, tc := range []struct {
		val  string
		want []string
	}{
		{"", nil}, {"   ", nil}, {"ja_JP", []string{"ja_JP"}},
		{"ja:en_US:en", []string{"ja", "en_US", "en"}}, {"ja:en:", []string{"ja", "en"}}, {"ja::en", []string{"ja", "en"}},
	} {
		assert.Equal(t, tc.want, parseLanguageEnv(tc.val))
	}

	for _, tc := range []struct{ raw, want []string }{
		{[]string{"ja_JP.UTF-8"}, []string{"ja-JP"}},
		{[]string{"C", "en_US.UTF-8"}, []string{"en-US"}},
		{[]string{"POSIX", "de_DE"}, []string{"de-DE"}},
		{[]string{"C", "POSIX", "C.UTF-8"}, []string{}},
		{[]string{"ja_JP.UTF-8", "!!bad!!"}, []string{"ja-JP"}},
		{[]string{"ja_JP.UTF-8", "ja_JP", "en_US.UTF-8"}, []string{"ja-JP", "en-US"}},
		{[]string{"zh_Hans"}, []string{"zh-Hans"}},
		{[]string{"de_DE.UTF-8@euro"}, []string{"de-DE"}},
		{[]string{}, []string{}},
	} {
		assert.Equal(t, tc.want, normalizeAndValidate(tc.raw))
	}

	for _, tc := range []struct {
		env  map[string]string
		want []string
	}{
		{map[string]string{"LANG": "ja_JP.UTF-8"}, []string{"ja_JP.UTF-8"}},
		{map[string]string{"LC_ALL": "de_DE.UTF-8", "LANG": "ja_JP.UTF-8"}, []string{"de_DE.UTF-8", "ja_JP.UTF-8"}},
		{map[string]string{"LC_MESSAGES": "fr_FR.UTF-8", "LANG": "en_US.UTF-8"}, []string{"fr_FR.UTF-8", "en_US.UTF-8"}},
		{map[string]string{"LANGUAGE": "ja:en_US:en", "LC_ALL": "de_DE.UTF-8", "LANG": "en_US.UTF-8"}, []string{"ja", "en_US", "en", "de_DE.UTF-8", "en_US.UTF-8"}},
		{map[string]string{"LANG": ""}, nil},
		{map[string]string{}, nil},
		{map[string]string{"LC_ALL": "   ", "LANG": "  "}, nil},
		{map[string]string{"LC_ALL": "C", "LANG": "POSIX"}, []string{"C", "POSIX"}},
	} {
		assert.Equal(t, tc.want, detectFromEnv(func(k string) string { return tc.env[k] }))
	}

	for _, tc := range []struct {
		env     map[string]string
		want    []string
		wantAny bool
	}{
		{map[string]string{"LANG": "ja_JP.UTF-8"}, []string{"ja-JP"}, false},
		{map[string]string{"LC_ALL": "de_DE.UTF-8", "LANG": "ja_JP.UTF-8"}, []string{"de-DE", "ja-JP"}, false},
		{map[string]string{"LANGUAGE": "ja:en_US", "LANG": "en_US.UTF-8"}, []string{"ja", "en-US"}, false},
		{map[string]string{"LC_ALL": "C", "LANG": "POSIX"}, []string{"en"}, true},
		{map[string]string{}, []string{"en"}, true},
		{map[string]string{"LANG": "!!invalid!!"}, []string{"en"}, true},
		{map[string]string{"LANG": "zh_Hans"}, []string{"zh-Hans"}, false},
	} {
		for _, k := range []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
			t.Setenv(k, tc.env[k])
		}
		got := DetectOSLocale()
		if tc.wantAny && runtime.GOOS == "windows" {
			require.NotEmpty(t, got)
			_, err := language.Parse(got[0])
			require.NoError(t, err)
			continue
		}
		assert.Equal(t, tc.want, got)
	}
}

func TestLocalizer(t *testing.T) {
	fs := fstest.MapFS{
		"locales/active.en.json": &fstest.MapFile{Data: []byte(`{"TUISettingsTitle":{"other":"Settings"},"TUIFilesFound":{"one":"Found {{.Count}} file","other":"Found {{.Count}} files"},"TUIFilesProcessed":{"one":"Processed {{.Count}} file in {{.Elapsed}}","other":"Processed {{.Count}} files in {{.Elapsed}}"}}`)},
		"locales/active.ja.json": &fstest.MapFile{Data: []byte(`{"TUISettingsTitle":{"other":"設定"}}`)},
	}
	lEn, err := NewFromFS(fs, "en")
	require.NoError(t, err)
	assert.Equal(t, "Settings", lEn.Localize("TUISettingsTitle"))
	assert.Contains(t, lEn.Localize("TUIFilesFound", map[string]any{"Count": 5}), "5 files")
	assert.Contains(t, lEn.Plural("TUIFilesProcessed", 1, map[string]any{"Elapsed": "2s"}), "1 file")
	assert.Contains(t, lEn.Plural("TUIFilesProcessed", 3, map[string]any{"Elapsed": "2s"}), "3 files")
	assert.NotEmpty(t, lEn.Localize("NonexistentMessageID"))
	assert.NotEmpty(t, lEn.Plural("Missing", 2))

	lJa, err := NewFromFS(fs, "ja")
	require.NoError(t, err)
	assert.Equal(t, "設定", lJa.Localize("TUISettingsTitle"))

	lFallback, err := NewFromFS(fstest.MapFS{"locales/active.en.json": fs["locales/active.en.json"]}, "ja")
	require.NoError(t, err)
	assert.Equal(t, "Settings", lFallback.Localize("TUISettingsTitle"))

	assert.Equal(t, "locales/active.en.json", CatalogPath("en"))
	emb, err := New("en")
	require.NoError(t, err)
	assert.Equal(t, "Settings", emb.Localize("TUISettingsTitle"))
	assert.Contains(t, emb.Plural("TUIFilesFound", 2, map[string]any{"Count": 2}), "files")
}
