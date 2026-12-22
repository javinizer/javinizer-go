package token

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/database"
)

func setupHandlerTestDB(t *testing.T) (*database.ApiTokenRepository, *gorm.DB) {
	t.Helper()
	gormDB, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{})
	require.NoError(t, err)
	db := &database.DB{DB: gormDB}
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return database.NewApiTokenRepository(db), gormDB
}

func setupHandlerRouter(repo *database.ApiTokenRepository) *gin.Engine {
	r := gin.New()
	api := r.Group("/api/v1")
	RegisterRoutes(api, api, NewTokenService(repo))
	return r
}

func doTokenReq(router http.Handler, method, target string, body io.Reader, jsonCT bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	if jsonCT {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func TestRegisterRoutes(t *testing.T) {
	repo, _ := setupHandlerTestDB(t)
	routes := map[string]bool{}
	for _, r := range setupHandlerRouter(repo).Routes() {
		routes[r.Method+":"+r.Path] = true
	}
	for _, want := range []string{"GET:/api/v1/tokens", "POST:/api/v1/tokens", "DELETE:/api/v1/tokens/:id", "POST:/api/v1/tokens/:id/regenerate"} {
		assert.True(t, routes[want], want)
	}
}

func TestTokenCRUD(t *testing.T) {
	ctx := context.Background()
	t.Run("create", func(t *testing.T) {
		repo, _ := setupHandlerTestDB(t)
		router := setupHandlerRouter(repo)
		for _, tc := range []struct {
			name, body, wantName string
			wantCode             int
		}{
			{"returns token", `{"name":"handler-test"}`, "handler-test", 201},
			{"empty name", `{"name":""}`, "", 201},
			{"invalid json", "not json", "", 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := doTokenReq(router, "POST", "/api/v1/tokens", bytes.NewBufferString(tc.body), true)
				assert.Equal(t, tc.wantCode, w.Code)
				if tc.wantCode == 201 {
					resp := decode[tokenResponse](t, w)
					assert.Equal(t, tc.wantName, resp.Name)
					assert.NotEmpty(t, resp.ID)
					assert.True(t, len(resp.Token) > 3 && resp.Token[:3] == "jv_")
				}
			})
		}
	})

	t.Run("list", func(t *testing.T) {
		repo, _ := setupHandlerTestDB(t)
		router, svc := setupHandlerRouter(repo), NewTokenService(repo)
		empty := decode[tokenListResponse](t, doTokenReq(router, "GET", "/api/v1/tokens", nil, false))
		assert.Equal(t, 0, empty.Count)
		assert.Empty(t, empty.Tokens)
		for _, n := range []string{"list-a", "list-b"} {
			_, _, err := svc.Create(ctx, n)
			require.NoError(t, err)
		}
		resp := decode[tokenListResponse](t, doTokenReq(router, "GET", "/api/v1/tokens", nil, false))
		assert.Equal(t, 2, resp.Count)
		assert.Len(t, resp.Tokens, 2)
	})

	t.Run("revoke and regenerate", func(t *testing.T) {
		repo, _ := setupHandlerTestDB(t)
		tok, oldFull, err := NewTokenService(repo).Create(ctx, "regen-revoke")
		require.NoError(t, err)
		router := setupHandlerRouter(repo)
		assert.Equal(t, 404, doTokenReq(router, "DELETE", "/api/v1/tokens/nonexistent", nil, false).Code)
		assert.Equal(t, 404, doTokenReq(router, "POST", "/api/v1/tokens/nonexistent/regenerate", nil, false).Code)

		w := doTokenReq(router, "POST", "/api/v1/tokens/"+tok.ID+"/regenerate", nil, false)
		require.Equal(t, 200, w.Code)
		regen := decode[tokenResponse](t, w)
		assert.Equal(t, tok.ID, regen.ID)
		assert.NotEmpty(t, regen.Token)
		assert.NotEqual(t, oldFull, regen.Token)
		_, err = repo.FindByTokenHash(ctx, HashToken(oldFull))
		assert.Error(t, err)

		w = doTokenReq(router, "DELETE", "/api/v1/tokens/"+tok.ID, nil, false)
		require.Equal(t, 200, w.Code)
		assert.Equal(t, "token revoked", decode[map[string]any](t, w)["message"])
		found, err := repo.FindByID(ctx, tok.ID)
		require.NoError(t, err)
		assert.NotNil(t, found.RevokedAt)
	})
}

func TestTokenHandlers_ClosedDatabase(t *testing.T) {
	repo, db := setupHandlerTestDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	router := setupHandlerRouter(repo)

	for _, tc := range []struct {
		name, method, path, body string
		jsonCT                   bool
	}{
		{"create", "POST", "/api/v1/tokens", `{"name":"fail"}`, true},
		{"revoke", "DELETE", "/api/v1/tokens/some-id", "", false},
		{"regenerate", "POST", "/api/v1/tokens/some-id/regenerate", "", false},
		{"list", "GET", "/api/v1/tokens", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doTokenReq(router, tc.method, tc.path, bytes.NewBufferString(tc.body), tc.jsonCT)
			require.Equal(t, 500, rec.Code)
			if tc.name == "list" {
				require.NotContains(t, rec.Body.String(), "database is closed")
				require.NotContains(t, rec.Body.String(), `"tokens":`)
				require.JSONEq(t, `{"error":"internal server error"}`, rec.Body.String())
			}
		})
	}
}

func TestGenerateToken_PrefixMatchesHexSubstring(t *testing.T) {
	fullToken, prefix, err := GenerateToken()
	require.NoError(t, err)
	assert.Equal(t, fullToken[len(TokenPrefix):][:8], prefix)
}
