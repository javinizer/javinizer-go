package caribbeancom

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatch6_ParseReleaseDateSingleDigitMonthAndDay(t *testing.T) {
	want := time.Date(2024, 3, 5, 0, 0, 0, 0, time.UTC)
	for _, raw := range []string{"2024-3-5", "2024/3/5", "3-5-2024", "3/5/2024"} {
		got := parseReleaseDate(raw)
		require.NotNil(t, got, "raw=%q", raw)
		assert.Equal(t, want, *got, "raw=%q", raw)
	}
}
