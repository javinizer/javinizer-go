package core

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/spf13/afero"
)

func validateScanPath(userPath string, cfg *SecurityNarrowConfig) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("validateScanPath: security config is required")
	}
	v := NewPathValidatorWithUNC(
		afero.NewOsFs(),
		cfg.AllowedDirectories,
		cfg.DeniedDirectories,
		cfg.AllowUNC,
		cfg.AllowedUNCServers,
	)
	return v.ValidateDir(userPath)
}

func validateBrowsePath(userPath string, cfg *SecurityNarrowConfig) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("validateBrowsePath: security config is required")
	}
	v := NewPathValidatorBrowse(
		afero.NewOsFs(),
		cfg.DeniedDirectories,
		cfg.AllowUNC,
		cfg.AllowedUNCServers,
	)
	return v.ValidateDir(userPath)
}

func getDeniedDirectories() []string {
	return []string{
		"/proc",
		"/sys",
		"/dev",
	}
}

func expandHomeDir(path string) string {
	return ExpandHomeDir(path)
}

// ValidateScanPath validates and sanitizes user-provided paths for scanning.
func ValidateScanPath(userPath string, cfg *SecurityNarrowConfig) (string, error) {
	return validateScanPath(userPath, cfg)
}

// ValidateBrowsePath is the browse variant of ValidateScanPath: it skips the allowlist gate so the configure-scope browse/autocomplete endpoints can list directories outside the allowlist (used to configure the allowlist/denylist).
func ValidateBrowsePath(userPath string, cfg *SecurityNarrowConfig) (string, error) {
	return validateBrowsePath(userPath, cfg)
}

// ValidateAndOpenPath validates a user-provided path and returns an open *os.File to the validated directory, along with its canonical path.
func ValidateAndOpenPath(userPath string, cfg *SecurityNarrowConfig) (*os.File, string, error) {
	return validateAndOpenPath(userPath, cfg, false)
}

// ValidateAndOpenBrowsePath is the browse variant of ValidateAndOpenPath: it skips the allowlist gate so the configure-scope browse endpoint can list directories outside the allowlist (used to configure the allowlist).
func ValidateAndOpenBrowsePath(userPath string, cfg *SecurityNarrowConfig) (*os.File, string, error) {
	return validateAndOpenPath(userPath, cfg, true)
}

func validateAndOpenPath(userPath string, cfg *SecurityNarrowConfig, browse bool) (*os.File, string, error) {
	var canonicalPath string
	var err error
	if browse {
		canonicalPath, err = validateBrowsePath(userPath, cfg)
	} else {
		canonicalPath, err = validateScanPath(userPath, cfg)
	}
	if err != nil {
		return nil, "", err
	}

	return openValidatedDirectory(canonicalPath, os.Stat, os.Open)
}

func openValidatedDirectory(
	canonicalPath string,
	stat func(string) (os.FileInfo, error),
	open func(string) (*os.File, error),
) (*os.File, string, error) {
	preInfo, err := stat(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", apperrors.NewPathError(apperrors.ErrPathNotExist, canonicalPath)
		}
		return nil, "", apperrors.ErrPathInvalid
	}

	preIdentity, err := getFileIdentity(preInfo)
	if err != nil {
		preIdentity = fileIdentity{}
	}

	f, err := open(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", apperrors.NewPathError(apperrors.ErrPathNotExist, canonicalPath)
		}
		return nil, "", apperrors.ErrPathInvalid
	}

	postIdentity, err := getFileIdentityFromFd(f)
	if err == nil && preIdentity != (fileIdentity{}) {
		if preIdentity != postIdentity {
			_ = f.Close()
			return nil, "", apperrors.NewPathError(apperrors.ErrInodeMismatch, canonicalPath)
		}
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, "", apperrors.ErrPathInvalid
	}
	if !info.IsDir() {
		_ = f.Close()
		return nil, "", apperrors.NewPathError(apperrors.ErrPathNotDir, canonicalPath)
	}

	return f, canonicalPath, nil
}

// ExpandHomeDir expands "~/" and "~" paths.
func ExpandHomeDir(path string) string {
	if path == "~" {
		home, err := os.UserHomeDir()
		if err == nil {
			return home
		}
		return path
	}
	if len(path) >= 2 && path[0] == '~' && (path[1] == '/' || path[1] == filepath.Separator) {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
