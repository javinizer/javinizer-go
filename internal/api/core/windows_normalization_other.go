//go:build !windows

package core

func resolveShortPathName(path string) string {
	return path
}
