package aggregator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testConfigFromAppConfig(cfg *config.Config) *Config {
	if cfg == nil {
		return nil
	}
	return &Config{
		Metadata:         MetadataConfigFromApp(&cfg.Metadata),
		ScrapersPriority: append([]string(nil), cfg.Scrapers.Priority...),
	}
}

// newAggregatorNoDB creates an aggregator without database support.
// Replaces the old New(cfg) single-argument constructor.
func newAggregatorNoDB(cfg *Config) *Aggregator {
	if cfg == nil {
		return nil
	}
	return New(cfg,
		NewGenreProcessor(cfg.Metadata, nil),
		NewWordProcessor(cfg.Metadata, nil),
		NewAliasResolver(cfg.Metadata, nil),
	)
}

// newAggregatorWithRepos creates an aggregator with repository interfaces.
// Replaces the old NewWithRepos constructor.
func newAggregatorWithRepos(cfg *Config, genreRepo genreLookup, wordRepo wordLookup, aliasRepo aliasLookup) *Aggregator {
	if cfg == nil {
		return nil
	}
	return New(cfg,
		NewGenreProcessor(cfg.Metadata, genreRepo),
		NewWordProcessor(cfg.Metadata, wordRepo),
		NewAliasResolver(cfg.Metadata, aliasRepo),
	)
}

func TestIsRegexPattern(t *testing.T) {
	tests := []struct {
		name     string
		pattern  string
		expected bool
	}{
		{"Starts with caret", "^Featured", true},
		{"Ends with dollar", "mosaic$", true},
		{"Contains dot star", ".*mosaic.*", true},
		{"Contains dot plus", ".+test", true},
		{"Contains backslash", "\\d+", true},
		{"Contains brackets", "[0-9]", true},
		{"Contains parentheses", "(test)", true},
		{"Contains pipe", "test|demo", true},
		{"Contains question mark", "test?", true},
		{"Contains asterisk", "test*", true},
		{"Contains plus", "test+", true},
		{"Plain string", "Featured Actress", false},
		{"Plain string with space", "Big Tits", false},
		{"Empty string", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isRegexPattern(tt.pattern)
			if result != tt.expected {
				t.Errorf("isRegexPattern(%q) = %v, want %v", tt.pattern, result, tt.expected)
			}
		})
	}
}

func TestCompileGenreRegexes(t *testing.T) {
	tests := []struct {
		name     string
		patterns []string
		wantLen  int
	}{
		{
			name:     "Only regex patterns",
			patterns: []string{"^Featured", ".*mosaic.*", "test$"},
			wantLen:  3,
		},
		{
			name:     "Mixed regex and plain",
			patterns: []string{"^Featured", "Plain Text", ".*mosaic.*"},
			wantLen:  2,
		},
		{
			name:     "Only plain strings",
			patterns: []string{"Featured Actress", "Big Tits"},
			wantLen:  0,
		},
		{
			name:     "Empty list",
			patterns: []string{},
			wantLen:  0,
		},
		{
			name:     "Invalid regex",
			patterns: []string{"^(unclosed", "valid$"},
			wantLen:  1, // Only valid one compiles
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				Metadata: config.MetadataConfig{
					IgnoreGenres: tt.patterns,
				},
			}

			gp := NewGenreProcessor(MetadataConfigFromApp(&cfg.Metadata), nil)

			if len(gp.ignoreGenreRegexes) != tt.wantLen {
				t.Errorf("compileGenreRegexes() compiled %d patterns, want %d",
					len(gp.ignoreGenreRegexes), tt.wantLen)
			}
		})
	}
}

func TestRequiredFieldsValidation(t *testing.T) {
	// Helper to create time pointer
	timePtr := func(s string) *time.Time {
		t, _ := time.Parse("2006-01-02", s)
		return &t
	}

	tests := []struct {
		name           string
		requiredFields []string
		movie          *models.ScraperResult
		shouldPass     bool
		expectedError  string
	}{
		{
			name:           "All required fields present",
			requiredFields: []string{"ID", "Title", "ReleaseDate"},
			movie: &models.ScraperResult{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "Test Movie",
				ReleaseDate: timePtr("2023-01-15"),
			},
			shouldPass: true,
		},
		{
			name:           "Missing single required field",
			requiredFields: []string{"ID", "Title", "Director"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Test Movie",
				// Director missing
			},
			shouldPass:    false,
			expectedError: "missing required fields: Director",
		},
		{
			name:           "Missing multiple required fields",
			requiredFields: []string{"ID", "Title", "Director", "Maker", "ReleaseDate"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				// Title, Director, Maker, ReleaseDate missing
			},
			shouldPass:    false,
			expectedError: "missing required fields: Title, Director, Maker, ReleaseDate",
		},
		{
			name:           "Case insensitive field names",
			requiredFields: []string{"id", "TITLE", "ReLEaSeDate"},
			movie: &models.ScraperResult{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "Test Movie",
				ReleaseDate: timePtr("2023-01-15"),
			},
			shouldPass: true,
		},
		{
			name:           "Field name aliases - CoverURL",
			requiredFields: []string{"cover_url", "poster"},
			movie: &models.ScraperResult{
				Source:    "r18dev",
				ID:        "IPX-001",
				CoverURL:  "https://example.com/cover.jpg",
				PosterURL: "https://example.com/poster.jpg",
			},
			shouldPass: true,
		},
		{
			name:           "Field name aliases - ContentID",
			requiredFields: []string{"content_id"},
			movie: &models.ScraperResult{
				Source:    "r18dev",
				ID:        "IPX-001",
				ContentID: "ipx00001",
			},
			shouldPass: true,
		},
		{
			name:           "Field name aliases - RatingScore",
			requiredFields: []string{"rating_score"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				Rating: &models.Rating{Score: 4.5, Votes: 100},
			},
			shouldPass: true,
		},
		{
			name:           "Empty required fields list",
			requiredFields: []string{},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				// Minimal data
			},
			shouldPass: true,
		},
		{
			name:           "Unknown field names ignored",
			requiredFields: []string{"ID", "UnknownField", "AnotherUnknownField"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
			},
			shouldPass: true, // Unknown fields are ignored for forward compatibility
		},
		{
			name:           "Array field - Actresses required and present",
			requiredFields: []string{"actresses"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				Actresses: []models.ActressInfo{
					{FirstName: "Actress", LastName: "One"},
					{FirstName: "Actress", LastName: "Two"},
				},
			},
			shouldPass: true,
		},
		{
			name:           "Array field - Actresses required but empty",
			requiredFields: []string{"actresses"},
			movie: &models.ScraperResult{
				Source:    "r18dev",
				ID:        "IPX-001",
				Actresses: []models.ActressInfo{},
			},
			shouldPass:    false,
			expectedError: "missing required fields: Actresses",
		},
		{
			name:           "Array field - Genres required and present",
			requiredFields: []string{"genres"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				Genres: []string{"Drama", "Romance"},
			},
			shouldPass: true,
		},
		{
			name:           "Array field - Screenshots required and present",
			requiredFields: []string{"screenshots"},
			movie: &models.ScraperResult{
				Source:        "r18dev",
				ID:            "IPX-001",
				ScreenshotURL: []string{"https://example.com/ss1.jpg"},
			},
			shouldPass: true,
		},
		{
			name:           "Numeric field - Runtime required and present",
			requiredFields: []string{"runtime"},
			movie: &models.ScraperResult{
				Source:  "r18dev",
				ID:      "IPX-001",
				Runtime: 120,
			},
			shouldPass: true,
		},
		{
			name:           "Numeric field - Runtime required but zero",
			requiredFields: []string{"runtime"},
			movie: &models.ScraperResult{
				Source:  "r18dev",
				ID:      "IPX-001",
				Runtime: 0,
			},
			shouldPass:    false,
			expectedError: "missing required fields: Runtime",
		},
		{
			name:           "Numeric field - RatingScore zero is valid",
			requiredFields: []string{"rating"},
			movie: &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
				Rating: &models.Rating{Score: 0, Votes: 0},
			},
			shouldPass: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				Metadata: config.MetadataConfig{
					RequiredFields: tt.requiredFields,
					Priority: config.PriorityConfig{
						Priority: []string{"r18dev"},
					},
				},
				Scrapers: config.ScrapersConfig{
					Priority: []string{"r18dev"},
				},
			}

			agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})
			results := []*models.ScraperResult{tt.movie}

			movie, _, err := agg.Aggregate(results)

			if tt.shouldPass {
				require.NoError(t, err, "Expected validation to pass but got error")
				require.NotNil(t, movie, "Expected movie to be returned")
			} else {
				require.Error(t, err, "Expected validation to fail but got no error")
				assert.Contains(t, err.Error(), tt.expectedError,
					"Error message should contain expected text")
				assert.Nil(t, movie, "Expected no movie when validation fails")
			}
		})
	}
}

