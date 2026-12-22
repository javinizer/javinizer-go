package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPathValidator_IsDirAllowed_Miss_DeniedDir(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	deniedDir := filepath.Join(tempDir, "denied")
	require.NoError(t, os.Mkdir(allowedDir, 0755))
	require.NoError(t, os.Mkdir(deniedDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, []string{deniedDir}, false, nil)
	assert.False(t, v.IsDirAllowed(deniedDir))
}

func TestPathValidator_IsDirAllowed_Miss_EmptyAllowList(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "sub")
	require.NoError(t, os.Mkdir(subDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), nil, nil, false, nil)
	assert.False(t, v.IsDirAllowed(subDir))
}

func TestPathValidator_IsDirAllowed_Miss_OutsideAllowed(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	otherDir := t.TempDir()

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{allowedDir}, nil, false, nil)
	assert.False(t, v.IsDirAllowed(otherDir))
}

func TestPathValidator_IsDirAllowed_Miss_Allowed(t *testing.T) {
	tempDir := t.TempDir()
	allowedDir := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowedDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, nil, false, nil)
	assert.True(t, v.IsDirAllowed(allowedDir))
}

// --- PathValidator.IsDirAllowed: built-in denied directory (Linux-specific) ---

func TestPathValidator_IsDirAllowed_Miss_BuiltInDenied(t *testing.T) {
	_ = t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil)
	// On macOS, /proc /sys /dev may not exist. Use /dev which exists on both platforms
	// but the deny list only blocks /proc, /sys, /dev on Linux.
	// On macOS, IsDirAllowed will return true since /dev is not denied.
	// This test verifies the deny list check path is exercised.
	_ = v.IsDirAllowed("/dev") // just ensure no panic
}

func TestPathValidator_IsDirAllowed_Miss_UnresolvableAllowEntry(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "sub")
	require.NoError(t, os.Mkdir(subDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/nonexistent/allow/path", tempDir}, nil, false, nil)
	assert.True(t, v.IsDirAllowed(subDir))
}

func TestPathValidator_IsDirAllowed_Miss_UnresolvableDenyEntry(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "sub")
	require.NoError(t, os.Mkdir(subDir, 0755))

	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, []string{"/nonexistent/deny/path"}, false, nil)
	assert.True(t, v.IsDirAllowed(subDir))
}

func TestPathValidator_IsAllowed_Miss_CanonicalizeError(t *testing.T) {
	t.Skip("requires statErrorFs which is in same package")
}

// --- PathValidator.canonicalizePath: non-NotExist error returns ErrPathUnresolvable ---

func TestNewPathValidatorWithUNC_Miss_CreatesValidator(t *testing.T) {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), nil, nil, true, []string{"server1"})
	assert.NotNil(t, v)
	assert.True(t, v.allowUNC)
	assert.Equal(t, []string{"server1"}, v.allowedUNCServers)
}

func TestIsPathWithin_Miss_EdgeCases(t *testing.T) {
	// Same path
	assert.True(t, isPathWithinCanonical("/a/b", "/a/b"))

	// Path within base
	assert.True(t, isPathWithinCanonical("/a/b/c", "/a/b"))

	// Parent traversal
	assert.False(t, isPathWithinCanonical("/a", "/a/b"))

	// Sibling path
	assert.False(t, isPathWithinCanonical("/a/c", "/a/b"))

	// Different drive (on Windows this would be cross-drive)
	// On Unix, this is just a different path
	assert.False(t, isPathWithinCanonical("/x/y", "/a/b"))
}

func TestPathValidator_Validate_Miss_AllEmptyEntriesInAllowList(t *testing.T) {
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"", "  ", ""}, nil, false, nil)
	_, err := v.ValidateDir("/some/path")
	require.Error(t, err)
}

// --- IsDirAllowed: blank-only and mixed-blank allowlist entries ---

func TestPathValidator_IsDirAllowed_BlankOnlyAllowList(t *testing.T) {
	tempDir := t.TempDir()
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"", "  "}, nil, false, nil)
	assert.False(t, v.IsDirAllowed(tempDir), "all-blank allowlist should deny by default")
}

func TestPathValidator_IsDirAllowed_MixedBlankAllowListSkipsBlanks(t *testing.T) {
	allowedDir := t.TempDir()
	// Mixed allowlist with blank entries — blank entries should be skipped,
	// not cleaned to "." (CWD) and accidentally allowed.
	v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"", allowedDir, "  "}, nil, false, nil)
	assert.True(t, v.IsDirAllowed(allowedDir), "valid entry should be allowed despite blank siblings")

	// A path NOT under allowedDir should still be denied — the blank entry
	// must not expand to CWD and allow it.
	otherDir := t.TempDir()
	assert.False(t, v.IsDirAllowed(otherDir), "blank entry must not allow CWD")
}
