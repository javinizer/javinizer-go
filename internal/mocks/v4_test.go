package mocks

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestMockHTTPClientV4(t *testing.T) {
	m := NewMockHTTPClient(t)
	require.NotNil(t, m)

	m.On("Do", mock.AnythingOfType("*http.Request")).Return(&http.Response{StatusCode: 200}, nil)
	resp, err := m.Do(&http.Request{})
	assert.NoError(t, err)
	assert.NotNil(t, resp)
}

func TestMockBatchFileOpV4(t *testing.T) {
	m := NewMockBatchFileOperationRepositoryInterface(t)
	require.NotNil(t, m)
	_ = m.EXPECT()
}

func TestMockBatchFileOpRepo_P3Methods(t *testing.T) {
	repo := NewMockBatchFileOperationRepositoryInterface(t)
	ctx := context.Background()
	rows := []models.BatchFileOperation{{ID: 7, GeneratedFiles: `{"replacements":[{"destination":"/d"}]}`}}

	repo.EXPECT().FindOperationsByDestination(mock.Anything, "/d").Return(rows, nil).Once()
	got, err := repo.FindOperationsByDestination(ctx, "/d")
	require.NoError(t, err)
	require.Len(t, got, 1)

	repo.EXPECT().FindOperationsWithReplacements(mock.Anything).Return(rows, nil).Once()
	_, err = repo.FindOperationsWithReplacements(ctx)
	require.NoError(t, err)

	repo.EXPECT().FindOperationsWithLedger(mock.Anything).Return(nil, errors.New("x")).Once()
	_, err = repo.FindOperationsWithLedger(ctx)
	require.Error(t, err)
}
