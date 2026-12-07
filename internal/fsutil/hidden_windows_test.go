//go:build windows

package fsutil

import (
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestHiddenAttributeWindows(t *testing.T) {
	osFs := afero.NewOsFs()
	filePath := filepath.Join(t.TempDir(), ".jvz.poster.jpg.dlbak.0123456789abcdef.1")
	require.NoError(t, afero.WriteFile(osFs, filePath, []byte("backup"), 0o644))

	ptr, err := windows.UTF16PtrFromString(filePath)
	require.NoError(t, err)

	SetHiddenAttribute(osFs, filePath)
	attrs, err := windows.GetFileAttributes(ptr)
	require.NoError(t, err)
	assert.NotZero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)

	SetHiddenAttribute(osFs, filePath)
	ClearHiddenAttribute(osFs, filePath)
	attrs, err = windows.GetFileAttributes(ptr)
	require.NoError(t, err)
	assert.Zero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)

	ClearHiddenAttribute(osFs, filePath)
	SetHiddenAttribute(osFs, "")
	ClearHiddenAttribute(osFs, "")
	SetHiddenAttribute(osFs, "bad\x00path")
	ClearHiddenAttribute(osFs, "bad\x00path")
	SetHiddenAttribute(osFs, filepath.Join(t.TempDir(), "missing.dlbak"))
	ClearHiddenAttribute(osFs, filepath.Join(t.TempDir(), "missing.dlbak"))

	visibleDest := filepath.Join(t.TempDir(), "poster.jpg")
	require.NoError(t, afero.WriteFile(osFs, visibleDest, []byte("final"), 0o644))
	SetHiddenAttribute(osFs, visibleDest)
	ClearHiddenForDestination(osFs, visibleDest)
	destPtr, err := windows.UTF16PtrFromString(visibleDest)
	require.NoError(t, err)
	attrs, err = windows.GetFileAttributes(destPtr)
	require.NoError(t, err)
	assert.Zero(t, attrs&windows.FILE_ATTRIBUTE_HIDDEN)
}
