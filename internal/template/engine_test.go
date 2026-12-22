package template

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplateEngine_RatingTag(t *testing.T) {
	engine := NewEngine()

	t.Run("RATING with decimal value", func(t *testing.T) {
		ctx := &Context{ID: "ABC-123", Rating: 4.5}
		got, err := engine.Execute("<ID> <RATING>", ctx)
		require.NoError(t, err)
		assert.Equal(t, "ABC-123 4.5", got)
	})

	t.Run("RATING with whole number", func(t *testing.T) {
		ctx := &Context{ID: "ABC-123", Rating: 7.0}
		got, err := engine.Execute("<RATING>", ctx)
		require.NoError(t, err)
		assert.Equal(t, "7.0", got)
	})

	t.Run("RATING with zero returns empty", func(t *testing.T) {
		ctx := &Context{ID: "ABC-123", Rating: 0}
		got, err := engine.Execute("<ID> <RATING>", ctx)
		require.NoError(t, err)
		assert.Equal(t, "ABC-123 ", got)
	})
}

func TestTemplateEngine_SETSynonym(t *testing.T) {
	engine := NewEngine()

	t.Run("SET resolves to Series", func(t *testing.T) {
		ctx := &Context{ID: "ABC-123", Series: "Test Series"}
		got, err := engine.Execute("<ID> [<SET>]", ctx)
		require.NoError(t, err)
		assert.Equal(t, "ABC-123 [Test Series]", got)
	})

	t.Run("SET matches SERIES output", func(t *testing.T) {
		ctx := &Context{ID: "ABC-123", Series: "Same Value"}
		gotSet, err := engine.Execute("<SET>", ctx)
		require.NoError(t, err)
		gotSeries, err := engine.Execute("<SERIES>", ctx)
		require.NoError(t, err)
		assert.Equal(t, gotSeries, gotSet)
	})

	t.Run("SET with language modifier", func(t *testing.T) {
		ctx := &Context{
			Series: "Japanese Series",
			Translations: map[string]models.MovieTranslation{
				"en": {Language: "en", Series: "English Series"},
			},
		}
		got, err := engine.Execute("<SET:en>", ctx)
		require.NoError(t, err)
		assert.Equal(t, "English Series", got)
	})
}

