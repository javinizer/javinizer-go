//go:build !windows

package workflow

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func nativeArtifactCrossDeviceError(err error) bool { return errors.Is(err, syscall.EXDEV) }

func TestNativeArtifactCrossDeviceError(t *testing.T) {
	require.True(t, nativeArtifactCrossDeviceError(syscall.EXDEV))
	require.True(t, nativeArtifactCrossDeviceError(&os.LinkError{Op: "rename", Err: syscall.EXDEV}))
	for _, err := range []error{nil, os.ErrPermission, syscall.EEXIST} {
		require.False(t, nativeArtifactCrossDeviceError(err))
	}
}
