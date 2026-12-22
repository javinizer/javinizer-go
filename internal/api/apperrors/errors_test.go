package apperrors

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/system"
)

func TestPathError_ErrorAndIs(t *testing.T) {
	assert.Equal(t, ErrPathOutsideAllowed.Message, ErrPathOutsideAllowed.Error())
	for _, tc := range []struct {
		name   string
		err    *PathError
		target error
		want   bool
	}{
		{"same code", ErrPathOutsideAllowed, ErrPathOutsideAllowed, true},
		{"different code", ErrPathOutsideAllowed, ErrPathNotExist, false},
		{"non-PathError", ErrPathOutsideAllowed, errors.New("generic"), false},
		{"wrapped base", NewPathError(ErrPathNotExist, "/missing"), ErrPathNotExist, true},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, errors.Is(tc.err, tc.target)) })
	}
}

func TestAllowedDirsEmptyOperatorMessage(t *testing.T) {
	for _, tc := range []struct {
		env      system.Environment
		contains string
	}{
		{system.EnvironmentDesktop, "Settings → Security"},
		{system.EnvironmentDocker, "Mount a directory"},
		{system.EnvironmentCLI, "configuration file"},
	} {
		t.Run(string(tc.env), func(t *testing.T) { assert.Contains(t, AllowedDirsEmptyOperatorMessage(tc.env), tc.contains) })
	}
	assert.Equal(t, ErrAllowedDirsEmpty.OperatorMessage, AllowedDirsEmptyOperatorMessage(system.EnvironmentCLI))
}

func TestInstallEnvironmentContextAndGuidance(t *testing.T) {
	ctx := context.Background()
	_, ok := InstallEnvironmentFromContext(ctx)
	require.False(t, ok)
	assert.Equal(t, ErrAllowedDirsEmpty.OperatorMessage, operatorMessageFor(ErrAllowedDirsEmpty, ctx))

	ctx = WithInstallEnvironment(ctx, system.EnvironmentDesktop)
	got, ok := InstallEnvironmentFromContext(ctx)
	require.True(t, ok)
	assert.Equal(t, system.EnvironmentDesktop, got)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/browse", nil).WithContext(ctx)
	assert.NotPanics(t, func() { logOperatorGuidance(c, ErrAllowedDirsEmpty) })
	assert.Contains(t, operatorMessageFor(ErrAllowedDirsEmpty, c.Request.Context()), "Settings → Security")
}

func TestWriteAPIError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantCode int
		contains []string
		excludes string
	}{
		{"generic", errors.New("some generic error"), http.StatusBadRequest, []string{"some generic error"}, "code"},
		{"new path error", NewPathError(ErrPathNotExist, "/missing/path"), http.StatusBadRequest, []string{"does not exist", "PATH_NOT_EXIST"}, ""},
		{"denylist", ErrPathInDenylist, http.StatusForbidden, []string{"system directory", "PATH_IN_DENYLIST"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			WriteAPIError(c, tc.err)
			assert.Equal(t, tc.wantCode, w.Code)
			for _, sub := range tc.contains {
				assert.Contains(t, w.Body.String(), sub)
			}
			if tc.excludes != "" {
				assert.NotContains(t, w.Body.String(), tc.excludes)
			}
		})
	}
}

func TestIsPathError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		target *PathError
		want   bool
	}{
		{"nil err", nil, &PathError{Code: "test"}, false},
		{"nil target", &PathError{Code: "test"}, nil, false},
		{"matching code", &PathError{Code: "not_found"}, &PathError{Code: "not_found"}, true},
		{"different code", &PathError{Code: "not_found"}, &PathError{Code: "permission"}, false},
		{"non-PathError", assert.AnError, &PathError{Code: "test"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, IsPathError(tc.err, tc.target)) })
	}
}
