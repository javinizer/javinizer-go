package nfo

import (
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseNFO_CompleteNFO(t *testing.T) {
	result, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/complete.nfo")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Movie)

	movie := result.Movie

	// Basic fields
	assert.Equal(t, "Complete Test Movie", movie.Title)
	assert.Equal(t, "完全なテスト映画", movie.OriginalTitle)
	assert.Equal(t, "Complete Test Movie", result.NFOTitle)
	assert.Equal(t, "IPX-123", movie.ID)
	assert.Equal(t, "IPX-123", movie.ContentID)
	assert.Equal(t, "This is a complete test movie with all metadata fields populated for comprehensive testing.", movie.Description)

	// Time fields
	assert.Equal(t, 120, movie.Runtime)
	assert.Equal(t, 2024, movie.ReleaseYear)
	require.NotNil(t, movie.ReleaseDate)
	assert.Equal(t, 2024, movie.ReleaseDate.Year())
	assert.Equal(t, time.Month(1), movie.ReleaseDate.Month())
	assert.Equal(t, 15, movie.ReleaseDate.Day())

	// Rating
	assert.Equal(t, 8.5, movie.RatingScore)
	assert.Equal(t, 1250, movie.RatingVotes)

	// Production info
	assert.Equal(t, "Test Director", movie.Director)
	assert.Equal(t, "Test Maker", movie.Maker)
	assert.Equal(t, "Test Label", movie.Label)
	assert.Equal(t, "Test Series", movie.Series)

	// Actresses
	require.Len(t, movie.Actresses, 2)
	assert.Equal(t, "Yui", movie.Actresses[0].FirstName)
	assert.Equal(t, "Hatano", movie.Actresses[0].LastName)
	assert.Equal(t, "波多野結衣", movie.Actresses[0].JapaneseName)
	assert.Equal(t, "https://example.com/actress1.jpg", movie.Actresses[0].ThumbURL)

	assert.Equal(t, "Ai", movie.Actresses[1].FirstName)
	assert.Equal(t, "Sayama", movie.Actresses[1].LastName)
	assert.Equal(t, "佐山愛", movie.Actresses[1].JapaneseName)

	// Genres
	require.Len(t, movie.Genres, 3)
	genreNames := []string{movie.Genres[0].Name, movie.Genres[1].Name, movie.Genres[2].Name}
	assert.Contains(t, genreNames, "Drama")
	assert.Contains(t, genreNames, "Romance")
	assert.Contains(t, genreNames, "Comedy")

	// Media URLs
	assert.Equal(t, "https://example.com/poster.jpg", movie.Poster.CoverURL)
	assert.Equal(t, "https://example.com/trailer.mp4", movie.TrailerURL)
	require.Len(t, movie.Screenshots, 3)
	assert.Contains(t, movie.Screenshots, "https://example.com/screenshot1.jpg")

	// Original filename
	assert.Equal(t, "IPX-123-original.mp4", movie.OriginalFileName)
}

func TestParseNFO_FileNotFound(t *testing.T) {
	result, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/nonexistent.nfo")
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to read NFO file")
}

func TestParseNFO_EmptyFields(t *testing.T) {
	result, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/empty_fields.nfo")
	require.NoError(t, err)
	require.NotNil(t, result)

	movie := result.Movie
	assert.Equal(t, "Movie With Empty Fields", movie.Title)
	assert.Equal(t, "IPX-456", movie.ID)

	// Empty fields should remain empty, not cause errors
	assert.Equal(t, "", movie.Description)
	assert.Equal(t, "", movie.Director)
	assert.Equal(t, "", movie.Maker)

	// Date should be parsed correctly
	require.NotNil(t, movie.ReleaseDate)
	assert.Equal(t, 2024, movie.ReleaseDate.Year())
	assert.Equal(t, time.Month(6), movie.ReleaseDate.Month())
}

func TestNFOToMovie_RatingExtraction_NoDefault(t *testing.T) {
	nfo := &Movie{
		Title: "Test Movie",
		Ratings: ratings{
			Rating: []rating{
				{Name: "imdb", Max: 10, Default: false, Value: 7.5, Votes: 100},
				{Name: "themoviedb", Max: 10, Default: false, Value: 8.0, Votes: 200},
			},
		},
	}

	movie, warnings := nfoToMovie(nfo)
	assert.Empty(t, warnings)

	// Should use first rating when no default specified
	assert.Equal(t, 7.5, movie.RatingScore)
	assert.Equal(t, 100, movie.RatingVotes)
}

func TestParseDate_RFC3339(t *testing.T) {
	parsed, err := parseDate("2024-01-15T10:30:00Z")
	assert.NoError(t, err)
	assert.Equal(t, 2024, parsed.Year())
}

func TestParseDate_EmptyString(t *testing.T) {
	_, err := parseDate("")
	assert.Error(t, err)
}

// TestParseActorToActress_EdgeCases tests various combinations of name fields
func TestParseActorToActress_EdgeCases(t *testing.T) {
	tests := []struct {
		name                 string
		actor                actor
		expectedFirstName    string
		expectedLastName     string
		expectedJapaneseName string
		description          string
	}{
		{
			name: "Standard JAV NFO: Name=Japanese, AltName=Romanized",
			actor: actor{
				Name:    "涼森れむ",
				AltName: "Suzumori Remu",
				Role:    "Actress",
			},
			expectedFirstName:    "Suzumori",
			expectedLastName:     "Remu",
			expectedJapaneseName: "涼森れむ",
			description:          "Most common format - use AltName for romanized, Name for Japanese",
		},
		{
			name: "Name=Romanized, Role=Japanese (no AltName)",
			actor: actor{
				Name: "Yui Hatano",
				Role: "波多野結衣",
			},
			expectedFirstName:    "Yui",
			expectedLastName:     "Hatano",
			expectedJapaneseName: "波多野結衣",
			description:          "Use romanized Name for FirstName/LastName when AltName empty",
		},
		{
			name: "Name=Romanized, AltName=Romanized (different order), Role=Japanese",
			actor: actor{
				Name:    "Yui Hatano",
				AltName: "Hatano Yui",
				Role:    "波多野結衣",
			},
			expectedFirstName:    "Hatano",
			expectedLastName:     "Yui",
			expectedJapaneseName: "波多野結衣",
			description:          "Prefer AltName over Name for romanized when both present",
		},
		{
			name: "Name=Japanese only (no AltName, no Role)",
			actor: actor{
				Name: "涼森れむ",
			},
			expectedFirstName:    "",
			expectedLastName:     "",
			expectedJapaneseName: "涼森れむ",
			description:          "Japanese Name not used for FirstName/LastName (only for JapaneseName)",
		},
		{
			name: "Name=Romanized only (no AltName, no Role)",
			actor: actor{
				Name: "Yui Hatano",
			},
			expectedFirstName:    "Yui",
			expectedLastName:     "Hatano",
			expectedJapaneseName: "",
			description:          "Romanized Name used for FirstName/LastName when no AltName",
		},
		{
			name: "AltName and Role both present, Name=Japanese",
			actor: actor{
				Name:    "涼森れむ",
				AltName: "Remu Suzumori",
				Role:    "涼森 れむ", // With space
			},
			expectedFirstName:    "Remu",
			expectedLastName:     "Suzumori",
			expectedJapaneseName: "涼森 れむ", // Role takes priority over Name
			description:          "Role takes priority over Name for JapaneseName",
		},
		{
			name: "Empty AltName, Name=Romanized with trailing space",
			actor: actor{
				Name: "Yui Hatano ",
				Role: "波多野結衣",
			},
			expectedFirstName:    "Yui",
			expectedLastName:     "Hatano",
			expectedJapaneseName: "波多野結衣",
			description:          "Whitespace should be handled correctly",
		},
		{
			name: "Single romanized name (no last name)",
			actor: actor{
				Name: "Madonna",
				Role: "マドンナ",
			},
			expectedFirstName:    "Madonna",
			expectedLastName:     "",
			expectedJapaneseName: "マドンナ",
			description:          "Single name should work (FirstName only)",
		},
		{
			name: "REVERSE FORMAT: Name=Romanized, AltName=Japanese",
			actor: actor{
				Name:    "Yui Hatano",
				AltName: "波多野結衣",
			},
			expectedFirstName:    "Yui",
			expectedLastName:     "Hatano",
			expectedJapaneseName: "波多野結衣",
			description:          "Handle reverse format where AltName has Japanese",
		},
		{
			name: "REVERSE FORMAT: Name=Romanized, AltName=Japanese, Role=Japanese",
			actor: actor{
				Name:    "Remu Suzumori",
				AltName: "涼森れむ",
				Role:    "涼森 れむ", // Role takes priority
			},
			expectedFirstName:    "Remu",
			expectedLastName:     "Suzumori",
			expectedJapaneseName: "涼森 れむ", // Role has priority over AltName
			description:          "Role takes priority even when AltName is Japanese",
		},
		{
			name: "Both Name and AltName are Japanese",
			actor: actor{
				Name:    "涼森れむ",
				AltName: "涼森 れむ", // With space
			},
			expectedFirstName:    "",
			expectedLastName:     "",
			expectedJapaneseName: "涼森 れむ", // AltName takes priority in our logic
			description:          "When both Japanese, AltName used for JapaneseName, neither for romanized",
		},
		{
			name: "Both Name and AltName are Romanized",
			actor: actor{
				Name:    "Yui Hatano",
				AltName: "Hatano Yui",
			},
			expectedFirstName:    "Hatano",
			expectedLastName:     "Yui",
			expectedJapaneseName: "",
			description:          "AltName preferred when both romanized (neither for Japanese)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actress := parseActorToActress(tt.actor)

			assert.Equal(t, tt.expectedFirstName, actress.FirstName,
				"FirstName mismatch: %s", tt.description)
			assert.Equal(t, tt.expectedLastName, actress.LastName,
				"LastName mismatch: %s", tt.description)
			assert.Equal(t, tt.expectedJapaneseName, actress.JapaneseName,
				"JapaneseName mismatch: %s", tt.description)
		})
	}
}

// These are private helper contracts. The public remapping caller checks for a
// matching prefix before calling stripCodePrefix, so these preservation cases
// are not claims about new public remapping paths.
func TestStripCodePrefixPreservesUnprefixedTitles(t *testing.T) {
	for _, tc := range []struct {
		name, title, movieID, want string
	}{
		{"empty ID", "  手書きの題名！  ", "", "手書きの題名！"},
		{"different ID", "  [OTHER-002] Imported title!  ", "ABC-001", "[OTHER-002] Imported title!"},
		{"plain title", "  A manually edited title.  ", "ABC-001", "A manually edited title."},
		{"bracketed prefix control", "  [abc-001] 題名  ", "ABC-001", "題名"},
		{"bare prefix control", "  ABC-001 - Imported title  ", "abc-001", "Imported title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, stripCodePrefix(tc.title, tc.movieID))
		})
	}
}
