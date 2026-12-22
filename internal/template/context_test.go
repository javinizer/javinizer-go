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
		name  string
		input string
		want  string
	}{
		{
			name:  "Backslash converted to underscore",
			input: "Test\\Folder\\Path",
			want:  "Test_Folder_Path",
		},
		{
			name:  "Forward slash converted to underscore",
			input: "Test/Folder/Path",
			want:  "Test_Folder_Path",
		},
		{
			name:  "Mixed slashes converted to underscores",
			input: "Test\\Folder/SubFolder\\Final",
			want:  "Test_Folder_SubFolder_Final",
		},
		{
			name:  "Colon replaced",
			input: "Test: Folder",
			want:  "Test - Folder",
		},
		{
			name:  "Asterisk removed",
			input: "Test* Folder",
			want:  "Test Folder",
		},
		{
			name:  "Question mark removed",
			input: "Test? Folder",
			want:  "Test Folder",
		},
		{
			name:  "Quotes replaced",
			input: `Test "Folder"`,
			want:  "Test 'Folder'",
		},
		{
			name:  "Angle brackets replaced",
			input: "Test<Folder>",
			want:  "Test(Folder)",
		},
		{
			name:  "Pipe replaced",
			input: "Test|Folder",
			want:  "Test-Folder",
		},
		{
			name:  "Complex path with multiple special chars",
			input: `2020\Test Studio\IPX-535: "Test Movie" <HD>`,
			want:  `2020_Test Studio_IPX-535 - 'Test Movie' (HD)`,
		},
		{
			name:  "Windows absolute path",
			input: `C:\Users\Test\Videos\Movie.mp4`,
			want:  `C -_Users_Test_Videos_Movie.mp4`,
		},
		{
			name:  "Unix absolute path",
			input: `/home/test/videos/movie.mp4`,
			want:  `_home_test_videos_movie.mp4`,
		},
		{
			name:  "Empty string",
			input: "",
			want:  "",
		},
		{
			name:  "Only special characters",
			input: `\:*?"<>|`,
			want:  `_ -'()-`,
		},
		{
			name:  "Unicode characters preserved",
			input: "テスト/フォルダ/パス",
			want:  "テスト_フォルダ_パス",
		},
		{
			name:  "Mixed English and Japanese with special chars",
			input: `Test\テスト: "Movie" 映画`,
			want:  `Test_テスト - 'Movie' 映画`,
		},
		{
			name:  "Trailing dots replaced with tilde",
			input: "Truncated Title...",
			want:  "Truncated Title~",
		},
		{
			name:  "Truncation marker in middle preserved",
			input: "IPX-123 - Long Title... (2020)",
			want:  "IPX-123 - Long Title... (2020)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeFolderPath(tt.input)
			if got != tt.want {
				t.Errorf("SanitizeFolderPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildTranslationMap(t *testing.T) {
	tests := []struct {
		name         string
		translations []models.MovieTranslation
		wantKeys     []string
		wantTitles   map[string]string
	}{
		{
			name:         "Empty input",
			translations: []models.MovieTranslation{},
			wantKeys:     []string{},
			wantTitles:   map[string]string{},
		},
		{
			name: "Single translation",
			translations: []models.MovieTranslation{
				{Language: "en", Title: "English Title"},
			},
			wantKeys:   []string{"en"},
			wantTitles: map[string]string{"en": "English Title"},
		},
		{
			name: "Multiple translations",
			translations: []models.MovieTranslation{
				{Language: "en", Title: "English Title"},
				{Language: "ja", Title: "Japanese Title"},
				{Language: "zh", Title: "Chinese Title"},
			},
			wantKeys: []string{"en", "ja", "zh"},
			wantTitles: map[string]string{
				"en": "English Title",
				"ja": "Japanese Title",
				"zh": "Chinese Title",
			},
		},
		{
			name: "Duplicate languages - first wins",
			translations: []models.MovieTranslation{
				{Language: "en", Title: "First English"},
				{Language: "en", Title: "Second English"},
			},
			wantKeys:   []string{"en"},
			wantTitles: map[string]string{"en": "First English"},
		},
		{
			name: "Invalid language codes filtered out",
			translations: []models.MovieTranslation{
				{Language: "en", Title: "Valid English"},
				{Language: "eng", Title: "Invalid 3-letter"},
				{Language: "", Title: "Empty language"},
				{Language: "x", Title: "Single letter"},
				{Language: "123", Title: "Numeric"},
			},
			wantKeys:   []string{"en"},
			wantTitles: map[string]string{"en": "Valid English"},
		},
		{
			name: "Region suffixes normalized",
			translations: []models.MovieTranslation{
				{Language: "en-US", Title: "US English"},
				{Language: "ja_JP", Title: "JP Japanese"},
				{Language: "zh-Hant", Title: "Traditional Chinese"},
			},
			wantKeys: []string{"en", "ja", "zh"},
			wantTitles: map[string]string{
				"en": "US English",
				"ja": "JP Japanese",
				"zh": "Traditional Chinese",
			},
		},
		{
			name: "Mixed case normalized to lowercase",
			translations: []models.MovieTranslation{
				{Language: "EN", Title: "Uppercase EN"},
				{Language: "Ja", Title: "Mixed Ja"},
			},
			wantKeys: []string{"en", "ja"},
			wantTitles: map[string]string{
				"en": "Uppercase EN",
				"ja": "Mixed Ja",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildTranslationMap(tt.translations)

			if len(tt.wantKeys) == 0 {
				assert.Empty(t, got)
				return
			}

			assert.Len(t, got, len(tt.wantKeys))
			for key, wantTitle := range tt.wantTitles {
				assert.Contains(t, got, key, "Key %s should exist", key)
				assert.Equal(t, wantTitle, got[key].Title, "Title for key %s", key)
			}
		})
	}
}

func TestGetMediaInfo(t *testing.T) {
	t.Run("Returns cached mediainfo if available", func(t *testing.T) {
		// Pre-populate cached mediainfo to verify caching behavior
		cachedInfo := &mediainfo.VideoInfo{
			Height: 1080,
			Width:  1920,
		}

		ctx := &Context{
			ID:              "TEST-001",
			cachedMediaInfo: cachedInfo,
		}

		info1 := ctx.getMediaInfo()
		require.NotNil(t, info1, "Should return cached mediainfo")
		assert.Equal(t, 1080, info1.Height)
		assert.Equal(t, 1920, info1.Width)

		// Second call should return the same cached instance (pointer equality)
		info2 := ctx.getMediaInfo()
		require.NotNil(t, info2, "Should return cached mediainfo")
		assert.Same(t, info1, info2, "Should return the same cached instance")
		assert.Equal(t, 1080, info2.Height)
	})

	t.Run("Returns nil when VideoFilePath is empty", func(t *testing.T) {
		ctx := &Context{
			ID:            "TEST-001",
			VideoFilePath: "",
		}

		info := ctx.getMediaInfo()
		assert.Nil(t, info, "Should return nil when VideoFilePath is empty")
	})

	t.Run("Returns nil when video file does not exist", func(t *testing.T) {
		ctx := &Context{
			ID:            "TEST-001",
			VideoFilePath: "/nonexistent/path/to/video.mp4",
		}

		info := ctx.getMediaInfo()
		assert.Nil(t, info, "Should return nil when video file does not exist")
	})
}

func TestContextFieldPreservation(t *testing.T) {
	// Test that NewContextFromMovie preserves all fields correctly
	releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)

	movie := &models.Movie{
		ID:               "TEST-123",
		ContentID:        "test00123",
		Title:            "Test Title",
		OriginalTitle:    "Original Title",
		ReleaseDate:      &releaseDate,
		Runtime:          150,
		Director:         "Director Name",
		Maker:            "Studio Name",
		Label:            "Label Name",
		Series:           "Series Name",
		Description:      "Long description",
		RatingScore:      3.8,
		Poster:           models.PosterState{CoverURL: "https://example.com/cover.jpg"},
		TrailerURL:       "https://example.com/trailer.mp4",
		OriginalFileName: "test_file.mp4",
		Actresses: []models.Actress{
			{FirstName: "First", LastName: "Last"},
		},
		Genres: []models.Genre{
			{Name: "Genre1"},
		},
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

	require.Len(t, ctx.Actresses, 1)
	assert.Equal(t, "Last First", ctx.Actresses[0])
	assert.Equal(t, "First", ctx.FirstName)
	assert.Equal(t, "Last", ctx.LastName)

	require.Len(t, ctx.Genres, 1)
	assert.Equal(t, "Genre1", ctx.Genres[0])
}
