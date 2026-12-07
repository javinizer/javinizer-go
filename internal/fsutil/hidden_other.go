//go:build !windows

package fsutil

import "github.com/spf13/afero"

// SetHiddenAttribute is a no-op on non-Windows platforms where dotfiles hide entries.
func SetHiddenAttribute(_ afero.Fs, _ string) {}

// ClearHiddenAttribute is a no-op on non-Windows platforms.
func ClearHiddenAttribute(_ afero.Fs, _ string) {}
