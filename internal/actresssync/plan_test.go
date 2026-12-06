package actresssync_test

import (
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)

func options() actresssync.Options {
	return actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 20}
}

func TestValidateSelectionAdmission(t *testing.T) {
	for _, ids := range [][]uint{nil, {0}, {1, 1}, make([]uint, 501)} {
		require.Error(t, options().ValidateSelection(ids))
	}
	for _, o := range []actresssync.Options{{}, {Now: now, MaxAge: -1, MaxActors: 1}, {Now: now, MaxAge: 1, MaxActors: 501}, {Now: now, MaxAge: 1, MaxActors: 1}} {
		require.Error(t, o.ValidateSelection([]uint{1, 2}))
	}
}

func TestSelectionExactBudgets(t *testing.T) {
	ids := make([]uint, actresssync.MaxSelection)
	for i := range ids {
		ids[i] = uint(i + 1)
	}
	o := options()
	o.MaxActors = actresssync.MaxSelection
	require.NoError(t, o.ValidateSelection(ids))
	require.Error(t, o.ValidateSelection(append(ids, 501)))
	o.MaxActors = 1
	require.NoError(t, o.ValidateSelection([]uint{1}))
	require.Error(t, o.ValidateSelection([]uint{1, 2}))
}
