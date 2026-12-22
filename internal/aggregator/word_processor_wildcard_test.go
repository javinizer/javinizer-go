package aggregator

import (
	"context"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wildcardCfg() *MetadataConfig {
	return MetadataConfigFromApp(&config.MetadataConfig{WordReplacement: config.WordReplacementConfig{Enabled: true}})
}

func oneWild(pattern, repl string) *wordProcessor {
	return newWordProcessorWithEntries(wildcardCfg(), []wordReplacementEntry{
		{orig: pattern, repl: repl, wildcardRe: compileWildcardPattern(pattern)},
	})
}

type modeFakeLookup struct {
	rows []struct{ o, r, m string }
}

func (f *modeFakeLookup) GetReplacementMap(context.Context) (map[string]string, error) {
	return nil, nil
}

func (f *modeFakeLookup) GetReplacementEntries(context.Context) ([]models.WordReplacement, error) {
	rows := make([]models.WordReplacement, 0, len(f.rows))
	for _, r := range f.rows {
		rows = append(rows, models.WordReplacement{Original: r.o, Replacement: r.r, MatchMode: r.m})
	}
	return rows, nil
}

func TestWordProcessor_WildcardsAndLiterals(t *testing.T) {
	for _, in := range []string{"チ○ポ", "チ◯ポ", "チ〇ポ", "チ●ポ", "チ*ポ", "チ＊ポ", "チ×ポ", "チ✕ポ", "チ✖ポ"} {
		assert.Equal(t, "チンポ", oneWild("チ?ポ", "チンポ").Apply(in), in)
	}

	cases := []struct{ name, pattern, repl, in, want string }{
		{"multi glyph run", "チ?ポ", "チンポ", "チ●●ポを咥える人妻", "チンポを咥える人妻"},
		{"embedded cjk", "ま?こ[1]", "まんこ", "彼女のま●こ[1]の話", "彼女のまんこの話"},
		{"sentinel collapse", "チ??ポ", "ダブル", "チ●ポ", "ダブル"},
		{"fullwidth sentinel", "チ？ポ", "全角", "チ○ポ", "全角"},
		{"literal suffix present", "ま?こ[1]", "まんこ", "ま○こ[1]", "まんこ"},
		{"literal suffix absent", "ま?こ[1]", "まんこ", "ま○こ2", "ま○こ2"},
		{"no backtrack cjk", "チ?", "X", "チ○●x", "チ○●x"},
		{"no backtrack latin tail", "F?", "Fuck", "F***○d", "F***○d"},
		{"latin over-extension", "F?", "Fuck", "F****d", "F****d"},
		{"standalone latin run", "F?", "Fuck", "F***", "Fuck"},
		{"spaced latin run", "F?", "Fuck", "彼は F*** が好き", "彼は Fuck が好き"},
		{"cjk seam replaces", "F?", "Fuck", "F●●ま", "Fuckま"},
		{"latin seam blocks", "F?", "Fuck", "F●●x", "F●●x"},
		{"no sentinel literal", "ワイルド", "W", "ワイルド", "W"},
		{"no sentinel blocked by latin", "ワイルド", "W", "ワイルドx", "ワイルドx"},
		{"no sentinel bounded in cjk", "ワイルド", "W", "彼女のワイルド時代", "彼女のW時代"},
		{"leading latin blocks", "?ポ", "Y", "x●ポ", "x●ポ"},
		{"leading cjk boundary passes", "?ポ", "Y", "彼●ポ", "彼Y"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, oneWild(tc.pattern, tc.repl).Apply(tc.in))
		})
	}

	assert.Nil(t, compileWildcardPattern(""))
	assert.NotNil(t, compileWildcardPattern("?"))
	assert.NotNil(t, compileWildcardPattern("チ?ポ"))

	wpEmpty := NewWordProcessor(wildcardCfg(), nil)
	assert.Equal(t, "hello", wpEmpty.Apply("hello"))

	wpLit := newWordProcessorWithCache(wildcardCfg(), nil, map[string]string{
		"foo": "bar", "baz": "qux", "F***": "Fuck", "F***e": "Force", "F*****g": "Forcing",
	})
	assert.Equal(t, "bar qux", wpLit.Apply("foo baz"))
	assert.Equal(t, "hello", wpLit.Apply("hello"))
	movie := &models.Movie{Title: "F****d Entry"}
	wpLit.applyToMovie(movie)
	assert.Equal(t, "F****d Entry", movie.Title)

	repo := &modeFakeLookup{rows: []struct{ o, r, m string }{
		{"", "BOOM", "wildcard"},
		{"old", "new", ""},
		{"ok", "fine", "literal"},
		{"チ?ポ", "チンポ", "wildcard"},
	}}
	wp := NewWordProcessor(wildcardCfg(), repo)
	done := make(chan string, 1)
	go func() { done <- wp.Apply("anything at all") }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Apply hung on empty-original wildcard entry")
	}
	assert.Equal(t, "new", wp.Apply("old"))
	assert.Equal(t, "fine", wp.Apply("ok"))
	assert.Equal(t, "チンポ", wp.Apply("チ●ポ"))
	assert.Equal(t, "unchanged", wp.Apply("unchanged"))
}

func TestWordBoundaryRunesRespectUnicodeAndSentinels(t *testing.T) {
	const text = "日é*界"
	for _, tc := range []struct {
		name          string
		text          string
		offset        int
		before, after rune
	}{
		{"empty", "", 0, -1, -1},
		{"negative", text, -1, -1, -1},
		{"start", text, 0, -1, '日'},
		{"after Japanese", text, len("日"), '日', 'é'},
		{"after accented Latin", text, len("日é"), 'é', '*'},
		{"after censor marker", text, len("日é*"), '*', '界'},
		{"end", text, len(text), '界', -1},
		{"past end", text, len(text) + 1, -1, -1},
	} {
		require.Equal(t, tc.before, boundaryRuneBefore(tc.text, tc.offset), tc.name)
		require.Equal(t, tc.after, boundaryRuneAfter(tc.text, tc.offset), tc.name)
	}
}