func TestSanitizeFilename(t *testing.T) {

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "Forward slash",
			input: "Test/Movie",
			want:  "Test-Movie",
		},
		{
			name:  "Backslash",
			input: "Test\\Movie",
			want:  "Test-Movie",
		},
		{
			name:  "Colon",
			input: "Test: Movie",
			want:  "Test - Movie",
		},
		{
			name:  "Question mark",
			input: "Test? Movie",
			want:  "Test Movie",
		},
		{
			name:  "Asterisk",
			input: "Test* Movie",
			want:  "Test Movie",
		},
		{
			name:  "Quotes",
			input: `Test "Movie"`,
			want:  "Test 'Movie'",
		},
		{
			name:  "Angle brackets",
			input: "Test<Movie>",
			want:  "Test(Movie)",
		},
		{
			name:  "Pipe",
			input: "Test|Movie",
			want:  "Test-Movie",
		},
		{
			name:  "Multiple spaces",
			input: "Test    Movie",
			want:  "Test Movie",
		},
		{
			name:  "Trailing spaces",
			input: "Test Movie  ",
			want:  "Test Movie",
		},
		{
			name:  "Trailing dots",
			input: "Test Movie...",
			want:  "Test Movie",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeFilename(tt.input)
			if got != tt.want {
				t.Errorf("SanitizeFilename() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTemplateEngine_GroupActress(t *testing.T) {
	engine := NewEngine()

	tests := []struct {
		name                    string
		actresses               []string
		groupActress            bool
		groupActressMin         int
		groupActressName        string
		groupUnknownActressName string
		unknownActressMode      models.UnknownActressMode
		template                string
		want                    string
	}{
		{
			name:             "Multiple actresses with GroupActress enabled (default name)",
			actresses:        []string{"Actress One", "Actress Two", "Actress Three"},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - @Group",
		},
		{
			name:             "Multiple actresses with GroupActress enabled (custom name)",
			actresses:        []string{"Actress One", "Actress Two", "Actress Three"},
			groupActress:     true,
			groupActressName: "Group",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - Group",
		},
		{
			name:             "Multiple actresses with GroupActress disabled",
			actresses:        []string{"Actress One", "Actress Two", "Actress Three"},
			groupActress:     false,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - Actress One, Actress Two, Actress Three",
		},
		{
			name:             "Single actress with GroupActress enabled (should not group)",
			actresses:        []string{"Single Actress"},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - Single Actress",
		},
		{
			name:             "Single actress with GroupActress disabled",
			actresses:        []string{"Single Actress"},
			groupActress:     false,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - Single Actress",
		},
		{
			name:             "No actresses with GroupActress enabled",
			actresses:        []string{},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - @Unknown",
		},
		{
			name:                    "No actresses with GroupActress enabled (custom unknown name)",
			actresses:               []string{},
			groupActress:            true,
			groupActressName:        "",
			groupUnknownActressName: "Unknown",
			template:                "<ID> - <ACTORS>",
			want:                    "IPX-535 - Unknown",
		},
		{
			name:                    "No actresses with GroupActress enabled (custom label)",
			actresses:               []string{},
			groupActress:            true,
			groupActressName:        "",
			groupUnknownActressName: "@Various",
			template:                "<ID> - <ACTORS>",
			want:                    "IPX-535 - @Various",
		},
		{
			name:             "Single unknown actress with GroupActress enabled",
			actresses:        []string{"Unknown"},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - @Unknown",
		},
		{
			name:             "Single unknown actress with GroupActress enabled (memory check, case-insensitive)",
			actresses:        []string{"unknown actress"},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - @Unknown",
		},
		{
			name:             "Single unknown actress with GroupActress disabled returns raw name",
			actresses:        []string{"Unknown"},
			groupActress:     false,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - Unknown",
		},
		{
			name:             "Two actresses with GroupActress enabled",
			actresses:        []string{"Actress One", "Actress Two"},
			groupActress:     true,
			groupActressName: "",
			template:         "<ID> - <ACTORS>",
			want:             "IPX-535 - @Group",
		},
		{
			name:            "GroupActressMin=3 groups three actresses",
			actresses:       []string{"Actress One", "Actress Two", "Actress Three"},
			groupActress:    true,
			groupActressMin: 3,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Group",
		},
		{
			name:            "GroupActressMin=3 joins two actresses (below threshold)",
			actresses:       []string{"Actress One", "Actress Two"},
			groupActress:    true,
			groupActressMin: 3,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - Actress One, Actress Two",
		},
		{
			name:            "GroupActressMin=4 mirrors PowerShell >3 rule (4 actresses group)",
			actresses:       []string{"A1", "A2", "A3", "A4"},
			groupActress:    true,
			groupActressMin: 4,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Group",
		},
		{
			name:            "GroupActressMin=4 leaves three actresses joined (below threshold)",
			actresses:       []string{"A1", "A2", "A3"},
			groupActress:    true,
			groupActressMin: 4,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - A1, A2, A3",
		},
		{
			name:            "GroupActressMin=0 treated as default 2 (two actresses still group)",
			actresses:       []string{"Actress One", "Actress Two"},
			groupActress:    true,
			groupActressMin: 0,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Group",
		},
		{
			name:            "GroupActressMin=0 single actress not grouped (default behaviour)",
			actresses:       []string{"Single Actress"},
			groupActress:    true,
			groupActressMin: 0,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - Single Actress",
		},
		{
			name:            "GroupActressMin=1 groups a single valid actress",
			actresses:       []string{"Solo Actress"},
			groupActress:    true,
			groupActressMin: 1,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Group",
		},
		{
			name:            "GroupActressMin=1 lone unknown actress still resolves to @Unknown",
			actresses:       []string{"Unknown"},
			groupActress:    true,
			groupActressMin: 1,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Unknown",
		},
		{
			name:            "Negative GroupActressMin treated as default 2",
			actresses:       []string{"A1", "A2"},
			groupActress:    true,
			groupActressMin: -5,
			template:        "<ID> - <ACTORS>",
			want:            "IPX-535 - @Group",
		},
		{
			name:            "Below threshold with DELIM modifier joins correctly",
			actresses:       []string{"A1", "A2"},
			groupActress:    true,
			groupActressMin: 4,
			template:        "<ID> - <ACTORS:DELIM=|>",
			want:            "IPX-535 - A1|A2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Default to fallback so the @Unknown substitution cases
			// (which predate the skip/fallback distinction) still pass;
			// cases with real actresses never hit the @Unknown path.
			mode := tt.unknownActressMode
			if mode == "" {
				mode = models.UnknownActressModeFallback
			}
			ctx := &Context{
				ID:                      "IPX-535",
				Actresses:               tt.actresses,
				GroupActress:            tt.groupActress,
				GroupActressMin:         tt.groupActressMin,
				GroupActressName:        tt.groupActressName,
				GroupUnknownActressName: tt.groupUnknownActressName,
				UnknownActressMode:      mode,
			}

			got, err := engine.Execute(tt.template, ctx)
			if err != nil {
				t.Errorf("Execute() error = %v", err)
				return
			}
			if got != tt.want {
				t.Errorf("Execute() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTemplateEngine_FirstNameOrder(t *testing.T) {
	engine := NewEngine()

	tests := []struct {
		name           string
		actressDetails []ActressDetail
		firstNameOrder bool
		template       string
		want           string
	}{
		{
			name: "LastName FirstName order (default) with multiple actresses",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
				{FirstName: "Ai", LastName: "Uehara"},
			},
			firstNameOrder: false,
			template:       "<ACTRESSES>",
			want:           "Hatano Yui, Uehara Ai",
		},
		{
			name: "FirstName LastName order with multiple actresses",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
				{FirstName: "Ai", LastName: "Uehara"},
			},
			firstNameOrder: true,
			template:       "<ACTRESSES>",
			want:           "Yui Hatano, Ai Uehara",
		},
		{
			name: "FirstName LastName order with custom delimiter",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
				{FirstName: "Ai", LastName: "Uehara"},
			},
			firstNameOrder: true,
			template:       "<ACTRESSES:DELIM= & >",
			want:           "Yui Hatano & Ai Uehara",
		},
		{
			name: "FirstName only without LastName",
			actressDetails: []ActressDetail{
				{FirstName: "Yui"},
				{FirstName: "Ai"},
			},
			firstNameOrder: false,
			template:       "<ACTRESSES>",
			want:           "Yui, Ai",
		},
		{
			name: "LastName only without FirstName",
			actressDetails: []ActressDetail{
				{LastName: "Hatano"},
				{LastName: "Uehara"},
			},
			firstNameOrder: true,
			template:       "<ACTRESSES>",
			want:           "Hatano, Uehara",
		},
		{
			name: "JapaneseName fallback when no First/LastName",
			actressDetails: []ActressDetail{
				{JapaneseName: "波多野結衣"},
				{JapaneseName: "上原亜衣"},
			},
			firstNameOrder: false,
			template:       "<ACTRESSES>",
			want:           "波多野結衣, 上原亜衣",
		},
		{
			name: "ACTRESSNAME respects FirstNameOrder",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
			},
			firstNameOrder: true,
			template:       "<ACTRESSNAME>",
			want:           "Yui Hatano",
		},
		{
			name: "ACTRESSNAME default LastName FirstName order",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
			},
			firstNameOrder: false,
			template:       "<ACTRESSNAME>",
			want:           "Hatano Yui",
		},
		{
			name: "ACTRESS tag with FirstNameOrder",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
			},
			firstNameOrder: true,
			template:       "<ACTRESS>",
			want:           "Yui Hatano",
		},
		{
			name: "ACTRESS tag default LastName FirstName order",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
			},
			firstNameOrder: false,
			template:       "<ACTRESS>",
			want:           "Hatano Yui",
		},
		{
			name: "ACTORS tag with FirstNameOrder",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
				{FirstName: "Ai", LastName: "Uehara"},
			},
			firstNameOrder: true,
			template:       "<ACTORS>",
			want:           "Yui Hatano, Ai Uehara",
		},
		{
			name: "GroupActress still works with FirstNameOrder enabled",
			actressDetails: []ActressDetail{
				{FirstName: "Yui", LastName: "Hatano"},
				{FirstName: "Ai", LastName: "Uehara"},
			},
			firstNameOrder: true,
			template:       "<ID> - <ACTRESSES>",
			want:           "IPX-535 - Yui Hatano, Ai Uehara",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actresses := make([]string, len(tt.actressDetails))
			for i, d := range tt.actressDetails {
				if d.LastName != "" {
					actresses[i] = d.LastName + " " + d.FirstName
				} else {
					actresses[i] = d.FirstName
				}
			}

			ctx := &Context{
				ID:             "IPX-535",
				Actresses:      actresses,
				ActressDetails: tt.actressDetails,
				FirstNameOrder: tt.firstNameOrder,
			}

			got, err := engine.Execute(tt.template, ctx)
			if err != nil {
				t.Errorf("Execute() error = %v", err)
				return
			}
			if got != tt.want {
				t.Errorf("Execute() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestTemplateEngine_ActorsLanguageModifier covers the tag-level language
// modifier (<ACTORS:JA>, <ACTORS:EN>) and the config-level ActressLanguageJa
// default for both <ACTORS> and <ACTRESS> tags. Regression test for issue #32.
func TestTemplateEngine_ActorsLanguageModifier(t *testing.T) {
	engine := NewEngine()

	actresses := []ActressDetail{
		{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"},
		{FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣"},
	}
	prebuilt := func(details []ActressDetail) []string {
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

	tests := []struct {
		name              string
		sliceSingle       bool // true: use only first actress (for <ACTRESS> tests)
		actressLanguageJa bool
		template          string
		want              string
	}{
		// Tag-level modifier takes precedence over config default
		{
			name:              "explicit JA modifier forces Japanese regardless of config",
			actressLanguageJa: false,
			template:          "<ACTORS:JA>",
			want:              "波多野結衣, 上原亜衣",
		},
		{
			name:              "explicit EN modifier forces English when config prefers Japanese",
			actressLanguageJa: true,
			template:          "<ACTORS:EN>",
			want:              "Hatano Yui, Uehara Ai",
		},
		{
			name:              "JA fallback chain modifier",
			actressLanguageJa: false,
			template:          "<ACTORS:JA|EN>",
			want:              "波多野結衣, 上原亜衣",
		},
		// Config-level default
		{
			name:              "no modifier honors config default true",
			actressLanguageJa: true,
			template:          "<ACTORS>",
			want:              "波多野結衣, 上原亜衣",
		},
		{
			name:              "no modifier honors config default false",
			actressLanguageJa: false,
			template:          "<ACTORS>",
			want:              "Hatano Yui, Uehara Ai",
		},
		// Backward compat: legacy delimiter modifier still works when not a language code
		{
			name:              "DELIM= pipe delimiter",
			actressLanguageJa: false,
			template:          "<ACTORS:DELIM=|>",
			want:              "Hatano Yui|Uehara Ai",
		},
		// Single-actress ACTRESS tag
		{
			name:              "ACTRESS JA modifier",
			sliceSingle:       true,
			actressLanguageJa: false,
			template:          "<ACTRESS:JA>",
			want:              "波多野結衣",
		},
		{
			name:              "ACTRESS config default true",
			sliceSingle:       true,
			actressLanguageJa: true,
			template:          "<ACTRESS>",
			want:              "波多野結衣",
		},
		{
			name:              "ACTORNAME JA modifier",
			sliceSingle:       true,
			actressLanguageJa: false,
			template:          "<ACTORNAME:JA>",
			want:              "波多野結衣",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			details := actresses
			if tt.sliceSingle {
				details = actresses[:1]
			}
			ctx := &Context{
				ID:                "IPX-535",
				Actresses:         prebuilt(details),
				ActressDetails:    details,
				ActressLanguageJa: tt.actressLanguageJa,
			}
			got, err := engine.Execute(tt.template, ctx)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Execute() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestTemplateEngine_ActorsDelimModifier covers the explicit DELIM= modifier
// on the actress tags (<ACTORS>/<ACTRESS>/<ACTORNAME>) plus the hard break
// of the legacy implicit-delimiter form (<ACTORS:|> is no longer a delimiter).
// Also verifies ctx.ActressDelimiter (output.actress_delimiter config) honors
// the configured default joiner when no DELIM= is given.
func TestTemplateEngine_ActorsDelimModifier(t *testing.T) {
	engine := NewEngine()

	actresses := []ActressDetail{
		{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"},
		{FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣"},
	}
	prebuilt := func(details []ActressDetail) []string {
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

	tests := []struct {
		name             string
		actressDelimiter string // ctx-level default
		template         string
		want             string
	}{
		// DELIM= alone
		{
			name:             "DELIM= pipe",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM=|>",
			want:             "Hatano Yui|Uehara Ai",
		},
		{
			name:             "DELIM= spaces around pipe",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM= | >",
			want:             "Hatano Yui | Uehara Ai",
		},
		{
			name:             "DELIM= colon",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM=:>",
			want:             "Hatano Yui:Uehara Ai",
		},
		{
			name:             "DELIM= ampersand",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM= & >",
			want:             "Hatano Yui & Uehara Ai",
		},
		// DELIM= combined with language/order keywords
		{
			name:             "JA+DELIM= pipe",
			actressDelimiter: ", ",
			template:         "<ACTORS:JA,DELIM=|>",
			want:             "波多野結衣|上原亜衣",
		},
		{
			name:             "FIRST+DELIM= pipe",
			actressDelimiter: ", ",
			template:         "<ACTORS:FIRST,DELIM=|>",
			want:             "Yui Hatano|Ai Uehara",
		},
		{
			name:             "JA,FIRST+DELIM= pipe",
			actressDelimiter: ", ",
			template:         "<ACTORS:JA,FIRST,DELIM=|>",
			want:             "波多野結衣|上原亜衣",
		},
		// DELIM= value may contain commas
		{
			name:             "DELIM= value with comma",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM=,>",
			want:             "Hatano Yui,Uehara Ai",
		},
		// Case-insensitive DELIM keyword
		{
			name:             "lowercase delim= keyword",
			actressDelimiter: ", ",
			template:         "<ACTORS:delim=|>",
			want:             "Hatano Yui|Uehara Ai",
		},
		// Config-level actress_delimiter honored when no DELIM= is given
		{
			name:             "no modifier uses ctx default",
			actressDelimiter: " | ",
			template:         "<ACTORS>",
			want:             "Hatano Yui | Uehara Ai",
		},
		{
			name:             "JA only inherits ctx delimiter",
			actressDelimiter: " - ",
			template:         "<ACTORS:JA>",
			want:             "波多野結衣 - 上原亜衣",
		},
		// Hard break: legacy implicit-delimiter form is NOT treated as delimiter
		// anymore. <ACTORS:|> now parses as an unknown modifier and falls back
		// to the configured actress_delimiter (", " by default).
		{
			name:             "hard break <ACTORS:|> falls back to default",
			actressDelimiter: ", ",
			template:         "<ACTORS:|>",
			want:             "Hatano Yui, Uehara Ai",
		},
		{
			name:             "hard break <ACTORS: & > falls back to default",
			actressDelimiter: ", ",
			template:         "<ACTORS: & >",
			want:             "Hatano Yui, Uehara Ai",
		},
		// Empty DELIM= explicitly joins with an empty string (does not fall
		// back to the configured actress_delimiter).
		{
			name:             "empty DELIM= joins with empty string",
			actressDelimiter: ", ",
			template:         "<ACTORS:DELIM=>",
			want:             "Hatano YuiUehara Ai",
		},
		{
			name:             "empty DELIM= overrides non-default ctx delimiter",
			actressDelimiter: " | ",
			template:         "<ACTORS:DELIM=>",
			want:             "Hatano YuiUehara Ai",
		},
		{
			name:             "JA,DELIM= joins Japanese with empty string",
			actressDelimiter: ", ",
			template:         "<ACTORS:JA,DELIM=>",
			want:             "波多野結衣上原亜衣",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &Context{
				ID:               "IPX-535",
				Actresses:        prebuilt(actresses),
				ActressDetails:   actresses,
				ActressDelimiter: tt.actressDelimiter,
			}
			got, err := engine.Execute(tt.template, ctx)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Execute() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTemplateEngine_ResolutionTag(t *testing.T) {
	engine := NewEngine()

	t.Run("With cached mediainfo", func(t *testing.T) {
		ctx := &Context{
			ID: "TEST-001",
		}

		// Import mediainfo package for the test
		ctx.cachedMediaInfo = &mediainfo.VideoInfo{
			Height: 1080,
		}

		result, err := engine.Execute("<ID> - <RESOLUTION>", ctx)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		want := "TEST-001 - 1080p"
		if result != want {
			t.Errorf("Execute() = %q, want %q", result, want)
		}
	})

	t.Run("Without video file path", func(t *testing.T) {
		ctx := &Context{
			ID: "TEST-001",
		}

		result, err := engine.Execute("<ID> - <RESOLUTION>", ctx)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		want := "TEST-001 - "
		if result != want {
			t.Errorf("Execute() = %q, want %q", result, want)
		}
	})
}

func TestTemplateEngine_ZeroAndEmptyValues(t *testing.T) {
	engine := NewEngine()

	ctx := &Context{
		ID:      "TEST-001",
		Runtime: 0,
		Index:   0,
	}

	tests := []struct {
		name     string
		template string
		want     string
	}{
		{
			name:     "Zero runtime",
			template: "<ID> (<RUNTIME>min)",
			want:     "TEST-001 (min)",
		},
		{
			name:     "Zero index",
			template: "fanart<INDEX>.jpg",
			want:     "fanart.jpg",
		},
		{
			name:     "Empty actresses array",
			template: "<ID> - <ACTORS>",
			want:     "TEST-001 - ",
		},
		{
			name:     "Empty genres array",
			template: "<ID> (<GENRES>)",
			want:     "TEST-001 ()",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := engine.Execute(tt.template, ctx)
			if err != nil {
				t.Errorf("Execute() error = %v", err)
				return
			}
			if got != tt.want {
				t.Errorf("Execute() = %q, want %q", got, tt.want)
			}
		})
	}
}

// BenchmarkTemplateRender_Simple measures the performance of rendering simple templates
// This benchmark is for observation only - not a pass/fail gate
// Expected baseline: ~1ms per operation for simple templates
func BenchmarkTemplateRender_Simple(b *testing.B) {
	// Setup: Create template engine
	engine := NewEngine()

	// Setup: Create test data
	releaseDate := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	ctx := &Context{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Test Movie Title",
		ReleaseDate: &releaseDate,
	}

	// Simple template
	template := "<ID> - <TITLE>"

	b.ResetTimer()

	// Benchmark loop
	for i := 0; i < b.N; i++ {
		_, err := engine.Execute(template, ctx)
		if err != nil {
			b.Fatalf("Execute failed: %v", err)
		}
	}
}

// BenchmarkTemplateRender_Complex measures the performance of rendering complex templates with conditionals
// This benchmark is for observation only - not a pass/fail gate
// Expected baseline: <5ms per operation for complex templates
func BenchmarkTemplateRender_Complex(b *testing.B) {
	// Setup: Create template engine
	engine := NewEngine()

	// Setup: Create test data with all fields
	releaseDate := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	ctx := &Context{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Test Movie Title",
		ReleaseDate: &releaseDate,
		Runtime:     120,
		Director:    "Test Director",
		Maker:       "Test Studio",
		Label:       "Test Label",
		Series:      "Test Series",
		Actresses:   []string{"Sakura Momo", "Test Actress"},
		Genres:      []string{"Genre1", "Genre2", "Genre3"},
	}

	// Complex template with custom functions
	template := "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"

	b.ResetTimer()

	// Benchmark loop
	for i := 0; i < b.N; i++ {
		_, err := engine.Execute(template, ctx)
		if err != nil {
			b.Fatalf("Execute failed: %v", err)
		}
	}
}

// BenchmarkTemplateRender_Parallel measures concurrent template rendering performance
// This benchmark tests template cache thread-safety and contention under load
// This is an optional enhancement - run with -race flag to validate thread-safety
func BenchmarkTemplateRender_Parallel(b *testing.B) {
	// Setup: Create template engine
	engine := NewEngine()

	// Setup: Create test data
	releaseDate := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	ctx := &Context{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Test Movie Title",
		ReleaseDate: &releaseDate,
		Runtime:     120,
		Director:    "Test Director",
		Maker:       "Test Studio",
		Label:       "Test Label",
		Series:      "Test Series",
		Actresses:   []string{"Sakura Momo", "Test Actress"},
		Genres:      []string{"Genre1", "Genre2", "Genre3"},
	}

	// Template to test
	template := "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, err := engine.Execute(template, ctx)
			if err != nil {
				b.Fatalf("Execute failed: %v", err)
			}
		}
	})
}

func TestEngine_ValidateTags_NestedConditionalRejected(t *testing.T) {
	e := NewEngine()
	assert.NoError(t, e.ValidateTags("<IF:TITLE>yes</IF>"))
	assert.NoError(t, e.ValidateTags("<IF:TITLE>yes</IF><IF:ID>also</IF>"))
	assert.Error(t, e.ValidateTags("<IF:TITLE><IF:ID>deep</IF></IF>"))
}

func TestEngine_ValidateTags_StrayElseRejected(t *testing.T) {
	e := NewEngine()
	assert.Error(t, e.ValidateTags("Featured<ELSE>Other"))
	assert.Error(t, e.ValidateTags("<ELSE>oops"))
	assert.NoError(t, e.ValidateTags("<IF:TITLE>yes<ELSE>no</IF>"))
}

func TestEngine_ValidateTags_MultipleElseRejected(t *testing.T) {
	e := NewEngine()
	assert.NoError(t, e.ValidateTags("<IF:TITLE>yes<ELSE>no</IF>"))
	assert.Error(t, e.ValidateTags("<IF:SERIES>a<ELSE>b<ELSE>c</IF>"))
}

func TestEngine_ValidateTags_BareIfRejected(t *testing.T) {
	e := NewEngine()
	assert.Error(t, e.ValidateTags("x <IF> y"))
	assert.Error(t, e.ValidateTags("<IF>oops"))
	assert.NoError(t, e.ValidateTags("<IF:ID>ok</IF>"))
}

func TestStrictDigitModifier(t *testing.T) {
	assert.False(t, strictDigitModifier(""))
	assert.True(t, strictDigitModifier("2"))
	assert.True(t, strictDigitModifier("02"))
	assert.False(t, strictDigitModifier("+2"))
	assert.False(t, strictDigitModifier("-2"))
	assert.False(t, strictDigitModifier("2a"))
}

func TestEngine_ValidateTags_TaintedStructuralKeywordsRejected(t *testing.T) {
	e := NewEngine()
	assert.Error(t, e.ValidateTags("<IF:ID>a<ELSE >b</IF>"))
	assert.Error(t, e.ValidateTags("<IF:ID>a</IF:x>"))
	assert.Error(t, e.ValidateTags("<ENDIF>"))
	assert.NoError(t, e.ValidateTags("<IF:ID>a<ELSE>b</IF>"))
	assert.NoError(t, e.ValidateTags("<IF:ID>x</IF>"))
}

func TestEngine_ValidateTags_BoundedNumericModifier(t *testing.T) {
	e := NewEngine()
	assert.NoError(t, e.ValidateTags("<PART:9>"))
	assert.Error(t, e.ValidateTags("<PART:10>"))
	assert.Error(t, e.ValidateTags("<PART:99999999>"))
}

func TestContext_SetExecCtx_ConcurrentRenderingRaceFree(t *testing.T) {
	ctx := NewContextFromMovie(&models.Movie{ID: "X"})
	ctx.VideoFilePath = ""
	ctx.SetExecCtx(context.Background())
	e := NewEngine()
	done := make(chan struct{})
	for i := 0; i < 10; i++ {
		go func() { _, _ = e.Execute("<ID>", ctx); done <- struct{}{} }()
	}
	for i := 0; i < 10; i++ {
		<-done
	}
}

func TestEngine_ValidateTags_ModifierWithAngleBracketRejected(t *testing.T) {
	e := NewEngine()
	assert.Error(t, e.ValidateTags("<TITLE:</IF>"))
	assert.Error(t, e.ValidateTags("<IF:TITLE><ACTORS:DELIM=<ELSE>></IF>"))
	assert.NoError(t, e.ValidateTags("<TITLE:50>"))
	assert.NoError(t, e.ValidateTags("<ACTORS:DELIM=/>"))
}

func TestContext_SetCachedMediaInfo_SkipsLazyAnalysis(t *testing.T) {
	ctx := NewContextFromMovie(&models.Movie{ID: "X"})
	ctx.VideoFilePath = "/nonexistent/video.mp4"
	ctx.SetCachedMediaInfo(&mediainfo.VideoInfo{Width: 1920, Height: 1080})
	info := ctx.getMediaInfo()
	require.NotNil(t, info)
	assert.Equal(t, 1920, info.Width)
	assert.Nil(t, ctx.mediaInfoError)
}

func TestEngine_ValidateTags_MalformedTagWithDigitRejected(t *testing.T) {
	e := NewEngine()
	assert.Error(t, e.ValidateTags("Featured: <TITLE2>"))
	assert.Error(t, e.ValidateTags("<ID2>"))
	assert.NoError(t, e.ValidateTags("A <3 B"))
	assert.NoError(t, e.ValidateTags("<ID>"))
	assert.NoError(t, e.ValidateTags("<PART:2>"))
}

func TestActressAliasContractValidationRenderingAndConditionals(t *testing.T) {
	engine := NewEngine()
	for _, tc := range []struct {
		alias, populated string
	}{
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
				tag := "<" + tc.alias + ">"
				tmpl := tag + "|<iF:" + tc.alias + ">present<eLsE>absent</iF>"
				require.NoError(t, engine.ValidateTags(tmpl), "ordinary and conditional aliases must both be known")
				got, err := engine.Execute(tmpl, ctx)
				require.NoError(t, err)
				require.Equal(t, want+"|"+branch, got)
				bounded, err := engine.ExecuteWithMaxBytes(tmpl, ctx, len(want+"|"+branch))
				require.NoError(t, err)
				require.Equal(t, got, bounded)
				require.Equal(t, before, ctx, "rendering must not alter the supplied context")
			}
		})
	}
}

func TestActressAliasContractListLanguageOrderAndDelimiter(t *testing.T) {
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
			t.Run(alias+"/"+tc.modifier, func(t *testing.T) {
				tmpl := "<" + alias
				if tc.modifier != "" {
					tmpl += ":" + tc.modifier
				}
				tmpl += ">"
				engine := NewEngine()
				require.NoError(t, engine.ValidateTags(tmpl))
				got, err := engine.Execute(tmpl, ctx)
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
				require.Equal(t, before, ctx)
			})
		}
	}
}

func TestActressAliasContractUnknownTagValidationRemainsStrict(t *testing.T) {
	engine := NewEngine()
	ctx := &Context{Actresses: []string{"First"}}
	for _, tmpl := range []string{"<ACTRESS_TYPO>", "<IF:ACTRESS_TYPO>present<ELSE>absent</IF>"} {
		require.ErrorContains(t, engine.ValidateTags(tmpl), "unknown tag: ACTRESS_TYPO")
	}
	got, err := engine.Execute("before<ACTRESS_TYPO>after|<IF:ACTRESS_TYPO>present<ELSE>absent</IF>", ctx)
	require.NoError(t, err)
	require.Equal(t, "beforeafter|absent", got, "execution's existing unknown-tag behavior is separate from strict validation")
}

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

func TestExecuteWithMaxBytes_FrameErrorFallsBack(t *testing.T) {
	e := newEngineWithOptions(engineOptions{MaxTemplateBytes: 5})
	ctx := &Context{ID: "ABC", Title: "T"}
	// Template too large: both frame and fallback Execute calls fail
	_, err := e.ExecuteWithMaxBytes("<ID> - <TITLE>", ctx, 100)
	assert.Error(t, err)
}

func TestExecuteWithMaxBytes_TitleBudgetExhausted(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "ABC-123", Title: "T", ReleaseYear: 2024}
	// maxBytes so small that titleBudget <= 0 after subtracting frame bytes
	_, err := e.ExecuteWithMaxBytes("<ID> - <TITLE> (<YEAR>)", ctx, 5)
	require.Error(t, err, "should error when fixed content exceeds maxBytes")
}

func TestProcessConditionalsWithContext_CancelledDuringLoop(t *testing.T) {
	e := NewEngine()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.processConditionalsWithContext(ctx, "<IF:SERIES>x</IF>", &Context{Series: "S"})
	assert.Error(t, err)
}

func TestResolveTag_NonTranslatableTagWithLanguageModifier(t *testing.T) {
	e := NewEngine()
	// GENRES is not translatable; "en" is a valid language code
	// parseModifier returns isLanguage=true, but resolveTag's GENRES case
	// doesn't check isTranslatableTag, so modifier is used as delimiter
	val, err := e.resolveTag("GENRES", "en", &Context{Genres: []string{"A", "B"}})
	require.NoError(t, err)
	assert.Equal(t, "AenB", val)
}

func TestResolveTag_DescriptionWithRejectedLanguage(t *testing.T) {
	e := newEngineWithOptions(engineOptions{DefaultLanguage: "en"})
	val, err := e.resolveTag("DESCRIPTION", "eng", &Context{Description: "Base Desc"})
	require.NoError(t, err)
	assert.Equal(t, "Base Desc", val)
}

func TestResolveTag_LabelWithRejectedLanguage(t *testing.T) {
	e := newEngineWithOptions(engineOptions{DefaultLanguage: "en"})
	val, err := e.resolveTag("LABEL", "eng", &Context{Label: "Base Label"})
	require.NoError(t, err)
	assert.Equal(t, "Base Label", val)
}

func TestTruncateTitle_CJKMaxLenLTE3(t *testing.T) {
	e := NewEngine()
	// CJK with maxLen <= 3: truncates at rune boundary (no marker)
	result := e.TruncateTitle("日本語タイトル", 3)
	assert.Equal(t, "日本語", result)
}

func TestLooksLikeLanguageSpec_PrefixWithDigit(t *testing.T) {
	e := NewEngine()
	// "a1-US" → prefix "a1" has digit → false
	assert.False(t, e.translationResolver.looksLikeLanguageSpec("a1-US"))
}

func TestIsNumericModifier_Empty(t *testing.T) {
	e := NewEngine()
	assert.False(t, e.translationResolver.isNumericModifier(""))
}

func TestResolveBaseTag(t *testing.T) {
	engine := NewEngine()

	tests := []struct {
		name    string
		tagName string
		ctx     *Context
		want    string
	}{
		{"TITLE base field", "TITLE", &Context{Title: "Base Title"}, "Base Title"},
		{"ORIGINALTITLE base field", "ORIGINALTITLE", &Context{OriginalTitle: "Base OriginalTitle"}, "Base OriginalTitle"},
		{"DIRECTOR base field", "DIRECTOR", &Context{Director: "Base Director"}, "Base Director"},
		{"MAKER base field", "MAKER", &Context{Maker: "Base Maker"}, "Base Maker"},
		{"STUDIO base field uses Maker", "STUDIO", &Context{Maker: "Base Studio"}, "Base Studio"},
		{"LABEL base field", "LABEL", &Context{Label: "Base Label"}, "Base Label"},
		{"SERIES base field", "SERIES", &Context{Series: "Base Series"}, "Base Series"},
		{"DESCRIPTION base field", "DESCRIPTION", &Context{Description: "Base Description"}, "Base Description"},
		{"Empty TITLE", "TITLE", &Context{Title: ""}, ""},
		{"Empty fields", "DIRECTOR", &Context{}, ""},
		{"Unknown tag returns empty", "UNKNOWN", &Context{Title: "Title"}, ""},
		{"ID not in translatable list returns empty", "ID", &Context{ID: "ABC-123"}, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := engine.translationResolver.resolveBaseTag(tt.tagName, tt.ctx)
			assert.Equal(t, tt.want, got)
		})
	}
}

// --- TruncateTitle: CJK text with maxLen <= 3 returns as-is ---

// --- TruncateTitle: non-CJK with maxLen <= 3 ---

// --- TruncateTitle: zero maxLen returns as-is ---

func TestTruncateTitle_Miss_ZeroMaxLen(t *testing.T) {
	e := NewEngine()
	result := e.TruncateTitle("Hello World", 0)
	assert.Equal(t, "Hello World", result)
}

// --- parseModifier: fallback chain (pipe-separated) ---

func TestValidatePathLength_Miss_WithinLimit(t *testing.T) {
	e := NewEngine()
	err := e.ValidatePathLength("/short/path", 100)
	require.NoError(t, err)
}

func TestValidatePathLength_Miss_ExceedsLimit(t *testing.T) {
	e := NewEngine()
	err := e.ValidatePathLength("/very/long/path", 5)
	require.Error(t, err)
}

func TestValidatePathLength_Miss_ZeroLimit(t *testing.T) {
	e := NewEngine()
	err := e.ValidatePathLength("/any/path", 0)
	require.NoError(t, err)
}

func TestResolveTag_Miss_YearNoDate(t *testing.T) {
	e := NewEngine()
	ctx := &Context{}
	result, err := e.resolveTag("YEAR", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "", result)
}

func TestResolveTag_Miss_ActressName(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ActressName: "Jane Doe"}
	result, err := e.resolveTag("ACTRESS", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "Jane Doe", result)
}

func TestResolveTag_Miss_MultiPartTrue(t *testing.T) {
	e := NewEngine()
	ctx := &Context{IsMultiPart: true}
	result, err := e.resolveTag("MULTIPART", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "true", result)
}

func TestApplyCaseModifier_Miss_Lowercase(t *testing.T) {
	e := NewEngine()
	result := e.applyCaseModifier("HELLO", "lowercase")
	assert.Equal(t, "hello", result)
}

// --- applyCaseModifier: unknown modifier returns as-is ---

func TestApplyCaseModifier_Miss_Unknown(t *testing.T) {
	e := NewEngine()
	result := e.applyCaseModifier("Hello", "rot13")
	assert.Equal(t, "Hello", result)
}

// TestResolveTag_ContentIDWithCaseModifier covers modifier branch for CONTENTID
func TestResolveTag_ContentIDWithCaseModifier_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ContentID: "ipx00535"}

	got, err := e.resolveTag("CONTENTID", "UPPER", ctx)
	require.NoError(t, err)
	assert.Equal(t, "IPX00535", got)
}

// TestResolveTag_RELEASEDATE_WithModifier covers the date formatting modifier branch
func TestResolveTag_RELEASEDATE_WithModifier_Partial(t *testing.T) {
	e := NewEngine()
	rd := time.Date(2023, 6, 15, 0, 0, 0, 0, time.UTC)
	ctx := &Context{ReleaseDate: &rd}

	got, err := e.resolveTag("RELEASEDATE", "YYYY/MM/DD", ctx)
	require.NoError(t, err)
	assert.Equal(t, "2023/06/15", got)
}

// TestResolveTag_RELEASEDATE_Nil covers empty return when no date
func TestResolveTag_RELEASEDATE_Nil_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{}

	got, err := e.resolveTag("RELEASEDATE", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

// TestResolveTag_FIRSTNAME covers FIRSTNAME tag
func TestResolveTag_FIRSTNAME_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{FirstName: "Yui"}

	got, err := e.resolveTag("FIRSTNAME", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "Yui", got)
}

// TestResolveTag_LASTNAME covers LASTNAME tag
func TestResolveTag_LASTNAME_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{LastName: "Hatano"}

	got, err := e.resolveTag("LASTNAME", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "Hatano", got)
}

