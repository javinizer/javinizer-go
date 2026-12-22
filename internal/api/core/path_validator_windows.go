//go:build windows

package core

import (
	"path/filepath"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/spf13/afero"
)

func resolveReparseFallback(absPath string, fs afero.Fs) (string, error) {
	if _, statErr := fs.Stat(absPath); statErr == nil {
		return filepath.Clean(absPath), nil
	}
	return "", apperrors.NewPathError(apperrors.ErrPathUnresolvable, absPath)
}

func resolveReparseParentFallback(current string, fs afero.Fs) (string, error) {
	if _, parentStatErr := fs.Stat(current); parentStatErr == nil {
		return filepath.Clean(current), nil
	}
	return "", apperrors.NewPathError(apperrors.ErrPathUnresolvable, current)
}