func TestRequiredFieldsValidationAliases(t *testing.T) {
	// Test that all aliases for the same field work identically
	// Note: RatingScore is intentionally excluded because it has special handling:
	// RatingScore == 0 is treated as valid (not missing) because we cannot distinguish
	// "not scraped" from "intentionally 0" at validation time.
	// This behavior is tested separately in TestRequiredFieldsValidation.
	aliasGroups := map[string][]string{
		"ContentID":     {"contentid", "content_id", "CONTENTID"},
		"CoverURL":      {"coverurl", "cover_url", "cover", "COVER"},
		"PosterURL":     {"posterurl", "poster_url", "poster"},
		"TrailerURL":    {"trailerurl", "trailer_url", "trailer"},
		"Screenshots":   {"screenshots", "screenshot_url", "screenshoturl", "SCREENSHOTURL"},
		"OriginalTitle": {"originaltitle", "original_title"},
		"ReleaseDate":   {"releasedate", "release_date"},
	}

	for fieldName, aliases := range aliasGroups {
		t.Run(fieldName, func(t *testing.T) {
			movie := &models.ScraperResult{
				Source: "r18dev",
				ID:     "IPX-001",
			}

			for _, alias := range aliases {
				cfg := &config.Config{
					Metadata: config.MetadataConfig{
						RequiredFields: []string{alias},
						Priority: config.PriorityConfig{
							Priority: []string{"r18dev"},
						},
					},
					Scrapers: config.ScrapersConfig{
						Priority: []string{"r18dev"},
					},
				}

				agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})
				results := []*models.ScraperResult{movie}

				_, _, err := agg.Aggregate(results)
				require.Error(t, err,
					"Alias %q should trigger validation error for missing %s", alias, fieldName)
				assert.Contains(t, err.Error(), fieldName,
					"Error should mention canonical field name %s when using alias %q", fieldName, alias)
			}
		})
	}
}

// TestAggregateConcurrentCacheAccess tests concurrent access to genre and actress caches
// This validates AC-3.6.4: Race detector must pass for concurrent aggregation
func TestAggregateConcurrentCacheAccess(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  dbPath,
		},
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
			GenreReplacement: config.GenreReplacementConfig{
				Enabled: true,
				AutoAdd: true,
			},
			ActressDatabase: config.ActressDatabaseConfig{
				Enabled:      true,
				ConvertAlias: true,
			},
			IgnoreGenres: []string{"^Featured", "Sample"},
		},
	}

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	err = db.RunMigrationsOnStartup(context.Background())
	require.NoError(t, err)

	// Pre-populate genre replacement
	genreRepo := database.NewGenreReplacementRepository(db)
	err = genreRepo.Create(context.TODO(), &models.GenreReplacement{
		Original:    "ドラマ",
		Replacement: "Drama",
	})
	require.NoError(t, err)

	// Pre-populate actress alias
	aliasRepo := database.NewActressAliasRepository(db)
	err = aliasRepo.Create(context.TODO(), &models.ActressAlias{
		AliasName:     "Yui Hatano",
		CanonicalName: "Hatano Yui",
	})
	require.NoError(t, err)

	agg := newAggregatorWithRepos(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority},
		database.NewGenreReplacementRepository(db),
		database.NewWordReplacementRepository(db),
		database.NewActressAliasRepository(db),
	)

	// Create test data with genres and actresses that will trigger cache access
	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	createTestResult := func(id string) *models.ScraperResult {
		return &models.ScraperResult{
			Source:      "r18dev",
			Language:    "en",
			ID:          id,
			Title:       "Test Movie " + id,
			ReleaseDate: &releaseDate,
			Genres:      []string{"ドラマ", "Romance", "Sample", "Featured Actress"},
			Actresses: []models.ActressInfo{
				{
					FirstName:    "Yui",
					LastName:     "Hatano",
					JapaneseName: "波多野結衣",
					DMMID:        12345,
				},
			},
		}
	}

	// Run multiple aggregations concurrently to test race conditions
	// This tests:
	// 1. Concurrent reads of genreReplacementCache in applyGenreReplacement()
	// 2. Concurrent reads of actressAliasCache in applyActressAlias()
	// 3. Concurrent reads of ignoreGenreRegexes in isGenreIgnored()
	t.Run("Concurrent aggregations with cache access", func(t *testing.T) {
		const numGoroutines = 10

		done := make(chan bool, numGoroutines)

		for i := 0; i < numGoroutines; i++ {
			go func(iteration int) {
				defer func() { done <- true }()

				results := []*models.ScraperResult{createTestResult("IPX-" + fmt.Sprint(iteration))}
				movie, _, err := agg.Aggregate(results)

				// All should succeed
				if err != nil {
					t.Errorf("Goroutine %d: Unexpected error: %v", iteration, err)
					return
				}

				if movie == nil {
					t.Errorf("Goroutine %d: Expected movie, got nil", iteration)
					return
				}

				// Verify genre replacement worked (ドラマ -> Drama)
				foundDrama := false
				for _, genre := range movie.Genres {
					if genre.Name == "Drama" {
						foundDrama = true
					}
					if genre.Name == "Sample" || genre.Name == "Featured Actress" {
						t.Errorf("Goroutine %d: Found ignored genre: %s", iteration, genre.Name)
					}
				}

				if !foundDrama {
					t.Errorf("Goroutine %d: Expected 'Drama' genre from replacement, not found", iteration)
				}

				// Verify actress alias conversion worked (Yui Hatano -> Hatano Yui)
				if len(movie.Actresses) != 1 {
					t.Errorf("Goroutine %d: Expected 1 actress, got %d", iteration, len(movie.Actresses))
					return
				}

				// Check FullName() returns canonical form
				if movie.Actresses[0].FullName() != "Hatano Yui" {
					t.Errorf("Goroutine %d: Expected actress name 'Hatano Yui', got '%s'",
						iteration, movie.Actresses[0].FullName())
				}
			}(i)
		}

		// Wait for all goroutines to finish
		for i := 0; i < numGoroutines; i++ {
			<-done
		}
	})

	// Test concurrent cache reloads to detect write races
	t.Run("Concurrent cache reload while aggregating", func(t *testing.T) {
		const numAggregations = 5
		const numReloads = 3

		done := make(chan bool, numAggregations+numReloads)

		// Start aggregation goroutines (readers)
		for i := 0; i < numAggregations; i++ {
			go func(iteration int) {
				defer func() { done <- true }()

				results := []*models.ScraperResult{createTestResult("IPX-" + fmt.Sprint(iteration+100))}
				_, _, err := agg.Aggregate(results)

				if err != nil {
					t.Errorf("Aggregation goroutine %d: Unexpected error: %v", iteration, err)
				}
			}(i)
		}

		// Start cache reload goroutines (writers)
		for i := 0; i < numReloads; i++ {
			go func(iteration int) {
				defer func() { done <- true }()

				// Reload genre replacement cache (write operation)
				agg.genreProcessor.Reload(context.Background())

				// Reload actress alias cache (write operation)
				agg.aliasResolver.Reload(context.Background())
			}(i)
		}

		// Wait for all goroutines to finish
		for i := 0; i < numAggregations+numReloads; i++ {
			<-done
		}
	})
}

