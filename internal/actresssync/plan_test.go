package actresssync_test

import (
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/stretchr/testify/require"
)

func TestValidateSelection(t *testing.T) {
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	valid := actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 20}
	require.NoError(t, valid.ValidateSelection([]uint{1}))
	for _, ids := range [][]uint{nil, {0}, {1, 1}, make([]uint, 501)} {
		require.Error(t, valid.ValidateSelection(ids))
	}
	for _, o := range []actresssync.Options{{}, {Now: now, MaxAge: -1, MaxActors: 1}, {Now: now, MaxAge: 1, MaxActors: 501}, {Now: now, MaxAge: 1, MaxActors: 1}} {
		require.Error(t, o.ValidateSelection([]uint{1, 2}))
	}
}