// TestResolveTag_PART_Zero covers empty return for PartNumber=0
func TestResolveTag_PART_Zero_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{PartNumber: 0}

	got, err := e.resolveTag("PART", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

// TestResolveTag_MULTIPART_TrueAndFalse covers both branches
func TestResolveTag_MULTIPART_TrueAndFalse_Partial(t *testing.T) {
	e := NewEngine()

	ctx := &Context{IsMultiPart: true}
	got, err := e.resolveTag("MULTIPART", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "true", got)

	ctx = &Context{IsMultiPart: false}
	got, err = e.resolveTag("MULTIPART", "", ctx)
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

// TestTruncateTitle_CJK_LongRunes covers CJK truncation with maxLen > 3
func TestTruncateTitle_CJK_LongRunes_Partial(t *testing.T) {
	e := NewEngine()

	got := e.TruncateTitle("日本語のタイトルテスト", 8)
	assert.Contains(t, got, "...")
	assert.True(t, len([]rune(got)) <= 8)
}

// TestTruncateTitle_NonCJK_NoSpaceForWordBreak covers case where lastSpace <= 0
func TestTruncateTitle_NonCJK_NoSpaceForWordBreak_Partial(t *testing.T) {
	e := NewEngine()

	got := e.TruncateTitle("Nospaceatallhere", 10)
	assert.Contains(t, got, "...")
}

// TestTruncateTitle_NonCJK_WordBoundary covers case with space for word break
func TestTruncateTitle_NonCJK_WordBoundary_Partial(t *testing.T) {
	e := NewEngine()

	got := e.TruncateTitle("Hello World From Test", 12)
	assert.Contains(t, got, "...")
	// Should break at word boundary
	assert.Contains(t, got, "Hello")
}

// TestLooksLikeLanguageSpec_PipeModifier covers strings.Contains(modifier, "|")
func TestLooksLikeLanguageSpec_PipeModifier_Partial(t *testing.T) {
	e := NewEngine()

	assert.True(t, e.translationResolver.looksLikeLanguageSpec("ja|en"))
	assert.False(t, e.translationResolver.looksLikeLanguageSpec(""))
}

// TestLooksLikeLanguageSpec_LangWithRegion covers hyphenated lang spec
func TestLooksLikeLanguageSpec_LangWithRegion_Partial(t *testing.T) {
	e := NewEngine()

	assert.True(t, e.translationResolver.looksLikeLanguageSpec("en-US"))
	assert.False(t, e.translationResolver.looksLikeLanguageSpec("1-US"))    // non-alpha prefix
	assert.False(t, e.translationResolver.looksLikeLanguageSpec("x-US"))    // single char prefix
	assert.False(t, e.translationResolver.looksLikeLanguageSpec("abcd-US")) // too long prefix
}

// TestLanguageCandidates_InvalidInChain covers invalid language in chain skipped
func TestLanguageCandidates_InvalidInChain_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{}

	candidates := e.translationResolver.languageCandidates("ja|invalidcode|en", ctx)
	// "invalidcode" is 11 chars, too long for normalizeLanguageCode
	assert.Equal(t, "ja", candidates[0])
	// en should also be present if normalizeLanguageCode accepts it
	found := false
	for _, c := range candidates {
		if c == "en" {
			found = true
		}
	}
	assert.True(t, found, "expected 'en' in candidates")
}

// TestTranslationFieldValue_AllFieldMappings covers all tagName cases
func TestTranslationFieldValue_AllFieldMappings_Partial(t *testing.T) {
	e := NewEngine()
	ctx := &Context{
		Translations: map[string]models.MovieTranslation{
			"ja": {
				Language:      "ja",
				Title:         "JT",
				OriginalTitle: "JOT",
				Director:      "JD",
				Maker:         "JM",
				Label:         "JL",
				Series:        "JS",
				Description:   "JDesc",
			},
		},
	}

	assert.Equal(t, "JT", e.translationResolver.translationFieldValue("TITLE", "ja", ctx))
	assert.Equal(t, "JOT", e.translationResolver.translationFieldValue("ORIGINALTITLE", "ja", ctx))
	assert.Equal(t, "JD", e.translationResolver.translationFieldValue("DIRECTOR", "ja", ctx))
	assert.Equal(t, "JM", e.translationResolver.translationFieldValue("MAKER", "ja", ctx))
	assert.Equal(t, "JM", e.translationResolver.translationFieldValue("STUDIO", "ja", ctx))
	assert.Equal(t, "JL", e.translationResolver.translationFieldValue("LABEL", "ja", ctx))
	assert.Equal(t, "JS", e.translationResolver.translationFieldValue("SERIES", "ja", ctx))
	assert.Equal(t, "JS", e.translationResolver.translationFieldValue("SET", "ja", ctx))
	assert.Equal(t, "JDesc", e.translationResolver.translationFieldValue("DESCRIPTION", "ja", ctx))
	assert.Equal(t, "", e.translationResolver.translationFieldValue("UNKNOWN", "ja", ctx))
}

// TestNormalizeLanguageList_Deduplication covers dedup
func TestNormalizeLanguageList_Deduplication_Partial(t *testing.T) {
	result := normalizeLanguageList([]string{"en", "EN", "ja"})
	assert.Equal(t, []string{"en", "ja"}, result)
}

// TestNormalizeLanguageList_InvalidCodesSkipped covers invalid code filtering
func TestNormalizeLanguageList_InvalidCodesSkipped_Partial(t *testing.T) {
	result := normalizeLanguageList([]string{"en", "invalidcode", "ja"})
	assert.Equal(t, []string{"en", "ja"}, result)
}

// strings.Contains is already imported and used directly

func TestFinalVerifiedUnnamedCreditUsesUnknownFallback(t *testing.T) {
	empty := &models.Actress{Verified: true}
	movie := &models.Movie{Credits: []models.MovieCredit{{Actress: empty}, {Actress: &models.Actress{Verified: true, FirstName: "Yui", LastName: "Hatano"}}}}
	ctx := NewContextFromMovieWithOptions(movie, ContextOptions{RenderCredits: true})
	if len(ctx.Actresses) != 2 || ctx.Actresses[0] != "Unknown" || ctx.Actresses[1] != "Hatano Yui" {
		t.Fatalf("verified unnamed actress must use canonical unknown fallback: %#v", ctx.Actresses)
	}
	if len(ctx.ActressDetails) != 2 || ctx.ActressDetails[1].FirstName != "Yui" {
		t.Fatalf("details must correspond to rendered credit: %#v", ctx.ActressDetails)
	}
}

func TestTitleModifierParsingAndRenderingContract(t *testing.T) {
	engine := newEngineWithOptions(engineOptions{DefaultLanguage: "en"})
	ctx := &Context{Title: "基本作品題名", Translations: map[string]models.MovieTranslation{
		"en": {Language: "en", Title: "English title"},
		"ja": {Language: "ja", Title: "日本語作品名"},
	}}
	for _, tc := range []struct {
		modifier, want, language, truncation string
		numeric, rejected                    bool
	}{
		{modifier: "3", want: "Eng", truncation: "3", numeric: true},
		{modifier: "+3", want: "Eng", truncation: "+3", numeric: true},
		{modifier: "03", want: "Eng", truncation: "03", numeric: true},
		{modifier: "0", want: "English title", truncation: "0"},
		{modifier: "-3", want: "English title", truncation: "-3"},
		{modifier: "999999999999999999999999999999", want: "English title", truncation: "999999999999999999999999999999"},
		{modifier: " 3 ", want: "Eng", truncation: " 3 "},
		{modifier: "３", want: "English title", truncation: "３"},
		{modifier: "ja", want: "日本語作品名", language: "ja"},
		{modifier: "fr|ja", want: "日本語作品名", language: "fr|ja"},
		{modifier: "fr", want: "English title", language: "fr"},
		{modifier: "ja|3", want: "基本作品題名", rejected: true},
	} {
		t.Run(tc.modifier, func(t *testing.T) {
			resolver := newTranslationResolver(engineOptions{})
			require.Equal(t, tc.numeric, resolver.isNumericModifier(tc.modifier))
			parsed := resolver.parseModifier("TITLE", tc.modifier)
			require.Equal(t, tc.language != "", parsed.isLanguage)
			require.Equal(t, tc.language, parsed.languageSpec)
			require.Equal(t, tc.truncation, parsed.truncationModifier)
			require.Equal(t, tc.rejected, parsed.rejectedLanguage)
			got, err := engine.Execute("<TITLE:"+tc.modifier+">", ctx)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestMissingTitleTranslationFallsBackToBaseContract(t *testing.T) {
	got, err := NewEngine().Execute("<TITLE:fr>", &Context{Title: "基本作品題名"})
	require.NoError(t, err)
	require.Equal(t, "基本作品題名", got)
}

// Cancel the underlying context at an observed checkpoint, rather than returning
// an invented Err value. Done and all subsequent Err calls retain the standard
// context cancellation contract, without a race or sleep-based scheduling guess.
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

func TestRenderCancellationAtProcessingCheckpoints(t *testing.T) {
	for _, tc := range []struct {
		name     string
		template string
		at       int
	}{
		{"before tag resolution", "<ID>", 2},
		{"after tag replacement", "<ID>", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			underlying, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			execCtx := &cancelAtRenderCheckpoint{Context: underlying, cancel: cancel, at: tc.at}
			ctx := &Context{ID: "ABC-123"}
			before, err := json.Marshal(ctx)
			require.NoError(t, err)

			got, err := NewEngine().ExecuteWithContext(execCtx, tc.template, ctx)

			require.Empty(t, got, "canceled rendering must not return partial output")
			require.EqualError(t, err, "template execution canceled: context canceled")
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, tc.at, execCtx.checks)
			select {
			case <-execCtx.Done():
			default:
				t.Fatal("the underlying context was not canceled")
			}
			after, marshalErr := json.Marshal(ctx)
			require.NoError(t, marshalErr)
			require.Equal(t, before, after, "canceled rendering must preserve public template inputs")
			require.Nil(t, ctx.execCtx, "execution context must not be installed on the caller's input")
		})
	}
}

func TestReleaseDateOutsideFourDigitYearPreservesSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		year int
		want string
	}{
		{"five digit year", 10000, "10000-01-02"},
		{"negative year", -1, "-0001-01-02"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// These are valid time.Time values, but their formatted dates cannot
			// round-trip through Go's fixed-width 2006-01-02 parsing layout.
			date := time.Date(tc.year, time.January, 2, 0, 0, 0, 0, time.UTC)
			ctx := &Context{ReleaseDate: &date}
			before := date
			got, err := NewEngine().Execute("<RELEASEDATE:YYYY>", ctx)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, before, *ctx.ReleaseDate)
		})
	}
}