// TestAggregateNilAndInvalidData tests handling of nil and malformed scraper results
// This validates AC-3.7.1: Nil/invalid data handling without panics
func TestAggregateNilAndInvalidData(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	t.Run("nil actresses vs empty array - both treated as no actresses", func(t *testing.T) {
		// Scenario: One result with nil actresses, one with empty array
		results := []*models.ScraperResult{
			{
				Source:    "r18dev",
				ID:        "IPX-001",
				Title:     "Test Movie",
				Actresses: nil, // Nil array
			},
			{
				Source:    "dmm",
				ID:        "IPX-001",
				Title:     "Test Movie",
				Actresses: []models.ActressInfo{}, // Empty array
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Both should result in zero actresses
		assert.Equal(t, 0, len(movie.Actresses), "Nil and empty actress arrays should both result in no actresses")
	})

	t.Run("empty string for required field ID - still accepted", func(t *testing.T) {
		// Scenario: Result has empty ID but other fields present
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "", // Empty ID
				Title:  "Test Movie",
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)
		// Empty ID is accepted - aggregator doesn't validate required fields
		assert.Equal(t, "", movie.ID)
	})

	t.Run("invalid date format - date field ignored gracefully", func(t *testing.T) {
		// Scenario: One result with valid date, verification that nil dates don't cause issues
		validDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)
		results := []*models.ScraperResult{
			{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "Test Movie",
				ReleaseDate: &validDate,
			},
			{
				Source:      "dmm",
				ID:          "IPX-001",
				Title:       "Test Movie",
				ReleaseDate: nil, // Nil date
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Should use the valid date from r18dev (first priority)
		require.NotNil(t, movie.ReleaseDate)
		assert.Equal(t, validDate, *movie.ReleaseDate)
	})

	t.Run("negative runtime - skipped and defaults to zero", func(t *testing.T) {
		// Scenario: Scraper returns negative runtime
		results := []*models.ScraperResult{
			{
				Source:  "r18dev",
				ID:      "IPX-001",
				Title:   "Test Movie",
				Runtime: -120, // Negative runtime
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Aggregator skips negative runtime values (treats as zero/invalid)
		assert.Equal(t, 0, movie.Runtime, "Negative runtime should be skipped")
	})

	t.Run("nil genres vs empty genres - both treated as no genres", func(t *testing.T) {
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Genres: nil, // Nil genres
			},
			{
				Source: "dmm",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Genres: []string{}, // Empty genres
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Both should result in zero genres
		assert.Equal(t, 0, len(movie.Genres), "Nil and empty genre arrays should both result in no genres")
	})
}

// TestAggregatePartialData tests aggregation with minimal or incomplete data
// This validates AC-3.7.2: Partial data scenarios handled correctly
func TestAggregatePartialData(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	t.Run("minimal valid result - only ID and Title", func(t *testing.T) {
		// Scenario: Result with absolute minimum data
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Minimal Movie",
				// All other fields empty/nil
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err, "Should accept minimal valid data")
		require.NotNil(t, movie)

		assert.Equal(t, "IPX-001", movie.ID)
		assert.Equal(t, "Minimal Movie", movie.Title)
		assert.Equal(t, "", movie.Description, "Empty description should be preserved")
		assert.Equal(t, 0, movie.Runtime, "Zero runtime should be preserved")
	})

	t.Run("partial actress data - no DMMID", func(t *testing.T) {
		// Scenario: Actress has name but DMMID=0 (not set)
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Actresses: []models.ActressInfo{
					{
						FirstName:    "Yui",
						LastName:     "Hatano",
						JapaneseName: "波多野結衣",
						DMMID:        0, // No DMMID
					},
				},
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Actress should be included without DMMID
		require.Equal(t, 1, len(movie.Actresses))
		assert.Equal(t, "Yui", movie.Actresses[0].FirstName)
		assert.Equal(t, "Hatano", movie.Actresses[0].LastName)
		assert.Equal(t, 0, movie.Actresses[0].DMMID)
	})

	t.Run("actress DMMID upgraded from non-positive placeholder", func(t *testing.T) {
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Actresses: []models.ActressInfo{
					{
						JapaneseName: "波多野結衣",
						DMMID:        -123456, // Placeholder/surrogate from a source without real DMM ID
					},
				},
			},
			{
				Source: "dmm",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Actresses: []models.ActressInfo{
					{
						JapaneseName: "波多野結衣",
						DMMID:        12345, // Real DMM ID
					},
				},
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)
		require.Len(t, movie.Actresses, 1)
		assert.Equal(t, 12345, movie.Actresses[0].DMMID)
	})

	t.Run("gap filling from lower priority scraper", func(t *testing.T) {
		// Scenario: r18dev has title, dmm has description
		results := []*models.ScraperResult{
			{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "R18 Title",
				Description: "", // Empty
			},
			{
				Source:      "dmm",
				ID:          "IPX-001",
				Title:       "", // Empty
				Description: "DMM Description",
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Should use r18dev title (first priority)
		assert.Equal(t, "R18 Title", movie.Title)

		// Should use dmm description (dmm is first priority for description)
		assert.Equal(t, "DMM Description", movie.Description)
	})

	t.Run("invalid genre data - empty strings and duplicates", func(t *testing.T) {
		// Scenario: Genres with empty strings, duplicates, and valid entries
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "Test Movie",
				Genres: []string{"Drama", "", "Drama", "Romance", "  ", "Drama"}, // Empty strings and duplicates
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Aggregator merges genres and removes duplicates
		// Note: Empty strings ARE currently accepted by aggregator (no validation)
		genreNames := make(map[string]bool)
		for _, genre := range movie.Genres {
			genreNames[genre.Name] = true
		}

		// Should have valid genres present
		assert.Contains(t, genreNames, "Drama", "Drama should be present")
		assert.Contains(t, genreNames, "Romance", "Romance should be present")

		// Note: Aggregator may not deduplicate genres from a single scraper
		// This test verifies that invalid data (empty, duplicates) doesn't cause panics
		assert.Greater(t, len(movie.Genres), 0, "Should have some genres")
	})

	t.Run("mixing valid and invalid data across scrapers", func(t *testing.T) {
		validDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

		// Scenario: Multiple scrapers with mix of valid/invalid data
		results := []*models.ScraperResult{
			{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "Valid Title",
				Description: "",         // Empty
				ReleaseDate: &validDate, // Valid
				Runtime:     0,          // Zero (invalid)
				Genres:      []string{}, // Empty
				Actresses:   nil,        // Nil
			},
			{
				Source:      "dmm",
				ID:          "IPX-001",
				Title:       "", // Empty
				Description: "Valid Description",
				ReleaseDate: nil,                                                          // Nil
				Runtime:     120,                                                          // Valid
				Genres:      []string{"Drama", "Romance"},                                 // Valid
				Actresses:   []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}, // Valid
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)

		// Should use best data from each scraper based on priority
		assert.Equal(t, "Valid Title", movie.Title)
		assert.Equal(t, "Valid Description", movie.Description)
		assert.NotNil(t, movie.ReleaseDate)
		assert.Equal(t, 120, movie.Runtime)
		assert.Greater(t, len(movie.Genres), 0)
		assert.Greater(t, len(movie.Actresses), 0)
	})
}

// TestAggregateConcurrencySameID tests concurrent aggregation of the same movie ID
// This validates AC-3.7.3: Same movie ID aggregated concurrently produces consistent results
func TestAggregateConcurrencySameID(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	createResults := func() []*models.ScraperResult {
		return []*models.ScraperResult{
			{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "R18 Title",
				Description: "R18 Description",
				ReleaseDate: &releaseDate,
				Runtime:     120,
			},
			{
				Source:      "dmm",
				ID:          "IPX-001",
				Title:       "DMM Title",
				Description: "DMM Description",
				ReleaseDate: &releaseDate,
				Runtime:     120,
			},
		}
	}

	t.Run("10 goroutines aggregate same movie ID simultaneously", func(t *testing.T) {
		const numGoroutines = 10

		type result struct {
			movie *models.Movie
			err   error
		}

		results := make(chan result, numGoroutines)

		for i := 0; i < numGoroutines; i++ {
			go func() {
				movie, _, err := agg.Aggregate(createResults())
				results <- result{movie, err}
			}()
		}

		// Collect all results
		var movies []*models.Movie
		for i := 0; i < numGoroutines; i++ {
			res := <-results
			require.NoError(t, res.err, "All concurrent aggregations should succeed")
			require.NotNil(t, res.movie)
			movies = append(movies, res.movie)
		}

		firstMovie := movies[0]
		for i, movie := range movies {
			assert.Equal(t, firstMovie.ID, movie.ID, "Goroutine %d: Inconsistent ID", i)
			assert.Equal(t, firstMovie.Title, movie.Title, "Goroutine %d: Inconsistent Title", i)
			assert.Equal(t, firstMovie.Description, movie.Description, "Goroutine %d: Inconsistent Description", i)
			assert.Equal(t, firstMovie.Runtime, movie.Runtime, "Goroutine %d: Inconsistent Runtime", i)

			// With simplified priorities, all fields use the same priority (r18dev first)
			assert.Equal(t, "R18 Title", movie.Title, "Should use r18dev title (first priority)")
			assert.Equal(t, "R18 Description", movie.Description, "Should use r18dev description (first priority)")
		}
	})
}

// TestAggregateConcurrencyDifferentMovies tests concurrent aggregation of different movie IDs
// This validates AC-3.7.3: Different movies concurrently - no cross-contamination
func TestAggregateConcurrencyDifferentMovies(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	t.Run("10 goroutines aggregate different movies concurrently", func(t *testing.T) {
		const numMovies = 10

		type result struct {
			expectedID    string
			expectedTitle string
			movie         *models.Movie
			err           error
		}

		results := make(chan result, numMovies)

		// Start aggregations for different movies
		for i := 0; i < numMovies; i++ {
			movieID := fmt.Sprintf("IPX-%03d", i+1)
			movieTitle := fmt.Sprintf("Movie %d", i+1)

			go func(id, title string) {
				scraperResults := []*models.ScraperResult{
					{
						Source:      "r18dev",
						ID:          id,
						Title:       title,
						ReleaseDate: &releaseDate,
					},
				}

				movie, _, err := agg.Aggregate(scraperResults)
				results <- result{id, title, movie, err}
			}(movieID, movieTitle)
		}

		// Collect and verify all results
		for i := 0; i < numMovies; i++ {
			res := <-results
			require.NoError(t, res.err, "Aggregation should succeed for %s", res.expectedID)
			require.NotNil(t, res.movie)

			// Verify no cross-contamination: each movie has its correct data
			assert.Equal(t, res.expectedID, res.movie.ID,
				"Movie %s should have its own ID, not another movie's", res.expectedID)
			assert.Equal(t, res.expectedTitle, res.movie.Title,
				"Movie %s should have its own title, not another movie's", res.expectedID)
		}
	})
}

// Benchmark tests for aggregator performance (AC-3.7.4)

func BenchmarkAggregateSingleMovie(b *testing.B) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	results := []*models.ScraperResult{
		{
			Source:      "r18dev",
			ID:          "IPX-001",
			Title:       "R18 Title",
			Description: "R18 Description",
			ReleaseDate: &releaseDate,
			Runtime:     120,
			Actresses:   []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano", DMMID: 12345}},
			Genres:      []string{"Drama", "Romance"},
		},
		{
			Source:      "dmm",
			ID:          "IPX-001",
			Title:       "DMM Title",
			Description: "DMM Description",
			ReleaseDate: &releaseDate,
			Runtime:     120,
			Actresses:   []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano", DMMID: 12345}},
			Genres:      []string{"Drama", "Romance"},
		},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = agg.Aggregate(results)
	}
}

func BenchmarkAggregateBatch(b *testing.B) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	benchmarks := []struct {
		name  string
		count int
	}{
		{"10Movies", 10},
		{"50Movies", 50},
		{"100Movies", 100},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			// Pre-create movie results
			allResults := make([][]*models.ScraperResult, bm.count)
			for i := 0; i < bm.count; i++ {
				allResults[i] = []*models.ScraperResult{
					{
						Source:      "r18dev",
						ID:          fmt.Sprintf("IPX-%03d", i+1),
						Title:       fmt.Sprintf("Movie %d", i+1),
						ReleaseDate: &releaseDate,
						Runtime:     120,
					},
				}
			}

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, results := range allResults {
					_, _, _ = agg.Aggregate(results)
				}
			}
		})
	}
}

