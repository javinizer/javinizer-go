package r18devdump

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestLatestSize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    int64
		wantErr string
	}{
		{"follows the redirect", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead || r.UserAgent() != config.DefaultUserAgent {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.URL.Path != "/dated.sql.gz" {
				http.Redirect(w, r, "/dated.sql.gz", http.StatusTemporaryRedirect)
				return
			}
			w.Header().Set("Content-Length", "281450544")
		}, 281450544, ""},
		{"blocked", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, 0, "status 403"},
		{"no size", func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush() }, 0, "did not report a size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withDumpServer(t, tc.handler)
			got, err := LatestSize(t.Context(), http.DefaultClient)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("unreachable or invalid endpoint", func(t *testing.T) {
		for _, url := range []string{"http://127.0.0.1:1", "://bad"} {
			t.Setenv("JAVINIZER_R18DEV_DUMP_URL", url)
			_, err := LatestSize(t.Context(), http.DefaultClient)
			require.Error(t, err, url)
		}
	})
}

func TestEstimateInstalledSize(t *testing.T) {
	const measured = 1_475_076_096 // sidecar built from the 281,450,544-byte dump of 2026-12-29
	assert.InEpsilon(t, measured, EstimateInstalledSize(281_450_544), 0.01)
}
