package update

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckLatestVersionPreservesLookupFailure(t *testing.T) {
	cause := errors.New("release endpoint unavailable")
	checker := newGitHubCheckerWithBaseURL("fixture/repo", "https://releases.invalid")
	checker.envLookup = func(string) string { return "" }
	calls := 0
	checker.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "https://releases.invalid/repos/fixture/repo/releases/latest", req.URL.String())
		return nil, cause
	})}

	latest, err := checker.CheckLatestVersion(t.Context())

	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "failed to fetch releases")
	require.Nil(t, latest, "a failed lookup must not invent a release")
	require.Equal(t, 1, calls, "lookup failures must not trigger a release-list fallback")
}
