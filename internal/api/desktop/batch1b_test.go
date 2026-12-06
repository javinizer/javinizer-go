package desktop

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/stretchr/testify/assert"
)

func TestRegisterRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	protected := r.Group("/api/v1")
	writeProtected := protected.Group("")
	deps := &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}

	assert.NotPanics(t, func() {
		RegisterRoutes(protected, writeProtected, deps)
	})
}
