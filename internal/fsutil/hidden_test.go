package fsutil

import (
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
)

func TestHiddenPathHelpers(t *testing.T) {
	assert.Equal(t, filepath.Join("/media", ".jvz.poster.jpg.dlbak.0123456789abcdef.1"),
		filepath.Clean(HiddenSiblingPath("/media/poster.jpg", ".dlbak.0123456789abcdef.1")))
	assert.Equal(t, ".jvz.poster.jpg.dlbak.0123456789abcdef.1",
		HiddenSiblingPath("poster.jpg", ".dlbak.0123456789abcdef.1"))
	assert.Equal(t, filepath.Join("/media", ".jvz..hidden.jpg.dlbak.0123456789abcdef.1"),
		filepath.Clean(HiddenSiblingPath("/media/.hidden.jpg", ".dlbak.0123456789abcdef.1")))

	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix(".jvz.poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".jvz..hidden.jpg"))
	assert.Equal(t, "poster.jpg", StripHiddenBackupPrefix("poster.jpg"))
	assert.Equal(t, ".hidden.jpg", StripHiddenBackupPrefix(".hidden.jpg"))

	assert.Equal(t, filepath.Join("/media", ".poster.jpg.abcd.tmp"),
		filepath.Clean(HiddenTempPath("/media/poster.jpg", ".abcd.tmp")))
	assert.Equal(t, filepath.Join("/media", ".already.jpg.abcd.tmp"),
		filepath.Clean(HiddenTempPath("/media/.already.jpg", ".abcd.tmp")))
	assert.Equal(t, ".poster.jpg.abcd.tmp",
		HiddenTempPath("poster.jpg", ".abcd.tmp"))

	mem := afero.NewMemMapFs()
	SetHiddenAttribute(mem, "/media/.jvz.poster.jpg.dlbak.0123456789abcdef.1")
	ClearHiddenAttribute(mem, "/media/poster.jpg")
	ClearHiddenForDestination(mem, "/media/poster.jpg")
	ClearHiddenForDestination(mem, "/media/.hidden.jpg")
}
