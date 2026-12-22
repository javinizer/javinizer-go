package file

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestAutocompleteUnreadableDirectoryReturnsError(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0111))
	t.Cleanup(func() { require.NoError(t, os.Chmod(root, 0700)) })
	if _, err := os.ReadDir(root); !os.IsPermission(err) {
		t.Skip("host does not enforce directory read permissions")
	}
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	payload, err := json.Marshal(contracts.PathAutocompleteRequest{Path: root + string(os.PathSeparator)})
	require.NoError(t, err)
	router := newTestRouter(http.MethodPost, "/autocomplete", autocompletePath(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))
	rec := performJSONRequest(router, http.MethodPost, "/autocomplete", strings.NewReader(string(payload)))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), `"suggestions":`, "permission failure must not masquerade as an empty directory")
}

func TestHomeDirectoryComparisonHandlesMissingPaths(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "missing-home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	require.True(t, isHomeDirectory(home))
	require.False(t, isHomeDirectory(filepath.Join(root, "other-missing-path")))
}
