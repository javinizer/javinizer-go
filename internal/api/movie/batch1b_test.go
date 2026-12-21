package movie

import (
	"context"
	"errors"
	"net/http"
	"testing"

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
	movieDeps := NewMovieDeps(&findByIDErrorRepo{err: errors.New("sqlite disk I/O error")})
	router := newTestRouter(http.MethodGet, "/movies/:id", getMovie(movieDeps))

	w := performRequest(router, http.MethodGet, "/movies/IPX-535", nil)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}
