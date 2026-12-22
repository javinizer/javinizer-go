package template

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustExec(t *testing.T, e *Engine, tmpl string, ctx *Context) string {
	t.Helper()
	got, err := e.Execute(tmpl, ctx)
	require.NoError(t, err)
	return got
}

func prebuiltActressNames(details []ActressDetail) []string {
	out := make([]string, len(details))
	for i, d := range details {
		if d.LastName != "" {
			out[i] = d.LastName + " " + d.FirstName
		} else {
			out[i] = d.FirstName
		}
	}
	return out
}

func TestTemplateEngine_BasicAndZeroTags(t *testing.T) {
	e := NewEngine()
	tests := []struct {
		name string
		tmpl string
		ctx  *Context
		want string
	}{
		{"rating decimal", "<ID> <RATING>", &Context{ID: "ABC-123", Rating: 4.5}, "ABC-123 4.5"},
		{"rating whole", "<RATING>", &Context{ID: "ABC-123", Rating: 7.0}, "7.0"},
		{"rating zero", "<ID> <RATING>", &Context{ID: "ABC-123", Rating: 0}, "ABC-123 "},
		{"SET resolves Series", "<ID> [<SET>]", &Context{ID: "ABC-123", Series: "Test Series"}, "ABC-123 [Test Series]"},
		{"SET language modifier", "<SET:en>", &Context{Series: "JP", Translations: map[string]models.MovieTranslation{"en": {Language: "en", Series: "English Series"}}}, "English Series"},
		{"resolution cached", "<ID> - <RESOLUTION>", &Context{ID: "TEST-001", cachedMediaInfo: &mediainfo.VideoInfo{Height: 1080}}, "TEST-001 - 1080p"},
		{"resolution empty", "<ID> - <RESOLUTION>", &Context{ID: "TEST-001"}, "TEST-001 - "},
		{"zero runtime", "<ID> (<RUNTIME>min)", &Context{ID: "TEST-001"}, "TEST-001 (min)"},
		{"zero index", "fanart<INDEX>.jpg", &Context{ID: "TEST-001"}, "fanart.jpg"},
		{"empty actresses", "<ID> - <ACTORS>", &Context{ID: "TEST-001"}, "TEST-001 - "},
		{"empty genres", "<ID> (<GENRES>)", &Context{ID: "TEST-001"}, "TEST-001 ()"},
		{"part suffix", "<PARTSUFFIX>", &Context{PartSuffix: "-pt1"}, "-pt1"},
		{"filename strips ext", "<FILENAME>", &Context{OriginalFilename: "video.mp4"}, "video"},
		{"filename keeps ext", "<FILENAME_EXT>", &Context{OriginalFilename: "video.mp4"}, "video.mp4"},
		{"unknown actress unset mode", "<ACTORS>", &Context{GroupActress: true, GroupUnknownActressName: "@Unknown"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, mustExec(t, e, tt.tmpl, tt.ctx))
		})
	}
	ctx := &Context{ID: "ABC-123", Series: "Same Value"}
	assert.Equal(t, mustExec(t, e, "<SERIES>", ctx), mustExec(t, e, "<SET>", ctx))
}

