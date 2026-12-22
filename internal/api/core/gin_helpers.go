package core

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/database"
)

// WriteError writes a JSON ErrorResponse with the given HTTP status and message.
func WriteError(c *gin.Context, status int, msg string) {
	c.JSON(status, contracts.ErrorResponse{Error: msg})
}

// WriteCodedError writes a JSON ErrorResponse with status, code, and message.
func WriteCodedError(c *gin.Context, status int, code, msg string) {
	c.JSON(status, contracts.ErrorResponse{Error: msg, Code: code})
}

// WriteOKMessage writes an HTTP 200 JSON response with a message field.
func WriteOKMessage(c *gin.Context, msg string) {
	c.JSON(http.StatusOK, gin.H{"message": msg})
}

// WriteErrorIf writes err.Error() with status and returns true when err is non-nil.
func WriteErrorIf(c *gin.Context, status int, err error) bool {
	if err == nil {
		return false
	}
	WriteError(c, status, err.Error())
	return true
}

// WriteErrorMsgIf writes msg with status and returns true when err is non-nil.
func WriteErrorMsgIf(c *gin.Context, status int, err error, msg string) bool {
	if err == nil {
		return false
	}
	WriteError(c, status, msg)
	return true
}

// WriteInternalErrorIf calls RespondInternalError and returns true when err is non-nil.
func WriteInternalErrorIf(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	RespondInternalError(c, err)
	return true
}

// WriteLookupError writes 404 with notFoundMsg for not-found errors and 500 via RespondInternalError otherwise.
func WriteLookupError(c *gin.Context, err error, notFoundMsg string) {
	if database.IsNotFound(err) {
		WriteError(c, http.StatusNotFound, notFoundMsg)
		return
	}
	RespondInternalError(c, err)
}

// WriteLookupRawError writes 404 with notFoundMsg for not-found errors and 500 with err.Error() otherwise.
func WriteLookupRawError(c *gin.Context, err error, notFoundMsg string) {
	if database.IsNotFound(err) {
		WriteError(c, http.StatusNotFound, notFoundMsg)
		return
	}
	WriteError(c, http.StatusInternalServerError, err.Error())
}

// BindJSON decodes the JSON request body into T or writes a 400 error response.
func BindJSON[T any](c *gin.Context) (T, bool) {
	var req T
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, err.Error())
		return req, false
	}
	return req, true
}

// BindJSONWithError decodes the JSON request body into T or writes a 400 response with msg.
func BindJSONWithError[T any](c *gin.Context, msg string) (T, bool) {
	var req T
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, msg)
		return req, false
	}
	return req, true
}

// ParsePositiveUintParam parses a positive uint path parameter or writes a 400 response with errMsg.
func ParsePositiveUintParam(c *gin.Context, param, errMsg string) (uint, bool) {
	id, err := strconv.ParseUint(c.Param(param), 10, 64)
	if err != nil || id == 0 {
		WriteError(c, http.StatusBadRequest, errMsg)
		return 0, false
	}
	return uint(id), true
}

// RequireQuery reads and trims a required query parameter or writes a 400 response with errMsg.
func RequireQuery(c *gin.Context, key, errMsg string) (string, bool) {
	val := strings.TrimSpace(c.Query(key))
	if val == "" {
		WriteError(c, http.StatusBadRequest, errMsg)
		return "", false
	}
	return val, true
}

// SnapshotProfileOrError resolves a profile snapshot or writes 404/400 on failure.
func SnapshotProfileOrError(c *gin.Context, rt *APIRuntime, profileID string) (*RuntimeSnapshot, bool) {
	snap, err := rt.SnapshotForProfile(c.Request.Context(), profileID)
	if err != nil {
		if errors.Is(err, ErrProfileNotFound) {
			WriteError(c, http.StatusNotFound, "profile not found")
			return nil, false
		}
		WriteError(c, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return snap, true
}

// MapSlice applies fn to each element of in and returns the resulting slice.
func MapSlice[In, Out any](in []In, fn func(In) Out) []Out {
	out := make([]Out, len(in))
	for i, item := range in {
		out[i] = fn(item)
	}
	return out
}

// IsValidHTTPURL reports whether raw is an HTTP or HTTPS URL with a non-empty host.
func IsValidHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}
