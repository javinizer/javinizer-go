package dmm

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExplicitZeroTimeoutIgnoresDefaultAndRetriesStayDisabled(t *testing.T) {
	var settings models.ScraperSettings
	require.NoError(t, json.Unmarshal([]byte(`{"timeout":0,"retry_count":0}`), &settings))
	settings.MergeDefaultsFrom(models.ScraperSettings{Timeout: 45, RetryCount: 3})
	s := newScraper(&settings, nil, models.FlareSolverrConfig{}, dmmOptions{})
	assert.Equal(t, 30*time.Second, s.client.GetClient().Timeout)
	assert.Zero(t, s.client.RetryCount)
}
