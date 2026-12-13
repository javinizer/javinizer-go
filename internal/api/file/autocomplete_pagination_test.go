package file

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
)

func TestAutocompletePagination(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	want := make([]contracts.PathAutocompleteSuggestion, 63)
	for i := range want {
		name := fmt.Sprintf("folder%02d", i)
		if i%2 == 1 {
			name = fmt.Sprintf("Folder%02d", i)
		}
		path := filepath.Join(root, name)
		require.NoError(t, os.Mkdir(path, 0700))
		want[i] = contracts.PathAutocompleteSuggestion{Name: name, Path: path, IsDir: true}
	}
	require.NoError(t, os.Mkdir(filepath.Join(root, "other"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "folder.txt"), nil, 0600))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	router := gin.New()
	router.POST("/autocomplete", autocompletePath(testkit.GetTestRuntime(newTestDepsFromConfig(cfg))))

	for _, tc := range []struct {
		name   string
		offset int
		limit  int
		page   []contracts.PathAutocompleteSuggestion
	}{
		{"default", 0, 0, want[:25]},
		{"capped", 25, 100, want[25:50]},
		{"last", 50, 25, want[50:]},
		{"negative", -1, 2, want[:2]},
		{"end", 63, 25, want[63:]},
		{"huge", math.MaxInt, 25, want[63:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(contracts.PathAutocompleteRequest{
				Path: filepath.Join(root, "fol"), Limit: tc.limit, Offset: tc.offset,
			})
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/autocomplete", bytes.NewReader(body)))
			require.Equal(t, http.StatusOK, rec.Code)
			var result contracts.PathAutocompleteResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
			require.Equal(t, 63, result.Total)
			require.Equal(t, tc.page, result.Suggestions)
		})
	}
}