func TestActressCommaLanguageModifiersPreserveNames(t *testing.T) {
	for _, tc := range []struct {
		name     string
		modifier string
		japanese string
		want     string
	}{
		{"blank component", "JA, ,FIRST", "日本名", "日本名"},
		{"blank component with name order fallback", "JA, ,FIRST", "", "Given Family"},
		{"multiple languages include Japanese", "EN,JA", "日本名", "日本名"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &Context{ActressDetails: []ActressDetail{{FirstName: "Given", LastName: "Family", JapaneseName: tc.japanese}}}
			before := ctx.Clone()
			got, err := NewEngine().Execute("<ACTRESS:"+tc.modifier+">", ctx)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, before.ActressDetails, ctx.ActressDetails)
			require.False(t, ctx.FirstNameOrder, "tag-local ordering must not change context preferences")
		})
	}
}

func TestGroupedSingleBlankActressUsesUnknownPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode models.UnknownActressMode
		want string
	}{
		{"fallback", models.UnknownActressModeFallback, "uncredited"},
		{"skip", models.UnknownActressModeSkip, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &Context{
				Actresses: []string{""}, GroupActress: true,
				UnknownActressMode: tc.mode, GroupUnknownActressName: "uncredited",
			}
			before := ctx.Clone()
			got, err := NewEngine().Execute("<ACTORS>", ctx)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, before.Actresses, ctx.Actresses)
			require.Equal(t, tc.mode, ctx.UnknownActressMode)
		})
	}
}