// TestAggregateConcurrentCacheReload tests cache reload during active aggregation
// This validates AC-3.7.3: Cache updates during active aggregation → no stale data served
func TestAggregateConcurrentCacheReload(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev", "dmm"},
		},
		Metadata: config.MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"r18dev", "dmm"},
			},
		},
	}

	agg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})

	releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)

	t.Run("cache reload during aggregation operations", func(t *testing.T) {
		const numAggregations = 10
		const numReloads = 5

		results := make(chan error, numAggregations+numReloads)

		createResults := func(id string) []*models.ScraperResult {
			return []*models.ScraperResult{
				{
					Source:      "r18dev",
					ID:          id,
					Title:       fmt.Sprintf("Movie %s Title", id),
					Description: "R18 Description",
					ReleaseDate: &releaseDate,
					Runtime:     120,
				},
				{
					Source:      "dmm",
					ID:          id,
					Title:       "DMM Title",
					Description: fmt.Sprintf("Movie %s Description", id),
					ReleaseDate: &releaseDate,
					Runtime:     120,
				},
			}
		}

		for i := 0; i < numAggregations; i++ {
			go func(idx int) {
				movieID := fmt.Sprintf("IPX-%03d", idx+1)
				_, _, err := agg.Aggregate(createResults(movieID))
				results <- err
			}(i)
		}

		// Concurrently reload caches (this simulates cache updates during aggregation)
		// The ReloadCaches method is thread-safe and should not interfere with ongoing aggregations
		for i := 0; i < numReloads; i++ {
			go func() {
				// Simulate cache reload by creating a new aggregator with same config
				// This tests that creating new aggregator instances doesn't corrupt ongoing operations
				_ = newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})
				results <- nil
			}()
		}

		// Collect all results and verify no errors
		for i := 0; i < numAggregations+numReloads; i++ {
			err := <-results
			assert.NoError(t, err, "Concurrent aggregation and cache reload should not fail")
		}
	})

	t.Run("aggregation consistency during cache operations", func(t *testing.T) {
		// Test that multiple aggregations of the same movie during cache operations
		// produce consistent results
		const numConcurrent = 20
		movieID := "IPX-999"

		results := make(chan *models.Movie, numConcurrent)

		createResults := func() []*models.ScraperResult {
			return []*models.ScraperResult{
				{
					Source:      "r18dev",
					ID:          movieID,
					Title:       "Consistent Title",
					Description: "R18 Description",
					ReleaseDate: &releaseDate,
				},
				{
					Source:      "dmm",
					ID:          movieID,
					Title:       "DMM Title",
					Description: "DMM Description",
					ReleaseDate: &releaseDate,
				},
			}
		}

		// Start aggregations while also creating new aggregator instances (cache operations)
		for i := 0; i < numConcurrent; i++ {
			go func(idx int) {
				// Alternate between using existing aggregator and creating new ones
				var movie *models.Movie
				var err error
				if idx%2 == 0 {
					movie, _, err = agg.Aggregate(createResults())
				} else {
					// Create new aggregator (cache initialization) and aggregate
					newAgg := newAggregatorNoDB(&Config{Metadata: MetadataConfigFromApp(&cfg.Metadata), ScrapersPriority: cfg.Scrapers.Priority})
					movie, _, err = newAgg.Aggregate(createResults())
				}
				require.NoError(t, err)
				results <- movie
			}(i)
		}

		// Collect results and verify consistency
		var movies []*models.Movie
		for i := 0; i < numConcurrent; i++ {
			movies = append(movies, <-results)
		}

		// With simplified priorities, all fields use the same priority (r18dev first)
		for i, movie := range movies {
			assert.Equal(t, movieID, movie.ID, "Goroutine %d: Movie ID mismatch", i)
			assert.Equal(t, "Consistent Title", movie.Title, "Goroutine %d: Should use r18dev title", i)
			assert.Equal(t, "R18 Description", movie.Description, "Goroutine %d: Should use r18dev description", i)
		}
	})
}

func TestApplyWordReplacement(t *testing.T) {
	cfg := &config.Config{
		Metadata: config.MetadataConfig{
			WordReplacement: config.WordReplacementConfig{
				Enabled: true,
			},
		},
	}

	wp := newWordProcessorWithCache(MetadataConfigFromApp(&cfg.Metadata), nil, map[string]string{"foo": "bar", "baz": "qux"})

	assert.Equal(t, "bar qux", wp.Apply("foo baz"))
	assert.Equal(t, "hello", wp.Apply("hello"))
}

func TestApplyWordReplacement_EmptySorted(t *testing.T) {
	cfg := &config.Config{
		Metadata: config.MetadataConfig{
			WordReplacement: config.WordReplacementConfig{Enabled: true},
		},
	}
	wp := NewWordProcessor(MetadataConfigFromApp(&cfg.Metadata), nil)

	assert.Equal(t, "hello", wp.Apply("hello"))
}

func TestApplyActressAlias(t *testing.T) {
	ar := newAliasResolverWithCache(&MetadataConfig{
		ActressDatabase: actressDatabaseConfigView{Enabled: true, ConvertAlias: true},
	}, nil, map[string]string{
		"波多野結衣":      "Hatano Yui",
		"Yui Hatano": "Hatano Yui",
		"Hatano Yui": "Hatano Yui",
	})

	t.Run("replaces japanese name with canonical", func(t *testing.T) {
		actress := &models.Actress{JapaneseName: "波多野結衣"}
		ar.Resolve(actress)
		assert.Equal(t, "Hatano Yui", actress.JapaneseName)
	})

	t.Run("replaces first+last name with canonical split", func(t *testing.T) {
		actress := &models.Actress{FirstName: "Yui", LastName: "Hatano"}
		ar.Resolve(actress)
		assert.Equal(t, "Hatano", actress.LastName)
		assert.Equal(t, "Yui", actress.FirstName)
	})

	t.Run("replaces reversed name with canonical", func(t *testing.T) {
		ar2 := newAliasResolverWithCache(&MetadataConfig{
			ActressDatabase: actressDatabaseConfigView{Enabled: true, ConvertAlias: true},
		}, nil, map[string]string{
			"Hatano Yui": "Hatano Yui",
		})
		actress := &models.Actress{FirstName: "Yui", LastName: "Hatano"}
		ar2.Resolve(actress)
		assert.Equal(t, "Hatano", actress.LastName)
		assert.Equal(t, "Yui", actress.FirstName)
	})

	t.Run("no match leaves actress unchanged", func(t *testing.T) {
		actress := &models.Actress{JapaneseName: "未知名"}
		ar.Resolve(actress)
		assert.Equal(t, "未知名", actress.JapaneseName)
	})

	t.Run("empty names do nothing", func(t *testing.T) {
		actress := &models.Actress{}
		ar.Resolve(actress)
		assert.Equal(t, "", actress.JapaneseName)
	})

	t.Run("canonical single name sets japanese name", func(t *testing.T) {
		ar2 := newAliasResolverWithCache(&MetadataConfig{
			ActressDatabase: actressDatabaseConfigView{Enabled: true, ConvertAlias: true},
		}, nil, map[string]string{
			"Yui Hatano": "波多野結衣",
		})
		actress := &models.Actress{FirstName: "Yui", LastName: "Hatano"}
		ar2.Resolve(actress)
		assert.Equal(t, "波多野結衣", actress.JapaneseName)
	})
}

// TestNilConfigMetadataReturnsError verifies that calling Aggregate or
// AggregateWithPriority on an Aggregator whose cfg.Metadata is nil does
// not panic with a nil-dereference. Instead, the private
// aggregateWithPriority method should return a descriptive error.
func TestNilConfigMetadataReturnsError(t *testing.T) {
	// Construct an Aggregator with a non-nil cfg but nil cfg.Metadata.
	// This simulates a misconfigured Aggregator that bypassed New()
	// (which returns nil when cfg is nil but cannot catch nil cfg.Metadata
	// when cfg itself is non-nil).
	agg := &Aggregator{
		cfg: &Config{
			Metadata: nil, // This is the nil that triggers the panic at line 235
		},
		resolvedPriorities: map[string][]string{},
		actressMerger:      newActressMerger(),
	}

	results := []*models.ScraperResult{
		{Source: "r18dev", ID: "IPX-001", Title: "Test"},
	}

	t.Run("Aggregate returns error when cfg.Metadata is nil", func(t *testing.T) {
		movie, aggregateResult, err := agg.Aggregate(results)
		assert.Nil(t, movie)
		assert.Nil(t, aggregateResult)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nil config")
	})

	t.Run("AggregateWithPriority returns error when cfg.Metadata is nil", func(t *testing.T) {
		movie, aggregateResult, err := agg.AggregateWithPriority(results, []string{"r18dev"})
		assert.Nil(t, movie)
		assert.Nil(t, aggregateResult)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nil config")
	})
}

func TestAggregate_NilAggregator(t *testing.T) {
	var a *Aggregator
	_, _, err := a.Aggregate(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil")
}

func TestAggregateWithPriority_NilAggregator(t *testing.T) {
	var a *Aggregator
	_, _, err := a.AggregateWithPriority(nil, nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "nil")
}

// TestAggregateRequiredFieldsValidation tests that required field validation works
func TestAggregateRequiredFieldsValidation(t *testing.T) {
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"r18dev"},
		},
		Metadata: config.MetadataConfig{
			RequiredFields: []string{"ID", "Title", "ReleaseDate"},
		},
	}

	agg := newAggregatorNoDB(testConfigFromAppConfig(cfg))

	t.Run("all required fields present", func(t *testing.T) {
		releaseDate := time.Date(2021, 1, 8, 0, 0, 0, 0, time.UTC)
		results := []*models.ScraperResult{
			{
				Source:      "r18dev",
				ID:          "IPX-001",
				Title:       "Test Movie",
				ReleaseDate: &releaseDate,
			},
		}

		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		require.NotNil(t, movie)
		assert.Equal(t, "IPX-001", movie.ID)
		assert.Equal(t, "Test Movie", movie.Title)
	})

	t.Run("missing required field - should fail", func(t *testing.T) {
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "IPX-001",
				Title:  "", // Missing title
			},
		}

		movie, _, err := agg.Aggregate(results)
		assert.Error(t, err)
		assert.Nil(t, movie)
		assert.Contains(t, err.Error(), "required field validation failed")
		assert.Contains(t, err.Error(), "Title")
	})

	t.Run("multiple missing required fields", func(t *testing.T) {
		results := []*models.ScraperResult{
			{
				Source: "r18dev",
				ID:     "", // Missing ID
				Title:  "", // Missing title
			},
		}

		movie, _, err := agg.Aggregate(results)
		assert.Error(t, err)
		assert.Nil(t, movie)
		assert.Contains(t, err.Error(), "ID")
		assert.Contains(t, err.Error(), "Title")
	})
}

