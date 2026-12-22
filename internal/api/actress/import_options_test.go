package actress

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

func TestImportActressesAllowsSparseDMMIdentity(t *testing.T) {
	repo := mocks.NewMockActressRepositoryInterface(t)
	repo.EXPECT().ImportUpsertWithOptions(mock.Anything, mock.MatchedBy(func(a *models.Actress) bool { return a.DMMID == 123 && a.FirstName == "" }), database.ActressImportOptions{OverwriteNames: true}).Return(&database.ActressImportResult{Outcome: "unchanged"}, nil).Once()
	router := newTestRouter(http.MethodPost, "/actresses/import", importActresses(ActressDeps{ContentRepos: database.ContentRepos{ActressRepo: repo}}))
	response := performJSONRequest(router, http.MethodPost, "/actresses/import", bytes.NewBufferString(`{"overwrite_names":true,"actresses":[{"dmm_id":123},{"dmm_id":-1},{}]}`))
	require.Equal(t, http.StatusOK, response.Code)
	var summary importSummaryResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &summary))
	assert.Equal(t, importSummaryResponse{Skipped: 1, Errors: 2, Unchanged: 1}, summary)
}
