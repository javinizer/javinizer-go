package fsutil

import (
	"path/filepath"
	"strings"

	"github.com/spf13/afero"
)

// HiddenBackupPrefix marks hidden sibling backups without colliding with dotfiles.
const HiddenBackupPrefix = ".jvz."

// HiddenSiblingPath returns a hidden sibling path beside destPath with suffix.
func HiddenSiblingPath(destPath, suffix string) string {
	dir, base := filepath.Split(destPath)
	return dir + HiddenBackupPrefix + base + suffix
}

// StripHiddenBackupPrefix removes HiddenBackupPrefix from a backup base name.
func StripHiddenBackupPrefix(name string) string {
	return strings.TrimPrefix(name, HiddenBackupPrefix)
}

// HiddenTempPath returns a dot-prefixed temporary path beside destPath.
func HiddenTempPath(destPath, suffix string) string {
	dir, base := filepath.Split(destPath)
	if strings.HasPrefix(base, ".") {
		return destPath + suffix
	}
	return dir + "." + base + suffix
}

// ClearHiddenForDestination clears the hidden attribute on non-dot destinations.
func ClearHiddenForDestination(fs afero.Fs, destPath string) {
	if !strings.HasPrefix(filepath.Base(destPath), ".") {
		ClearHiddenAttribute(fs, destPath)
	}
}
