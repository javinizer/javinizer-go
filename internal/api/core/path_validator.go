package core

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/spf13/afero"
)

var evalSymlinksFunc = filepath.EvalSymlinks

var filepathAbs = filepath.Abs

// PathValidator provides a unified, testable path validation pipeline.
type PathValidator struct {
	fs    afero.Fs
	allow []string
	deny  []string

	allowUNC          bool
	allowedUNCServers []string

	enforceAllowlist bool
}

// NewPathValidatorWithUNC creates a PathValidator with UNC path settings for Windows.
func NewPathValidatorWithUNC(fs afero.Fs, allow, deny []string, allowUNC bool, allowedUNCServers []string) *PathValidator {
	return &PathValidator{
		fs:                fs,
		allow:             allow,
		deny:              deny,
		allowUNC:          allowUNC,
		allowedUNCServers: allowedUNCServers,
		enforceAllowlist:  true,
	}
}

// NewPathValidatorBrowse creates a PathValidator for directory listing (browse/autocomplete): the allowlist is not enforced, so any directory can be listed.
func NewPathValidatorBrowse(fs afero.Fs, deny []string, allowUNC bool, allowedUNCServers []string) *PathValidator {
	return &PathValidator{
		fs:                fs,
		allow:             nil,
		deny:              deny,
		allowUNC:          allowUNC,
		allowedUNCServers: allowedUNCServers,
		enforceAllowlist:  false,
	}
}

// ValidateDir validates and sanitizes a user-provided directory path.
func (v *PathValidator) ValidateDir(userPath string) (string, error) {
	return v.validate(userPath, validateDir)
}

// ValidateFile validates and sanitizes a user-provided file path.
func (v *PathValidator) ValidateFile(userPath string) (string, error) {
	return v.validate(userPath, validateFile)
}

type validateTarget int

const (
	validateDir validateTarget = iota
	validateFile
)

func (v *PathValidator) validate(userPath string, target validateTarget) (string, error) {
	canonicalPath, err := v.validatePolicy(userPath, v.enforceAllowlist)
	if err != nil {
		return "", err
	}

	info, err := v.fs.Stat(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", apperrors.NewPathError(apperrors.ErrPathNotExist, canonicalPath)
		}
		return "", apperrors.ErrPathInvalid
	}

	switch target {
	case validateDir:
		if !info.IsDir() {
			return "", apperrors.NewPathError(apperrors.ErrPathNotDir, canonicalPath)
		}
	case validateFile:
		if info.IsDir() {
			return "", apperrors.NewPathError(apperrors.ErrPathNotFile, canonicalPath)
		}
	}

	return canonicalPath, nil
}

func (v *PathValidator) validatePolicy(userPath string, enforceAllowlist bool) (string, error) {
	if enforceAllowlist {
		if len(v.allow) == 0 {
			return "", apperrors.ErrAllowedDirsEmpty
		}
		hasValidEntry := false
		for _, dir := range v.allow {
			if strings.TrimSpace(dir) == "" {
				continue
			}
			_, usable := v.effectiveAllowedBase(dir)
			if usable {
				hasValidEntry = true
				break
			}
		}
		if !hasValidEntry {
			return "", apperrors.ErrAllowedDirsEmpty
		}
	}

	expandedPath := expandHomeDir(userPath)
	cleanPath := filepath.Clean(expandedPath)
	cleanPath = stripTrailingChars(cleanPath)

	for _, component := range strings.Split(cleanPath, string(filepath.Separator)) {
		if isReservedDeviceName(component) {
			return "", apperrors.NewPathError(apperrors.ErrReservedDeviceName, cleanPath)
		}
	}

	absPath, err := filepath.Abs(cleanPath)
	if err != nil {
		return "", apperrors.ErrPathInvalid
	}

	absPath = normalizeWindowsPath(absPath)

	if isUNCPath(absPath) {
		if !v.allowUNC {
			return "", apperrors.NewPathError(apperrors.ErrUNCPathBlocked, absPath)
		}
		normalizedUNC, err := normalizeUNCPath(absPath, v.allowUNC, v.allowedUNCServers)
		if err != nil {
			return "", err
		}
		absPath = normalizedUNC
	}

	canonicalPath, err := v.canonicalizePath(absPath)
	if err != nil {
		return "", err
	}

	if !filepath.IsAbs(canonicalPath) {
		canonicalPath, err = filepathAbs(canonicalPath)
		if err != nil {
			return "", apperrors.ErrPathInvalid
		}
	}

	canonicalPath = normalizePathForPlatform(canonicalPath)

	if enforceAllowlist && !v.isAllowed(canonicalPath) {
		return "", apperrors.NewPathError(apperrors.ErrPathOutsideAllowed, canonicalPath)
	}

	if v.isDenied(canonicalPath) {
		return "", apperrors.NewPathError(apperrors.ErrPathInDenylist, canonicalPath)
	}

	return canonicalPath, nil
}

