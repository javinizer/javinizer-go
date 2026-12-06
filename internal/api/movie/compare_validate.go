package movie

import (
	"errors"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/spf13/afero"
)

// Sentinel errors for NFO validation
var (
	ErrNFONotFound     = errors.New("nfo file not found")
	ErrNFOAccessDenied = errors.New("access denied: path is outside allowed directories")
	ErrNFOInvalidPath  = errors.New("invalid file path")
	ErrNFOIsDirectory  = errors.New("path is a directory, not a file")
)

func validateNFOPathWithSecurity(requestedPath string, secCfg *core.SecurityNarrowConfig) (string, error) {
	if secCfg == nil {
		secCfg = &core.SecurityNarrowConfig{}
	}
	v := core.NewPathValidatorWithUNC(
		afero.NewOsFs(),
		secCfg.AllowedDirectories,
		secCfg.DeniedDirectories,
		secCfg.AllowUNC,
		secCfg.AllowedUNCServers,
	)
	canonicalPath, err := v.ValidateFile(requestedPath)
	if err != nil {
		return "", mapValidateNFOError(err)
	}
	return canonicalPath, nil
}

func mapValidateNFOError(err error) error {
	switch {
	case apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty),
		apperrors.IsPathError(err, apperrors.ErrPathOutsideAllowed),
		apperrors.IsPathError(err, apperrors.ErrPathInDenylist),
		apperrors.IsPathError(err, apperrors.ErrUNCPathBlocked):
		return ErrNFOAccessDenied
	case apperrors.IsPathError(err, apperrors.ErrPathNotExist):
		return ErrNFONotFound
	case apperrors.IsPathError(err, apperrors.ErrPathNotFile):
		return ErrNFOIsDirectory
	default:
		return ErrNFOInvalidPath
	}
}
