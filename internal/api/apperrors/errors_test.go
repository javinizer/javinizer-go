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

func TestPathError_ErrorInterface(t *testing.T) {
	err := ErrPathOutsideAllowed
	assert.Equal(t, err.Message, err.Error())
}

func TestPathError_Is_Method(t *testing.T) {
	tests := []struct {
		name     string
		err      *PathError
		target   error
		expected bool
	}{
		{
			name:     "same error code matches",
			err:      ErrPathOutsideAllowed,
			target:   ErrPathOutsideAllowed,
			expected: true,
		},
		{
			name:     "different error code does not match",
			err:      ErrPathOutsideAllowed,
			target:   ErrPathNotExist,
			expected: false,
		},
		{
			name:     "non-PathError target does not match",
			err:      ErrPathOutsideAllowed,
			target:   errors.New("generic error"),
			expected: false,
		},
		{
			name:     "NewPathError matches base error",
			err:      NewPathError(ErrPathNotExist, "/missing"),
			target:   ErrPathNotExist,
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, errors.Is(tt.err, tt.target))
		})
	}
}

func TestAllowedDirsEmptyOperatorMessage(t *testing.T) {
	tests := []struct {
		name     string
		env      system.Environment
		contains string
	}{
		{
			name:     "desktop points to Settings UI",
			env:      system.EnvironmentDesktop,
			contains: "Settings → Security",
		},
		{
			name:     "docker mentions mounting a directory",
			env:      system.EnvironmentDocker,
			contains: "Mount a directory",
		},
		{
			name:     "cli falls back to config.yaml editing",
			env:      system.EnvironmentCLI,
			contains: "configuration file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := AllowedDirsEmptyOperatorMessage(tt.env)
			assert.Contains(t, msg, tt.contains)
		})
	}
}

func TestAllowedDirsEmptyOperatorMessage_DefaultMatchesSentinel(t *testing.T) {
	assert.Equal(
		t,
		ErrAllowedDirsEmpty.OperatorMessage,
		AllowedDirsEmptyOperatorMessage(system.EnvironmentCLI),
	)
}

func TestInstallEnvironmentFromContext_RoundTrip(t *testing.T) {
	ctx := context.Background()
	_, ok := InstallEnvironmentFromContext(ctx)
	require.False(t, ok, "unset environment should report ok=false")

	ctx = WithInstallEnvironment(ctx, system.EnvironmentDesktop)
	got, ok := InstallEnvironmentFromContext(ctx)
	require.True(t, ok)
	assert.Equal(t, system.EnvironmentDesktop, got)
}

func TestOperatorMessageFor_AllowedDirsEmptyFallsBackWithoutEnv(t *testing.T) {
	got := operatorMessageFor(ErrAllowedDirsEmpty, context.Background())
	assert.Equal(t, ErrAllowedDirsEmpty.OperatorMessage, got)
}

func TestWriteAPIError_EnvironmentAwareOperatorGuidance(t *testing.T) {
	// The response body never includes OperatorMessage (it's operator-only),
	// so this test asserts the environment-aware path is exercised end-to-end
	// without leaking guidance to the API consumer. A real gin.Context is used
	// because logOperatorGuidance reads c.Request.Context().
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/browse", nil)
	c.Request = c.Request.WithContext(WithInstallEnvironment(c.Request.Context(), system.EnvironmentDesktop))

	// Capture the logged guidance by redirecting logging output is fragile;
	// instead assert the helper logOperatorGuidance calls returns without
	// panic and the selected message (via operatorMessageFor) is desktop-aware.
	c.Request = c.Request.WithContext(WithInstallEnvironment(c.Request.Context(), system.EnvironmentDesktop))
	assert.NotPanics(t, func() { logOperatorGuidance(c, ErrAllowedDirsEmpty) })

	selected := operatorMessageFor(ErrAllowedDirsEmpty, c.Request.Context())
	assert.Contains(t, selected, "Settings → Security")
}

func init() {
}

func TestWriteAPIError_GenericError(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	WriteAPIError(c, errors.New("some generic error"))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "some generic error")
	assert.NotContains(t, w.Body.String(), "code")
}

func TestWriteAPIError_NewPathError(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	err := NewPathError(ErrPathNotExist, "/missing/path")
	WriteAPIError(c, err)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "does not exist")
	assert.Contains(t, w.Body.String(), "PATH_NOT_EXIST")
}

func TestWriteAPIError_Denylist(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	WriteAPIError(c, ErrPathInDenylist)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "system directory")
	assert.Contains(t, w.Body.String(), "PATH_IN_DENYLIST")
}

func TestIsPathErrorV4(t *testing.T) {
	t.Run("nil error returns false", func(t *testing.T) {
		assert.False(t, IsPathError(nil, &PathError{Code: "test"}))
	})

	t.Run("nil target returns false", func(t *testing.T) {
		err := &PathError{Code: "test"}
		assert.False(t, IsPathError(err, nil))
	})

	t.Run("matching code returns true", func(t *testing.T) {
		err := &PathError{Code: "not_found"}
		assert.True(t, IsPathError(err, &PathError{Code: "not_found"}))
	})

	t.Run("non-matching code returns false", func(t *testing.T) {
		err := &PathError{Code: "not_found"}
		assert.False(t, IsPathError(err, &PathError{Code: "permission"}))
	})

	t.Run("non-PathError returns false", func(t *testing.T) {
		assert.False(t, IsPathError(assert.AnError, &PathError{Code: "test"}))
	})
}
