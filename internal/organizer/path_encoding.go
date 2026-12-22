package organizer

import (
	"path/filepath"
	"strings"
)

// PathEncoding specifies how paths in an OrganizePlan should be encoded for the consumer.
type PathEncoding int

const (
	// PathEncodingPOSIX leaves paths as-is (POSIX/Unix style).
	PathEncodingPOSIX PathEncoding = iota
	// PathEncodingWindows converts forward slashes to backslashes for Windows local paths (e.g. C:\Users\...).
	PathEncodingWindows
	// PathEncodingUNC reconstructs UNC paths from the plan using the original source and destination paths.
	PathEncodingUNC
)

// EncodedPaths holds the platform-appropriate path representations derived from an OrganizePlan.
type EncodedPaths struct {
	TargetPath    string
	TargetDir     string
	SourcePath    string
	SubfolderPath string
}

// PathEncodingInfo carries the information needed to encode plan paths for a specific source path context.
type PathEncodingInfo struct {
	Encoding       PathEncoding
	OriginalSource string
	Destination    string
}

// DetectPathEncodingInfo inspects a source path and determines the appropriate path encoding strategy.
func DetectPathEncodingInfo(sourcePath string, destination string) PathEncodingInfo {
	if sourcePath == "" {
		return PathEncodingInfo{Encoding: PathEncodingPOSIX}
	}
	if strings.HasPrefix(sourcePath, `\\`) {
		return PathEncodingInfo{
			Encoding:       PathEncodingUNC,
			OriginalSource: sourcePath,
			Destination:    destination,
		}
	}
	if len(sourcePath) >= 2 && sourcePath[1] == ':' {
		return PathEncodingInfo{Encoding: PathEncodingWindows}
	}
	return PathEncodingInfo{Encoding: PathEncodingPOSIX}
}

// PrepareMatchPath transforms a source file path before passing it to the organizer's Plan method.
func (info PathEncodingInfo) PrepareMatchPath(path string) string {
	if info.Encoding == PathEncodingUNC {
		return toPosixPath(path)
	}
	return path
}

// PrepareDestination transforms a destination path before passing it to the organizer's Plan method.
func (info PathEncodingInfo) PrepareDestination(dest string) string {
	if info.Encoding == PathEncodingUNC {
		return toPosixPath(dest)
	}
	return dest
}

// EncodePaths produces platform-encoded versions of the plan's key paths.
func (p *OrganizePlan) EncodePaths(info PathEncodingInfo) EncodedPaths {
	switch info.Encoding {
	case PathEncodingUNC:
		origSource := info.OriginalSource
		if p.SourcePath != "" {
			candidate := toBackslashPath(p.SourcePath)
			if strings.HasPrefix(candidate, `\\`) {
				origSource = candidate
			}
		}
		return EncodedPaths{
			TargetPath:    rebuildUNCPath(p, origSource, info.Destination),
			TargetDir:     rebuildUNCTargetDir(p, origSource, info.Destination),
			SourcePath:    origSource,
			SubfolderPath: toBackslashPath(p.SubfolderPath),
		}
	case PathEncodingWindows:
		return EncodedPaths{
			TargetPath:    toBackslashPath(p.TargetPath),
			TargetDir:     toBackslashPath(p.TargetDir),
			SourcePath:    toBackslashPath(p.SourcePath),
			SubfolderPath: toBackslashPath(p.SubfolderPath),
		}
	default:
		return EncodedPaths{
			TargetPath:    p.TargetPath,
			TargetDir:     p.TargetDir,
			SourcePath:    p.SourcePath,
			SubfolderPath: p.SubfolderPath,
		}
	}
}

func rebuildUNCPath(plan *OrganizePlan, originalSource string, destination string) string {
	targetDir := rebuildUNCTargetDir(plan, originalSource, destination)
	return joinPathUNC(targetDir, plan.TargetFile)
}

func rebuildUNCTargetDir(plan *OrganizePlan, originalSource string, destination string) string {
	sourceDir := pathDir(originalSource)

	if plan.PreserveSourcePath {
		return sourceDir
	}

	if plan.RenameFolder {
		if plan.InPlace {
			parentDir := pathDir(sourceDir)
			if plan.FolderName != "" {
				return joinPathUNC(parentDir, plan.FolderName)
			}
			return sourceDir
		}
	}

	pathBase := destination
	if pathBase == "" {
		pathBase = sourceDir
	}

	if plan.SubfolderPath != "" {
		parts := strings.Split(plan.SubfolderPath, `/`)
		for _, sp := range parts {
			clean := strings.Trim(sp, `/\`)
			if clean != "" {
				pathBase = joinPathUNC(pathBase, clean)
			}
		}
	}

	if plan.FolderName != "" {
		return joinPathUNC(pathBase, plan.FolderName)
	}

	return pathBase
}

func toPosixPath(path string) string {
	if !IsWindowsPathLike(path) && !strings.Contains(path, `\`) {
		return path
	}
	return strings.ReplaceAll(path, `\`, `/`)
}

func toBackslashPath(path string) string {
	if path == "" {
		return ""
	}
	return strings.ReplaceAll(path, `/`, `\`)
}

// IsWindowsPathLike returns true if the path looks like a Windows path (drive letter or UNC prefix).
func IsWindowsPathLike(path string) bool {
	return (len(path) >= 2 && path[1] == ':') || strings.HasPrefix(path, `\\`)
}

// JoinPath joins path elements, detecting Windows-style base paths and using backslash joining when appropriate.
func JoinPath(base string, elems ...string) string {
	return joinPathUNC(base, elems...)
}

func joinPathUNC(base string, elems ...string) string {
	if base == "" {
		return filepath.Join(elems...)
	}

	windowsStyle := IsWindowsPathLike(base) || strings.Contains(base, `\`)
	if !windowsStyle {
		parts := make([]string, 0, len(elems)+1)
		parts = append(parts, base)
		parts = append(parts, elems...)
		return filepath.Join(parts...)
	}

	var buf strings.Builder
	buf.WriteString(trimTrailingSeparator(base))
	for _, elem := range elems {
		elem = trimTrailingSeparator(elem)
		if elem == "" {
			continue
		}
		buf.WriteByte('\\')
		buf.WriteString(elem)
	}
	return buf.String()
}

func pathDir(path string) string {
	trimmed := trimTrailingSeparator(path)
	if trimmed == "" {
		return "."
	}

	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx == -1 {
		return "."
	}

	switch {
	case idx == 0:
		return trimmed[:1]
	case idx == 2 && len(trimmed) >= 3 && trimmed[1] == ':' && (trimmed[2] == '\\' || trimmed[2] == '/'):
		return trimmed[:3]
	default:
		dir := trimmed[:idx]
		if isUNCPath(trimmed) {
			uncRoot := uncShareRoot(trimmed)
			if uncRoot != "" && len(dir) < len(uncRoot) {
				return uncRoot
			}
		}
		return dir
	}
}

func isUNCPath(path string) bool {
	return strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, `//`)
}

func uncShareRoot(path string) string {
	if !isUNCPath(path) {
		return ""
	}
	rest := path[2:]
	idx := strings.IndexAny(rest, `/\`)
	if idx == -1 {
		return path
	}
	shareRest := rest[idx+1:]
	shareEnd := strings.IndexAny(shareRest, `/\`)
	if shareEnd == -1 {
		return path
	}
	return path[:2+idx+1+shareEnd]
}

func trimTrailingSeparator(path string) string {
	return strings.TrimRight(path, `/\`)
}
