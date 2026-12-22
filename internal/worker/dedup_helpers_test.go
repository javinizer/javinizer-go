package worker

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/assert"
)

func TestDedupHelpers_EdgeCases(t *testing.T) {
	assert.Equal(t, "", effectiveFamilyMovieID(nil))
	assert.Equal(t, "", effectiveFamilyMovieID(&resultstore.MovieResult{}))
	assert.Equal(t, "ABC-123", effectiveFamilyMovieID(&resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{MovieID: " ABC-123 "},
	}))
	assert.Equal(t, "DEF-456", effectiveFamilyMovieID(&resultstore.MovieResult{
		Movie: &models.Movie{ID: " DEF-456 "},
	}))

	assert.Equal(t, "", extractTailNonce("nodot"))
	assert.Equal(t, "", extractTailNonce("one.dot"))
	assert.Equal(t, "a.b", extractTailNonce("prefix.a.b"))

	have, p, c, sc := capturePosterBaseline(nil, &models.Movie{})
	assert.False(t, have)
	assert.Empty(t, p)
	assert.Empty(t, c)
	assert.False(t, sc)
}