// TestNew_InjectedGenreCache verifies pre-populated genre cache usage via GenreProcessorWithCache
func TestNew_InjectedGenreCache(t *testing.T) {
	cfg := createTestConfig()
	mockGenreCache := map[string]string{
		"Creampie": "中出し",
		"Blowjob":  "フェラ",
	}

	gp := newGenreProcessorWithCache(MetadataConfigFromApp(&cfg.Metadata), nil, mockGenreCache)
	agg := New(testConfigFromAppConfig(cfg), gp, NewWordProcessor(MetadataConfigFromApp(&cfg.Metadata), nil), NewAliasResolver(MetadataConfigFromApp(&cfg.Metadata), nil))

	require.NotNil(t, agg)
	// Verify the genre processor has the cache data
	assert.Equal(t, "中出し", gp.applyReplacement("Creampie"))
	assert.Equal(t, "フェラ", gp.applyReplacement("Blowjob"))
}

// TestNew_InjectedActressCache verifies pre-populated actress cache usage via AliasResolverWithCache
func TestNew_InjectedActressCache(t *testing.T) {
	cfg := createTestConfig()
	mockActressCache := map[string]string{
		"Yua Mikami":  "三上悠亜",
		"Aika Yumeno": "夢乃あいか",
	}

	ar := newAliasResolverWithCache(MetadataConfigFromApp(&cfg.Metadata), nil, mockActressCache)
	agg := New(testConfigFromAppConfig(cfg), NewGenreProcessor(MetadataConfigFromApp(&cfg.Metadata), nil), NewWordProcessor(MetadataConfigFromApp(&cfg.Metadata), nil), ar)

	require.NotNil(t, agg)
	// Verify the alias resolver has the cache data
	assert.NotNil(t, agg.aliasResolver)
}

// TestNew_InjectedTemplateEngine verifies custom template engine injection
func TestNew_InjectedTemplateEngine(t *testing.T) {
	cfg := createTestConfig()
	mockEngine := template.NewEngine()

	aggCfg := testConfigFromAppConfig(cfg)
	aggCfg.TemplateEngine = mockEngine
	agg := New(aggCfg, NewGenreProcessor(aggCfg.Metadata, nil), NewWordProcessor(aggCfg.Metadata, nil), NewAliasResolver(aggCfg.Metadata, nil))

	require.NotNil(t, agg)
	assert.Equal(t, mockEngine, agg.templateEngine, "aggregator should use injected template engine")
}

