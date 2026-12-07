package batch

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareBatchRequest_DoesNotDrainBodyAndEnforcesStatusGates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	snapshot := testkit.GetTestRuntime(deps).Snapshot()

	t.Run("missing job returns 404 without draining body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/missing", strings.NewReader(`{"operation_mode":"organize"}`))
		c.Params = gin.Params{{Key: "id", Value: "missing"}}

		job, err := prepareBatchRequest(snapshot, c)
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusNotFound, rec.Code)

		remaining, readErr := io.ReadAll(c.Request.Body)
		require.NoError(t, readErr)
		assert.Equal(t, `{"operation_mode":"organize"}`, string(remaining))
	})

	t.Run("running job rejected unless skipped", func(t *testing.T) {
		live := deps.JobStore.CreateJobBatch([]string{"/a.mp4"})
		setJobStatus(live, models.JobStatusRunning)
		defer setJobStatus(live, models.JobStatusCompleted)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), nil)
		c.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err := prepareBatchRequest(snapshot, c)
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusConflict, rec.Code)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), nil)
		c2.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err = prepareBatchRequest(snapshot, c2, withSkipRunningCheck())
		require.NoError(t, err)
		require.NotNil(t, job)
		assert.Equal(t, live.GetID(), job.GetID())
	})

	t.Run("require completed enforces status and preserves body", func(t *testing.T) {
		live := deps.JobStore.CreateJobBatch([]string{"/b.mp4"})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/batch/"+live.GetID(), strings.NewReader(`{"destination":"/out"}`))
		c.Params = gin.Params{{Key: "id", Value: live.GetID()}}

		job, err := prepareBatchRequest(snapshot, c, withRequireCompleted("Must be done"))
		require.Error(t, err)
		assert.Nil(t, job)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "Must be done")

		remaining, readErr := io.ReadAll(c.Request.Body)
		require.NoError(t, readErr)
		assert.Equal(t, `{"destination":"/out"}`, string(remaining))
	})
}

func TestBindSingleJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("nil request returns EOF", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		var out map[string]any
		assert.ErrorIs(t, bindSingleJSON(c, &out), io.EOF)
	})

	t.Run("invalid first payload returns decode error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{bad"))
		var out map[string]any
		err := bindSingleJSON(c, &out)
		require.Error(t, err)
		assert.NotErrorIs(t, err, errInvalidRequestBody)
	})

	t.Run("trailing JSON object rejected", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}{"b":2}`))
		var out map[string]any
		assert.ErrorIs(t, bindSingleJSON(c, &out), errInvalidRequestBody)
	})

	t.Run("single JSON object succeeds", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}   `))
		var out map[string]int
		require.NoError(t, bindSingleJSON(c, &out))
		assert.Equal(t, map[string]int{"a": 1}, out)
	})
}
