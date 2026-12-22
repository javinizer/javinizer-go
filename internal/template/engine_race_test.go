package template

import (
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplateConcurrentSafety(t *testing.T) {
	e := newEngineWithOptions(engineOptions{
		DefaultLanguage:   "en",
		FallbackLanguages: []string{"ja", "zh"},
	})
	rd := time.Date(2020, 9, 13, 0, 0, 0, 0, time.UTC)
	sharedCtx := &Context{
		ID: "IPX-535", ContentID: "ipx00535", Title: "Base Title", ReleaseDate: &rd,
		Runtime: 120, Director: "Base Director", Maker: "Base Maker", Label: "Base Label",
		Series: "Base Series", Actresses: []string{"A1", "A2"}, Genres: []string{"G1", "G2"},
		DefaultLanguage: "ja",
		Translations: map[string]models.MovieTranslation{
			"en": {Language: "en", Title: "English Title", Director: "English Director", Maker: "English Studio"},
			"ja": {Language: "ja", Title: "Japanese Title", Director: "Japanese Director", Maker: "Japanese Studio"},
			"zh": {Language: "zh", Title: "Chinese Title"},
			"ko": {Language: "ko", Title: "Korean Title"},
			"de": {Language: "de", Title: "German Title"},
			"fr": {Language: "fr", Title: "French Title"},
		},
	}

	t.Run("shared context Execute", func(t *testing.T) {
		templates := []string{
			"<ID> - <TITLE>",
			"<ID> [<MAKER>] - <TITLE> (<YEAR>)",
			"<TITLE:ja> / <TITLE:en>",
			"<IF:SERIES><SERIES>: </IF><TITLE>",
			"<ID> - <TITLE:50>",
			"<DIRECTOR:en> presents <TITLE>",
			"<ID> [<STUDIO>] - <TITLE> (<RUNTIME>min)",
		}
		var wg sync.WaitGroup
		errCh := make(chan error, 10*50)
		for g := range 10 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 50 {
					if _, err := e.Execute(templates[(id+i)%len(templates)], sharedCtx); err != nil {
						errCh <- err
					}
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Errorf("concurrent execute error: %v", err)
		}
	})

	t.Run("distinct contexts Execute", func(t *testing.T) {
		var wg sync.WaitGroup
		results := make([]string, 16)
		for g := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				d := time.Date(2020+id, time.January, 1, 0, 0, 0, 0, time.UTC)
				ctx := &Context{
					ID: "TEST-" + string(rune('A'+id%26)), Title: "Base", ReleaseDate: &d,
					Translations: map[string]models.MovieTranslation{
						"en": {Language: "en", Title: "EN-" + string(rune('A'+id%26))},
						"ja": {Language: "ja", Title: "JA-" + string(rune('A'+id%26))},
					},
				}
				got, err := e.Execute("<ID> [<TITLE:en>] - <TITLE> (<YEAR>)", ctx)
				require.NoError(t, err)
				results[id] = got
			}(g)
		}
		wg.Wait()
		for _, r := range results {
			assert.NotEmpty(t, r)
		}
	})

	t.Run("Context Clone mutation isolation", func(t *testing.T) {
		var wg sync.WaitGroup
		for g := range 32 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for range 10 {
					clone := sharedCtx.Clone()
					clone.Title = "Modified" + string(rune('A'+id%26))
					clone.DefaultLanguage = "en"
					clone.Actresses[0] = "Modified"
					clone.Genres[0] = "Modified"
					clone.Translations["new"] = models.MovieTranslation{Language: "new", Title: "New"}
					clone.Translations["en"] = models.MovieTranslation{Language: "en", Title: "Modified"}
				}
			}(g)
		}
		wg.Wait()
		assert.Equal(t, "Base Title", sharedCtx.Title)
		assert.Equal(t, "ja", sharedCtx.DefaultLanguage)
		assert.Equal(t, "A1", sharedCtx.Actresses[0])
		assert.Equal(t, "G1", sharedCtx.Genres[0])
		assert.Equal(t, "English Title", sharedCtx.Translations["en"].Title)
		assert.NotContains(t, sharedCtx.Translations, "new")
	})

	t.Run("engine construction and resolver reads", func(t *testing.T) {
		langs := []string{"en", "ja", "zh", "ko", "de", "fr"}
		explicit := []string{"", "en", "ja", "zh", "es", "it"}
		wantResolved := []string{"Japanese Title", "English Title", "Japanese Title", "Chinese Title", "Japanese Title", "Japanese Title"}
		var wg sync.WaitGroup
		for g := range 24 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				eng := newEngineWithOptions(engineOptions{
					DefaultLanguage: "en", FallbackLanguages: []string{"ja", "zh"},
					MaxTemplateBytes: 1024 * 1024, MaxOutputBytes: 10 * 1024 * 1024,
				})
				assert.NotNil(t, eng)
				assert.NotEmpty(t, e.translationResolver.translationFieldValue("TITLE", langs[id%len(langs)], sharedCtx))
				assert.Equal(t, wantResolved[id%len(explicit)], e.translationResolver.resolveTranslatedTag("TITLE", explicit[id%len(explicit)], sharedCtx))
				assert.NotEmpty(t, e.translationResolver.languageCandidates(explicit[id%4], sharedCtx))
			}(g)
		}
		wg.Wait()
	})
}