func isFilesystemRoot(path string) bool {
	normalized := normalizeWindowsPath(path)
	if normalized == "/" || normalized == string(filepath.Separator) {
		return true
	}
	if len(normalized) == 3 && normalized[1] == ':' && (normalized[2] == '\\' || normalized[2] == '/') {
		return true
	}
	return false
}

func (v *PathValidator) effectiveAllowedBase(rawBase string) (canonicalBase string, usable bool) {
	if strings.TrimSpace(rawBase) == "" {
		return "", false
	}
	expandedBase := expandHomeDir(rawBase)
	absBase, err := filepathAbs(expandedBase)
	if err != nil {
		return "", false
	}
	absBase = normalizePathForPlatform(absBase)
	canonicalBase, err = v.canonicalizePath(absBase)
	if err != nil {
		return "", false
	}
	if isFilesystemRoot(canonicalBase) {
		return "", false
	}
	return canonicalBase, true
}

func (v *PathValidator) isAllowed(canonicalPath string) bool {
	for _, baseDir := range v.allow {
		canonicalBase, usable := v.effectiveAllowedBase(baseDir)
		if !usable {
			continue
		}
		if isPathWithinCanonical(canonicalPath, canonicalBase) {
			return true
		}
	}
	return false
}

func (v *PathValidator) isDenied(canonicalPath string) bool {
	for _, blocked := range getDeniedDirectories() {
		cleanBlocked := filepath.Clean(blocked)
		if absBlocked, err := filepath.Abs(cleanBlocked); err == nil {
			canonicalBlocked, err := v.canonicalizePath(normalizePathForPlatform(absBlocked))
			if err != nil {
				continue
			}
			canonicalBlocked = normalizePathForPlatform(canonicalBlocked)
			if isPathWithinCanonical(canonicalPath, canonicalBlocked) {
				return true
			}
		}
	}

	for _, blocked := range v.deny {
		if strings.TrimSpace(blocked) == "" {
			continue
		}
		expandedBlocked := expandHomeDir(blocked)
		cleanBlocked := filepath.Clean(expandedBlocked)
		if absBlocked, err := filepath.Abs(cleanBlocked); err == nil {
			canonicalBlocked, err := v.canonicalizePath(normalizePathForPlatform(absBlocked))
			if err != nil {
				continue
			}
			canonicalBlocked = normalizePathForPlatform(canonicalBlocked)
			if isPathWithinCanonical(canonicalPath, canonicalBlocked) {
				return true
			}
		}
	}

	return false
}

// IsDirAllowed checks if a directory is allowed based on API security settings.
func (v *PathValidator) IsDirAllowed(dir string) bool {
	_, err := v.validatePolicy(dir, true)
	return err == nil
}

// IsUNCAllowed reports whether dir is permitted under the validator's Windows UNC policy.
func (v *PathValidator) IsUNCAllowed(dir string) bool {
	if !isUNCPath(dir) {
		return true
	}
	if !v.allowUNC {
		return false
	}
	if _, err := normalizeUNCPath(dir, v.allowUNC, v.allowedUNCServers); err != nil {
		return false
	}
	return true
}

func (v *PathValidator) canonicalizePath(absPath string) (string, error) {
	realPath, err := evalSymlinksFunc(absPath)
	if err == nil {
		return realPath, nil
	}
	if !os.IsNotExist(err) {
		return resolveReparseFallback(absPath, v.fs)
	}

	current := absPath
	missingSegments := make([]string, 0, 4)
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return absPath, nil
		}

		missingSegments = append(missingSegments, filepath.Base(current))
		current = parent

		var statErr error
		if lstater, ok := v.fs.(afero.Lstater); ok {
			_, _, statErr = lstater.LstatIfPossible(current)
		} else {
			_, statErr = v.fs.Stat(current)
		}
		if statErr == nil {
			resolvedParent, resolveErr := evalSymlinksFunc(current)
			if resolveErr != nil {
				resolvedParent, resolveErr = resolveReparseParentFallback(current, v.fs)
				if resolveErr != nil {
					return "", resolveErr
				}
			}
			for i := len(missingSegments) - 1; i >= 0; i-- {
				resolvedParent = filepath.Join(resolvedParent, missingSegments[i])
			}
			return resolvedParent, nil
		} else if !os.IsNotExist(statErr) {
			return "", apperrors.NewPathError(apperrors.ErrPathUnresolvable, current)
		}
	}
}

func isPathWithinCanonical(path, base string) bool {
	if path == base {
		return true
	}

	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}

	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// IsFilesystemRoot is the exported version of isFilesystemRoot for use by packages that need to validate allowlist entries (e.g. the security config PUT handler rejecting root-resolving entries).
func IsFilesystemRoot(path string) bool {
	return isFilesystemRoot(path)
}
