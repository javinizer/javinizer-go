//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRebindStdHandleIfInvalid_PreservesValidFileAndRebindsInvalid(t *testing.T) {
	validFile, err := os.Create(filepath.Join(t.TempDir(), "redirected.log"))
	require.NoError(t, err)
	defer func() { _ = validFile.Close() }()

	current := validFile
	rebindStdHandleIfInvalid(&current, syscall.STD_OUTPUT_HANDLE, "stdout", func(int) (syscall.Handle, error) {
		t.Fatal("must not call GetStdHandle when existing *os.File is already valid")
		return 0, nil
	})
	assert.Same(t, validFile, current)

	rawPath, err := syscall.UTF16PtrFromString(filepath.Join(t.TempDir(), "rebound.log"))
	require.NoError(t, err)
	rawHandle, err := syscall.CreateFile(
		rawPath,
		syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.CREATE_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	require.NoError(t, err)

	var rebound *os.File
	rebindStdHandleIfInvalid(&rebound, syscall.STD_OUTPUT_HANDLE, "stdout", func(int) (syscall.Handle, error) {
		return rawHandle, nil
	})
	require.NotNil(t, rebound)
	defer func() { _ = rebound.Close() }()
	assert.Equal(t, uintptr(rawHandle), rebound.Fd())
}
