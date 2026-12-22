package timeout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTimeout(t *testing.T) {
	for _, tc := range []struct {
		key      string
		secs     int
		fallback time.Duration
		wantDur  time.Duration
		wantSrc  Source
	}{
		{"metadata.translation.timeout_seconds", 300, 60 * time.Second, 300 * time.Second, "config:metadata.translation.timeout_seconds"},
		{"metadata.translation.timeout_seconds", 0, 60 * time.Second, 60 * time.Second, "fallback:default-1m0s"},
		{"scrapers.timeout_seconds", -1, 30 * time.Second, 30 * time.Second, "fallback:default-30s"},
	} {
		got := FromConfig(tc.key, tc.secs, tc.fallback)
		assert.Equal(t, tc.wantDur, got.Duration)
		assert.Equal(t, tc.wantSrc, got.Source)
	}
	assert.Equal(t, Timeout{Duration: 2 * time.Second, Source: "explicit:caller"}, FromDuration(2*time.Second, "explicit:caller"))
	assert.Equal(t, "2m0s (config:scrapers.request_timeout_seconds)", FromConfig("scrapers.request_timeout_seconds", 120, 60*time.Second).String())
}
