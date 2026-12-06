package movie

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
)

type findByIDErrorRepo struct {
	database.MovieRepositoryInterface
	err error
}

func (r *findByIDErrorRepo) FindByID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, r.err
}

func TestGetMovie_DBErrorReturns500(t *testing.T) {
	gin.SetMode(gin.TestMode)

	movieDeps := NewMovieDeps(&findByIDErrorRepo{err: errors.New("sqlite disk I/O error")})
	router := gin.New()
	router.GET("/movies/:id", getMovie(movieDeps))

	req := httptest.NewRequest(http.MethodGet, "/movies/IPX-535", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}
