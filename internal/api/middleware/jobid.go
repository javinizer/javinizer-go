package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/poster"
)

// ValidateJobID is a Gin middleware that validates the ":id" path parameter as a safe job identifier.
func ValidateJobID() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobID := c.Param("id")
		if err := poster.ValidateJobID(jobID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			c.Abort()
			return
		}
		c.Next()
	}
}