func TestRenderOptionsNewContextPreservesConstructionPolicy(t *testing.T) {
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
				ContextOptions: tc.opts,
				GroupActress:   true, GroupActressMin: 3,
				GroupActressName: "Ensemble", GroupUnknownActressName: "Nobody",
				UnknownActressMode: models.UnknownActressModeFallback,
				ActressLanguageJa:  true, ActressDelimiter: " + ",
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
}

// This tests the existing private, per-engine resolver callback contract. It
// does not claim that a currently registered built-in resolver returns errors.
func TestResolveTagPreservesResolverFailureAndExecuteFallsBack(t *testing.T) {
	engine := NewEngine()
	original := engine.tagRegistry["TITLE"]
	defer func() { engine.tagRegistry["TITLE"] = original }()
	failure := errors.New("owned resolver failure")
	calls := 0
	engine.tagRegistry["TITLE"] = func(*Context) (string, error) {
		calls++
		return "must not leak", failure
	}
	ctx := &Context{
		Title: "Original title",
		Translations: map[string]models.MovieTranslation{
			"en": {Language: "en", Title: "Translated title"},
		},
	}

	value, err := engine.resolveTag("TITLE", "en", ctx)
	require.Empty(t, value)
	require.Same(t, failure, err, "resolver errors precede translation and modifiers")
	require.Equal(t, 1, calls)

	// Execute intentionally substitutes an empty string for a failed tag.
	// Repeated identical tags share one resolution per execution.
	calls = 0
	output, err := engine.Execute("before<TITLE:en>between<TITLE:en>after", ctx)
	require.NoError(t, err)
	require.Equal(t, "beforebetweenafter", output)
	require.Equal(t, 1, calls)

	engine.tagRegistry["TITLE"] = original
	output, err = engine.Execute("<TITLE:en>", ctx)
	require.NoError(t, err)
	require.Equal(t, "Translated title", output, "a failed render must not poison later execution")
}