func TestSanitizeFilename(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"forward slash", "Test/Movie", "Test-Movie"},
		{"backslash", "Test\\Movie", "Test-Movie"},
		{"colon", "Test: Movie", "Test - Movie"},
		{"question mark", "Test? Movie", "Test Movie"},
		{"asterisk", "Test* Movie", "Test Movie"},
		{"quotes", `Test "Movie"`, "Test 'Movie'"},
		{"angle brackets", "Test<Movie>", "Test(Movie)"},
		{"pipe", "Test|Movie", "Test-Movie"},
		{"multiple spaces", "Test    Movie", "Test Movie"},
		{"trailing spaces", "Test Movie  ", "Test Movie"},
		{"trailing dots", "Test Movie...", "Test Movie"},
		{"all special chars", `/:*?"<>|\`, "- -'()--"},
		{"unicode emoji", "Test Movie 🎬", "Test Movie 🎬"},
		{"mixed jp and special", `映画タイトル: "テスト" <2023>`, "映画タイトル - 'テスト' (2023)"},
		{"leading and trailing dots", "...Test Movie...", "Test Movie"},
		{"multiple colons", "Test: Movie: Title: 2023", "Test - Movie - Title - 2023"},
		{"reserved joined by pipe", `CON|PRN|AUX|NUL`, "CON-PRN-AUX-NUL"},
		{"tab and newline", "Test\tMovie\nTitle", "TestMovieTitle"},
		{"only spaces and dots", " . . . ", ""},
		{"long special chars", "This/Is\\A:Very*Long?Filename\"With<Many>Special|Characters", "This-Is-A -VeryLongFilename'With(Many)Special-Characters"},
		{"null byte", "Test\x00Movie", "TestMovie"},
		{"non-reserved prefix", "CONSOLE.jpg", "CONSOLE.jpg"},
		{"com10 allowed", "COM10", "COM10"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SanitizeFilename(tt.input))
		})
	}

	reserved := []string{"CON", "con", "PRN", "AUX", "NUL", "COM1", "com9", "LPT1", "lpt9", "CON.txt", "nul.jpg", "COM1.tar.gz", "AUX .nfo"}
	for _, name := range reserved {
		t.Run("reserved_"+name, func(t *testing.T) {
			assert.Equal(t, "_"+name, SanitizeFilename(name))
			assert.Equal(t, "_"+name, SanitizeFolderPath(name))
		})
	}
	assert.Equal(t, "", SanitizeFolderPath(""))
}

func TestTemplateEngine_GroupActress(t *testing.T) {
	e := NewEngine()
	tests := []struct {
		name      string
		actresses []string
		group     bool
		min       int
		groupName string
		unkName   string
		tmpl      string
		want      string
	}{
		{"multi default", []string{"Actress One", "Actress Two", "Actress Three"}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"multi custom", []string{"Actress One", "Actress Two", "Actress Three"}, true, 0, "Group", "", "<ID> - <ACTORS>", "IPX-535 - Group"},
		{"multi disabled", []string{"Actress One", "Actress Two", "Actress Three"}, false, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - Actress One, Actress Two, Actress Three"},
		{"single enabled", []string{"Single Actress"}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - Single Actress"},
		{"single disabled", []string{"Single Actress"}, false, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - Single Actress"},
		{"empty enabled", []string{}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - @Unknown"},
		{"empty custom unknown", []string{}, true, 0, "", "Unknown", "<ID> - <ACTORS>", "IPX-535 - Unknown"},
		{"empty custom label", []string{}, true, 0, "", "@Various", "<ID> - <ACTORS>", "IPX-535 - @Various"},
		{"single unknown enabled", []string{"Unknown"}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - @Unknown"},
		{"single unknown case-insensitive", []string{"unknown actress"}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - @Unknown"},
		{"single unknown disabled", []string{"Unknown"}, false, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - Unknown"},
		{"two enabled", []string{"Actress One", "Actress Two"}, true, 0, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"min=3 groups three", []string{"A1", "A2", "A3"}, true, 3, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"min=3 joins two", []string{"A1", "A2"}, true, 3, "", "", "<ID> - <ACTORS>", "IPX-535 - A1, A2"},
		{"min=4 groups four", []string{"A1", "A2", "A3", "A4"}, true, 4, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"min=4 joins three", []string{"A1", "A2", "A3"}, true, 4, "", "", "<ID> - <ACTORS>", "IPX-535 - A1, A2, A3"},
		{"min=1 groups single", []string{"Solo Actress"}, true, 1, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"min=1 lone unknown", []string{"Unknown"}, true, 1, "", "", "<ID> - <ACTORS>", "IPX-535 - @Unknown"},
		{"negative min default 2", []string{"A1", "A2"}, true, -5, "", "", "<ID> - <ACTORS>", "IPX-535 - @Group"},
		{"below threshold DELIM", []string{"A1", "A2"}, true, 4, "", "", "<ID> - <ACTORS:DELIM=|>", "IPX-535 - A1|A2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &Context{
				ID:                      "IPX-535",
				Actresses:               tt.actresses,
				GroupActress:            tt.group,
				GroupActressMin:         tt.min,
				GroupActressName:        tt.groupName,
				GroupUnknownActressName: tt.unkName,
				UnknownActressMode:      models.UnknownActressModeFallback,
			}
			assert.Equal(t, tt.want, mustExec(t, e, tt.tmpl, ctx))
		})
	}
}

func TestTemplateEngine_FirstNameOrder(t *testing.T) {
	e := NewEngine()
	pair := []ActressDetail{{FirstName: "Yui", LastName: "Hatano"}, {FirstName: "Ai", LastName: "Uehara"}}
	solo := pair[:1]
	tests := []struct {
		name    string
		details []ActressDetail
		first   bool
		tmpl    string
		want    string
	}{
		{"default last first", pair, false, "<ACTRESSES>", "Hatano Yui, Uehara Ai"},
		{"first last", pair, true, "<ACTRESSES>", "Yui Hatano, Ai Uehara"},
		{"first last custom delim", pair, true, "<ACTRESSES:DELIM= & >", "Yui Hatano & Ai Uehara"},
		{"first only", []ActressDetail{{FirstName: "Yui"}, {FirstName: "Ai"}}, false, "<ACTRESSES>", "Yui, Ai"},
		{"last only", []ActressDetail{{LastName: "Hatano"}, {LastName: "Uehara"}}, true, "<ACTRESSES>", "Hatano, Uehara"},
		{"jp fallback", []ActressDetail{{JapaneseName: "波多野結衣"}, {JapaneseName: "上原亜衣"}}, false, "<ACTRESSES>", "波多野結衣, 上原亜衣"},
		{"ACTRESSNAME first", solo, true, "<ACTRESSNAME>", "Yui Hatano"},
		{"ACTRESSNAME last", solo, false, "<ACTRESSNAME>", "Hatano Yui"},
		{"ACTRESS first", solo, true, "<ACTRESS>", "Yui Hatano"},
		{"ACTRESS last", solo, false, "<ACTRESS>", "Hatano Yui"},
		{"ACTORS first", pair, true, "<ACTORS>", "Yui Hatano, Ai Uehara"},
		{"with ID", pair, true, "<ID> - <ACTRESSES>", "IPX-535 - Yui Hatano, Ai Uehara"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &Context{
				ID:             "IPX-535",
				Actresses:      prebuiltActressNames(tt.details),
				ActressDetails: tt.details,
				FirstNameOrder: tt.first,
			}
			assert.Equal(t, tt.want, mustExec(t, e, tt.tmpl, ctx))
		})
	}
}

func TestTemplateEngine_ActorsModifiers(t *testing.T) {
	e := NewEngine()
	actresses := []ActressDetail{
		{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"},
		{FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣"},
	}
	tests := []struct {
		name   string
		single bool
		ja     bool
		delim  string
		tmpl   string
		want   string
	}{
		{"explicit JA", false, false, ", ", "<ACTORS:JA>", "波多野結衣, 上原亜衣"},
		{"explicit EN over JA cfg", false, true, ", ", "<ACTORS:EN>", "Hatano Yui, Uehara Ai"},
		{"JA|EN chain", false, false, ", ", "<ACTORS:JA|EN>", "波多野結衣, 上原亜衣"},
		{"default cfg JA true", false, true, ", ", "<ACTORS>", "波多野結衣, 上原亜衣"},
		{"default cfg JA false", false, false, ", ", "<ACTORS>", "Hatano Yui, Uehara Ai"},
		{"ACTRESS JA", true, false, ", ", "<ACTRESS:JA>", "波多野結衣"},
		{"ACTRESS cfg JA", true, true, ", ", "<ACTRESS>", "波多野結衣"},
		{"ACTORNAME JA", true, false, ", ", "<ACTORNAME:JA>", "波多野結衣"},
		{"DELIM pipe", false, false, ", ", "<ACTORS:DELIM=|>", "Hatano Yui|Uehara Ai"},
		{"DELIM spaced pipe", false, false, ", ", "<ACTORS:DELIM= | >", "Hatano Yui | Uehara Ai"},
		{"DELIM colon", false, false, ", ", "<ACTORS:DELIM=:>", "Hatano Yui:Uehara Ai"},
		{"DELIM ampersand", false, false, ", ", "<ACTORS:DELIM= & >", "Hatano Yui & Uehara Ai"},
		{"JA+DELIM pipe", false, false, ", ", "<ACTORS:JA,DELIM=|>", "波多野結衣|上原亜衣"},
		{"FIRST+DELIM pipe", false, false, ", ", "<ACTORS:FIRST,DELIM=|>", "Yui Hatano|Ai Uehara"},
		{"JA,FIRST+DELIM pipe", false, false, ", ", "<ACTORS:JA,FIRST,DELIM=|>", "波多野結衣|上原亜衣"},
		{"DELIM comma", false, false, ", ", "<ACTORS:DELIM=,>", "Hatano Yui,Uehara Ai"},
		{"lowercase delim", false, false, ", ", "<ACTORS:delim=|>", "Hatano Yui|Uehara Ai"},
		{"ctx default delim", false, false, " | ", "<ACTORS>", "Hatano Yui | Uehara Ai"},
		{"JA inherits ctx delim", false, false, " - ", "<ACTORS:JA>", "波多野結衣 - 上原亜衣"},
		{"hard break pipe", false, false, ", ", "<ACTORS:|>", "Hatano Yui, Uehara Ai"},
		{"hard break amp", false, false, ", ", "<ACTORS: & >", "Hatano Yui, Uehara Ai"},
		{"empty DELIM", false, false, ", ", "<ACTORS:DELIM=>", "Hatano YuiUehara Ai"},
		{"empty DELIM overrides ctx", false, false, " | ", "<ACTORS:DELIM=>", "Hatano YuiUehara Ai"},
		{"JA empty DELIM", false, false, ", ", "<ACTORS:JA,DELIM=>", "波多野結衣上原亜衣"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			details := actresses
			if tt.single {
				details = actresses[:1]
			}
			ctx := &Context{
				ID:                "IPX-535",
				Actresses:         prebuiltActressNames(details),
				ActressDetails:    details,
				ActressLanguageJa: tt.ja,
				ActressDelimiter:  tt.delim,
			}
			assert.Equal(t, tt.want, mustExec(t, e, tt.tmpl, ctx))
		})
	}
}

func TestEngine_ValidateTags(t *testing.T) {
	e := NewEngine()
	valid := []string{
		"<IF:TITLE>yes</IF>",
		"<IF:TITLE>yes</IF><IF:ID>also</IF>",
		"<IF:TITLE>yes<ELSE>no</IF>",
		"<IF:ID>ok</IF>",
		"<PART:9>",
		"<TITLE:50>",
		"<ACTORS:DELIM=/>",
		"A <3 B",
		"<ID>",
		"<PART:2>",
	}
	for _, tmpl := range valid {
		assert.NoError(t, e.ValidateTags(tmpl), tmpl)
	}

	invalid := []string{
		"<IF:TITLE><IF:ID>deep</IF></IF>",
		"Featured<ELSE>Other",
		"<ELSE>oops",
		"<IF:SERIES>a<ELSE>b<ELSE>c</IF>",
		"x <IF> y",
		"<IF>oops",
		"<IF:ID>a<ELSE >b</IF>",
		"<IF:ID>a</IF:x>",
		"<ENDIF>",
		"<PART:10>",
		"<PART:99999999>",
		"<TITLE:</IF>",
		"<IF:TITLE><ACTORS:DELIM=<ELSE>></IF>",
		"Featured: <TITLE2>",
		"<ID2>",
	}
	for _, tmpl := range invalid {
		assert.Error(t, e.ValidateTags(tmpl), tmpl)
	}

	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"", false}, {"2", true}, {"02", true}, {"+2", false}, {"-2", false}, {"2a", false},
	} {
		assert.Equal(t, tc.want, strictDigitModifier(tc.in), tc.in)
	}
}

func TestActressAliasContract(t *testing.T) {
	e := NewEngine()

	for _, tc := range []struct{ alias, populated string }{
		{"aCtOrS", "First, Second"},
		{"AcTrEsSeS", "First, Second"},
		{"aCtReSs", "First"},
		{"AcToRnAmE", "First"},
		{"aCtReSsNaMe", "First"},
	} {
		t.Run(tc.alias, func(t *testing.T) {
			for _, populated := range []bool{true, false} {
				ctx := &Context{}
				want, branch := "", "absent"
				if populated {
					ctx.Actresses = []string{"First", "Second"}
					want, branch = tc.populated, "present"
				}
				before := ctx.Clone()
				tmpl := "<" + tc.alias + ">|<iF:" + tc.alias + ">present<eLsE>absent</iF>"
				require.NoError(t, e.ValidateTags(tmpl))
				got := mustExec(t, e, tmpl, ctx)
				require.Equal(t, want+"|"+branch, got)
				bounded, err := e.ExecuteWithMaxBytes(tmpl, ctx, len(got))
				require.NoError(t, err)
				require.Equal(t, got, bounded)
				require.Equal(t, before, ctx)
			}
		})
	}

	ctx := &Context{
		ActressDetails: []ActressDetail{
			{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"},
			{FirstName: "Aoi", LastName: "Tsukasa", JapaneseName: "葵つかさ"},
		},
		Actresses:         []string{"Ignored raw name"},
		ActressLanguageJa: true,
		FirstNameOrder:    true,
		ActressDelimiter:  " / ",
	}
	before := ctx.Clone()
	for _, alias := range []string{"aCtOrS", "aCtReSsEs"} {
		for _, tc := range []struct{ modifier, want string }{
			{"", "波多野結衣 / 葵つかさ"},
			{"EN,FIRST,DELIM= & ", "Yui Hatano & Aoi Tsukasa"},
			{"EN,LAST,DELIM=;", "Hatano Yui;Tsukasa Aoi"},
			{"JA,LAST,DELIM=", "波多野結衣葵つかさ"},
			{"|", "波多野結衣 / 葵つかさ"},
		} {
			tmpl := "<" + alias + ">"
			if tc.modifier != "" {
				tmpl = "<" + alias + ":" + tc.modifier + ">"
			}
			require.NoError(t, e.ValidateTags(tmpl))
			require.Equal(t, tc.want, mustExec(t, e, tmpl, ctx))
			require.Equal(t, before, ctx)
		}
	}

	for _, tmpl := range []string{"<ACTRESS_TYPO>", "<IF:ACTRESS_TYPO>present<ELSE>absent</IF>"} {
		require.ErrorContains(t, e.ValidateTags(tmpl), "unknown tag: ACTRESS_TYPO")
	}
	require.Equal(t, "beforeafter|absent", mustExec(t, e, "before<ACTRESS_TYPO>after|<IF:ACTRESS_TYPO>present<ELSE>absent</IF>", &Context{Actresses: []string{"First"}}))
}

func TestNumericPaddingWidthCapped(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "IPX-123", Index: 5, PartNumber: 2, IsMultiPart: true}
	for _, tc := range []struct{ tmpl, want string }{
		{"<PART:999999999>", "000000002"},
		{"<DISC:999999999999999999999>", "000000002"},
		{"<INDEX:10>", "000000005"},
		{"<INDEX:0>", "5"},
		{"<INDEX:03>", "005"},
		{"<PART:+999999999>", "2"},
		{"<PART:999999999x>", "2"},
		{"<PART:2>", "02"},
	} {
		assert.Equal(t, tc.want, mustExec(t, e, tc.tmpl, ctx), tc.tmpl)
	}
	w, ok := parsePaddingWidth("")
	assert.False(t, ok)
	assert.Equal(t, 0, w)
}

func TestExecuteWithMaxBytesAndClamp(t *testing.T) {
	t.Run("frame and output errors", func(t *testing.T) {
		eSmall := newEngineWithOptions(engineOptions{MaxTemplateBytes: 5})
		_, err := eSmall.ExecuteWithMaxBytes("<ID> - <TITLE>", &Context{ID: "ABC", Title: "T"}, 100)
		assert.Error(t, err)

		eOut := newEngineWithOptions(engineOptions{MaxOutputBytes: 5})
		_, err = eOut.ExecuteWithMaxBytes("<ID>-<TITLE>", &Context{ID: "ABC", Title: "LongTitle"}, 10)
		assert.Error(t, err)
	})

	e := NewEngine()
	t.Run("budget and limit errors", func(t *testing.T) {
		_, err := e.ExecuteWithMaxBytes("<ID> - <TITLE> (<YEAR>)", &Context{ID: "ABC-123", Title: "T", ReleaseYear: 2024}, 5)
		require.Error(t, err)

		_, err = e.ExecuteWithMaxBytes("<ID>", &Context{ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890"}, 5)
		require.Error(t, err)

		_, err = e.ExecuteWithMaxBytes("<ID>", &Context{ID: "ABC", Title: "T"}, 0)
		assert.Error(t, err)
		_, err = e.ExecuteWithMaxBytes("<ID>", &Context{ID: "ABC", Title: "T"}, -1)
		assert.Error(t, err)
	})

	t.Run("truncation variants", func(t *testing.T) {
		got, err := e.ExecuteWithMaxBytes("<ID> - <TITLE:en>", &Context{
			ID: "ABC", Title: "Short",
			Translations: map[string]models.MovieTranslation{"en": {Title: "Very Long Translated Title That Exceeds The Budget"}},
		}, 20)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(got), 20)
		assert.Contains(t, got, "ABC -")

		got, err = e.ExecuteWithMaxBytes("<ID> - <TITLE> (<ORIGINALTITLE>)", &Context{
			ID: "ABC", Title: "LongTitle", OriginalTitle: "DifferentLongOriginalTitle",
		}, 30)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(got), 30)

		got, err = e.ExecuteWithMaxBytes("<ID> - <TITLE:en> (<ORIGINALTITLE:en>)", &Context{
			ID: "ABC", Title: "Short",
			Translations: map[string]models.MovieTranslation{"en": {Title: "Short", OriginalTitle: "Very Long Original Translated Title For Coverage"}},
		}, 30)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(got), 30)
	})

	t.Run("emoji conditional probe", func(t *testing.T) {
		ctx := &Context{ID: "AB", Title: "\U0001F600\U0001F600\U0001F600\U0001F600"}
		tmpl := "<IF:TITLE><TITLE><ELSE>12345</IF>"
		result := mustExec(t, e, tmpl, ctx)
		got, err := e.clampResult(tmpl, ctx, result, 4)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(got), 4)
	})
}

type cancelAtRenderCheckpoint struct {
	context.Context
	cancel context.CancelFunc
	checks int
	at     int
}

func (c *cancelAtRenderCheckpoint) Err() error {
	c.checks++
	if c.checks == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

func TestEngine_ContextAndCancellation(t *testing.T) {
	e := NewEngine()

	t.Run("SetExecCtx concurrent race free", func(t *testing.T) {
		ctx := NewContextFromMovie(&models.Movie{ID: "X"})
		ctx.SetExecCtx(context.Background())
		done := make(chan struct{}, 10)
		for range 10 {
			go func() { _, _ = e.Execute("<ID>", ctx); done <- struct{}{} }()
		}
		for range 10 {
			<-done
		}
	})

	t.Run("SetCachedMediaInfo skips lazy analysis", func(t *testing.T) {
		ctx := NewContextFromMovie(&models.Movie{ID: "X"})
		ctx.VideoFilePath = "/nonexistent/video.mp4"
		ctx.SetCachedMediaInfo(&mediainfo.VideoInfo{Width: 1920, Height: 1080})
		info := ctx.getMediaInfo()
		require.NotNil(t, info)
		assert.Equal(t, 1920, info.Width)
		assert.Nil(t, ctx.mediaInfoError)
	})

	t.Run("nil exec context", func(t *testing.T) {
		_, err := e.ExecuteWithContext(nil, "<ID>", &Context{ID: "test"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "execution context cannot be nil")
	})

	t.Run("cancelled conditionals", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := e.processConditionalsWithContext(ctx, "<IF:SERIES>x</IF>", &Context{Series: "S"})
		assert.Error(t, err)
	})

	for _, tc := range []struct {
		name string
		at   int
	}{
		{"before tag resolution", 2},
		{"after tag replacement", 3},
	} {
		t.Run("checkpoint_"+tc.name, func(t *testing.T) {
			underlying, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			execCtx := &cancelAtRenderCheckpoint{Context: underlying, cancel: cancel, at: tc.at}
			ctx := &Context{ID: "ABC-123"}
			before, err := json.Marshal(ctx)
			require.NoError(t, err)

			got, err := e.ExecuteWithContext(execCtx, "<ID>", ctx)
			require.Empty(t, got)
			require.EqualError(t, err, "template execution canceled: context canceled")
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, tc.at, execCtx.checks)
			after, err := json.Marshal(ctx)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Nil(t, ctx.execCtx)
		})
	}
}

func TestResolveTagAndModifiers(t *testing.T) {
	e := NewEngine()
	eEn := newEngineWithOptions(engineOptions{DefaultLanguage: "en"})
	rd := time.Date(2023, 6, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		eng  *Engine
		tag  string
		mod  string
		ctx  *Context
		want string
	}{
		{"non-translatable GENRES with mod", e, "GENRES", "en", &Context{Genres: []string{"A", "B"}}, "AenB"},
		{"DESCRIPTION rejected lang", eEn, "DESCRIPTION", "eng", &Context{Description: "Base Desc"}, "Base Desc"},
		{"LABEL rejected lang", eEn, "LABEL", "eng", &Context{Label: "Base Label"}, "Base Label"},
		{"YEAR no date", e, "YEAR", "", &Context{}, ""},
		{"ACTRESS name", e, "ACTRESS", "", &Context{ActressName: "Jane Doe"}, "Jane Doe"},
		{"MULTIPART true", e, "MULTIPART", "", &Context{IsMultiPart: true}, "true"},
		{"MULTIPART false", e, "MULTIPART", "", &Context{IsMultiPart: false}, ""},
		{"CONTENTID UPPER", e, "CONTENTID", "UPPER", &Context{ContentID: "ipx00535"}, "IPX00535"},
		{"RELEASEDATE formatted", e, "RELEASEDATE", "YYYY/MM/DD", &Context{ReleaseDate: &rd}, "2023/06/15"},
		{"RELEASEDATE nil", e, "RELEASEDATE", "", &Context{}, ""},
		{"FIRSTNAME", e, "FIRSTNAME", "", &Context{FirstName: "Yui"}, "Yui"},
		{"LASTNAME", e, "LASTNAME", "", &Context{LastName: "Hatano"}, "Hatano"},
		{"PART zero", e, "PART", "", &Context{PartNumber: 0}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.eng.resolveTag(tt.tag, tt.mod, tt.ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	assert.Equal(t, "hello", e.applyCaseModifier("HELLO", "lowercase"))
	assert.Equal(t, "Hello", e.applyCaseModifier("Hello", "rot13"))

	for _, tc := range []struct {
		year int
		want string
	}{
		{10000, "10000-01-02"},
		{-1, "-0001-01-02"},
	} {
		date := time.Date(tc.year, time.January, 2, 0, 0, 0, 0, time.UTC)
		ctx := &Context{ReleaseDate: &date}
		assert.Equal(t, tc.want, mustExec(t, e, "<RELEASEDATE:YYYY>", ctx))
		assert.Equal(t, date, *ctx.ReleaseDate)
	}

	for _, tc := range []struct{ mod, jp, want string }{
		{"JA, ,FIRST", "日本名", "日本名"},
		{"JA, ,FIRST", "", "Given Family"},
		{"EN,JA", "日本名", "日本名"},
	} {
		ctx := &Context{ActressDetails: []ActressDetail{{FirstName: "Given", LastName: "Family", JapaneseName: tc.jp}}}
		before := ctx.Clone()
		assert.Equal(t, tc.want, mustExec(t, e, "<ACTRESS:"+tc.mod+">", ctx))
		assert.Equal(t, before.ActressDetails, ctx.ActressDetails)
		assert.False(t, ctx.FirstNameOrder)
	}

	for _, tc := range []struct {
		mode models.UnknownActressMode
		want string
	}{
		{models.UnknownActressModeFallback, "uncredited"},
		{models.UnknownActressModeSkip, ""},
	} {
		ctx := &Context{Actresses: []string{""}, GroupActress: true, UnknownActressMode: tc.mode, GroupUnknownActressName: "uncredited"}
		assert.Equal(t, tc.want, mustExec(t, e, "<ACTORS>", ctx))
	}
}

func TestResolveTagPreservesResolverFailureAndExecuteFallsBack(t *testing.T) {
	e := NewEngine()
	original := e.tagRegistry["TITLE"]
	defer func() { e.tagRegistry["TITLE"] = original }()
	failure := errors.New("owned resolver failure")
	calls := 0
	e.tagRegistry["TITLE"] = func(*Context) (string, error) {
		calls++
		return "must not leak", failure
	}
	ctx := &Context{
		Title:        "Original title",
		Translations: map[string]models.MovieTranslation{"en": {Language: "en", Title: "Translated title"}},
	}

	val, err := e.resolveTag("TITLE", "en", ctx)
	require.Empty(t, val)
	require.Same(t, failure, err)
	require.Equal(t, 1, calls)

	calls = 0
	require.Equal(t, "beforebetweenafter", mustExec(t, e, "before<TITLE:en>between<TITLE:en>after", ctx))
	require.Equal(t, 1, calls)

	e.tagRegistry["TITLE"] = original
	require.Equal(t, "Translated title", mustExec(t, e, "<TITLE:en>", ctx))
}

func TestTruncateTitleAndPathLength(t *testing.T) {
	e := NewEngine()
	assert.Equal(t, "日本語", e.TruncateTitle("日本語タイトル", 3))
	assert.Equal(t, "Hello World", e.TruncateTitle("Hello World", 0))

	cjk := e.TruncateTitle("日本語のタイトルテスト", 8)
	assert.Contains(t, cjk, "...")
	assert.LessOrEqual(t, len([]rune(cjk)), 8)

	assert.Contains(t, e.TruncateTitle("Nospaceatallhere", 10), "...")

	wb := e.TruncateTitle("Hello World From Test", 12)
	assert.Contains(t, wb, "...")
	assert.Contains(t, wb, "Hello")

	require.NoError(t, e.ValidatePathLength("/short/path", 100))
	require.Error(t, e.ValidatePathLength("/very/long/path", 5))
	require.NoError(t, e.ValidatePathLength("/any/path", 0))
}

func TestTranslationResolverHelpers(t *testing.T) {
	e := NewEngine()
	tr := e.translationResolver

	for _, tc := range []struct {
		tag  string
		ctx  *Context
		want string
	}{
		{"TITLE", &Context{Title: "Base Title"}, "Base Title"},
		{"ORIGINALTITLE", &Context{OriginalTitle: "Base OriginalTitle"}, "Base OriginalTitle"},
		{"DIRECTOR", &Context{Director: "Base Director"}, "Base Director"},
		{"MAKER", &Context{Maker: "Base Maker"}, "Base Maker"},
		{"STUDIO", &Context{Maker: "Base Studio"}, "Base Studio"},
		{"LABEL", &Context{Label: "Base Label"}, "Base Label"},
		{"SERIES", &Context{Series: "Base Series"}, "Base Series"},
		{"DESCRIPTION", &Context{Description: "Base Description"}, "Base Description"},
		{"TITLE", &Context{}, ""},
		{"DIRECTOR", &Context{}, ""},
		{"UNKNOWN", &Context{Title: "Title"}, ""},
		{"ID", &Context{ID: "ABC-123"}, ""},
	} {
		assert.Equal(t, tc.want, tr.resolveBaseTag(tc.tag, tc.ctx), tc.tag)
	}

	assert.False(t, tr.isNumericModifier(""))
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"a1-US", false}, {"ja|en", true}, {"", false}, {"en-US", true}, {"1-US", false}, {"x-US", false}, {"abcd-US", false},
	} {
		assert.Equal(t, tc.want, tr.looksLikeLanguageSpec(tc.in), tc.in)
	}

	candidates := tr.languageCandidates("ja|invalidcode|en", &Context{})
	assert.Equal(t, "ja", candidates[0])
	assert.Contains(t, candidates, "en")

	tCtx := &Context{
		Translations: map[string]models.MovieTranslation{
			"ja": {Language: "ja", Title: "JT", OriginalTitle: "JOT", Director: "JD", Maker: "JM", Label: "JL", Series: "JS", Description: "JDesc"},
		},
	}
	for tag, want := range map[string]string{
		"TITLE": "JT", "ORIGINALTITLE": "JOT", "DIRECTOR": "JD", "MAKER": "JM",
		"STUDIO": "JM", "LABEL": "JL", "SERIES": "JS", "SET": "JS", "DESCRIPTION": "JDesc", "UNKNOWN": "",
	} {
		assert.Equal(t, want, tr.translationFieldValue(tag, "ja", tCtx), tag)
	}

	assert.Equal(t, []string{"en", "ja"}, normalizeLanguageList([]string{"en", "EN", "ja"}))
	assert.Equal(t, []string{"en", "ja"}, normalizeLanguageList([]string{"en", "invalidcode", "ja"}))
	assert.Equal(t, "基本作品題名", mustExec(t, e, "<TITLE:fr>", &Context{Title: "基本作品題名"}))
}

func TestTitleModifierParsingAndRenderingContract(t *testing.T) {
	e := newEngineWithOptions(engineOptions{DefaultLanguage: "en"})
	ctx := &Context{
		Title: "基本作品題名",
		Translations: map[string]models.MovieTranslation{
			"en": {Language: "en", Title: "English title"},
			"ja": {Language: "ja", Title: "日本語作品名"},
		},
	}
	resolver := newTranslationResolver(engineOptions{})
	for _, tc := range []struct {
		mod, want, lang, trunc string
		numeric, rejected      bool
	}{
		{"3", "Eng", "", "3", true, false},
		{"+3", "Eng", "", "+3", true, false},
		{"03", "Eng", "", "03", true, false},
		{"0", "English title", "", "0", false, false},
		{"-3", "English title", "", "-3", false, false},
		{"999999999999999999999999999999", "English title", "", "999999999999999999999999999999", false, false},
		{" 3 ", "Eng", "", " 3 ", false, false},
		{"３", "English title", "", "３", false, false},
		{"ja", "日本語作品名", "ja", "", false, false},
		{"fr|ja", "日本語作品名", "fr|ja", "", false, false},
		{"fr", "English title", "fr", "", false, false},
		{"ja|3", "基本作品題名", "", "", false, true},
	} {
		t.Run(tc.mod, func(t *testing.T) {
			require.Equal(t, tc.numeric, resolver.isNumericModifier(tc.mod))
			parsed := resolver.parseModifier("TITLE", tc.mod)
			require.Equal(t, tc.lang != "", parsed.isLanguage)
			require.Equal(t, tc.lang, parsed.languageSpec)
			require.Equal(t, tc.trunc, parsed.truncationModifier)
			require.Equal(t, tc.rejected, parsed.rejectedLanguage)
			require.Equal(t, tc.want, mustExec(t, e, "<TITLE:"+tc.mod+">", ctx))
		})
	}
}

func TestContextAndRenderOptionsContract(t *testing.T) {
	t.Run("verified unnamed credit uses unknown fallback", func(t *testing.T) {
		movie := &models.Movie{Credits: []models.MovieCredit{
			{Actress: &models.Actress{Verified: true}},
			{Actress: &models.Actress{Verified: true, FirstName: "Yui", LastName: "Hatano"}},
		}}
		ctx := NewContextFromMovieWithOptions(movie, ContextOptions{RenderCredits: true})
		require.Equal(t, []string{"Unknown", "Hatano Yui"}, ctx.Actresses)
		require.Len(t, ctx.ActressDetails, 2)
		require.Equal(t, "Yui", ctx.ActressDetails[1].FirstName)
	})

	t.Run("RenderOptions.NewContext preserves construction policy", func(t *testing.T) {
		identity := models.Actress{FirstName: "Given", LastName: "Family", JapaneseName: "日本名", Verified: true}
		movie := &models.Movie{
			ID: "MOV-001", Title: "Title", Actresses: []models.Actress{identity},
			Credits: []models.MovieCredit{{Actress: &identity, CreditedName: "Reported Name"}},
		}
		for _, tc := range []struct {
			name string
			opts ContextOptions
			want string
		}{
			{"zero options", ContextOptions{}, "Family Given"},
			{"first name", ContextOptions{FirstNameOrder: true}, "Given Family"},
			{"canonical credit", ContextOptions{RenderCredits: true}, "Family Given"},
			{"selected credit", ContextOptions{RenderCredits: true, UseCreditedName: true}, "Reported Name"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				opts := RenderOptions{
					ContextOptions:          tc.opts,
					GroupActress:            true,
					GroupActressMin:         3,
					GroupActressName:        "Ensemble",
					GroupUnknownActressName: "Nobody",
					UnknownActressMode:      models.UnknownActressModeFallback,
					ActressLanguageJa:       true,
					ActressDelimiter:        " + ",
				}
				got := opts.NewContext(movie)
				require.Equal(t, []string{tc.want}, got.Actresses)
				want := NewContextFromMovieWithOptions(movie, tc.opts)
				want.GroupActress = true
				want.GroupActressMin = 3
				want.GroupActressName = "Ensemble"
				want.GroupUnknownActressName = "Nobody"
				want.UnknownActressMode = models.UnknownActressModeFallback
				want.ActressLanguageJa = true
				want.ActressDelimiter = " + "
				require.Equal(t, want, got)
			})
		}
		require.Equal(t, NewContextFromMovie(movie), (RenderOptions{}).NewContext(movie))
	})
}

func BenchmarkTemplateRender(b *testing.B) {
	e := NewEngine()
	rd := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	ctx := &Context{
		ID: "IPX-535", ContentID: "ipx00535", Title: "Test Movie Title", ReleaseDate: &rd,
		Runtime: 120, Director: "Test Director", Maker: "Test Studio", Label: "Test Label",
		Series: "Test Series", Actresses: []string{"Sakura Momo", "Test Actress"}, Genres: []string{"Genre1", "Genre2"},
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := e.Execute("<ID> [<STUDIO>] - <TITLE> (<YEAR>)", ctx); err != nil {
				b.Fatalf("Execute failed: %v", err)
			}
		}
	})
}

func TestSanitizeFolderPathTranslationsMediaAndSecurity(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`Test\Folder\Path`, "Test_Folder_Path"}, {"Test/Folder/Path", "Test_Folder_Path"},
		{`Test\Folder/SubFolder\Final`, "Test_Folder_SubFolder_Final"}, {"Test//Folder///Path", "Test__Folder___Path"},
		{"Test: Folder", "Test - Folder"}, {"Test* Folder", "Test Folder"}, {"Test? Folder", "Test Folder"},
		{`Test "Folder"`, "Test 'Folder'"}, {"Test<Folder>", "Test(Folder)"}, {"Test|Folder", "Test-Folder"},
		{`2020\Test Studio\IPX-535: "Test Movie" <HD>`, `2020_Test Studio_IPX-535 - 'Test Movie' (HD)`},
		{`C:\Users\Test\Videos\Movie.mp4`, `C -_Users_Test_Videos_Movie.mp4`},
		{"/home/test/videos/movie.mp4", "_home_test_videos_movie.mp4"}, {`\\server\share\folder`, "__server_share_folder"},
		{`Test\Folder/SubFolder\`, "Test_Folder_SubFolder_"}, {"/", "_"}, {"\\", "_"}, {"", ""},
		{`\:*?"<>|`, `_ -'()-`}, {"テスト/フォルダ/パス", "テスト_フォルダ_パス"},
		{`Test\テスト: "Movie" 映画`, `Test_テスト - 'Movie' 映画`}, {"Truncated Title...", "Truncated Title~"},
		{"Movie Title.", "Movie Title~"}, {"Movie Title .", "Movie Title~"}, {" . Movie Title . ", " . Movie Title"},
		{"IPX-123 - Long Title... (2020)", "IPX-123 - Long Title... (2020)"},
		{"Test/Folder?param=value&other=test", "Test_Folderparam=value&other=test"}, {"Test\x00/Folder", "Test_Folder"},
	} {
		assert.Equal(t, tt.want, SanitizeFolderPath(tt.in), tt.in)
	}

	for _, tt := range []struct {
		input []models.MovieTranslation
		want  map[string]string
	}{
		{nil, map[string]string{}},
		{[]models.MovieTranslation{{Language: "en", Title: "English Title"}}, map[string]string{"en": "English Title"}},
		{[]models.MovieTranslation{{Language: "en", Title: "EN"}, {Language: "ja", Title: "JA"}, {Language: "zh", Title: "ZH"}}, map[string]string{"en": "EN", "ja": "JA", "zh": "ZH"}},
		{[]models.MovieTranslation{{Language: "en", Title: "First"}, {Language: "en", Title: "Second"}}, map[string]string{"en": "First"}},
		{[]models.MovieTranslation{{Language: "en", Title: "OK"}, {Language: "eng", Title: "3"}, {Language: "", Title: "e"}, {Language: "x", Title: "1"}, {Language: "123", Title: "n"}}, map[string]string{"en": "OK"}},
		{[]models.MovieTranslation{{Language: "en-US", Title: "US"}, {Language: "ja_JP", Title: "JP"}, {Language: "zh-Hant", Title: "TW"}}, map[string]string{"en": "US", "ja": "JP", "zh": "TW"}},
		{[]models.MovieTranslation{{Language: "EN", Title: "Up"}, {Language: "Ja", Title: "Mix"}}, map[string]string{"en": "Up", "ja": "Mix"}},
	} {
		got := buildTranslationMap(tt.input)
		assert.Len(t, got, len(tt.want))
		for k, v := range tt.want {
			assert.Equal(t, v, got[k].Title)
		}
	}

	cached := &mediainfo.VideoInfo{Height: 1080, Width: 1920}
	mctx := &Context{ID: "TEST-001", cachedMediaInfo: cached}
	info1 := mctx.getMediaInfo()
	require.True(t, info1 != nil && info1.Height == 1080 && info1 == mctx.getMediaInfo())
	assert.Nil(t, (&Context{ID: "TEST-001"}).getMediaInfo())
	assert.Nil(t, (&Context{ID: "TEST-001", VideoFilePath: "/nonexistent/path/to/video.mp4"}).getMediaInfo())

	rd := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	movie := &models.Movie{
		ID: "TEST-123", ContentID: "test00123", Title: "Test Title", OriginalTitle: "Original Title",
		ReleaseDate: &rd, Runtime: 150, Director: "Director Name", Maker: "Studio Name",
		Label: "Label Name", Series: "Series Name", Description: "Long description", RatingScore: 3.8,
		Poster: models.PosterState{CoverURL: "https://example.com/cover.jpg"}, TrailerURL: "https://example.com/trailer.mp4",
		OriginalFileName: "test_file.mp4", Actresses: []models.Actress{{FirstName: "First", LastName: "Last"}}, Genres: []models.Genre{{Name: "Genre1"}},
	}
	c := NewContextFromMovie(movie)
	assert.Equal(t, []any{movie.ID, movie.ContentID, movie.Title, movie.OriginalTitle, movie.ReleaseDate, movie.Runtime, movie.Director, movie.Maker, movie.Label, movie.Series, movie.Description, movie.RatingScore, movie.Poster.CoverURL, movie.TrailerURL, movie.OriginalFileName, []string{"Last First"}, "First", "Last", []string{"Genre1"}},
		[]any{c.ID, c.ContentID, c.Title, c.OriginalTitle, c.ReleaseDate, c.Runtime, c.Director, c.Maker, c.Label, c.Series, c.Description, c.Rating, c.CoverURL, c.TrailerURL, c.OriginalFilename, c.Actresses, c.FirstName, c.LastName, c.Genres})

	e, now := NewEngine(), time.Now()
	for _, tt := range []struct {
		tmpl, wantErr string
		ctx           *Context
		maxLen        int
	}{
		{"<TITLE>", "", &Context{Title: "Test Movie"}, 100},
		{"<TITLE>", "context cannot be nil", nil, 0},
		{"<UNKNOWN_TAG>", "", &Context{Title: "test"}, 0},
		{strings.Repeat("<TITLE>", 200), "", &Context{Title: "Test"}, 10000},
		{strings.Repeat("<IF:TITLE>", 5) + "deep" + strings.Repeat("</IF>", 5), "", &Context{Title: "Test", ReleaseDate: &now}, 100},
	} {
		got, err := e.Execute(tt.tmpl, tt.ctx)
		if tt.wantErr != "" {
			require.ErrorContains(t, err, tt.wantErr)
		} else {
			require.NoError(t, err)
			assert.LessOrEqual(t, len(got), tt.maxLen)
		}
	}
	for _, tt := range []struct {
		eng           *Engine
		tmpl, wantErr string
	}{
		{newEngineWithOptions(engineOptions{MaxTemplateBytes: 10}), strings.Repeat("A", 11), "template size"},
		{newEngineWithOptions(engineOptions{MaxConditionalDepth: 2}), strings.Repeat("<IF:TITLE>", 3) + "x" + strings.Repeat("</IF>", 3), "conditional depth"},
		{e, "</IF><TITLE>", "unexpected closing"},
		{e, "<IF:TITLE><TITLE>", "unclosed"},
	} {
		require.ErrorContains(t, tt.eng.Validate(tt.tmpl), tt.wantErr)
	}
	execCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.ExecuteWithContext(execCtx, "<TITLE>", &Context{Title: "Test"})
	require.ErrorContains(t, err, "template execution canceled")
	_, err = newEngineWithOptions(engineOptions{MaxOutputBytes: 8}).Execute("<TITLE>", &Context{Title: "This output is too long"})
	require.ErrorContains(t, err, "rendered template size")
	for _, raw := range []string{"../../../etc/passwd", "file:name*with?chars"} {
		got := mustExec(t, e, "<TITLE>", &Context{Title: raw})
		s := SanitizeFilename(got)
		assert.True(t, got == raw && !strings.Contains(s, "../") && !strings.ContainsAny(s, ":*?"))
	}
}
