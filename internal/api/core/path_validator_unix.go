//go:build !windows

package core

import (
	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/spf13/afero"
)

func resolveReparseFallback(absPath string, fs afero.Fs) (string, error) {
	return "", apperrors.NewPathError(apperrors.ErrPathUnresolvable, absPath)
}

func resolveReparseParentFallback(current string, fs afero.Fs) (string, error) {
	return "", apperrors.NewPathError(apperrors.ErrPathUnresolvable, current)
}
