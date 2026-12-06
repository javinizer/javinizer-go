package actress

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureCandidatePaginationRepo struct {
	database.ActressRepositoryInterface
	lastLimit  int
	lastOffset int
}

func (r *captureCandidatePaginationRepo) ListCandidates(_ context.Context, limit, offset int) ([]models.Actress, error) {
	r.lastLimit = limit
	r.lastOffset = offset
	return []models.Actress{}, nil
}

func (r *captureCandidatePaginationRepo) CountCandidates(_ context.Context) (int64, error) {
	return 0, nil
}

func TestListCandidates_PaginationValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name       string
		query      string
		wantLimit  int
		wantOffset int
	}{
		{name: "negative limit defaults to 50", query: "?limit=-1", wantLimit: 50, wantOffset: 0},
		{name: "zero limit defaults to 50", query: "?limit=0", wantLimit: 50, wantOffset: 0},
		{name: "oversized limit clamped to 500", query: "?limit=99999", wantLimit: 500, wantOffset: 0},
		{name: "negative offset clamped to 0", query: "?limit=25&offset=-10", wantLimit: 25, wantOffset: 0},
		{name: "valid pagination preserved", query: "?limit=100&offset=20", wantLimit: 100, wantOffset: 20},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &captureCandidatePaginationRepo{}
			deps := ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}
			router := gin.New()
			router.GET("/actresses/candidates", ListCandidates(deps))

			req := httptest.NewRequest(http.MethodGet, "/actresses/candidates"+tc.query, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, tc.wantLimit, repo.lastLimit)
			assert.Equal(t, tc.wantOffset, repo.lastOffset)
		})
	}
}

func TestCandidates_ZeroIDRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deps := ActressDeps{}
	router := gin.New()
	root := router.Group("/")
	RegisterRoutes(root, root, deps)

	paths := []struct {
		path string
		body string
	}{
		{path: "/actresses/collisions/0/resolve", body: `{"resolution":"keep_identity"}`},
		{path: "/actresses/credits/0/override", body: `{"override_name":"Test","user_override":true}`},
		{path: "/actresses/credits/0/suppress", body: `{"suppressed":true}`},
	}

	for _, tc := range paths {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}
