package template

import (
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizeFolderPath(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"backslash", `Test\Folder\Path`, "Test_Folder_Path"},
		{"forward slash", "Test/Folder/Path", "Test_Folder_Path"},
		{"mixed slashes", `Test\Folder/SubFolder\Final`, "Test_Folder_SubFolder_Final"},
		{"multiple slashes", "Test//Folder///Path", "Test__Folder___Path"},
		{"colon", "Test: Folder", "Test - Folder"},
		{"asterisk", "Test* Folder", "Test Folder"},
		{"question mark", "Test? Folder", "Test Folder"},
		{"quotes", `Test "Folder"`, "Test 'Folder'"},
		{"angle brackets", "Test<Folder>", "Test(Folder)"},
		{"pipe", "Test|Folder", "Test-Folder"},
		{"complex path", `2020\Test Studio\IPX-535: "Test Movie" <HD>`, `2020_Test Studio_IPX-535 - 'Test Movie' (HD)`},
		{"windows path", `C:\Users\Test\Videos\Movie.mp4`, `C -_Users_Test_Videos_Movie.mp4`},
		{"unix path", `/home/test/videos/movie.mp4`, `_home_test_videos_movie.mp4`},
		{"network path", `\\server\share\folder`, `__server_share_folder`},
		{"trailing slash", `Test\Folder/SubFolder\`, `Test_Folder_SubFolder_`},
		{"root only", "/", "_"},
		{"backslash only", "\\", "_"},
		{"empty", "", ""},
		{"only special chars", `\:*?"<>|`, `_ -'()-`},
		{"unicode preserved", "テスト/フォルダ/パス", "テスト_フォルダ_パス"},
		{"mixed jp and special", `Test\テスト: "Movie" 映画`, `Test_テスト - 'Movie' 映画`},
		{"trailing dots tilde", "Truncated Title...", "Truncated Title~"},
		{"trailing single dot tilde", "Movie Title.", "Movie Title~"},
		{"trailing space dot tilde", "Movie Title .", "Movie Title~"},
		{"trailing space and dot trim", " . Movie Title . ", " . Movie Title"},
		{"mid truncation preserved", "IPX-123 - Long Title... (2020)", "IPX-123 - Long Title... (2020)"},
		{"query special chars", `Test/Folder?param=value&other=test`, `Test_Folderparam=value&other=test`},
		{"null byte", "Test\x00/Folder", "Test_Folder"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SanitizeFolderPath(tt.input))
		})
	}
}

func TestBuildTranslationMap(t *testing.T) {
	tests := []struct {
		name  string
		input []models.MovieTranslation
		want  map[string]string
	}{
		{"empty", nil, map[string]string{}},
		{"single", []models.MovieTranslation{{Language: "en", Title: "English Title"}}, map[string]string{"en": "English Title"}},
		{"multiple", []models.MovieTranslation{{Language: "en", Title: "EN"}, {Language: "ja", Title: "JA"}, {Language: "zh", Title: "ZH"}}, map[string]string{"en": "EN", "ja": "JA", "zh": "ZH"}},
		{"duplicate first wins", []models.MovieTranslation{{Language: "en", Title: "First"}, {Language: "en", Title: "Second"}}, map[string]string{"en": "First"}},
		{"invalid filtered", []models.MovieTranslation{{Language: "en", Title: "OK"}, {Language: "eng", Title: "3"}, {Language: "", Title: "e"}, {Language: "x", Title: "1"}, {Language: "123", Title: "n"}}, map[string]string{"en": "OK"}},
		{"region normalized", []models.MovieTranslation{{Language: "en-US", Title: "US"}, {Language: "ja_JP", Title: "JP"}, {Language: "zh-Hant", Title: "TW"}}, map[string]string{"en": "US", "ja": "JP", "zh": "TW"}},
		{"mixed case", []models.MovieTranslation{{Language: "EN", Title: "Up"}, {Language: "Ja", Title: "Mix"}}, map[string]string{"en": "Up", "ja": "Mix"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildTranslationMap(tt.input)
			assert.Len(t, got, len(tt.want))
			for k, v := range tt.want {
				assert.Equal(t, v, got[k].Title)
			}
		})
	}
}

func TestGetMediaInfo(t *testing.T) {
	cached := &mediainfo.VideoInfo{Height: 1080, Width: 1920}
	ctx := &Context{ID: "TEST-001", cachedMediaInfo: cached}
	info1 := ctx.getMediaInfo()
	require.NotNil(t, info1)
	assert.Equal(t, 1080, info1.Height)
	assert.Same(t, info1, ctx.getMediaInfo())

	assert.Nil(t, (&Context{ID: "TEST-001"}).getMediaInfo())
	assert.Nil(t, (&Context{ID: "TEST-001", VideoFilePath: "/nonexistent/path/to/video.mp4"}).getMediaInfo())
}

func TestContextFieldPreservation(t *testing.T) {
	rd := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	movie := &models.Movie{
		ID: "TEST-123", ContentID: "test00123", Title: "Test Title", OriginalTitle: "Original Title",
		ReleaseDate: &rd, Runtime: 150, Director: "Director Name", Maker: "Studio Name",
		Label: "Label Name", Series: "Series Name", Description: "Long description", RatingScore: 3.8,
		Poster:           models.PosterState{CoverURL: "https://example.com/cover.jpg"},
		TrailerURL:       "https://example.com/trailer.mp4",
		OriginalFileName: "test_file.mp4",
		Actresses:        []models.Actress{{FirstName: "First", LastName: "Last"}},
		Genres:           []models.Genre{{Name: "Genre1"}},
	}
	ctx := NewContextFromMovie(movie)
	assert.Equal(t, movie.ID, ctx.ID)
	assert.Equal(t, movie.ContentID, ctx.ContentID)
	assert.Equal(t, movie.Title, ctx.Title)
	assert.Equal(t, movie.OriginalTitle, ctx.OriginalTitle)
	assert.Equal(t, movie.ReleaseDate, ctx.ReleaseDate)
	assert.Equal(t, movie.Runtime, ctx.Runtime)
	assert.Equal(t, movie.Director, ctx.Director)
	assert.Equal(t, movie.Maker, ctx.Maker)
	assert.Equal(t, movie.Label, ctx.Label)
	assert.Equal(t, movie.Series, ctx.Series)
	assert.Equal(t, movie.Description, ctx.Description)
	assert.Equal(t, movie.RatingScore, ctx.Rating)
	assert.Equal(t, movie.Poster.CoverURL, ctx.CoverURL)
	assert.Equal(t, movie.TrailerURL, ctx.TrailerURL)
	assert.Equal(t, movie.OriginalFileName, ctx.OriginalFilename)
	assert.Equal(t, []string{"Last First"}, ctx.Actresses)
	assert.Equal(t, "First", ctx.FirstName)
	assert.Equal(t, "Last", ctx.LastName)
	assert.Equal(t, []string{"Genre1"}, ctx.Genres)
}
