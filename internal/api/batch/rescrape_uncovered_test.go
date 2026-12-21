package batch

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBulkRescrapeConstants_Uncovered(t *testing.T) {
	assert.Equal(t, 100, bulkRescrapeMaxMovies)
	assert.Equal(t, 5, bulkRescrapeWorkers)
}