// TestNew_InjectedRepositories verifies repository injection without loading
func TestNew_InjectedRepositories(t *testing.T) {
	cfg := createTestConfig()

	// Create in-memory database for repositories
	dbCfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  ":memory:",
		},
		Logging: config.LoggingConfig{
			Level: "error",
		},
	}
	db, err := database.New(&database.Config{Type: dbCfg.Database.Type, DSN: dbCfg.Database.DSN, LogLevel: dbCfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	genreRepo := database.NewGenreReplacementRepository(db)
	actressRepo := database.NewActressAliasRepository(db)

	agg := newAggregatorWithRepos(testConfigFromAppConfig(cfg), genreRepo, database.NewWordReplacementRepository(db), actressRepo)

	require.NotNil(t, agg)
	assert.NotNil(t, agg.genreProcessor, "genre processor should be set")
	assert.NotNil(t, agg.aliasResolver, "alias resolver should be set")
}

// Helper function to create a minimal test config
func createTestConfig() *config.Config {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev", "dmm"}
	// Ensure Overrides map is initialized before accessing
	if cfg.Scrapers.Overrides == nil {
		cfg.Scrapers.Overrides = make(map[string]*models.ScraperSettings)
	}
	// Initialize scraper override entries directly since scrapers aren't registered in tests
	cfg.Scrapers.Overrides["r18dev"] = &models.ScraperSettings{Enabled: true}
	cfg.Scrapers.Overrides["dmm"] = &models.ScraperSettings{Enabled: true}
	return cfg
}

// TestAggregateWithPriority_EmptyResults tests error handling with empty results
func TestAggregateWithPriority_EmptyResults(t *testing.T) {
	cfg := &config.Config{}
	agg := newAggregatorNoDB(testConfigFromAppConfig(cfg))

	results := []*models.ScraperResult{}
	customPriority := []string{"r18dev", "dmm"}

	movie, _, err := agg.AggregateWithPriority(results, customPriority)
	assert.Error(t, err)
	assert.Nil(t, movie)
	assert.Contains(t, err.Error(), "no scraper results to aggregate")
}

func TestAliasResolver_ResolvesMononymRomanizedActresses(t *testing.T) {
	cfg := &MetadataConfig{
		ActressDatabase: actressDatabaseConfigView{
			Enabled:      true,
			ConvertAlias: true,
		},
	}
	resolver := NewAliasResolver(cfg, nil)
	resolver.cache[models.NormalizeActressNameKey("RION")] = "Anzai Rara"
	resolver.cache[models.NormalizeActressNameKey("JULIA")] = "JULIA_CANON"

	a1 := &models.Actress{FirstName: "RION"}
	resolver.Resolve(a1)
	assert.Equal(t, "Anzai", a1.LastName)
	assert.Equal(t, "Rara", a1.FirstName)
	assert.Equal(t, "Anzai Rara", resolver.CanonicalName("", "RION", ""))

	a2 := &models.Actress{LastName: "JULIA"}
	resolver.Resolve(a2)
	assert.Equal(t, "JULIA_CANON", a2.JapaneseName)
	assert.Equal(t, "JULIA_CANON", resolver.CanonicalName("", "", "JULIA"))
}

func TestConfigFromAppConfig_NilInput(t *testing.T) {
	result := ConfigFromAppConfig(nil)
	assert.Nil(t, result)
}

// --- New() with nil Config returns nil (line 104-106) ---

func TestNew_NilConfigReturnsNil(t *testing.T) {
	result := New(nil, nil, nil, nil)
	assert.Nil(t, result, "New with nil config should return nil")
}

// --- isUnknownActress: JapaneseName matches unknownText (line 281-283) ---

// --- buildTranslations: explicit translation merge with Title and OriginalTitle (lines 30-35) ---

// --- buildTranslations: legacy merge with Title into existing (line 117-119) ---

// --- validateRequiredFieldsScraped: label field (line 45-48) ---

func TestValidateRequiredFieldsScraped_LabelMissing(t *testing.T) {
	movie := &models.Movie{Label: ""}
	err := validateRequiredFieldsScraped(movie, []string{"label"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Label")
}

// --- NewAliasResolver with nil cfg returns nil (line 37-39) ---

// --- NewGenreProcessor with nil cfg returns nil (line 47-49) ---

// --- genre_processor: auto-add with non-duplicate error (lines 101-104) ---

func TestGenreProcessor_ApplyReplacement_AutoAddNonDuplicateError(t *testing.T) {
	mockRepo := &mockGenreLookupRepo{
		replacements: map[string]string{},
		createErr:    errors.New("some db error"), // Not ErrDuplicateKey
	}
	cfg := &MetadataConfig{
		GenreReplacement: genreReplacementConfigView{
			Enabled: true,
			AutoAdd: true,
		},
	}
	gp := NewGenreProcessor(cfg, mockRepo)

	// Genre not in cache → triggers auto-add → Create returns non-duplicate error
	result := gp.applyReplacement("NewGenre")
	assert.Equal(t, "NewGenre", result, "identity mapping should still be returned even if Create fails")
}

// --- NewWordProcessor with nil cfg returns nil (line 61-63) ---

func TestAggregator_ReloadReplacementCaches_NilReceiver(t *testing.T) {
	var a *Aggregator
	a.ReloadReplacementCaches(context.Background()) // should not panic
}

// aggregator.go – New() with nil TemplateEngine (line 104-106)
// ---------------------------------------------------------------------------

func TestIsUnknownActress_LastNameMatch(t *testing.T) {
	// When nameKey doesn't match but LastName alone does.
	// Example: FirstName is set, so nameKey = "yui unknown" (not just "unknown"),
	// but normalizeNameKey(LastName) = "unknown" → should still return true.
	info := models.ActressInfo{FirstName: "Yui", LastName: "Unknown"}
	nameKey := resolveNameKey(info.JapaneseName, info.FirstName, info.LastName)
	// nameKey = "yui unknown" which != "unknown", so the nameKey check fails
	// but normalizeNameKey(LastName) = "unknown" matches
	assert.True(t, isUnknownActress(info, nameKey, "unknown"), "LastName should match unknown text even when nameKey differs")
}

func TestActressMerger_SameDMMIDMergeFillFields(t *testing.T) {
	// When same DMMID from two sources, fill empty fields from lower priority
	merger := newActressMerger()
	sources := []actressSource{
		{
			Source: "r18dev",
			Actresses: []models.ActressInfo{
				{
					DMMID:    12345,
					ThumbURL: "https://r18dev.example.com/thumb.jpg",
				},
			},
		},
		{
			Source: "dmm",
			Actresses: []models.ActressInfo{
				{
					DMMID:        12345,
					FirstName:    "Yui",
					LastName:     "Hatano",
					JapaneseName: "波多野結衣",
				},
			},
		},
	}
	opts := actressMergeOptions{
		Priority: []string{"r18dev", "dmm"},
	}

	actresses := merger.Merge(sources, opts)
	require.Len(t, actresses, 1)
	assert.Equal(t, 12345, actresses[0].DMMID)
	assert.Equal(t, "Yui", actresses[0].FirstName, "should fill FirstName from dmm")
	assert.Equal(t, "Hatano", actresses[0].LastName, "should fill LastName from dmm")
	assert.Equal(t, "波多野結衣", actresses[0].JapaneseName, "should fill JapaneseName from dmm")
	assert.Equal(t, "https://r18dev.example.com/thumb.jpg", actresses[0].ThumbURL, "should keep ThumbURL from r18dev")
}

func TestValidateRequiredFieldsScraped_PlotAlias(t *testing.T) {
	movie := &models.Movie{Description: ""}
	err := validateRequiredFieldsScraped(movie, []string{"plot"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Description")
}

func TestValidateRequiredFieldsScraped_SetAlias(t *testing.T) {
	movie := &models.Movie{Series: ""}
	err := validateRequiredFieldsScraped(movie, []string{"set"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Series")
}

func TestValidateRequiredFieldsScraped_GenreAlias(t *testing.T) {
	movie := &models.Movie{Genres: nil}
	err := validateRequiredFieldsScraped(movie, []string{"genre"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Genres")
}

func TestAliasResolver_Resolve_NilActress(t *testing.T) {
	cfg := &MetadataConfig{
		ActressDatabase: actressDatabaseConfigView{
			Enabled:      true,
			ConvertAlias: true,
		},
	}
	ar := newAliasResolverWithCache(cfg, nil, map[string]string{
		"Yui Hatano": "Hatano Yui",
	})
	ar.Resolve(nil) // should not panic
}

func TestAliasResolver_Reload_NilReceiver(t *testing.T) {
	var ar *aliasResolver
	ar.Reload(context.Background()) // should not panic
}

func TestMetadataConfigFromApp_NilInput(t *testing.T) {
	result := MetadataConfigFromApp(nil)
	assert.Nil(t, result)
}

func TestGenreProcessor_IsIgnored_NilReceiver(t *testing.T) {
	var gp *genreProcessor
	assert.False(t, gp.isIgnored("anything"), "nil genreProcessor should not ignore anything")
}

func TestGenreProcessor_Reload_NilReceiver(t *testing.T) {
	var gp *genreProcessor
	gp.Reload(context.Background()) // should not panic
}

func TestGetFieldPriorityFromConfig_NilCfg(t *testing.T) {
	result := getFieldPriorityFromConfig(nil, "Title")
	assert.Nil(t, result)
}

func TestToSnakeCase_ConsecutiveUppercase(t *testing.T) {
	// "HTMLParser" → "html_parser"
	assert.Equal(t, "html_parser", toSnakeCase("HTMLParser"))
}

func TestWordProcessor_Reload_NilReceiver(t *testing.T) {
	var wp *wordProcessor
	wp.Reload(context.Background()) // should not panic
}

type mockGenreLookupRepo struct {
	replacements map[string]string
	createErr    error
}

func (m *mockGenreLookupRepo) GetReplacementMap(_ context.Context) (map[string]string, error) {
	return m.replacements, nil
}

func (m *mockGenreLookupRepo) Create(_ context.Context, replacement *models.GenreReplacement) error {
	if m.replacements == nil {
		m.replacements = make(map[string]string)
	}
	m.replacements[replacement.Original] = replacement.Replacement
	return m.createErr
}

// TestIsUnknownActress_JapaneseNameMatches_NameKeyDiffers covers the
// NormalizeActressNameKey(info.JapaneseName) == unknownText branch: nameKey is
// set to a DIFFERENT value so the earlier nameKey == unknownText check is false,
// forcing the JapaneseName match path to return true.
func TestIsUnknownActress_JapaneseNameMatches_NameKeyDiffers(t *testing.T) {
	info := models.ActressInfo{JapaneseName: "未知の女優"}
	assert.True(t, isUnknownActress(info, "different", "未知の女優"),
		"JapaneseName matching unknownText must return true even when nameKey differs")
}

func outputIntegrityDatabase(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "metadata.db")})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func TestAggregateLiteralReplacementPreservesLeadingLatin(t *testing.T) {
	db := outputIntegrityDatabase(t)
	repo := database.NewWordReplacementRepository(db)
	require.NoError(t, repo.Create(context.Background(), &models.WordReplacement{
		Original: "X***", Replacement: "Replacement", MatchMode: models.MatchModeLiteral,
	}))
	cfg := ConfigFromAppConfig(&config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{
			WordReplacement: config.WordReplacementConfig{Enabled: true},
		},
	})
	agg := New(cfg, nil, NewWordProcessor(cfg.Metadata, repo), nil)
	input := &models.ScraperResult{
		Source: "r18dev", Language: "en", ID: "IPX-001",
		Title: "preX*** X*** éX*** 日X***",
	}
	original := input.Clone()

	movie, result, err := agg.Aggregate([]*models.ScraperResult{input})
	require.NoError(t, err)
	require.NotNil(t, movie)
	require.NotNil(t, result)
	// Reject both ASCII and multibyte Latin prefixes, but keep scanning so
	// standalone tokens and tokens immediately after CJK text still replace.
	require.Equal(t, "preX*** Replacement éX*** 日Replacement", movie.Title)
	require.Equal(t, "r18dev", result.FieldSources["title"])
	require.Equal(t, original, input, "replacement must not rewrite the retained scraper evidence")
}

func TestAggregateRatingDiagnosticSurvivesFallback(t *testing.T) {
	for _, entrypoint := range []string{"Aggregate", "AggregateWithPriority"} {
		for _, tc := range []struct {
			name                string
			preferred, fallback models.Rating
			wantScore           float64
			wantVotes           int
			wantSource          string
			wantRejected        []string
		}{
			{
				name:      "invalid preferred uses valid fallback",
				preferred: models.Rating{Score: 85, Votes: 100}, fallback: models.Rating{Score: 7.5, Votes: 200},
				wantScore: 7.5, wantVotes: 200, wantSource: "dmm", wantRejected: []string{"r18dev(85.00)"},
			},
			{
				name:      "all invalid leaves rating and provenance absent",
				preferred: models.Rating{Score: 85, Votes: 100}, fallback: models.Rating{Score: 50, Votes: 200},
				wantRejected: []string{"r18dev(85.00)", "dmm(50.00)"},
			},
			{
				name:      "all valid uses preferred without warning",
				preferred: models.Rating{Score: 6, Votes: 100}, fallback: models.Rating{Score: 7.5, Votes: 200},
				wantScore: 6, wantVotes: 100, wantSource: "r18dev",
			},
			{
				name:      "votes-only preferred uses scored fallback",
				preferred: models.Rating{Score: 0, Votes: 12}, fallback: models.Rating{Score: 8.4, Votes: 200},
				wantScore: 8.4, wantVotes: 200, wantSource: "dmm",
			},
			{
				name:      "votes without any score leaves rating absent",
				preferred: models.Rating{Score: 0, Votes: 12}, fallback: models.Rating{Score: 0, Votes: 30},
			},
		} {
			t.Run(entrypoint+"/"+tc.name, func(t *testing.T) {
				priority := []string{"r18dev", "dmm"}
				configuredPriority := priority
				if entrypoint == "AggregateWithPriority" {
					// The caller's override must win over the configured global order.
					configuredPriority = []string{"dmm", "r18dev"}
				}
				cfg := ConfigFromAppConfig(&config.Config{
					Scrapers: config.ScrapersConfig{Priority: configuredPriority},
				})
				agg := New(cfg, nil, nil, nil)
				// Input order must not decide which source supplies the rating.
				inputs := []*models.ScraperResult{
					{Source: "dmm", Language: "ja", ID: "IPX-001", Title: "Fallback", Rating: &tc.fallback},
					{Source: "r18dev", Language: "en", ID: "IPX-001", Title: "Preferred", Rating: &tc.preferred},
				}
				originals := []*models.ScraperResult{inputs[0].Clone(), inputs[1].Clone()}
				var movie *models.Movie
				var result *AggregateResult
				var err error
				if entrypoint == "Aggregate" {
					movie, result, err = agg.Aggregate(inputs)
				} else {
					movie, result, err = agg.AggregateWithPriority(inputs, priority)
				}
				require.NoError(t, err)
				require.NotNil(t, movie)
				require.NotNil(t, result)
				require.Equal(t, tc.wantScore, movie.RatingScore)
				require.Equal(t, tc.wantVotes, movie.RatingVotes)
				for _, field := range []string{"rating_score", "rating_votes"} {
					if tc.wantSource == "" {
						require.NotContains(t, result.FieldSources, field)
					} else {
						require.Equal(t, tc.wantSource, result.FieldSources[field])
					}
				}
				if len(tc.wantRejected) == 0 {
					require.Empty(t, movie.RatingWarning)
				} else {
					for _, rejected := range tc.wantRejected {
						require.Contains(t, movie.RatingWarning, rejected)
					}
					if tc.wantSource != "" {
						require.NotContains(t, movie.RatingWarning, tc.wantSource, "accepted source must not be reported as rejected")
					}
				}
				require.Equal(t, originals, inputs, "rating selection must not sanitize the original scraper evidence")
			})
		}
	}
}

func TestAggregateAliasCacheSurvivesCanceledReload(t *testing.T) {
	db := outputIntegrityDatabase(t)
	repo := database.NewActressAliasRepository(db)
	require.NoError(t, repo.Create(context.Background(), &models.ActressAlias{
		AliasName: "旧名花子", CanonicalName: "正名花子",
	}))
	cfg := ConfigFromAppConfig(&config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{
			ActressDatabase: config.ActressDatabaseConfig{Enabled: true, ConvertAlias: true},
		},
	})
	agg := New(cfg, nil, nil, NewAliasResolver(cfg.Metadata, repo))
	assertNames := func(want []string) {
		t.Helper()
		// Fresh inputs prevent a prior aggregation's output from hiding a lost
		// cache entry or an accidental mutation of scraper evidence.
		input := &models.ScraperResult{
			Source: "r18dev", Language: "ja", ID: "IPX-001", Title: "Alias cache",
			Actresses: []models.ActressInfo{{JapaneseName: "旧名花子"}, {JapaneseName: "旧名葵"}},
		}
		original := input.Clone()
		movie, _, err := agg.Aggregate([]*models.ScraperResult{input})
		require.NoError(t, err)
		require.NotNil(t, movie)
		names := make([]string, len(movie.Actresses))
		for i, actress := range movie.Actresses {
			names[i] = actress.JapaneseName
		}
		require.ElementsMatch(t, want, names)
		require.Equal(t, original, input)
	}
	assertNames([]string{"正名花子", "旧名葵"})

	// Add a distinct alias through the real repository; do not reassign an
	// existing alias's canonical owner or tamper with the resolver's cache.
	require.NoError(t, repo.Create(context.Background(), &models.ActressAlias{
		AliasName: "旧名葵", CanonicalName: "正名葵",
	}))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	agg.ReloadReplacementCaches(canceled)
	assertNames([]string{"正名花子", "旧名葵"})

	agg.ReloadReplacementCaches(context.Background())
	assertNames([]string{"正名花子", "正名葵"})
}

func TestIsUnknownActress(t *testing.T) {
	tests := []struct {
		name        string
		info        models.ActressInfo
		unknownText string
		want        bool
	}{
		{"first name unknown", models.ActressInfo{FirstName: "Unknown"}, "unknown", true},
		{"japanese name unknown", models.ActressInfo{JapaneseName: "Unknown"}, "unknown", true},
		{"last name unknown", models.ActressInfo{LastName: "Unknown"}, "unknown", true},
		{"case insensitive", models.ActressInfo{FirstName: "UNKNOWN"}, "unknown", true},
		{"normal name", models.ActressInfo{JapaneseName: "テスト女優"}, "unknown", false},
		{"empty unknown text", models.ActressInfo{FirstName: "Unknown"}, "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nameKey := resolveNameKey(tc.info.JapaneseName, tc.info.FirstName, tc.info.LastName)
			got := isUnknownActress(tc.info, nameKey, tc.unknownText)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestResolvePrioritiesNilMetadataNoPanic verifies that a config with no
// Metadata block (MetadataConfigFromApp returns nil) does not panic during
// resolvePriorities, and that field priorities fall back to ScrapersPriority.
// Regression guard for the CodeRabbit finding on PR #51: resolvePriorities
// dereferenced a.cfg.Metadata without a nil check, which would panic for
// configs that rely only on ScrapersPriority.
func TestResolvePrioritiesNilMetadataNoPanic(t *testing.T) {
	cfg := &Config{
		Metadata:         nil, // no metadata block — MetadataConfigFromApp returns nil
		ScrapersPriority: []string{"dmm", "r18dev"},
	}

	// Before the fix, this panicked: a.cfg != nil was true but a.cfg.Metadata
	// was nil, so a.cfg.Metadata.Priority.GetFieldPriority(...) dereferenced nil.
	assert.NotPanics(t, func() {
		_ = newAggregatorNoDB(cfg) // New() calls resolvePriorities()
	})

	agg := newAggregatorNoDB(cfg)
	// Fields without a per-field override fall back to the global ScrapersPriority.
	assert.Equal(t, []string{"dmm", "r18dev"}, agg.resolvedPriorities["ID"])
	assert.Equal(t, []string{"dmm", "r18dev"}, agg.resolvedPriorities["Series"])
	assert.Equal(t, []string{"dmm", "r18dev"}, agg.resolvedPriorities["Actress"])
}

// TestGetFieldPriorityFromConfig_PerFieldOverride covers the non-empty per-field
// override branch (return fp) of getFieldPriorityFromConfig. The only in-tree
// caller (resolvePriorities) passes fieldKey="" for the global, so the
// per-field return path is otherwise unreachable — exercise it directly.
func TestGetFieldPriorityFromConfig_PerFieldOverride(t *testing.T) {
	cfg := &Config{
		Metadata: &MetadataConfig{
			Priority: config.PriorityConfig{
				Priority: []string{"dmm", "r18dev"}, // global
				Fields: map[string][]string{
					"title": {"r18dev", "libredmm"}, // non-empty per-field override
				},
			},
		},
	}

	// A present non-empty per-field override is returned verbatim (exclusive).
	got := getFieldPriorityFromConfig(cfg, "title")
	assert.Equal(t, []string{"r18dev", "libredmm"}, got)

	// A field with NO override falls through to the global Priority list.
	gotGlobal := getFieldPriorityFromConfig(cfg, "series")
	assert.Equal(t, []string{"dmm", "r18dev"}, gotGlobal)
}

func TestFieldSourcesInvariant_AggregationOutputMatchesProvenanceKeys(t *testing.T) {
	expectedFieldSourceKeys := map[string]struct{}{
		"id":                 {},
		"content_id":         {},
		"title":              {},
		"display_title":      {},
		"original_title":     {},
		"description":        {},
		"director":           {},
		"maker":              {},
		"label":              {},
		"series":             {},
		"poster_url":         {},
		"cover_url":          {},
		"trailer_url":        {},
		"runtime":            {},
		"release_date":       {},
		"rating_score":       {},
		"rating_votes":       {},
		"actresses":          {},
		"genres":             {},
		"screenshot_urls":    {},
		"should_crop_poster": {},
	}

	agg, results := newAggregatorWithFullResults(t)
	movie, aggResult, err := agg.Aggregate(results)
	require.NoError(t, err)
	require.NotNil(t, movie)

	fieldSources := aggResult.FieldSources
	require.NotNil(t, fieldSources, "AggregateResult.FieldSources should not be nil after aggregation")

	actualKeys := make(map[string]struct{}, len(fieldSources))
	for k := range fieldSources {
		actualKeys[k] = struct{}{}
	}

	missingInActual := make([]string, 0)
	for k := range expectedFieldSourceKeys {
		if _, exists := actualKeys[k]; !exists {
			missingInActual = append(missingInActual, k)
		}
	}

	unexpectedInActual := make([]string, 0)
	for k := range actualKeys {
		if _, exists := expectedFieldSourceKeys[k]; !exists {
			unexpectedInActual = append(unexpectedInActual, k)
		}
	}

	assert.Empty(t, missingInActual, "provenance is missing keys that the aggregation produces; add them to aggregateWithPriority")
	assert.Empty(t, unexpectedInActual, "provenance has unexpected keys not in the expected set; update this test or the aggregation")
}

func TestFieldSourcesInvariant_NFOMetadataFieldsCoveredByProvenance(t *testing.T) {
	nfoFieldToProvenanceKey := map[string]string{
		"ID": "id", "ContentID": "content_id", "Title": "title",
		"DisplayTitle": "display_title", "OriginalTitle": "original_title",
		"Description": "description", "Director": "director",
		"Maker": "maker", "Label": "label", "Series": "series",
		"PosterURL": "poster_url", "CoverURL": "cover_url",
		"TrailerURL": "trailer_url", "Runtime": "runtime",
		"ReleaseDate": "release_date", "RatingScore": "rating_score",
		"RatingVotes": "rating_votes", "Actresses": "actresses",
		"Genres": "genres", "Screenshots": "screenshot_urls",
		"ShouldCropPoster": "should_crop_poster",
	}

	expectedFieldSourceKeys := map[string]struct{}{
		"id": {}, "content_id": {}, "title": {}, "display_title": {},
		"original_title": {}, "description": {}, "director": {},
		"maker": {}, "label": {}, "series": {}, "poster_url": {},
		"cover_url": {}, "trailer_url": {}, "runtime": {},
		"release_date": {}, "rating_score": {}, "rating_votes": {},
		"actresses": {}, "genres": {}, "screenshot_urls": {},
		"should_crop_poster": {},
	}

	uncovered := make([]string, 0)
	for nfoField, provKey := range nfoFieldToProvenanceKey {
		if _, exists := expectedFieldSourceKeys[provKey]; !exists {
			uncovered = append(uncovered, nfoField)
		}
	}
	assert.Empty(t, uncovered, "NFO metadata fields not covered by provenance keys; add missing provenance tracking in aggregateWithPriority")
}

func newAggregatorWithFullResults(t *testing.T) (*Aggregator, []*models.ScraperResult) {
	t.Helper()
	cfg := &config.Config{
		Scrapers: config.ScrapersConfig{
			Priority: []string{"src1"},
		},
	}
	agg := newAggregatorNoDB(testConfigFromAppConfig(cfg))
	require.NotNil(t, agg)

	releaseDate := time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC)
	results := []*models.ScraperResult{
		{
			Source: "src1", ID: "MOV-001", ContentID: "mov001", Title: "Test Movie",
			OriginalTitle: "オリジナル", Description: "A test", Director: "Dir",
			Maker: "Test Studio", Label: "LBL", Series: "SRS", Runtime: 120,
			ReleaseDate:      &releaseDate,
			Rating:           &models.Rating{Score: 8.5, Votes: 100},
			PosterURL:        "https://example.com/poster.jpg",
			CoverURL:         "https://example.com/cover.jpg",
			TrailerURL:       "https://example.com/trailer.mp4",
			Actresses:        []models.ActressInfo{{DMMID: 1, JapaneseName: "Test"}},
			Genres:           []string{"Genre1"},
			ScreenshotURL:    []string{"https://example.com/screen1.jpg"},
			ShouldCropPoster: true,
		},
	}
	return agg, results
}

func TestReloadReplacementCaches_WithAllSubModules(t *testing.T) {
	cfg := &Config{
		TemplateEngine: template.NewEngine(),
		Metadata:       &MetadataConfig{},
	}
	gp := NewGenreProcessor(cfg.Metadata, nil)
	wp := NewWordProcessor(cfg.Metadata, nil)
	ar := NewAliasResolver(cfg.Metadata, nil)

	agg := New(cfg, gp, wp, ar)
	require.NotNil(t, agg)

	agg.ReloadReplacementCaches(context.Background())
}

// TestFoldRemasterDisplayID pins the display-ID fold to the matcher's
// canonical spelling (PR #257 structural fix 8 / contract decision 1):
// every marker-bearing display id a scraper returns — separated, compact,
// suffix-carrying, t28, AI, cid-shaped — canonicalizes to the same
// SERIES-NUMBER[SUFFIX][MARKER] spelling the matcher produces for the
// equivalent filename, so the aggregated movie shares the matched
// release's database/organized identity. Marker-free ids and
// marker-bearing strings the matcher itself rejects pass through
// unchanged.
//
// The compact-spelling pins changed DELIBERATELY with this decision: the
// fold previously folded only the marker (RCT156HD -> RCT156H, DV899AI ->
// DV899AI, RCT156H -> RCT156H), leaving the aggregated movie keyed apart
// from the matched RCT-156H / DV-899AI releases. Lowercase spellings now
// canonicalize to the matcher's uppercase output (rct-156-h -> RCT-156H)
// and cid-shaped marker-bearing spellings keep the matcher's tier-2 raw
// canonical (1rct00156hd -> 1RCT00156HD) instead of a locally folded
// spelling no pipeline tier produces.
func TestFoldRemasterDisplayID(t *testing.T) {
	cases := map[string]string{
		// Separated spellings fold marker and separator alike; JavDB
		// preserves the detail page's single-letter H spelling verbatim, so
		// the lone H folds like -HD.
		"RCT-156-HD": "RCT-156H",
		"RCT-156_HD": "RCT-156H",
		"RCT-156 HD": "RCT-156H",
		"RCT-156-H":  "RCT-156H",
		"RCT-156_H":  "RCT-156H",
		"RCT-156 H":  "RCT-156H",
		"rct-156-h":  "RCT-156H",
		"RCT-156H":   "RCT-156H", // already canonical — idempotent
		"DV-818-AI":  "DV-818AI",
		"DV-899-AI":  "DV-899AI",
		"DV.818.AI":  "DV-818AI",

		// Compact spellings fold the series-number separator too (the pin
		// change this decision approves): the matcher hyphenates them, so
		// the fold emits the hyphenated canonical.
		"RCT156H":    "RCT-156H",
		"RCT156HD":   "RCT-156H",
		"rct156hd":   "RCT-156H",
		"RCT156AI":   "RCT-156AI",
		"DV818AI":    "DV-818AI",
		"DV899AI":    "DV-899AI",
		"dv899ai":    "DV-899AI",
		"RCT.156.HD": "RCT-156H",
		"RCT_156_HD": "RCT-156H",
		"RCT 156 HD": "RCT-156H",
		"RCT_156H":   "RCT-156H",
		// Zero-padded numbers stay verbatim — the matcher's canonical keeps
		// the padding on display spellings.
		"RCT.00156.HD": "RCT-00156H",

		// The E/Z catalog suffix fuses to the number in the canonical
		// spelling, whatever separators surround it.
		"RCT-156-Z-H":  "RCT-156ZH",
		"RCT-156-ZH":   "RCT-156ZH",
		"RCT-156Z-HD":  "RCT-156ZH",
		"RCT-156-ZHD":  "RCT-156ZH",
		"RCT.156.Z.HD": "RCT-156ZH",
		"RCT_156_Z_HD": "RCT-156ZH",
		"RCT 156 Z HD": "RCT-156ZH",
		"RCT-156ZH":    "RCT-156ZH", // already canonical — idempotent
		"RCT156ZH":     "RCT-156ZH",
		"RCT-156-Z-AI": "RCT-156ZAI",

		// t28 convention: separator-pinned spellings stay T28-NUM, the
		// prefix-free compact three-digit tail reads as the T-series release
		// T-28xxx, and a four-digit tail rides the matcher's 6-digit T-series
		// grammar.
		"T28-123-HD": "T28-123H",
		"T28.123.HD": "T28-123H",
		"T28-123H":   "T28-123H", // already canonical — idempotent
		"T28123H":    "T-28123H",
		"t28123h":    "T-28123H",
		"T28123HD":   "T-28123H",
		"T28123AI":   "T-28123AI",
		"T2812H":     "T28-12H",
		"T281234H":   "T-281234H",
		"T-28123-HD": "T-28123H",
		"T-28123H":   "T-28123H", // already canonical — idempotent

		// Cid-shaped marker-bearing spellings keep the matcher's tier-2 raw
		// canonical (uppercase, marker unfused) — the spelling the file
		// pipeline produces for the same text.
		"1rct00156h":  "1RCT00156H",
		"1rct00156hd": "1RCT00156HD",
		"dv00899ai":   "DV00899AI",
		"abc01234h":   "ABC01234H",
		// The short-prefix family keeps its raw spelling.
		"AC3640H": "AC3640H",

		// Marker-bearing strings the matcher itself rejects keep their
		// verbatim spelling: the prose word-year matches no release, and a
		// quality phrase is not an id (the old fold mangled 1080P-HD into
		// 1080P-H).
		"vacation2024hd": "vacation2024hd",
		"1080P-HD":       "1080P-HD",
		"1080H":          "1080H",
		// Display-cased word-years keep the matcher's tier-2 raw canonical.
		"BIRTHDAY2024HD": "BIRTHDAY2024HD",

		// Stacked markers keep the FIRST marker, like the matcher.
		"RCT-156-HD-AI": "RCT-156H",
		"DV-818-AI-HD":  "DV-818AI",

		// Marker-free ids pass through unchanged.
		"RCT-156":    "RCT-156",
		"IPX-535":    "IPX-535",
		"IPX-00535Z": "IPX-00535Z",
		"MIDV123":    "MIDV123",
		"IPX535":     "IPX535",
		"ABCHD":      "ABCHD", // marker glued to a series word is ambiguous
		"HD-123":     "HD-123",
		"53dv899":    "53dv899",

		// Leading/trailing whitespace: folded when a marker tail is
		// recognized, verbatim otherwise.
		" RCT-156-HD ": "RCT-156H",
		" IPX-535 ":    " IPX-535 ",
	}
	for in, want := range cases {
		assert.Equal(t, want, foldRemasterDisplayID(in), in)
	}
}

func TestSourceMetadataUsesTitlePriorityConsistently(t *testing.T) {
	for _, titlePriority := range [][]string{{"b"}, {"missing", "b"}, {"missing"}, {}} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v/reverse=%v", titlePriority, reverse), func(t *testing.T) {
				agg := New(&Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{Priority: []string{"a", "b"}, Fields: map[string][]string{"title": titlePriority}}}}, nil, nil, nil)
				a := &models.ScraperResult{Source: "a", Title: "a title", SourceURL: "https://example.invalid/a"}
				b := &models.ScraperResult{Source: "b", Title: "b title", SourceURL: "https://example.invalid/b"}
				results := []*models.ScraperResult{a, b}
				if reverse {
					results = []*models.ScraperResult{b, a}
				}
				normal, _, err := agg.Aggregate(results)
				require.NoError(t, err)
				custom, _, err := agg.AggregateWithPriority(results, []string{"a", "b"})
				require.NoError(t, err)
				want := b
				if len(titlePriority) == 0 {
					want = a
				} else if len(titlePriority) == 1 && titlePriority[0] == "missing" {
					want = results[0]
				}
				require.Equal(t, want.Source, normal.SourceName)
				require.Equal(t, want.SourceURL, normal.SourceURL)
				require.Equal(t, normal.SourceName, custom.SourceName)
				require.Equal(t, normal.SourceURL, custom.SourceURL)
			})
		}
	}
}

func TestTranslationPriorityExcludesEachField(t *testing.T) {
	for _, field := range []struct{ key, name string }{{"title", "Title"}, {"original_title", "OriginalTitle"}, {"description", "Description"}, {"director", "Director"}, {"maker", "Maker"}, {"label", "Label"}, {"series", "Series"}} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/explicit=%v", field.key, explicit), func(t *testing.T) {
				agg := New(&Config{Metadata: &MetadataConfig{Priority: config.PriorityConfig{Priority: []string{"a"}, Fields: map[string][]string{field.key: {"missing"}}}}}, nil, nil, nil)
				r := &models.ScraperResult{Source: "a", Language: "ja", Title: "title", OriginalTitle: "original", Description: "description", Director: "director", Maker: "maker", Label: "label", Series: "series"}
				if explicit {
					r.Translations = []models.MovieTranslation{{Language: "ja", Title: "title", OriginalTitle: "original", Description: "description", Director: "director", Maker: "maker", Label: "label", Series: "series"}}
					r.Language = ""
				}
				movie, _, err := agg.Aggregate([]*models.ScraperResult{r})
				require.NoError(t, err)
				require.Len(t, movie.Translations, 1)
				require.Empty(t, reflect.ValueOf(movie.Translations[0]).FieldByName(field.name).String())
				require.Empty(t, reflect.ValueOf(*movie).FieldByName(field.name).String())
			})
		}
	}
}
