package actress

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestListCandidatesCountErrorPR260(t *testing.T) {
	repo := mocks.NewMockActressRepositoryInterface(t)
	repo.EXPECT().ListCandidates(mock.Anything, 7, 3).Return([]models.Actress{}, nil)
	repo.EXPECT().CountCandidates(mock.Anything).Return(int64(0), errors.New("count failed"))
	router := newTestRouter(http.MethodGet, "/candidates", ListCandidates(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))
	response := performRequest(router, http.MethodGet, "/candidates?limit=7&offset=3", nil)
	assert.Equal(t, http.StatusInternalServerError, response.Code)
}

func TestResolveCollisionRejectsUnknownResolutionPR260(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repos := db.Repositories()
	router := newTestRouter(http.MethodPost, "/collisions/:id/resolve", ResolveCollision(NewActressDeps(repos.ContentRepos, repos.TranslationRepos)))
	response := performJSONRequest(router, http.MethodPost, "/collisions/1/resolve", bytes.NewBufferString(`{"resolution":"unknown"}`))
	assert.Equal(t, http.StatusBadRequest, response.Code)
}

func TestPromoteCandidateRepositoryFailuresPR260(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*mocks.MockActressRepositoryInterface)
	}{
		{
			name: "promote",
			setup: func(repo *mocks.MockActressRepositoryInterface) {
				repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(&models.Actress{ID: 1, JapaneseName: "name"}, nil).Once()
				repo.EXPECT().PromoteCandidate(mock.Anything, uint(1), "", "", "name", "").Return(errors.New("promote failed"))
			},
		},
		{
			name: "refetch",
			setup: func(repo *mocks.MockActressRepositoryInterface) {
				repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(&models.Actress{ID: 1, JapaneseName: "name"}, nil).Once()
				repo.EXPECT().PromoteCandidate(mock.Anything, uint(1), "", "", "name", "").Return(nil)
				repo.EXPECT().FindByID(mock.Anything, uint(1)).Return(nil, errors.New("refetch failed")).Once()
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := mocks.NewMockActressRepositoryInterface(t)
			test.setup(repo)
			router := newTestRouter(http.MethodPost, "/candidates/:id/promote", PromoteCandidate(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))
			response := performJSONRequest(router, http.MethodPost, "/candidates/1/promote", bytes.NewBufferString(`{}`))
			assert.Equal(t, http.StatusInternalServerError, response.Code)
		})
	}
}

func TestResolveCollisionMissingCollisionPR260(t *testing.T) {
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repos := db.Repositories()
	collision := &models.CreditCollision{CreditID: 999, MovieContentID: "missing-credit", Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(collision).Error)
	router := newTestRouter(http.MethodPost, "/collisions/:id/resolve", ResolveCollision(NewActressDeps(repos.ContentRepos, repos.TranslationRepos)))
	response := performJSONRequest(router, http.MethodPost, "/collisions/"+itoa(collision.ID)+"/resolve", bytes.NewBufferString(`{"resolution":"keep_identity"}`))
	assert.Equal(t, http.StatusNotFound, response.Code)
}