func TestClampResult_TranslationTruncation(t *testing.T) {
	e := NewEngine()
	ctx := &Context{
		ID:    "ABC",
		Title: "Short",
		Translations: map[string]models.MovieTranslation{
			"en": {Title: "Very Long Translated Title That Exceeds The Budget"},
		},
	}
	got, err := e.ExecuteWithMaxBytes("<ID> - <TITLE:en>", ctx, 20)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), 20, "result must not exceed maxBytes")
	assert.Contains(t, got, "ABC -", "ID prefix should be preserved")
}

func TestClampResult_DifferentOriginalTitle(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "ABC", Title: "LongTitle", OriginalTitle: "DifferentLongOriginalTitle"}
	got, err := e.ExecuteWithMaxBytes("<ID> - <TITLE> (<ORIGINALTITLE>)", ctx, 30)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), 30)
}

func TestClampResult_TranslationWithLongOriginalTitle(t *testing.T) {
	e := NewEngine()
	ctx := &Context{
		ID:    "ABC",
		Title: "Short",
		Translations: map[string]models.MovieTranslation{
			"en": {Title: "Short", OriginalTitle: "Very Long Original Translated Title For Coverage"},
		},
	}
	got, err := e.ExecuteWithMaxBytes("<ID> - <TITLE:en> (<ORIGINALTITLE:en>)", ctx, 30)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), 30)
}

