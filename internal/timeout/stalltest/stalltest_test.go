package stalltest_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/timeout/stalltest"
	"github.com/stretchr/testify/require"
)

func TestStallServer(t *testing.T) {
	if testing.Short() {
		t.Skip("stall test")
	}
	for _, tc := range []struct {
		name    string
		stall   time.Duration
		budget  time.Duration
		wantErr bool
	}{
		{"survives stall", 100 * time.Millisecond, 500 * time.Millisecond, false},
		{"fails at deadline", 500 * time.Millisecond, 100 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := stalltest.New(tc.stall)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			start := time.Now()
			resp, err := (&http.Client{}).Do(req)
			if tc.wantErr {
				require.Error(t, err)
				require.Less(t, time.Since(start), tc.stall)
				return
			}
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.GreaterOrEqual(t, time.Since(start), tc.stall)
		})
	}
}
