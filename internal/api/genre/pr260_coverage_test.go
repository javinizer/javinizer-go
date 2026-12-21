package genre

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUpdateWordReplacementRejectsBlankOriginalPR260(t *testing.T) {
	deps, _ := newTestWordDeps(t)
	router := newTestRouter(http.MethodPut, "/words/replacements", updateWordReplacement(deps, func() {}))
	response := performJSONRequest(router, http.MethodPut, "/words/replacements", bytes.NewBufferString(`{"original":"  ","replacement":"value"}`))
	assert.Equal(t, http.StatusBadRequest, response.Code)
}