func TestClampResult_HardTruncationLastResort(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890", Title: ""}
	_, err := e.ExecuteWithMaxBytes("<ID>", ctx, 5)
	require.Error(t, err, "should error when ID alone exceeds maxBytes")
}

func TestExecuteWithMaxBytes_RejectNonPositiveMaxBytes(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "ABC", Title: "T"}
	_, err := e.ExecuteWithMaxBytes("<ID>", ctx, 0)
	assert.Error(t, err, "should reject maxBytes=0")
	_, err = e.ExecuteWithMaxBytes("<ID>", ctx, -1)
	assert.Error(t, err, "should reject negative maxBytes")
}

func TestExecuteWithMaxBytes_LinearScanExecuteError(t *testing.T) {
	e := newEngineWithOptions(engineOptions{MaxOutputBytes: 5})
	ctx := &Context{ID: "ABC", Title: "LongTitle"}
	// Sentinel frame "ABC-\x00MAXBYTES\x00" = 16 > 5 → frame error → executeOrClamp
	// executeOrClamp: Execute "ABC-LongTitle" = 14 > 5 → error
	_, err := e.ExecuteWithMaxBytes("<ID>-<TITLE>", ctx, 10)
	assert.Error(t, err)
}

func TestClampResult_EmojiConditionalProbeFindsFit(t *testing.T) {
	e := NewEngine()
	ctx := &Context{ID: "AB", Title: "\U0001F600\U0001F600\U0001F600\U0001F600"}
	// Title = 4 emoji (16 bytes). Template: <IF:TITLE><TITLE><ELSE>12345</IF>
	// Render full title: 4 emoji = 16 bytes > maxBytes=4 → enters clampResult.
	// Binary search skips budget=4 (one emoji) because it converges to 0-3 where
	// title is empty → ELSE "12345" = 5 > 4. Probes try 0-4, budget=4 finds fit.
	result, err := e.Execute("<IF:TITLE><TITLE><ELSE>12345</IF>", ctx)
	require.NoError(t, err)
	got, err := e.clampResult("<IF:TITLE><TITLE><ELSE>12345</IF>", ctx, result, 4)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), 4)
}

