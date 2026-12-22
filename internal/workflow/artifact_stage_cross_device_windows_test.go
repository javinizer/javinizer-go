//go:build windows

package workflow

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func nativeArtifactCrossDeviceError(err error) bool {
	return errors.Is(err, syscall.EXDEV) || errors.Is(err, windows.ERROR_NOT_SAME_DEVICE)
}

func TestNativeArtifactCrossDeviceError(t *testing.T) {
	for _, err := range []error{syscall.EXDEV, windows.ERROR_NOT_SAME_DEVICE, &os.LinkError{Op: "rename", Err: windows.ERROR_NOT_SAME_DEVICE}} {
		require.True(t, nativeArtifactCrossDeviceError(err))
	}
	for _, err := range []error{nil, os.ErrPermission, syscall.EINVAL} {
		require.False(t, nativeArtifactCrossDeviceError(err))
	}
}