func TestEngine_ExecuteWithContext_NilContext_Uncovered(t *testing.T) {
	e := NewEngine()
	_, err := e.ExecuteWithContext(nil, "<ID>", &Context{ID: "test"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "execution context cannot be nil")
}

func TestEngine_ResolveTag_PartSuffix_Uncovered(t *testing.T) {
	e := NewEngine()

	result, err := e.Execute("<PARTSUFFIX>", &Context{PartSuffix: "-pt1"})
	require.NoError(t, err)
	assert.Equal(t, "-pt1", result)
}

func TestEngine_ResolveTag_Filename_Uncovered(t *testing.T) {
	e := NewEngine()

	t.Run("FILENAME strips extension", func(t *testing.T) {
		result, err := e.Execute("<FILENAME>", &Context{OriginalFilename: "video.mp4"})
		require.NoError(t, err)
		assert.Equal(t, "video", result)
	})

	t.Run("FILENAME_EXT keeps extension", func(t *testing.T) {
		result, err := e.Execute("<FILENAME_EXT>", &Context{OriginalFilename: "video.mp4"})
		require.NoError(t, err)
		assert.Equal(t, "video.mp4", result)
	})
}

func TestUnknownActressUnsetMode_SuppressesAtUnknown(t *testing.T) {
	eng := NewEngine()

	ctx := &Context{
		GroupActress:            true,
		GroupUnknownActressName: "@Unknown",
	}

	got, err := eng.Execute("<ACTORS>", ctx)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if got != "" {
		t.Fatalf("unset mode defaults to skip, should suppress @Unknown, got %q", got)
	}
}
